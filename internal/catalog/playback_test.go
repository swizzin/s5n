package catalog

import (
	"reflect"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"
)

const validStaticPlayback = `playback:
  path: /status/sessions
  auth:
    secretKey: plex-token
    header: X-Plex-Token
  read:
    items: MediaContainer.Metadata
    playing:
      field: Player.state
      in: [playing, paused, buffering]
    user: User.title
`

const validLoginPlayback = `playback:
  path: /Sessions
  auth:
    login:
      path: /Users/AuthenticateByName
      user: login
      passwordKey: box-password
      header: Authorization
      client: 'MediaBrowser Client="s5n", Device="box", DeviceId="box", Version="1.0"'
    header: Authorization
    format: '{client}, Token="{token}"'
  read:
    items: ''
    playing:
      field: NowPlayingItem
      present: true
    user: UserName
`

func indentLines(s, prefix string) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	for i := range lines {
		lines[i] = prefix + lines[i]
	}
	return strings.Join(lines, "\n")
}

func manifestWithAlphaPlayback(playback string) string {
	return strings.Replace(miniManifest, "  alpha:\n",
		"  alpha:\n"+indentLines(playback, "    ")+"\n", 1)
}

// TestPlaybackDeclarationsParseAndRoundTrip proves both credential shapes and every
// read rule survive the strict decoder, including a re-marshalled declaration.
func TestPlaybackDeclarationsParseAndRoundTrip(t *testing.T) {
	wantStatic := &Playback{
		Path: "/status/sessions",
		Auth: PlaybackAuth{SecretKey: "plex-token", Header: "X-Plex-Token"},
		Read: PlaybackRead{
			Items: "MediaContainer.Metadata",
			Playing: PlaybackPlaying{
				Field: "Player.state",
				In:    []string{"playing", "paused", "buffering"},
			},
			User: "User.title",
		},
	}
	wantLogin := &Playback{
		Path: "/Sessions",
		Auth: PlaybackAuth{
			Login: &PlaybackLogin{
				Path:        "/Users/AuthenticateByName",
				User:        "login",
				PasswordKey: "box-password",
				Header:      "Authorization",
				Client:      `MediaBrowser Client="s5n", Device="box", DeviceId="box", Version="1.0"`,
			},
			Header: "Authorization",
			Format: `{client}, Token="{token}"`,
		},
		Read: PlaybackRead{
			Items:   "",
			Playing: PlaybackPlaying{Field: "NowPlayingItem", Present: true},
			User:    "UserName",
		},
	}

	cases := []struct {
		name     string
		manifest string
		want     *Playback
	}{
		{name: "static token", manifest: validStaticPlayback, want: wantStatic},
		{name: "login", manifest: validLoginPlayback, want: wantLogin},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cat, err := parseMini(t, manifestWithAlphaPlayback(tc.manifest))
			if err != nil {
				t.Fatalf("parse: %v", err)
			}
			alpha, ok := cat.App("alpha")
			if !ok {
				t.Fatal("alpha is missing")
			}
			if !reflect.DeepEqual(alpha.Playback, tc.want) {
				t.Fatalf("alpha playback = %+v, want %+v", alpha.Playback, tc.want)
			}
			beta, _ := cat.App("beta")
			if beta.Playback != nil {
				t.Fatalf("beta playback = %+v, want none for an app without the key", beta.Playback)
			}

			marshaled, err := yaml.Marshal(tc.want)
			if err != nil {
				t.Fatalf("marshal playback: %v", err)
			}
			again, err := parseMini(t, manifestWithAlphaPlayback("playback:\n"+indentLines(string(marshaled), "  ")))
			if err != nil {
				t.Fatalf("parse the re-marshalled playback: %v\n%s", err, marshaled)
			}
			app, _ := again.App("alpha")
			if !reflect.DeepEqual(app.Playback, tc.want) {
				t.Fatalf("round-trip playback = %+v, want %+v", app.Playback, tc.want)
			}
		})
	}
}

// TestRealChartDeclaresPlayback pins the three media apps' declarations and proves
// no other catalog app carries a playback probe.
func TestRealChartDeclaresPlayback(t *testing.T) {
	cat, err := Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	want := map[string]*Playback{
		"plex": {
			Path: "/status/sessions",
			Auth: PlaybackAuth{SecretKey: "plex-token", Header: "X-Plex-Token"},
			Read: PlaybackRead{
				Items: "MediaContainer.Metadata",
				Playing: PlaybackPlaying{
					Field: "Player.state",
					In:    []string{"playing", "paused", "buffering"},
				},
				User: "User.title",
			},
		},
		"jellyfin": {
			Path: "/Sessions",
			Auth: PlaybackAuth{
				Login: &PlaybackLogin{
					Path:        "/Users/AuthenticateByName",
					User:        "s5n",
					PasswordKey: "jellyfin-box-password",
					Header:      "Authorization",
					Client:      `MediaBrowser Client="s5n", Device="box-update", DeviceId="s5n-update", Version="1.0"`,
				},
				Header: "Authorization",
				Format: `{client}, Token="{token}"`,
			},
			Read: PlaybackRead{
				Items:   "",
				Playing: PlaybackPlaying{Field: "NowPlayingItem", Present: true},
				User:    "UserName",
			},
		},
		"emby": {
			Path: "/emby/Sessions",
			Auth: PlaybackAuth{
				Login: &PlaybackLogin{
					Path:        "/emby/Users/AuthenticateByName",
					User:        "login",
					PasswordKey: "emby-user-password",
					Header:      "X-Emby-Authorization",
					Client:      `Emby Client="s5n", Device="box-update", DeviceId="s5n-update", Version="1.0"`,
				},
				Header: "X-Emby-Token",
				Format: "{token}",
			},
			Read: PlaybackRead{
				Items:   "",
				Playing: PlaybackPlaying{Field: "NowPlayingItem", Present: true},
				User:    "UserName",
			},
		},
	}
	for _, app := range cat.Apps() {
		expected, ok := want[app.Name]
		if !ok {
			if app.Playback != nil {
				t.Errorf("apps.%s declares playback but only plex, jellyfin and emby may", app.Name)
			}
			continue
		}
		if !reflect.DeepEqual(app.Playback, expected) {
			t.Errorf("apps.%s playback = %+v, want %+v", app.Name, app.Playback, expected)
		}
	}
}

func TestPlaybackRefusals(t *testing.T) {
	static := func(path, auth, read string) string {
		return "playback:\n  path: " + path + "\n  auth:\n" + indentLines(auth, "    ") +
			"\n  read:\n" + indentLines(read, "    ") + "\n"
	}
	login := func(loginYAML, authTail, read string) string {
		return "playback:\n  path: /Sessions\n  auth:\n    login:\n" +
			indentLines(loginYAML, "      ") + "\n" + indentLines(authTail, "    ") +
			"\n  read:\n" + indentLines(read, "    ") + "\n"
	}
	validAuth := "secretKey: plex-token\nheader: X-Plex-Token"
	validRead := "items: MediaContainer.Metadata\nplaying:\n  field: Player.state\n  in: [playing, paused, buffering]"
	validLogin := "path: /Users/AuthenticateByName\nuser: boxuser\npasswordKey: box-password\nheader: Authorization\nclient: 'MediaBrowser Client=\"s5n\"'"

	cases := []struct {
		name  string
		play  string
		wants []string
	}{
		{
			name:  "unknown playback field",
			play:  static("/sessions", validAuth, validRead) + "  extra: true\n",
			wants: []string{"extra"},
		},
		{
			name:  "unknown auth field",
			play:  static("/sessions", validAuth+"\nbogus: x", validRead),
			wants: []string{"bogus"},
		},
		{
			name:  "unknown login field",
			play:  login(validLogin+"\nbonus: x", "header: Authorization\nformat: '{token}'", validRead),
			wants: []string{"bonus"},
		},
		{
			name:  "unknown read field",
			play:  static("/sessions", validAuth, validRead+"\nother: x"),
			wants: []string{"other"},
		},
		{
			name:  "unknown playing field",
			play:  static("/sessions", validAuth, "items: ''\nplaying:\n  field: State\n  present: true\n  bogus: x"),
			wants: []string{"bogus"},
		},
		{
			name:  "path empty",
			play:  static("''", validAuth, validRead),
			wants: []string{"apps.alpha.playback.path: is empty"},
		},
		{
			name:  "path relative",
			play:  static("sessions", validAuth, validRead),
			wants: []string{"does not start with /"},
		},
		{
			name:  "path root",
			play:  static("'/'", validAuth, validRead),
			wants: []string{"apps.alpha.playback.path: / is the app root"},
		},
		{
			name:  "path trailing slash",
			play:  static("/sessions/", validAuth, validRead),
			wants: []string{"ends with /"},
		},
		{
			name:  "path empty segment",
			play:  static("//host/sessions", validAuth, validRead),
			wants: []string{"empty path segment"},
		},
		{
			name:  "path query",
			play:  static("'/sessions?token=x'", validAuth, validRead),
			wants: []string{"a character a path has no business having"},
		},
		{
			name:  "path fragment",
			play:  static("'/sessions#x'", validAuth, validRead),
			wants: []string{"a character a path has no business having"},
		},
		{
			name:  "path dot segment",
			play:  static("'/sessions/../x'", validAuth, validRead),
			wants: []string{"a character a path has no business having"},
		},
		{
			name:  "no credential",
			play:  static("/sessions", "header: X-Token", validRead),
			wants: []string{"names no credential"},
		},
		{
			name:  "both credentials",
			play:  login(validLogin, "secretKey: plex-token\nheader: Authorization\nformat: '{token}'", validRead),
			wants: []string{"names both secretKey and login"},
		},
		{
			name:  "secret key uppercase",
			play:  static("/sessions", "secretKey: Plex-Token\nheader: X-Plex-Token", validRead),
			wants: []string{"not a release Secret key"},
		},
		{
			name:  "secret key path walk",
			play:  static("/sessions", "secretKey: ../token\nheader: X-Plex-Token", validRead),
			wants: []string{"not a release Secret key"},
		},
		{
			name:  "secret key trailing hyphen",
			play:  static("/sessions", "secretKey: plex-\nheader: X-Plex-Token", validRead),
			wants: []string{"not a release Secret key"},
		},
		{
			name:  "auth header bad",
			play:  static("/sessions", "secretKey: plex-token\nheader: X Token", validRead),
			wants: []string{"not an HTTP header name"},
		},
		{
			name:  "format no token",
			play:  login(validLogin, "header: Authorization\nformat: 'Bearer {client}'", validRead),
			wants: []string{"names no {token}"},
		},
		{
			name:  "format unknown placeholder",
			play:  login(validLogin, "header: Authorization\nformat: '{other}'", validRead),
			wants: []string{"unknown placeholder"},
		},
		{
			name:  "format unclosed brace",
			play:  login(validLogin, "header: Authorization\nformat: '{token'", validRead),
			wants: []string{"unclosed {"},
		},
		{
			name:  "format stray close brace",
			play:  login(validLogin, "header: Authorization\nformat: '{token}}'", validRead),
			wants: []string{"has a } with no matching {"},
		},
		{
			name:  "format client without login",
			play:  static("/sessions", "secretKey: plex-token\nheader: X-Plex-Token\nformat: 'Bearer {client} {token}'", validRead),
			wants: []string{"names {client} without a login"},
		},
		{
			name:  "format newline",
			play:  static("/sessions", "secretKey: plex-token\nheader: X-Plex-Token\nformat: \"{token}\\nX\"", validRead),
			wants: []string{"must be one line"},
		},
		{
			name:  "login path empty",
			play:  login(strings.Replace(validLogin, "path: /Users/AuthenticateByName", "path: ''", 1), "header: Authorization\nformat: '{token}'", validRead),
			wants: []string{"apps.alpha.playback.auth.login.path: is empty"},
		},
		{
			name:  "login path relative",
			play:  login(strings.Replace(validLogin, "path: /Users/AuthenticateByName", "path: Users", 1), "header: Authorization\nformat: '{token}'", validRead),
			wants: []string{"apps.alpha.playback.auth.login.path", "does not start with /"},
		},
		{
			name:  "login user empty",
			play:  login(strings.Replace(validLogin, "user: boxuser", "user: ''", 1), "header: Authorization\nformat: '{token}'", validRead),
			wants: []string{"apps.alpha.playback.auth.login.user: is empty"},
		},
		{
			name:  "login user whitespace",
			play:  login(strings.Replace(validLogin, "user: boxuser", "user: 'bad user'", 1), "header: Authorization\nformat: '{token}'", validRead),
			wants: []string{"is not an account name"},
		},
		{
			name:  "login password key bad",
			play:  login(strings.Replace(validLogin, "passwordKey: box-password", "passwordKey: Bad Key", 1), "header: Authorization\nformat: '{token}'", validRead),
			wants: []string{"not a release Secret key"},
		},
		{
			name:  "login header bad",
			play:  login(strings.Replace(validLogin, "header: Authorization", "header: 'Bad:Header'", 1), "header: Authorization\nformat: '{token}'", validRead),
			wants: []string{"not an HTTP header name"},
		},
		{
			name:  "login client empty",
			play:  login(strings.Replace(validLogin, "client: 'MediaBrowser Client=\"s5n\"'", "client: ''", 1), "header: Authorization\nformat: '{token}'", validRead),
			wants: []string{"apps.alpha.playback.auth.login.client: is empty"},
		},
		{
			name:  "login client newline",
			play:  login(strings.Replace(validLogin, "client: 'MediaBrowser Client=\"s5n\"'", "client: \"MediaBrowser\\nClient\"", 1), "header: Authorization\nformat: '{token}'", validRead),
			wants: []string{"must be one line of header text"},
		},
		{
			name:  "auth header empty",
			play:  login(validLogin, "header: ''\nformat: '{token}'", validRead),
			wants: []string{"apps.alpha.playback.auth.header: \"\" is not an HTTP header name"},
		},
		{
			name:  "items bad path",
			play:  static("/sessions", validAuth, "items: MediaContainer..Metadata\nplaying:\n  field: Player.state\n  in: [playing]"),
			wants: []string{"apps.alpha.playback.read.items", "not a dotted JSON path"},
		},
		{
			name:  "items list index",
			play:  static("/sessions", validAuth, "items: MediaContainer[0]\nplaying:\n  field: Player.state\n  in: [playing]"),
			wants: []string{"not a dotted JSON path"},
		},
		{
			name:  "playing field empty",
			play:  static("/sessions", validAuth, "items: ''\nplaying:\n  field: ''\n  present: true"),
			wants: []string{"apps.alpha.playback.read.playing.field", "not a dotted JSON path"},
		},
		{
			name:  "playing both rules",
			play:  static("/sessions", validAuth, "items: ''\nplaying:\n  field: State\n  present: true\n  in: [playing]"),
			wants: []string{"names both in and present"},
		},
		{
			name:  "playing no rule",
			play:  static("/sessions", validAuth, "items: ''\nplaying:\n  field: State"),
			wants: []string{"names no rule"},
		},
		{
			name:  "playing false present",
			play:  static("/sessions", validAuth, "items: ''\nplaying:\n  field: State\n  present: false"),
			wants: []string{"names no rule"},
		},
		{
			name:  "playing in duplicate",
			play:  static("/sessions", validAuth, "items: ''\nplaying:\n  field: State\n  in: [playing, playing]"),
			wants: []string{"\"playing\" is listed twice"},
		},
		{
			name:  "playing in empty value",
			play:  static("/sessions", validAuth, "items: ''\nplaying:\n  field: State\n  in: ['']"),
			wants: []string{"apps.alpha.playback.read.playing.in[0]: is empty"},
		},
		{
			name:  "user path bad",
			play:  static("/sessions", validAuth, validRead+"\nuser: User..title"),
			wants: []string{"apps.alpha.playback.read.user", "not a dotted JSON path"},
		},
		{
			name:  "read missing",
			play:  static("/sessions", validAuth, "items: ''"),
			wants: []string{"apps.alpha.playback.read.playing.field", "names no rule"},
		},
		{
			name:  "wrong present type",
			play:  static("/sessions", validAuth, "items: ''\nplaying:\n  field: State\n  present: [true]"),
			wants: []string{"cannot unmarshal"},
		},
		{
			name:  "wrong items type",
			play:  static("/sessions", validAuth, "items: [a]\nplaying:\n  field: State\n  in: [playing]"),
			wants: []string{"cannot unmarshal !!seq into string"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := parseMini(t, manifestWithAlphaPlayback(tc.play))
			if err == nil {
				t.Fatalf("the manifest was accepted:\n%s", tc.play)
			}
			for _, want := range tc.wants {
				if !strings.Contains(err.Error(), want) {
					t.Fatalf("error does not contain %q: %v", want, err)
				}
			}
		})
	}
}
