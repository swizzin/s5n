package apply

import (
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/migrate/plan"
)

// moveFixture is the existing two-app seedbox fixture with two explicit home
// moves added, a chosen root (the fixture root, mode 0750), and an owner home
// under it that holds the data trees.
type moveFixture struct {
	*fixture
	home    string
	target1 string
	target2 string
	p       *plan.Plan
	raw     []byte
}

func newMoveFixture(t *testing.T) *moveFixture {
	t.Helper()
	f := newFixture(t)
	if err := os.Chmod(f.root, 0o750); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(f.root, "home", "alice")
	for _, dir := range []string{
		filepath.Join(home, "Media", "TV"),
		filepath.Join(home, "torrents", "qbittorrent"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(home, "Media", "TV", "show.mkv"), "episode\n", 0o644)
	if err := os.Link(filepath.Join(home, "Media", "TV", "show.mkv"), filepath.Join(home, "Media", "TV", "show-link.mkv")); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(home, "torrents", "qbittorrent", "a.mkv"), "download\n", 0o644)
	m := &moveFixture{
		fixture: f,
		home:    home,
		target1: filepath.Join(f.dataRoot, "custom", "media"),
		target2: filepath.Join(f.dataRoot, "torrents-moved", "torrents"),
	}
	p, raw := f.plan()
	p.HomeMoves = []plan.HomeMove{
		{From: filepath.Join(home, "Media"), To: m.target1},
		{From: filepath.Join(home, "torrents"), To: m.target2},
	}
	for name, app := range p.Apps {
		app.HomeHost = home
		switch name {
		case "sonarr":
			app.Paths = append(app.Paths,
				plan.PathRule{From: filepath.Join(home, "Media"), To: "/data/custom/media"},
				plan.PathRule{From: filepath.Join(home, "Media", "TV"), To: "/data/custom/media/tv"},
			)
		case "qbittorrent":
			app.Paths = append(app.Paths, plan.PathRule{From: filepath.Join(home, "torrents"), To: "/data/torrents-moved/torrents"})
		}
		p.Apps[name] = app
	}
	m.p, m.raw = p, raw
	return m
}

func (m *moveFixture) env(values *fakeValues, ask confirmFunc) Env {
	if values == nil {
		values = &fakeValues{}
	}
	if ask == nil {
		ask = func(Summary) (bool, error) { return true, nil }
	}
	e := m.fixture.env(values, &fakeOwned{}, ask)
	return e
}

func (m *moveFixture) journal(t *testing.T) *Journal {
	t.Helper()
	j, err := readJournal(t, m.configRoot, m.raw)
	if err != nil {
		t.Fatalf("load journal: %v", err)
	}
	if j == nil {
		t.Fatal("no journal was written")
	}
	return j
}

//nolint:gocognit // one end-to-end fixture check walks moves, journal, link, summary and report.
func TestRunPerformsHomeMovesAndCreatesDataLink(t *testing.T) {
	f := newMoveFixture(t)
	values := &fakeValues{}
	var shown Summary
	res, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &shown)))
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
	// The trees moved by one rename, preserving the hardlink's inode.
	for _, pair := range [][2]string{
		{filepath.Join(f.target1, "TV", "show.mkv"), "episode\n"},
		{filepath.Join(f.target2, "qbittorrent", "a.mkv"), "download\n"},
	} {
		raw, rerr := os.ReadFile(pair[0])
		if rerr != nil || string(raw) != pair[1] {
			t.Errorf("%s: %q, %v; want %q", pair[0], raw, rerr, pair[1])
		}
	}
	if exists(filepath.Join(f.home, "Media")) || exists(filepath.Join(f.home, "torrents")) {
		t.Error("a home tree the run moved is still in the owner's home")
	}
	if fi1, err := os.Lstat(filepath.Join(f.target1, "TV", "show.mkv")); err != nil {
		t.Fatal(err)
	} else if st, ok := fi1.Sys().(*syscall.Stat_t); !ok || st.Nlink != 2 {
		t.Errorf("hardlink count after the move = %v, want 2", fi1.Sys())
	}
	link := filepath.Join(f.home, "data")
	target, err := os.Readlink(link)
	if err != nil {
		t.Fatalf("~/data link: %v", err)
	}
	if target != f.p.Data[0].Root {
		t.Errorf("~/data -> %s, want %s", target, f.p.Data[0].Root)
	}
	// The journal has every move and the link, all settled.
	j := f.journal(t)
	if len(j.Entries) != 3 {
		t.Fatalf("journal entries = %d, want two home moves and the contract rename: %+v", len(j.Entries), j.Entries)
	}
	for _, e := range j.Entries {
		if e.Phase != journalDone {
			t.Errorf("entry %s phase = %q, want done", journalEntryLabel(e), e.Phase)
		}
		if e.Device == 0 {
			t.Errorf("entry %s has device 0", journalEntryLabel(e))
		}
	}
	if j.Link == nil || !j.Link.Created || j.Link.Phase != linkCreated || j.Link.Target != f.p.Data[0].Root {
		t.Errorf("journal link = %+v, want created -> %s", j.Link, f.p.Data[0].Root)
	}
	if len(j.CreatedDirs) == 0 {
		t.Error("the journal did not record the directories the migration made")
	}
	// The confirm shows the home moves, the link and the repointed rules.
	wantMoves := []string{
		filepath.Join(f.home, "Media") + " to " + f.target1,
		filepath.Join(f.home, "torrents") + " to " + f.target2,
	}
	if strings.Join(shown.HomeMoves, ",") != strings.Join(wantMoves, ",") {
		t.Errorf("summary HomeMoves = %v, want %v", shown.HomeMoves, wantMoves)
	}
	if !strings.Contains(shown.HomeLink, link) || !strings.Contains(shown.HomeLink, f.p.Data[0].Root) {
		t.Errorf("summary HomeLink = %q, want link and target", shown.HomeLink)
	}
	joinedRepoints := strings.Join(shown.Repoints, ",")
	for _, want := range []string{
		filepath.Join(f.home, "Media") + " to /data/custom/media",
		filepath.Join(f.home, "Media", "TV") + " to /data/custom/media/tv",
		filepath.Join(f.home, "torrents") + " to /data/torrents-moved/torrents",
	} {
		if !strings.Contains(joinedRepoints, want) {
			t.Errorf("summary Repoints = %v, want %q", shown.Repoints, want)
		}
	}
	lines := strings.Join(shown.Lines(), "\n")
	for _, want := range []string{"home: rename " + wantMoves[0], "home: link ", "repoint: "} {
		if !strings.Contains(lines, want) {
			t.Errorf("summary lines lack %q:\n%s", want, lines)
		}
	}
	if got := dataRow(shown, "home"); !strings.Contains(got, filepath.Join(f.home, "Media")+" → "+f.target1) {
		t.Errorf("grouped home row = %q", got)
	}
	if got := dataRow(shown, "link"); !strings.Contains(got, "→") {
		t.Errorf("grouped link row = %q", got)
	}
	if got := dataRow(shown, "repoint"); !strings.Contains(got, "→") {
		t.Errorf("grouped repoint row = %q", got)
	}
	page := shown.Report("final", "/snapshots/final.tar.gz", time.Time{}, "0.0.0-test").Text()
	for _, want := range []string{
		filepath.Join(f.home, "Media"), f.target1,
		filepath.Join(f.home, "data"), f.p.Data[0].Root,
		"link", "repoint", "→",
	} {
		if !strings.Contains(page, want) {
			t.Errorf("report lacks %q:\n%s", want, page)
		}
	}
	if strings.Join(values.enabled(), ",") != "qbittorrent,sonarr" {
		t.Errorf("enabled = %v, want both apps after the moves", values.enabled())
	}
	if len(res.Renamed) != 3 {
		t.Errorf("Renamed = %v, want two home moves and the contract rename", res.Renamed)
	}
}

func TestJournalIsWrittenPlannedBeforeTheFirstRename(t *testing.T) {
	f := newMoveFixture(t)
	restore := moveHook
	t.Cleanup(func() { moveHook = restore })
	var saw *Journal
	moveHook = func(step string, index int, entry JournalEntry) error {
		if step != "planned" {
			return nil
		}
		j, err := readJournal(t, f.configRoot, f.raw)
		if err != nil {
			t.Fatalf("load planned journal: %v", err)
		}
		if j == nil {
			t.Fatal("the planned journal was not on disk before the first rename")
		}
		saw = j
		return errors.New("simulated crash before the first rename")
	}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &Summary{}))); err == nil || !strings.Contains(err.Error(), "simulated crash") {
		t.Fatalf("Run = %v, want the injected crash", err)
	}
	if saw == nil {
		t.Fatal("the hook never saw the planned journal")
	}
	for _, e := range saw.Entries {
		if e.Phase != journalPlanned {
			t.Errorf("planned journal entry %s phase = %q", journalEntryLabel(e), e.Phase)
		}
		if e.From == "" || e.To == "" || e.Device == 0 {
			t.Errorf("planned journal entry = %+v, want from, to and device", e)
		}
	}
	if !exists(filepath.Join(f.home, "Media")) || exists(f.target1) {
		t.Error("a rename happened before the planned journal was settled")
	}
	info, err := os.Stat(journalAt(f.configRoot, f.raw))
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Errorf("journal mode = %04o, want 0600", info.Mode().Perm())
	}
	// A resume after that crash still does every move and creates the link.
	restoreHook := moveHook
	moveHook = restore
	t.Cleanup(func() { moveHook = restoreHook })
	if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &Summary{}))); err != nil {
		t.Fatalf("resume after planned journal: %v", err)
	}
	if !exists(filepath.Join(f.target1, "TV", "show.mkv")) || exists(filepath.Join(f.home, "Media")) {
		t.Error("resume did not finish the first home move")
	}
	if _, err := os.Lstat(filepath.Join(f.home, "data")); err != nil {
		t.Errorf("resume did not create ~/data: %v", err)
	}
}

func TestHalfFinishedJournalResumesForwardAfterCrashAtEntry(t *testing.T) {
	f := newMoveFixture(t)
	restore := moveHook
	t.Cleanup(func() { moveHook = restore })
	moveHook = func(step string, index int, entry JournalEntry) error {
		if step == "done" && index == 0 {
			return errors.New("simulated crash after entry 0")
		}
		return nil
	}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &Summary{}))); err == nil || !strings.Contains(err.Error(), "simulated crash") {
		t.Fatalf("Run = %v, want crash after entry 0", err)
	}
	j := f.journal(t)
	if j.Entries[0].Phase != journalDone || j.Entries[1].Phase != journalPlanned {
		t.Errorf("journal phases = %q, %q; want done, planned", j.Entries[0].Phase, j.Entries[1].Phase)
	}
	if !exists(f.target1) || exists(filepath.Join(f.home, "Media")) {
		t.Error("entry 0 was not renamed before the crash")
	}
	if !exists(filepath.Join(f.home, "torrents")) || exists(f.target2) {
		t.Error("entry 1 moved although the run crashed after entry 0")
	}
	if _, err := os.Lstat(filepath.Join(f.home, "data")); !os.IsNotExist(err) {
		t.Errorf("~/data exists before the moves finished: %v", err)
	}
	// A resumed run accepts the half-finished journal, skips entry 0 and
	// finishes entry 1, the contract rename and the link.
	moveHook = restore
	var shown Summary
	res, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &shown)))
	if err != nil {
		t.Fatalf("resume: %v", err)
	}
	if !exists(filepath.Join(f.target1, "TV", "show.mkv")) || !exists(filepath.Join(f.target2, "qbittorrent", "a.mkv")) {
		t.Error("a home move is missing after resume")
	}
	if !exists(filepath.Join(f.dataRoot, "downloads")) || exists(filepath.Join(f.dataRoot, "Downloads")) {
		t.Error("the contract rename was not finished on resume")
	}
	if _, err := os.Lstat(filepath.Join(f.home, "data")); err != nil {
		t.Errorf("~/data was not created on resume: %v", err)
	}
	if len(res.Renamed) != 2 {
		t.Errorf("resume Renamed = %v, want only the unfinished entry and contract rename", res.Renamed)
	}
	for _, e := range f.journal(t).Entries {
		if e.Phase != journalDone {
			t.Errorf("journal entry %s phase = %q after resume", journalEntryLabel(e), e.Phase)
		}
	}
	if got := strings.Join(shown.HomeMoves, ","); !strings.Contains(got, filepath.Join(f.home, "torrents")) {
		t.Errorf("resume summary HomeMoves = %v, want the pending move", shown.HomeMoves)
	}
}

func TestHalfFinishedJournalResumesAfterRenameBeforePhaseUpdate(t *testing.T) {
	f := newMoveFixture(t)
	restore := moveHook
	t.Cleanup(func() { moveHook = restore })
	moveHook = func(step string, index int, entry JournalEntry) error {
		if step == "renamed" && index == 1 {
			return errors.New("simulated crash after rename, before done")
		}
		return nil
	}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &Summary{}))); err == nil {
		t.Fatal("Run finished although the hook crashed after a rename")
	}
	j := f.journal(t)
	if j.Entries[1].Phase != journalPlanned {
		t.Errorf("entry 1 phase = %q, want planned after crash before the phase update", j.Entries[1].Phase)
	}
	if exists(filepath.Join(f.home, "torrents")) || !exists(f.target2) {
		t.Error("the rename did not complete before the simulated crash")
	}
	moveHook = restore
	if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &Summary{}))); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if f.journal(t).Entries[1].Phase != journalDone {
		t.Errorf("entry 1 was not marked done on resume")
	}
}

//nolint:gocognit // one table of every strict home-move refusal.
func TestPreflightHomeMoveRefusals(t *testing.T) {
	cases := []struct {
		name   string
		mutate func(f *moveFixture, env *Env)
		want   func(f *moveFixture) []string
	}{
		{
			name: "source is missing",
			mutate: func(f *moveFixture, env *Env) {
				if err := os.RemoveAll(filepath.Join(f.home, "Media")); err != nil {
					panic(err)
				}
			},
			want: func(f *moveFixture) []string { return []string{filepath.Join(f.home, "Media"), "does not exist"} },
		},
		{
			name: "source is a symlink",
			mutate: func(f *moveFixture, env *Env) {
				other := filepath.Join(f.root, "elsewhere")
				if err := os.MkdirAll(other, 0o755); err != nil {
					panic(err)
				}
				from := filepath.Join(f.home, "Media")
				if err := os.RemoveAll(from); err != nil {
					panic(err)
				}
				if err := os.Symlink(other, from); err != nil {
					panic(err)
				}
			},
			want: func(f *moveFixture) []string { return []string{filepath.Join(f.home, "Media"), "symbolic link"} },
		},
		{
			name: "source is a file",
			mutate: func(f *moveFixture, env *Env) {
				from := filepath.Join(f.home, "Media")
				if err := os.RemoveAll(from); err != nil {
					panic(err)
				}
				writeFile(f.t, from, "not a directory", 0o644)
			},
			want: func(f *moveFixture) []string { return []string{filepath.Join(f.home, "Media"), "not a directory"} },
		},
		{
			name: "target exists empty",
			mutate: func(f *moveFixture, env *Env) {
				if err := os.MkdirAll(f.target1, 0o755); err != nil {
					panic(err)
				}
			},
			want: func(f *moveFixture) []string { return []string{f.target1, "already exists", "will not overwrite"} },
		},
		{
			name: "target exists nonempty",
			mutate: func(f *moveFixture, env *Env) {
				writeFile(f.t, filepath.Join(f.target1, "theirs.mkv"), "x", 0o644)
			},
			want: func(f *moveFixture) []string { return []string{f.target1, "already exists"} },
		},
		{
			name: "target is a dangling symlink",
			mutate: func(f *moveFixture, env *Env) {
				if err := os.MkdirAll(filepath.Dir(f.target1), 0o755); err != nil {
					panic(err)
				}
				if err := os.Symlink("/no/such/target", f.target1); err != nil {
					panic(err)
				}
			},
			want: func(f *moveFixture) []string { return []string{f.target1, "already exists"} },
		},
		{
			name: "data link exists",
			mutate: func(f *moveFixture, env *Env) {
				writeFile(f.t, filepath.Join(f.home, "data"), "occupied", 0o644)
			},
			want: func(f *moveFixture) []string { return []string{filepath.Join(f.home, "data"), "already exists"} },
		},
		{
			name: "data link is dangling",
			mutate: func(f *moveFixture, env *Env) {
				if err := os.Symlink("/no/such/target", filepath.Join(f.home, "data")); err != nil {
					panic(err)
				}
			},
			want: func(f *moveFixture) []string { return []string{filepath.Join(f.home, "data"), "already exists"} },
		},
		{
			name: "cross filesystem",
			mutate: func(f *moveFixture, env *Env) {
				restore := differentFilesystem
				differentFilesystem = func(_, _ fs.FileInfo) bool { return true }
				f.t.Cleanup(func() { differentFilesystem = restore })
			},
			want: func(f *moveFixture) []string {
				return []string{
					"different filesystems",
					filepath.Join(f.home, "Media"),
					f.target1,
					"$ mkdir -p '" + filepath.Dir(f.target1) + "'",
					"$ mv '" + filepath.Join(f.home, "Media") + "' '" + f.target1 + "'",
				}
			},
		},
		{
			name: "chosen root mode is wrong",
			mutate: func(f *moveFixture, env *Env) {
				if err := os.Chmod(f.root, 0o755); err != nil {
					panic(err)
				}
			},
			want: func(f *moveFixture) []string { return []string{f.root, "0750"} },
		},
		{
			name: "unsafe home guard on the data root",
			mutate: func(f *moveFixture, env *Env) {
				env.DataRoot = "/root/data"
				f.p.Data[0].Root = "/root/data"
			},
			want: func(f *moveFixture) []string { return []string{"/root/data"} },
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFixture(t)
			env := f.env(nil, yes(t, &Summary{}))
			tc.mutate(f, &env)
			before := hashTree(t, f.root)
			err := Preflight(f.p, f.raw, env)
			if err == nil {
				t.Fatal("Preflight accepted the fixture")
			}
			for _, want := range tc.want(f) {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal = %v, want %q", err, want)
				}
			}
			if !StoppedBeforeWrite(err) {
				t.Errorf("refusal is not a StoppedBeforeWrite error: %v", err)
			}
			sameTree(t, "the host", before, hashTree(t, f.root))
		})
	}
}

//nolint:gocognit // one test driving the three journal conflict shapes.
func TestJournalRecoveryConflictRefusals(t *testing.T) {
	t.Run("both from and to exist", func(t *testing.T) {
		f := newMoveFixture(t)
		restore := moveHook
		t.Cleanup(func() { moveHook = restore })
		moveHook = func(step string, index int, entry JournalEntry) error {
			if step == "done" && index == 0 {
				return errors.New("crash")
			}
			return nil
		}
		if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &Summary{}))); err == nil {
			t.Fatal("Run did not crash")
		}
		moveHook = restore
		if err := os.MkdirAll(filepath.Join(f.home, "Media"), 0o755); err != nil {
			t.Fatal(err)
		}
		err := Preflight(f.p, f.raw, f.env(nil, yes(t, &Summary{})))
		if err == nil {
			t.Fatal("Preflight accepted both sides existing")
		}
		for _, want := range []string{"both", filepath.Join(f.home, "Media"), f.target1, "journal"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal = %v, want %q", err, want)
			}
		}
	})
	t.Run("neither from nor to exists", func(t *testing.T) {
		f := newMoveFixture(t)
		restore := moveHook
		t.Cleanup(func() { moveHook = restore })
		moveHook = func(step string, index int, entry JournalEntry) error {
			if step == "done" && index == 0 {
				return errors.New("crash")
			}
			return nil
		}
		if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &Summary{}))); err == nil {
			t.Fatal("Run did not crash")
		}
		moveHook = restore
		if err := os.RemoveAll(f.target1); err != nil {
			t.Fatal(err)
		}
		err := Preflight(f.p, f.raw, f.env(nil, yes(t, &Summary{})))
		if err == nil {
			t.Fatal("Preflight accepted neither side existing")
		}
		for _, want := range []string{"neither", filepath.Join(f.home, "Media"), f.target1, "journal"} {
			if !strings.Contains(err.Error(), want) {
				t.Errorf("refusal = %v, want %q", err, want)
			}
		}
	})
	t.Run("plan disagrees with journal", func(t *testing.T) {
		f := newMoveFixture(t)
		env := f.env(nil, yes(t, &Summary{}))
		expected, err := movesForPlan(f.p, env)
		if err != nil {
			t.Fatal(err)
		}
		expected.Plan = PlanDigest(f.raw)
		seedJournal(t, env.ConfigRoot, f.raw, expected)
		f.p.HomeMoves[0].To = filepath.Join(f.dataRoot, "different")
		err = Preflight(f.p, f.raw, env)
		if err == nil || !strings.Contains(err.Error(), "does not match") || !strings.Contains(err.Error(), journalAt(env.ConfigRoot, f.raw)) {
			t.Fatalf("Preflight = %v, want a journal mismatch naming the journal", err)
		}
	})
	t.Run("journal records a rollback", func(t *testing.T) {
		f := newMoveFixture(t)
		env := f.env(nil, yes(t, &Summary{}))
		expected, err := movesForPlan(f.p, env)
		if err != nil {
			t.Fatal(err)
		}
		expected.Plan = PlanDigest(f.raw)
		expected.Entries[0].Phase = journalRollback
		seedJournal(t, env.ConfigRoot, f.raw, expected)
		err = Preflight(f.p, f.raw, env)
		if err == nil || !strings.Contains(err.Error(), "rollback") || !strings.Contains(err.Error(), "--rollback") {
			t.Fatalf("Preflight = %v, want a rollback conflict naming --rollback", err)
		}
	})
}

func TestRunNeverTouchesAnUnjournaledTarget(t *testing.T) {
	f := newMoveFixture(t)
	other := filepath.Join(f.dataRoot, "custom", "unrelated")
	writeFile(t, filepath.Join(other, "keep.txt"), "not in the journal", 0o644)
	if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &Summary{}))); err != nil {
		t.Fatalf("Run: %v", err)
	}
	if got, err := os.ReadFile(filepath.Join(other, "keep.txt")); err != nil || string(got) != "not in the journal" {
		t.Errorf("unjournaled target changed: %q, %v", got, err)
	}
}

func TestRollbackReversesHomeMovesAndPreservesInodes(t *testing.T) {
	f := newMoveFixture(t)
	inodeBefore := inodeOf(t, filepath.Join(f.home, "Media", "TV", "show.mkv"))
	// Stop after the moves and link, before apps are switched on.
	values := &fakeValues{fail: os.ErrPermission}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err == nil {
		t.Fatal("Run succeeded although the values editor refused")
	}
	if _, err := os.Lstat(filepath.Join(f.home, "data")); err != nil {
		t.Fatalf("the crashed run did not create ~/data: %v", err)
	}
	env := f.env(&fakeValues{}, yes(t, &Summary{}))
	res, err := Rollback(t.Context(), f.p, f.raw, env)
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if !exists(filepath.Join(f.home, "Media", "TV", "show.mkv")) || exists(f.target1) {
		t.Error("rollback did not reverse the home media move")
	}
	if !exists(filepath.Join(f.home, "torrents", "qbittorrent", "a.mkv")) || exists(f.target2) {
		t.Error("rollback did not reverse the home torrents move")
	}
	if exists(filepath.Join(f.dataRoot, "downloads")) || !exists(filepath.Join(f.dataRoot, "Downloads")) {
		t.Error("rollback did not reverse the contract rename in reverse journal order")
	}
	if _, err := os.Lstat(filepath.Join(f.home, "data")); !os.IsNotExist(err) {
		t.Errorf("~/data link survived rollback: %v", err)
	}
	if exists(filepath.Join(f.dataRoot, "custom")) {
		t.Error("rollback left the directory the migration created, although it was empty")
	}
	if inodeAfter := inodeOf(t, filepath.Join(f.home, "Media", "TV", "show.mkv")); inodeAfter != inodeBefore {
		t.Errorf("source inode changed by move and rollback: %d -> %d", inodeBefore, inodeAfter)
	}
	if fi, err := os.Lstat(filepath.Join(f.home, "Media", "TV", "show.mkv")); err != nil {
		t.Fatal(err)
	} else if st, ok := fi.Sys().(*syscall.Stat_t); !ok || st.Nlink != 2 {
		t.Errorf("hardlink count after rollback = %v, want 2", fi.Sys())
	}
	if res.RemovedLink != filepath.Join(f.home, "data") {
		t.Errorf("RemovedLink = %q, want the ~/data link", res.RemovedLink)
	}
	if len(res.Renamed) == 0 {
		t.Error("rollback reported no reversed renames")
	}
	j := f.journal(t)
	for _, e := range j.Entries {
		if e.Phase != journalRolledBack {
			t.Errorf("journal entry %s phase = %q, want rolledback", journalEntryLabel(e), e.Phase)
		}
	}
	if j.Link.Phase != linkRemoved {
		t.Errorf("journal link phase = %q, want removed", j.Link.Phase)
	}
	// Rollback is idempotent: running it again changes nothing and succeeds.
	again, err := Rollback(t.Context(), f.p, f.raw, env)
	if err != nil {
		t.Fatalf("second Rollback: %v", err)
	}
	if len(again.Renamed) != 0 || again.RemovedLink != "" {
		t.Errorf("second rollback repeated work: %+v", again)
	}
}

func TestRollbackRefusesAfterEnableOrNewBoxData(t *testing.T) {
	t.Run("state records values written", func(t *testing.T) {
		f := newMoveFixture(t)
		if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &Summary{}))); err != nil {
			t.Fatalf("Run: %v", err)
		}
		_, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{})))
		if err == nil || !strings.Contains(err.Error(), "will not roll back") {
			t.Fatalf("Rollback = %v, want the new-box data refusal", err)
		}
		if CanRollBack(f.configRoot, f.raw) {
			t.Error("CanRollBack offers a rollback that refuses")
		}
		if !exists(f.target1) || exists(filepath.Join(f.home, "Media")) {
			t.Error("a refused rollback moved data back")
		}
	})
	t.Run("values switch an app on", func(t *testing.T) {
		f := newMoveFixture(t)
		values := &fakeValues{fail: os.ErrPermission}
		if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err == nil {
			t.Fatal("Run succeeded although the values editor refused")
		}
		env := f.env(&fakeValues{}, yes(t, &Summary{}))
		env.Enabled = func(name string) bool { return name == "sonarr" }
		_, err := Rollback(t.Context(), f.p, f.raw, env)
		if err == nil || !strings.Contains(err.Error(), "will not roll back") || !strings.Contains(err.Error(), "sonarr") {
			t.Fatalf("Rollback = %v, want the new-box data refusal naming sonarr", err)
		}
		if exists(filepath.Join(f.home, "Media")) {
			t.Error("a refused rollback moved data back")
		}
	})
	t.Run("new apps still running are stopped or refused", func(t *testing.T) {
		f := newMoveFixture(t)
		values := &fakeValues{fail: os.ErrPermission}
		if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err == nil {
			t.Fatal("Run succeeded although the values editor refused")
		}
		env := f.env(&fakeValues{}, yes(t, &Summary{}))
		env.RunningNewApps = func(context.Context) ([]string, error) { return []string{"sonarr"}, nil }
		_, err := Rollback(t.Context(), f.p, f.raw, env)
		if err == nil || !strings.Contains(err.Error(), "still running") || !strings.Contains(err.Error(), "sonarr") {
			t.Fatalf("Rollback = %v, want the still-running refusal", err)
		}
		stopped := false
		env.StopNewApps = func(context.Context, []string) error { stopped = true; return nil }
		env.RunningNewApps = func(context.Context) ([]string, error) {
			if stopped {
				return nil, nil
			}
			return []string{"sonarr"}, nil
		}
		if _, err := Rollback(t.Context(), f.p, f.raw, env); err != nil {
			t.Fatalf("Rollback after stopping new apps: %v", err)
		}
	})
}

func TestRollbackIsResumableFromAHalfFinishedRollback(t *testing.T) {
	f := newMoveFixture(t)
	values := &fakeValues{fail: os.ErrPermission}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err == nil {
		t.Fatal("Run succeeded although the values editor refused")
	}
	restore := moveHook
	t.Cleanup(func() { moveHook = restore })
	moveHook = func(step string, index int, entry JournalEntry) error {
		if step == "rolledback" {
			return errors.New("simulated crash mid rollback")
		}
		return nil
	}
	env := f.env(&fakeValues{}, yes(t, &Summary{}))
	if _, err := Rollback(t.Context(), f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "simulated crash") {
		t.Fatalf("Rollback = %v, want the injected crash", err)
	}
	moveHook = restore
	j := f.journal(t)
	if j.Entries[len(j.Entries)-1].Phase != journalRolledBack {
		t.Errorf("the entry reversed before the crash is %q, want rolledback", j.Entries[len(j.Entries)-1].Phase)
	}
	if exists(filepath.Join(f.home, "Media")) {
		t.Error("the source tree was already back before the resumed rollback")
	}
	if _, err := Rollback(t.Context(), f.p, f.raw, env); err != nil {
		t.Fatalf("resumed Rollback: %v", err)
	}
	if !exists(filepath.Join(f.home, "Media", "TV", "show.mkv")) || !exists(filepath.Join(f.home, "torrents", "qbittorrent", "a.mkv")) {
		t.Error("resumed rollback did not restore both home trees")
	}
}

func TestRollbackRefusesAChangedDataLink(t *testing.T) {
	f := newMoveFixture(t)
	values := &fakeValues{fail: os.ErrPermission}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err == nil {
		t.Fatal("Run succeeded although the values editor refused")
	}
	link := filepath.Join(f.home, "data")
	if err := os.Remove(link); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("/somewhere/else", link); err != nil {
		t.Fatal(err)
	}
	env := f.env(&fakeValues{}, yes(t, &Summary{}))
	_, err := Rollback(t.Context(), f.p, f.raw, env)
	if err == nil || !strings.Contains(err.Error(), link) || !strings.Contains(err.Error(), "/somewhere/else") {
		t.Fatalf("Rollback = %v, want a refusal naming the changed link", err)
	}
	if exists(filepath.Join(f.home, "Media")) {
		t.Error("rollback renamed data although the ~/data link had changed")
	}
}

func TestPlanWithoutHomeMovesWritesNoJournalAndRollbackRefuses(t *testing.T) {
	f := newFixture(t)
	p, raw := f.plan()
	values := &fakeValues{fail: os.ErrPermission}
	if _, err := Run(t.Context(), p, raw, f.env(values, &fakeOwned{}, yes(t, &Summary{}))); err == nil {
		t.Fatal("Run succeeded although the values editor refused")
	}
	if !exists(filepath.Join(f.dataRoot, "downloads")) {
		t.Fatal("the contract rename did not happen before the crash")
	}
	if _, err := os.Lstat(journalAt(f.configRoot, raw)); !os.IsNotExist(err) {
		t.Errorf("a plan with no homeMoves wrote a journal at %s: %v", journalAt(f.configRoot, raw), err)
	}
	_, err := Rollback(t.Context(), p, raw, f.env(&fakeValues{}, &fakeOwned{}, yes(t, &Summary{})))
	if err == nil || !strings.Contains(err.Error(), "no journal") || !strings.Contains(err.Error(), "nothing to roll back") {
		t.Fatalf("Rollback = %v, want the no-journal refusal", err)
	}
	if exists(filepath.Join(f.dataRoot, "Downloads")) || !exists(filepath.Join(f.dataRoot, "downloads")) {
		t.Error("rollback moved data without a journal")
	}
}

func TestRollbackBeforeAnythingMovedGoesBackToSwizzin(t *testing.T) {
	f := newMoveFixture(t)
	seedState(t, f)
	for name, app := range f.p.Apps {
		app.Kind, app.Source = plan.Swizzin, name
		f.p.Apps[name] = app
	}
	staged := filepath.Join(f.configRoot, stateName(PlanID(f.raw)), "sonarr")
	if err := os.MkdirAll(staged, 0o700); err != nil {
		t.Fatal(err)
	}
	res, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{})))
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if !CanRollBack(f.configRoot, f.raw) || CanRollBack("", f.raw) {
		t.Error("CanRollBack disagrees with a rollback that worked")
	}
	if exists(staged) {
		t.Error("rollback left the copy of the settings it had not put in place yet")
	}
	if len(res.Restart) == 0 || strings.Join(res.RemovedConfigs, ",") != "sonarr" || exists(filepath.Join(f.configRoot, "sonarr")) {
		t.Fatalf("result %+v; want sonarr's copy removed", res)
	}
	if !exists(filepath.Join(f.home, "Media", "TV", "show.mkv")) {
		t.Fatal("rollback touched the library")
	}
}

func TestAMigrationCanRunAgainAfterARollback(t *testing.T) {
	f := movedLibraryFixture(t)
	if _, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	for _, app := range []string{"sonarr", "qbittorrent"} {
		if exists(filepath.Join(f.configRoot, app)) {
			t.Errorf("rollback left %s's copied settings", app)
		}
	}
	values := &fakeValues{}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err != nil {
		t.Fatalf("second run: %v", err)
	}
	if len(values.enabled()) != 2 || !exists(filepath.Join(f.configRoot, "sonarr", "sonarr.db")) {
		t.Fatalf("enabled %v; want both apps on with their settings", values.enabled())
	}
}

func seedState(t *testing.T, f *moveFixture) {
	t.Helper()
	config, err := openRoot(f.configRoot, f.env(&fakeValues{}, yes(t, &Summary{})))
	if err != nil {
		t.Fatal(err)
	}
	defer config.Close()
	if err := saveState(config, stateName(PlanID(f.raw)), &State{Plan: PlanDigest(f.raw), Moved: []string{"sonarr"}}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.configRoot, "sonarr", "sonarr.db"), "copy", 0o600)
}

func TestRollbackRestartSuggestionPutsNginxLast(t *testing.T) {
	p := &plan.Plan{
		Version: plan.Version,
		Source:  &plan.Source{Kinds: []string{plan.Swizzin}},
		Apps: map[string]plan.App{
			"qbittorrent": {Kind: plan.Swizzin, Source: "qbittorrent"},
			"sonarr":      {Kind: plan.Swizzin, Source: "sonarr"},
		},
	}
	env := Env{RestartUnits: []string{"nginx.service", "sonarr.service", "qbittorrent@alice.service"}}
	got := rollbackRestart(p, env)
	want := []string{"sudo systemctl start qbittorrent@alice.service sonarr.service", "sudo systemctl start nginx"}
	if strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("restart suggestion = %v, want %v", got, want)
	}
	fallback := rollbackRestart(p, Env{})
	if len(fallback) != 2 || fallback[1] != "sudo systemctl start nginx" {
		t.Errorf("fallback restart suggestion = %v, want nginx last", fallback)
	}
}

func TestJournalFileIsStrictJSONAndRecordsPlan(t *testing.T) {
	f := newMoveFixture(t)
	if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &Summary{}))); err != nil {
		t.Fatalf("Run: %v", err)
	}
	raw, err := os.ReadFile(journalAt(f.configRoot, f.raw))
	if err != nil {
		t.Fatal(err)
	}
	var j Journal
	if err := json.Unmarshal(raw, &j); err != nil {
		t.Fatalf("journal JSON: %v", err)
	}
	if j.Plan != PlanDigest(f.raw) {
		t.Errorf("journal plan = %q, want %q", j.Plan, PlanDigest(f.raw))
	}
	if len(j.Entries) != 3 || j.Link == nil || len(j.CreatedDirs) == 0 {
		t.Errorf("journal = %+v, want entries, link and created dirs", j)
	}
}

func inodeOf(t *testing.T, path string) uint64 {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		t.Fatalf("%s has no stat", path)
	}
	return st.Ino
}

func TestRollbackOfLibraryRenamesRestoresRemovedEmptyParent(t *testing.T) {
	f := mediaFixture(t)
	// A home move journals the run; the contract and library renames share that
	// journal and roll back with it.
	if err := os.Chmod(f.root, 0o750); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(f.root, "home", "alice")
	extra := filepath.Join(home, "extra")
	if err := os.MkdirAll(extra, 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(extra, "keep.txt"), "a home folder\n", 0o644)
	p, err := plan.Parse([]byte(f.doc))
	if err != nil {
		t.Fatalf("parse media plan: %v", err)
	}
	p.HomeMoves = []plan.HomeMove{{From: extra, To: filepath.Join(f.dataRoot, "extra")}}
	for name, app := range p.Apps {
		app.Home, app.HomeHost = home, home
		p.Apps[name] = app
	}
	raw := []byte(f.doc)
	values := &fakeValues{fail: os.ErrPermission}
	if _, err := Run(t.Context(), p, raw, f.mediaEnv(values, &fakeOwned{}, yes(t, &Summary{}))); err == nil {
		t.Fatal("Run succeeded although the values editor refused")
	}
	if !exists(filepath.Join(f.dataRoot, "media", "tv", "Show")) || !exists(filepath.Join(f.dataRoot, "media", "tv-4k", "Show4k")) {
		t.Fatal("the library renames did not happen before the crash")
	}
	if exists(filepath.Join(f.dataRoot, "media", "4K")) {
		t.Fatal("the empty 4K parent was not removed by the library rename")
	}
	res, err := Rollback(t.Context(), p, raw, f.mediaEnv(&fakeValues{}, &fakeOwned{}, yes(t, &Summary{})))
	if err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if !exists(filepath.Join(f.dataRoot, "media", "TV", "Show", "ep1.mkv")) {
		t.Error("rollback did not restore media/TV")
	}
	if !exists(filepath.Join(f.dataRoot, "media", "4K", "TV", "Show4k", "ep1.mkv")) {
		t.Error("rollback did not restore media/4K/TV")
	}
	if !exists(filepath.Join(f.dataRoot, "Downloads")) || exists(filepath.Join(f.dataRoot, "downloads")) {
		t.Error("rollback did not restore the contract Downloads directory")
	}
	if !exists(filepath.Join(extra, "keep.txt")) || exists(filepath.Join(f.dataRoot, "extra")) {
		t.Error("rollback did not reverse the home move")
	}
	if len(res.Renamed) != 4 {
		t.Errorf("Rollback Renamed = %v, want the home move, contract and two library renames", res.Renamed)
	}
}

func TestRollbackKeepsAPreExistingEmptyParentDirectory(t *testing.T) {
	f := newMoveFixture(t)
	if err := os.MkdirAll(filepath.Join(f.dataRoot, "custom"), 0o755); err != nil {
		t.Fatal(err)
	}
	values := &fakeValues{fail: os.ErrPermission}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err == nil {
		t.Fatal("Run succeeded although the values editor refused")
	}
	if _, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	if !exists(filepath.Join(f.dataRoot, "custom")) {
		t.Error("rollback removed an empty parent directory the migration did not create")
	}
}

func TestPreflightRefusesOverlappingHomeMoves(t *testing.T) {
	f := newMoveFixture(t)
	// A target inside the contract rename's source cannot be ordered with it.
	f.p.HomeMoves[0].To = filepath.Join(f.dataRoot, "Downloads", "media")
	env := f.env(nil, yes(t, &Summary{}))
	err := Preflight(f.p, f.raw, env)
	if err == nil || !strings.Contains(err.Error(), "overlap") {
		t.Fatalf("Preflight = %v, want an overlap refusal", err)
	}
}

func TestPreflightRefusesACreatedLinkJournalEntryWithNoLink(t *testing.T) {
	f := newMoveFixture(t)
	env := f.env(nil, yes(t, &Summary{}))
	expected, err := movesForPlan(f.p, env)
	if err != nil {
		t.Fatal(err)
	}
	expected.Plan = PlanDigest(f.raw)
	expected.Link.Phase = linkCreated
	expected.Link.Created = true
	seedJournal(t, env.ConfigRoot, f.raw, expected)
	err = Preflight(f.p, f.raw, env)
	if err == nil || !strings.Contains(err.Error(), "~/data link") || !strings.Contains(err.Error(), "missing") {
		t.Fatalf("Preflight = %v, want a missing-link refusal", err)
	}
}

func TestAnAbsentFolderIsRepointedButNotMoved(t *testing.T) {
	f := newMoveFixture(t)
	missing := filepath.Join(f.home, "Downloads")
	f.p.HomeMoves = append([]plan.HomeMove{{From: missing, To: f.p.Data[0].Root + "/torrents-moved/downloads", Absent: true}}, f.p.HomeMoves...)
	if err := os.Mkdir(missing, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, nil)); err == nil || !strings.Contains(err.Error(), missing+" wasn't there when the plan was made") {
		t.Fatalf("a folder that appeared since: %v", err)
	}
	if err := os.Remove(missing); err != nil {
		t.Fatal(err)
	}

	var shown Summary
	if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, yes(t, &shown))); err != nil {
		t.Fatalf("Run: %v", err)
	}
	for _, m := range shown.HomeMoves {
		if strings.HasPrefix(m, missing) {
			t.Errorf("the confirm says %q will move", m)
		}
	}
	for _, e := range f.journal(t).Entries {
		if e.From == missing {
			t.Errorf("the journal moves %s", missing)
		}
	}
	if exists(filepath.Join(f.home, "Media")) {
		t.Error("the folders that do exist did not move")
	}
}

func TestAMissingLibraryFolderStopsBeforeAnythingMoves(t *testing.T) {
	for _, absent := range []bool{true, false} {
		f := newMoveFixture(t)
		library := filepath.Join(f.home, "Library")
		if !absent {
			if err := os.Mkdir(library, 0o755); err != nil {
				t.Fatal(err)
			}
		}
		f.p.HomeMoves = append(f.p.HomeMoves[1:], plan.HomeMove{From: library, To: f.p.Data[0].Root + "/media", Absent: absent})
		f.p.Data[0].Media = "media"
		f.p.Data[0].Folders = []plan.MediaFolder{{From: "tv-shows", To: "tv"}}
		if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, nil)); err == nil {
			t.Fatalf("absent=%v: apply ran", absent)
		}
		if !exists(filepath.Join(f.home, "torrents")) {
			t.Errorf("absent=%v: torrents moved before apply refused", absent)
		}
	}
}

func TestAFolderThatAppearsAfterTheMoves(t *testing.T) {
	for _, tc := range []struct {
		name, phase, want string
	}{
		{"every move is done", journalDone, ""},
		{"one move is left", journalPlanned, "Rename it, then run this again"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newMoveFixture(t)
			missing := filepath.Join(f.home, "Downloads")
			f.p.HomeMoves = append([]plan.HomeMove{{From: missing, To: f.p.Data[0].Root + "/torrents-moved/downloads", Absent: true}}, f.p.HomeMoves...)
			if _, err := Run(t.Context(), f.p, f.raw, f.env(nil, nil)); err != nil {
				t.Fatal(err)
			}
			if err := os.Mkdir(missing, 0o755); err != nil {
				t.Fatal(err)
			}
			j := f.journal(t)
			j.Entries[len(j.Entries)-1].Phase = tc.phase
			got := strings.Join(preflightHomeMoves(f.p, f.env(nil, nil), nil, j), "\n")
			if tc.want == "" && strings.Contains(got, missing) {
				t.Errorf("refused: %s", got)
			}
			if tc.want != "" && !strings.Contains(got, tc.want) {
				t.Errorf("got %q, want %q", got, tc.want)
			}
		})
	}
}

func movedLibraryFixture(t *testing.T) *moveFixture {
	t.Helper()
	f := newMoveFixture(t)
	f.target1 = filepath.Join(f.dataRoot, "media", "media")
	f.p.HomeMoves[0].To = f.target1
	f.p.Data[0].Media = "media"
	f.p.Data[0].Folders = []plan.MediaFolder{{From: "media/TV", To: "tv"}}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(&fakeValues{fail: os.ErrPermission}, yes(t, &Summary{}))); err == nil {
		t.Fatal("Run succeeded although the values editor refused")
	}
	if !exists(filepath.Join(f.dataRoot, "media", "tv", "show.mkv")) || exists(f.target1) {
		t.Fatal("want the show in media/tv and the emptied media/media removed")
	}
	return f
}

func TestRollbackAfterTheWholeLibraryMovedOutOfItsFolder(t *testing.T) {
	f := movedLibraryFixture(t)
	if _, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
		t.Fatalf("Rollback: %v", err)
	}
	for _, p := range []string{"Media/TV/show.mkv", "torrents/qbittorrent/a.mkv"} {
		if !exists(filepath.Join(f.home, p)) {
			t.Errorf("rollback did not put %s back", p)
		}
	}
}

func TestApplyResumesAfterTheWholeLibraryMovedOutOfItsFolder(t *testing.T) {
	f := movedLibraryFixture(t)
	values := &fakeValues{}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err != nil {
		t.Fatalf("resume: %v", err)
	}
	if len(values.enabled()) != 2 || !exists(filepath.Join(f.dataRoot, "media", "tv", "show.mkv")) {
		t.Fatalf("enabled %v; want both apps on and the show in place", values.enabled())
	}
}

func TestASecondRollbackLeavesNewerSettingsAlone(t *testing.T) {
	f := movedLibraryFixture(t)
	for i := range 2 {
		if _, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
			t.Fatalf("rollback %d: %v", i+1, err)
		}
		if i == 0 {
			writeFile(t, filepath.Join(f.configRoot, "sonarr", "mine.db"), "new", 0o600)
		}
	}
	if !exists(filepath.Join(f.configRoot, "sonarr", "mine.db")) {
		t.Fatal("the second rollback removed settings made after the first")
	}
}

func TestARollbackThatFailedHalfWayDoesNotLoseAnAppsSettings(t *testing.T) {
	f := movedLibraryFixture(t)
	blocked := filepath.Join(f.configRoot, stateName(PlanID(f.raw)), "discarded")
	writeFile(t, blocked, "in the way", 0o600)
	if _, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err == nil {
		t.Fatal("the rollback passed with nowhere to put the copies")
	}
	if err := os.Remove(blocked); err != nil {
		t.Fatal(err)
	}
	if _, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
		t.Fatalf("the second rollback: %v", err)
	}
	values := &fakeValues{}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err != nil {
		t.Fatal(err)
	}
	for _, app := range values.enabled() {
		if entries, err := os.ReadDir(filepath.Join(f.configRoot, app)); err != nil || len(entries) == 0 {
			t.Errorf("%s was turned on with no settings (%v)", app, err)
		}
	}
}

func TestAHalfDoneRetryStillBlocksAnotherPlan(t *testing.T) {
	f := movedLibraryFixture(t)
	if _, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(&fakeValues{fail: os.ErrPermission}, yes(t, &Summary{}))); err == nil {
		t.Fatal("Run succeeded although the values editor refused")
	}
	st, err := loadState(anchorFor(t, f.configRoot), stateName(PlanID(f.raw)))
	if err != nil || st.RolledBack {
		t.Fatalf("state %+v, err %v; want the retry to be the one in progress", st, err)
	}
}

func TestARunAfterARollbackThatCrashedHalfWay(t *testing.T) {
	f := movedLibraryFixture(t)
	if _, err := Rollback(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
		t.Fatal(err)
	}
	config, err := openRoot(f.configRoot, f.env(&fakeValues{}, yes(t, &Summary{})))
	if err != nil {
		t.Fatal(err)
	}
	defer config.Close()
	id := PlanID(f.raw)
	if err := saveState(config, stateName(id), &State{Plan: PlanDigest(f.raw), Moved: []string{"qbittorrent", "sonarr"}}); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(f.configRoot, discardedName(id), "qbittorrent", "old"), "copy", 0o600)
	writeFile(t, filepath.Join(f.configRoot, "sonarr", "sonarr.db"), "copy", 0o600)

	values := &fakeValues{}
	if _, err := Run(t.Context(), f.p, f.raw, f.env(values, yes(t, &Summary{}))); err != nil {
		t.Fatal(err)
	}
	if len(values.enabled()) != 2 {
		t.Fatalf("enabled %v, want both apps", values.enabled())
	}
	for _, app := range values.enabled() {
		if entries, err := os.ReadDir(filepath.Join(f.configRoot, app)); err != nil || len(entries) == 0 {
			t.Errorf("%s was turned on with no settings (%v)", app, err)
		}
	}
	if exists(filepath.Join(f.configRoot, discardedName(id))) {
		t.Error("the old copies are still there")
	}
}

func TestASwizzinPlanWithNothingToMoveOutOfTheHomeRollsBack(t *testing.T) {
	f := newFixture(t)
	p, raw := f.plan()
	for name, app := range p.Apps {
		app.Kind, app.Source = plan.Swizzin, name
		p.Apps[name] = app
	}
	env := func(v *fakeValues) Env { return f.env(v, &fakeOwned{}, yes(t, &Summary{})) }
	if _, err := Run(t.Context(), p, raw, env(&fakeValues{fail: os.ErrPermission})); err == nil {
		t.Fatal("Run succeeded although the values editor refused")
	}
	if !exists(filepath.Join(f.dataRoot, "downloads")) {
		t.Fatal("the downloads folder was not renamed")
	}
	res, err := Rollback(t.Context(), p, raw, env(&fakeValues{}))
	if err != nil {
		t.Fatal(err)
	}
	if !exists(filepath.Join(f.dataRoot, "Downloads")) || exists(filepath.Join(f.dataRoot, "downloads")) || len(res.Restart) == 0 {
		t.Fatalf("result %+v; want Downloads back and the way to start swizzin", res)
	}
}

func TestALeftoverCopyNeverCostsAFinishedMigrationItsSettings(t *testing.T) {
	f := newMoveFixture(t)
	if _, err := Run(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
		t.Fatal(err)
	}
	left := filepath.Join(f.configRoot, discardedName(PlanID(f.raw)))
	writeFile(t, filepath.Join(left, "sonarr", "old"), "copy", 0o600)
	_, _ = Run(t.Context(), f.p, f.raw, f.env(&fakeValues{}, yes(t, &Summary{})))
	for _, app := range []string{"sonarr", "qbittorrent"} {
		if entries, err := os.ReadDir(filepath.Join(f.configRoot, app)); err != nil || len(entries) == 0 {
			t.Errorf("%s lost its settings (%v)", app, err)
		}
	}
	if exists(left) {
		t.Error("the leftover copy is still there")
	}
}

func TestAResumedMigrationChecksTheHomeBeforeItMovesAnything(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root can write anywhere")
	}
	for name, planned := range map[string]bool{"a new run": false, "a resumed run": true} {
		t.Run(name, func(t *testing.T) {
			f := newMoveFixture(t)
			env := f.env(&fakeValues{}, yes(t, &Summary{}))
			if planned {
				journal, err := movesForPlan(f.p, env)
				if err != nil {
					t.Fatal(err)
				}
				journal.Plan = PlanDigest(f.raw)
				seedJournal(t, env.ConfigRoot, f.raw, journal)
			}
			if err := os.Chmod(f.home, 0o500); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = os.Chmod(f.home, 0o700) })
			if err := Preflight(f.p, f.raw, env); err == nil || !strings.Contains(err.Error(), "can't write to "+f.home) {
				t.Errorf("Preflight = %v", err)
			}
		})
	}
}
