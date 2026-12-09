package netronome

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io/fs"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

// configFixture is the file generate-config writes, with the settings a person
// may have changed (internal/config/config.go:600-760 at v0.17.0).
const configFixture = `check_for_updates = true

[database]
type = "sqlite"
path = "netronome.db"

[server]
host = "0.0.0.0"
port = 7575
base_url = "/"

[auth]
whitelist = ["192.0.2.0/24"]
trusted_proxies = []
`

// dbFixture is the tables this package reads as the app writes them (the
// migrations under internal/database/migrations/sqlite at v0.17.0): one account,
// two results and one schedule.
const dbFixture = `
CREATE TABLE users (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    username TEXT NOT NULL UNIQUE,
    password_hash TEXT NOT NULL,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE speed_tests (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    server_name TEXT NOT NULL,
    server_id TEXT NOT NULL,
    download_speed REAL NOT NULL,
    upload_speed REAL NOT NULL,
    latency TEXT NOT NULL,
    packet_loss REAL,
    jitter REAL,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    test_type TEXT NOT NULL DEFAULT 'speedtest',
    is_scheduled INTEGER NOT NULL DEFAULT 0,
    server_host TEXT,
    server_city TEXT
);
CREATE TABLE schedules (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    server_ids TEXT NOT NULL,
    interval TEXT NOT NULL,
    last_run TIMESTAMP,
    next_run TIMESTAMP NOT NULL,
    enabled BOOLEAN NOT NULL DEFAULT 1,
    options TEXT NOT NULL,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP,
    user_id INTEGER
);
INSERT INTO users (username, password_hash) VALUES ('sourceuser', '$2a$10$sourcehash');
INSERT INTO speed_tests (server_name, server_id, download_speed, upload_speed, latency, server_host)
VALUES ('Example ISP', '1234', 500.5, 50.5, '10ms', 'speed.example.test'),
       ('Example ISP', '1234', 410.0, 41.0, '12ms', 'speed.example.test');
INSERT INTO schedules (server_ids, interval, next_run, options)
VALUES ('[]', '6h', CURRENT_TIMESTAMP, '{"useIperf":true,"serverHost":"iperf.example.test"}');
`

func setup(t *testing.T, config, dbSQL string) rewrite.Input {
	t.Helper()
	dir := t.TempDir()
	if config != "" {
		writeFile(t, filepath.Join(dir, configName), config)
	}
	if dbSQL != "" {
		writeDB(t, filepath.Join(dir, dbName), dbSQL)
	}
	return rewrite.Input{App: "netronome", Dir: dir}
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func writeDB(t *testing.T, path, sql string) {
	t.Helper()
	ctx := context.Background()
	writeFile(t, path, "")
	db, err := sqlitedb.OpenReadWrite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, sql); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
}

// TestCarriesTheDatabaseAndDropsTheChartsConfig is the whole job: the database
// travels with its rows, the chart's config.toml does not, and the report says
// what the database holds and which settings the box replaces.
func TestCarriesTheDatabaseAndDropsTheChartsConfig(t *testing.T) {
	in := setup(t, configFixture, dbFixture)

	rep, err := rewriter{}.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if rep.Blocked() {
		t.Fatalf("Check reported a gap: %+v", rep)
	}
	if !hasChange(rep, configName, "file", "dropped") {
		t.Errorf("the check does not say config.toml is dropped: %+v", rep.Changes)
	}
	for _, want := range []string{"1 user, 2 speed tests, 1 schedule", "its own login is switched off", "config.toml is not carried"} {
		if !hasNote(rep, want) {
			t.Errorf("the check does not say %q: %q", want, rep.Notes)
		}
	}

	if _, err := (rewriter{}).Write(context.Background(), in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if _, err := os.Stat(filepath.Join(in.Dir, configName)); !os.IsNotExist(err) {
		t.Errorf("config.toml is still in the staged config (%v), and the chart owns it", err)
	}
	rows := countRows(t, filepath.Join(in.Dir, dbName))
	if rows["users"] != 1 || rows["speed_tests"] != 2 || rows["schedules"] != 1 {
		t.Errorf("the carried database holds %v, want the source's 1 user, 2 results and 1 schedule", rows)
	}
}

// TestASecondPassOverItsOwnWorkIsClean: Write has already dropped the file the
// check reported, and the next run must not report it again.
func TestASecondPassOverItsOwnWorkIsClean(t *testing.T) {
	in := setup(t, configFixture, dbFixture)
	if _, err := (rewriter{}).Write(context.Background(), in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	rep, err := rewriter{}.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("the second Check: %v", err)
	}
	if rep.Blocked() {
		t.Fatalf("the second check reported a gap: %+v", rep)
	}
	if hasChange(rep, configName, "file", "dropped") {
		t.Errorf("the second check reports dropping a file the first run removed: %+v", rep.Changes)
	}
	if !hasNote(rep, "1 user, 2 speed tests, 1 schedule") {
		t.Errorf("the second check does not read the database: %q", rep.Notes)
	}
}

// TestTheWriteMakesExactlyWhatTheCheckReported: apply refuses a write that
// reports anything its check did not, and the operator confirmed the check.
func TestTheWriteMakesExactlyWhatTheCheckReported(t *testing.T) {
	checked, err := rewriter{}.Check(context.Background(), setup(t, configFixture, dbFixture))
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	wrote, err := (rewriter{}).Write(context.Background(), setup(t, configFixture, dbFixture))
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !reflect.DeepEqual(checked.Changes, wrote.Changes) {
		t.Errorf("the write reports %+v, and its check reported %+v", wrote.Changes, checked.Changes)
	}
	if !reflect.DeepEqual(checked.Notes, wrote.Notes) {
		t.Errorf("the write says %q, and its check said %q", wrote.Notes, checked.Notes)
	}
}

// TestADatabaseUnderAnotherNameArrivesAsNetronomes: the chart's config points at
// /config/netronome.db, so a source that named its database something else has it
// renamed, with the WAL a writer left beside it.
func TestADatabaseUnderAnotherNameArrivesAsNetronomes(t *testing.T) {
	dir := t.TempDir()
	named := "data/history.db"
	if err := os.MkdirAll(filepath.Join(dir, "data"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, configName), `[database]
type = "sqlite"
path = "data/history.db"

[server]
port = 7575
`)
	writeDB(t, filepath.Join(dir, named), dbFixture)
	writeFile(t, filepath.Join(dir, named+"-wal"), "wal")
	in := rewrite.Input{App: "netronome", Dir: dir}

	rep, err := (rewriter{}).Write(context.Background(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !hasChange(rep, named, "database", "file name") {
		t.Errorf("the write does not report the database's rename: %+v", rep.Changes)
	}
	for _, name := range []string{dbName, dbName + "-wal"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Errorf("%s is not in the staged config: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, named)); !os.IsNotExist(err) {
		t.Errorf("the source's %s is still there (%v), and the chart's config names %s", named, err, dbName)
	}
	if rows := countRows(t, filepath.Join(dir, dbName)); rows["users"] != 1 {
		t.Errorf("the renamed database holds %v, want the source's one account", rows)
	}
}

// The chart's own path is where a source that already ran the chart kept its
// database: an absolute name under /config is the staged directory.
func TestTheChartsOwnDatabasePathIsTheStagedDirectory(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, configName), `[database]
type = "sqlite"
path = "/config/netronome.db"
`)
	writeDB(t, filepath.Join(dir, dbName), dbFixture)
	in := rewrite.Input{App: "netronome", Dir: dir}
	rep, err := rewriter{}.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if !hasNote(rep, "1 user, 2 speed tests, 1 schedule") {
		t.Errorf("the check does not read a database named at the chart's own path: %q", rep.Notes)
	}
}

// TestReadsThroughACommentOnTheTableHeader: TOML allows one after a table name, and
// a parser that stops at the ']' still knows which table the keys belong to.
func TestReadsThroughACommentOnTheTableHeader(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, configName), `[database] # where the history is
type = "sqlite"
path = "history.db"
`)
	writeDB(t, filepath.Join(dir, "history.db"), dbFixture)
	in := rewrite.Input{App: "netronome", Dir: dir}
	rep, err := (rewriter{}).Write(context.Background(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if !hasChange(rep, "history.db", "database", "file name") {
		t.Errorf("the write does not report carrying history.db as %s: %+v", dbName, rep.Changes)
	}
	if rows := countRows(t, filepath.Join(dir, dbName)); rows["users"] != 1 {
		t.Errorf("the carried database holds %v, want the source's one account", rows)
	}
}

// TestRefusesADatabaseOutsideTheConfigDirectory: a path elsewhere is not in what
// the migration carries, and an empty box would be a silent loss of its history.
func TestRefusesADatabaseOutsideTheConfigDirectory(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, configName), `[database]
type = "sqlite"
path = "/data/netronome.db"
`)
	_, err := rewriter{}.Check(context.Background(), rewrite.Input{App: "netronome", Dir: dir})
	if err == nil {
		t.Fatal("Check accepted a database outside the config directory")
	}
	for _, want := range []string{"/data/netronome.db", "config directory"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
}

// TestRefusesAPostgresDatabase: box runs the SQLite one, and there is no file to
// carry, so pretending the migration moved the history would be a lie.
func TestRefusesAPostgresDatabase(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, configName), `[database]
type = "postgres"
host = "db"
dbname = "netronome"
`)
	_, err := rewriter{}.Check(context.Background(), rewrite.Input{App: "netronome", Dir: dir})
	if err == nil {
		t.Fatal("Check accepted a PostgreSQL database")
	}
	for _, want := range []string{"postgres", "SQLite"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("the refusal does not name %q: %v", want, err)
		}
	}
}

// TestASourceThatNeverRanHasNothingToCarry: no config file and no database is a
// source with no history, not a gap.
func TestASourceThatNeverRanHasNothingToCarry(t *testing.T) {
	in := setup(t, "", "")
	rep, err := rewriter{}.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if rep.Blocked() {
		t.Fatalf("an empty source blocked the run: %+v", rep)
	}
	if hasChange(rep, configName, "file", "dropped") {
		t.Errorf("the check reports dropping a file that is not there: %+v", rep.Changes)
	}
	if !hasNote(rep, "empty one") {
		t.Errorf("the check does not say the box starts on an empty database: %q", rep.Notes)
	}
}

// TestCheckWritesNothing: the confirm is shown before anything is written.
func TestCheckWritesNothing(t *testing.T) {
	in := setup(t, configFixture, dbFixture)
	before := treeHash(t, in.Dir)
	if _, err := (rewriter{}).Check(context.Background(), in); err != nil {
		t.Fatalf("Check: %v", err)
	}
	if after := treeHash(t, in.Dir); after != before {
		t.Errorf("Check changed the staged config: %s, was %s", after, before)
	}
}

// countRows reads the tables the report names, as a person would.
func countRows(t *testing.T, path string) map[string]int {
	t.Helper()
	ctx := context.Background()
	db, err := sqlitedb.OpenReadOnly(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	out := map[string]int{}
	for _, table := range countedTables {
		var n int
		if err := db.QueryRowContext(ctx, `SELECT count(*) FROM `+table).Scan(&n); err != nil {
			t.Fatalf("count %s: %v", table, err)
		}
		out[table] = n
	}
	return out
}

func hasChange(rep rewrite.Report, file, where, what string) bool {
	for _, c := range rep.Changes {
		if c.File == file && c.Where == where && c.What == what {
			return true
		}
	}
	return false
}

func hasNote(rep rewrite.Report, want string) bool {
	for _, note := range rep.Notes {
		if strings.Contains(note, want) {
			return true
		}
	}
	return false
}

// treeHash is every name and byte of a directory, in one digest.
func treeHash(t *testing.T, dir string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, path)
		if err != nil {
			return err
		}
		h.Write([]byte(rel + "\x00"))
		if d.IsDir() {
			return nil
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		h.Write(raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}
