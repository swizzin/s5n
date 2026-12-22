package main

// migrate_reference_test.go proves what a cutover does with a media server's bulk:
// on the host it reads from it stays there, and --export is the flag that carries it.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/archive"
	"github.com/swizzin/s5n/internal/migrate/bundle"
	"github.com/swizzin/s5n/internal/migrate/plan"
)

// hostID is the identity a read of this host records.
const hostID = "0123456789abcdef0123456789abcdef"

// referenceRead is a final read of a host that has Plex's tree on it.
func referenceRead(t *testing.T) (discoverOptions, migrationRead) {
	t.Helper()
	root := t.TempDir()
	plexSourceTree(t, root)
	p := &plan.Plan{
		Version: plan.Version,
		Source:  &plan.Source{Taken: "2026-11-30T00:00:00Z", Kinds: []string{plan.Kubernetes}},
		Apps: map[string]plan.App{
			"plex": {
				Kind: plan.Kubernetes, Source: "plex", Config: "/srv/apps/plex",
				Paths: []plan.PathRule{{From: "/srv/apps/plex", To: "/config"}},
			},
		},
	}
	return discoverOptions{Root: root, HostID: hostID}, migrationRead{plan: p, inventory: planInventory(p)}
}

// TestACutoverLeavesPlexDataOnThisHost: the default carries the state and records
// the tree where it already is, so the snapshot is megabytes and not tens of
// gigabytes.
func TestACutoverLeavesPlexDataOnThisHost(t *testing.T) {
	o, read := referenceRead(t)
	o.Out = "/snapshots/final.tar.gz"
	// A snapshot directory with nothing free: a snapshot that carries the state has
	// nothing large to write.
	o.Disk = fakeDisk{free: map[string]int64{"/snapshots": 0}}
	short, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal)
	if err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	if len(short) != 0 {
		t.Errorf("a carry by reference said %v", short)
	}
	app := read.plan.Apps["plex"]
	if app.Carry != plan.CarryReference {
		t.Fatalf("the plan carries %q of Plex, want %q", app.Carry, plan.CarryReference)
	}
	if app.Bulk == nil {
		t.Fatal("the plan records no tree, and apply would carry the state alone")
	}
	source := filepath.Join(o.Root, app.Config)
	if app.Bulk.Path != source {
		t.Errorf("the record names %s, want the source's %s", app.Bulk.Path, source)
	}
	// The artwork and the previews, and not the caches or the marker beside the
	// home: the walk is the tree a copy takes.
	if app.Bulk.Files != 2 || app.Bulk.Bytes != 9 || app.Bulk.Fingerprint == "" {
		t.Errorf("the record is %+v, want the artwork's two files, its nine bytes and a fingerprint", *app.Bulk)
	}
	if got := read.plan.Source.MachineID; got != hostID {
		t.Errorf("the plan records this host as %q, want %q", got, hostID)
	}
}

// TestExportCarriesTheBytesForAnotherMachine: a snapshot that will be applied
// elsewhere has to hold the tree itself.
func TestExportCarriesTheBytesForAnotherMachine(t *testing.T) {
	o, read := referenceRead(t)
	o.Out = "/snapshots/final.tar.gz"
	o.Export = true
	o.Disk = fakeDisk{free: map[string]int64{"/snapshots": 60 << 30}}
	if _, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal); err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	app := read.plan.Apps["plex"]
	if app.Carry != plan.CarryFull {
		t.Errorf("--export carries %q of Plex, want %q", app.Carry, plan.CarryFull)
	}
	if app.Bulk != nil {
		t.Errorf("--export recorded a tree it carries: %+v", *app.Bulk)
	}
}

// TestExportAndMinimalTogetherAreRefused: one carries everything and the other the
// state alone, so a run given both is told which flags disagree.
func TestExportAndMinimalTogetherAreRefused(t *testing.T) {
	o, read := referenceRead(t)
	o.Export, o.Minimal = true, true
	o.Disk = fakeDisk{free: map[string]int64{"/snapshots": 60 << 30}}
	_, err := decideSnapshotCarry(&read, o, "/snapshots/final.tar.gz", archive.ModeFinal)
	if err == nil {
		t.Fatal("--export --minimal decided a carry")
	}
	for _, want := range []string{"--export", "--minimal"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %s: %v", want, err)
		}
	}
}

// TestASurveyAndARehearsalRecordNoTree: a survey holds no configs, and a rehearsal
// is applied on another machine by design, so neither leaves anything behind. A
// rehearsal box is thrown away, so it carries Plex's state alone, room or not.
func TestASurveyAndARehearsalRecordNoTree(t *testing.T) {
	for _, tc := range []struct {
		name string
		mode archive.Mode
		want string
	}{
		{"survey", archive.ModeSurvey, plan.CarryFull},
		{"rehearsal", archive.ModeRehearsal, plan.CarryMinimal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o, read := referenceRead(t)
			o.Out = "/snapshots/read.tar.gz"
			o.Disk = fakeDisk{free: map[string]int64{"/snapshots": 60 << 30}}
			if _, err := decideSnapshotCarry(&read, o, o.Out, tc.mode); err != nil {
				t.Fatalf("decide the carry: %v", err)
			}
			app := read.plan.Apps["plex"]
			if app.Carry == plan.CarryReference || app.Bulk != nil {
				t.Errorf("a %s carries Plex by reference: %+v", tc.name, app)
			}
			if app.Carry != tc.want {
				t.Errorf("a %s with room carries %q of Plex, want %q", tc.name, app.Carry, tc.want)
			}
		})
	}
}

// TestAHostWithNoNameCarriesTheBytes: without an identity the record could never
// be used, so the snapshot takes the tree when it fits.
func TestAHostWithNoNameCarriesTheBytes(t *testing.T) {
	o, read := referenceRead(t)
	o.HostID = ""
	o.Out = "/snapshots/final.tar.gz"
	o.Disk = fakeDisk{free: map[string]int64{"/snapshots": 60 << 30}}
	if _, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal); err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	app := read.plan.Apps["plex"]
	if app.Carry != plan.CarryFull || app.Bulk != nil {
		t.Errorf("a host with no machine-id carries %+v, want the bytes in the snapshot", app)
	}
	if got := read.plan.Source.MachineID; got != "" {
		t.Errorf("the plan records a machine-id %q this host does not have", got)
	}
}

// TestAReferenceSnapshotHoldsTheStateOnly: the tree is not in the archive, so the
// file is the state and the record.
func TestAReferenceSnapshotHoldsTheStateOnly(t *testing.T) {
	o, read := referenceRead(t)
	o.Out = filepath.Join(t.TempDir(), "final.tar.gz")
	o.Disk = fakeDisk{free: map[string]int64{filepath.Dir(o.Out): 60 << 30}}
	o.Box = testChartVersion
	if _, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal); err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	if err := encodeRead(&read); err != nil {
		t.Fatalf("encode the read: %v", err)
	}
	if _, err := writeSnapshot(o.Out, archive.ModeFinal, o, read, nil); err != nil {
		t.Fatalf("write the snapshot: %v", err)
	}
	opened, err := bundle.Open(o.Out, filepath.Join(t.TempDir(), "open"), nil, nil)
	if err != nil {
		t.Fatalf("the snapshot does not open: %v", err)
	}
	const home = "Library/Application Support/Plex Media Server"
	state := filepath.Join(opened.Configs["plex"], filepath.FromSlash(home), "Preferences.xml")
	if _, err := os.Stat(state); err != nil {
		t.Errorf("the snapshot carries no preferences: %v", err)
	}
	for _, rel := range []string{"Metadata/Posters/poster.jpg", "Media/localhost/bif/index.bif", "Cache/PhotoTranscoder/thumb.jpg"} {
		at := filepath.Join(opened.Configs["plex"], filepath.FromSlash(home), filepath.FromSlash(rel))
		if _, err := os.Stat(at); err == nil {
			t.Errorf("the snapshot carries %s, and the tree stays on this host", rel)
		}
	}
	// The page says it once, with the size and the path, so a person reading the
	// report knows where the library is.
	note := carryLines(read.plan)
	if len(note) != 1 {
		t.Fatalf("the report has %d carry lines for one app: %v", len(note), note)
	}
	source := filepath.Join(o.Root, read.plan.Apps["plex"].Config)
	for _, want := range []string{"stays at " + source, "on this host", "9 bytes"} {
		if !strings.Contains(note[0], want) {
			t.Errorf("the report line %q does not say %q", note[0], want)
		}
	}
}

// TestThePlanSaysWhatTheSnapshotLeft: the report's apps row says where the tree is,
// so the page that travels with the snapshot names it.
func TestThePlanSaysWhatTheSnapshotLeft(t *testing.T) {
	o, read := referenceRead(t)
	o.Out = "/snapshots/final.tar.gz"
	o.Disk = fakeDisk{free: map[string]int64{"/snapshots": 60 << 30}}
	if _, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal); err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	rows := appReportRows(read.plan, nil)
	if len(rows) != 1 {
		t.Fatalf("the report has %d app rows: %+v", len(rows), rows)
	}
	joined := strings.Join(rows[0].Facts, " · ")
	source := filepath.Join(o.Root, read.plan.Apps["plex"].Config)
	for _, want := range []string{"carries its whole data", "9 bytes stays at " + source} {
		if !strings.Contains(joined, want) {
			t.Errorf("the app row %q does not say %q", joined, want)
		}
	}
}

// TestTheHostIdentityIsWhereALinuxHostWritesIt: box reads the host's own name, and
// an empty one is no name.
func TestTheHostIdentityIsWhereALinuxHostWritesIt(t *testing.T) {
	dir := t.TempDir()
	at := filepath.Join(dir, "machine-id")
	if err := os.WriteFile(at, []byte(hostID+"\n"), 0o444); err != nil {
		t.Fatal(err)
	}
	was := machineIDFiles
	machineIDFiles = []string{filepath.Join(dir, "absent"), at}
	defer func() { machineIDFiles = was }()
	if got := hostIdentity(); got != hostID {
		t.Errorf("the host's identity is %q, want %q", got, hostID)
	}
	machineIDFiles = []string{filepath.Join(dir, "absent")}
	if got := hostIdentity(); got != "" {
		t.Errorf("a host with no machine-id is named %q, want nothing", got)
	}
}
