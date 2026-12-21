package main

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/playback"
)

// kubeconfigForServer writes a kubeconfig pointing at server and returns its path.
func kubeconfigForServer(t *testing.T, server string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	body := `apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: ` + server + `
contexts:
- name: test
  context:
    cluster: test
    user: test
current-context: test
users:
- name: test
  user: {}
`
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// TestPlaybackProxyRoutesThroughTheAPIServer checks the host transport rewrites
// the probe's in-cluster URL to the API server's Service proxy, preserving the
// method, body, query and the app's own Authorization header.
func TestPlaybackProxyRoutesThroughTheAPIServer(t *testing.T) {
	var got struct {
		method, path, query, auth, contentType, body string
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method = r.Method
		got.path = r.URL.Path
		got.query = r.URL.RawQuery
		got.auth = r.Header.Get("Authorization")
		got.contentType = r.Header.Get("Content-Type")
		data, _ := io.ReadAll(r.Body)
		got.body = string(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"AccessToken":"session-token"}`))
	}))
	defer api.Close()

	doer := playbackProxyDoer(kubeconfigForServer(t, api.URL), "s5n-alice")
	req, err := http.NewRequest(http.MethodPost, "http://jellyfin:8096/Users/AuthenticateByName?x=1",
		strings.NewReader(`{"Username":"s5n","Pw":"secret"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", `MediaBrowser Client="s5n", Token="app-token"`)
	req.Header.Set("Content-Type", "application/json")
	resp, err := doer.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if got.method != http.MethodPost {
		t.Errorf("method = %q, want POST", got.method)
	}
	wantPath := "/api/v1/namespaces/s5n-alice/services/http:jellyfin:8096/proxy/Users/AuthenticateByName"
	if got.path != wantPath {
		t.Errorf("path = %q, want %q", got.path, wantPath)
	}
	if got.query != "x=1" {
		t.Errorf("query = %q, want x=1", got.query)
	}
	if got.auth != `MediaBrowser Client="s5n", Token="app-token"` {
		t.Errorf("Authorization = %q, want the app's own header", got.auth)
	}
	if got.contentType != "application/json" {
		t.Errorf("Content-Type = %q", got.contentType)
	}
	if got.body != `{"Username":"s5n","Pw":"secret"}` {
		t.Errorf("body = %q", got.body)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != `{"AccessToken":"session-token"}` {
		t.Errorf("response body = %q", body)
	}
}

// TestPlaybackProxyCarriesProbeThroughTheAPIServer runs playback.Probe with the
// host transport: sign-in and the sessions GET both reach the fake API server
// under the proxy path and the playing session is read back.
func TestPlaybackProxyCarriesProbeThroughTheAPIServer(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/v1/namespaces/s5n-alice/services/http:jellyfin:8096/proxy/Users/AuthenticateByName":
			if r.Method != http.MethodPost {
				t.Errorf("sign-in method = %s", r.Method)
			}
			if r.Header.Get("Authorization") != `MediaBrowser Client="s5n", Device="box-update", DeviceId="s5n-update", Version="1.0"` {
				t.Errorf("sign-in Authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`{"AccessToken":"tok"}`))
		case "/api/v1/namespaces/s5n-alice/services/http:jellyfin:8096/proxy/Sessions":
			if r.Header.Get("Authorization") != `MediaBrowser Client="s5n", Device="box-update", DeviceId="s5n-update", Version="1.0", Token="tok"` {
				t.Errorf("sessions Authorization = %q", r.Header.Get("Authorization"))
			}
			_, _ = w.Write([]byte(`[{"UserName":"alice","NowPlayingItem":{"Name":"e2e"}}]`))
		default:
			t.Errorf("unexpected proxy path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	secrets := staticSecret{"jellyfin-box-password": "password"}
	decl := catalog.Playback{
		Path: "/Sessions",
		Auth: catalog.PlaybackAuth{
			Login: &catalog.PlaybackLogin{
				Path:        "/Users/AuthenticateByName",
				User:        "s5n",
				PasswordKey: "jellyfin-box-password",
				Header:      "Authorization",
				Client:      `MediaBrowser Client="s5n", Device="box-update", DeviceId="s5n-update", Version="1.0"`,
			},
			Header: "Authorization",
			Format: `{client}, Token="{token}"`,
		},
		Read: catalog.PlaybackRead{
			Playing: catalog.PlaybackPlaying{Field: "NowPlayingItem", Present: true},
			User:    "UserName",
		},
	}
	res, err := playback.Probe(context.Background(), playback.Options{
		App:     "jellyfin",
		Decl:    decl,
		Values:  map[string]any{"apps": map[string]any{"jellyfin": map[string]any{"port": 8096}}},
		Secrets: secrets,
		HTTP:    playbackProxyDoer(kubeconfigForServer(t, api.URL), "s5n-alice"),
	})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !res.Playing || res.Streams != 1 || len(res.Users) != 1 || res.Users[0] != "alice" {
		t.Fatalf("Probe = %+v, want playing by alice", res)
	}
}

// TestPlaybackProxyFailsWithBadKubeconfig checks an unusable kubeconfig fails a
// probe open with a reason instead of panicking or dialling the app host.
func TestPlaybackProxyFailsWithBadKubeconfig(t *testing.T) {
	doer := playbackProxyDoer(filepath.Join(t.TempDir(), "missing"), "s5n-alice")
	req, _ := http.NewRequest(http.MethodGet, "http://jellyfin:8096/Sessions", nil)
	if _, err := doer.Do(req); err == nil || !strings.Contains(err.Error(), "playback proxy") {
		t.Fatalf("Do error = %v, want a playback proxy error", err)
	}
}

type staticSecret map[string]string

func (s staticSecret) Get(_ context.Context, key string) (string, error) {
	if v, ok := s[key]; ok {
		return v, nil
	}
	return "", os.ErrNotExist
}
