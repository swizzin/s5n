package main

import (
	"context"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"k8s.io/client-go/rest"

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

// kubeconfigForServerWithToken writes a kubeconfig authenticated by a bearer
// token, the shape that collides with an app's own Authorization header.
func kubeconfigForServerWithToken(t *testing.T, server, token string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	body := `apiVersion: v1
kind: Config
clusters:
- name: test
  cluster:
    server: ` + server + `
    insecure-skip-tls-verify: true
contexts:
- name: test
  context:
    cluster: test
    user: test
current-context: test
users:
- name: test
  user:
    token: ` + token + `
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
		method, path, query, token, contentType, body string
	}
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got.method = r.Method
		got.path = r.URL.Path
		got.query = r.URL.RawQuery
		got.token = r.Header.Get("X-Emby-Token")
		got.contentType = r.Header.Get("Content-Type")
		data, _ := io.ReadAll(r.Body)
		got.body = string(data)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"AccessToken":"session-token"}`))
	}))
	defer api.Close()

	doer := playbackProxyDoer(kubeconfigForServer(t, api.URL), "s5n-alice")
	req, err := http.NewRequest(http.MethodPost, "http://emby:8096/emby/Users/AuthenticateByName?x=1",
		strings.NewReader(`{"Username":"alice","Pw":"secret"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("X-Emby-Token", "app-token")
	req.Header.Set("Content-Type", "application/json")
	resp, err := doer.Do(req)
	if err != nil {
		t.Fatalf("Do: %v", err)
	}
	defer resp.Body.Close()
	if got.method != http.MethodPost {
		t.Errorf("method = %q, want POST", got.method)
	}
	wantPath := "/api/v1/namespaces/s5n-alice/services/http:emby:8096/proxy/emby/Users/AuthenticateByName"
	if got.path != wantPath {
		t.Errorf("path = %q, want %q", got.path, wantPath)
	}
	if got.query != "x=1" {
		t.Errorf("query = %q, want x=1", got.query)
	}
	if got.token != "app-token" {
		t.Errorf("X-Emby-Token = %q, want app-token", got.token)
	}
	if got.contentType != "application/json" {
		t.Errorf("Content-Type = %q", got.contentType)
	}
	if got.body != `{"Username":"alice","Pw":"secret"}` {
		t.Errorf("body = %q", got.body)
	}
	body, _ := io.ReadAll(resp.Body)
	if string(body) != `{"AccessToken":"session-token"}` {
		t.Errorf("response body = %q", body)
	}
}

// TestPlaybackProxyTunnelsAuthorizationProbe: a bearer-token kubeconfig must
// not collide with Jellyfin's Authorization probe. The probe is forwarded over a
// port-forward to the app pod, its own Authorization header arrives intact, and
// the API server's service proxy is never used.
func TestPlaybackProxyTunnelsAuthorizationProbe(t *testing.T) {
	var seen []string
	app := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		seen = append(seen, r.URL.Path+" "+auth)
		if strings.Contains(auth, "cluster-token") {
			t.Errorf("app request carried the cluster bearer token: %q", auth)
		}
		switch r.URL.Path {
		case "/Users/AuthenticateByName":
			if r.Method != http.MethodPost {
				t.Errorf("sign-in method = %s", r.Method)
			}
			if auth != `MediaBrowser Client="s5n", Device="box-update", DeviceId="s5n-update", Version="1.0"` {
				t.Errorf("sign-in Authorization = %q", auth)
			}
			_, _ = w.Write([]byte(`{"AccessToken":"tok"}`))
		case "/Sessions":
			if auth != `MediaBrowser Client="s5n", Device="box-update", DeviceId="s5n-update", Version="1.0", Token="tok"` {
				t.Errorf("sessions Authorization = %q", auth)
			}
			_, _ = w.Write([]byte(`[{"UserName":"alice","NowPlayingItem":{"Name":"e2e"},"PlayState":{"IsPaused":true}}]`))
		default:
			t.Errorf("unexpected app path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer app.Close()

	apiHits := 0
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		apiHits++
		http.Error(w, "service proxy must not be used", http.StatusInternalServerError)
	}))
	defer api.Close()

	doer := playbackProxyDoer(kubeconfigForServerWithToken(t, api.URL, "cluster-token"), "s5n-alice")
	appPort := app.Listener.Addr().(*net.TCPAddr).Port
	tunnelCalls := 0
	doer.tunnel = func(ctx context.Context, cfg *rest.Config, base *url.URL, namespace, pod string, port int) (int, func(), error) {
		tunnelCalls++
		if namespace != "s5n-alice" || pod != "jellyfin-0" || port != 8096 {
			t.Errorf("tunnel target = %s/%s:%d, want s5n-alice/jellyfin-0:8096", namespace, pod, port)
		}
		return appPort, func() {}, nil
	}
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
		Secrets: staticSecret{"jellyfin-box-password": "password"},
		HTTP:    doer,
	})
	if err != nil {
		t.Fatalf("Probe: %v", err)
	}
	if !res.Playing || res.Streams != 1 || len(res.Users) != 1 || res.Users[0] != "alice" {
		t.Fatalf("Probe = %+v, want the paused playing session", res)
	}
	if tunnelCalls != 1 {
		t.Fatalf("tunnel calls = %d, want one reused across login and sessions", tunnelCalls)
	}
	if apiHits != 0 {
		t.Fatalf("API service proxy received %d requests, want none", apiHits)
	}
	if len(seen) != 2 || !strings.HasPrefix(seen[0], "/Users/AuthenticateByName ") || !strings.HasPrefix(seen[1], "/Sessions ") {
		t.Fatalf("app requests = %v", seen)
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

// TestPlaybackProxyKeepsBearerClusterAuthAndEmbyOwnHeader: with a bearer-token
// kubeconfig the cluster's Authorization header reaches the API server, while
// Emby's client schema and session token travel in its own X-Emby headers.
func TestPlaybackProxyKeepsBearerClusterAuthAndEmbyOwnHeader(t *testing.T) {
	api := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer cluster-token" {
			t.Errorf("%s Authorization = %q, want the kubeconfig's bearer token", r.URL.Path, got)
		}
		switch r.URL.Path {
		case "/api/v1/namespaces/s5n-alice/services/http:emby:8096/proxy/emby/Users/AuthenticateByName":
			if r.Method != http.MethodPost {
				t.Errorf("sign-in method = %s", r.Method)
			}
			if got := r.Header.Get("X-Emby-Authorization"); got != `Emby Client="s5n", Device="box-update", DeviceId="s5n-update", Version="1.0"` {
				t.Errorf("X-Emby-Authorization = %q, want the Emby client schema", got)
			}
			if got := r.Header.Get("X-Emby-Token"); got != "" {
				t.Errorf("sign-in X-Emby-Token = %q, want none", got)
			}
			_, _ = w.Write([]byte(`{"AccessToken":"emby-session-token"}`))
		case "/api/v1/namespaces/s5n-alice/services/http:emby:8096/proxy/emby/Sessions":
			if got := r.Header.Get("X-Emby-Token"); got != "emby-session-token" {
				t.Errorf("sessions X-Emby-Token = %q, want the app session token", got)
			}
			_, _ = w.Write([]byte(`[{"UserName":"alice","NowPlayingItem":{"Name":"e2e"}}]`))
		default:
			t.Errorf("unexpected proxy path %s", r.URL.Path)
			http.NotFound(w, r)
		}
	}))
	defer api.Close()

	decl := catalog.Playback{
		Path: "/emby/Sessions",
		Auth: catalog.PlaybackAuth{
			Login: &catalog.PlaybackLogin{
				Path:        "/emby/Users/AuthenticateByName",
				User:        "login",
				PasswordKey: "emby-user-password",
				Header:      "X-Emby-Authorization",
				Client:      `Emby Client="s5n", Device="box-update", DeviceId="s5n-update", Version="1.0"`,
			},
			Header: "X-Emby-Token",
			Format: "{token}",
		},
		Read: catalog.PlaybackRead{
			Playing: catalog.PlaybackPlaying{Field: "NowPlayingItem", Present: true},
			User:    "UserName",
		},
	}
	res, err := playback.Probe(context.Background(), playback.Options{
		App:     "emby",
		Decl:    decl,
		Values:  map[string]any{"login": "alice", "apps": map[string]any{"emby": map[string]any{"port": 8096}}},
		Secrets: staticSecret{"emby-user-password": "emby-password"},
		HTTP:    playbackProxyDoer(kubeconfigForServerWithToken(t, api.URL, "cluster-token"), "s5n-alice"),
	})
	if err != nil {
		t.Fatalf("Emby probe through a bearer kubeconfig: %v", err)
	}
	if !res.Playing || res.Streams != 1 || len(res.Users) != 1 || res.Users[0] != "alice" {
		t.Fatalf("Probe = %+v, want playing by alice", res)
	}
}

// TestPlaybackProxyPortForwardForbiddenIsSanitized: a namespaced user without
// pods/portforward gets a short sanitized reason, and the API Status body that
// echoes the path, namespace and user never reaches the error.
func TestPlaybackProxyPortForwardForbiddenIsSanitized(t *testing.T) {
	pathSeen := ""
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		pathSeen = r.URL.Path
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"pods \"jellyfin-0\" is forbidden at /api/v1/namespaces/s5n-alice/pods/jellyfin-0/portforward for user alice (api-body-marker)","reason":"Forbidden","code":403}`))
	}))
	defer api.Close()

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
	_, err := playback.Probe(context.Background(), playback.Options{
		App:     "jellyfin",
		Decl:    decl,
		Values:  map[string]any{"apps": map[string]any{"jellyfin": map[string]any{"port": 8096}}},
		Secrets: staticSecret{"jellyfin-box-password": "jellyfin-app-password"},
		HTTP:    playbackProxyDoer(kubeconfigForServer(t, api.URL), "s5n-alice"),
	})
	if err == nil || !strings.Contains(err.Error(), "kubernetes API refused port-forward (403 Forbidden)") {
		t.Fatalf("Probe error = %v, want a clear 403 Forbidden port-forward reason", err)
	}
	if pathSeen != "/api/v1/namespaces/s5n-alice/pods/jellyfin-0/portforward" {
		t.Fatalf("port-forward path = %q", pathSeen)
	}
	for _, leak := range []string{"api-body-marker", "/api/v1/", "s5n-alice", "jellyfin-0", "alice", "jellyfin-app-password"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("probe error leaked %q: %v", leak, err)
		}
	}
}

// TestPlaybackProxyAPIServerStatusIsSanitized: an API server 403 from the
// service proxy becomes a short reason; its Status body (which may echo the
// path, namespace and user) is never returned or logged.
func TestPlaybackProxyAPIServerStatusIsSanitized(t *testing.T) {
	api := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","metadata":{},"status":"Failure","message":"services \"plex\" is forbidden at /api/v1/namespaces/s5n-alice/services/http:plex:32400/proxy/status/sessions for user alice (api-body-marker)","reason":"Forbidden","code":403}`))
	}))
	defer api.Close()

	decl := catalog.Playback{
		Path: "/status/sessions",
		Auth: catalog.PlaybackAuth{SecretKey: "plex-token", Header: "X-Plex-Token"},
		Read: catalog.PlaybackRead{Playing: catalog.PlaybackPlaying{Field: "Player.state", In: []string{"playing"}}},
	}
	_, err := playback.Probe(context.Background(), playback.Options{
		App:     "plex",
		Decl:    decl,
		Values:  map[string]any{"apps": map[string]any{"plex": map[string]any{"port": 32400}}},
		Secrets: staticSecret{"plex-token": "plex-secret-token"},
		HTTP:    playbackProxyDoer(kubeconfigForServer(t, api.URL), "s5n-alice"),
	})
	if err == nil || !strings.Contains(err.Error(), "kubernetes API service proxy refused the request: 403 Forbidden") {
		t.Fatalf("Probe error = %v, want a clear 403 Forbidden service-proxy reason", err)
	}
	for _, leak := range []string{"api-body-marker", "/api/v1/", "s5n-alice", "services/proxy", "plex-secret-token"} {
		if strings.Contains(err.Error(), leak) {
			t.Fatalf("probe error leaked %q: %v", leak, err)
		}
	}
}

// TestPlaybackProxyTransportErrorHidesAPIPath: a dial error mentions only the
// app URL, never the API server proxy path.
func TestPlaybackProxyTransportErrorHidesAPIPath(t *testing.T) {
	doer := playbackProxyDoer(kubeconfigForServer(t, "http://127.0.0.1:1"), "s5n-alice")
	req, _ := http.NewRequest(http.MethodGet, "http://emby:8096/emby/Sessions", nil)
	_, err := doer.Do(req)
	if err == nil {
		t.Fatal("Do succeeded against a closed API server")
	}
	if strings.Contains(err.Error(), "/api/v1/namespaces") || strings.Contains(err.Error(), "s5n-alice") {
		t.Fatalf("transport error leaked the API proxy path: %v", err)
	}
	if !strings.Contains(err.Error(), "service proxy") {
		t.Fatalf("transport error lacks the service proxy reason: %v", err)
	}
}
