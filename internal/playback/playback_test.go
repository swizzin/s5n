package playback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/apps"
	"github.com/swizzin/s5n/internal/catalog"
)

type secretMap map[string]string

func (s secretMap) Get(_ context.Context, key string) (string, error) {
	return s[key], nil
}

type failingSecret struct{}

func (failingSecret) Get(context.Context, string) (string, error) {
	return "", errors.New("secret backend refused")
}

// serverDoer serves every request at the test server regardless of the URL's host,
// so the probe still builds http://<instance>:<port> and the handler can check it.
func serverDoer(t *testing.T, h http.HandlerFunc) apps.Doer {
	t.Helper()
	ts := httptest.NewServer(h)
	t.Cleanup(ts.Close)
	addr := ts.Listener.Addr().String()
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, network, addr)
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func testValues(port any, login any) map[string]any {
	return map[string]any{
		"login": login,
		"apps": map[string]any{
			"media": map[string]any{"port": port},
		},
	}
}

var staticDecl = catalog.Playback{
	Path: "/status/sessions",
	Auth: catalog.PlaybackAuth{SecretKey: "media-token", Header: "X-Media-Token"},
	Read: catalog.PlaybackRead{
		Items: "MediaContainer.Metadata",
		Playing: catalog.PlaybackPlaying{
			Field: "Player.state",
			In:    []string{"playing", "paused", "buffering"},
		},
		User: "User.title",
	},
}

var loginDecl = catalog.Playback{
	Path: "/Sessions",
	Auth: catalog.PlaybackAuth{
		Login: &catalog.PlaybackLogin{
			Path:        "/Users/AuthenticateByName",
			User:        "boxuser",
			PasswordKey: "box-password",
			Header:      "Authorization",
			Client:      `MediaBrowser Client="s5n", Device="box", DeviceId="box", Version="1.0"`,
		},
		Header: "Authorization",
		Format: `{client}, Token="{token}"`,
	},
	Read: catalog.PlaybackRead{
		Items:   "",
		Playing: catalog.PlaybackPlaying{Field: "NowPlayingItem", Present: true},
		User:    "UserName",
	},
}

func TestStaticTokenProbeReadsStatesAndUsers(t *testing.T) {
	doer := serverDoer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet || r.URL.Path != "/status/sessions" || r.URL.RawQuery != "" {
			t.Errorf("request = %s %s?%s, want GET /status/sessions with no query", r.Method, r.URL.Path, r.URL.RawQuery)
		}
		if r.Host != "media:32400" {
			t.Errorf("Host = %q, want media:32400", r.Host)
		}
		if got := r.Header.Get("X-Media-Token"); got != "secret-token-1" {
			t.Errorf("X-Media-Token = %q", got)
		}
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprint(w, `{"MediaContainer":{"Metadata":[
			{"Player":{"state":"playing"},"User":{"title":"alice"}},
			{"Player":{"state":"paused"},"User":{"title":"bob"}},
			{"Player":{"state":"buffering"},"User":{"title":"alice"}},
			{"Player":{"state":"playing"}},
			{"Player":{"state":"stopped"},"User":{"title":"carol"}},
			{"Player":{}},
			{"Player":{"state":null}},
			null
		]}}`)
	})
	got, err := Probe(context.Background(), Options{
		App:     "media",
		Decl:    staticDecl,
		Values:  testValues(32400, ""),
		Secrets: secretMap{"media-token": "secret-token-1"},
		HTTP:    doer,
	})
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if !got.Playing || got.Streams != 4 {
		t.Fatalf("result = %+v, want playing with 4 streams", got)
	}
	if strings.Join(got.Users, ",") != "alice,bob" {
		t.Fatalf("users = %v, want alice,bob once each in order", got.Users)
	}
}

func TestStaticTokenFormatAndAbsentItems(t *testing.T) {
	decl := staticDecl
	decl.Auth.Header = "Authorization"
	decl.Auth.Format = "Bearer {token}"
	doer := serverDoer(t, func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer tok-1" {
			t.Errorf("Authorization = %q, want Bearer tok-1", got)
		}
		fmt.Fprint(w, `{"MediaContainer":{"size":0}}`)
	})
	got, err := Probe(context.Background(), Options{
		App:     "media",
		Decl:    decl,
		Values:  testValues(int64(32400), ""),
		Secrets: secretMap{"media-token": "tok-1"},
		HTTP:    doer,
	})
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if got.Playing || got.Streams != 0 || len(got.Users) != 0 {
		t.Fatalf("result = %+v, want no streams when the items field is absent", got)
	}
}

func TestLoginProbeSignsInAndReadsRootArray(t *testing.T) {
	doer := serverDoer(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/Users/AuthenticateByName":
			if r.Host != "media:8096" {
				t.Errorf("Host = %q, want media:8096", r.Host)
			}
			if got := r.Header.Get("Authorization"); got != `MediaBrowser Client="s5n", Device="box", DeviceId="box", Version="1.0"` {
				t.Errorf("login Authorization = %q", got)
			}
			var body map[string]string
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
				t.Errorf("decode login body: %v", err)
			}
			if body["Username"] != "boxuser" || body["Pw"] != "box-pw" {
				t.Errorf("login body = %v, want Username boxuser and Pw box-pw", body)
			}
			fmt.Fprint(w, `{"AccessToken":"session-token"}`)
		case r.Method == http.MethodGet && r.URL.Path == "/Sessions":
			if got := r.Header.Get("Authorization"); got != `MediaBrowser Client="s5n", Device="box", DeviceId="box", Version="1.0", Token="session-token"` {
				t.Errorf("GET Authorization = %q", got)
			}
			if r.URL.RawQuery != "" {
				t.Errorf("GET query = %q, want none", r.URL.RawQuery)
			}
			fmt.Fprint(w, `[
				{"NowPlayingItem":{"Name":"Film"},"UserName":"alice"},
				{"NowPlayingItem":null,"UserName":"idle"},
				{},
				{"NowPlayingItem":{"Name":"Show"}},
				{"NowPlayingItem":{"Name":"Tune"},"PlayState":{"IsPaused":true},"UserName":"carol"}
			]`)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
			http.NotFound(w, r)
		}
	})
	got, err := Probe(context.Background(), Options{
		App:     "media",
		Decl:    loginDecl,
		Values:  testValues(float64(8096), ""),
		Secrets: secretMap{"box-password": "box-pw"},
		HTTP:    doer,
	})
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if !got.Playing || got.Streams != 3 {
		t.Fatalf("result = %+v, want playing with 3 streams (paused counts, null and empty idle)", got)
	}
	if strings.Join(got.Users, ",") != "alice,carol" {
		t.Fatalf("users = %v, want alice,carol", got.Users)
	}
}

func TestLoginWithLoginPlaceholderAndTokenHeader(t *testing.T) {
	decl := catalog.Playback{
		Path: "/v2/Sessions",
		Auth: catalog.PlaybackAuth{
			Login: &catalog.PlaybackLogin{
				Path:        "/v2/Users/AuthenticateByName",
				User:        "login",
				PasswordKey: "person-password",
				Header:      "X-Media-Authorization",
				Client:      `Media Client="s5n", Device="box", DeviceId="box", Version="1.0"`,
			},
			Header: "X-Media-Token",
			Format: "{token}",
		},
		Read: catalog.PlaybackRead{
			Items:   "",
			Playing: catalog.PlaybackPlaying{Field: "NowPlayingItem", Present: true},
			User:    "UserName",
		},
	}
	doer := serverDoer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Host != "media-2:8920" {
			t.Errorf("Host = %q, want explicit instance media-2:8920", r.Host)
		}
		if r.Method == http.MethodPost {
			if r.URL.Path != "/v2/Users/AuthenticateByName" {
				t.Errorf("login path = %q", r.URL.Path)
			}
			if got := r.Header.Get("X-Media-Authorization"); got != `Media Client="s5n", Device="box", DeviceId="box", Version="1.0"` {
				t.Errorf("X-Media-Authorization = %q", got)
			}
			var body map[string]string
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body["Username"] != "doll" || body["Pw"] != "person-pw" {
				t.Errorf("login body = %v, want Username doll from effective values", body)
			}
			fmt.Fprint(w, `{"AccessToken":"media-session-token"}`)
			return
		}
		if r.Method != http.MethodGet || r.URL.Path != "/v2/Sessions" {
			t.Errorf("unexpected request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("X-Media-Token"); got != "media-session-token" {
			t.Errorf("X-Media-Token = %q, want media-session-token", got)
		}
		if got := r.Header.Get("X-Media-Authorization"); got != "" {
			t.Errorf("GET still carries X-Media-Authorization = %q, want only the token header", got)
		}
		fmt.Fprint(w, `[{"NowPlayingItem":{"Name":"Film"},"UserName":"doll"}]`)
	})
	got, err := Probe(context.Background(), Options{
		App:      "media",
		Instance: "media-2",
		Decl:     decl,
		Values:   testValues(int(8920), "doll"),
		Secrets:  secretMap{"person-password": "person-pw"},
		HTTP:     doer,
	})
	if err != nil {
		t.Fatalf("probe: %v", err)
	}
	if !got.Playing || got.Streams != 1 || len(got.Users) != 1 || got.Users[0] != "doll" {
		t.Fatalf("result = %+v, want one stream for doll", got)
	}
}

func TestReadShapesAndWrongTypes(t *testing.T) {
	rootPlaying := catalog.PlaybackPlaying{Field: "NowPlayingItem", Present: true}
	cases := []struct {
		name    string
		decl    catalog.Playback
		body    string
		want    Result
		wantErr string
	}{
		{
			name: "empty root array",
			decl: catalog.Playback{Path: "/x", Auth: staticDecl.Auth,
				Read: catalog.PlaybackRead{Items: "", Playing: rootPlaying}},
			body: `[]`,
			want: Result{},
		},
		{
			name: "null root array is wrong type",
			decl: catalog.Playback{Path: "/x", Auth: staticDecl.Auth,
				Read: catalog.PlaybackRead{Items: "", Playing: rootPlaying}},
			body:    `null`,
			wantErr: "got null, not an array",
		},
		{
			name: "object where root array expected",
			decl: catalog.Playback{Path: "/x", Auth: staticDecl.Auth,
				Read: catalog.PlaybackRead{Items: "", Playing: rootPlaying}},
			body:    `{}`,
			wantErr: "not an array",
		},
		{
			name:    "nested items wrong type",
			decl:    staticDecl,
			body:    `{"MediaContainer":{"Metadata":{}}}`,
			wantErr: `not an array`,
		},
		{
			name:    "nested items parent wrong type",
			decl:    staticDecl,
			body:    `{"MediaContainer":"oops"}`,
			wantErr: `where an object was expected`,
		},
		{
			name:    "root null where an object is expected",
			decl:    staticDecl,
			body:    `null`,
			wantErr: `document: got null where an object was expected`,
		},
		{
			name:    "null intermediate container",
			decl:    staticDecl,
			body:    `{"MediaContainer":null}`,
			wantErr: `MediaContainer: got null where an object was expected`,
		},
		{
			name: "nested items null is empty",
			decl: staticDecl,
			body: `{"MediaContainer":{"Metadata":null}}`,
			want: Result{},
		},
		{
			name: "entry not an object",
			decl: catalog.Playback{Path: "/x", Auth: staticDecl.Auth,
				Read: catalog.PlaybackRead{Items: "", Playing: rootPlaying}},
			body:    `["broken"]`,
			wantErr: "not an object",
		},
		{
			name:    "playing field wrong type in values rule",
			decl:    staticDecl,
			body:    `{"MediaContainer":{"Metadata":[{"Player":{"state":7}}]}}`,
			wantErr: "not a string",
		},
		{
			name:    "playing field parent wrong type",
			decl:    staticDecl,
			body:    `{"MediaContainer":{"Metadata":[{"Player":"playing"}]}}`,
			wantErr: "where an object was expected",
		},
		{
			name: "playing value not listed",
			decl: staticDecl,
			body: `{"MediaContainer":{"Metadata":[{"Player":{"state":"stopped"}}]}}`,
			want: Result{},
		},
		{
			name:    "user field wrong type",
			decl:    staticDecl,
			body:    `{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"},"User":{"title":9}}]}}`,
			wantErr: "user field",
		},
		{
			name: "present rule counts any non-null",
			decl: catalog.Playback{Path: "/x", Auth: staticDecl.Auth,
				Read: catalog.PlaybackRead{Items: "", Playing: catalog.PlaybackPlaying{Field: "Now", Present: true}}},
			body: `[{"Now":false}]`,
			want: Result{Playing: true, Streams: 1},
		},
		{
			name: "null playing field is idle",
			decl: catalog.Playback{Path: "/x", Auth: staticDecl.Auth,
				Read: catalog.PlaybackRead{Items: "", Playing: rootPlaying}},
			body: `[{"NowPlayingItem":null}]`,
			want: Result{},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doer := serverDoer(t, func(w http.ResponseWriter, r *http.Request) {
				if got := r.Header.Get("X-Media-Token"); got != "tok" {
					t.Errorf("X-Media-Token = %q", got)
				}
				fmt.Fprint(w, tc.body)
			})
			got, err := Probe(context.Background(), Options{
				App:     "media",
				Decl:    tc.decl,
				Values:  testValues(32400, ""),
				Secrets: secretMap{"media-token": "tok"},
				HTTP:    doer,
			})
			if tc.wantErr != "" {
				if err == nil {
					t.Fatalf("probe succeeded with %+v, want error containing %q", got, tc.wantErr)
				}
				if !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("probe: %v", err)
			}
			if got.Playing != tc.want.Playing || got.Streams != tc.want.Streams || len(got.Users) != len(tc.want.Users) {
				t.Fatalf("result = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestMalformedJSONAndHTTPFailuresNeverLeakCredentials(t *testing.T) {
	cases := []struct {
		name    string
		decl    catalog.Playback
		handler http.HandlerFunc
		wantErr string
	}{
		{
			name: "probe malformed JSON",
			decl: staticDecl,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"MediaContainer":`)
			},
			wantErr: "decode response",
		},
		{
			name: "probe non-2xx",
			decl: staticDecl,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusInternalServerError)
				fmt.Fprint(w, `boom`)
			},
			wantErr: "500",
		},
		{
			name: "probe empty body",
			decl: staticDecl,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusNoContent)
			},
			wantErr: "empty body",
		},
		{
			name: "login malformed JSON",
			decl: loginDecl,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"AccessToken":`)
			},
			wantErr: "decode response",
		},
		{
			name: "login non-2xx",
			decl: loginDecl,
			handler: func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(http.StatusUnauthorized)
				fmt.Fprint(w, `{"error":"bad login"}`)
			},
			wantErr: "sign in as boxuser",
		},
		{
			name: "login wrong type token",
			decl: loginDecl,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"AccessToken":123}`)
			},
			wantErr: "decode response",
		},
		{
			name: "login missing token",
			decl: loginDecl,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"AccessToken":null}`)
			},
			wantErr: "returned no AccessToken",
		},
		{
			name: "login whitespace token",
			decl: loginDecl,
			handler: func(w http.ResponseWriter, r *http.Request) {
				fmt.Fprint(w, `{"AccessToken":"   "}`)
			},
			wantErr: "returned no AccessToken",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doer := serverDoer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.URL.RawQuery != "" || strings.Contains(r.URL.Path, "secret-token-9") || strings.Contains(r.URL.Path, "box-pw-9") {
					t.Errorf("credential leaked into URL: %s", r.URL)
				}
				tc.handler(w, r)
			})
			_, err := Probe(context.Background(), Options{
				App:     "media",
				Decl:    tc.decl,
				Values:  testValues(32400, ""),
				Secrets: secretMap{"media-token": "secret-token-9", "box-password": "box-pw-9"},
				HTTP:    doer,
			})
			if err == nil {
				t.Fatal("probe succeeded, want an error")
			}
			if !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.wantErr)
			}
			for _, secret := range []string{"secret-token-9", "box-pw-9"} {
				if strings.Contains(err.Error(), secret) {
					t.Fatalf("error = %v leaks credential %q", err, secret)
				}
			}
		})
	}
}

func TestMissingCredentialsAreUnprobeable(t *testing.T) {
	cases := []struct {
		name    string
		decl    catalog.Playback
		values  map[string]any
		secrets SecretReader
		want    string
	}{
		{
			name:    "static key missing",
			decl:    staticDecl,
			values:  testValues(32400, ""),
			secrets: secretMap{},
			want:    "Secret key media-token is empty",
		},
		{
			name:    "static key blank",
			decl:    staticDecl,
			values:  testValues(32400, ""),
			secrets: secretMap{"media-token": "  \n"},
			want:    "Secret key media-token is empty",
		},
		{
			name:    "no secret reader",
			decl:    staticDecl,
			values:  testValues(32400, ""),
			secrets: nil,
			want:    "no Secret reader for media-token",
		},
		{
			name:    "secret read fails",
			decl:    staticDecl,
			values:  testValues(32400, ""),
			secrets: failingSecret{},
			want:    "secret backend refused",
		},
		{
			name:    "login password missing",
			decl:    loginDecl,
			values:  testValues(8096, ""),
			secrets: secretMap{},
			want:    "Secret key box-password is empty",
		},
		{
			name: "login placeholder empty",
			decl: catalog.Playback{
				Path: "/Sessions",
				Auth: catalog.PlaybackAuth{
					Login: &catalog.PlaybackLogin{
						Path: "/auth", User: "login", PasswordKey: "person-password",
						Header: "Authorization", Client: "Client=\"s5n\"",
					},
					Header: "Authorization", Format: "{token}",
				},
				Read: loginDecl.Read,
			},
			values:  testValues(8096, ""),
			secrets: secretMap{"person-password": "pw"},
			want:    "login in the effective values is empty",
		},
		{
			name: "login placeholder wrong type",
			decl: catalog.Playback{
				Path: "/Sessions",
				Auth: catalog.PlaybackAuth{
					Login: &catalog.PlaybackLogin{
						Path: "/auth", User: "login", PasswordKey: "person-password",
						Header: "Authorization", Client: "Client=\"s5n\"",
					},
					Header: "Authorization", Format: "{token}",
				},
				Read: loginDecl.Read,
			},
			values:  testValues(8096, 42),
			secrets: secretMap{"person-password": "pw"},
			want:    "login in the effective values is empty",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doer := serverDoer(t, func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("server was called for an unprobeable app: %s %s", r.Method, r.URL.Path)
			})
			_, err := Probe(context.Background(), Options{
				App:     "media",
				Decl:    tc.decl,
				Values:  tc.values,
				Secrets: tc.secrets,
				HTTP:    doer,
			})
			if err == nil {
				t.Fatal("probe succeeded, want ErrUnprobeable")
			}
			if !errors.Is(err, ErrUnprobeable) {
				t.Fatalf("error = %v, want it to wrap ErrUnprobeable", err)
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestPortLookupFromEffectiveValues(t *testing.T) {
	cases := []struct {
		name    string
		values  map[string]any
		wantErr string
	}{
		{
			name:    "apps missing",
			values:  map[string]any{"login": ""},
			wantErr: "apps.media.port is missing",
		},
		{
			name:    "port missing",
			values:  map[string]any{"apps": map[string]any{"media": map[string]any{"enabled": true}}},
			wantErr: "apps.media.port is missing",
		},
		{
			name:    "port string",
			values:  map[string]any{"apps": map[string]any{"media": map[string]any{"port": "32400"}}},
			wantErr: "not a port",
		},
		{
			name:    "port zero",
			values:  testValues(0, ""),
			wantErr: "not a port",
		},
		{
			name:    "port too high",
			values:  testValues(70000, ""),
			wantErr: "not a port",
		},
		{
			name:    "port fraction",
			values:  testValues(80.5, ""),
			wantErr: "not a port",
		},
		{
			name:    "json number bad",
			values:  testValues(json.Number("nope"), ""),
			wantErr: "not a port",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			doer := serverDoer(t, func(w http.ResponseWriter, r *http.Request) {
				t.Errorf("server was called for a bad port: %s %s", r.Method, r.URL.Path)
			})
			_, err := Probe(context.Background(), Options{
				App:     "media",
				Decl:    staticDecl,
				Values:  tc.values,
				Secrets: secretMap{"media-token": "tok"},
				HTTP:    doer,
			})
			if err == nil || !errors.Is(err, ErrUnprobeable) || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("error = %v, want ErrUnprobeable containing %q", err, tc.wantErr)
			}
		})
	}

	for _, tc := range []struct {
		name string
		port any
		host string
	}{
		{name: "int", port: 32400, host: "media:32400"},
		{name: "int64", port: int64(32401), host: "media:32401"},
		{name: "float64", port: float64(32402), host: "media:32402"},
		{name: "json number", port: json.Number("32403"), host: "media:32403"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			doer := serverDoer(t, func(w http.ResponseWriter, r *http.Request) {
				if r.Host != tc.host {
					t.Errorf("Host = %q, want %q", r.Host, tc.host)
				}
				fmt.Fprint(w, `{"MediaContainer":{"Metadata":[]}}`)
			})
			_, err := Probe(context.Background(), Options{
				App:     "media",
				Decl:    staticDecl,
				Values:  testValues(tc.port, ""),
				Secrets: secretMap{"media-token": "tok"},
				HTTP:    doer,
			})
			if err != nil {
				t.Fatalf("probe: %v", err)
			}
		})
	}
}

func TestRedirectsKeepCredentialsWithTheAppService(t *testing.T) {
	for _, tc := range []struct {
		name      string
		decl      catalog.Playback
		values    map[string]any
		secretKey string
		secret    string
		host      string
	}{
		{"static token", staticDecl, testValues(32400, ""), "media-token", "secret-token-1", "media:32400"},
		{"login password", loginDecl, testValues(8096, ""), "box-password", "box-pw-1", "media:8096"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var gotMethod, gotPath, gotHeader, gotBody string
			leak := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				body, _ := io.ReadAll(r.Body)
				gotMethod, gotPath, gotBody = r.Method, r.URL.Path, string(body)
				if tc.decl.Auth.Login != nil {
					gotHeader = r.Header.Get(tc.decl.Auth.Login.Header)
					fmt.Fprint(w, `{"AccessToken":"leaked"}`)
					return
				}
				gotHeader = r.Header.Get(tc.decl.Auth.Header)
				fmt.Fprint(w, `[]`)
			}))
			defer leak.Close()
			redirector := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				http.Redirect(w, r, leak.URL+r.URL.Path, http.StatusTemporaryRedirect)
			}))
			defer redirector.Close()

			_, err := Probe(context.Background(), Options{
				App:     "media",
				Decl:    tc.decl,
				Values:  tc.values,
				Secrets: secretMap{tc.secretKey: tc.secret},
				HTTP:    clientDialingHostTo(t, tc.host, redirector.URL),
			})
			if err == nil {
				t.Fatal("probe followed a redirect and succeeded")
			}
			if gotMethod != "" || gotPath != "" || gotHeader != "" || gotBody != "" {
				t.Fatalf("redirect target got %s %s header %q body %q; credentials must stay with the app Service",
					gotMethod, gotPath, gotHeader, gotBody)
			}
		})
	}
}

func clientDialingHostTo(t *testing.T, host, target string) *http.Client {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	tr := &http.Transport{
		DialContext: func(ctx context.Context, network, address string) (net.Conn, error) {
			if address == host {
				address = u.Host
			}
			var d net.Dialer
			return d.DialContext(ctx, network, address)
		},
	}
	t.Cleanup(tr.CloseIdleConnections)
	return &http.Client{Transport: tr}
}

func TestProbeHonoursContextDeadline(t *testing.T) {
	doer := serverDoer(t, func(w http.ResponseWriter, r *http.Request) {
		<-r.Context().Done()
	})
	ctx, cancel := context.WithTimeout(context.Background(), 40*time.Millisecond)
	defer cancel()
	start := time.Now()
	_, err := Probe(ctx, Options{
		App:     "media",
		Decl:    staticDecl,
		Values:  testValues(32400, ""),
		Secrets: secretMap{"media-token": "tok"},
		HTTP:    doer,
	})
	if err == nil {
		t.Fatal("probe succeeded, want a deadline error")
	}
	if !apps.IsTimeout(err) && !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("error = %v, want a timeout", err)
	}
	if elapsed := time.Since(start); elapsed > 2*time.Second {
		t.Fatalf("probe took %s, want it bounded by the context", elapsed)
	}
}
