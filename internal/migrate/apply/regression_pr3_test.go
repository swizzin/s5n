package apply

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
)

// swizzinShape is the golden single-user swizzin plan shape: the contract
// directories are named downloads and media, both arrive by homeMoves, and the
// Arr category TV becomes tv inside media.
func swizzinShape(f *moveFixture) {
	d := f.p.PrimaryData()
	d.Downloads = "downloads"
	d.Media = "media"
	d.Folders = []plan.MediaFolder{{From: "TV", To: "tv"}}
	f.p.HomeMoves = []plan.HomeMove{
		{From: filepath.Join(f.home, "Media"), To: filepath.Join(f.dataRoot, "media")},
		{From: filepath.Join(f.home, "torrents"), To: filepath.Join(f.dataRoot, "downloads", "torrents")},
	}
	for name, app := range f.p.Apps {
		app.Home, app.HomeHost = f.home, f.home
		switch name {
		case "sonarr":
			app.Paths = []plan.PathRule{
				{From: "/library/tv", To: "/data/media/tv"},
				{From: "/library/Downloads", To: "/data/downloads"},
				{From: filepath.Join(f.home, "Media"), To: "/data/media"},
				{From: filepath.Join(f.home, "Media", "TV"), To: "/data/media/tv"},
			}
		case "qbittorrent":
			app.Paths = []plan.PathRule{
				{From: "/downloads", To: "/data/downloads"},
				{From: filepath.Join(f.home, "torrents"), To: "/data/downloads/torrents"},
			}
		}
		f.p.Apps[name] = app
	}
}

func newSwizzinShapeFixture(t *testing.T, freshRoot bool) *moveFixture {
	t.Helper()
	f := newMoveFixture(t)
	swizzinShape(f)
	if err := os.RemoveAll(f.dataRoot); err != nil {
		t.Fatal(err)
	}
	if !freshRoot {
		if err := os.Mkdir(f.dataRoot, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	return f
}

func TestSwizzinGoldenHomeMovePlanPreflightsAndRuns(t *testing.T) {
	for _, tc := range []struct {
		name      string
		freshRoot bool
	}{{"empty data root", false}, {"missing data root", true}} {
		t.Run(tc.name, func(t *testing.T) {
			f := newSwizzinShapeFixture(t, tc.freshRoot)
			var shown Summary
			if _, err := Run(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &shown))); err != nil {
				t.Fatalf("Run: %v", err)
			}
			for _, at := range []string{
				filepath.Join(f.dataRoot, "downloads", "torrents", "qbittorrent", "a.mkv"),
				filepath.Join(f.dataRoot, "media", "tv", "show.mkv"),
			} {
				if !exists(at) {
					t.Errorf("moved file %s is missing", at)
				}
			}
			if exists(filepath.Join(f.dataRoot, "media", "TV")) {
				t.Error("media category TV was not renamed to tv")
			}
			if !exists(filepath.Join(f.home, "data")) {
				t.Error("~/data link was not created")
			}
			if len(shown.HomeMoves) != 2 || len(shown.Repoints) == 0 {
				t.Errorf("summary HomeMoves=%v Repoints=%v, want both moves and repoints", shown.HomeMoves, shown.Repoints)
			}
		})
	}
}

func TestHomeRenamesSkipsHomeMovesCoveredRules(t *testing.T) {
	f := newSwizzinShapeFixture(t, false)
	for _, r := range homeRenames(f.p) {
		for _, m := range f.p.HomeMoves {
			if r.Home == filepath.Dir(m.From) && filepath.Join(r.Home, r.Name) == m.From {
				t.Errorf("homeRenames duplicated explicit homeMove %s as folder rename %+v", m.From, r)
			}
		}
	}
}

func TestMoveConflictAllowsHomeMoveContainingLibraryRename(t *testing.T) {
	f := newSwizzinShapeFixture(t, false)
	env := f.env(nil, yes(t, &Summary{}))
	expected, err := movesForPlan(f.p, env)
	if err != nil {
		t.Fatal(err)
	}
	if why := moveConflict(expected.Entries); why != "" {
		t.Fatalf("moveConflict refused the ordered home move plus library rename: %s\nentries=%+v", why, expected.Entries)
	}
	dup := append(append([]JournalEntry{}, expected.Entries...), JournalEntry{
		Kind: moveKindFolder, From: expected.Entries[0].From, To: filepath.Join(f.dataRoot, "elsewhere"),
	})
	if why := moveConflict(dup); why == "" {
		t.Fatal("moveConflict accepted a duplicate source")
	}
}

func TestPreflightRefusesTargetParentFileBeforeWrites(t *testing.T) {
	f := newMoveFixture(t)
	parent := filepath.Dir(f.target1)
	if err := os.RemoveAll(parent); err != nil {
		t.Fatal(err)
	}
	writeFile(t, parent, "not a directory\n", 0o644)
	var shown Summary
	env := f.env(nil, yes(t, &shown))
	err := Preflight(f.p, f.raw, env)
	if err == nil || !strings.Contains(err.Error(), parent) || !strings.Contains(err.Error(), "not a directory") {
		t.Fatalf("Preflight = %v, want the target parent file refusal", err)
	}
	if !StoppedBeforeWrite(err) {
		t.Fatalf("refusal is not StoppedBeforeWrite: %v", err)
	}
	if exists(env.JournalPath) {
		t.Error("preflight wrote a journal")
	}
	if _, runErr := Run(t.Context(), f.p, f.raw, env); runErr == nil {
		t.Fatal("Run accepted the parent file")
	}
	if len(shown.HomeMoves) != 0 {
		t.Error("the confirm was shown before the parent-file refusal")
	}
}

func TestJournalLaterNeitherBehindPendingRefuses(t *testing.T) {
	t.Run("independent later home move missing source", func(t *testing.T) {
		f := newSwizzinShapeFixture(t, false)
		env := f.env(nil, yes(t, &Summary{}))
		expected, err := movesForPlan(f.p, env)
		if err != nil {
			t.Fatal(err)
		}
		expected.Plan = PlanDigest(f.raw)
		if err := saveJournal(env.JournalPath, expected); err != nil {
			t.Fatal(err)
		}
		if err := os.RemoveAll(filepath.Join(f.home, "torrents")); err != nil {
			t.Fatal(err)
		}
		err = Preflight(f.p, f.raw, env)
		if err == nil || !strings.Contains(err.Error(), "neither") || !strings.Contains(err.Error(), "torrents") {
			t.Fatalf("Preflight = %v, want the later entry neither refusal", err)
		}
		if exists(filepath.Join(f.dataRoot, "media")) {
			t.Error("preflight moved data before refusing")
		}
	})
	t.Run("later library rename under pending home move waits", func(t *testing.T) {
		f := newSwizzinShapeFixture(t, false)
		env := f.env(nil, yes(t, &Summary{}))
		expected, err := movesForPlan(f.p, env)
		if err != nil {
			t.Fatal(err)
		}
		expected.Plan = PlanDigest(f.raw)
		if err := saveJournal(env.JournalPath, expected); err != nil {
			t.Fatal(err)
		}
		if err := Preflight(f.p, f.raw, env); err != nil {
			t.Fatalf("Preflight refused a pending home move with its library rename waiting: %v", err)
		}
	})
}

func TestRollbackValidatesBeforeStoppingNewApps(t *testing.T) {
	t.Run("no journal", func(t *testing.T) {
		f := newMoveFixture(t)
		env := f.env(&fakeValues{}, yes(t, &Summary{}))
		stopped := false
		env.RunningNewApps = func(context.Context) ([]string, error) { return []string{"sonarr"}, nil }
		env.StopNewApps = func(context.Context, []string) error { stopped = true; return nil }
		if _, err := Rollback(t.Context(), f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "no journal") {
			t.Fatalf("Rollback = %v, want no-journal refusal", err)
		}
		if stopped {
			t.Error("rollback stopped new apps before refusing a missing journal")
		}
	})
	t.Run("foreign journal", func(t *testing.T) {
		f := newMoveFixture(t)
		env := f.env(&fakeValues{}, yes(t, &Summary{}))
		if err := saveJournal(env.JournalPath, &Journal{Plan: strings.Repeat("a", 64)}); err != nil {
			t.Fatal(err)
		}
		stopped := false
		env.RunningNewApps = func(context.Context) ([]string, error) { return []string{"sonarr"}, nil }
		env.StopNewApps = func(context.Context, []string) error { stopped = true; return nil }
		if _, err := Rollback(t.Context(), f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "another plan") {
			t.Fatalf("Rollback = %v, want foreign-journal refusal", err)
		}
		if stopped {
			t.Error("rollback stopped new apps before refusing a foreign journal")
		}
	})
	t.Run("changed link", func(t *testing.T) {
		f := newMoveFixture(t)
		values := &fakeValues{fail: os.ErrPermission}
		if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err == nil {
			t.Fatal("Run succeeded although values refused")
		}
		link := filepath.Join(f.home, "data")
		if err := os.Remove(link); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("/somewhere/else", link); err != nil {
			t.Fatal(err)
		}
		env := f.env(&fakeValues{}, yes(t, &Summary{}))
		stopped := false
		env.RunningNewApps = func(context.Context) ([]string, error) { return []string{"sonarr"}, nil }
		env.StopNewApps = func(context.Context, []string) error { stopped = true; return nil }
		if _, err := Rollback(t.Context(), f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "points at") {
			t.Fatalf("Rollback = %v, want changed-link refusal", err)
		}
		if stopped {
			t.Error("rollback stopped new apps before refusing a changed link")
		}
	})
}

func TestRollbackUnwedgesRetry(t *testing.T) {
	f := newMoveFixture(t)
	restore := moveHook
	t.Cleanup(func() { moveHook = restore })
	moveHook = func(step string, index int, entry JournalEntry) error {
		if step == "done" && index == 1 {
			return errors.New("simulated crash after second move")
		}
		return nil
	}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err == nil {
		t.Fatal("Run succeeded although the move hook crashed")
	}
	moveHook = restore
	if _, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if st := f.state(PlanID(f.raw)); !st.RolledBack {
		t.Errorf("state after rollback = %+v, want RolledBack", st)
	}
	raw2 := append(append([]byte(nil), f.raw...), '\n')
	env2 := f.env(&fakeValues{}, yes(t, &Summary{}))
	env2.JournalPath = filepath.Join(f.root, "journal-new.json")
	if err := Preflight(f.p, raw2, env2); err != nil {
		t.Fatalf("fresh plan after rollback refused: %v", err)
	}
	if err := Preflight(f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
		t.Fatalf("same plan after completed rollback refused: %v", err)
	}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
		t.Fatalf("same plan retry after rollback: %v", err)
	}
}

func TestSurveyHomeMovesMissingDataRoot(t *testing.T) {
	f := newSwizzinShapeFixture(t, true)
	f.p.Source = &plan.Source{Owner: &plan.Owner{UID: os.Geteuid(), GID: os.Getegid()}}
	env := f.env(&fakeValues{}, yes(t, &Summary{}))
	env.ConfigRoot = t.TempDir()
	env.JournalPath = filepath.Join(f.root, "survey-journal.json")
	env.Secret, env.Owned, env.Values = nil, nil, nil
	if _, err := Survey(t.Context(), f.p, f.raw, env); err != nil {
		t.Fatalf("Survey refused fresh homeMoves plan with missing data root: %v", err)
	}
}
