package navidrome

import (
	"context"
	"database/sql"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

func rewriterFor() rewrite.Rewriter {
	r, ok := rewrite.For("navidrome")
	if !ok {
		panic("no rewriter registered for navidrome")
	}
	return r
}

// fixtureDB is the schema and the migrations 0.65.0 ran, so the rewrite runs
// against the pinned tag's own columns rather than a table this package made up.
// The rows are removed: tests add their own.
const fixtureDB = "testdata/navidrome-0.65.0.db"

// schemaVersion is the last migration 0.65.0 carries
// (db/migrations/20261127164354_keep_old_default_album_pid.go): a fixture behind
// it would prove a schema no box ships.
const schemaVersion = "20261127164354"

// planFor: the source's music root under /music, becoming the chart's
// /data/media/music, with a subdirectory of it moved somewhere else and one mapped
// out of the library altogether. Paths are invented.
func planFor(t *testing.T) *plan.Plan {
	t.Helper()
	p, err := plan.Parse([]byte(`version: 2
apps:
  navidrome:
    kind: kubernetes
    source: navidrome
    config: /srv/apps/navidrome
    namespace: media
    ports: [4533]
    paths:
      - from: /music
        to: /data/media/music
      # A rule that moves a directory inside the library: a track stored relative to
      # the root has to be resolved, rewritten and made relative again.
      - from: /music/Box Sets
        to: /data/media/music/Sets
      # A rule that takes a directory out of the music tree: a relative path cannot
      # name it afterwards, so the row is left and counted.
      - from: /music/Films
        to: /data/media/films
      # What discovery writes on a second run, when the tree already sits where box
      # wants it: a rewriter's own work has to read as covered, or the Write after a
      # Check stops on the Check's own output.
      - from: /data/media/music
        to: /data/media/music
`))
	if err != nil {
		t.Fatalf("parse plan: %v", err)
	}
	return p
}

// stage copies the fixture into a temp config directory, as apply does.
func stage(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	data, err := os.ReadFile(fixtureDB)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, dbFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// exec runs one statement against the staged database.
func exec(t *testing.T, dir, stmt string, args ...any) {
	t.Helper()
	db, err := sqlitedb.OpenReadWrite(context.Background(), filepath.Join(dir, dbFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(context.Background(), stmt, args...); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
}

// query reads one string from the staged database.
func query(t *testing.T, dir, stmt string, args ...any) string {
	t.Helper()
	db, err := sqlitedb.OpenReadOnly(context.Background(), filepath.Join(dir, dbFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var out sql.NullString
	if err := db.QueryRowContext(context.Background(), stmt, args...).Scan(&out); err != nil {
		t.Fatalf("%s: %v", stmt, err)
	}
	return out.String
}

// The names the fixture's rows carry, so an assertion reads as a claim about them.
const (
	userID     = "user-1"
	albumID    = "album-1"
	trackID    = "track-1"
	boxSetID   = "track-2"
	filmID     = "track-3"
	playlistID = "playlist-1"
)

// seed writes one of everything the rewriter reads, plus the user state it must
// leave alone: a starred track played three times, and a playlist with its owner
// and one track. The tracks are stored the way 0.65.0 stores them, relative to the
// library root; the playlist's file and the artwork's backing file are whole paths.
func seed(t *testing.T, dir string) {
	t.Helper()
	exec(t, dir, `INSERT INTO library (id, name, path, remote_path) VALUES (1, 'Music Library', '/music', '')`)
	exec(t, dir, `INSERT INTO "user" (id, user_name, name, password, is_admin, created_at, updated_at) VALUES (?, 'alice', 'alice', '__NAVIDROME_AUTOGEN__x', 1, current_timestamp, current_timestamp)`, userID)
	exec(t, dir, `INSERT INTO album (id, name, album_artist, embed_art_path, library_id) VALUES (?, 'Album', 'Artist', 'Artist/Album/01 Track.flac', 1)`, albumID)
	exec(t, dir, `INSERT INTO media_file (id, path, title, album_id, library_id) VALUES (?, 'Artist/Album/01 Track.flac', 'Track', ?, 1)`, trackID, albumID)
	exec(t, dir, `INSERT INTO media_file (id, path, title, album_id, library_id) VALUES (?, 'Box Sets/02 Other.flac', 'Other', ?, 1)`, boxSetID, albumID)
	exec(t, dir, `INSERT INTO media_file (id, path, title, album_id, library_id) VALUES (?, 'Films/03 Elsewhere.mkv', 'Elsewhere', ?, 1)`, filmID, albumID)
	exec(t, dir, `INSERT INTO annotation (user_id, item_id, item_type, play_count, starred) VALUES (?, ?, 'media_file', 3, 1)`, userID, trackID)
	exec(t, dir, `INSERT INTO playlist (id, name, path, sync, owner_id) VALUES (?, 'Mix', '/music/Playlists/mix.m3u', 1, ?)`, playlistID, userID)
	exec(t, dir, `INSERT INTO playlist_tracks (id, playlist_id, media_file_id) VALUES (1, ?, ?)`, playlistID, trackID)
	exec(t, dir, `INSERT INTO item_artwork (item_kind, item_id, image_type, hash, source, source_path) VALUES ('album', ?, 'primary', 'abc', 'folder', '/music/Artist/Album/cover.jpg')`, albumID)
}

func TestTheFixtureIsThePinnedTagsSchema(t *testing.T) {
	dir := stage(t)
	db, err := sqlitedb.OpenReadOnly(context.Background(), filepath.Join(dir, dbFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var version string
	if err := db.QueryRowContext(context.Background(), "SELECT max(version_id) FROM goose_db_version").Scan(&version); err != nil {
		t.Fatalf("read the fixture's migrations: %v", err)
	}
	if version != schemaVersion {
		t.Fatalf("the fixture is at migration %s, want %s: regenerate it with the pinned image", version, schemaVersion)
	}
}

func TestCheckReportsThePathsThatMoveAndWritesNothing(t *testing.T) {
	dir := stage(t)
	seed(t, dir)
	before := query(t, dir, `SELECT path FROM media_file WHERE id = ?`, boxSetID)

	rep, err := rewriterFor().Check(context.Background(), rewrite.Input{App: "navidrome", Dir: dir, Plan: planFor(t)})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	got := map[string]int{}
	for _, c := range rep.Changes {
		if c.File != dbFile {
			t.Errorf("change in %q, want %s", c.File, dbFile)
		}
		got[c.Where] = c.Count
	}
	want := map[string]int{
		"library.path":             1,
		"media_file.path":          1,
		"playlist.path":            1,
		"item_artwork.source_path": 1,
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("changes = %v, want %v", got, want)
	}
	if len(rep.Uncovered) != 0 {
		t.Errorf("uncovered = %v, want none", rep.Uncovered)
	}
	if len(rep.Unclassified) != 0 {
		t.Errorf("unclassified = %v, want none", rep.Unclassified)
	}
	if len(rep.Notes) != 1 || !strings.Contains(rep.Notes[0], "1 stored tracks are outside") {
		t.Errorf("notes = %v, want the one track the plan maps out of the library", rep.Notes)
	}
	if after := query(t, dir, `SELECT path FROM media_file WHERE id = ?`, boxSetID); after != before {
		t.Errorf("check wrote a track's path: %q, want %q", after, before)
	}
}

func TestWriteRewritesEveryPathAndKeepsThePeopleState(t *testing.T) {
	dir := stage(t)
	seed(t, dir)
	if _, err := (rewriterFor()).Write(context.Background(), rewrite.Input{App: "navidrome", Dir: dir, Plan: planFor(t)}); err != nil {
		t.Fatalf("write: %v", err)
	}
	for _, tc := range []struct {
		name, query string
		args        []any
		want        string
	}{
		{"library", `SELECT path FROM library WHERE id = 1`, nil, "/data/media/music"},
		// A track under the root is stored relative to it, and the root is what moved.
		{"track", `SELECT path FROM media_file WHERE id = ?`, []any{trackID}, "Artist/Album/01 Track.flac"},
		// A track under a directory the plan moves is resolved, rewritten and made
		// relative to the library's new root.
		{"box set", `SELECT path FROM media_file WHERE id = ?`, []any{boxSetID}, "Sets/02 Other.flac"},
		// A track the plan sends out of the music tree cannot be stored relatively.
		{"film", `SELECT path FROM media_file WHERE id = ?`, []any{filmID}, "Films/03 Elsewhere.mkv"},
		{"embedded art", `SELECT embed_art_path FROM album WHERE id = ?`, []any{albumID}, "Artist/Album/01 Track.flac"},
		{"playlist", `SELECT path FROM playlist WHERE id = ?`, []any{playlistID}, "/data/media/music/Playlists/mix.m3u"},
		{"artwork", `SELECT source_path FROM item_artwork WHERE item_id = ?`, []any{albumID}, "/data/media/music/Artist/Album/cover.jpg"},
	} {
		if got := query(t, dir, tc.query, tc.args...); got != tc.want {
			t.Errorf("%s path = %q, want %q", tc.name, got, tc.want)
		}
	}
	// The person's own state is untouched: the account, its stars and play counts,
	// the playlist's owner and the one track it holds.
	if got := query(t, dir, `SELECT user_name FROM "user" WHERE id = ?`, userID); got != "alice" {
		t.Errorf("user = %q, want alice", got)
	}
	if got := query(t, dir, `SELECT play_count || '/' || starred FROM annotation WHERE user_id = ? AND item_id = ?`, userID, trackID); got != "3/1" {
		t.Errorf("annotation = %q, want 3/1 (three plays, starred)", got)
	}
	if got := query(t, dir, `SELECT owner_id || '/' || song_count FROM playlist WHERE id = ?`, playlistID); got != userID+"/0" {
		t.Errorf("playlist owner/count = %q, want %s/0", got, userID)
	}
	if got := query(t, dir, `SELECT media_file_id FROM playlist_tracks WHERE playlist_id = ?`, playlistID); got != trackID {
		t.Errorf("playlist track = %q, want %s", got, trackID)
	}
}

func TestASecondCheckFindsNothingToDo(t *testing.T) {
	dir := stage(t)
	seed(t, dir)
	in := rewrite.Input{App: "navidrome", Dir: dir, Plan: planFor(t)}
	if _, err := (rewriterFor()).Write(context.Background(), in); err != nil {
		t.Fatalf("write: %v", err)
	}
	rep, err := rewriterFor().Check(context.Background(), in)
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if len(rep.Changes) != 0 || len(rep.Uncovered) != 0 {
		t.Errorf("a second pass changed %v (uncovered %v), want nothing", rep.Changes, rep.Uncovered)
	}
}

func TestAGapStopsTheWrite(t *testing.T) {
	dir := stage(t)
	seed(t, dir)
	// An imported playlist kept outside the music tree: where it goes is not known.
	exec(t, dir, `UPDATE playlist SET path = '/elsewhere/mix.m3u' WHERE id = ?`, playlistID)
	rep, err := (rewriterFor()).Write(context.Background(), rewrite.Input{App: "navidrome", Dir: dir, Plan: planFor(t)})
	var gaps *plan.UncoveredError
	if !errors.As(err, &gaps) {
		t.Fatalf("write = %v, want an UncoveredError", err)
	}
	var keys []string
	for _, g := range rep.Uncovered {
		if g.File != dbFile {
			t.Errorf("gap in %q, want %s", g.File, dbFile)
		}
		keys = append(keys, g.Key+" "+g.Path)
	}
	sort.Strings(keys)
	want := "playlist.path /elsewhere/mix.m3u"
	if len(keys) != 1 || keys[0] != want {
		t.Errorf("uncovered = %v, want [%s]", keys, want)
	}
	// Nothing moved, the covered rows included: half a rewrite is a library that
	// disagrees with itself.
	if got := query(t, dir, `SELECT path FROM media_file WHERE id = ?`, boxSetID); got != "Box Sets/02 Other.flac" {
		t.Errorf("track path = %q after a refused write, want it untouched", got)
	}
	if got := query(t, dir, `SELECT path FROM library WHERE id = 1`); got != "/music" {
		t.Errorf("library path = %q after a refused write, want it untouched", got)
	}
}

func TestNullAndEmptyPathsAreNotGaps(t *testing.T) {
	dir := stage(t)
	// A playlist made in the UI stores no path; an artwork row with no backing file
	// stores none either. Neither is a path the plan has to settle.
	exec(t, dir, `INSERT INTO "user" (id, user_name, name, password, is_admin, created_at, updated_at) VALUES ('user-2', 'bob', 'bob', '', 0, current_timestamp, current_timestamp)`)
	exec(t, dir, `INSERT INTO playlist (id, name, path, sync, owner_id) VALUES ('playlist-2', 'Made here', '', 0, 'user-2')`)
	exec(t, dir, `INSERT INTO item_artwork (item_kind, item_id, image_type, hash, source, source_path) VALUES ('album', 'album-9', 'primary', 'abc', 'embedded', '')`)
	rep, err := rewriterFor().Check(context.Background(), rewrite.Input{App: "navidrome", Dir: dir, Plan: planFor(t)})
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if len(rep.Uncovered) != 0 || len(rep.Changes) != 0 || len(rep.Notes) != 0 {
		t.Errorf("a playlist with no path or artwork with no file reported %v (uncovered %v, notes %v), want nothing",
			rep.Changes, rep.Uncovered, rep.Notes)
	}
}

func TestAnAccountTheSourceHadKeepsItsPassword(t *testing.T) {
	for _, c := range []struct {
		name, stmt string
		want       bool
	}{
		{name: "an account", want: true},
		{name: "no account", stmt: `DELETE FROM "user"`},
		{name: "no table", stmt: `PRAGMA foreign_keys = OFF; DROP TABLE "user"`},
	} {
		t.Run(c.name, func(t *testing.T) {
			dir := stage(t)
			seed(t, dir)
			if c.stmt != "" {
				exec(t, dir, c.stmt)
			}
			rep, err := rewriterFor().Check(t.Context(), rewrite.Input{App: "navidrome", Dir: dir, Plan: planFor(t)})
			if err != nil || rep.KeepsPassword != c.want {
				t.Errorf("keeps %v, %v; want %v", rep.KeepsPassword, err, c.want)
			}
		})
	}
}
