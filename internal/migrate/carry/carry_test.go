package carry

import (
	"os"
	"path"
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// plexTree writes a Plex config directory as the image makes one: state, the
// library, and the caches.
func plexTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, filepath.FromSlash(PlexHomeDir))
	for rel, body := range map[string]string{
		PlexPrefsName:                                "<Preferences/>\n",
		PlexDBRel:                                    "sqlite\n",
		PlexDBRel + "-wal":                           "wal\n",
		plexBlobsRel:                                 "sqlite\n",
		"Metadata/Posters/poster.jpg":                "jpeg\n",
		"Media/localhost/bif/index.bif":              "bif\n",
		"Plug-in Support/Caches/c.bin":               "cache\n",
		"Cache/PhotoTranscoder/thumb.jpg":            "jpeg\n",
		"Logs/Plex Media Server.log":                 "log\n",
		"Crash Reports/crash.dmp":                    "dmp\n",
		"Updates/update.bin":                         "update\n",
		"Codecs/lib.dll":                             "codec\n",
		"Diagnostics/health.txt":                     "diag\n",
		"Plug-in Support/Databases/schema-notes":     "notes\n",
		"Plug-in Support/Data/agent/preferences.ini": "ini\n",
	} {
		full := filepath.Join(home, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// TestSizeIsTheTreeAFullCarryWouldTake: the tree minus the caches.
func TestSizeIsTheTreeAFullCarryWouldTake(t *testing.T) {
	dir := plexTree(t)
	got, err := Size("plex", dir)
	if err != nil {
		t.Fatalf("size %s: %v", dir, err)
	}
	// What a full carry writes: prefs, databases and -wal, artwork, .bif
	// thumbnails, agent data and schema notes.
	want := int64(len("<Preferences/>\n") + len("sqlite\n")*2 + len("wal\n") +
		len("jpeg\n") + len("bif\n") + len("notes\n") + len("ini\n"))
	if got != want {
		t.Errorf("a full carry of the tree is %d bytes, want %d: the caches, codecs, logs and crash reports are not part of it", got, want)
	}
}

// TestSizeOfADirectoryPlexIsNotIn: no Plex home is a refusal, not a size of zero.
func TestSizeOfADirectoryPlexIsNotIn(t *testing.T) {
	if _, err := Size("plex", t.TempDir()); err == nil {
		t.Fatal("sizing a directory that holds no Plex home was answered")
	}
}

// TestSnapshotNamesWhatIsDisposableAndWhy: the tree less what Plex rebuilds, and
// the state with its sentence.
func TestPlexScopeNamesWhatIsDisposableAndWhy(t *testing.T) {
	full, _ := For("plex", true)
	if !full.Full || len(full.Files) != 0 || len(full.Skip) == 0 {
		t.Fatalf("a full carry is %+v, want the tree and what it leaves out", full)
	}
	if !reflect.DeepEqual(full.Skip, plexDisposable) {
		t.Errorf("a full carry leaves out\n  %v\nwant\n  %v", full.Skip, plexDisposable)
	}
	state, _ := For("plex", false)
	if full.Note == state.Note || full.Summary == state.Summary {
		t.Error("the two scopes are described the same way")
	}
}

// TestBulkIsTheTreeAMinimalCarryLeavesBehind: a snapshot that carries the state
// leaves the rest on the host, and the rest is what a full carry takes that the
// state does not.
func TestBulkIsTheTreeAMinimalCarryLeavesBehind(t *testing.T) {
	dir := plexTree(t)
	tree, err := Bulk("plex", dir)
	if err != nil {
		t.Fatalf("the bulk of %s: %v", dir, err)
	}
	if tree.Dir != dir || tree.Sub != PlexHomeDir {
		t.Errorf("the bulk is %q under %q, want %q under %q", tree.Sub, tree.Dir, PlexHomeDir, dir)
	}
	// What the state does not take: the artwork, the thumbnails, the agent data
	// and the files beside the databases. Not the caches, never a database.
	want := []string{
		"Metadata/Posters/poster.jpg",
		"Media/localhost/bif/index.bif",
		"Plug-in Support/Databases/schema-notes",
		"Plug-in Support/Data/agent/preferences.ini",
	}
	var bytes int64
	for _, rel := range want {
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(PlexHomeDir), filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		bytes += info.Size()
	}
	if tree.Files != int64(len(want)) || tree.Bytes != bytes {
		t.Errorf("the bulk is %d files and %d bytes, want %d and %d: the state travels in the snapshot and the caches are Plex's own",
			tree.Files, tree.Bytes, len(want), bytes)
	}
}

// TestTheBulkOfAJellyfinConfigIsItsArtwork: a minimal carry that is a tree less
// what the server rebuilds leaves exactly that difference behind.
func TestTheBulkOfAJellyfinConfigIsItsArtwork(t *testing.T) {
	dir := jellyfinTree(t)
	tree, err := Bulk("jellyfin", dir)
	if err != nil {
		t.Fatalf("the bulk of %s: %v", dir, err)
	}
	var want int64
	for _, rel := range []string{
		"metadata/library/abc/poster.jpg",
		"data/trickplay/ab/abc/0.jpg",
		"data/subtitles/ab/abc/0.srt",
		"data/attachments/ab/abc/font.ttf",
	} {
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		want += info.Size()
	}
	if tree.Files != 4 || tree.Bytes != want {
		t.Errorf("Jellyfin's bulk is %d files and %d bytes, want 4 and %d: the settings, the database and the caches travel or stay, and the artwork is the bulk",
			tree.Files, tree.Bytes, want)
	}
}

// TestTheFingerprintFollowsTheTreeItWalked: the fingerprint is a cheap answer to
// "is this still the tree that was recorded", so it has to notice what a copy
// would carry and nothing else.
func TestTheFingerprintFollowsTheTreeItWalked(t *testing.T) {
	dir := plexTree(t)
	first, err := Bulk("plex", dir)
	if err != nil {
		t.Fatal(err)
	}
	again, err := Bulk("plex", dir)
	if err != nil {
		t.Fatal(err)
	}
	if !first.Same(again) {
		t.Errorf("two walks of one tree differ: %q and %q", first.Fingerprint, again.Fingerprint)
	}
	if first.Same(Tree{Fingerprint: first.Fingerprint}) {
		t.Error("a walk of nothing is the same tree as the bulk")
	}
	home := filepath.Join(dir, filepath.FromSlash(PlexHomeDir))
	// A file the snapshot left behind, rewritten: another tree.
	poster := filepath.Join(home, "Metadata", "Posters", "poster.jpg")
	if err := os.WriteFile(poster, []byte("another cover\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	changed, err := Bulk("plex", dir)
	if err != nil {
		t.Fatal(err)
	}
	if first.Same(changed) {
		t.Error("a rewritten poster is the same tree")
	}
	// The same bytes and a new time is a new file to a copy too.
	at := time.Date(2026, time.November, 30, 12, 0, 0, 0, time.UTC)
	if err := os.Chtimes(poster, at, at); err != nil {
		t.Fatal(err)
	}
	touched, err := Bulk("plex", dir)
	if err != nil {
		t.Fatal(err)
	}
	if changed.Same(touched) {
		t.Error("a file given another time is the same tree")
	}
	// A cache Plex rewrites whenever it likes is not the tree a copy reads.
	if err := os.WriteFile(filepath.Join(home, "Cache", "PhotoTranscoder", "thumb.jpg"), []byte("newer\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, "Logs", "Plex Media Server.log"), []byte("another line\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	after, err := Bulk("plex", dir)
	if err != nil {
		t.Fatal(err)
	}
	if !touched.Same(after) {
		t.Error("a cache and a log the snapshot never carries changed the bulk's fingerprint")
	}
	// One more file in the tree.
	if err := os.WriteFile(filepath.Join(home, "Metadata", "Posters", "second.jpg"), []byte("jpeg\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	grown, err := Bulk("plex", dir)
	if err != nil {
		t.Fatal(err)
	}
	if after.Files+1 != grown.Files || after.Same(grown) {
		t.Errorf("a new poster is %d files, want %d, and another tree", grown.Files, after.Files+1)
	}
}

// TestABulkOfADirectoryTheAppIsNotIn: no home is a refusal, not an empty tree.
func TestABulkOfADirectoryTheAppIsNotIn(t *testing.T) {
	if _, err := Bulk("plex", t.TempDir()); err == nil {
		t.Fatal("the bulk of a directory holding no Plex home was answered")
	}
	if _, err := Bulk("sonarr", t.TempDir()); err == nil {
		t.Fatal("the bulk of an app whose config is its state was answered")
	}
}

// jellyfinTree is a Jellyfin /config as the pinned image keeps it: the settings
// and database it cannot rebuild, and the artwork and caches it can.
func jellyfinTree(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for rel, body := range map[string]string{
		".jellyfin-data":                       "marker\n",
		"config/system.xml":                    "<ServerConfiguration/>\n",
		"config/network.xml":                   "<NetworkConfiguration/>\n",
		"config/users/abc/preferences.xml":     "<UserPreference/>\n",
		"config/ScheduledTasks/tasks.json":     "[]\n",
		"data/jellyfin.db":                     "sqlite\n",
		"data/jellyfin.db-wal":                 "wal\n",
		"data/playlists/mine.m3u":              "#EXTM3U\n",
		"data/collections/boxset/boxset.xml":   "<Item/>\n",
		"data/ScheduledTasks/last-run.json":    "{}\n",
		"plugins/configurations/Plugin.xml":    "<PluginConfiguration/>\n",
		"root/default/Movies/options.xml":      "<LibraryOptions/>\n",
		"metadata/library/abc/poster.jpg":      "jpeg\n",
		"data/trickplay/ab/abc/0.jpg":          "jpeg\n",
		"data/subtitles/ab/abc/0.srt":          "srt\n",
		"data/attachments/ab/abc/font.ttf":     "font\n",
		"data/backups/20260101_jellyfin.db":    "sqlite\n",
		"data/SQLiteBackups/20260101_jelly.db": "sqlite\n",
		"cache/transcodes/x.mkv":               "cache\n",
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
	return dir
}

// TestJellyfinSizeLeavesOutWhatItRebuilds: a full carry's bytes are the state and
// the artwork, never the caches, logs, trickplay or extracted files.
func TestJellyfinSizeLeavesOutWhatItRebuilds(t *testing.T) {
	dir := jellyfinTree(t)
	got, err := Size("jellyfin", dir)
	if err != nil {
		t.Fatalf("size %s: %v", dir, err)
	}
	var want int64
	for _, rel := range []string{
		".jellyfin-data", "config/system.xml", "config/network.xml",
		"config/users/abc/preferences.xml", "config/ScheduledTasks/tasks.json",
		"data/jellyfin.db", "data/jellyfin.db-wal", "data/playlists/mine.m3u",
		"data/collections/boxset/boxset.xml", "data/ScheduledTasks/last-run.json",
		"plugins/configurations/Plugin.xml", "root/default/Movies/options.xml",
		"metadata/library/abc/poster.jpg", "data/trickplay/ab/abc/0.jpg",
		"data/subtitles/ab/abc/0.srt", "data/attachments/ab/abc/font.ttf",
	} {
		info, err := os.Stat(filepath.Join(dir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatal(err)
		}
		want += info.Size()
	}
	if got != want {
		t.Errorf("a full carry of Jellyfin's tree is %d bytes, want %d: the caches, logs and database backups are not part of it", got, want)
	}
}

// TestStateIsWhatACheckReads: the database, under the layout the app keeps it in.
func TestStateIsWhatACheckReads(t *testing.T) {
	if !State("jellyfin", "data/jellyfin.db") || !State("jellyfin", "data/jellyfin.db-wal") {
		t.Error("Jellyfin's state does not name its database")
	}
	if State("jellyfin", "metadata/library/abc/poster.jpg") {
		t.Error("Jellyfin's state names artwork, and a check reads no artwork")
	}
	if !State("plex", filepath.ToSlash(filepath.Join(PlexHomeDir, PlexPrefsName))) {
		t.Error("Plex's state does not name its preferences under its image layout")
	}
	if !State("plex", PlexPrefsName) {
		t.Error("Plex's state does not name its preferences at the mount's top")
	}
	if State("sonarr", "sonarr.db") {
		t.Error("sonarr's config is its state, and it has no trimmed carry")
	}
}

// TestCheckFilesAreRelativeToTheConfigDirectory: the names a check stages.
func TestCheckFilesAreRelativeToTheConfigDirectory(t *testing.T) {
	dir := plexTree(t)
	names, ok := CheckFiles("plex", dir)
	if !ok {
		t.Fatal("Plex has no check state")
	}
	home := PlexHomeDir
	want := []string{
		path.Join(home, PlexPrefsName),
		path.Join(home, PlexDBRel),
		path.Join(home, PlexDBRel+"-wal"),
		path.Join(home, PlexDBRel+"-shm"),
		path.Join(home, plexBlobsRel),
		path.Join(home, plexBlobsRel+"-wal"),
		path.Join(home, plexBlobsRel+"-shm"),
	}
	if !reflect.DeepEqual(names, want) {
		t.Errorf("Plex's check files are\n  %v\nwant\n  %v", names, want)
	}

	jellyfin := jellyfinTree(t)
	names, ok = CheckFiles("jellyfin", jellyfin)
	if !ok {
		t.Fatal("Jellyfin has no check state")
	}
	if !reflect.DeepEqual(names, []string{"data/jellyfin.db", "data/jellyfin.db-wal", "data/jellyfin.db-shm"}) {
		t.Errorf("Jellyfin's check files are %v", names)
	}
}
