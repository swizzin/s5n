// Package carry is what a migration snapshot takes out of a media server whose
// config is more than its state. It is the one table of those scopes (Plex and
// Jellyfin), so discovery, apply and the snapshot read one rule: the whole data
// less what the app rebuilds, or the state alone.
package carry

import (
	"fmt"
	"os"
	"path"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/space"
)

// The Plex layout, shared by the scope and the rewriter.
const (
	// PlexHomeDir is where the image keeps Plex's home.
	PlexHomeDir = "Library/Application Support/Plex Media Server"
	// PlexPrefsName is the settings file Plex rewrites on every upgrade.
	PlexPrefsName = "Preferences.xml"
	// PlexDBRel is the library database inside a Plex home.
	PlexDBRel = "Plug-in Support/Databases/com.plexapp.plugins.library.db"
)

// PlexHomeDirs are the layouts a staged config can have: the image's, the data
// directory at /config, and a Plex home one level down.
var PlexHomeDirs = []string{PlexHomeDir, "", "Plex Media Server"}

// jellyfinDB is Jellyfin 12.4's one database, under its data directory
// (src/Jellyfin.Database/Jellyfin.Database.Providers.Sqlite/SqliteDatabaseProvider.cs:66
// at v12.4: DataPath/jellyfin.db).
const jellyfinDB = "data/jellyfin.db"

// File is one file a snapshot carries, relative to the app's home.
type File struct {
	Path string
	// Required: the app cannot start on state missing this file.
	Required bool
}

// Scope is what a snapshot takes out of one app's config directory.
type Scope struct {
	// Full says the tree travels rather than the state.
	Full bool
	// Sub is the app's home under its config directory, empty when that is the
	// whole directory (Jellyfin's JELLYFIN_DATA_DIR is /config).
	Sub string
	// Files is the state a non-full carry takes, relative to Sub, when the state
	// is a list rather than the tree minus Skip.
	Files []File
	// Skip is what is not carried, relative to Sub: the part of a full carry the
	// app rebuilds, or of a minimal carry the same (Jellyfin's artwork).
	Skip []string
	// Required are files relative to Sub a snapshot must hold, for a carry that
	// is the tree minus Skip.
	Required []string
	// Note is the line a report and confirm say about what the snapshot carries.
	Note string
	// Summary is the same for the app's row.
	Summary string
	// Rebuild is the rest of a sentence: what the app builds again when the
	// snapshot carries its state alone.
	Rebuild string
}

// rule is one media server's scope and the state a check reads.
type rule struct {
	scope func(full bool) Scope
	// homes are the layouts Sub can have, the default first.
	homes []string
	// check is the state a check reads, relative to the home.
	check []string
}

// apps are the media servers whose config is more than their state.
var apps = map[string]rule{
	"plex": {
		scope: plexScope,
		homes: PlexHomeDirs,
		check: []string{
			PlexPrefsName,
			PlexDBRel,
			PlexDBRel + "-wal",
			PlexDBRel + "-shm",
			plexBlobsRel,
			plexBlobsRel + "-wal",
			plexBlobsRel + "-shm",
		},
	},
	"jellyfin": {
		scope: jellyfinScope,
		homes: []string{""},
		check: []string{jellyfinDB, jellyfinDB + "-wal", jellyfinDB + "-shm"},
	},
}

// plexBlobsRel is Plex's second library database, holding the artwork.
const plexBlobsRel = "Plug-in Support/Databases/com.plexapp.plugins.library.blobs.db"

// For is what a snapshot takes out of app's config directory, full or minimal;
// ok is false for an app whose config is its state.
func For(app string, full bool) (Scope, bool) {
	r, ok := apps[app]
	if !ok {
		return Scope{}, false
	}
	s := r.scope(full)
	s.Files = append([]File(nil), s.Files...)
	s.Skip = append([]string(nil), s.Skip...)
	s.Required = append([]string(nil), s.Required...)
	return s, true
}

// Home is where app keeps its own data under its config directory, in slash
// form: Plex's home is found by its layout, Jellyfin's is the directory itself.
func Home(app, dir string) (string, error) {
	r, ok := apps[app]
	if !ok {
		return "", fmt.Errorf("%s has no carry of its own", app)
	}
	var found []string
	for _, home := range r.homes {
		for _, f := range r.check {
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(home), filepath.FromSlash(f))); err == nil {
				found = append(found, home)
				break
			}
		}
	}
	switch len(found) {
	case 1:
		return found[0], nil
	case 0:
		return "", fmt.Errorf("%s: %s holds no %s", app, dir, r.check[0])
	default:
		return "", fmt.Errorf("%s: %s holds more than one home (%s); name one by hand", app, dir, strings.Join(found, ", "))
	}
}

// CheckFiles is the state a check reads, relative to dir, and ok is false for an
// app whose config is its state.
func CheckFiles(app, dir string) ([]string, bool) {
	r, ok := apps[app]
	if !ok {
		return nil, false
	}
	home := r.homes[0]
	if found, err := Home(app, dir); err == nil {
		home = found
	}
	names := make([]string, len(r.check))
	for i, f := range r.check {
		names[i] = path.Join(home, f)
	}
	return names, true
}

// State reports whether a path inside an app's config directory is state a check
// reads, under whichever layout the app keeps its home in.
func State(app, rel string) bool {
	r, ok := apps[app]
	if !ok || rel == "" {
		return false
	}
	for _, home := range r.homes {
		for _, f := range r.check {
			if path.Join(home, f) == rel {
				return true
			}
		}
	}
	return false
}

// Size is the bytes a full carry takes, from a walk with no reads.
func Size(app, dir string) (int64, error) {
	r, ok := apps[app]
	if !ok {
		return 0, fmt.Errorf("%s has no carry of its own", app)
	}
	home, err := Home(app, dir)
	if err != nil {
		return 0, err
	}
	return space.Size(filepath.Join(dir, filepath.FromSlash(home)), r.scope(true).Skip)
}

// plexDisposable is what a full carry leaves off: Plex rebuilds or downloads it
// again with no scan.
var plexDisposable = []string{
	"Cache",
	"Plug-in Support/Caches",
	"Codecs",
	"Logs",
	"Crash Reports",
	"Diagnostics",
	"Updates",
}

const (
	plexNoteState    = "plex: carried Preferences.xml and its databases; Plex rebuilds its metadata, artwork and thumbnails (artwork uploaded by hand is not carried)"
	plexNoteFull     = "plex: carried its whole data -- metadata, artwork, thumbnails and its databases -- except the caches, codecs, logs and crash reports Plex rebuilds or downloads again"
	plexSummaryState = "its state only: Plex builds its artwork, thumbnails and detection again"
	plexSummaryFull  = "its whole data: metadata, artwork and thumbnails"
	plexRebuild      = "Plex builds its artwork, thumbnails and detection again"
)

func plexScope(full bool) Scope {
	if !full {
		return Scope{Sub: PlexHomeDir, Files: plexState(), Note: plexNoteState, Summary: plexSummaryState, Rebuild: plexRebuild}
	}
	return Scope{Sub: PlexHomeDir, Full: true, Skip: plexDisposable, Note: plexNoteFull, Summary: plexSummaryFull, Rebuild: plexRebuild}
}

// plexState is what Plex cannot start without: its preferences, its two library
// databases and the -wal and -shm a writer leaves beside them.
func plexState() []File {
	return []File{
		{Path: PlexPrefsName, Required: true},
		{Path: PlexDBRel, Required: true},
		{Path: PlexDBRel + "-wal"},
		{Path: PlexDBRel + "-shm"},
		{Path: plexBlobsRel},
		{Path: plexBlobsRel + "-wal"},
		{Path: plexBlobsRel + "-shm"},
	}
}

// jellyfinRebuilt is what Jellyfin writes again: artwork and metadata
// (Emby.Server.Implementations/ServerApplicationPaths.cs:36 at v12.4), trickplay
// (AppBase/BaseApplicationPaths.cs:79), subtitles and attachments
// (Library/PathManager.cs:39,41); caches, logs and database backups. Playlists,
// collections, task state, plugins and root/default are user data and stay.
var jellyfinRebuilt = []string{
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

// jellyfinDisposable is what a full carry leaves off: no scan needed to have it
// again.
var jellyfinDisposable = []string{"cache", "log", "data/backups", "data/SQLiteBackups"}

const (
	jellyfinSystem       = "config/system.xml"
	jellyfinNoteState    = "jellyfin: carried its settings, users, libraries, plugins, playlists and collections; Jellyfin builds its artwork, trickplay and metadata again"
	jellyfinNoteFull     = "jellyfin: carried its whole data -- database, artwork, trickplay, plugins and playlists -- except the caches, logs and database backups Jellyfin rebuilds"
	jellyfinSummaryState = "its state only: Jellyfin builds its artwork, trickplay and metadata again"
	jellyfinSummaryFull  = "its whole data: artwork, metadata and trickplay"
	jellyfinRebuild      = "Jellyfin builds its artwork, trickplay and metadata again"
)

func jellyfinScope(full bool) Scope {
	if !full {
		return Scope{Skip: jellyfinRebuilt, Required: jellyfinRequired(), Note: jellyfinNoteState, Summary: jellyfinSummaryState, Rebuild: jellyfinRebuild}
	}
	return Scope{Full: true, Skip: jellyfinDisposable, Required: jellyfinRequired(), Note: jellyfinNoteFull, Summary: jellyfinSummaryFull, Rebuild: jellyfinRebuild}
}

// jellyfinRequired is the state Jellyfin cannot rebuild: the library and its
// users (jellyfin.db) and the settings that say the server is set up.
func jellyfinRequired() []string { return []string{jellyfinSystem, jellyfinDB} }
