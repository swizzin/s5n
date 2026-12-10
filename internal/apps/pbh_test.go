package apps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// fakePbh answers like PBH v9.5.4: wrapped answers, string-keyed downloaders, PUT
// creating and PATCH replacing, and a status with the stored config. Its two real
// failures are reproduced: a config without basicAuth throws in saveToYaml (500), and
// a second PUT is refused (400).
type fakePbh struct {
	mu        sync.Mutex
	token     string
	order     []string // ids, in insertion order
	cfg       map[string]Item
	status    map[string]string
	statusMsg map[string]string
	listCalls int
	puts      int
	patches   int
	deletes   int
	requests  int
	// healthyAfter flips to HEALTHY after that many reads, as PBH's poll loop does.
	healthyAfter int
	statusReads  int
	saveFails    bool // a save that answers 500 like PBH's own NPE
}

func newFakePbh(t *testing.T) (*fakePbh, *httptest.Server) {
	t.Helper()
	f := &fakePbh{token: "pbh-token", cfg: map[string]Item{}, status: map[string]string{}, statusMsg: map[string]string{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, srv
}

func (f *fakePbh) write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakePbh) ok(w http.ResponseWriter, status int, data any) {
	f.write(w, status, map[string]any{"success": true, "message": nil, "data": data})
}

func (f *fakePbh) fail(w http.ResponseWriter, status int, msg string) {
	f.write(w, status, map[string]any{"success": false, "message": msg, "data": nil})
}

func (f *fakePbh) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.requests++

	// The real gate: a token in an Authorization: Bearer header, or nothing.
	if f.token != "" && r.Header.Get("Authorization") != "Bearer "+f.token {
		f.fail(w, http.StatusForbidden, "Not logged in")
		return
	}

	path := r.URL.Path
	switch {
	case path == "/api/metadata/manifest":
		f.ok(w, http.StatusOK, map[string]any{"version": map[string]any{"version": "9.5.4"}})

	case path == "/api/downloaders" && r.Method == http.MethodGet:
		f.listCalls++
		out := []map[string]any{}
		for _, id := range f.order {
			c := f.cfg[id]
			// The list reports the API endpoint, not the configured one.
			endpoint := c.Str("endpoint")
			if c.Str("type") == "qbittorrent" {
				endpoint += "/api/v2"
			}
			out = append(out, map[string]any{
				"id": id, "name": c.Str("name"), "endpoint": endpoint,
				"type": c.Str("type"), "paused": c.Bool("paused"),
			})
		}
		f.ok(w, http.StatusOK, out)

	case path == "/api/downloaders" && r.Method == http.MethodPut:
		f.puts++
		var body struct {
			ID     string `json:"id"`
			Config Item   `json:"config"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		missingBasicAuth := false
		if _, ok := body.Config["basicAuth"]; !ok && body.Config.Str("type") == "qbittorrent" {
			missingBasicAuth = true
		}
		if missingBasicAuth || f.saveFails {
			// saveToYaml dereferences basicAuth with no nil check
			// (QBittorrentConfigImpl.saveToYaml:60); the exception handler turns
			// it into a 500 after the downloader is already registered.
			f.order = append(f.order, body.ID)
			f.cfg[body.ID] = body.Config
			f.fail(w, http.StatusInternalServerError, "An internal server error occurred while processing the WebAPI request, please check the console logs")
			return
		}
		if _, exists := f.cfg[body.ID]; exists {
			f.fail(w, http.StatusBadRequest, "Downloader creation failed: a downloader with this name or id already exists")
			return
		}
		for _, id := range f.order {
			if strings.EqualFold(f.cfg[id].Str("name"), body.Config.Str("name")) {
				f.fail(w, http.StatusBadRequest, "Downloader creation failed: a downloader with this name or id already exists")
				return
			}
		}
		f.order = append(f.order, body.ID)
		f.cfg[body.ID] = body.Config
		f.status[body.ID] = "UNKNOWN"
		f.statusMsg[body.ID] = "PeerBanHelper not connected to this downloader yet"
		f.ok(w, http.StatusCreated, nil)

	case strings.HasPrefix(path, "/api/downloaders/") && strings.HasSuffix(path, "/status") && r.Method == http.MethodGet:
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/downloaders/"), "/status")
		c, ok := f.cfg[id]
		if !ok {
			f.fail(w, http.StatusNotFound, "Downloader not exists")
			return
		}
		f.statusReads++
		if f.healthyAfter > 0 && f.statusReads >= f.healthyAfter {
			f.status[id] = "HEALTHY"
			f.statusMsg[id] = "Currently working normally"
		}
		st := f.status[id]
		if st == "" {
			st = "UNKNOWN"
		}
		f.ok(w, http.StatusOK, map[string]any{
			"lastStatus": st, "lastStatusMessage": f.statusMsg[id],
			"activeTorrents": 0, "activePeers": 0, "config": c, "paused": c.Bool("paused"),
		})

	case strings.HasPrefix(path, "/api/downloaders/") && r.Method == http.MethodDelete:
		f.deletes++
		id := strings.TrimPrefix(path, "/api/downloaders/")
		if _, ok := f.cfg[id]; !ok {
			f.fail(w, http.StatusNotFound, "Downloader not exists")
			return
		}
		delete(f.cfg, id)
		delete(f.status, id)
		delete(f.statusMsg, id)
		for i, got := range f.order {
			if got == id {
				f.order = append(f.order[:i], f.order[i+1:]...)
				break
			}
		}
		f.ok(w, http.StatusOK, nil)

	case strings.HasPrefix(path, "/api/downloaders/") && r.Method == http.MethodPatch:
		f.patches++
		id := strings.TrimPrefix(path, "/api/downloaders/")
		if _, ok := f.cfg[id]; !ok {
			f.fail(w, http.StatusNotFound, "Downloader not exists")
			return
		}
		var body struct {
			Config Item `json:"config"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.cfg[id] = body.Config
		f.status[id] = "UNKNOWN"
		f.statusMsg[id] = "PeerBanHelper not connected to this downloader yet"
		f.ok(w, http.StatusOK, nil)

	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}
}

// pbhSpec is the downloader the Job describes: no trailing slash, no /api/v2.
func pbhSpec(password string) PbhDownloaderSpec {
	return PbhDownloaderSpec{
		ID: "qbittorrent", Type: PbhQbittorrent, Name: "qBittorrent",
		Endpoint: "http://qbittorrent:8080", Username: "admin", Password: password,
	}
}

// pbhTransmissionSpec is the second downloader: the daemon's RPC path, no login.
func pbhTransmissionSpec() PbhDownloaderSpec {
	return PbhDownloaderSpec{
		ID: "transmission", Type: PbhTransmission, Name: "Transmission",
		Endpoint: "http://transmission:9091", RPCURL: "/transmission/rpc",
	}
}

// pbhWiringSpec is the Job's downloader: no login, because qBittorrent skips it.
func pbhWiringSpec() PbhDownloaderSpec {
	spec := pbhSpec("")
	spec.Username = ""
	return spec
}

// A first run creates the whole config and returns the id it lives under.
func TestPbhCreatesDownloader(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")

	res, err := p.EnsureDownloader(context.Background(), pbhSpec("hunter2"), "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if res.Change != Created || res.StringID != "qbittorrent" {
		t.Fatalf("result = %+v, want created under id qbittorrent", res)
	}
	stored := f.cfg["qbittorrent"]
	if stored == nil {
		t.Fatal("nothing was stored")
	}
	if stored.Str("endpoint") != "http://qbittorrent:8080" || stored.Str("username") != "admin" ||
		stored.Str("password") != "hunter2" || stored.Str("type") != "qbittorrent" {
		t.Fatalf("stored config = %+v", stored)
	}
	if _, ok := stored["basicAuth"]; !ok {
		t.Fatal("the create carried no basicAuth: PBH's save throws on that")
	}
}

// A second run writes nothing at all: no second PUT (which PBH would refuse),
// no PATCH.
func TestPbhEnsureDownloaderIsIdempotent(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	spec := pbhSpec("hunter2")
	if _, err := p.EnsureDownloader(ctx, spec, ""); err != nil {
		t.Fatalf("create: %v", err)
	}

	res, err := p.EnsureDownloader(ctx, spec, "qbittorrent")
	if err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	if res.Change != Unchanged {
		t.Fatalf("second ensure = %+v, want unchanged", res)
	}
	if f.puts != 1 || f.patches != 0 {
		t.Fatalf("second ensure made %d PUTs and %d PATCHes, want 1 and 0", f.puts, f.patches)
	}
}

// An update overlays the owned fields; a person's name and other settings survive.
func TestPbhUpdateKeepsFieldsItDoesNotOwn(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	spec := pbhSpec("hunter2")
	if _, err := p.EnsureDownloader(ctx, spec, ""); err != nil {
		t.Fatalf("create: %v", err)
	}
	// What a person does in PBH's UI: rename it, pause it, shadow-ban instead,
	// and point the login at a different user.
	edited := f.cfg["qbittorrent"].Clone()
	edited["name"] = "qBit (mine)"
	edited["paused"] = true
	edited["useShadowBan"] = true
	edited["username"] = "someone-else"
	f.cfg["qbittorrent"] = edited

	if _, err := p.EnsureDownloader(ctx, spec, "qbittorrent"); err != nil {
		t.Fatalf("ensure after the edit: %v", err)
	}
	stored := f.cfg["qbittorrent"]
	if stored.Str("name") != "qBit (mine)" || !stored.Bool("paused") || !stored.Bool("useShadowBan") {
		t.Fatalf("the update overwrote fields s5n does not own: %+v", stored)
	}
	if stored.Str("username") != "admin" || stored.Str("password") != "hunter2" {
		t.Fatalf("the update did not restore the owned login: %+v", stored)
	}
}

// The list reports /api/v2 while the config stores the plain endpoint, so the status
// config is what the update compares.
func TestPbhDoesNotDriftOnTheApiEndpoint(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	spec := pbhSpec("hunter2")
	if _, err := p.EnsureDownloader(ctx, spec, ""); err != nil {
		t.Fatalf("create: %v", err)
	}
	if got := f.cfg["qbittorrent"].Str("endpoint"); got != "http://qbittorrent:8080" {
		t.Fatalf("stored endpoint = %q", got)
	}
	res, err := p.EnsureDownloader(ctx, spec, "qbittorrent")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if res.Change != Unchanged || len(res.Drift) != 0 {
		t.Fatalf("result = %+v (drift %+v), want unchanged", res, res.Drift)
	}
}

// An owned field changed in the UI is restored and reported.
func TestPbhRestoresDriftedEndpoint(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	spec := pbhSpec("hunter2")
	if _, err := p.EnsureDownloader(ctx, spec, ""); err != nil {
		t.Fatalf("create: %v", err)
	}
	edited := f.cfg["qbittorrent"].Clone()
	edited["endpoint"] = "http://example.com:9000"
	f.cfg["qbittorrent"] = edited

	res, err := p.EnsureDownloader(ctx, spec, "qbittorrent")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if res.Change != Updated || len(res.Drift) != 1 || res.Drift[0].Field != "endpoint" {
		t.Fatalf("result = %+v, want one drifted endpoint restored", res)
	}
	if got := f.cfg["qbittorrent"].Str("endpoint"); got != "http://qbittorrent:8080" {
		t.Fatalf("endpoint = %q, want the data contract's", got)
	}
}

// A hand-added downloader is adopted by name; PBH refuses a duplicate.
func TestPbhAdoptsDownloaderByName(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	adopted := pbhCreateConfig(pbhSpec("old-pass"))
	adopted["endpoint"] = "http://elsewhere:8080"
	f.cfg["mine"] = adopted
	f.order = append(f.order, "mine")
	f.status["mine"] = "HEALTHY"

	res, err := p.EnsureDownloader(ctx, pbhSpec("hunter2"), "")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if res.Change != Updated || res.StringID != "mine" {
		t.Fatalf("result = %+v, want an update of the adopted downloader", res)
	}
	if f.puts != 0 || f.patches != 1 {
		t.Fatalf("adoption made %d PUTs and %d PATCHes, want 0 and 1", f.puts, f.patches)
	}
	if got := f.cfg["mine"].Str("password"); got != "hunter2" {
		t.Fatalf("adopted downloader holds %q", got)
	}
}

// Config migration 32 re-keys downloaders to a UUID
// (MainConfigUpdateScript.assignUniqueIdForDownloader), so a migrated id is stale:
// the row at the release's endpoint is taken over and its real id returned.
func TestPbhAdoptsTheReKeyedDownloader(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	const uuid = "772230f0-0000-4000-8000-000000000000"
	migrated := pbhCreateConfig(pbhSpec("source-pass"))
	migrated["name"] = "source-qbit"
	f.cfg[uuid] = migrated
	f.order = append(f.order, uuid)
	f.status[uuid] = "HEALTHY"

	res, err := p.EnsureDownloader(ctx, pbhWiringSpec(), "source-qbit")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if res.Change != Updated || res.StringID != uuid || res.Recreated {
		t.Fatalf("result = %+v, want an update of the downloader under %s", res, uuid)
	}
	if f.puts != 0 || f.patches != 1 {
		t.Fatalf("adoption made %d PUTs and %d PATCHes, want 0 and 1", f.puts, f.patches)
	}
	if got := f.cfg[uuid].Str("endpoint"); got != "http://qbittorrent:8080" {
		t.Fatalf("adopted downloader dials %q", got)
	}

	// The caller records what the call returned, so the next run is addressed
	// by the id PBH really stores and has nothing left to do.
	again, err := p.EnsureDownloader(ctx, pbhWiringSpec(), uuid)
	if err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	if again.Change != Unchanged || again.StringID != uuid {
		t.Fatalf("second ensure = %+v, want unchanged under %s", again, uuid)
	}
	if f.puts != 0 || f.patches != 1 {
		t.Fatalf("after recording the new id PBH saw %d PUTs and %d PATCHes, want 0 and 1", f.puts, f.patches)
	}
}

// The endpoint is looked for first and the name is the fallback.
func TestPbhAdoptsTheDownloaderWithTheSpecsName(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	adopted := pbhCreateConfig(pbhSpec("old-pass"))
	adopted["endpoint"] = "http://elsewhere:8080"
	f.cfg["renamed"] = adopted
	f.order = append(f.order, "renamed")
	f.status["renamed"] = "HEALTHY"

	res, err := p.EnsureDownloader(ctx, pbhWiringSpec(), "stale-id")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if res.Change != Updated || res.StringID != "renamed" || res.Recreated {
		t.Fatalf("result = %+v, want an update of the downloader named qBittorrent", res)
	}
	if f.puts != 0 || f.patches != 1 {
		t.Fatalf("adoption made %d PUTs and %d PATCHes, want 0 and 1", f.puts, f.patches)
	}
	if got := f.cfg["renamed"].Str("endpoint"); got != "http://qbittorrent:8080" {
		t.Fatalf("adopted downloader dials %q, want the data contract's", got)
	}
}

// Two on one endpoint are a refusal that names both.
func TestPbhRefusesTwoDownloadersAtTheSameEndpoint(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")

	for _, id := range []string{"first", "second"} {
		cfg := pbhCreateConfig(pbhSpec("source-pass"))
		cfg["name"] = id
		f.cfg[id] = cfg
		f.order = append(f.order, id)
		f.status[id] = "HEALTHY"
	}

	_, err := p.EnsureDownloader(context.Background(), pbhWiringSpec(), "stale-id")
	if err == nil {
		t.Fatal("ensure picked one of two downloaders on the same endpoint")
	}
	for _, want := range []string{"first", "second"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want it to name %q", err, want)
		}
	}
	if f.puts != 0 || f.patches != 0 {
		t.Fatalf("the refusal wrote: %d PUTs, %d PATCHes", f.puts, f.patches)
	}
}

// A recorded id stays authoritative beside a second downloader.
func TestPbhOwnedIDWinsOverTheEndpoint(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	owned := pbhCreateConfig(pbhWiringSpec())
	f.cfg["mine"] = owned
	f.order = append(f.order, "mine")
	f.status["mine"] = "HEALTHY"
	other := pbhCreateConfig(pbhSpec("source-pass"))
	other["name"] = "someone-else"
	f.cfg["theirs"] = other
	f.order = append(f.order, "theirs")
	f.status["theirs"] = "HEALTHY"

	res, err := p.EnsureDownloader(ctx, pbhWiringSpec(), "mine")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if res.Change != Unchanged || res.StringID != "mine" {
		t.Fatalf("result = %+v, want the owned downloader untouched", res)
	}
	if f.puts != 0 || f.patches != 0 {
		t.Fatalf("ensure wrote: %d PUTs, %d PATCHes", f.puts, f.patches)
	}
}

// A gone recorded id means deleted: recreate and name it.
func TestPbhRecreatesADeletedDownloader(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")

	res, err := p.EnsureDownloader(context.Background(), pbhSpec("hunter2"), "was-here")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if res.Change != Created || !res.Recreated || res.PreviousStringID != "was-here" {
		t.Fatalf("result = %+v, want a recreate naming was-here", res)
	}
	if f.cfg["qbittorrent"] == nil {
		t.Fatal("nothing was created")
	}
}

// PBH's save can fail after registering: a 500 is not a success.
func TestPbhReportsA500WithTheAppsMessage(t *testing.T) {
	f, srv := newFakePbh(t)
	f.saveFails = true
	p := NewPbh(srv.URL, "pbh-token")

	_, err := p.EnsureDownloader(context.Background(), pbhSpec("hunter2"), "")
	if err == nil {
		t.Fatal("ensure succeeded although PBH answered 500")
	}
	for _, want := range []string{"create pbh downloader", "Internal Server Error", "internal server error occurred"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %v, want it to contain %q", err, want)
		}
	}
}

// A wrong token is refused 403 and waiting cannot fix it: PBH blacklists after ten
// failures, so the wait gives up on the first.
func TestPbhWrongTokenIsRefusedWithoutRetrying(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "not-the-token")

	err := p.WaitReady(context.Background(), 30*time.Second)
	if err == nil {
		t.Fatal("WaitReady succeeded with a token PBH does not accept")
	}
	if !IsForbidden(err) {
		t.Fatalf("error = %v, want a 403", err)
	}
	if f.requests != 1 {
		t.Fatalf("PBH saw %d requests, want 1: a refused token is not retried", f.requests)
	}
}

// HEALTHY is the proof of login; until the poll loop runs it is UNKNOWN, so the wait
// polls.
func TestPbhWaitHealthy(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	if _, err := p.EnsureDownloader(ctx, pbhSpec("hunter2"), ""); err != nil {
		t.Fatalf("create: %v", err)
	}
	f.healthyAfter = 2 // UNKNOWN on the first read, HEALTHY on the second
	status, err := p.WaitHealthy(ctx, "qbittorrent", 10*time.Second)
	if err != nil {
		t.Fatalf("wait: %v", err)
	}
	if status != "HEALTHY" {
		t.Fatalf("status = %q", status)
	}

	// A downloader PBH reports as ERROR never becomes healthy, and the error
	// carries the app's own sentence.
	f.status["qbittorrent"] = "ERROR"
	f.statusMsg["qbittorrent"] = "Unable to connect to qBittorrent: login refused"
	f.healthyAfter = 0
	f.statusReads = 0
	if _, err := p.WaitHealthy(ctx, "qbittorrent", time.Second); err == nil {
		t.Fatal("wait succeeded on an ERROR downloader")
	} else if !strings.Contains(err.Error(), "login refused") {
		t.Fatalf("error = %v, want PBH's own message", err)
	}
}

// The version comes from the untokenless manifest, so a wrong-token pod is still
// describable.
func TestPbhVersion(t *testing.T) {
	_, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	v, err := p.Version(context.Background())
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if v != "9.5.4" {
		t.Fatalf("version = %q", v)
	}
}

// The second client's config is its own: the daemon has no basicAuth, so a create
// that wrote qBittorrent's shape would make PBH's own save throw, and the RPC path is
// the full one because PBH concatenates it with the endpoint.
func TestPbhCreatesTransmissionDownloader(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")

	res, err := p.EnsureDownloader(context.Background(), pbhTransmissionSpec(), "")
	if err != nil {
		t.Fatalf("create: %v", err)
	}
	if res.Change != Created || res.StringID != "transmission" {
		t.Fatalf("result = %+v, want created under id transmission", res)
	}
	stored := f.cfg["transmission"]
	if stored == nil {
		t.Fatal("nothing was stored")
	}
	if stored.Str("type") != "transmission" || stored.Str("endpoint") != "http://transmission:9091" ||
		stored.Str("rpcUrl") != "/transmission/rpc" {
		t.Fatalf("stored config = %+v", stored)
	}
	if stored.Str("username") != "" || stored.Str("password") != "" {
		t.Fatalf("stored a credential the daemon has no login for: %+v", stored)
	}
	if _, ok := stored["basicAuth"]; ok {
		t.Fatal("the create carried qBittorrent's basicAuth into Transmission's config")
	}
}

// The owned fields are restored, and PBH's own settings (here ignore-private) survive
// an update.
func TestPbhTransmissionUpdateKeepsFieldsItDoesNotOwn(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	spec := pbhTransmissionSpec()
	if _, err := p.EnsureDownloader(ctx, spec, ""); err != nil {
		t.Fatalf("create: %v", err)
	}
	edited := f.cfg["transmission"].Clone()
	edited["name"] = "TR (mine)"
	edited["ignorePrivate"] = true
	edited["rpcUrl"] = "/wrong/rpc"
	f.cfg["transmission"] = edited

	res, err := p.EnsureDownloader(ctx, spec, "transmission")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if res.Change != Updated || len(res.Drift) != 1 || res.Drift[0].Field != "rpcUrl" {
		t.Fatalf("result = %+v, want one drifted rpcUrl restored", res)
	}
	stored := f.cfg["transmission"]
	if stored.Str("name") != "TR (mine)" || !stored.Bool("ignorePrivate") {
		t.Fatalf("the update overwrote fields s5n does not own: %+v", stored)
	}
	if stored.Str("rpcUrl") != "/transmission/rpc" {
		t.Fatalf("rpcUrl = %q, want the daemon's RPC path", stored.Str("rpcUrl"))
	}

	again, err := p.EnsureDownloader(ctx, spec, "transmission")
	if err != nil {
		t.Fatalf("second ensure: %v", err)
	}
	if again.Change != Unchanged {
		t.Fatalf("second ensure = %+v, want unchanged", again)
	}
}

// An adopted Transmission downloader keeps its id, so a config that migration 32
// re-keyed is not created a second time.
func TestPbhAdoptsTransmissionByEndpoint(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	const uuid = "9f1b7c00-0000-4000-8000-000000000000"
	migrated := pbhCreateConfig(pbhTransmissionSpec())
	migrated["name"] = "source-tr"
	f.cfg[uuid] = migrated
	f.order = append(f.order, uuid)
	f.status[uuid] = "HEALTHY"

	res, err := p.EnsureDownloader(ctx, pbhTransmissionSpec(), "stale-id")
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if res.Change != Unchanged || res.StringID != uuid || res.Recreated {
		t.Fatalf("result = %+v, want the downloader under %s untouched", res, uuid)
	}
	if f.puts != 0 || f.patches != 0 {
		t.Fatalf("adoption made %d PUTs and %d PATCHes, want 0 and 0", f.puts, f.patches)
	}
}

// A type this client does not write is refused before it touches PBH.
func TestPbhRefusesAnUnknownDownloaderType(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	spec := pbhTransmissionSpec()
	spec.Type = "deluge"

	if _, err := p.EnsureDownloader(context.Background(), spec, ""); err == nil {
		t.Fatal("ensure accepted a downloader type it does not implement")
	}
	if f.puts != 0 || f.listCalls != 0 {
		t.Fatalf("the refusal called PBH: %d lists, %d PUTs", f.listCalls, f.puts)
	}
}

// A downloader the Job recorded is deleted by id alone: PBH's own verdict on it is
// never read first, because the one worth removing is the one PBH reports ERROR.
func TestPbhRemovesADownloaderWithoutAskingForItsHealth(t *testing.T) {
	f, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")
	ctx := context.Background()

	f.cfg["transmission"] = pbhCreateConfig(pbhTransmissionSpec())
	f.order = append(f.order, "transmission")
	f.status["transmission"] = "ERROR"
	f.statusMsg["transmission"] = "Failed to init downloader"

	if err := p.RemoveDownloader(ctx, "transmission"); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, ok := f.cfg["transmission"]; ok {
		t.Fatal("PBH still holds the downloader")
	}
	if f.deletes != 1 {
		t.Fatalf("PBH saw %d DELETEs, want 1", f.deletes)
	}
	if f.statusReads != 0 {
		t.Fatalf("the removal read the downloader's status %d times: an unhealthy one is exactly the one to delete", f.statusReads)
	}
}

// A downloader already gone is the state asked for, not a failure: a person may have
// removed it in PBH's own UI.
func TestPbhRemoveDownloaderAcceptsOneAlreadyGone(t *testing.T) {
	_, srv := newFakePbh(t)
	p := NewPbh(srv.URL, "pbh-token")

	if err := p.RemoveDownloader(context.Background(), "was-here"); err != nil {
		t.Fatalf("remove of an absent downloader: %v", err)
	}
}
