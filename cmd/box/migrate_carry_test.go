package main

// migrate_carry_test.go proves how much of Plex's tree a snapshot carries.

import (
	"bytes"
	"context"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/archive"
	"github.com/swizzin/s5n/internal/migrate/bundle"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/space"
	"github.com/swizzin/s5n/internal/say"
)

// fakeDisk answers the room questions a read asks, by path: a test that needs a
// short disk names the paths that are short and how much they have.
type fakeDisk struct {
	free map[string]int64
	same map[string]bool
}

func (d fakeDisk) Free(path string) (int64, error) { return d.free[path], nil }

func (d fakeDisk) Same(a, b string) (bool, error) { return d.same[a+"\x00"+b], nil }

// carryRead is a read whose plan names Plex and Sonarr, at the paths the fixture
// tree is on.
func carryRead(t *testing.T) (discoverOptions, migrationRead) {
	t.Helper()
	root := t.TempDir()
	plexSourceTree(t, root)
	p := &plan.Plan{Version: plan.Version, Apps: map[string]plan.App{
		"plex":   {Kind: plan.Kubernetes, Source: "plex", Config: "/srv/apps/plex"},
		"sonarr": {Kind: plan.Kubernetes, Source: "sonarr", Config: "/srv/apps/sonarr"},
	}}
	return discoverOptions{Root: root, CarrySize: func(string, string) (int64, error) { return 40 << 30, nil }},
		migrationRead{plan: p}
}

// carryOf is the plan's answer for one app, and whether the read wrote one at
// all.
func carryOf(t *testing.T, read migrationRead, app string) string {
	t.Helper()
	got, ok := read.plan.Apps[app]
	if !ok {
		t.Fatalf("the plan has no %s", app)
	}
	return got.Carry
}

func TestCarryTakesTheWholeDataWhenThereIsRoom(t *testing.T) {
	o, read := carryRead(t)
	o.Out = "/snapshots/final.tar.gz"
	o.Disk = fakeDisk{free: map[string]int64{"/snapshots": 60 << 30}}
	short, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal)
	if err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	if len(short) != 0 {
		t.Errorf("a run with room said %v", short)
	}
	if got := carryOf(t, read, "plex"); got != plan.CarryFull {
		t.Errorf("the plan carries %q of Plex, want %q", got, plan.CarryFull)
	}
	if got := carryOf(t, read, "sonarr"); got != "" {
		t.Errorf("the plan says sonarr's carry is %q, and its config is its state", got)
	}
}

func TestCarryFallsBackToTheStateWhenTheSnapshotCannotHoldTheTree(t *testing.T) {
	o, read := carryRead(t)
	o.Out = "/snapshots/final.tar.gz"
	o.Disk = fakeDisk{free: map[string]int64{"/snapshots": 12 << 30}}
	short, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal)
	if err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	if got := carryOf(t, read, "plex"); got != plan.CarryMinimal {
		t.Errorf("the plan carries %q of Plex with 12 GiB free and 40 GiB to carry, want %q", got, plan.CarryMinimal)
	}
	if len(short) != 1 {
		t.Fatalf("the read said %v, want one line about Plex", short)
	}
	for _, want := range []string{"plex:", "needs 44.0 GiB", "12.0 GiB is free at /snapshots", "carried its state"} {
		if !strings.Contains(short[0], want) {
			t.Errorf("the line does not say %q: %s", want, short[0])
		}
	}
}

func TestCarryCountsBothCopiesOnTheHostThatIsBothEnds(t *testing.T) {
	o, read := carryRead(t)
	o.Out = "/snapshots/final.tar.gz"
	o.TargetConfig = "/seedbox/config"
	o.Disk = fakeDisk{
		free: map[string]int64{"/snapshots": 60 << 30, "/seedbox/config": 60 << 30},
		same: map[string]bool{"/snapshots\x00/seedbox/config": true},
	}
	short, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal)
	if err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	if got := carryOf(t, read, "plex"); got != plan.CarryMinimal {
		t.Errorf("the plan carries %q of Plex with room for one copy of two, want %q", got, plan.CarryMinimal)
	}
	if len(short) != 1 || !strings.Contains(short[0], "free at /snapshots") {
		t.Errorf("a run that carried the state for room said %v, want the numbers naming the one filesystem", short)
	}
	// With room for both, it travels: the same disk, twice the room.
	o.Disk = fakeDisk{
		free: map[string]int64{"/snapshots": 120 << 30, "/seedbox/config": 120 << 30},
		same: map[string]bool{"/snapshots\x00/seedbox/config": true},
	}
	read.plan.Apps["plex"] = plan.App{Kind: plan.Kubernetes, Source: "plex", Config: "/srv/apps/plex"}
	if _, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal); err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	if got := carryOf(t, read, "plex"); got != plan.CarryFull {
		t.Errorf("the plan carries %q of Plex with room for both copies, want %q", got, plan.CarryFull)
	}
}

func TestCarryFallsBackWhenTheTargetCannotHoldTheCopy(t *testing.T) {
	o, read := carryRead(t)
	o.Out = "/snapshots/final.tar.gz"
	o.TargetConfig = "/seedbox/config"
	o.Disk = fakeDisk{
		free: map[string]int64{"/snapshots": 60 << 30, "/seedbox/config": 4 << 30},
		same: map[string]bool{"/snapshots\x00/seedbox/config": false},
	}
	if _, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal); err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	if got := carryOf(t, read, "plex"); got != plan.CarryMinimal {
		t.Errorf("the plan carries %q of Plex with 4 GiB at the config root and 40 GiB to carry, want %q", got, plan.CarryMinimal)
	}
}

func TestMinimalIsTheOperatorsChoiceAndIsNeverSized(t *testing.T) {
	o, read := carryRead(t)
	o.Out = "/snapshots/final.tar.gz"
	o.Minimal = true
	sized := false
	o.CarrySize = func(string, string) (int64, error) {
		sized = true
		return 1, nil
	}
	o.Disk = fakeDisk{free: map[string]int64{"/snapshots": 1 << 40}}
	if _, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal); err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	if sized {
		t.Error("--minimal sized a tree it will not carry")
	}
	if got := carryOf(t, read, "plex"); got != plan.CarryMinimal {
		t.Errorf("the plan carries %q of Plex with --minimal, want %q", got, plan.CarryMinimal)
	}
}

func TestASurveySettlesThePlanWithoutMeasuringAnything(t *testing.T) {
	o, read := carryRead(t)
	o.Out = "/snapshots/survey.tar.gz"
	o.CarrySize = func(string, string) (int64, error) {
		t.Error("a survey sized a tree it does not carry")
		return 0, nil
	}
	o.Disk = fakeDisk{free: map[string]int64{"/snapshots": 0}}
	if _, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeSurvey); err != nil {
		t.Fatalf("decide the carry: %v", err)
	}
	if got := carryOf(t, read, "plex"); got != plan.CarryFull {
		t.Errorf("the plan carries %q of Plex, and a survey has not asked the disk", got)
	}
}

func TestTheDecisionFollowsThePlansCarryIntoTheSnapshot(t *testing.T) {
	if plan.CarryFull == plan.CarryMinimal {
		t.Fatal("the plan's two carries are one value")
	}
	// The space decision itself is internal/migrate/space's: this is the wiring
	// between the two, over the same answers.
	need := (40 << 30) + space.Margin(40<<30)
	if v := space.Choose(40<<30, []space.Place{{Path: "/snapshots", Free: need}}); !v.Fits() {
		t.Errorf("a disk with exactly the margin free did not fit: %+v", v)
	}
}

// mediaPlan is a plan naming the given apps, each with the config path a fixture
// tree uses.
func mediaPlan(t *testing.T, apps ...string) *plan.Plan {
	t.Helper()
	p := &plan.Plan{Version: plan.Version, Apps: map[string]plan.App{}}
	for _, name := range apps {
		p.Apps[name] = plan.App{Kind: plan.Kubernetes, Source: name, Config: "/srv/apps/" + name}
	}
	return p
}

// TestMinimalCoversEveryMediaServerInThePlan: the flag applies to each media
// server the plan names, and to nothing else.
func TestMinimalCoversEveryMediaServerInThePlan(t *testing.T) {
	for _, tc := range []struct {
		name string
		apps []string
		want map[string]string
	}{
		{"only Plex", []string{"plex"}, map[string]string{"plex": plan.CarryMinimal}},
		{"only Jellyfin", []string{"jellyfin"}, map[string]string{"jellyfin": plan.CarryMinimal}},
		{"both", []string{"plex", "jellyfin"}, map[string]string{"plex": plan.CarryMinimal, "jellyfin": plan.CarryMinimal}},
		{"neither", []string{"sonarr"}, map[string]string{"sonarr": ""}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			o := discoverOptions{Root: t.TempDir(), Minimal: true}
			read := migrationRead{plan: mediaPlan(t, tc.apps...)}
			if _, err := decideSnapshotCarry(&read, o, "/snapshots/final.tar.gz", archive.ModeFinal); err != nil {
				t.Fatalf("decide the carry: %v", err)
			}
			for app, want := range tc.want {
				if got := read.plan.Apps[app].Carry; got != want {
					t.Errorf("the plan carries %q of %s with --minimal, want %q", got, app, want)
				}
			}
		})
	}
}

// TestPlexMinimalIsTheOldNameForMinimal: the alias takes the same decision and
// says what it is.
func TestPlexMinimalIsTheOldNameForMinimal(t *testing.T) {
	carries := func(o discoverOptions) map[string]string {
		t.Helper()
		read := migrationRead{plan: mediaPlan(t, "plex", "jellyfin", "sonarr")}
		var said bytes.Buffer
		o.settleMinimal(&say.Plain{W: &said})
		o.CarrySize = func(string, string) (int64, error) { return 1, nil }
		o.Disk = fakeDisk{free: map[string]int64{"/snapshots": 1 << 40}}
		o.Out = "/snapshots/final.tar.gz"
		if _, err := decideSnapshotCarry(&read, o, o.Out, archive.ModeFinal); err != nil {
			t.Fatalf("decide the carry: %v", err)
		}
		if o.PlexMinimal && !strings.Contains(said.String(), "--plex-minimal is the old name for --minimal") {
			t.Errorf("--plex-minimal said %q, and it has to say it is the old name", said.String())
		}
		out := map[string]string{}
		for name, app := range read.plan.Apps {
			out[name] = app.Carry
		}
		return out
	}
	plain := carries(discoverOptions{Minimal: true})
	alias := carries(discoverOptions{PlexMinimal: true})
	if len(plain) != len(alias) {
		t.Fatalf("--minimal decided %v, --plex-minimal %v", plain, alias)
	}
	for app, want := range plain {
		if alias[app] != want {
			t.Errorf("--minimal carries %q of %s and --plex-minimal %q, want the same", want, app, alias[app])
		}
	}
}

// TestPlexMinimalSaysItsNameWhenDiscoverRuns: the line reaches the screen of the
// command, not only the flag's own decision.
func TestPlexMinimalSaysItsNameWhenDiscoverRuns(t *testing.T) {
	manifests, root := discoverySource(t)
	o := readOf(t)
	o.Out, o.FromDir, o.Root, o.PlexMinimal = filepath.Join(t.TempDir(), "source.tar.gz"), manifests, root, true
	var said bytes.Buffer
	if _, err := migrateDiscover(context.Background(), o, &say.Plain{W: &said}); err != nil {
		t.Fatalf("discover --plex-minimal: %v", err)
	}
	if !strings.Contains(said.String(), "--plex-minimal is the old name for --minimal") {
		t.Errorf("discover --plex-minimal said %q, want a line saying it is the old name", said.String())
	}
}

// jellyfinSourceTree builds the config directory the pinned Jellyfin image keeps:
// state under config/, data/ and plugins/, and the artwork, caches and derived
// files the server builds again. Every name and byte is synthetic.
func jellyfinSourceTree(t *testing.T, root string) {
	t.Helper()
	dir := filepath.Join(root, "srv", "apps", "jellyfin")
	for rel, body := range map[string]string{
		".jellyfin-data":                       "marker\n",
		"config/system.xml":                    "<ServerConfiguration><IsStartupWizardCompleted>true</IsStartupWizardCompleted></ServerConfiguration>\n",
		"config/network.xml":                   "<NetworkConfiguration/>\n",
		"config/encoding.xml":                  "<EncodingOptions/>\n",
		"config/users/abc/preferences.xml":     "<UserPreference/>\n",
		"config/ScheduledTasks/tasks.json":     "[]\n",
		"data/jellyfin.db":                     "sqlite\n",
		"data/jellyfin.db-wal":                 "wal\n",
		"data/jellyfin.db-shm":                 "shm\n",
		"data/playlists/mine.m3u":              "#EXTM3U\n",
		"data/collections/boxset/boxset.xml":   "<Item/>\n",
		"data/ScheduledTasks/last-run.json":    "{}\n",
		"data/camerauploads/upload.jpg":        "jpeg\n",
		"plugins/Catalog/metadata.json":        "{}\n",
		"plugins/configurations/Plugin.xml":    "<PluginConfiguration/>\n",
		"root/default/Movies/options.xml":      "<LibraryOptions/>\n",
		"metadata/library/abc/poster.jpg":      "jpeg\n",
		"data/trickplay/ab/abc/0.jpg":          "jpeg\n",
		"data/subtitles/ab/abc/0.srt":          "srt\n",
		"data/attachments/ab/abc/font.ttf":     "font\n",
		"data/backups/20260101_jellyfin.db":    "sqlite\n",
		"data/SQLiteBackups/20260101_jelly.db": "sqlite\n",
		"cache/transcodes/0001.mkv":            "cache\n",
		"log/jellyfin.log":                     "log\n",
	} {
		at := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(at), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(at, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
}

// TestTheJellyfinMinimalCarryHoldsItsStateAndNotItsArtwork: the snapshot's copy of
// a Jellyfin config is exactly the files it cannot rebuild.
func TestTheJellyfinMinimalCarryHoldsItsStateAndNotItsArtwork(t *testing.T) {
	root := t.TempDir()
	jellyfinSourceTree(t, root)
	p, err := plan.Parse([]byte(`version: 2
apps:
  jellyfin:
    kind: kubernetes
    source: jellyfin
    config: /srv/apps/jellyfin
    carry: minimal
    paths: []
`))
	if err != nil {
		t.Fatalf("the fixture plan: %v", err)
	}
	path := filepath.Join(t.TempDir(), "final.tar.gz")
	read := migrationRead{plan: p, text: "plan: the read\n"}
	if err := encodeRead(&read); err != nil {
		t.Fatalf("encode the read: %v", err)
	}
	o := discoverOptions{Root: root, Box: testChartVersion}
	if _, err := writeSnapshot(path, archive.ModeFinal, o, read, nil); err != nil {
		t.Fatalf("write the snapshot: %v", err)
	}
	opened, err := bundle.Open(path, filepath.Join(t.TempDir(), "open"), nil, nil)
	if err != nil {
		t.Fatalf("the snapshot does not open: %v", err)
	}
	config := opened.Configs["jellyfin"]
	want := map[string]bool{
		".jellyfin-data":                     true,
		"config/system.xml":                  true,
		"config/network.xml":                 true,
		"config/encoding.xml":                true,
		"config/users/abc/preferences.xml":   true,
		"config/ScheduledTasks/tasks.json":   true,
		"data/jellyfin.db":                   true,
		"data/jellyfin.db-wal":               true,
		"data/jellyfin.db-shm":               true,
		"data/playlists/mine.m3u":            true,
		"data/collections/boxset/boxset.xml": true,
		"data/ScheduledTasks/last-run.json":  true,
		"data/camerauploads/upload.jpg":      true,
		"plugins/Catalog/metadata.json":      true,
		"plugins/configurations/Plugin.xml":  true,
		"root/default/Movies/options.xml":    true,
	}
	got := map[string]bool{}
	err = filepath.WalkDir(config, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(config, p)
		if err != nil {
			return err
		}
		got[filepath.ToSlash(rel)] = true
		return nil
	})
	if err != nil {
		t.Fatalf("walk the snapshot's Jellyfin config: %v", err)
	}
	for rel := range want {
		if !got[rel] {
			t.Errorf("the snapshot carries no %s, which Jellyfin cannot rebuild", rel)
		}
	}
	for rel := range got {
		if !want[rel] {
			t.Errorf("the snapshot carries %s, which the minimal carry leaves out", rel)
		}
	}
}

// TestAJellyfinSnapshotWithoutItsDatabaseIsRefused: a minimal carry is the state
// the server cannot rebuild, so a source missing it is a refusal, not a snapshot
// that starts a fresh library.
func TestAJellyfinSnapshotWithoutItsDatabaseIsRefused(t *testing.T) {
	root := t.TempDir()
	jellyfinSourceTree(t, root)
	if err := os.Remove(filepath.Join(root, "srv", "apps", "jellyfin", "data", "jellyfin.db")); err != nil {
		t.Fatal(err)
	}
	p, err := plan.Parse([]byte(`version: 2
apps:
  jellyfin:
    kind: kubernetes
    source: jellyfin
    config: /srv/apps/jellyfin
    carry: minimal
    paths: []
`))
	if err != nil {
		t.Fatalf("the fixture plan: %v", err)
	}
	path := filepath.Join(t.TempDir(), "final.tar.gz")
	read := migrationRead{plan: p, text: "plan: the read\n"}
	if err := encodeRead(&read); err != nil {
		t.Fatalf("encode the read: %v", err)
	}
	o := discoverOptions{Root: root, Box: testChartVersion}
	_, err = writeSnapshot(path, archive.ModeFinal, o, read, nil)
	if err == nil || !strings.Contains(err.Error(), "data/jellyfin.db") {
		t.Fatalf("a snapshot without Jellyfin's database was written: %v", err)
	}
	if _, statErr := os.Stat(path); !os.IsNotExist(statErr) {
		t.Errorf("the refused snapshot left %s behind", path)
	}
}
