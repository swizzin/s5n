package wiring

// The Arr edges out of Seerr: each Sonarr and Radarr this release runs is registered
// as the server that answers its requests, proven by Seerr's own connection test and
// left as the person's everywhere but the reference's own fields.

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/apps"
)

// addSeerrArrs gives the harness a Sonarr and a Radarr, as the release's instances do.
func addSeerrArrs(t *testing.T, r *Runner, f *fakeSeerr) (keys, roots map[string]string) {
	t.Helper()
	keys = map[string]string{}
	roots = map[string]string{}
	for _, spec := range []struct{ name, kind, category string }{
		{"sonarr", "sonarr", "tv"},
		{"radarr", "radarr", "movies"},
	} {
		keys[spec.name], roots[spec.name] = addSeerrArr(t, r, f, spec.name, spec.kind, spec.category, false)
	}
	// The hardlink proof is the data contract's, not this edge's: it has its own tests.
	r.HardlinkCheck = func(_, _ string) *HardlinkCheck { return &HardlinkCheck{OK: true, Nlink: 2, SameDevice: true} }
	return keys, roots
}

// addSeerrArr adds one Arr instance with its own key and a test server that answers
// what the Job asks one for, so the run's own Arr steps pass and only the Seerr edge
// is asserted. The root is returned, and recorded for the fake Seerr's test answer.
func addSeerrArr(t *testing.T, r *Runner, f *fakeSeerr, name, kind, category string, is4k bool) (key, root string) {
	t.Helper()
	dir := t.TempDir()
	key = name + "-key-" + category
	root = filepath.Join(dir, "media", category)
	srv := httptest.NewServer(fakeArrHandler(root))
	t.Cleanup(srv.Close)
	keyFile := filepath.Join(dir, name+"-apikey")
	if err := os.WriteFile(keyFile, []byte(key), 0o600); err != nil {
		t.Fatal(err)
	}
	r.Config.Instances = append(r.Config.Instances, Instance{
		Name: name, Kind: kind, URL: srv.URL, URLBase: "/" + name,
		APIKeyFile: keyFile, Category: category, DownloadCategory: category,
		SavePath: filepath.Join(dir, "downloads", category), RootFolder: root, Is4K: is4k,
	})
	if f.arrRoots == nil {
		f.arrRoots = map[string]string{}
	}
	// The key is the Arr's address as Seerr dials it, which is what the fake's test
	// answer is looked up by.
	f.arrRoots[strings.TrimPrefix(srv.URL, "http://")] = root
	return key, root
}

// instanceURL is one Arr instance's address, after the harness added it.
func instanceURL(t *testing.T, r *Runner, name string) string {
	t.Helper()
	for _, inst := range r.Config.Instances {
		if inst.Name == name {
			return inst.URL
		}
	}
	t.Fatalf("no instance %q in the harness", name)
	return ""
}

// fakeArrHandler is the part of one Arr the Job reads when the release runs no torrent
// client: its ping, its root folders and its hardlink setting.
func fakeArrHandler(root string) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case strings.HasSuffix(r.URL.Path, "/ping"):
			_, _ = w.Write([]byte("OK"))
		case strings.HasSuffix(r.URL.Path, "/api/v3/rootfolder"):
			_ = json.NewEncoder(w).Encode([]any{map[string]any{"path": root, "accessible": true}})
		case strings.HasSuffix(r.URL.Path, "/api/v3/config/mediamanagement"):
			_ = json.NewEncoder(w).Encode(map[string]any{"copyUsingHardlinks": true})
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}
}

// A Plex-mode Seerr has no session the Job can open: its admin is a person's sign-in.
// Seerr's own API key acts as that admin, and the Job writes the Arr servers with it --
// the same writer, rows and record the Jellyfin setup uses.
func TestWiringPlexSeerrWritesItsArrsWithTheAPIKey(t *testing.T) {
	r, f := newSeerrHarness(t)
	r.Config.Seerrs[0].MediaServer = mediaServerPlex
	keys, roots := addSeerrArrs(t, r, f)
	initializedPlexSeerr(t, r, f)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	if f.arrTests != 2 {
		t.Fatalf("Seerr connection tests = %d, want one per Arr before anything was saved", f.arrTests)
	}
	if f.apiKeyCalls == 0 {
		t.Fatal("the Job wrote with no X-Api-Key, and a Plex Seerr has no session to use instead")
	}
	for _, kind := range []string{"sonarr", "radarr"} {
		assertSeerrArr(t, r, f, res, kind, keys[kind], roots[kind])
	}
	assertSeerrArrRecord(t, f, keys)
	if strings.Contains(Summary(res), plexSeerrAPIKey) {
		t.Fatal("the receipt prints Seerr's own API key")
	}
}

// The Arr edges are a reference, not a setup: a second run over an unchanged Seerr
// writes nothing and every row reads unchanged.
func TestWiringPlexSeerrReRunWritesNothing(t *testing.T) {
	r, f := newSeerrHarness(t)
	r.Config.Seerrs[0].MediaServer = mediaServerPlex
	_, _ = addSeerrArrs(t, r, f)
	initializedPlexSeerr(t, r, f)
	ctx := context.Background()
	if _, err := r.Run(ctx); err != nil {
		t.Fatalf("first run: %v", err)
	}
	writes := f.arrWrites
	res, err := r.Run(ctx)
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(res))
	}
	for _, kind := range []string{"sonarr", "radarr"} {
		s := step(res, "seerr/"+kind)
		if s == nil || s.Detail != "unchanged" {
			t.Fatalf("second seerr/%s = %+v, want unchanged", kind, s)
		}
	}
	if f.arrWrites != writes {
		t.Fatalf("the second run wrote %d Seerr server entries, want 0", f.arrWrites-writes)
	}
}

// A Seerr someone pointed at another media server is not this release's Plex instance:
// its servers are the person's, and the Job writes none of them.
func TestWiringPlexSeerrSetUpForAnotherServerIsLeftAlone(t *testing.T) {
	r, f := newSeerrHarness(t)
	r.Config.Seerrs[0].MediaServer = mediaServerPlex
	_, _ = addSeerrArrs(t, r, f)
	f.initialized = true
	f.mediaServer = apps.SeerrServerJellyfin
	// No settings file: reading it is what a write would need, and it must not happen.
	r.Config.Seerrs[0].SettingsFile = filepath.Join(t.TempDir(), "missing", "settings.json")
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	for _, name := range []string{"seerr/sonarr", "seerr/radarr"} {
		s := step(res, name)
		if s == nil || s.Result != stepPending {
			t.Fatalf("%s = %+v, want pending", name, s)
		}
		if !strings.Contains(s.Detail, "another media server") {
			t.Fatalf("%s detail = %q, want it to name the server this Seerr signs people in through", name, s.Detail)
		}
	}
	if f.arrWrites != 0 || f.arrTests != 0 {
		t.Fatalf("a Seerr set up for another server was written (%d writes, %d tests)", f.arrWrites, f.arrTests)
	}
}

// An initialized Plex Seerr whose settings cannot be read is a failed step: without the
// key there is no honest way to write an Arr server, and silence would leave every
// request with nowhere to go.
func TestWiringPlexSeerrWithNoSettingsFileFailsTheStep(t *testing.T) {
	r, f := newSeerrHarness(t)
	r.Config.Seerrs[0].MediaServer = mediaServerPlex
	_, _ = addSeerrArrs(t, r, f)
	f.initialized = true
	f.mediaServer = apps.SeerrServerPlex
	r.Config.Seerrs[0].SettingsFile = filepath.Join(t.TempDir(), "settings.json")
	res, err := r.Run(context.Background())
	if err == nil {
		t.Fatalf("run succeeded without Seerr's API key\n%s", Summary(res))
	}
	if s := step(res, "seerr/apikey"); s == nil || s.Result != "failed" {
		t.Fatalf("seerr/apikey = %+v, want failed", s)
	}
	if f.arrTests != 0 || f.arrWrites != 0 {
		t.Fatalf("Seerr was called without its key (%d tests, %d writes)", f.arrTests, f.arrWrites)
	}
}

// plexSeerrAPIKey stands in for the key Seerr writes to its settings.
const plexSeerrAPIKey = "seerr-api-key-7f3a"

// initializedPlexSeerr makes the fake an initialized Plex instance and gives the Job
// the settings file its key lives in.
func initializedPlexSeerr(t *testing.T, r *Runner, f *fakeSeerr) {
	t.Helper()
	f.initialized = true
	f.mediaServer = apps.SeerrServerPlex
	f.apiKey = plexSeerrAPIKey
	path := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(path, []byte(`{"main":{"apiKey":"`+plexSeerrAPIKey+`"}}`), 0o600); err != nil {
		t.Fatal(err)
	}
	r.Config.Seerrs[0].SettingsFile = path
}

// A fresh Jellyfin-mode Seerr gets both Arrs: the address it dials, the key it proves,
// the root folder and quality profile the Arr reports, and Seerr's default for each
// kind. A request then has somewhere to go.
func TestWiringSeerrRegistersEveryArr(t *testing.T) {
	r, f := newSeerrHarness(t)
	keys, roots := addSeerrArrs(t, r, f)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	if f.arrTests != 2 {
		t.Fatalf("Seerr connection tests = %d, want one per Arr before anything was saved", f.arrTests)
	}
	for _, kind := range []string{"sonarr", "radarr"} {
		assertSeerrArr(t, r, f, res, kind, keys[kind], roots[kind])
	}
	assertSeerrArrRecord(t, f, keys)
}

// assertSeerrArr checks the entry Seerr holds for one Arr, field by field.
func assertSeerrArr(t *testing.T, r *Runner, f *fakeSeerr, res *Result, kind, key, root string) {
	t.Helper()
	row := step(res, "seerr/"+kind)
	if row == nil || row.Result != "ok" || row.Detail != "created" {
		t.Fatalf("seerr/%s = %+v, want ok/created\n%s", kind, row, Summary(res))
	}
	rows := f.arrs[kind]
	if len(rows) != 1 {
		t.Fatalf("Seerr holds %d %s servers, want 1", len(rows), kind)
	}
	got := rows[0]
	wantHost, wantPort, err := hostPort(instanceURL(t, r, kind))
	if err != nil {
		t.Fatal(err)
	}
	if got["hostname"] != wantHost || int(got["port"].(float64)) != wantPort {
		t.Errorf("%s dials %v:%v, want the release's %s:%d", kind, got["hostname"], got["port"], wantHost, wantPort)
	}
	if got["apiKey"] != key {
		t.Errorf("%s key = %v, want the release Secret's", kind, got["apiKey"])
	}
	if got["baseUrl"] != "/"+kind {
		t.Errorf("%s baseUrl = %v, want the chart's /%s", kind, got["baseUrl"], kind)
	}
	if got["activeProfileId"] != float64(6) || got["activeProfileName"] != "HD-1080p" {
		t.Errorf("%s profile = %v/%v, want the Arr's first, 6/HD-1080p", kind, got["activeProfileId"], got["activeProfileName"])
	}
	if got["activeDirectory"] != root {
		t.Errorf("%s activeDirectory = %v, want %s", kind, got["activeDirectory"], root)
	}
	if got["isDefault"] != true {
		t.Errorf("%s isDefault = %v, want true: a request needs a default server", kind, got["isDefault"])
	}
}

// assertSeerrArrRecord checks the ownership record is by id and fingerprint and carries
// no key. Seerr's first entry has id 0, so presence is what says it is box's.
func assertSeerrArrRecord(t *testing.T, f *fakeSeerr, keys map[string]string) {
	t.Helper()
	rec, err := ParseOwnedRecord([]byte(f.cm["owned.json"]))
	if err != nil {
		t.Fatalf("owned.json: %v", err)
	}
	for _, kind := range []string{"sonarr", "radarr"} {
		_, fingerprint, recorded := rec.SeerrServer("seerr", kind)
		if !recorded {
			t.Errorf("owned.json does not record the %s server", kind)
		}
		if fingerprint != apps.SecretFingerprint(keys[kind]) {
			t.Errorf("%s fingerprint = %q, want the sha256 of its key", kind, fingerprint)
		}
	}
	if raw := f.cm["owned.json"]; strings.Contains(raw, keys["sonarr"]) || strings.Contains(raw, keys["radarr"]) {
		t.Fatalf("owned.json carries an Arr key: %s", raw)
	}
}

// A migrated Seerr holds the operator's own entries, named and switched as they chose.
// The Job adopts the one at the release's address, keeps the name and every switch it
// does not own, and brings the reference's fields to what this release runs.
func TestWiringSeerrAdoptsTheMigratedServer(t *testing.T) {
	r, f := newSeerrHarness(t)
	keys, roots := addSeerrArrs(t, r, f)
	// A Seerr this Job set up on an earlier run: its record is what says so, and the
	// person may have renamed the entry since.
	f.initialized = true
	f.mediaServer = 2
	f.serverIP = "jellyfin"
	f.cm = map[string]string{"owned.json": `{"version":1,"seerr":{"seerr":{"initialized":true}}}`}
	host, port, err := hostPort(instanceURL(t, r, "sonarr"))
	if err != nil {
		t.Fatal(err)
	}
	f.arrs = map[string][]map[string]any{
		"sonarr": {{
			"id": float64(0), "name": "My Sonarr", "hostname": host, "port": float64(port),
			"apiKey": "stale-key", "useSsl": false, "baseUrl": "/sonarr",
			"activeProfileId": float64(1), "activeProfileName": "Any",
			"activeDirectory": "/library/TV", "is4k": false, "isDefault": false,
			"tags": []any{float64(3)}, "syncEnabled": false, "preventSearch": true,
			"seriesType": "daily",
		}},
	}
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	row := step(res, "seerr/sonarr")
	if row == nil || row.Result != "ok" || row.Detail != "updated" {
		t.Fatalf("seerr/sonarr = %+v, want ok/updated\n%s", row, Summary(res))
	}
	rows := f.arrs["sonarr"]
	if len(rows) != 1 {
		t.Fatalf("Seerr holds %d sonarr servers, want the one it adopted", len(rows))
	}
	got := rows[0]
	if got["name"] != "My Sonarr" {
		t.Errorf("name = %v, want the operator's left alone", got["name"])
	}
	if got["apiKey"] != keys["sonarr"] {
		t.Errorf("apiKey = %v, want the release Secret's", got["apiKey"])
	}
	if got["activeDirectory"] != roots["sonarr"] {
		t.Errorf("activeDirectory = %v, want the release's path %s", got["activeDirectory"], roots["sonarr"])
	}
	if got["isDefault"] != true {
		t.Errorf("isDefault = %v, want true", got["isDefault"])
	}
	// The switches the Job does not own survive the adoption.
	if got["syncEnabled"] != false || got["preventSearch"] != true || got["seriesType"] != "daily" {
		t.Errorf("the person's switches changed: syncEnabled=%v preventSearch=%v seriesType=%v", got["syncEnabled"], got["preventSearch"], got["seriesType"])
	}
	if tags, _ := got["tags"].([]any); len(tags) != 1 {
		t.Errorf("tags = %v, want the person's one left alone", got["tags"])
	}
	// A second run finds the same entry by the id it recorded and writes nothing.
	writes := f.arrWrites
	second, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(second))
	}
	if s := step(second, "seerr/sonarr"); s == nil || s.Detail != "unchanged" {
		t.Fatalf("second seerr/sonarr = %+v, want unchanged", s)
	}
	if f.arrWrites != writes {
		t.Fatalf("the second run wrote %d Seerr server entries, want 0", f.arrWrites-writes)
	}
}

// A Seerr set up before this Job is the person's: the Job cannot sign in as their
// account, and signing in as the box's would create a second user. Its Arr rows say
// the entries are theirs and nothing is written.
func TestWiringSeerrLeavesAPersonSServersAlone(t *testing.T) {
	r, f := newSeerrHarness(t)
	_, _ = addSeerrArrs(t, r, f)
	f.initialized = true
	f.mediaServer = 2
	f.serverIP = "jellyfin"
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	if f.signIns != 0 {
		t.Fatalf("the Job signed in to a Seerr it did not set up (%d sign-ins)", f.signIns)
	}
	for _, name := range []string{"seerr/sonarr", "seerr/radarr"} {
		s := step(res, name)
		if s == nil || s.Result != stepPending {
			t.Fatalf("%s = %+v, want pending", name, s)
		}
		if !strings.Contains(s.Detail, "person's") {
			t.Errorf("%s detail = %q, want it to say the entries are the person's", name, s.Detail)
		}
	}
	if f.arrWrites != 0 || f.arrTests != 0 {
		t.Fatalf("a person's Seerr was written (%d writes, %d tests)", f.arrWrites, f.arrTests)
	}
}

// Without an admin session there is nothing to write through: a Plex-mode box's rows
// say what the person has to do, and Seerr keeps the state it had.
func TestWiringSeerrArrRowsArePendingWithoutAnAdmin(t *testing.T) {
	r, f := newSeerrHarness(t)
	_, _ = addSeerrArrs(t, r, f)
	r.Config.Seerrs[0].MediaServer = mediaServerPlex
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	for _, name := range []string{"seerr/sonarr", "seerr/radarr"} {
		s := step(res, name)
		if s == nil || s.Result != stepPending {
			t.Fatalf("%s = %+v, want pending\n%s", name, s, Summary(res))
		}
		if !strings.Contains(s.Detail, "sign in") {
			t.Errorf("%s detail = %q, want the sign-in that clears it", name, s.Detail)
		}
	}
	if f.arrWrites != 0 || f.arrTests != 0 {
		t.Fatalf("a Plex-mode Seerr was written (%d writes, %d tests)", f.arrWrites, f.arrTests)
	}
}

// A connection Seerr's own test refuses is a failed step: a server entry saved with a
// key or an address that does not work sends every request nowhere.
func TestWiringSeerrArrTestRefusedFailsTheStep(t *testing.T) {
	r, f := newSeerrHarness(t)
	_, _ = addSeerrArrs(t, r, f)
	f.failArrTest = true
	res, err := r.Run(context.Background())
	if err == nil {
		t.Fatalf("run succeeded with a refused Arr connection test\n%s", Summary(res))
	}
	s := step(res, "seerr/sonarr")
	if s == nil || s.Result != "failed" {
		t.Fatalf("seerr/sonarr = %+v, want failed", s)
	}
	if f.arrWrites != 0 {
		t.Fatalf("Seerr was written %d time(s) after a refused test", f.arrWrites)
	}
}

// An Arr deleted in Seerr's UI is created again from the recorded entry, not left
// pointing at nothing.
func TestWiringSeerrRecreatesADeletedServer(t *testing.T) {
	r, f := newSeerrHarness(t)
	_, _ = addSeerrArrs(t, r, f)
	ctx := context.Background()
	if _, err := r.Run(ctx); err != nil {
		t.Fatal(err)
	}
	f.arrs["radarr"] = nil
	res, err := r.Run(ctx)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	s := step(res, "seerr/radarr")
	if s == nil || s.Result != "ok" {
		t.Fatalf("seerr/radarr = %+v, want ok", s)
	}
	if len(f.arrs["radarr"]) != 1 {
		t.Fatalf("Seerr holds %d radarr servers, want the one created again", len(f.arrs["radarr"]))
	}
}

// The test endpoint is behind the admin session, as every settings route is: a box
// whose account is refused fails the login row and leaves Seerr's servers alone.
func TestWiringSeerrArrEdgesStayPendingWhenTheAccountIsRefused(t *testing.T) {
	r, f := newSeerrHarness(t)
	_, _ = addSeerrArrs(t, r, f)
	f.refusal = http.StatusUnauthorized
	f.code = "INVALID_CREDENTIALS"
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("a refused account failed the run: %v\n%s", err, Summary(res))
	}
	for _, name := range []string{"seerr/sonarr", "seerr/radarr"} {
		if s := step(res, name); s == nil || s.Result != stepPending {
			t.Fatalf("%s = %+v, want pending", name, s)
		}
	}
	if f.arrTests != 0 || f.arrWrites != 0 {
		t.Fatalf("Seerr was called without a session (%d tests, %d writes)", f.arrTests, f.arrWrites)
	}
}

// A 4K pair is two servers of one kind, and Seerr tells them apart only by is4k: both
// are default for their own kind.
func TestWiringSeerrMarksThe4KServer(t *testing.T) {
	r, f := newSeerrHarness(t)
	_, _ = addSeerrArrs(t, r, f)
	_, root := addSeerrArr(t, r, f, "sonarr-4k", "sonarr", "tv-4k", true)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	if s := step(res, "seerr/sonarr-4k"); s == nil || s.Result != "ok" {
		t.Fatalf("seerr/sonarr-4k = %+v, want ok\n%s", s, Summary(res))
	}
	var fourK map[string]any
	for _, row := range f.arrs["sonarr"] {
		if row["is4k"] == true {
			fourK = row
		}
	}
	if fourK == nil {
		t.Fatalf("no sonarr entry is marked 4K: %v", f.arrs["sonarr"])
	}
	if fourK["activeDirectory"] != root {
		t.Errorf("4K activeDirectory = %v", fourK["activeDirectory"])
	}
	if fourK["name"] != "Sonarr 4K" {
		t.Errorf("4K name = %v, want Sonarr 4K", fourK["name"])
	}
}
