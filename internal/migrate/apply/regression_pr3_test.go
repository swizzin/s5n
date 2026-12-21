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
	if exists(journalAt(env.ConfigRoot, f.raw)) {
		t.Error("preflight wrote a journal")
	}
	if _, runErr := Run(t.Context(), f.p, f.raw, env); runErr == nil {
		t.Fatal("Run accepted the parent file")
	}
	if len(shown.HomeMoves) != 0 {
		t.Error("the confirm was shown before the parent-file refusal")
	}
}

func TestApplyWithoutHomeMovesNeverTouchesAJournalPath(t *testing.T) {
	// A directory at the journal path makes a read or write there fail, so a
	// successful run proves the journal path was never touched.
	plant := func(t *testing.T, configRoot string, raw []byte) string {
		t.Helper()
		at := journalAt(configRoot, raw)
		if err := os.MkdirAll(at, 0o755); err != nil {
			t.Fatal(err)
		}
		writeFile(t, filepath.Join(at, "sentinel"), "untouched\n", 0o600)
		return at
	}
	check := func(t *testing.T, at string) {
		t.Helper()
		if raw, err := os.ReadFile(filepath.Join(at, "sentinel")); err != nil || string(raw) != "untouched\n" {
			t.Errorf("journal path changed: %q, %v", raw, err)
		}
		if info, err := os.Lstat(at); err != nil || !info.IsDir() {
			t.Errorf("journal path was replaced: %v, %v", info, err)
		}
	}
	t.Run("kubernetes renames", func(t *testing.T) {
		f := newFixture(t)
		p, raw := f.plan()
		at := plant(t, f.configRoot, raw)
		if _, err := Run(t.Context(), p, raw, f.env(&fakeValues{}, &fakeOwned{}, yes(t, &Summary{}))); err != nil {
			t.Fatalf("Run: %v", err)
		}
		check(t, at)
	})
	t.Run("no moves", func(t *testing.T) {
		f := newFixture(t)
		if err := os.Rename(filepath.Join(f.dataRoot, "Downloads"), filepath.Join(f.dataRoot, "downloads")); err != nil {
			t.Fatal(err)
		}
		f.doc = strings.Replace(f.doc, "downloads: Downloads", "downloads: downloads", 1)
		p, raw := f.plan()
		at := plant(t, f.configRoot, raw)
		if _, err := Run(t.Context(), p, raw, f.env(&fakeValues{}, &fakeOwned{}, yes(t, &Summary{}))); err != nil {
			t.Fatalf("Run: %v", err)
		}
		check(t, at)
	})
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
		seedJournal(t, env.ConfigRoot, f.raw, expected)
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
		seedJournal(t, env.ConfigRoot, f.raw, expected)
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
		seedJournal(t, env.ConfigRoot, f.raw, &Journal{Plan: strings.Repeat("a", 64)})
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

func TestLoadJournalChecksAndReadsTheOpenedFile(t *testing.T) {
	f := newMoveFixture(t)
	want := &Journal{Plan: strings.Repeat("a", 64)}
	seedJournal(t, f.configRoot, f.raw, want)
	at := journalAt(f.configRoot, f.raw)
	swapped := []byte(`{"plan":"` + strings.Repeat("b", 64) + `"}`)
	restore := journalOpened
	t.Cleanup(func() { journalOpened = restore })
	journalOpened = func() {
		if err := os.Remove(at); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, swapped, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	got, err := readJournal(t, f.configRoot, f.raw)
	if err != nil {
		t.Fatalf("loadJournal: %v", err)
	}
	if got == nil || got.Plan != want.Plan {
		t.Fatalf("loadJournal read the replaced path instead of the opened file: %+v", got)
	}
	if raw, rerr := os.ReadFile(at); rerr != nil || string(raw) != string(swapped) {
		t.Fatalf("the test did not replace the path: %q, %v", raw, rerr)
	}
}

// crashedMoveFixture leaves a home-move plan after its journal and moves are
// written, with the values editor refusing so rollback and recovery have a
// half-finished migration to work from.
func crashedMoveFixture(t *testing.T) *moveFixture {
	t.Helper()
	f := newMoveFixture(t)
	values := &fakeValues{fail: os.ErrPermission}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err == nil {
		t.Fatal("Run succeeded although the values editor refused")
	}
	return f
}

// editJournal changes a plan's journal the way a seedbox user who can write the
// config root's tree could before a root run reads it.
func editJournal(t *testing.T, f *moveFixture, edit func(*Journal)) {
	t.Helper()
	j, err := readJournal(t, f.configRoot, f.raw)
	if err != nil || j == nil {
		t.Fatalf("read journal: %v, %v", j, err)
	}
	edit(j)
	seedJournal(t, f.configRoot, f.raw, j)
}

//nolint:gocognit // one test drives the edited, added and symlinked journal cases.
func TestTamperedJournalCannotSteerRollback(t *testing.T) {
	t.Run("edited path into another home", func(t *testing.T) {
		f := crashedMoveFixture(t)
		otherHome := filepath.Join(t.TempDir(), "other", "home")
		if err := os.MkdirAll(otherHome, 0o755); err != nil {
			t.Fatal(err)
		}
		steal := filepath.Join(otherHome, "steal")
		editJournal(t, f, func(j *Journal) { j.Entries[0].From = steal })
		_, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{})))
		if err == nil || !strings.Contains(err.Error(), "does not match this plan's moves") {
			t.Fatalf("Rollback = %v, want the plan-mismatch refusal", err)
		}
		if !exists(f.target1) || exists(steal) || exists(filepath.Join(f.home, "Media")) {
			t.Error("tampered journal moved data into another home")
		}
	})
	t.Run("edited path to etc", func(t *testing.T) {
		f := crashedMoveFixture(t)
		editJournal(t, f, func(j *Journal) { j.Entries[0].To = "/etc" })
		_, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{})))
		if err == nil || !strings.Contains(err.Error(), "does not match this plan's moves") {
			t.Fatalf("Rollback = %v, want the plan-mismatch refusal", err)
		}
		if !exists("/etc") || exists(filepath.Join(f.home, "Media")) || !exists(f.target1) {
			t.Error("tampered journal touched /etc or the home tree")
		}
	})
	t.Run("edited path with dotdot", func(t *testing.T) {
		f := crashedMoveFixture(t)
		dotdot := filepath.Join(f.dataRoot, "custom", "..", "..", "etc")
		editJournal(t, f, func(j *Journal) { j.Entries[0].To = dotdot })
		_, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{})))
		if err == nil || !strings.Contains(err.Error(), "does not match this plan's moves") {
			t.Fatalf("Rollback = %v, want the plan-mismatch refusal", err)
		}
		if !exists(f.target1) || exists(filepath.Join(f.home, "Media")) {
			t.Error("tampered dotdot path moved data")
		}
	})
	t.Run("edited path to a symlink", func(t *testing.T) {
		f := crashedMoveFixture(t)
		outside := t.TempDir()
		writeFile(t, filepath.Join(outside, "secret"), "another tree\n", 0o600)
		link := filepath.Join(t.TempDir(), "link")
		if err := os.Symlink(outside, link); err != nil {
			t.Fatal(err)
		}
		editJournal(t, f, func(j *Journal) { j.Entries[0].To = link })
		_, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{})))
		if err == nil || !strings.Contains(err.Error(), "does not match this plan's moves") {
			t.Fatalf("Rollback = %v, want the plan-mismatch refusal", err)
		}
		if got, rerr := os.ReadFile(filepath.Join(outside, "secret")); rerr != nil || string(got) != "another tree\n" {
			t.Errorf("symlink target changed: %q, %v", got, rerr)
		}
		if !exists(f.target1) || exists(filepath.Join(f.home, "Media")) {
			t.Error("tampered symlink path moved data")
		}
	})
	t.Run("added entry", func(t *testing.T) {
		f := crashedMoveFixture(t)
		outside := t.TempDir()
		writeFile(t, filepath.Join(outside, "secret"), "another tree\n", 0o600)
		editJournal(t, f, func(j *Journal) {
			j.Entries = append(j.Entries, JournalEntry{
				Kind: moveKindHome, From: filepath.Join(f.home, "steal"), To: outside,
				Device: 1, Phase: journalDone,
			})
		})
		_, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{})))
		if err == nil || !strings.Contains(err.Error(), "does not match this plan's moves") {
			t.Fatalf("Rollback = %v, want the plan-mismatch refusal", err)
		}
		if !exists(filepath.Join(outside, "secret")) || exists(filepath.Join(f.home, "steal")) {
			t.Error("an added journal entry moved an outside directory")
		}
	})
	t.Run("added created directory outside the roots", func(t *testing.T) {
		f := crashedMoveFixture(t)
		outside := t.TempDir()
		editJournal(t, f, func(j *Journal) { j.CreatedDirs = append(j.CreatedDirs, outside) })
		_, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{})))
		if err == nil || !strings.Contains(err.Error(), "directory it created") {
			t.Fatalf("Rollback = %v, want the created-directory refusal", err)
		}
		if !exists(outside) {
			t.Error("rollback removed a created directory outside the data root")
		}
	})
	t.Run("journal file swapped for a symlink", func(t *testing.T) {
		f := crashedMoveFixture(t)
		raw, err := os.ReadFile(journalAt(f.configRoot, f.raw))
		if err != nil {
			t.Fatal(err)
		}
		other := filepath.Join(t.TempDir(), "journal.json")
		if err := os.WriteFile(other, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		at := journalAt(f.configRoot, f.raw)
		if err := os.Remove(at); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(other, at); err != nil {
			t.Fatal(err)
		}
		_, err = Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{})))
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("Rollback = %v, want the symbolic-link refusal", err)
		}
		if exists(filepath.Join(f.home, "Media")) || !exists(f.target1) {
			t.Error("rollback moved data through a symlinked journal")
		}
	})
	t.Run("journal file made writable", func(t *testing.T) {
		f := crashedMoveFixture(t)
		at := journalAt(f.configRoot, f.raw)
		if err := os.Chmod(at, 0o666); err != nil {
			t.Fatal(err)
		}
		_, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{})))
		if err == nil || !strings.Contains(err.Error(), "0600") {
			t.Fatalf("Rollback = %v, want the mode refusal", err)
		}
		if exists(filepath.Join(f.home, "Media")) || !exists(f.target1) {
			t.Error("rollback used a journal with a loosened mode")
		}
	})
	t.Run("host target swapped for a symlink", func(t *testing.T) {
		f := crashedMoveFixture(t)
		outside := t.TempDir()
		writeFile(t, filepath.Join(outside, "secret"), "another tree\n", 0o600)
		if err := os.RemoveAll(f.target1); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, f.target1); err != nil {
			t.Fatal(err)
		}
		env := f.env(&fakeValues{}, yes(t, &Summary{}))
		if err := Preflight(f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("Preflight = %v, want the symbolic-link refusal", err)
		}
		_, err := Rollback(t.Context(), f.p, f.raw, env)
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("Rollback = %v, want the symbolic-link refusal", err)
		}
		if got, rerr := os.ReadFile(filepath.Join(outside, "secret")); rerr != nil || string(got) != "another tree\n" {
			t.Errorf("symlink target changed: %q, %v", got, rerr)
		}
		if exists(filepath.Join(f.home, "Media")) {
			t.Error("rollback moved a symlink's target into the home")
		}
	})
	t.Run("host source swapped for a symlink", func(t *testing.T) {
		f := crashedMoveFixture(t)
		outside := t.TempDir()
		writeFile(t, filepath.Join(outside, "secret"), "another tree\n", 0o600)
		from := filepath.Join(f.home, "Media")
		if err := os.Symlink(outside, from); err != nil {
			t.Fatal(err)
		}
		env := f.env(&fakeValues{}, yes(t, &Summary{}))
		if err := Preflight(f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("Preflight = %v, want the symbolic-link refusal", err)
		}
		_, err := Rollback(t.Context(), f.p, f.raw, env)
		if err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("Rollback = %v, want the symbolic-link refusal", err)
		}
		if got, rerr := os.ReadFile(filepath.Join(outside, "secret")); rerr != nil || string(got) != "another tree\n" {
			t.Errorf("symlink target changed: %q, %v", got, rerr)
		}
		if !exists(f.target1) {
			t.Error("rollback moved data although the source path was a symlink")
		}
	})
}

//nolint:gocognit // one test drives the edited, added and symlinked recovery cases.
func TestTamperedJournalCannotSteerForwardRecovery(t *testing.T) {
	t.Run("edited path", func(t *testing.T) {
		f := crashedMoveFixture(t)
		editJournal(t, f, func(j *Journal) { j.Entries[0].To = "/etc" })
		env := f.env(&fakeValues{}, yes(t, &Summary{}))
		if err := Preflight(f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "does not match this plan's moves") {
			t.Fatalf("Preflight = %v, want the plan-mismatch refusal", err)
		}
		if _, err := Run(t.Context(), f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "does not match this plan's moves") {
			t.Fatalf("Run = %v, want the plan-mismatch refusal", err)
		}
		if exists(filepath.Join(f.home, "Media")) || !exists(f.target1) {
			t.Error("forward recovery used a tampered journal")
		}
	})
	t.Run("added entry", func(t *testing.T) {
		f := crashedMoveFixture(t)
		editJournal(t, f, func(j *Journal) {
			j.Entries = append(j.Entries, JournalEntry{
				Kind: moveKindHome, From: filepath.Join(f.home, "steal"), To: f.target1,
				Device: 1, Phase: journalDone,
			})
		})
		env := f.env(&fakeValues{}, yes(t, &Summary{}))
		if err := Preflight(f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "does not match this plan's moves") {
			t.Fatalf("Preflight = %v, want the plan-mismatch refusal", err)
		}
		if _, err := Run(t.Context(), f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "does not match this plan's moves") {
			t.Fatalf("Run = %v, want the plan-mismatch refusal", err)
		}
		if exists(filepath.Join(f.home, "steal")) || !exists(f.target1) {
			t.Error("forward recovery used an added journal entry")
		}
	})
	t.Run("swapped symlink", func(t *testing.T) {
		f := crashedMoveFixture(t)
		outside := t.TempDir()
		writeFile(t, filepath.Join(outside, "secret"), "another tree\n", 0o600)
		if err := os.RemoveAll(f.target1); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, f.target1); err != nil {
			t.Fatal(err)
		}
		env := f.env(&fakeValues{}, yes(t, &Summary{}))
		if err := Preflight(f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("Preflight = %v, want the symbolic-link refusal", err)
		}
		if _, err := Run(t.Context(), f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "symbolic link") {
			t.Fatalf("Run = %v, want the symbolic-link refusal", err)
		}
		if got, rerr := os.ReadFile(filepath.Join(outside, "secret")); rerr != nil || string(got) != "another tree\n" {
			t.Errorf("symlink target changed: %q, %v", got, rerr)
		}
		if exists(filepath.Join(f.home, "Media")) {
			t.Error("forward recovery moved a symlink's target into the home")
		}
	})
}

func TestSurveyHomeMovesMissingDataRoot(t *testing.T) {
	f := newSwizzinShapeFixture(t, true)
	f.p.Source = &plan.Source{Owner: &plan.Owner{UID: os.Geteuid(), GID: os.Getegid()}}
	env := f.env(&fakeValues{}, yes(t, &Summary{}))
	env.ConfigRoot = t.TempDir()
	env.Secret, env.Owned, env.Values = nil, nil, nil
	if _, err := Survey(t.Context(), f.p, f.raw, env); err != nil {
		t.Fatalf("Survey refused fresh homeMoves plan with missing data root: %v", err)
	}
}
