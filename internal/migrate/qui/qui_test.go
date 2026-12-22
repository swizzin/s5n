package qui

import (
	"context"
	"encoding/json"
	"github.com/swizzin/s5n/internal/migrate/rewritetest"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

// configFixture is qui's own template shape (config.go: wDefaultConfig at
// v1.35.0): root settings only, baseUrl commented out.
const configFixture = `# config.toml - Auto-generated on first run

# Hostname / IP
host = "localhost"

# Port
port = 7476

# Base URL
# Set custom baseUrl eg /qui/ to serve in subdirectory.
#baseUrl = "/qui/"

# Session secret
sessionSecret = "synthetic-secret"

# Log file path
#logPath = "log/qui.log"

# Data directory (default: next to config file)
#dataDir = "/var/db/qui"

# Backup directory (default: <dataDir>/backups)
backupDir = "/srv/apps/qui/backups"
`

// dbFixture is the schema subset this package reads, after the v1.35.0
// migrations; interned values are read through their *_id columns.
const dbFixture = `
CREATE TABLE string_pool (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    value TEXT NOT NULL UNIQUE,
    created_at TIMESTAMP DEFAULT CURRENT_TIMESTAMP
);
CREATE TABLE instances (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name_id INTEGER NOT NULL,
    host_id INTEGER NOT NULL,
    username_id INTEGER NOT NULL,
    password_encrypted TEXT NOT NULL,
    basic_username_id INTEGER,
    basic_password_encrypted TEXT,
    tls_skip_verify BOOLEAN NOT NULL DEFAULT 0,
    hardlink_base_dir TEXT NOT NULL DEFAULT ''
);
CREATE TABLE arr_instances (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    type TEXT NOT NULL,
    name_id INTEGER NOT NULL,
    base_url_id INTEGER NOT NULL,
    api_key_encrypted TEXT NOT NULL
);
CREATE TABLE dir_scan_directories (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    path TEXT NOT NULL,
    qbit_path_prefix TEXT,
    target_instance_id INTEGER NOT NULL
);
CREATE TABLE dir_scan_runs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    directory_id INTEGER NOT NULL,
    status TEXT NOT NULL,
    triggered_by TEXT NOT NULL,
    scan_root TEXT
);
CREATE TABLE dir_scan_files (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    directory_id INTEGER NOT NULL,
    file_path TEXT NOT NULL,
    file_size INTEGER NOT NULL DEFAULT 0
);
CREATE TABLE dir_scan_run_injections (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id INTEGER NOT NULL,
    save_path TEXT
);
CREATE TABLE orphan_scan_settings (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    instance_id INTEGER NOT NULL UNIQUE,
    ignore_paths TEXT
);
CREATE TABLE orphan_scan_runs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    instance_id INTEGER NOT NULL,
    status TEXT NOT NULL,
    triggered_by TEXT NOT NULL,
    scan_paths TEXT
);
CREATE TABLE orphan_scan_files (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id INTEGER NOT NULL,
    file_path TEXT NOT NULL
);
CREATE TABLE external_programs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    name TEXT NOT NULL UNIQUE,
    path TEXT NOT NULL,
    path_mappings TEXT NOT NULL DEFAULT '[]'
);
CREATE TABLE instance_backup_settings (
    instance_id INTEGER PRIMARY KEY,
    custom_path TEXT
);
CREATE TABLE instance_backup_runs (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    instance_id INTEGER NOT NULL,
    archive_path TEXT
);
CREATE TABLE instance_backup_items (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    run_id INTEGER NOT NULL,
    archive_rel_path TEXT
);
INSERT INTO string_pool (id, value) VALUES
    (1, 'seedbox'), (2, 'http://localhost:8081'), (3, 'admin'),
    (4, 'Sonarr'), (5, 'http://sonarr.default.svc:8989/sonarr');
INSERT INTO instances (id, name_id, host_id, username_id, password_encrypted, hardlink_base_dir)
VALUES (1, 1, 2, 3, 'encrypted', '/srv/downloads/hardlinks');
INSERT INTO arr_instances (id, type, name_id, base_url_id, api_key_encrypted)
VALUES (1, 'sonarr', 4, 5, 'encrypted');
INSERT INTO dir_scan_directories (id, path, qbit_path_prefix, target_instance_id)
VALUES (1, '/srv/media/Movies', '/srv/downloads', 1);
INSERT INTO dir_scan_runs (id, directory_id, status, triggered_by, scan_root)
VALUES (1, 1, 'completed', 'manual', '/srv/media/Movies');
INSERT INTO dir_scan_files (id, directory_id, file_path) VALUES
    (1, 1, '/srv/media/Movies/Example Film (2020)/Example Film (2020).mkv'),
    (2, 1, '/srv/media/Movies/Example Film (2020)/Example Film (2020).srt');
INSERT INTO dir_scan_run_injections (id, run_id, save_path) VALUES (1, 1, '/srv/downloads/Movies');
INSERT INTO orphan_scan_settings (id, instance_id, ignore_paths)
VALUES (1, 1, '["/srv/media/keep","/srv/media/Movies/ignore"]');
INSERT INTO orphan_scan_runs (id, instance_id, status, triggered_by, scan_paths)
VALUES (1, 1, 'completed', 'manual', '["/srv/downloads"]');
INSERT INTO orphan_scan_files (id, run_id, file_path) VALUES (1, 1, '/srv/downloads/orphan.mkv');
INSERT INTO external_programs (id, name, path, path_mappings)
VALUES (1, 'hook', '/srv/apps/qui/scripts/run.sh', '[{"from":"/srv/downloads/tv","to":"/srv/media/tv"}]');
INSERT INTO instance_backup_settings (instance_id, custom_path) VALUES (1, '/srv/apps/qui/backups');
INSERT INTO instance_backup_runs (id, instance_id, archive_path) VALUES (1, 1, '/srv/apps/qui/backups/one.tar');
INSERT INTO instance_backup_items (id, run_id, archive_rel_path) VALUES (1, 1, 'torrents/one.torrent');
`

const planYAML = `
version: 2
apps:
  qbittorrent:
    kind: kubernetes
    source: qbittorrent
    config: /srv/apps/qbittorrent
    ports: [8081]
    paths: []
  sonarr:
    kind: kubernetes
    source: sonarr
    config: /srv/apps/sonarr
    ports: [8989]
    paths: []
  qui:
    kind: kubernetes
    source: qui
    config: /srv/apps/qui
    paths:
      - from: /srv/apps/qui
        to: /config
      - from: /srv/downloads
        to: /data/downloads
      - from: /srv/media
        to: /data/media
hosts:
  - service: sonarr.default
    app: sonarr
`

func targets() map[string]rewrite.Endpoint {
	return map[string]rewrite.Endpoint{
		"qbittorrent": {Host: "qbittorrent", Port: 8080},
		"sonarr":      {Host: "sonarr", Port: 8989, URLBase: "/sonarr"},
		"qui":         {Host: "qui", Port: 7476, URLBase: "/qui"},
	}
}

func setup(t *testing.T) rewrite.Input {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, configName), []byte(configFixture), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	path := filepath.Join(dir, dbName)
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitedb.OpenReadWrite(ctx, path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, dbFixture); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	p, err := plan.Parse([]byte(planYAML))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return rewrite.Input{App: "qui", Dir: dir, Plan: p, Targets: targets(), Runs: runs()}
}

// runs is one instance of each catalog app, which is what a proposal needs.
func runs() map[string][]string {
	return map[string][]string{
		"qbittorrent": {"qbittorrent"}, "sonarr": {"sonarr"}, "qui": {"qui"},
	}
}

// TestUnsettledInstanceProposesTheBoxsQBittorrent: an unsettled instance address
// is the box's when it runs one; two instances and nothing is proposed.
func TestUnsettledInstanceProposesTheBoxsQBittorrent(t *testing.T) {
	ctx := context.Background()
	in := setup(t)
	exec(t, in.Dir, `INSERT INTO string_pool (value) VALUES ('http://192.0.2.10:8081');
		UPDATE instances SET host_id = (SELECT id FROM string_pool WHERE value = 'http://192.0.2.10:8081') WHERE id = 1;`)
	rep, err := rewriter.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	want := rewrite.Default{
		Host: "192.0.2.10", Port: 8081, App: "qbittorrent",
		Why: "qBittorrent instance; one qBittorrent installed",
	}
	if len(rep.Defaults) != 1 || rep.Defaults[0] != want {
		t.Fatalf("Defaults = %+v, want %+v", rep.Defaults, want)
	}

	in = setup(t)
	in.Runs["qbittorrent"] = []string{"qbittorrent", "qbittorrent-4k"}
	exec(t, in.Dir, `INSERT INTO string_pool (value) VALUES ('http://192.0.2.10:8081');
		UPDATE instances SET host_id = (SELECT id FROM string_pool WHERE value = 'http://192.0.2.10:8081') WHERE id = 1;`)
	rep, err = rewriter.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Defaults) != 0 {
		t.Errorf("Defaults = %+v, want none with two qBittorrents in the plan", rep.Defaults)
	}
	if len(rep.Unclassified) != 1 {
		t.Errorf("Unclassified = %v, want the address still reported and left", rep.Unclassified)
	}
}

func TestRewritesPathsAndConnections(t *testing.T) {
	ctx := context.Background()
	in := setup(t)
	rep, err := rewriter.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("Blocked: uncovered %v, unclassified %v", rep.Uncovered, rep.Unclassified)
	}
	if _, err := rewriter.Write(ctx, in); err != nil {
		t.Fatal(err)
	}
	cfg := readConfig(t, in.Dir)
	for key, want := range map[string]string{
		"host":      "0.0.0.0",
		"port":      "7476",
		"baseUrl":   "/qui",
		"backupDir": "/config/backups",
	} {
		if cfg[key] != want {
			t.Errorf("config.toml %s = %q, want %q", key, cfg[key], want)
		}
	}

	q := query(t, in.Dir)
	for where, want := range map[string]string{
		"instances.host":                        "http://qbittorrent:8080",
		"arr_instances.base_url":                "http://sonarr:8989/sonarr",
		"dir_scan_directories.path":             "/data/media/Movies",
		"dir_scan_directories.qbit_path_prefix": "/data/downloads",
		"instances.hardlink_base_dir":           "/data/downloads/hardlinks",
		"external_programs.path":                "/config/scripts/run.sh",
		"instance_backup_settings.custom_path":  "/config/backups",
	} {
		if got := q[where]; got != want {
			t.Errorf("%s = %q, want %q", where, got, want)
		}
	}

	var ignores []string
	if err := json.Unmarshal([]byte(q["orphan_scan_settings.ignore_paths"]), &ignores); err != nil {
		t.Fatalf("ignore_paths: %v", err)
	}
	sort.Strings(ignores)
	wantIgnores := []string{"/data/media/Movies/ignore", "/data/media/keep"}
	if len(ignores) != 2 || ignores[0] != wantIgnores[0] || ignores[1] != wantIgnores[1] {
		t.Errorf("ignore_paths = %v, want %v", ignores, wantIgnores)
	}

	var mappings []struct{ From, To string }
	if err := json.Unmarshal([]byte(q["external_programs.path_mappings"]), &mappings); err != nil {
		t.Fatalf("path_mappings: %v", err)
	}
	if len(mappings) != 1 || mappings[0].From != "/data/downloads/tv" || mappings[0].To != "/data/media/tv" {
		t.Errorf("path_mappings = %+v", mappings)
	}

	// A new pool row, not an edited one: the old text may be referenced elsewhere.
	if !poolHas(t, in.Dir, "http://qbittorrent:8080") {
		t.Error("the rewritten instance host was not interned")
	}
	if !poolHas(t, in.Dir, "http://localhost:8081") {
		t.Error("the old interned value was removed")
	}

	// The caches a scan rebuilds are empty.
	for table, count := range map[string]int{
		"dir_scan_files": 0, "dir_scan_runs": 0, "dir_scan_run_injections": 0,
		"orphan_scan_files": 0, "orphan_scan_runs": 0,
		"instance_backup_items": 0, "instance_backup_runs": 0,
	} {
		if got := countRows(t, in.Dir, table); got != count {
			t.Errorf("%s holds %d rows, want %d", table, got, count)
		}
	}

	// A second pass has nothing to do, and no address is unclassified.
	rep2, err := rewriter.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep2.Changes) != 0 {
		t.Errorf("after Write, Check still reports %v", rep2.Changes)
	}
	if len(rep2.Unclassified) != 0 {
		t.Errorf("after Write, Check reports unclassified addresses: %v", rep2.Unclassified)
	}
}

// TestDataDirOutsideTheConfigIsAGap: a dataDir no rule covers is a gap, and the
// run stops before it writes.
func TestDataDirOutsideTheConfigIsAGap(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	config := strings.Replace(configFixture, "#dataDir = \"/var/db/qui\"",
		"dataDir = \"/mnt/other/qui\"", 1)
	if err := os.WriteFile(filepath.Join(dir, configName), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, dbName), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := plan.Parse([]byte(planYAML))
	if err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "qui", Dir: dir, Plan: p, Targets: targets()}
	rep, err := rewriter.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range rep.Uncovered {
		if u.Key == "dataDir" && u.Path == "/mnt/other/qui" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Uncovered = %v, want the data directory", rep.Uncovered)
	}
	if _, err := rewriter.Write(ctx, in); err == nil {
		t.Error("Write ran with an uncovered data directory")
	}
}

// TestDataDirInsideTheConfigIsFollowed: the database is under the staged config
// and moves with the rest.
func TestDataDirInsideTheConfigIsFollowed(t *testing.T) {
	ctx := context.Background()
	dir := t.TempDir()
	config := strings.Replace(configFixture, "#dataDir = \"/var/db/qui\"",
		"dataDir = \"/srv/apps/qui/state\"", 1)
	if err := os.WriteFile(filepath.Join(dir, configName), []byte(config), 0o600); err != nil {
		t.Fatal(err)
	}
	state := filepath.Join(dir, "state")
	if err := os.MkdirAll(state, 0o755); err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(state, dbName)
	if err := os.WriteFile(dbFile, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitedb.OpenReadWrite(ctx, dbFile)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.ExecContext(ctx, dbFixture); err != nil {
		t.Fatal(err)
	}
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	p, err := plan.Parse([]byte(planYAML))
	if err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "qui", Dir: dir, Plan: p, Targets: targets()}
	rep, err := rewriter.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rep.Changes {
		if c.File == configName && c.Where == "dataDir" && c.What == "path" {
			return
		}
	}
	t.Fatalf("the dataDir under /config was not rewritten: %v", rep.Changes)
}

func TestCheckWritesNothing(t *testing.T) {
	in := setup(t)
	before := rewritetest.TreeHash(t, in.Dir)
	if _, err := rewriter.Check(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if after := rewritetest.TreeHash(t, in.Dir); after != before {
		t.Errorf("Check changed the config: %s -> %s", before, after)
	}
}

// TestInstanceURLResolvesByItsPath: the host column is a whole URL whose path says
// which app it is, and the box's address replaces it, path included.
func TestInstanceURLResolvesByItsPath(t *testing.T) {
	ctx := context.Background()
	in := setup(t)
	in.Plan, _ = plan.Parse([]byte(planYAML + `  - host: panel.example.com
    path: /qbittorrent
    app: qbittorrent
  - host: panel.example.com
    path: /qui
    app: qui
`))
	// Coverage settles it; the rest of the stored path is the source's shape.
	exec(t, in.Dir, `INSERT INTO string_pool (value) VALUES ('https://panel.example.com/qbittorrent/torrents');
		UPDATE instances SET host_id = (SELECT id FROM string_pool WHERE value = 'https://panel.example.com/qbittorrent/torrents') WHERE id = 1;`)
	rep, err := rewriter.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("an instance URL with a path on a host of paths is not settled: %v %v", rep.Uncovered, rep.Unclassified)
	}
	if _, err := rewriter.Write(ctx, in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	if got := query(t, in.Dir)["instances.host"]; got != "http://qbittorrent:8080" {
		t.Errorf("the instance's host = %q, want the box's qBittorrent with the source's path dropped", got)
	}
}

func TestUncoveredPathBlocks(t *testing.T) {
	ctx := context.Background()
	in := setup(t)
	exec(t, in.Dir, `UPDATE dir_scan_directories SET path = '/mnt/other/Movies' WHERE id = 1`)
	rep, err := rewriter.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, u := range rep.Uncovered {
		if u.Key == "dir_scan_directories.path" && u.Path == "/mnt/other/Movies" {
			found = true
		}
	}
	if !found {
		t.Fatalf("Uncovered = %v, want the directory", rep.Uncovered)
	}
	if _, err := rewriter.Write(ctx, in); err == nil {
		t.Error("Write ran with an uncovered path")
	}
}

func TestUnclassifiedAddressBlocks(t *testing.T) {
	ctx := context.Background()
	in := setup(t)
	exec(t, in.Dir, `INSERT OR IGNORE INTO string_pool (value) VALUES ('http://192.0.2.10:8081');
		UPDATE instances SET host_id = (SELECT id FROM string_pool WHERE value = 'http://192.0.2.10:8081') WHERE id = 1;`)
	rep, err := rewriter.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Unclassified) != 1 {
		t.Fatalf("Unclassified = %v", rep.Unclassified)
	}
	if got := rep.Unclassified[0]; got.Host != "192.0.2.10" || got.Port != 8081 || got.Where != "instances.host" {
		t.Errorf("Unclassified[0] = %+v", got)
	}
	in.Plan.Hosts = append(in.Plan.Hosts, plan.HostRule{Host: "192.0.2.10", Leave: true})
	rep, err = rewriter.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Errorf("a leave rule did not settle it: %v", rep.Unclassified)
	}
}

// TestServiceNameConnection: the host rule settles a Service's short name.
func TestServiceNameConnection(t *testing.T) {
	ctx := context.Background()
	in := setup(t)
	rep, err := rewriter.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("the Service name was not settled: %v", rep.Unclassified)
	}
	if _, err := rewriter.Write(ctx, in); err != nil {
		t.Fatal(err)
	}
	if got := query(t, in.Dir)["arr_instances.base_url"]; got != "http://sonarr:8989/sonarr" {
		t.Errorf("arr_instances.base_url = %q", got)
	}
}

func readConfig(t *testing.T, dir string) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, configName))
	if err != nil {
		t.Fatal(err)
	}
	f, err := parseTOML(raw)
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, v := range f.values {
		out[v.key] = v.str
	}
	return out
}

// query reads the changed columns, keyed "table.column".
func query(t *testing.T, dir string) map[string]string {
	t.Helper()
	ctx := context.Background()
	db, err := sqlitedb.OpenReadOnly(ctx, filepath.Join(dir, dbName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	out := map[string]string{}
	read := func(key, sql string, dest *string) {
		if err := db.QueryRowContext(ctx, sql).Scan(dest); err != nil {
			t.Fatalf("%s: %v", key, err)
		}
		out[key] = *dest
	}
	var host, base, path, prefix, hardlink, extPath, mappings, custom, ignores string
	read("instances.host", `SELECT p.value FROM instances i JOIN string_pool p ON i.host_id = p.id WHERE i.id = 1`, &host)
	read("arr_instances.base_url", `SELECT p.value FROM arr_instances a JOIN string_pool p ON a.base_url_id = p.id WHERE a.id = 1`, &base)
	read("dir_scan_directories.path", `SELECT path FROM dir_scan_directories WHERE id = 1`, &path)
	read("dir_scan_directories.qbit_path_prefix", `SELECT qbit_path_prefix FROM dir_scan_directories WHERE id = 1`, &prefix)
	read("instances.hardlink_base_dir", `SELECT hardlink_base_dir FROM instances WHERE id = 1`, &hardlink)
	read("external_programs.path", `SELECT path FROM external_programs WHERE id = 1`, &extPath)
	read("external_programs.path_mappings", `SELECT path_mappings FROM external_programs WHERE id = 1`, &mappings)
	read("instance_backup_settings.custom_path", `SELECT custom_path FROM instance_backup_settings WHERE instance_id = 1`, &custom)
	read("orphan_scan_settings.ignore_paths", `SELECT ignore_paths FROM orphan_scan_settings WHERE id = 1`, &ignores)
	return out
}

func poolHas(t *testing.T, dir, value string) bool {
	t.Helper()
	return countRows(t, dir, "string_pool", "value = ?", value) == 1
}

func countRows(t *testing.T, dir, table string, where ...any) int {
	t.Helper()
	ctx := context.Background()
	db, err := sqlitedb.OpenReadOnly(ctx, filepath.Join(dir, dbName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	sql := "SELECT count(*) FROM " + table
	var args []any
	if len(where) > 0 {
		sql += " WHERE " + where[0].(string)
		args = where[1:]
	}
	var n int
	if err := db.QueryRowContext(ctx, sql, args...).Scan(&n); err != nil {
		t.Fatalf("%s: %v", table, err)
	}
	return n
}

func exec(t *testing.T, dir, sql string) {
	t.Helper()
	ctx := context.Background()
	db, err := sqlitedb.OpenReadWrite(ctx, filepath.Join(dir, dbName))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, sql); err != nil {
		t.Fatal(err)
	}
}

func TestIndexersFollowTheAppsTheyUse(t *testing.T) {
	ctx := context.Background()
	in := setup(t)
	in.Targets["jackett"] = rewrite.Endpoint{Host: "jackett", Port: 9117, URLBase: "/jackett"}
	in.Targets["prowlarr"] = rewrite.Endpoint{Host: "prowlarr", Port: 9696, URLBase: "/prowlarr"}
	var err error
	in.Plan, err = plan.Parse([]byte(strings.Replace(planYAML, "  qui:\n", `  jackett:
    kind: kubernetes
    source: jackett
    config: /srv/apps/jackett
    ports: [9117]
    paths: []
  prowlarr:
    kind: kubernetes
    source: prowlarr
    config: /srv/apps/prowlarr
    ports: [9696]
    paths: []
  qui:
`, 1)))
	if err != nil {
		t.Fatal(err)
	}
	exec(t, in.Dir, `CREATE TABLE torznab_indexers (id INTEGER PRIMARY KEY, name_id INTEGER NOT NULL, base_url_id INTEGER NOT NULL);
		INSERT INTO string_pool (id, value) VALUES
			(101, 'one'), (102, 'two'), (103, 'three'), (104, 'four'), (105, 'five'),
			(111, 'http://127.0.0.1:9117/jackett'), (112, 'http://localhost:9696/prowlarr'),
			(113, 'https://tracker.example.test/api?apikey=secret'), (114, 'http://127.0.0.1:7777/x?apikey=secret'),
			(115, 'http://192.0.2.10:9117/jackett');
		INSERT INTO torznab_indexers VALUES (1, 101, 111), (2, 102, 112), (3, 103, 113), (4, 104, 114), (5, 105, 115);`)
	rep, err := rewriter.Write(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Left) != 2 || rep.Left[0].What != "http://127.0.0.1:7777" || !strings.Contains(rep.Left[0].Detail, `"four"`) || strings.Contains(rep.Left[0].Detail, "secret") || !strings.Contains(rep.Left[1].Detail, `"five" uses http://192.0.2.10:9117. If that is this server`) {
		t.Errorf("Left = %+v, want the address nothing answers, without its key, and the one that may be this server", rep.Left)
	}
	db, err := sqlitedb.OpenReadOnly(ctx, filepath.Join(in.Dir, dbName))
	if err != nil {
		t.Fatal(err)
	}
	rows, err := internRows(ctx, db, "torznab_indexers", "base_url", "base_url_id")
	if err != nil {
		t.Fatal(err)
	}
	db.Close()
	want := map[int64]string{
		1: "http://jackett:9117/jackett", 2: "http://prowlarr:9696/prowlarr",
		3: "https://tracker.example.test/api?apikey=secret", 4: "http://127.0.0.1:7777/x?apikey=secret",
		5: "http://192.0.2.10:9117/jackett",
	}
	for _, r := range rows {
		if r.value != want[r.id] {
			t.Errorf("indexer %d = %q, want %q", r.id, r.value, want[r.id])
		}
	}
	if len(rows) != len(want) {
		t.Errorf("%d indexers, want %d", len(rows), len(want))
	}
}
