package calibreweb

import (
	"context"
	"database/sql"
	"os"
	"path/filepath"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

// fixture is the 0.6.27 schema this rewriter reads: one settings row and one
// user, with the columns cps/config_sql.py declares. The library is /books as
// the source saw it, and the binary paths are the source image's own.
const fixture = `
CREATE TABLE settings (
    id INTEGER PRIMARY KEY,
    config_calibre_dir varchar,
    config_calibre_split boolean,
    config_calibre_split_dir varchar,
    config_binariesdir varchar,
    config_converterpath varchar,
    config_kepubifypath varchar,
    config_rarfile_location varchar,
    config_logfile varchar,
    config_access_logfile varchar,
    config_certfile varchar,
    config_keyfile varchar,
    config_port integer
);
CREATE TABLE user (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name varchar(64) UNIQUE,
    email varchar(120) UNIQUE DEFAULT '',
    role smallint,
    password varchar
);
INSERT INTO settings (id, config_calibre_dir, config_calibre_split, config_calibre_split_dir,
    config_binariesdir, config_converterpath, config_logfile, config_certfile, config_keyfile, config_port)
VALUES (1, '/books', 0, '', '/usr/bin', '/usr/bin/ebook-convert', '/config/calibre-web.log',
    '/config/server.crt', '/config/server.key', 8083);
INSERT INTO user (name, email, role, password) VALUES ('alice', 'alice@example.com', 1, 'hash-of-her-password');
`

const planYAML = `
version: 2
apps:
  calibre-web:
    kind: kubernetes
    source: calibre-web
    config: /srv/apps/calibre-web
    ports: [8083]
    paths:
      - from: /books
        to: /data/media/books
      - from: /config
        to: /config
`

func setup(t *testing.T, fixture string) rewrite.Input {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, dbName)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	db, err := sqlitedb.OpenReadWrite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, fixture); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	p, err := plan.Parse([]byte(planYAML))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return rewrite.Input{App: "calibre-web", Dir: dir, Plan: p}
}

// query reads one value from the staged database.
func query(t *testing.T, in rewrite.Input, statement string) any {
	t.Helper()
	db, err := sqlitedb.OpenReadOnly(context.Background(), filepath.Join(in.Dir, dbName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var v sql.NullString
	if err := db.QueryRowContext(context.Background(), statement).Scan(&v); err != nil {
		t.Fatalf("%s: %v", statement, err)
	}
	return v
}

// The library is the one stored path a person will notice: the shelves point at
// it, so it moves through the plan.
func TestRewritesTheLibraryAndLeavesTheUsers(t *testing.T) {
	in := setup(t, fixture)
	rep, err := rewriter.Check(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("Blocked: uncovered %v", rep.Uncovered)
	}
	if got := query(t, in, `SELECT config_calibre_dir FROM settings`); got.(sql.NullString).String != "/books" {
		t.Fatalf("Check wrote the library as %v, and Check writes nothing", got)
	}
	want := map[string]string{
		"settings.config_calibre_dir":   "path",
		"settings.config_binariesdir":   "dropped",
		"settings.config_converterpath": "dropped",
		"settings.config_certfile":      "dropped",
		"settings.config_keyfile":       "dropped",
	}
	got := map[string]string{}
	for _, c := range rep.Changes {
		got[c.Where] = c.What
	}
	for where, what := range want {
		if got[where] != what {
			t.Errorf("%s: change %q, want %q (all: %v)", where, got[where], what, got)
		}
	}

	if _, err := rewriter.Write(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if v := query(t, in, `SELECT config_calibre_dir FROM settings`); v.(sql.NullString).String != "/data/media/books" {
		t.Errorf("library = %v, want the box's /data/media/books", v)
	}
	if v := query(t, in, `SELECT config_binariesdir FROM settings`); v.(sql.NullString).String != "" {
		t.Errorf("binaries directory = %v, want it cleared: the image ships no Calibre", v)
	}
	if v := query(t, in, `SELECT config_port FROM settings`); v.(sql.NullString).String != "8083" {
		t.Errorf("port = %v, want it left as stored", v)
	}
	if v := query(t, in, `SELECT password FROM user WHERE name = 'alice'`); v.(sql.NullString).String != "hash-of-her-password" {
		t.Errorf("alice's password = %v: a migration leaves the users as they are", v)
	}
}

// A split library keeps its new books in a second directory, which is live only
// while the split is on.
func TestRewritesTheSplitLibraryOnlyWhileItIsOn(t *testing.T) {
	split := fixture + "UPDATE settings SET config_calibre_split = 1, config_calibre_split_dir = '/incoming';"
	in := setup(t, split)
	p, err := plan.Parse([]byte(planYAML))
	if err != nil {
		t.Fatal(err)
	}
	p.Apps["calibre-web"] = func() plan.App {
		a := p.Apps["calibre-web"]
		a.Paths = append(a.Paths, plan.PathRule{From: "/incoming", To: "/data/downloads/books"})
		return a
	}()
	in.Plan = p
	if _, err := rewriter.Write(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if v := query(t, in, `SELECT config_calibre_split_dir FROM settings`); v.(sql.NullString).String != "/data/downloads/books" {
		t.Errorf("split library = %v, want the box's directory", v)
	}

	off := setup(t, fixture)
	if _, err := rewriter.Write(context.Background(), off); err != nil {
		t.Fatal(err)
	}
	// The fixture's split directory is empty and the split is off: no change row.
	rep, err := rewriter.Check(context.Background(), off)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rep.Changes {
		if c.Where == "settings.config_calibre_split_dir" {
			t.Errorf("an empty split directory was reported as a change: %v", c)
		}
	}
}

// A library no rule covers is the operator's to place: the run stops before
// writing anything.
func TestAnUncoveredLibraryBlocksTheWrite(t *testing.T) {
	in := setup(t, fixture)
	p, err := plan.Parse([]byte(planYAML))
	if err != nil {
		t.Fatal(err)
	}
	a := p.Apps["calibre-web"]
	a.Paths = []plan.PathRule{{From: "/config", To: "/config"}}
	p.Apps["calibre-web"] = a
	in.Plan = p

	rep, err := rewriter.Check(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Blocked() {
		t.Fatal("a library no rule covers did not block the run")
	}
	if _, err := (rewriter.Write)(context.Background(), in); err == nil {
		t.Fatal("Write accepted a plan with an uncovered library")
	}
	if v := query(t, in, `SELECT config_calibre_dir FROM settings`); v.(sql.NullString).String != "/books" {
		t.Errorf("library = %v after a refused write, want it as stored", v)
	}
}

// A second pass over a written copy has nothing to report.
func TestASecondPassChangesNothing(t *testing.T) {
	in := setup(t, fixture)
	if _, err := rewriter.Write(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	rep, err := rewriter.Check(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Changes) != 0 {
		t.Errorf("second pass reports %v, want nothing", rep.Changes)
	}
}

// A config directory with no database is a note: the chart's init makes a fresh
// library and sign-in.
func TestAMissingDatabaseIsANote(t *testing.T) {
	in := rewrite.Input{App: "calibre-web", Dir: t.TempDir()}
	rep, err := rewriter.Check(context.Background(), in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Changes) != 0 || len(rep.Notes) != 1 {
		t.Errorf("changes %v notes %v, want the one note", rep.Changes, rep.Notes)
	}
}

func TestTheOldServersLogFilesAreReset(t *testing.T) {
	ctx := context.Background()
	in := setup(t, fixture)
	db, err := sqlitedb.OpenReadWrite(ctx, filepath.Join(in.Dir, dbName))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`UPDATE settings SET config_logfile = '/opt/calibreweb/calibre-web.log', config_access_logfile = '/opt/calibreweb/access.log'`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	rep, err := rewriter.Write(ctx, in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if rep.Blocked() {
		t.Fatalf("a log file blocked the run: %v", rep.Uncovered)
	}
	if got := query(t, in, `SELECT config_logfile || config_access_logfile FROM settings`).(sql.NullString).String; got != "" {
		t.Errorf("the log files are %q, want the app's defaults", got)
	}
}
