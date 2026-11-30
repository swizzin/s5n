package apply

// reference_test.go is the other end of a cutover that left Plex's bulk where it
// read it: apply copies the tree from that directory when this host still has it,
// and carries the state alone when it does not.

import (
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/migrate/carry"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/space"
)

// referenceHost is the machine-id a fixture records and the run it applies on.
const referenceHost = "0123456789abcdef0123456789abcdef"

// plexReference is a same-host cutover as apply reads it: Plex's source directory
// still on the host, a snapshot holding its state alone, and a plan recording the
// bulk there.
func plexReference(t *testing.T) (Env, *plan.Plan, []byte) {
	t.Helper()
	root := t.TempDir()
	source := filepath.Join(root, "source", "plex")
	extract := filepath.Join(root, "snapshot", "config", "plex")
	const home = "Library/Application Support/Plex Media Server"
	state := map[string]string{
		"Preferences.xml": `<Preferences MachineIdentifier="synthetic-machine"/>` + "\n",
		"Plug-in Support/Databases/com.plexapp.plugins.library.db": "sqlite\n",
	}
	bulk := map[string]string{
		"Metadata/Posters/poster.jpg":   strings.Repeat("j", 4096),
		"Media/localhost/bif/index.bif": strings.Repeat("b", 4096),
	}
	write := func(dir string, files map[string]string) {
		t.Helper()
		for rel, body := range files {
			at := filepath.Join(dir, filepath.FromSlash(home), filepath.FromSlash(rel))
			if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(at, []byte(body), 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	write(source, state)
	write(source, bulk)
	// What the snapshot carries is the state, which the run extracts whole.
	write(extract, state)
	// A cache beside them, which neither the snapshot nor the copy takes.
	cache := filepath.Join(source, filepath.FromSlash(home), "Cache", "PhotoTranscoder")
	if err := os.MkdirAll(cache, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cache, "thumb.jpg"), []byte("cache\n"), 0o600); err != nil {
		t.Fatal(err)
	}

	tree, err := carry.Bulk("plex", source)
	if err != nil {
		t.Fatalf("the fixture's bulk: %v", err)
	}
	p := &plan.Plan{
		Version: plan.Version,
		Source: &plan.Source{
			Taken:     "2026-11-30T00:00:00Z",
			Kinds:     []string{plan.Kubernetes},
			MachineID: referenceHost,
		},
		Apps: map[string]plan.App{
			"plex": {
				Kind:   plan.Kubernetes,
				Source: "plex",
				Config: source,
				Carry:  plan.CarryReference,
				Bulk: &plan.Reference{
					Path:        source,
					Bytes:       tree.Bytes,
					Files:       tree.Files,
					Fingerprint: tree.Fingerprint,
				},
				Paths: []plan.PathRule{{From: source, To: "/config"}},
			},
		},
	}
	raw, err := yaml.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	p, err = plan.Parse(raw)
	if err != nil {
		t.Fatalf("the fixture plan: %v", err)
	}
	configRoot := filepath.Join(root, "seedbox", "config")
	if err := os.MkdirAll(configRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	env := Env{
		ConfigRoot: configRoot,
		Configs:    filepath.Join(root, "snapshot", "config"),
		Catalog:    []string{"plex"},
		PUID:       os.Geteuid(),
		PGID:       os.Getegid(),
		HostID:     referenceHost,
		Disk:       shortDisk{free: 1 << 40},
		Targets:    map[string]rewrite.Endpoint{"plex": {Host: "plex", Port: 32400}},
		Enabled:    func(string) bool { return false },
		Confirm:    func(Summary) (bool, error) { return true, nil },
		Values:     &fakeValues{},
		Run: func(context.Context, string, []string, []byte) ([]byte, error) {
			return []byte("@end|1\n"), nil
		},
	}
	return env, p, raw
}

// runPlex runs one migration and returns Plex's row as the confirm showed it.
func runPlex(t *testing.T, env Env, p *plan.Plan, raw []byte) InstanceSummary {
	t.Helper()
	var shown Summary
	env.Confirm = func(s Summary) (bool, error) {
		shown = s
		return true, nil
	}
	if _, err := Run(context.Background(), p, raw, env); err != nil {
		t.Fatalf("apply: %v", err)
	}
	for _, in := range shown.Instances {
		if in.App == "plex" {
			return in
		}
	}
	t.Fatalf("the summary has no plex row: %+v", shown.Instances)
	return InstanceSummary{}
}

// TestTheBulkIsCopiedFromTheDirectoryTheSnapshotLeftItIn: a same-host migration
// never writes the library into the snapshot, so apply copies it from the source
// directory, and the source is only ever read.
func TestTheBulkIsCopiedFromTheDirectoryTheSnapshotLeftItIn(t *testing.T) {
	env, p, raw := plexReference(t)
	app := p.Apps["plex"]
	source := app.Bulk.Path
	const home = "Library/Application Support/Plex Media Server"
	before, err := os.Stat(filepath.Join(source, filepath.FromSlash(home), "Metadata", "Posters", "poster.jpg"))
	if err != nil {
		t.Fatal(err)
	}

	row := runPlex(t, env, p, raw)
	if !carriedFile(t, env, "Metadata/Posters/poster.jpg") {
		t.Fatal("the run did not copy the artwork the snapshot left on this host")
	}
	if !carriedFile(t, env, "Media/localhost/bif/index.bif") {
		t.Error("the run copied the posters and not the previews")
	}
	if carriedFile(t, env, "Cache/PhotoTranscoder/thumb.jpg") {
		t.Error("the run copied a cache Plex rebuilds")
	}
	if row.Staged.Files != app.Bulk.Files+2 {
		t.Errorf("the row counts %d files, want the tree's %d and the state's two", row.Staged.Files, app.Bulk.Files)
	}
	// The source is the way back: nothing about it changed.
	after, err := os.Stat(filepath.Join(source, filepath.FromSlash(home), "Metadata", "Posters", "poster.jpg"))
	if err != nil {
		t.Fatalf("the run removed a file from the source: %v", err)
	}
	if before.Size() != after.Size() || !before.ModTime().Equal(after.ModTime()) {
		t.Error("the run wrote to the source directory it copied")
	}
	// The confirm says what it copies and where from, because the tree is not in
	// the snapshot the operator carried here.
	for _, want := range []string{"its whole data", "copied from " + source, "on this host"} {
		if !strings.Contains(row.Carry, want) {
			t.Errorf("the row says it carries %q, want it to say %q", row.Carry, want)
		}
	}
	if row.Short != "" {
		t.Errorf("a run that copied the tree says it fell short: %q", row.Short)
	}
}

// TestACopyFromThisHostIsWhatTheQuestionPromised: the pass before an install
// counts the tree the plan records without copying it, and the run after it copies
// exactly that.
func TestACopyFromThisHostIsWhatTheQuestionPromised(t *testing.T) {
	env, p, raw := plexReference(t)
	// What the snapshot holds of Plex: the state, which the fake counts the way the
	// verifying pass counts an archive.
	var stateFiles, stateBytes int64
	if err := filepath.WalkDir(filepath.Join(env.Configs, "plex"), func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		info, err := d.Info()
		stateFiles++
		stateBytes += info.Size()
		return err
	}); err != nil {
		t.Fatal(err)
	}
	env.Bulk = &fakeBulk{files: stateFiles, bytes: stateBytes, whole: false}
	agreed, err := Survey(context.Background(), p, raw, env)
	if err != nil {
		t.Fatalf("survey: %v", err)
	}
	row := agreed.Instances[0]
	if row.Staged.Files != p.Apps["plex"].Bulk.Files+2 {
		t.Errorf("the pre-install pass counts %+v, want the recorded tree and the state", row.Staged)
	}
	if !strings.Contains(row.Carry, "copied from") {
		t.Errorf("the pre-install row says it carries %q", row.Carry)
	}
	var shown Summary
	env.Confirm = func(s Summary) (bool, error) {
		shown = s
		return true, nil
	}
	if _, err := Run(context.Background(), p, raw, env); err != nil {
		t.Fatalf("apply: %v", err)
	}
	if why := shown.Holds(agreed); why != "" {
		t.Errorf("the run does not hold what the question promised: %s", why)
	}
	if len(shown.Carried) != 1 || !strings.Contains(shown.Carried[0].Note, "was copied from "+p.Apps["plex"].Bulk.Path+" on this host") {
		t.Errorf("the page does not say the tree was copied from where the snapshot left it: %+v", shown.Carried)
	}
}

// TestTheRecordedSizeIsWhatTheRoomIsCheckedAgainst: the numbers are the record's,
// not a walk of a tree the run is about to copy.
func TestTheRecordedSizeIsWhatTheRoomIsCheckedAgainst(t *testing.T) {
	env, p, raw := plexReference(t)
	rec := p.Apps["plex"].Bulk
	// The margin the carry leaves is space.Choose's, so the tree and nothing else
	// beside it is short.
	env.Disk = shortDisk{free: rec.Bytes}
	row := runPlex(t, env, p, raw)
	if row.Short == "" || !strings.Contains(row.Short, "needs") {
		t.Errorf("a config root with the tree's bytes and no room beside it did not say so: %+v", row)
	}
	env, p, raw = plexReference(t)
	env.Disk = shortDisk{free: rec.Bytes + space.Margin(rec.Bytes)}
	if _, artwork := stagedPlex(t, env, p, raw); !artwork {
		t.Error("a config root with the tree and its margin free did not copy the tree")
	}
}

// TestAMissingSourceFallsBackToTheStateAndSaysWhatWasMissing: the directory a
// snapshot recorded is gone, and the run says which one rather than starting Plex
// on an empty thumbnails tree silently.
func TestAMissingSourceFallsBackToTheStateAndSaysWhatWasMissing(t *testing.T) {
	env, p, raw := plexReference(t)
	source := p.Apps["plex"].Bulk.Path
	if err := os.RemoveAll(source); err != nil {
		t.Fatal(err)
	}
	row := runPlex(t, env, p, raw)
	if carriedFile(t, env, "Metadata/Posters/poster.jpg") {
		t.Error("the run copied artwork from a directory that is gone")
	}
	if !carriedFile(t, env, "Preferences.xml") {
		t.Error("the run did not stage the state the snapshot carries")
	}
	for _, want := range []string{source, "gone", "carrying its state alone", "Plex builds its artwork, thumbnails and detection again"} {
		if !strings.Contains(row.Short, want) {
			t.Errorf("the row says %q, want it to say %q", row.Short, want)
		}
	}
	if !strings.Contains(row.Carry, "its state only") {
		t.Errorf("the row says it carries %q", row.Carry)
	}
}

// TestAChangedTreeFallsBackToTheState: the same path holding another tree is not
// the one the snapshot recorded, so it is not copied.
func TestAChangedTreeFallsBackToTheState(t *testing.T) {
	env, p, raw := plexReference(t)
	source := p.Apps["plex"].Bulk.Path
	poster := filepath.Join(source, "Library/Application Support/Plex Media Server", "Metadata", "Posters", "poster.jpg")
	if err := os.WriteFile(poster, []byte("a newer cover\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	row := runPlex(t, env, p, raw)
	if carriedFile(t, env, "Metadata/Posters/poster.jpg") {
		t.Error("the run copied a tree that is not the one the snapshot recorded")
	}
	for _, want := range []string{source, "not the tree the snapshot recorded", "carrying its state alone"} {
		if !strings.Contains(row.Short, want) {
			t.Errorf("the row says %q, want it to say %q", row.Short, want)
		}
	}
}

// TestAnotherHostNeverCopiesItsOwnDirectory: a stale directory at the same path on
// another machine is another tree, whatever it looks like.
func TestAnotherHostNeverCopiesItsOwnDirectory(t *testing.T) {
	env, p, raw := plexReference(t)
	env.HostID = "fedcba9876543210fedcba9876543210"
	row := runPlex(t, env, p, raw)
	if carriedFile(t, env, "Metadata/Posters/poster.jpg") {
		t.Error("the run copied a tree recorded on another host")
	}
	for _, want := range []string{p.Apps["plex"].Bulk.Path, "another host", "carrying its state alone"} {
		if !strings.Contains(row.Short, want) {
			t.Errorf("the row says %q, want it to say %q", row.Short, want)
		}
	}
}

// TestAHostThatCannotNameItselfNeverCopies: a machine-id box cannot read is no
// identity, so the reference is not one either.
func TestAHostThatCannotNameItselfNeverCopies(t *testing.T) {
	env, p, raw := plexReference(t)
	env.HostID = ""
	row := runPlex(t, env, p, raw)
	if carriedFile(t, env, "Metadata/Posters/poster.jpg") {
		t.Error("a host that cannot name itself copied a tree by reference")
	}
	for _, want := range []string{"no machine-id", p.Apps["plex"].Bulk.Path, "carrying its state alone"} {
		if !strings.Contains(row.Short, want) {
			t.Errorf("the row says %q, want it to say %q", row.Short, want)
		}
	}
}

// TestASnapshotThatNamesNoHostNeverCopies: a plan without the identity of the host
// its tree is on is a record nothing can be checked against.
func TestASnapshotThatNamesNoHostNeverCopies(t *testing.T) {
	env, p, _ := plexReference(t)
	p.Source.MachineID = ""
	raw, err := yaml.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	row := runPlex(t, env, p, raw)
	if carriedFile(t, env, "Metadata/Posters/poster.jpg") {
		t.Error("the run copied a tree no host vouches for")
	}
	if !strings.Contains(row.Short, "does not name the host") {
		t.Errorf("the row says %q, want it to say the snapshot names no host", row.Short)
	}
}

// TestASourceThatIsNoLongerAPlexHomeFallsBack: the path is there and holds
// something else, which is not a tree to copy into Plex's config.
func TestASourceThatIsNoLongerAPlexHomeFallsBack(t *testing.T) {
	env, p, raw := plexReference(t)
	source := p.Apps["plex"].Bulk.Path
	if err := os.RemoveAll(filepath.Join(source, "Library")); err != nil {
		t.Fatal(err)
	}
	row := runPlex(t, env, p, raw)
	if carriedFile(t, env, "Metadata/Posters/poster.jpg") {
		t.Error("the run copied a directory that holds no Plex home")
	}
	for _, want := range []string{source, "is not the tree the snapshot recorded", "holds no", "carrying its state alone"} {
		if !strings.Contains(row.Short, want) {
			t.Errorf("the row says %q, want it to say %q", row.Short, want)
		}
	}
}

// TestACopyKeepsTheSourceTheWayItWas: the times of the tree are not touched, so a
// second run of the same plan finds the same tree.
func TestACopyKeepsTheSourceTheWayItWas(t *testing.T) {
	env, p, _ := plexReference(t)
	source := p.Apps["plex"].Bulk.Path
	at := time.Date(2026, time.November, 1, 9, 0, 0, 0, time.UTC)
	poster := filepath.Join(source, "Library/Application Support/Plex Media Server", "Metadata", "Posters", "poster.jpg")
	if err := os.Chtimes(poster, at, at); err != nil {
		t.Fatal(err)
	}
	tree, err := carry.Bulk("plex", source)
	if err != nil {
		t.Fatal(err)
	}
	app := p.Apps["plex"]
	app.Bulk.Bytes, app.Bulk.Files, app.Bulk.Fingerprint = tree.Bytes, tree.Files, tree.Fingerprint
	p.Apps["plex"] = app
	raw, err := yaml.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	if _, artwork := stagedPlex(t, env, p, raw); !artwork {
		t.Fatal("the run did not copy a tree it had just walked")
	}
	after, err := os.Stat(poster)
	if err != nil {
		t.Fatal(err)
	}
	if !after.ModTime().Equal(at) {
		t.Errorf("the copy changed the source's time to %s, want %s", after.ModTime(), at)
	}
}
