// Package carry is what a migration snapshot takes out of a media server whose
// config is more than its state. It is the one table of those scopes (Plex and
// Jellyfin), so discovery, apply and the snapshot read one rule: the whole data
// less what the app rebuilds, or the state alone.
package carry

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"time"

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

// Tree is what a walk of one directory found, without reading a file of it: the
// bulk a snapshot can leave where it read it.
type Tree struct {
	// Dir is the app's config directory, Sub its home inside it, in slash form.
	Dir, Sub string
	// Files and Bytes are what a copy of the bulk writes.
	Files, Bytes int64
	// Fingerprint is the tree's identity: one digest per entry over its relative
	// path, size and modification time, summed so the walk holds one number
	// rather than a million paths to sort. A tree that changed is another tree.
	Fingerprint string
}

// Same reports whether two walks of one path found the same tree.
func (t Tree) Same(u Tree) bool {
	return t.Files == u.Files && t.Bytes == u.Bytes && t.Fingerprint != "" && t.Fingerprint == u.Fingerprint
}

// Left is what a snapshot carrying an app's state leaves on the host: the tree a
// copy of the bulk takes, as the walk and the copy both need it.
type Left struct {
	// Sub is where the app keeps its own data under its config directory, in
	// slash form, empty when that is the whole directory.
	Sub string
	// Rebuild are the directories the app makes again, relative to Sub: nothing
	// enters them.
	Rebuild []string
	// State are the files the snapshot carries itself, relative to Sub.
	State []string
	// Only, when not empty, are the only directories of Sub the bulk is in: a
	// minimal carry that is a tree less Skip leaves just those behind.
	Only []string
}

// Leftover is what a snapshot carrying app's state leaves at dir, for the walk that
// records it and the copy that reads it back.
func Leftover(app, dir string) (Left, error) {
	r, ok := apps[app]
	if !ok {
		return Left{}, fmt.Errorf("%s has no carry of its own", app)
	}
	home, err := Home(app, dir)
	if err != nil {
		return Left{}, err
	}
	full, minimal := r.scope(true), r.scope(false)
	left := Left{Sub: home, Rebuild: append([]string(nil), full.Skip...)}
	// The bulk is what a full carry takes that a minimal one does not, so the walk
	// is pruned both ways: what the app rebuilds is never counted, and a minimal
	// carry that is a tree less Skip leaves only those directories behind.
	rebuild := make(map[string]bool, len(full.Skip))
	for _, d := range full.Skip {
		rebuild[d] = true
	}
	if len(minimal.Files) == 0 {
		for _, d := range minimal.Skip {
			if !rebuild[d] {
				left.Only = append(left.Only, d)
			}
		}
	}
	for _, f := range minimal.Files {
		left.State = append(left.State, f.Path)
	}
	sort.Strings(left.Rebuild)
	sort.Strings(left.State)
	sort.Strings(left.Only)
	return left, nil
}

// Bulk walks app's config directory for the tree a snapshot leaves on the host
// when it carries the state alone: everything a full carry takes that a minimal
// one does not. It stats every entry and reads none of them, because a real
// library's artwork is tens of gigabytes of bytes nobody needs to checksum.
func Bulk(app, dir string) (Tree, error) {
	left, err := Leftover(app, dir)
	if err != nil {
		return Tree{}, err
	}
	t := Tree{Dir: dir, Sub: left.Sub}
	rebuild := make(map[string]bool, len(left.Rebuild))
	for _, d := range left.Rebuild {
		rebuild[d] = true
	}
	state := make(map[string]bool, len(left.State))
	for _, f := range left.State {
		state[f] = true
	}
	var only map[string]bool
	if len(left.Only) > 0 {
		only = make(map[string]bool, len(left.Only))
		for _, d := range left.Only {
			only[d] = true
		}
	}
	root := filepath.Join(dir, filepath.FromSlash(left.Sub))
	fold := &fingerprint{}
	err = filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			if p != root && errors.Is(err, fs.ErrNotExist) {
				// An app writing its settings through a temporary file makes one.
				return nil
			}
			return err
		}
		rel, err := filepath.Rel(root, p)
		if err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		if rel == "." {
			return nil
		}
		if only != nil && !withinAny(rel, only) {
			return leave(d)
		}
		if rebuild[rel] {
			return leave(d)
		}
		if !d.Type().IsRegular() || state[rel] {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				return nil
			}
			return err
		}
		t.Files++
		t.Bytes += info.Size()
		fold.add(rel, info.Size(), info.ModTime())
		return nil
	})
	if err != nil {
		return Tree{}, fmt.Errorf("walk %s: %w", root, err)
	}
	t.Fingerprint = fold.String()
	return t, nil
}

// withinAny reports whether rel is one of dirs, inside one, or a directory above
// one: the entries of a walk that reach a directory the bulk is in.
func withinAny(rel string, dirs map[string]bool) bool {
	if dirs[rel] {
		return true
	}
	for d := range dirs {
		if strings.HasPrefix(rel, d+"/") || strings.HasPrefix(d, rel+"/") {
			return true
		}
	}
	return false
}

// leave does not enter a directory a walk leaves out.
func leave(d fs.DirEntry) error {
	if d.IsDir() {
		return filepath.SkipDir
	}
	return nil
}

// fingerprint is one tree's running identity: the sum, byte by byte, of one
// sha256 per entry. Summing is what makes the walk's order irrelevant without
// keeping the paths, and a multiset of (path, size, time) has no repeats.
type fingerprint struct{ sum [sha256.Size]byte }

func (f *fingerprint) add(rel string, size int64, mtime time.Time) {
	line := fmt.Sprintf("%s\x00%d\x00%d", rel, size, mtime.UnixNano())
	digest := sha256.Sum256([]byte(line))
	carry := 0
	for i := len(f.sum) - 1; i >= 0; i-- {
		v := int(f.sum[i]) + int(digest[i]) + carry
		f.sum[i] = byte(v)
		carry = v >> 8
	}
}

func (f *fingerprint) String() string { return hex.EncodeToString(f.sum[:]) }

// RefNote is the line a read's report says about an app whose whole data a snapshot
// left where it read it: what the snapshot carries, and where the rest stays.
func RefNote(app, path string, bytes int64) string {
	return fmt.Sprintf("%s: carried %s; its whole data (%s) stays at %s on this host, and the run that applies this snapshot here copies it from there",
		app, statePhrase(app), space.Human(bytes), path)
}

// RefSummary is the confirm's phrase for the same: what it copies, from where.
func RefSummary(path string, bytes int64) string {
	return fmt.Sprintf("its whole data, %s copied from %s on this host", space.Human(bytes), path)
}

// CopiedNote is the line a run's own report says about an app whose bulk it copied
// from the directory the snapshot recorded, on this host.
func CopiedNote(app, path string, bytes int64) string {
	return fmt.Sprintf("%s: carried %s; its whole data (%s) was copied from %s on this host",
		app, statePhrase(app), space.Human(bytes), path)
}

// statePhrase is what a snapshot carries of an app whose tree stays on the host.
func statePhrase(app string) string {
	switch app {
	case "plex":
		return "Preferences.xml and its databases"
	case "jellyfin":
		return "its settings, users, libraries, plugins, playlists and collections"
	}
	return "its state"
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
