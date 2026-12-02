package seerr

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

// settingsFixture is shaped like what Seerr writes (settings/index.ts at
// v3.5.1), in its two-space indentation.
const settingsFixture = `{
  "clientId": "synthetic-client-id",
  "main": {
    "apiKey": "synthetic-api-key",
    "applicationTitle": "Seerr",
    "applicationUrl": "https://requests.example.com",
    "cacheImages": false,
    "localLogin": true
  },
  "plex": {
    "name": "seedbox",
    "machineId": "synthetic-machine",
    "ip": "localhost",
    "port": 32400,
    "useSsl": true,
    "libraries": [
      {
        "id": "1",
        "name": "Movies",
        "enabled": true,
        "type": "movie"
      }
    ],
    "webAppUrl": "https://app.plex.tv/desktop"
  },
  "tautulli": {
    "hostname": "localhost",
    "port": 8181,
    "useSsl": true,
    "apiKey": "synthetic-tautulli-key"
  },
  "radarr": [
    {
      "id": 0,
      "name": "Radarr",
      "hostname": "localhost",
      "port": 7878,
      "apiKey": "synthetic-radarr-key",
      "useSsl": false,
      "baseUrl": "",
      "activeDirectory": "/srv/media/Movies"
    }
  ],
  "sonarr": [
    {
      "id": 1,
      "name": "Sonarr",
      "hostname": "sonarr.default.svc",
      "port": 8989,
      "apiKey": "synthetic-sonarr-key",
      "useSsl": true,
      "baseUrl": "/sonarr-old",
      "activeDirectory": "/srv/media/TV",
      "activeAnimeDirectory": "/srv/media/Anime"
    }
  ]
}
`

// dbFixture is the two root-folder columns after the TypeORM entities
// (OverrideRule.ts:14-19, MediaRequest.ts:548,554 at v3.5.1); a rule may name one
// Arr or both, a request the one it went to.
const dbFixture = `
CREATE TABLE override_rule (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    radarrServiceId integer,
    sonarrServiceId integer,
    rootFolder varchar
);
CREATE TABLE media_request (
    id INTEGER PRIMARY KEY AUTOINCREMENT,
    type varchar,
    serverId integer,
    rootFolder varchar
);
INSERT INTO override_rule (id, radarrServiceId, sonarrServiceId, rootFolder) VALUES (1, 0, NULL, '/srv/media/Movies');
INSERT INTO media_request (id, type, serverId, rootFolder) VALUES (1, 'movie', 0, '/srv/media/Old Requests');
`

const planYAML = `
version: 2
apps:
  plex:
    kind: kubernetes
    source: plex
    config: /srv/apps/plex
    ports: [32400]
    paths: []
  tautulli:
    kind: kubernetes
    source: tautulli
    config: /srv/apps/tautulli
    ports: [8181]
    paths: []
  sonarr:
    kind: kubernetes
    source: sonarr
    config: /srv/apps/sonarr
    ports: [8989]
    # The root folders Seerr stores for an Arr move by the Arr's own table.
    paths:
      - from: /srv/media
        to: /data/media
  radarr:
    kind: kubernetes
    source: radarr
    config: /srv/apps/radarr
    ports: [7878]
    paths:
      - from: /srv/media
        to: /data/media
  seerr:
    kind: kubernetes
    source: seerr
    config: /srv/apps/seerr
    paths:
      - from: /srv/media
        to: /data/media
hosts:
  - service: sonarr.default
    app: sonarr
`

func targets() map[string]rewrite.Endpoint {
	return map[string]rewrite.Endpoint{
		"plex":     {Host: "plex", Port: 32400},
		"tautulli": {Host: "tautulli", Port: 8181},
		"sonarr":   {Host: "sonarr", Port: 8989, URLBase: "/sonarr"},
		"radarr":   {Host: "radarr", Port: 7878, URLBase: "/radarr"},
		"seerr":    {Host: "seerr", Port: 5055},
	}
}

func setup(t *testing.T, settings string) rewrite.Input {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, settingsName), []byte(settings), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "db"), 0o755); err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	path := filepath.Join(dir, filepath.FromSlash(dbName))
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
	return rewrite.Input{App: "seerr", Dir: dir, Plan: p, Targets: targets()}
}

func TestRewritesDirectoriesAndConnections(t *testing.T) {
	ctx := context.Background()
	in := setup(t, settingsFixture)
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("Blocked: uncovered %v, unclassified %v", rep.Uncovered, rep.Unclassified)
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(in.Dir, settingsName))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		`"applicationUrl": "https://requests.example.com"`,
		`"activeDirectory": "/data/media/Movies"`,
		`"activeDirectory": "/data/media/TV"`,
		`"activeAnimeDirectory": "/data/media/Anime"`,
		`"hostname": "radarr"`,
		`"hostname": "sonarr"`,
		`"baseUrl": "/radarr"`,
		`"baseUrl": "/sonarr"`,
		`"ip": "plex"`,
		`"useSsl": false`,
		// the libraries block is not a path and is untouched
		`"webAppUrl": "https://app.plex.tv/desktop"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("settings.json is missing %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, `"localhost"`) || strings.Contains(got, `"sonarr.default.svc"`) {
		t.Errorf("a connection still names the source:\n%s", got)
	}

	// The rule moved; history did not, and was not a gap.
	if got := readColumn(t, in.Dir, "override_rule", "rootFolder"); got != "/data/media/Movies" {
		t.Errorf("override_rule.rootFolder = %q", got)
	}
	// A covered history path is rewritten; the uncovered one is the next test.
	if got := readColumn(t, in.Dir, "media_request", "rootFolder"); got != "/data/media/Old Requests" {
		t.Errorf("media_request.rootFolder = %q", got)
	}

	// A second pass has nothing to do: the connections name the box's endpoints.
	rep2, err := rewriter{}.Check(ctx, in)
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

// TestHistoryPathNeitherBlocksNorRewrites: a completed request is never read
// again, so an uncovered path there is not a gap.
func TestHistoryPathNeitherBlocksNorRewrites(t *testing.T) {
	ctx := context.Background()
	in := setup(t, settingsFixture)
	exec(t, in.Dir, `UPDATE media_request SET rootFolder = '/mnt/other/Requests'`)
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Uncovered) != 0 {
		t.Errorf("Uncovered = %v, want history left alone", rep.Uncovered)
	}
	if rep.Blocked() {
		t.Error("history blocked the migration")
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatal(err)
	}
	if got := readColumn(t, in.Dir, "media_request", "rootFolder"); got != "/mnt/other/Requests" {
		t.Errorf("media_request.rootFolder = %q, want untouched", got)
	}
	// One count line rather than one per row.
	var counted []rewrite.Left
	for _, l := range rep.Left {
		if strings.Contains(l.What, "past request") {
			counted = append(counted, l)
		}
	}
	if len(counted) != 1 {
		t.Fatalf("Left = %+v, want one count line for the requests left", rep.Left)
	}
	// The screen gets the clause, the report the sentence.
	if counted[0].What != "1 past request" || counted[0].Why != "history: seerr never reads it again" {
		t.Errorf("the count line = %+v, want \"1 past request\" and its one reason", counted[0])
	}
	if !strings.Contains(counted[0].Detail, "their folders are history") {
		t.Errorf("the report does not carry the whole sentence: %+v", counted[0])
	}

	// Several are still one line, counted.
	exec(t, in.Dir, `INSERT INTO media_request (id, type, serverId, rootFolder) VALUES (2, 'tv', 1, '/mnt/other/Shows'), (3, 'movie', 0, '/mnt/other/Films')`)
	rep, err = rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	got := ""
	for _, l := range rep.Left {
		if strings.Contains(l.What, "past request") {
			got = l.What
		}
	}
	if got != "3 past requests" {
		t.Errorf("the count line says %q, want 3 past requests", got)
	}
}

// TestMissingBaseURLIsAdded: an Arr served under /sonarr is unreachable without
// baseUrl; it is added in the file's indentation and the file stays valid JSON.
func TestMissingBaseURLIsAdded(t *testing.T) {
	ctx := context.Background()
	settings := strings.Replace(settingsFixture, "      \"baseUrl\": \"\",\n", "", 1)
	if settings == settingsFixture {
		t.Fatal("fixture did not lose its baseUrl")
	}
	in := setup(t, settings)
	if _, err := (rewriter{}).Check(ctx, in); err != nil {
		t.Fatal(err)
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(in.Dir, settingsName))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), `"baseUrl": "/radarr"`) {
		t.Errorf("the radarr entry did not gain its base URL:\n%s", raw)
	}
	var doc map[string]any
	if err := json.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("the rewritten settings file is not JSON: %v\n%s", err, raw)
	}
}

func TestCheckWritesNothing(t *testing.T) {
	in := setup(t, settingsFixture)
	before := treeHash(t, in.Dir)
	if _, err := (rewriter{}).Check(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if after := treeHash(t, in.Dir); after != before {
		t.Errorf("Check changed the config: %s -> %s", before, after)
	}
}

func TestUncoveredLivePathBlocks(t *testing.T) {
	ctx := context.Background()
	in := setup(t, settingsFixture)
	exec(t, in.Dir, `UPDATE override_rule SET rootFolder = '/mnt/other/Movies'`)
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Uncovered) != 1 || rep.Uncovered[0].Key != "override_rule.rootFolder" {
		t.Fatalf("Uncovered = %v", rep.Uncovered)
	}
	if _, err := (rewriter{}).Write(ctx, in); err == nil {
		t.Error("Write ran with an uncovered path")
	}
}

func TestUncoveredSettingsPathBlocks(t *testing.T) {
	ctx := context.Background()
	in := setup(t, strings.Replace(settingsFixture,
		`"activeDirectory": "/srv/media/Movies"`, `"activeDirectory": "/mnt/other/Movies"`, 1))
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Uncovered) != 1 || !strings.Contains(rep.Uncovered[0].Key, "activeDirectory") {
		t.Fatalf("Uncovered = %v", rep.Uncovered)
	}
	// The gap names the Arr: the rule belongs in radarr's paths, not Seerr's.
	if got := rep.Uncovered[0].App; got != "radarr" {
		t.Errorf("Uncovered[0].App = %q, want radarr: an Arr root folder moves by the Arr's table", got)
	}
}

func TestUnclassifiedAddressBlocks(t *testing.T) {
	ctx := context.Background()
	in := setup(t, strings.Replace(settingsFixture,
		"\"hostname\": \"localhost\",\n      \"port\": 7878", "\"hostname\": \"192.0.2.10\",\n      \"port\": 7878", 1))
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if len(rep.Unclassified) != 1 {
		t.Fatalf("Unclassified = %v", rep.Unclassified)
	}
	if got := rep.Unclassified[0]; got.Host != "192.0.2.10" || got.Port != 7878 {
		t.Errorf("Unclassified[0] = %+v", got)
	}
	in.Plan.Hosts = append(in.Plan.Hosts, plan.HostRule{Host: "192.0.2.10", Leave: true})
	rep, err = rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Errorf("a leave rule did not settle it: %v", rep.Unclassified)
	}
}

// TestServiceNameConnection: the host rule settles a Service's DNS form.
func TestServiceNameConnection(t *testing.T) {
	ctx := context.Background()
	in := setup(t, settingsFixture)
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("the Service name was not settled: %v", rep.Unclassified)
	}
}

// TestOverrideRuleNamesBothArrsAndTheyAgree: the one column shared by both Arrs
// is written when both make the same path of it (OverrideRule.ts:14-19).
func TestOverrideRuleNamesBothArrsAndTheyAgree(t *testing.T) {
	ctx := context.Background()
	in := setup(t, settingsFixture)
	exec(t, in.Dir, `UPDATE override_rule SET radarrServiceId = 0, sonarrServiceId = 1, rootFolder = '/srv/media/Shared'`)

	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("a rule both Arrs agree on blocked the run: %v %v", rep.Uncovered, rep.Unclassified)
	}
	if len(rep.Left) != 0 {
		t.Errorf("Left = %+v, want none: both Arrs give the same folder", rep.Left)
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatal(err)
	}
	if got := readColumn(t, in.Dir, "override_rule", "rootFolder"); got != "/data/media/Shared" {
		t.Errorf("override_rule.rootFolder = %q, want /data/media/Shared", got)
	}
}

// TestOverrideRuleBothArrsDisagreeIsLeft: one column cannot be right for two
// libraries, so the rule stays and the report says what each Arr makes of it.
func TestOverrideRuleBothArrsDisagreeIsLeft(t *testing.T) {
	ctx := context.Background()
	in := setup(t, settingsFixture)
	exec(t, in.Dir, `UPDATE override_rule SET radarrServiceId = 0, sonarrServiceId = 1, rootFolder = '/srv/media/Shared'`)
	// Sonarr's library is elsewhere, and both tables still cover the paths.
	in.Plan.Apps["sonarr"] = plan.App{
		Kind: plan.Kubernetes, Source: "sonarr", Config: "/srv/apps/sonarr",
		Ports: []int{8989},
		Paths: []plan.PathRule{{From: "/srv/media", To: "/data/tv"}},
	}

	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("a rule the Arrs disagree about blocked the run: %v %v", rep.Uncovered, rep.Unclassified)
	}
	if len(rep.Left) != 1 || rep.Left[0].What != "/srv/media/Shared" {
		t.Fatalf("Left = %+v, want one entry for /srv/media/Shared", rep.Left)
	}
	if !strings.Contains(rep.Left[0].Why, "disagree") {
		t.Errorf("why = %q, want it to say the Arrs disagree", rep.Left[0].Why)
	}
	if !strings.Contains(rep.Left[0].Detail, "do not agree about /srv/media/Shared") {
		t.Errorf("detail = %q, want the sentence naming the folder", rep.Left[0].Detail)
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatal(err)
	}
	if got := readColumn(t, in.Dir, "override_rule", "rootFolder"); got != "/srv/media/Shared" {
		t.Errorf("override_rule.rootFolder = %q, want it left as it was", got)
	}
}

// TestOverrideRuleWithNoArrIsCalledOut: a rule naming no Arr cannot be placed, so
// it is left and called out.
func TestOverrideRuleWithNoArrIsCalledOut(t *testing.T) {
	ctx := context.Background()
	in := setup(t, settingsFixture)
	exec(t, in.Dir, `UPDATE override_rule SET radarrServiceId = NULL, sonarrServiceId = NULL`)

	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("a rule naming no Arr blocked the run: %v", rep.Uncovered)
	}
	if len(rep.Left) != 1 || !strings.Contains(rep.Left[0].Why, "names no Arr") {
		t.Fatalf("Left = %+v, want one entry saying the rule names no Arr", rep.Left)
	}
}

// TestMediaRequestMovesByTheArrItWasSentTo: type and serverId name the Arr whose
// path the folder is (MediaRequest.ts:548).
func TestMediaRequestMovesByTheArrItWasSentTo(t *testing.T) {
	ctx := context.Background()
	in := setup(t, settingsFixture)
	exec(t, in.Dir, `INSERT INTO media_request (id, type, serverId, rootFolder) VALUES (2, 'tv', 1, '/srv/media/TV')`)
	// Seerr's own table knows nothing about the library; the Arrs' rules move these.
	in.Plan.Apps["seerr"] = plan.App{Kind: plan.Kubernetes, Source: "seerr", Config: "/srv/apps/seerr"}

	if _, err := (rewriter{}).Check(ctx, in); err != nil {
		t.Fatal(err)
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitedb.OpenReadOnly(ctx, filepath.Join(in.Dir, filepath.FromSlash(dbName)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for id, want := range map[int]string{1: "/data/media/Old Requests", 2: "/data/media/TV"} {
		var got string
		if err := db.QueryRowContext(ctx, `SELECT rootFolder FROM media_request WHERE id = ?`, id).Scan(&got); err != nil {
			t.Fatal(err)
		}
		if got != want {
			t.Errorf("media_request %d = %q, want %q", id, got, want)
		}
	}
}

func exec(t *testing.T, dir, sql string) {
	t.Helper()
	ctx := context.Background()
	db, err := sqlitedb.OpenReadWrite(ctx, filepath.Join(dir, filepath.FromSlash(dbName)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.ExecContext(ctx, sql); err != nil {
		t.Fatal(err)
	}
}

func readColumn(t *testing.T, dir, table, column string) string {
	t.Helper()
	ctx := context.Background()
	db, err := sqlitedb.OpenReadOnly(ctx, filepath.Join(dir, filepath.FromSlash(dbName)))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var out string
	if err := db.QueryRowContext(ctx, `SELECT `+column+` FROM `+table+` ORDER BY id LIMIT 1`).Scan(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

// treeHash is every file's name, mode and bytes: a pass that writes changes it.
func treeHash(t *testing.T, dir string) string {
	t.Helper()
	h := sha256.New()
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		h.Write([]byte(rel))
		h.Write([]byte(info.Mode().String()))
		if d.IsDir() {
			return nil
		}
		b, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		h.Write(b)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(h.Sum(nil))
}

// jellyfinSettings is a Seerr set up against a Jellyfin: the server it signs its
// people in to and dials is that block, not Plex's.
const jellyfinSettings = `{
  "main": {
    "apiKey": "synthetic-api-key",
    "applicationUrl": "https://requests.example.com",
    "mediaServerType": 2
  },
  "jellyfin": {
    "ip": "jellyfin.default.svc",
    "port": 8096,
    "useSsl": true,
    "urlBase": "",
    "apiKey": "synthetic-jellyfin-key",
    "externalHostname": "https://jellyfin.example.com"
  }
}`

const jellyfinPlan = `
version: 2
apps:
  jellyfin:
    kind: kubernetes
    source: jellyfin
    config: /srv/apps/jellyfin
    ports: [8096]
  seerr:
    kind: kubernetes
    source: seerr
    config: /srv/apps/seerr
hosts:
  - service: jellyfin.default
    app: jellyfin
`

// TestJellyfinModeMovesTheServerItSignsInTo: a Seerr talks to one media server, and
// on a Jellyfin box that server is the release's. An address left at the source's
// is a request page that cannot sign anyone in.
func TestJellyfinModeMovesTheServerItSignsInTo(t *testing.T) {
	ctx := context.Background()
	in := setup(t, jellyfinSettings)
	p, err := plan.Parse([]byte(jellyfinPlan))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	in.Plan = p
	in.Targets = map[string]rewrite.Endpoint{
		"jellyfin": {Host: "jellyfin", Port: 8096},
		"seerr":    {Host: "seerr", Port: 5055},
	}
	rep, err := rewriter{}.Check(ctx, in)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Blocked() {
		t.Fatalf("Blocked: uncovered %v, unclassified %v", rep.Uncovered, rep.Unclassified)
	}
	if _, err := (rewriter{}).Write(ctx, in); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(filepath.Join(in.Dir, settingsName))
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	for _, want := range []string{
		`"ip": "jellyfin"`,
		`"useSsl": false`,
		// The key is the server's, and the server is the one the snapshot carries.
		`"apiKey": "synthetic-jellyfin-key"`,
		// Where people reach it is not what it dials.
		`"externalHostname": "https://jellyfin.example.com"`,
	} {
		if !strings.Contains(got, want) {
			t.Errorf("settings.json is missing %s:\n%s", want, got)
		}
	}
	if strings.Contains(got, "jellyfin.default.svc") {
		t.Errorf("the jellyfin block still names the source's server:\n%s", got)
	}
}
