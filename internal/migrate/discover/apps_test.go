package discover

import (
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

// TestRtorrentPortComesFromItsRC: the peer port is the one a source announced, in
// 0.16's name or the older spelling a pre-0.16 or swizzin rc holds.
func TestRtorrentPortComesFromItsRC(t *testing.T) {
	files := map[string]string{
		"rtorrent.rc": "# mine\nnetwork.listen.port.range.set = 51413-51500\n",
	}
	if port, ok, err := rtorrentPort("rtorrent", mapFiles(files), nil); err != nil || !ok || port != 51413 {
		t.Fatalf("canonical rc: port=%d ok=%v err=%v, want 51413", port, ok, err)
	}
	old := map[string]string{"rtorrent.rc": "network.port_range.set = 50000-51500\n"}
	if port, ok, err := rtorrentPort("rtorrent", mapFiles(old), nil); err != nil || !ok || port != 50000 {
		t.Fatalf("old-name rc: port=%d ok=%v err=%v, want 50000", port, ok, err)
	}
	dot := map[string]string{".rtorrent.rc": "port_range.set = 51000-51100\n"}
	if port, ok, err := rtorrentPort("rtorrent", mapFiles(dot), nil); err != nil || !ok || port != 51000 {
		t.Fatalf("dot rc: port=%d ok=%v err=%v, want 51000", port, ok, err)
	}
	if _, ok, err := rtorrentPort("rtorrent", mapFiles(map[string]string{"rtorrent.rc": "# none\n"}), nil); err != nil || ok {
		t.Fatalf("an rc naming no port answered ok=%v err=%v", ok, err)
	}
}

func TestTransmissionPortComesFromItsSettings(t *testing.T) {
	for body, want := range map[string]int{
		`{"rpc-port": 9091}`: 9091,
		`{"rpc_port": 9092}`: 9092,
	} {
		port, ok, err := transmissionPort("transmission", mapFiles(map[string]string{"settings.json": body}), nil)
		if err != nil {
			t.Fatalf("%s: %v", body, err)
		}
		if !ok || port != want {
			t.Errorf("%s: port %d (%v), want %d", body, port, ok, want)
		}
	}
	// A file with no rpc port says nothing; the caller takes the pod's ports.
	if _, ok, err := transmissionPort("transmission", mapFiles(map[string]string{"settings.json": `{"peer-port": 51413}`}), nil); err != nil || ok {
		t.Errorf("a file without rpc-port: ok %v, %v", ok, err)
	}
}

func TestTableMatchesTheChart(t *testing.T) {
	chart := filepath.Join("..", "..", "..", "charts", "s5n")
	var catalog struct {
		Apps map[string]struct {
			Instances bool `yaml:"instances"`
		} `yaml:"apps"`
	}
	raw, err := os.ReadFile(filepath.Join(chart, "catalog.yaml"))
	if err != nil {
		t.Fatalf("read the catalog: %v", err)
	}
	if err := yaml.Unmarshal(raw, &catalog); err != nil {
		t.Fatalf("parse the catalog: %v", err)
	}
	if len(catalog.Apps) == 0 {
		t.Fatal("the catalog names no apps")
	}
	workloads, err := os.ReadFile(filepath.Join(chart, "templates", "workloads.yaml"))
	if err != nil {
		t.Fatalf("read the workloads: %v", err)
	}

	var apps []string
	for name := range catalog.Apps {
		apps = append(apps, name)
	}
	sort.Strings(apps)
	for _, name := range apps {
		info, ok := catalogApps[name]
		if !ok {
			t.Errorf("%s is in the chart's catalog and discovery does not know it, so a source running it is not migrated", name)
			continue
		}
		if info.instances != catalog.Apps[name].Instances {
			t.Errorf("%s: discovery says instances %v, the catalog says %v", name, info.instances, catalog.Apps[name].Instances)
		}
		if len(info.config) == 0 {
			t.Errorf("%s: discovery knows no config directory for it", name)
			continue
		}
		// The chart's own mount is the first candidate: the others are the
		// upstream image's, for a source that ran that image unmodified.
		mount := "mountPath: " + info.config[0] + "\n"
		if !strings.Contains(string(workloads), mount) {
			t.Errorf("%s: discovery reads its config from %s, which the chart does not mount", name, info.config[0])
		}
		for _, dir := range info.scratch {
			if !strings.Contains(string(workloads), "mountPath: "+dir+"\n") {
				t.Errorf("%s: discovery maps %s onto itself as the chart's scratch directory, which the chart does not mount", name, dir)
			}
		}
	}
	for name := range catalogApps {
		if _, ok := catalog.Apps[name]; !ok {
			t.Errorf("%s is in discovery's table and not in the chart's catalog", name)
		}
	}
}

func TestSnapshotCarryIsEachMediaServersStateOrItsWholeData(t *testing.T) {
	full, ok := SnapshotCarry("plex", true)
	if !ok {
		t.Fatal("Plex's snapshot is its whole config directory whatever box is told: a full carry is a decision, not the only answer")
	}
	state, ok := SnapshotCarry("plex", false)
	if !ok {
		t.Fatal("Plex has no state-only snapshot, and a library does not always fit")
	}
	checkFullCarry(t, full)
	checkStateCarry(t, state)

	fullJellyfin, ok := SnapshotCarry("jellyfin", true)
	if !ok {
		t.Fatal("Jellyfin's snapshot is its whole config directory whatever box is told")
	}
	stateJellyfin, ok := SnapshotCarry("jellyfin", false)
	if !ok {
		t.Fatal("Jellyfin has no state-only snapshot, and its artwork does not always fit")
	}
	checkJellyfinFullCarry(t, fullJellyfin)
	checkJellyfinStateCarry(t, stateJellyfin)

	// Every other app's config is its state: an archive that trimmed one would
	// be one apply could not use.
	for app := range catalogApps {
		if app == "plex" || app == "jellyfin" {
			continue
		}
		if _, ok := SnapshotCarry(app, true); ok {
			t.Errorf("%s's snapshot has a scope of its own, and its config is its state", app)
		}
	}
	// An instance is its app's entry, so the rule is not lost when an app that
	// takes several grows one.
	if _, ok := SnapshotCarry("sonarr-4k", true); ok {
		t.Error("sonarr-4k has a scope of its own, and sonarr does not")
	}
}

// checkFullCarry is the whole-data scope: the tree, its subtree, and the caches
// it leaves out.
func checkFullCarry(t *testing.T, full Carry) {
	t.Helper()
	if !full.Full {
		t.Error("a full carry of Plex is not the tree")
	}
	// Both lists are relative to the app's own home, which Sub says where is:
	// a config mount is not a library, and Plex's is under Library/Application
	// Support in the image.
	if full.Sub != "Library/Application Support/Plex Media Server" {
		t.Errorf("a full carry's subtree is %q, want Plex's home", full.Sub)
	}
	wantSkip := []string{
		"Cache",
		"Plug-in Support/Caches",
		"Codecs",
		"Logs",
		"Crash Reports",
		"Diagnostics",
		"Updates",
	}
	if !reflect.DeepEqual(full.Skip, wantSkip) {
		t.Errorf("a full carry leaves out\n  %v\nwant\n  %v", full.Skip, wantSkip)
	}
	if len(full.Files) != 0 {
		t.Errorf("a full carry names %d files as well as the tree", len(full.Files))
	}
	for _, kept := range []string{"Metadata", "Media", "Plug-in Support/Databases"} {
		for _, left := range full.Skip {
			if left == kept || strings.HasPrefix(left, kept+"/") {
				t.Errorf("a full carry leaves out %s, which is where the artwork and the preview thumbnails are", left)
			}
		}
	}
	if !strings.Contains(full.Note, "its whole data") || !strings.HasPrefix(full.Note, "plex: ") {
		t.Errorf("the line about a full Plex carry is %q", full.Note)
	}
	if !strings.Contains(full.Summary, "its whole data") {
		t.Errorf("the confirm's row for a full Plex carry is %q", full.Summary)
	}
}

// checkStateCarry is the state-only scope: the two files Plex cannot start
// without, the companions a writer leaves, and nothing of the library.
func checkStateCarry(t *testing.T, state Carry) {
	t.Helper()
	if state.Full {
		t.Fatalf("Plex's state-only snapshot is %+v", state)
	}
	want := []CarryFile{
		{Path: "Preferences.xml", Required: true},
		{Path: "Plug-in Support/Databases/com.plexapp.plugins.library.db", Required: true},
		{Path: "Plug-in Support/Databases/com.plexapp.plugins.library.db-wal"},
		{Path: "Plug-in Support/Databases/com.plexapp.plugins.library.db-shm"},
		{Path: "Plug-in Support/Databases/com.plexapp.plugins.library.blobs.db"},
		{Path: "Plug-in Support/Databases/com.plexapp.plugins.library.blobs.db-wal"},
		{Path: "Plug-in Support/Databases/com.plexapp.plugins.library.blobs.db-shm"},
	}
	if !reflect.DeepEqual(state.Files, want) {
		t.Errorf("Plex's state-only snapshot carries\n  %v\nwant\n  %v", state.Files, want)
	}
	if len(state.Skip) != 0 {
		t.Errorf("a state-only carry leaves %v out of a tree it does not carry", state.Skip)
	}
	if !strings.HasPrefix(state.Note, "plex: carried Preferences.xml and its databases; Plex rebuilds its metadata, artwork and thumbnails (artwork uploaded by hand is not carried)") {
		t.Errorf("the line about what Plex's state-only snapshot leaves behind is %q", state.Note)
	}
	for _, dir := range []string{"Metadata", "Cache"} {
		for _, f := range state.Files {
			if strings.Contains(f.Path, dir) {
				t.Errorf("Plex's state-only snapshot carries %s, and Plex rebuilds it", f.Path)
			}
		}
	}
}

// checkJellyfinStateCarry is the state-only scope: the whole config directory
// less the artwork, caches and derived files the server builds again.
func checkJellyfinStateCarry(t *testing.T, state Carry) {
	t.Helper()
	if state.Full {
		t.Fatalf("Jellyfin's state-only snapshot is %+v", state)
	}
	if state.Sub != "" {
		t.Errorf("Jellyfin's home is its config directory, and the state's Sub is %q", state.Sub)
	}
	if len(state.Files) != 0 {
		t.Errorf("Jellyfin's state names %d files, and the rest of its config directory is state too", len(state.Files))
	}
	want := []string{
		"cache",
		"log",
		"metadata",
		"data/attachments",
		"data/trickplay",
		"data/keyframes",
		"data/subtitles",
		"data/backups",
		"data/SQLiteBackups",
	}
	if !reflect.DeepEqual(state.Skip, want) {
		t.Errorf("Jellyfin's state-only snapshot leaves out\n  %v\nwant\n  %v", state.Skip, want)
	}
	for _, kept := range []string{"config", "data/jellyfin.db", "data/playlists", "data/collections", "data/ScheduledTasks", "plugins", "root"} {
		for _, left := range state.Skip {
			if left == kept || strings.HasPrefix(kept, left+"/") {
				t.Errorf("Jellyfin's state-only snapshot leaves out %s, which is state it cannot rebuild", kept)
			}
		}
	}
	if !reflect.DeepEqual(state.Required, []string{"config/system.xml", "data/jellyfin.db"}) {
		t.Errorf("Jellyfin's state-only snapshot requires %v, want its setup and its database", state.Required)
	}
	if !strings.HasPrefix(state.Note, "jellyfin: carried its settings") {
		t.Errorf("the line about Jellyfin's state-only snapshot is %q", state.Note)
	}
	if !strings.Contains(state.Summary, "its state only") {
		t.Errorf("the confirm's row for Jellyfin's state-only snapshot is %q", state.Summary)
	}
}

// checkJellyfinFullCarry is the whole-data scope: the tree less what a scan or a
// cache rebuild makes again.
func checkJellyfinFullCarry(t *testing.T, full Carry) {
	t.Helper()
	if !full.Full {
		t.Error("a full carry of Jellyfin is not the tree")
	}
	want := []string{"cache", "log", "data/backups", "data/SQLiteBackups"}
	if !reflect.DeepEqual(full.Skip, want) {
		t.Errorf("a full carry leaves out\n  %v\nwant\n  %v", full.Skip, want)
	}
	for _, kept := range []string{"metadata", "data/trickplay", "data/playlists"} {
		for _, left := range full.Skip {
			if left == kept {
				t.Errorf("a full carry leaves out %s, which is what the room is for", left)
			}
		}
	}
	if !reflect.DeepEqual(full.Required, []string{"config/system.xml", "data/jellyfin.db"}) {
		t.Errorf("a full carry requires %v, want its setup and its database", full.Required)
	}
	if !strings.Contains(full.Note, "its whole data") || !strings.HasPrefix(full.Note, "jellyfin: ") {
		t.Errorf("the line about a full Jellyfin carry is %q", full.Note)
	}
	if !strings.Contains(full.Summary, "its whole data") {
		t.Errorf("the confirm's row for a full Jellyfin carry is %q", full.Summary)
	}
}
