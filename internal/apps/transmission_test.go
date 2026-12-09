package apps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// transmissionSessionHeader is the header Transmission's RPC hands out with its
// 409 and requires on every call after it.
const transmissionSessionHeader = "X-Transmission-Session-Id"

// fakeTransmission is the daemon's handshake: a call without the session id is a
// 409 that carries one, and every later call answers the method.
func fakeTransmission(t *testing.T, version string) (*httptest.Server, *[]string) {
	t.Helper()
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/transmission/rpc" {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			return
		}
		if r.Header.Get(transmissionSessionHeader) != "session-1" {
			w.Header().Set(transmissionSessionHeader, "session-1")
			w.WriteHeader(http.StatusConflict)
			return
		}
		var body struct {
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		methods = append(methods, body.Method)
		_ = json.NewEncoder(w).Encode(map[string]any{
			"result":    transmissionSuccess,
			"arguments": map[string]any{"version": version, "download-dir": "/data/downloads"},
		})
	}))
	t.Cleanup(srv.Close)
	return srv, &methods
}

// TestTransmissionReadsTheVersionAfterTheSessionHandshake: Transmission answers a
// call with no session id as a 409 that carries one, so the client has to make the
// call twice (libtransmission/rpc-server.cc at 4.1.4).
func TestTransmissionReadsTheVersionAfterTheSessionHandshake(t *testing.T) {
	srv, methods := fakeTransmission(t, "4.1.4")
	tr := NewTransmission(srv.URL, "/transmission/")

	version, err := tr.Version(context.Background())
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if version != "4.1.4" {
		t.Fatalf("version = %q, want 4.1.4", version)
	}
	if len(*methods) != 1 || (*methods)[0] != "session-get" {
		t.Fatalf("methods = %v, want one session-get", *methods)
	}

	// The session id is kept: a second call is one request, not another handshake.
	if _, err := tr.Version(context.Background()); err != nil {
		t.Fatalf("second version: %v", err)
	}
	if len(*methods) != 2 {
		t.Fatalf("methods = %v, want two session-get calls", *methods)
	}
}

// TestTransmissionRejectsAFailedResult: a 200 that says "failure" is the daemon
// refusing the call, not a version.
func TestTransmissionRejectsAFailedResult(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get(transmissionSessionHeader) != "session-1" {
			w.Header().Set(transmissionSessionHeader, "session-1")
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": "duplicate torrent"})
	}))
	t.Cleanup(srv.Close)
	tr := NewTransmission(srv.URL, "/transmission/")

	if _, err := tr.Version(context.Background()); err == nil {
		t.Fatal("a failed result passed as a version")
	}
}

// TestTransmissionWaitReadyPollsUntilTheDaemonAnswers: the Job waits for the pod the
// way it waits for every other app.
func TestTransmissionWaitReadyPollsUntilTheDaemonAnswers(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		if calls == 1 {
			http.Error(w, "starting", http.StatusServiceUnavailable)
			return
		}
		if r.Header.Get(transmissionSessionHeader) != "session-1" {
			w.Header().Set(transmissionSessionHeader, "session-1")
			w.WriteHeader(http.StatusConflict)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": transmissionSuccess, "arguments": map[string]any{"version": "4.1.4"}})
	}))
	t.Cleanup(srv.Close)
	tr := NewTransmission(srv.URL, "/transmission/")

	if err := tr.WaitReady(context.Background(), 10*time.Second); err != nil {
		t.Fatalf("wait ready: %v", err)
	}
	if calls < 3 {
		t.Fatalf("calls = %d, want a retry after the 503 and the 409 handshake", calls)
	}
}
