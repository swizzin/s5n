package wiring

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/swizzin/s5n/internal/apps"
)

// fakePbh is PBH's WebAPI: an envelope, downloaders keyed by a string id, PUT
// creating, PATCH replacing, and a status endpoint reporting its poll loop's find.
type fakePbh struct {
	mu         sync.Mutex
	token      string
	order      []string
	cfg        map[string]apps.Item
	health     string            // lastStatus answered for every downloader; default HEALTHY
	healthByID map[string]string // one downloader's lastStatus, overriding health
	healthMsg  string
	puts       int
	patches    int
	deletes    int
	statuses   int
}

func (f *fakePbh) write(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakePbh) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if r.Header.Get("Authorization") != "Bearer "+f.token {
		f.write(w, http.StatusForbidden, map[string]any{"success": false, "message": "Not logged in", "data": nil})
		return
	}
	path := r.URL.Path
	switch {
	case path == "/api/metadata/manifest":
		f.write(w, http.StatusOK, map[string]any{"success": true, "message": nil,
			"data": map[string]any{"version": map[string]any{"version": "9.5.4"}}})

	case path == "/api/downloaders" && r.Method == http.MethodGet:
		out := []map[string]any{}
		for _, id := range f.order {
			c := f.cfg[id]
			// PBH reports qBittorrent's API endpoint; Transmission's is its own.
			endpoint := c.Str("endpoint")
			if c.Str("type") == "qbittorrent" {
				endpoint += "/api/v2"
			}
			out = append(out, map[string]any{"id": id, "name": c.Str("name"),
				"endpoint": endpoint, "type": c.Str("type"), "paused": false})
		}
		f.write(w, http.StatusOK, map[string]any{"success": true, "message": nil, "data": out})

	case path == "/api/downloaders" && r.Method == http.MethodPut:
		f.puts++
		var body struct {
			ID     string    `json:"id"`
			Config apps.Item `json:"config"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		if _, dup := f.cfg[body.ID]; dup {
			f.write(w, http.StatusBadRequest, map[string]any{"success": false,
				"message": "Downloader creation failed: already exists", "data": nil})
			return
		}
		f.order = append(f.order, body.ID)
		f.cfg[body.ID] = body.Config
		f.write(w, http.StatusCreated, map[string]any{"success": true, "message": "Downloader created successfully", "data": nil})

	case strings.HasPrefix(path, "/api/downloaders/") && r.Method == http.MethodPatch:
		f.patches++
		id := strings.TrimPrefix(path, "/api/downloaders/")
		var body struct {
			Config apps.Item `json:"config"`
		}
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.cfg[id] = body.Config
		f.write(w, http.StatusOK, map[string]any{"success": true, "message": "Downloader updated successfully", "data": nil})

	case strings.HasPrefix(path, "/api/downloaders/") && r.Method == http.MethodDelete:
		f.deletes++
		id := strings.TrimPrefix(path, "/api/downloaders/")
		if _, ok := f.cfg[id]; !ok {
			f.write(w, http.StatusNotFound, map[string]any{"success": false, "message": "Downloader not exists", "data": nil})
			return
		}
		delete(f.cfg, id)
		for i, got := range f.order {
			if got == id {
				f.order = append(f.order[:i], f.order[i+1:]...)
				break
			}
		}
		f.write(w, http.StatusOK, map[string]any{"success": true, "message": "Downloader deleted", "data": nil})

	case strings.HasPrefix(path, "/api/downloaders/") && strings.HasSuffix(path, "/status"):
		f.statuses++
		id := strings.TrimSuffix(strings.TrimPrefix(path, "/api/downloaders/"), "/status")
		c, ok := f.cfg[id]
		if !ok {
			f.write(w, http.StatusNotFound, map[string]any{"success": false, "message": "Downloader not exists", "data": nil})
			return
		}
		status, msg := f.health, f.healthMsg
		if byID, ok := f.healthByID[id]; ok {
			status = byID
		}
		if status == "" {
			status = "HEALTHY"
		}
		f.write(w, http.StatusOK, map[string]any{"success": true, "message": nil, "data": map[string]any{
			"lastStatus": status, "lastStatusMessage": msg, "config": c, "paused": false}})

	default:
		http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
	}
}

// withPbh points the harness at a PBH whose token is the Secret's pbh-token.
func (h *harness) withPbh(t *testing.T) *fakePbh {
	t.Helper()
	f := &fakePbh{token: "pbh-token-abc", cfg: map[string]apps.Item{}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	h.config.Pbh = &PbhConfig{URL: srv.URL, TokenFile: h.write(t, "pbh-token", "pbh-token-abc\n")}
	h.runner.Config = h.config
	h.pbh = f
	return f
}

// PBH holds one downloader, recorded only once its status says HEALTHY, the proof
// it reached it with the empty credentials written. A second run writes nothing.
func TestWiringRegistersPbhDownloader(t *testing.T) {
	h := newHarness(t)
	f := h.withPbh(t)
	ctx := context.Background()

	first, err := h.runner.Run(ctx)
	if err != nil {
		t.Fatalf("first run: %v\n%s", err, Summary(first))
	}
	step := stepByName(t, first, "pbh/downloader/qbittorrent")
	if step.Result != "ok" || step.Detail != "created" {
		t.Fatalf("pbh/downloader/qbittorrent = %+v, want created", step)
	}
	if ready := stepByName(t, first, "pbh/ready"); ready.Result != "ok" || !strings.Contains(ready.Detail, "9.5.4") {
		t.Fatalf("pbh/ready = %+v, want the app's version", ready)
	}
	stored := f.cfg["qbittorrent"]
	if stored == nil {
		t.Fatal("PBH holds no downloader named qbittorrent")
	}
	// The endpoint has no /api/v2 and no trailing slash: PBH appends its own.
	if got := stored.Str("endpoint"); got != h.config.Qbittorrent.URL {
		t.Fatalf("PBH dials %q, want the Job's plain qBittorrent URL %q", got, h.config.Qbittorrent.URL)
	}
	if got := stored.Str("username"); got != "" {
		t.Fatalf("PBH holds username %q, want it empty", got)
	}
	if got := stored.Str("password"); got != "" {
		t.Fatalf("PBH holds a password (%d characters), want it empty", len(got))
	}

	rec := ownedOf(t, h)
	if rec.PbhDownloaderID() != "qbittorrent" {
		t.Fatalf("pbh not recorded: %+v", rec.Pbh)
	}

	second, err := h.runner.Run(ctx)
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(second))
	}
	if second.Writes.Created != 0 || second.Writes.Updated != 0 {
		t.Fatalf("second run was not a no-op: %+v\n%s", second.Writes, Summary(second))
	}
	if f.puts != 1 || f.patches != 0 {
		t.Fatalf("PBH saw %d PUTs and %d PATCHes, want 1 and 0", f.puts, f.patches)
	}
	if again := stepByName(t, second, "pbh/downloader/qbittorrent"); again.Detail != "unchanged" {
		t.Fatalf("pbh/downloader/qbittorrent on the second run = %+v, want unchanged", again)
	}
}

// A downloader PBH cannot reach is a failed step: the id is not recorded for a write
// the app never accepted.
func TestWiringPbhWaitsForHealthy(t *testing.T) {
	h := newHarness(t)
	f := h.withPbh(t)
	f.health = "ERROR"
	f.healthMsg = "Unable to connect to qBittorrent: login refused"

	res, err := h.runner.Run(context.Background())
	if err == nil {
		t.Fatalf("run succeeded with an unhealthy PBH downloader\n%s", Summary(res))
	}
	step := stepByName(t, res, "pbh/downloader/qbittorrent")
	if step.Result != "failed" || !strings.Contains(step.Detail, "login refused") {
		t.Fatalf("pbh/downloader/qbittorrent = %+v, want failed with PBH's message", step)
	}
	if got := ownedOf(t, h).PbhDownloaderID(); got != "" {
		t.Fatalf("a downloader id was recorded for an unhealthy one: %q", got)
	}
}

// Without qBittorrent the step says so rather than failing.
func TestWiringSkipsPbhWithoutQbittorrent(t *testing.T) {
	h := newHarness(t)
	h.withPbh(t)
	h.config.Qbittorrent = nil
	h.runner.Config = h.config
	h.runner.Config.Instances = nil

	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	if step := stepByName(t, res, "pbh/downloader"); step.Result != "skipped" {
		t.Fatalf("pbh/downloader = %+v, want skipped", step)
	}
}

// A token that is not PBH's is a credential error with a sentence to act on, not
// retried into PBH's fail2ban.
func TestWiringNamesARejectedPbhToken(t *testing.T) {
	h := newHarness(t)
	h.withPbh(t)
	h.write(t, "pbh-token", "not-the-token\n")
	h.config.Pbh.TokenFile = h.dir + "/pbh-token"
	h.runner.Config = h.config

	res, err := h.runner.Run(context.Background())
	if err == nil {
		t.Fatalf("run succeeded with PBH refusing the token\n%s", Summary(res))
	}
	step := stepByName(t, res, "pbh/ready")
	if step.Result != "failed" || !strings.Contains(step.Detail, "pbh-token") {
		t.Fatalf("pbh/ready = %+v, want the Secret key named", step)
	}
}

// withTransmission points the harness at a daemon whose RPC the Job reads.
func (h *harness) withTransmission(t *testing.T) string {
	t.Helper()
	srv := httptest.NewServer(h.stack.transmissionHandler(false))
	t.Cleanup(srv.Close)
	h.config.Transmission = &TransmissionConfig{URL: srv.URL, URLBase: "/transmission/"}
	h.runner.Config = h.config
	return srv.URL
}

// A box that runs both torrent clients gives PBH one downloader, qBittorrent's:
// PeerBanHelper v9.7 dropped its Transmission module, so the Job writes none for it.
func TestWiringGivesPbhOnlyQbittorrent(t *testing.T) {
	h := newHarness(t)
	f := h.withPbh(t)
	h.withTransmission(t)
	ctx := context.Background()

	first, err := h.runner.Run(ctx)
	if err != nil {
		t.Fatalf("first run: %v\n%s", err, Summary(first))
	}
	if step := stepByName(t, first, "pbh/downloader/qbittorrent"); step.Result != "ok" || step.Detail != "created" {
		t.Fatalf("pbh/downloader/qbittorrent = %+v, want created", step)
	}
	if step, ok := findStep(first, "pbh/downloader/transmission"); ok {
		t.Fatalf("PBH was given a Transmission downloader: %+v", step)
	}
	if got := len(f.cfg); got != 1 {
		t.Fatalf("PBH holds %d downloaders, want qBittorrent alone: %v", got, f.cfg)
	}
	if rec := ownedOf(t, h); rec.PbhDownloaderID() != "qbittorrent" {
		t.Fatalf("pbh not recorded: %+v", rec.Pbh)
	}

	second, err := h.runner.Run(ctx)
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(second))
	}
	if second.Writes.Created != 0 || second.Writes.Updated != 0 {
		t.Fatalf("second run was not a no-op: %+v\n%s", second.Writes, Summary(second))
	}
	if f.puts != 1 || f.patches != 0 {
		t.Fatalf("PBH saw %d PUTs and %d PATCHes, want 1 and 0", f.puts, f.patches)
	}
}

// An old owned.json carrying pbh.transmission is not honored: the Job leaves that
// downloader alone and writes none of its own for Transmission.
func TestWiringDoesNotHonorTheOldPbhTransmissionRecord(t *testing.T) {
	h := newHarness(t)
	f := h.withPbh(t)
	h.withTransmission(t)
	ctx := context.Background()

	if _, err := h.runner.Run(ctx); err != nil {
		t.Fatalf("first run: %v", err)
	}
	// The record an earlier chart left, and the downloader PBH stored for it: PBH
	// reports v9.7's verdict on a module it no longer has.
	f.mu.Lock()
	f.cfg["transmission"] = apps.Item{
		"type": "transmission", "name": "Transmission",
		"endpoint": h.config.Transmission.URL, "rpcUrl": "/transmission/rpc",
	}
	f.order = append(f.order, "transmission")
	f.healthByID = map[string]string{"transmission": "ERROR"}
	f.mu.Unlock()
	var rec map[string]any
	if err := json.Unmarshal([]byte(h.cmData["owned.json"]), &rec); err != nil {
		t.Fatal(err)
	}
	rec["pbh"].(map[string]any)["transmission"] = "transmission"
	old, err := json.Marshal(rec)
	if err != nil {
		t.Fatal(err)
	}
	h.cmData["owned.json"] = string(old)

	second, err := h.runner.Run(ctx)
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(second))
	}
	if _, ok := f.cfg["transmission"]; !ok {
		t.Fatal("PBH lost a Transmission downloader the old owned.json named")
	}
	if f.deletes != 0 {
		t.Fatalf("PBH saw %d DELETEs for the old transmission record, want 0", f.deletes)
	}
	if step, ok := findStep(second, "pbh/downloader/transmission"); ok {
		t.Fatalf("the old transmission record produced a row: %+v", step)
	}
	if second.Writes.Created != 0 || second.Writes.Updated != 0 {
		t.Fatalf("the run was not a no-op with the old record present: %+v\n%s", second.Writes, Summary(second))
	}
	var published struct {
		Pbh map[string]any `json:"pbh"`
	}
	if err := json.Unmarshal([]byte(h.cmData["owned.json"]), &published); err != nil {
		t.Fatal(err)
	}
	if _, ok := published.Pbh["transmission"]; ok {
		t.Fatalf("published owned.json kept the old pbh transmission field:\n%s", h.cmData["owned.json"])
	}
	if got := ownedOf(t, h).PbhDownloaderID(); got != "qbittorrent" {
		t.Fatalf("qBittorrent's record = %q, want qbittorrent", got)
	}
}

// A Transmission downloader the Job did not create is the person's: it is left alone,
// and no row claims it.
func TestWiringKeepsAPbhTransmissionItDidNotCreate(t *testing.T) {
	h := newHarness(t)
	f := h.withPbh(t)
	h.withTransmission(t)
	ctx := context.Background()

	f.cfg["theirs"] = apps.Item{
		"type": "transmission", "name": "my transmission",
		"endpoint": "http://elsewhere:9091", "rpcUrl": "/transmission/rpc",
	}
	f.order = append(f.order, "theirs")

	res, err := h.runner.Run(ctx)
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	if _, ok := f.cfg["theirs"]; !ok {
		t.Fatal("PBH lost a Transmission downloader the Job never created")
	}
	if step, ok := findStep(res, "pbh/downloader/transmission"); ok {
		t.Fatalf("an unowned Transmission produced a removal row: %+v", step)
	}
	if f.deletes != 0 {
		t.Fatalf("PBH saw %d DELETEs, want 0", f.deletes)
	}
}

// findStep is stepByName for a row that may legitimately be absent.
func findStep(res *Result, name string) (Step, bool) {
	for _, s := range res.Steps {
		if s.Name == name {
			return s, true
		}
	}
	return Step{}, false
}
