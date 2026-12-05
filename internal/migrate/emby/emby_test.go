package emby

import (
	"context"
	"database/sql"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

// fixtureDB is the schema and the two extradata types 4.10.3.0 created, so the
// rewrite runs against the pinned tag's own columns rather than a table this
// package made up. The rows are removed: tests add their own.
const fixtureDB = "testdata/emby-4.10.3.0.db"

// planFor: the library under /srv/media, becoming /data/media. Paths are invented.
func planFor(t *testing.T) *plan.Plan {
	t.Helper()
	p, err := plan.Parse([]byte(`version: 2
apps:
  emby:
    kind: kubernetes
    source: emby
    config: /srv/apps/emby
    namespace: media
    ports: [8096]
    paths:
      - from: /srv/media
        to: /data/media
      # What discovery writes on a second run, when the tree already sits where box
      # wants it: a rewriter's own work has to read as covered, or the Write after a
      # Check stops on the Check's own output.
      - from: /data/media
        to: /data/media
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
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(fixtureDB)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, dbFile), data, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// item is one MediaItems row: the app fills everything but Id, type, Name and Path.
type item struct {
	id   int64
	typ  int
	name string
	path string
}

func addItem(t *testing.T, dir string, it item) {
	t.Helper()
	db, err := sqlitedb.OpenReadWrite(context.Background(), filepath.Join(dir, dbFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(context.Background(),
		"INSERT INTO MediaItems (Id, type, Name, Path) VALUES (?, ?, ?, ?)",
		it.id, it.typ, it.name, nullString(it.path)); err != nil {
		t.Fatalf("insert %s: %v", it.name, err)
	}
}

// addOptions is the LibraryOptions JSON a collection folder keeps in ItemExtradata,
// keyed by the folder's own MediaItems.Id.
func addOptions(t *testing.T, dir string, id int64, value string) {
	t.Helper()
	db, err := sqlitedb.OpenReadWrite(context.Background(), filepath.Join(dir, dbFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(context.Background(),
		"INSERT INTO ItemExtradata (ItemId, ExtradataTypeId, Value) VALUES (?, (SELECT ExtradataTypeId FROM ItemExtradataTypes WHERE Name = ?), ?)",
		id, libraryOptions, value); err != nil {
		t.Fatalf("insert the options of %d: %v", id, err)
	}
}

func nullString(s string) any {
	if s == "" {
		return nil
	}
	return s
}

func readPath(t *testing.T, dir string, id int64) string {
	t.Helper()
	db, err := sqlitedb.OpenReadOnly(context.Background(), filepath.Join(dir, dbFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var p sql.NullString
	if err := db.QueryRowContext(context.Background(),
		"SELECT Path FROM MediaItems WHERE Id = ?", id).Scan(&p); err != nil {
		t.Fatalf("read %d: %v", id, err)
	}
	return p.String
}

func readOptions(t *testing.T, dir string, id int64) string {
	t.Helper()
	db, err := sqlitedb.OpenReadOnly(context.Background(), filepath.Join(dir, dbFile))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v string
	if err := db.QueryRowContext(context.Background(),
		"SELECT Value FROM ItemExtradata WHERE ItemId = ?", id).Scan(&v); err != nil {
		t.Fatalf("read the options of %d: %v", id, err)
	}
	return v
}

func input(t *testing.T, dir string) rewrite.Input {
	t.Helper()
	return rewrite.Input{App: "emby", Dir: dir, Plan: planFor(t)}
}

// TestTheRewriteMovesTheDatabasePaths: an item's own path, a folder's, and the
// roots in a collection folder's LibraryOptions are the shapes the pass tells
// apart, and a playlist under the app's own /config is state.
func TestTheRewriteMovesTheDatabasePaths(t *testing.T) {
	ctx := context.Background()
	dir := stage(t)
	const (
		movie    = int64(11)
		folder   = int64(9)
		library  = int64(3)
		playlist = int64(20)
	)
	addItem(t, dir, item{id: movie, typ: 5, name: "A Film", path: "/srv/media/movies/A Film (2020)/A Film.mkv"})
	addItem(t, dir, item{id: folder, typ: 3, name: "A Film (2020)", path: "/srv/media/movies/A Film (2020)"})
	addItem(t, dir, item{id: library, typ: 4, name: "Movies"})
	addOptions(t, dir, library, `{"EnableRealtimeMonitor":true,"PathInfos":[{"Path":"/srv/media/movies"}],"TypeOptions":[]}`)
	addItem(t, dir, item{id: playlist, typ: 39, name: "Favourites", path: "/config/data/playlists/Favourites.m3u"})

	rep, err := rewriter{}.Check(ctx, input(t, dir))
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if len(rep.Uncovered) != 0 {
		t.Fatalf("uncovered paths: %v", rep.Uncovered)
	}
	// The check wrote nothing.
	if got := readPath(t, dir, movie); got != "/srv/media/movies/A Film (2020)/A Film.mkv" {
		t.Fatalf("Check wrote to the database: %q", got)
	}
	checked := rep

	rep, err = rewriter{}.Write(ctx, input(t, dir))
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	// Write makes exactly what the Check before it reported.
	if !reflect.DeepEqual(rep, checked) {
		t.Fatalf("Write reported %+v, Check had reported %+v", rep, checked)
	}
	byWhere := map[string]int{}
	for _, c := range rep.Changes {
		if c.File != dbFile || c.What != "path" {
			t.Fatalf("change %+v", c)
		}
		byWhere[c.Where] += c.Count
	}
	if byWhere["MediaItems.Path"] != 2 || byWhere["ItemExtradata.Value"] != 1 {
		t.Fatalf("changes = %v, want two item paths and one library's options", byWhere)
	}

	if got := readPath(t, dir, movie); got != "/data/media/movies/A Film (2020)/A Film.mkv" {
		t.Fatalf("item path = %q", got)
	}
	if got := readPath(t, dir, folder); got != "/data/media/movies/A Film (2020)" {
		t.Fatalf("folder path = %q", got)
	}
	if got := readPath(t, dir, playlist); got != "/config/data/playlists/Favourites.m3u" {
		t.Fatalf("the app's own path was rewritten: %q", got)
	}
	var doc struct {
		PathInfos []struct{ Path string }
	}
	if err := json.Unmarshal([]byte(readOptions(t, dir, library)), &doc); err != nil {
		t.Fatalf("library options: %v", err)
	}
	if len(doc.PathInfos) != 1 || doc.PathInfos[0].Path != "/data/media/movies" {
		t.Fatalf("library roots = %+v", doc.PathInfos)
	}
	// The blob's other fields survive: only the paths are the rewrite's.
	if !strings.Contains(readOptions(t, dir, library), `"EnableRealtimeMonitor":true`) {
		t.Fatalf("the options lost a setting: %s", readOptions(t, dir, library))
	}

	// A second pass has nothing to do, which is what makes a re-run safe.
	rep, err = rewriter{}.Check(ctx, input(t, dir))
	if err != nil {
		t.Fatalf("second check: %v", err)
	}
	if len(rep.Changes) != 0 || len(rep.Uncovered) != 0 {
		t.Fatalf("second pass: %+v", rep)
	}
}

// TestAPathNoRuleCoversStopsTheWrite: the rewrite names the path and writes
// nothing at all, not even the rows it understood.
func TestAPathNoRuleCoversStopsTheWrite(t *testing.T) {
	ctx := context.Background()
	dir := stage(t)
	const movie = int64(11)
	addItem(t, dir, item{id: movie, typ: 5, name: "Elsewhere", path: "/mnt/other/film.mkv"})
	rep, err := rewriter{}.Check(ctx, input(t, dir))
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if len(rep.Uncovered) != 1 || rep.Uncovered[0].Path != "/mnt/other/film.mkv" {
		t.Fatalf("uncovered = %+v", rep.Uncovered)
	}
	if _, err := (rewriter{}).Write(ctx, input(t, dir)); err == nil {
		t.Fatal("the write ran with a path no rule covers")
	}
	if got := readPath(t, dir, movie); got != "/mnt/other/film.mkv" {
		t.Fatalf("a refused write changed the row: %q", got)
	}
}

// TestAnInternalPathIsNotAGap: leaving the app's /config tree is the decision,
// not a missing rule.
func TestAnInternalPathIsNotAGap(t *testing.T) {
	ctx := context.Background()
	dir := stage(t)
	addItem(t, dir, item{id: 20, typ: 39, name: "Favourites", path: "/config/data/playlists/Favourites.m3u"})
	rep, err := rewriter{}.Check(ctx, input(t, dir))
	if err != nil {
		t.Fatalf("check: %v", err)
	}
	if len(rep.Uncovered) != 0 {
		t.Fatalf("the app's own path is a gap: %+v", rep.Uncovered)
	}
	if len(rep.Changes) != 0 {
		t.Fatalf("the app's own path changed: %+v", rep.Changes)
	}
}

// TestTheDatabaseIsTheTagsOwnSchema pins the tables and columns against a
// 4.10.3.0 database's schema, so a source version that moved a path fails here.
func TestTheDatabaseIsTheTagsOwnSchema(t *testing.T) {
	path, err := filepath.Abs(fixtureDB)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sqlitedb.OpenReadOnly(context.Background(), path)
	if err != nil {
		t.Fatalf("open the fixture: %v", err)
	}
	defer db.Close()
	want := map[string][]string{
		mediaItems:      {"Id", pathColumn},
		"ItemExtradata": {"ItemId", "ExtradataTypeId", "Value"},
	}
	for table, columns := range want {
		have := map[string]bool{}
		rows, err := db.QueryContext(context.Background(), "PRAGMA table_info("+table+")")
		if err != nil {
			t.Fatal(err)
		}
		for rows.Next() {
			var cid int
			var name, typ string
			var notnull, pk int
			var dflt sql.NullString
			if err := rows.Scan(&cid, &name, &typ, &notnull, &dflt, &pk); err != nil {
				t.Fatal(err)
			}
			have[name] = true
		}
		rows.Close()
		for _, column := range columns {
			if !have[column] {
				t.Fatalf("%s has %v; the rewriter writes %v", table, have, columns)
			}
		}
	}
	// The library options are a named extradata type, not an id this package
	// guessed: the join the rewrite runs on has to find it.
	var n int
	if err := db.QueryRowContext(context.Background(),
		"SELECT count(*) FROM ItemExtradataTypes WHERE Name = ?", libraryOptions).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("the fixture names %d %s types, want one", n, libraryOptions)
	}
	// The absence of the table a 3.x-era source has: its paths live elsewhere, so
	// this rewriter refuses it rather than reading nothing.
	var old int
	if err := db.QueryRowContext(context.Background(),
		"SELECT count(*) FROM sqlite_master WHERE type='table' AND name='TypedBaseItems'").Scan(&old); err != nil {
		t.Fatal(err)
	}
	if old != 0 {
		t.Fatal("the fixture has a TypedBaseItems table, so this rewriter's model of the schema is out of date")
	}
}
