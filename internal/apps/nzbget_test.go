package apps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"
)

// nzbgetHandler answers JSON-RPC as the app does: a POST to /jsonrpc with a method
// name, and the result under "result" (daemon/remote/XmlRpc.cpp at v26.3).
func nzbgetHandler(t *testing.T, fault bool) http.HandlerFunc {
	t.Helper()
	return func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/jsonrpc" {
			t.Errorf("%s %s, want POST /jsonrpc", r.Method, r.URL.Path)
			http.NotFound(w, r)
			return
		}
		var body struct {
			Method string `json:"method"`
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Errorf("decode the request: %v", err)
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		if body.Method != "version" {
			t.Errorf("method = %q, want version", body.Method)
		}
		if fault {
			_, _ = w.Write([]byte(`{"version":"1.1","error":{"code":3,"message":"denied"},"id":1}`))
			return
		}
		_, _ = w.Write([]byte(`{"version":"1.1","result":"26.3","id":1}`))
	}
}

func TestNzbgetVersion(t *testing.T) {
	srv := httptest.NewServer(nzbgetHandler(t, false))
	t.Cleanup(srv.Close)
	n := NewNzbget(srv.URL)
	version, err := n.Version(context.Background())
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if version != "26.3" {
		t.Fatalf("version = %q, want the app's answer", version)
	}
	if err := n.WaitReady(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("WaitReady: %v", err)
	}
}

// TestNzbgetFaultIsAnError: a fault is the app answering, and a rewriter that treated
// it as a version would record a readiness it never had.
func TestNzbgetFaultIsAnError(t *testing.T) {
	srv := httptest.NewServer(nzbgetHandler(t, true))
	t.Cleanup(srv.Close)
	if _, err := NewNzbget(srv.URL).Version(context.Background()); err == nil {
		t.Fatal("a fault answered as a version")
	}
}
