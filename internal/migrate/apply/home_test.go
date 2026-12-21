package apply

// home_test.go drives the one move a Syncthing source needs and no other app
// does: its folders are directories in its home, beside the config directory the
// snapshot carries, and the run renames them into the data root. A rename is the
// only move that keeps a folder's own files, so nothing here copies, and
// everything a rename cannot do is a preflight refusal naming the command.

import (
	"context"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

// homeFixture is a Syncthing source's home and an installed seedbox's two roots,
// with the plan that connects them.
type homeFixture struct {
	t          *testing.T
	root       string
	configRoot string
	dataRoot   string
	configs    string
	// home is the source image's home on this host: the folders are its
	// directories, and config.xml is in the config directory under it.
	home string
	doc  string
}

func newHomeFixture(t *testing.T) *homeFixture {
	t.Helper()
	root := t.TempDir()
	f := &homeFixture{
		t:          t,
		root:       root,
		configRoot: filepath.Join(root, "config"),
		dataRoot:   filepath.Join(root, "data"),
		configs:    filepath.Join(root, "snapshot", "config"),
		home:       filepath.Join(root, "source", "syncthing"),
	}
	for _, dir := range []string{
		f.configRoot,
		filepath.Join(f.dataRoot, "downloads"),
		filepath.Join(f.dataRoot, "media"),
		filepath.Join(f.configs, "syncthing"),
		filepath.Join(f.home, "Ace"),
		filepath.Join(f.home, "Switch Games"),
		filepath.Join(f.home, "left-alone"),
	} {
		if err := os.MkdirAll(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	writeFile(t, filepath.Join(f.home, "Ace", "ace.mkv"), "a folder the source kept in its home", 0o644)
	writeFile(t, filepath.Join(f.home, "Switch Games", "switch.mkv"), "a folder whose name holds a space", 0o644)
	writeFile(t, filepath.Join(f.home, "left-alone", "kept.txt"), "a directory no folder uses", 0o644)
	writeFile(t, filepath.Join(f.configs, "syncthing", "config.xml"), `<?xml version="1.0" encoding="utf-8"?>
<configuration version="52">
    <folder id="ace" label="Ace" path="~/Ace" type="sendreceive"></folder>
    <folder id="switch" label="Switch Games" path="~/Switch Games" type="sendreceive"></folder>
</configuration>
`, 0o600)
	writeFile(t, filepath.Join(f.configs, "syncthing", "cert.pem"), "the device's certificate", 0o600)
	writeFile(t, filepath.Join(f.configs, "syncthing", "key.pem"), "the device's key", 0o600)
	f.doc = fmt.Sprintf(`version: 2
data:
  root: %s
  downloads: downloads
  media: media
apps:
  syncthing:
    kind: kubernetes
    source: syncthing
    config: %s
    home: /var/syncthing
    homeHost: %s
    ports: [8384]
    paths:
      - from: /var/syncthing/config
        to: /config
      - from: /var/syncthing/Ace
        to: /data/sync/Ace
      - from: /var/syncthing/Switch Games
        to: /data/sync/Switch Games
`, f.dataRoot, filepath.Join(f.home, "config"), f.home)
	return f
}

func (f *homeFixture) plan() (*plan.Plan, []byte) {
	f.t.Helper()
	p, err := plan.Parse([]byte(f.doc))
	if err != nil {
		f.t.Fatalf("parse the fixture plan: %v", err)
	}
	return p, []byte(f.doc)
}

func (f *homeFixture) env(values *fakeValues, ask confirmFunc) Env {
	return Env{
		ConfigRoot:  f.configRoot,
		DataRoot:    f.dataRoot,
		Configs:     f.configs,
		JournalPath: filepath.Join(f.root, "journal.json"),
		PUID:        os.Geteuid(),
		PGID:        os.Getegid(),
		Targets:     map[string]rewrite.Endpoint{"syncthing": {Host: "syncthing", Port: 8384}},
		Enabled:     func(string) bool { return false },
		Values:      values,
		Confirm:     ask,
		Catalog:     []string{"syncthing"},
	}
}

// The folders move by a rename after the source stops: each is at its place under
// the data root, the source's directories are gone, and a directory no folder
// uses was never touched.
func TestRunRenamesTheFoldersOutOfItsHome(t *testing.T) {
	f := newHomeFixture(t)
	p, raw := f.plan()
	values := &fakeValues{}
	var shown Summary
	res, err := Run(context.Background(), p, raw, f.env(values, yes(t, &shown)))
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	for _, pair := range [][2]string{
		{filepath.Join(f.dataRoot, "sync", "Ace", "ace.mkv"), "a folder the source kept in its home"},
		{filepath.Join(f.dataRoot, "sync", "Switch Games", "switch.mkv"), "a folder whose name holds a space"},
	} {
		got, err := os.ReadFile(pair[0])
		if err != nil || string(got) != pair[1] {
			t.Errorf("%s: %q, %v; want %q", pair[0], got, err, pair[1])
		}
	}
	if exists(filepath.Join(f.home, "Ace")) || exists(filepath.Join(f.home, "Switch Games")) {
		t.Error("a folder the run renamed is still in the source's home")
	}
	if !exists(filepath.Join(f.home, "left-alone", "kept.txt")) {
		t.Error("a directory no folder uses was moved or removed")
	}
	if len(res.Renamed) != 2 {
		t.Errorf("renamed %v, want both folders", res.Renamed)
	}
	want := []string{"sync/Ace", "sync/Switch Games"}
	st, err := loadState(anchorFor(t, f.configRoot), stateName(PlanID(raw)))
	if err != nil {
		t.Fatalf("read the state: %v", err)
	}
	if got := st.Renamed; strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("the record says %v, want %v", got, want)
	}
	wantRows := []string{"~/Ace to /data/sync/Ace", "~/Switch Games to /data/sync/Switch Games"}
	if strings.Join(shown.HomeRenames, ",") != strings.Join(wantRows, ",") {
		t.Errorf("the summary names %v, want %v", shown.HomeRenames, wantRows)
	}
	page := shown.Report("final", "/snapshots/final.tar.gz", time.Time{}, "0.0.0-test").Text()
	for _, want := range []string{"~/Ace → /data/sync/Ace", "~/Switch Games → /data/sync/Switch Games", "renamed"} {
		if !strings.Contains(page, want) {
			t.Errorf("the run's page does not hold %q:\n%s", want, page)
		}
	}
	// The staged config was rewritten onto the box's path, and the run is a no-op
	// the second time: the source's names are gone by design.
	cfg, err := os.ReadFile(filepath.Join(f.configRoot, "syncthing", "config.xml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(cfg), `path="/data/sync/Ace"`) || strings.Contains(string(cfg), `path="~/`) {
		t.Errorf("the moved config is not the rewritten one:\n%s", cfg)
	}
	again, err := Run(context.Background(), p, raw, f.env(values, yes(t, &shown)))
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if !again.Done {
		t.Error("the second run moved the folders again instead of finding the plan applied")
	}
}

// A source tree that is not a directory here is a refusal before the first write,
// naming the folder and where it was meant to land.
func TestPreflightNamesAFolderThatIsNotThere(t *testing.T) {
	f := newHomeFixture(t)
	p, raw := f.plan()
	if err := os.RemoveAll(filepath.Join(f.home, "Ace")); err != nil {
		t.Fatal(err)
	}
	err := Preflight(p, raw, f.env(&fakeValues{}, yes(t, &Summary{})))
	if err == nil {
		t.Fatal("preflight accepted a plan whose folder is not on this host")
	}
	for _, want := range []string{filepath.Join(f.home, "Ace"), "not a directory", "Ace", "/data/sync/Ace"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
	if exists(filepath.Join(f.dataRoot, "sync")) {
		t.Error("a refused preflight made the data root's sync directory")
	}
}

// A target holding a file is the operator's data: the rename would land on it, so
// the refusal names both sides and what to move.
func TestPreflightRefusesANonEmptyFolderTarget(t *testing.T) {
	f := newHomeFixture(t)
	p, raw := f.plan()
	writeFile(t, filepath.Join(f.dataRoot, "sync", "Ace", "operator.mkv"), "someone's file", 0o644)
	err := Preflight(p, raw, f.env(&fakeValues{}, yes(t, &Summary{})))
	if err == nil {
		t.Fatal("preflight accepted a target that already holds a file")
	}
	for _, want := range []string{"already exists and is not empty", filepath.Join(f.dataRoot, "sync", "Ace"), filepath.Join(f.home, "Ace")} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
}

// A folder on another filesystem cannot move by rename: the refusal names both
// paths and the mv the operator runs, spaces quoted.
func TestPreflightRefusesAFolderOnAnotherFilesystem(t *testing.T) {
	f := newHomeFixture(t)
	p, raw := f.plan()
	restore := differentFilesystem
	differentFilesystem = func(_, _ fs.FileInfo) bool { return true }
	t.Cleanup(func() { differentFilesystem = restore })
	err := Preflight(p, raw, f.env(&fakeValues{}, yes(t, &Summary{})))
	if err == nil {
		t.Fatal("preflight accepted a folder on another filesystem")
	}
	for _, want := range []string{
		"different filesystems",
		filepath.Join(f.home, "Switch Games"),
		filepath.Join(f.dataRoot, "sync", "Switch Games"),
		"$ mkdir -p '" + filepath.Join(f.dataRoot, "sync") + "'",
		"$ mv '" + filepath.Join(f.home, "Switch Games") + "' '" + filepath.Join(f.dataRoot, "sync", "Switch Games") + "'",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not hold %q: %v", want, err)
		}
	}
}

// A folder the operator moved with the printed command is where the plan says it
// goes: preflight accepts it, and the run records it as done rather than refusing
// a source directory it has already moved.
func TestPreflightAcceptsAFolderMovedByHand(t *testing.T) {
	f := newHomeFixture(t)
	p, raw := f.plan()
	if err := os.MkdirAll(filepath.Join(f.dataRoot, "sync"), 0o755); err != nil {
		t.Fatal(err)
	}
	for _, folder := range []string{"Ace", "Switch Games"} {
		if err := os.Rename(filepath.Join(f.home, folder), filepath.Join(f.dataRoot, "sync", folder)); err != nil {
			t.Fatal(err)
		}
	}
	if err := Preflight(p, raw, f.env(&fakeValues{}, yes(t, &Summary{}))); err != nil {
		t.Fatalf("preflight refused a folder already at its target: %v", err)
	}
	values := &fakeValues{}
	var shown Summary
	res, err := Run(context.Background(), p, raw, f.env(values, yes(t, &shown)))
	if err != nil {
		t.Fatalf("run after the operator's mv: %v", err)
	}
	if len(res.Renamed) != 0 {
		t.Errorf("the run renamed %v, and the folders were already where it wanted them", res.Renamed)
	}
	st, err := loadState(anchorFor(t, f.configRoot), stateName(PlanID(raw)))
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sync/Ace", "sync/Switch Games"}
	if strings.Join(st.Renamed, ",") != strings.Join(want, ",") {
		t.Errorf("the record says %v, want the folders it found done: %v", st.Renamed, want)
	}
}

// A rehearsal renames nothing, and its page says what the real run would do.
func TestRehearsalRenamesNoFolder(t *testing.T) {
	f := newHomeFixture(t)
	p, raw := f.plan()
	env := f.env(&fakeValues{}, func(s Summary) (bool, error) { return true, nil })
	env.Rehearsal = true
	// A rehearsal moves no data, so it needs no data root.
	env.DataRoot = ""
	env.ConfigRoot = filepath.Join(f.root, "rehearsal-config")
	if err := os.MkdirAll(env.ConfigRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if _, err := Run(context.Background(), p, raw, env); err != nil {
		t.Fatalf("rehearsal: %v", err)
	}
	if !exists(filepath.Join(f.home, "Ace", "ace.mkv")) {
		t.Error("a rehearsal renamed a folder")
	}
	if exists(filepath.Join(f.dataRoot, "sync")) {
		t.Error("a rehearsal made the data root's sync directory")
	}
}

// A folder an earlier run moved keeps its owner: a 145 GiB tree is not chowned,
// so the run reports the owner and the operator decides.
func TestAMovedFolderKeepsItsOwnerOrSaysSo(t *testing.T) {
	if got := ownerNote(1000, 1000, 1000, 1000, "/data/sync/Ace"); got != "" {
		t.Errorf("a folder owned by the box's user is reported: %q", got)
	}
	got := ownerNote(1000, 1000, 2000, 2000, "/data/sync/Ace")
	for _, want := range []string{"/data/sync/Ace", "1000:1000", "2000:2000"} {
		if !strings.Contains(got, want) {
			t.Errorf("the note does not name %q: %s", want, got)
		}
	}
}
