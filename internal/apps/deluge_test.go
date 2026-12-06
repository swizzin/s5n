package apps

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

// fakeDeluge is the web UI's JSON API: auth.login sets the session cookie, every method
// after it needs the cookie (deluge/ui/web/auth.py at 2.2.0), and the web UI starts
// disconnected unless connected says otherwise.
func fakeDeluge(t *testing.T, version, password string) (*httptest.Server, *[]string) {
	return fakeDelugeConnected(t, version, password, false)
}

func fakeDelugeConnected(t *testing.T, version, password string, connected bool) (*httptest.Server, *[]string) {
	t.Helper()
	var methods []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/deluge/json" {
			http.Error(w, "unexpected path "+r.URL.Path, http.StatusNotFound)
			return
		}
		var call struct {
			Method string            `json:"method"`
			Params []json.RawMessage `json:"params"`
			ID     int               `json:"id"`
		}
		if err := json.NewDecoder(r.Body).Decode(&call); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		methods = append(methods, call.Method)
		if call.Method == "auth.login" {
			var given string
			_ = json.Unmarshal(call.Params[0], &given)
			if given != password {
				_ = json.NewEncoder(w).Encode(map[string]any{"result": false, "error": nil, "id": call.ID})
				return
			}
			http.SetCookie(w, &http.Cookie{Name: "_session_id", Value: "session-1", Path: "/deluge"})
			_ = json.NewEncoder(w).Encode(map[string]any{"result": true, "error": nil, "id": call.ID})
			return
		}
		if cookie, err := r.Cookie("_session_id"); err != nil || cookie.Value != "session-1" {
			_ = json.NewEncoder(w).Encode(map[string]any{"result": nil, "error": map[string]any{"code": 1, "message": "Not authenticated"}, "id": call.ID})
			return
		}
		result := any(version)
		switch call.Method {
		case "web.connected":
			result = connected
		case "web.get_hosts":
			result = [][]any{{"localclient", "127.0.0.1", 58846, true}}
		case "web.connect":
			connected = true
		case "core.get_libtorrent_version":
		default:
			_ = json.NewEncoder(w).Encode(map[string]any{"result": nil, "error": map[string]any{"code": 2, "message": "Unknown method"}, "id": call.ID})
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"result": result, "error": nil, "id": call.ID})
	}))
	t.Cleanup(srv.Close)
	return srv, &methods
}

func TestDelugeConnectsAndReadsTheLibtorrentLine(t *testing.T) {
	srv, methods := fakeDeluge(t, "2.1.3", "web-password")
	d := NewDeluge(srv.URL, "/deluge/", "web-password")
	version, err := d.LibtorrentVersion(context.Background())
	if err != nil {
		t.Fatalf("version: %v", err)
	}
	if version != "2.1.3" {
		t.Fatalf("version = %q", version)
	}
	want := []string{"auth.login", "web.connected", "web.get_hosts", "web.connect", "web.connected", "core.get_libtorrent_version"}
	if strings.Join(*methods, ",") != strings.Join(want, ",") {
		t.Fatalf("methods = %v, want %v", *methods, want)
	}
	// The session cookie and the connection are both kept: a second call asks the
	// daemon again without logging in or connecting.
	if _, err := d.LibtorrentVersion(context.Background()); err != nil {
		t.Fatalf("second version: %v", err)
	}
	want = append(want, "web.connected", "core.get_libtorrent_version")
	if strings.Join(*methods, ",") != strings.Join(want, ",") {
		t.Fatalf("methods = %v, want %v", *methods, want)
	}
}

// A web UI that starts before its daemon is listening stays disconnected, and an Arr's
// client connects it on demand; the Job does the same, so a restart heals.
func TestDelugeLeavesAConnectedWebUIAlone(t *testing.T) {
	srv, methods := fakeDelugeConnected(t, "2.1.3", "web-password", true)
	d := NewDeluge(srv.URL, "/deluge/", "web-password")
	if _, err := d.LibtorrentVersion(context.Background()); err != nil {
		t.Fatalf("version: %v", err)
	}
	for _, method := range *methods {
		if method == "web.connect" {
			t.Fatalf("methods = %v, want no web.connect on a connected web UI", *methods)
		}
	}
}

// A wrong password is the app refusing the credential, not a transport fault: the Job
// must say so instead of retrying into the app's failure log.
func TestDelugeRefusesAWrongPassword(t *testing.T) {
	srv, _ := fakeDeluge(t, "2.2.0", "web-password")
	d := NewDeluge(srv.URL, "/deluge/", "guess")
	_, err := d.LibtorrentVersion(context.Background())
	if err == nil {
		t.Fatal("a wrong password was accepted")
	}
	if !strings.Contains(err.Error(), "password") {
		t.Fatalf("error = %v, want it to name the password", err)
	}
}

func TestDelugeWaitReadyAsksTheIndex(t *testing.T) {
	var paths []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		paths = append(paths, r.URL.Path)
		if r.URL.Path != "/deluge/" {
			http.NotFound(w, r)
			return
		}
		_, _ = w.Write([]byte("<!doctype html>"))
	}))
	t.Cleanup(srv.Close)
	d := NewDeluge(srv.URL, "/deluge/", "web-password")
	if err := d.WaitReady(context.Background(), 2*time.Second); err != nil {
		t.Fatalf("wait: %v", err)
	}
	if len(paths) == 0 || paths[0] != "/deluge/" {
		t.Fatalf("paths = %v", paths)
	}
}
