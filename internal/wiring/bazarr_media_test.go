package wiring

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/swizzin/s5n/internal/apps"
)

// fakeJellyfin is the server a Bazarr is pointed at: the wizard is done, box's account
// signs in, one key exists, and the libraries are rows this fake creates from the
// POST the Job sends.
type fakeJellyfin struct {
	mu      sync.Mutex
	libs    []apps.Library
	token   string
	boxKey  string
	users   []apps.User
	network map[string]any
	posts   int
}

func newFakeJellyfin() *fakeJellyfin {
	return &fakeJellyfin{
		token:  "jf-session-token",
		boxKey: "jf-api-key",
		users: []apps.User{
			{ID: "id-s5n", Name: "s5n", Policy: map[string]any{"IsAdministrator": true}},
			{ID: "id-alice", Name: "alice", Policy: map[string]any{"IsAdministrator": true}},
		},
		network: map[string]any{"KnownProxies": []any{}},
	}
}

func (f *fakeJellyfin) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		switch {
		case r.URL.Path == "/System/Info/Public":
			writeJSON(w, map[string]any{"Version": "12.4", "StartupWizardCompleted": true})
		case r.URL.Path == "/Users/AuthenticateByName":
			var body struct{ Username, Pw string }
			_ = json.NewDecoder(r.Body).Decode(&body)
			if body.Username != "s5n" || body.Pw != "box-pw" {
				w.WriteHeader(http.StatusUnauthorized)
				return
			}
			writeJSON(w, map[string]any{"AccessToken": f.token})
		case r.URL.Path == "/Users" && r.Method == http.MethodGet:
			writeJSON(w, f.users)
		case r.URL.Path == "/Auth/Keys" && r.Method == http.MethodGet:
			writeJSON(w, map[string]any{"Items": []apps.APIKey{{AppName: "s5n", AccessToken: f.boxKey}}})
		case r.URL.Path == "/Library/VirtualFolders" && r.Method == http.MethodGet:
			writeJSON(w, f.libs)
		case r.URL.Path == "/Library/VirtualFolders" && r.Method == http.MethodPost:
			f.posts++
			q := r.URL.Query()
			f.libs = append(f.libs, apps.Library{
				Name: q.Get("name"), ItemID: "id-" + q.Get("name"),
				CollectionType: q.Get("collectionType"),
				Locations:      []string{q.Get("paths")},
			})
			w.WriteHeader(http.StatusNoContent)
		case r.URL.Path == "/System/Configuration/network" && r.Method == http.MethodGet:
			writeJSON(w, f.network)
		default:
			http.Error(w, "unexpected "+r.Method+" "+r.URL.Path, http.StatusNotFound)
		}
	}
}

// fakePlexForBazarr is Plex's identity and its sections: claimed or not, and the
// token one server accepts.
type fakePlexForBazarr struct {
	mu       sync.Mutex
	claimed  bool
	accept   string
	sections []apps.Section
}

func (f *fakePlexForBazarr) handler() http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		if r.URL.Path == "/identity" {
			claimed := "0"
			if f.claimed {
				claimed = "1"
			}
			w.Header().Set("Content-Type", "application/xml")
			_, _ = w.Write([]byte(`<MediaContainer claimed="` + claimed + `" machineIdentifier="machine-1" version="1.43.5"></MediaContainer>`))
			return
		}
		if r.URL.Path != "/library/sections" {
			http.Error(w, "unexpected "+r.URL.Path, http.StatusNotFound)
			return
		}
		if r.Header.Get("X-Plex-Token") != f.accept {
			w.WriteHeader(http.StatusUnauthorized)
			return
		}
		var b strings.Builder
		b.WriteString(`<MediaContainer>`)
		for _, s := range f.sections {
			b.WriteString(`<Directory key="` + s.Key + `" type="` + s.Type + `" title="` + s.Title + `">`)
			for _, loc := range s.Locations {
				b.WriteString(`<Location path="` + loc + `"/>`)
			}
			b.WriteString(`</Directory>`)
		}
		b.WriteString(`</MediaContainer>`)
		w.Header().Set("Content-Type", "application/xml")
		_, _ = w.Write([]byte(b.String()))
	}
}

// newJellyfinBazarrHarness is the Arr/QBittorrent fake plus a Jellyfin server and one
// Bazarr pointed at the pair.
func newJellyfinBazarrHarness(t *testing.T) (*harness, *fakeJellyfin, *httptest.Server) {
	t.Helper()
	h := newHarness(t)
	jf := newFakeJellyfin()
	jfSrv := httptest.NewServer(jf.handler())
	bazarrSrv := httptest.NewServer(h.stack.bazarrHandler("bazarr", "/bazarr", "bazarr-key"))
	t.Cleanup(func() { jfSrv.Close(); bazarrSrv.Close() })

	dir := t.TempDir()
	userPW := filepath.Join(dir, "jellyfin-user-password")
	boxPW := filepath.Join(dir, "jellyfin-box-password")
	for _, p := range []struct{ path, value string }{
		{userPW, "person-pw"}, {boxPW, "box-pw"},
	} {
		if err := os.WriteFile(p.path, []byte(p.value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	h.config.Jellyfin = &JellyfinConfig{
		URL: jfSrv.URL, Username: "alice",
		UserPasswordFile: userPW, BoxPasswordFile: boxPW,
		Libraries: []JellyfinLibrary{
			{Instance: "sonarr", Name: "TV", CollectionType: "tvshows", Path: h.config.Instances[0].RootFolder},
			{Instance: "radarr", Name: "Movies", CollectionType: "movies", Path: h.config.Instances[1].RootFolder},
		},
	}
	bazarrKey := filepath.Join(dir, "bazarr.key")
	if err := os.WriteFile(bazarrKey, []byte("bazarr-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	sonarrHost, sonarrPort := mustHostPort(t, h.config.Instances[0].URL)
	radarrHost, radarrPort := mustHostPort(t, h.config.Instances[1].URL)
	h.config.Bazarrs = []BazarrConfig{{
		Name: "bazarr", URL: bazarrSrv.URL, URLBase: "/bazarr", APIKeyFile: bazarrKey,
		Sonarr: &BazarrSide{Host: sonarrHost, Port: sonarrPort, URLBase: "/sonarr", APIKeyFile: h.config.Instances[0].APIKeyFile, Instance: "sonarr"},
		Radarr: &BazarrSide{Host: radarrHost, Port: radarrPort, URLBase: "/radarr", APIKeyFile: h.config.Instances[1].APIKeyFile, Instance: "radarr"},
	}}
	h.runner.Config = h.config
	return h, jf, bazarrSrv
}

// The libraries Bazarr gets are its own pair's, by live name and id; the 4K pair is a
// second Bazarr, and the names come from the server, not the config.
func TestBazarrJellyfinLibrariesFollowItsPair(t *testing.T) {
	r := &Runner{Config: Config{
		Instances: []Instance{
			{Name: "sonarr", Kind: "sonarr", RootFolder: "/data/media/tv"},
			{Name: "sonarr-4k", Kind: "sonarr", RootFolder: "/data/media/tv-4k"},
			{Name: "radarr", Kind: "radarr", RootFolder: "/data/media/movies"},
			{Name: "radarr-4k", Kind: "radarr", RootFolder: "/data/media/movies-4k"},
		},
		Jellyfin: &JellyfinConfig{Libraries: []JellyfinLibrary{
			{Instance: "sonarr", Name: "TV", CollectionType: "tvshows", Path: "/data/media/tv"},
			{Instance: "sonarr-4k", Name: "4K TV", CollectionType: "tvshows", Path: "/data/media/tv-4k"},
			{Instance: "radarr", Name: "Movies", CollectionType: "movies", Path: "/data/media/movies"},
			{Instance: "radarr-4k", Name: "4K Movies", CollectionType: "movies", Path: "/data/media/movies-4k"},
		}},
	}}
	// A migrated server's names are its own; the live ones are what Bazarr stores.
	r.jellyfinLibs = []apps.Library{
		{Name: "Shows", ItemID: "id-shows", CollectionType: "tvshows", Locations: []string{"/data/media/tv"}},
		{Name: "4K Shows", ItemID: "id-shows-4k", CollectionType: "tvshows", Locations: []string{"/data/media/tv-4k"}},
		{Name: "Films", ItemID: "id-films", CollectionType: "movies", Locations: []string{"/data/media/movies"}},
		{Name: "4K Films", ItemID: "id-films-4k", CollectionType: "movies", Locations: []string{"/data/media/movies-4k"}},
	}
	for _, tc := range []struct {
		name   string
		bz     BazarrConfig
		movie  []apps.SubtitleLibrary
		series []apps.SubtitleLibrary
	}{
		{
			name:   "hd",
			bz:     BazarrConfig{Name: "bazarr", Sonarr: &BazarrSide{Instance: "sonarr"}, Radarr: &BazarrSide{Instance: "radarr"}},
			movie:  []apps.SubtitleLibrary{{Name: "Films", ID: "id-films"}},
			series: []apps.SubtitleLibrary{{Name: "Shows", ID: "id-shows"}},
		},
		{
			name:   "4k",
			bz:     BazarrConfig{Name: "bazarr-4k", Sonarr: &BazarrSide{Instance: "sonarr-4k"}, Radarr: &BazarrSide{Instance: "radarr-4k"}},
			movie:  []apps.SubtitleLibrary{{Name: "4K Films", ID: "id-films-4k"}},
			series: []apps.SubtitleLibrary{{Name: "4K Shows", ID: "id-shows-4k"}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			movie, series, err := r.bazarrJellyfinLibraries(tc.bz)
			if err != nil {
				t.Fatal(err)
			}
			if !sameSubtitleLibraries(movie, tc.movie) {
				t.Errorf("movies = %+v, want %+v", movie, tc.movie)
			}
			if !sameSubtitleLibraries(series, tc.series) {
				t.Errorf("series = %+v, want %+v", series, tc.series)
			}
		})
	}
}

func sameSubtitleLibraries(got, want []apps.SubtitleLibrary) bool {
	if len(got) != len(want) {
		return false
	}
	for i := range got {
		if got[i] != want[i] {
			return false
		}
	}
	return true
}

// The whole chain: the Job creates the libraries under the display names, mints one
// key, and copies the server's URL, key and that pair's libraries into Bazarr.
func TestWiringWiresBazarrToJellyfin(t *testing.T) {
	h, jf, _ := newJellyfinBazarrHarness(t)
	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	if got := stepByName(t, res, "bazarr/jellyfin").Result; got != "ok" {
		t.Fatalf("bazarr/jellyfin = %q, want ok\n%s", got, Summary(res))
	}
	for _, name := range []string{"jellyfin/library/sonarr", "jellyfin/library/radarr"} {
		if step := stepByName(t, res, name); step.Result != "ok" || step.Detail != "created" {
			t.Fatalf("%s = %+v, want ok created", name, step)
		}
	}
	jf.mu.Lock()
	names := map[string]string{}
	types := map[string]string{}
	for _, lib := range jf.libs {
		names[lib.Name] = lib.ItemID
		types[lib.Name] = lib.CollectionType
	}
	jf.mu.Unlock()
	if names["TV"] == "" || names["Movies"] == "" {
		t.Fatalf("Jellyfin libraries = %v, want TV and Movies", names)
	}
	if types["TV"] != "tvshows" || types["Movies"] != "movies" {
		t.Fatalf("Jellyfin collection types = %v, want TV as tvshows and Movies as movies", types)
	}
	for section, want := range map[string]any{
		"general.use_jellyfin":           true,
		"jellyfin.url":                   h.config.Jellyfin.URL,
		"jellyfin.apikey":                "jf-api-key",
		"jellyfin.update_movie_library":  true,
		"jellyfin.update_series_library": true,
	} {
		parts := strings.SplitN(section, ".", 2)
		if got := h.stack.bazarrValue("bazarr", parts[0], parts[1]); !SameValueForTest(got, want) {
			t.Errorf("%s = %v, want %v", section, got, want)
		}
	}
	if got := h.stack.bazarrValue("bazarr", "jellyfin", "movie_library"); !SameValueForTest(got, []any{"Movies"}) {
		t.Errorf("movie_library = %v, want [Movies]", got)
	}
	if got := h.stack.bazarrValue("bazarr", "jellyfin", "series_library"); !SameValueForTest(got, []any{"TV"}) {
		t.Errorf("series_library = %v, want [TV]", got)
	}
	if got := h.stack.bazarrValue("bazarr", "jellyfin", "movie_library_ids"); !SameValueForTest(got, []any{"id-Movies"}) {
		t.Errorf("movie_library_ids = %v", got)
	}
	// The copied key is recorded only as a fingerprint, in owned.json.
	var rec OwnedRecord
	if err := json.Unmarshal([]byte(h.cmData["owned.json"]), &rec); err != nil {
		t.Fatalf("owned.json: %v", err)
	}
	if got, want := rec.BazarrJellyfinKeyFingerprint("bazarr"), apps.SecretFingerprint("jf-api-key"); got != want {
		t.Fatalf("Jellyfin key fingerprint = %q, want %q", got, want)
	}
	if strings.Contains(h.cmData["owned.json"], "jf-api-key") {
		t.Fatal("owned.json carries the Jellyfin key itself")
	}

	writes := h.stack.count()
	second, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(second))
	}
	if got := h.stack.count(); got != writes {
		t.Fatalf("a second run made %d writes", got-writes)
	}
	if step := stepByName(t, second, "bazarr/jellyfin"); !strings.HasPrefix(step.Detail, "unchanged") {
		t.Fatalf("second bazarr/jellyfin = %+v, want unchanged", step)
	}
}

// A server box holds no password for still has no key: Bazarr's row is pending with
// the login's own sentence, and nothing is written.
func TestWiringBazarrJellyfinIsPendingWithoutASession(t *testing.T) {
	h := newHarness(t)
	jf := &jellyfinNoAccount{}
	jfSrv := httptest.NewServer(jf.handler())
	bazarrSrv := httptest.NewServer(h.stack.bazarrHandler("bazarr", "/bazarr", "bazarr-key"))
	t.Cleanup(func() { jfSrv.Close(); bazarrSrv.Close() })

	dir := t.TempDir()
	userPW := filepath.Join(dir, "jellyfin-user-password")
	boxPW := filepath.Join(dir, "jellyfin-box-password")
	for _, p := range []struct{ path, value string }{{userPW, "person-pw"}, {boxPW, "box-pw"}} {
		if err := os.WriteFile(p.path, []byte(p.value), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	bazarrKey := filepath.Join(dir, "bazarr.key")
	if err := os.WriteFile(bazarrKey, []byte("bazarr-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	h.config.Jellyfin = &JellyfinConfig{
		URL: jfSrv.URL, Username: "alice", UserPasswordFile: userPW, BoxPasswordFile: boxPW,
		Libraries: []JellyfinLibrary{{Instance: "sonarr", Name: "TV", CollectionType: "tvshows", Path: h.config.Instances[0].RootFolder}},
	}
	sonarrHost, sonarrPort := mustHostPort(t, h.config.Instances[0].URL)
	h.config.Bazarrs = []BazarrConfig{{
		Name: "bazarr", URL: bazarrSrv.URL, URLBase: "/bazarr", APIKeyFile: bazarrKey,
		Sonarr: &BazarrSide{Host: sonarrHost, Port: sonarrPort, URLBase: "/sonarr", APIKeyFile: h.config.Instances[0].APIKeyFile, Instance: "sonarr"},
	}}
	h.runner.Config = h.config

	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	row := stepByName(t, res, "bazarr/jellyfin")
	if row.Result != stepPending {
		t.Fatalf("bazarr/jellyfin = %+v, want pending", row)
	}
	login := stepByName(t, res, "jellyfin/login")
	if row.Detail != login.Detail {
		t.Fatalf("bazarr/jellyfin detail = %q, want the login's reason", row.Detail)
	}
	if got := h.stack.bazarrValue("bazarr", "jellyfin", "url"); got != "" {
		t.Fatalf("Bazarr was written with jellyfin.url = %v", got)
	}
}

// An unclaimed Plex refuses every token: the Bazarr row is pending with the claim
// sentence, and nothing is written.
func TestWiringBazarrPlexUnclaimedIsPending(t *testing.T) {
	h := newHarness(t)
	plex := &fakePlexForBazarr{claimed: false, accept: "a-token-no-unclaimed-server-knows"}
	plexSrv := httptest.NewServer(plex.handler())
	bazarrSrv := httptest.NewServer(h.stack.bazarrHandler("bazarr", "/bazarr", "bazarr-key"))
	t.Cleanup(func() { plexSrv.Close(); bazarrSrv.Close() })
	tokenFile := filepath.Join(h.dir, "plex-token")
	if err := os.WriteFile(tokenFile, []byte("plex-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	bazarrKey := filepath.Join(h.dir, "bazarr.key")
	if err := os.WriteFile(bazarrKey, []byte("bazarr-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	sonarrHost, sonarrPort := mustHostPort(t, h.config.Instances[0].URL)
	h.config.Plex = &PlexConfig{URL: plexSrv.URL}
	h.config.Bazarrs = []BazarrConfig{{
		Name: "bazarr", URL: bazarrSrv.URL, URLBase: "/bazarr", APIKeyFile: bazarrKey, PlexTokenFile: tokenFile,
		Sonarr: &BazarrSide{Host: sonarrHost, Port: sonarrPort, URLBase: "/sonarr", APIKeyFile: h.config.Instances[0].APIKeyFile, Instance: "sonarr"},
	}}
	h.runner.Config = h.config

	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("an unclaimed server's refusal failed the run: %v\n%s", err, Summary(res))
	}
	row := stepByName(t, res, "bazarr/plex")
	if row.Result != stepPending {
		t.Fatalf("bazarr/plex = %+v, want pending", row)
	}
	const want = "Plex is not claimed yet, so it refuses every server token: claim it at https://plex.tv/claim, then run box apply"
	if row.Detail != want {
		t.Fatalf("bazarr/plex detail = %q, want %q", row.Detail, want)
	}
	if got := h.stack.bazarrValue("bazarr", "plex", "ip"); got != "127.0.0.1" {
		t.Fatalf("Bazarr was written with plex.ip = %v", got)
	}
}

// A claimed server with a token Plex accepts sets Bazarr's connection, and the
// sections over the Arrs' root folders are named. A folder with no section is left
// unset and the row says so.
func TestWiringBazarrPlexSetsConnectionAndSections(t *testing.T) {
	h := newHarness(t)
	plex := &fakePlexForBazarr{
		claimed: true, accept: "plex-token",
		sections: []apps.Section{
			{Key: "1", Title: "TV Shows", Type: "show", Locations: []string{h.config.Instances[0].RootFolder}},
			{Key: "2", Title: "Movies", Type: "movie", Locations: []string{h.config.Instances[1].RootFolder}},
		},
	}
	plexSrv := httptest.NewServer(plex.handler())
	bazarrSrv := httptest.NewServer(h.stack.bazarrHandler("bazarr", "/bazarr", "bazarr-key"))
	t.Cleanup(func() { plexSrv.Close(); bazarrSrv.Close() })
	tokenFile := filepath.Join(h.dir, "plex-token")
	if err := os.WriteFile(tokenFile, []byte("plex-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	bazarrKey := filepath.Join(h.dir, "bazarr.key")
	if err := os.WriteFile(bazarrKey, []byte("bazarr-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	sonarrHost, sonarrPort := mustHostPort(t, h.config.Instances[0].URL)
	radarrHost, radarrPort := mustHostPort(t, h.config.Instances[1].URL)
	h.config.Plex = &PlexConfig{URL: plexSrv.URL}
	h.config.Bazarrs = []BazarrConfig{{
		Name: "bazarr", URL: bazarrSrv.URL, URLBase: "/bazarr", APIKeyFile: bazarrKey, PlexTokenFile: tokenFile,
		Sonarr: &BazarrSide{Host: sonarrHost, Port: sonarrPort, URLBase: "/sonarr", APIKeyFile: h.config.Instances[0].APIKeyFile, Instance: "sonarr"},
		Radarr: &BazarrSide{Host: radarrHost, Port: radarrPort, URLBase: "/radarr", APIKeyFile: h.config.Instances[1].APIKeyFile, Instance: "radarr"},
	}}
	h.runner.Config = h.config

	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	row := stepByName(t, res, "bazarr/plex")
	if row.Result != "ok" || !strings.HasPrefix(row.Detail, "updated (libraries: ") {
		t.Fatalf("bazarr/plex = %+v, want updated with the libraries named", row)
	}
	for _, want := range []string{"TV Shows", "Movies"} {
		if !strings.Contains(row.Detail, want) {
			t.Errorf("bazarr/plex detail = %q, want it to name %q", row.Detail, want)
		}
	}
	if got := h.stack.bazarrValue("bazarr", "plex", "apikey"); got != "plex-token" {
		t.Fatalf("plex.apikey = %v, want the release Secret's token", got)
	}
	if got := h.stack.bazarrValue("bazarr", "plex", "movie_library"); !SameValueForTest(got, []any{"Movies"}) {
		t.Fatalf("movie_library = %v", got)
	}
	if got := h.stack.bazarrValue("bazarr", "plex", "series_library"); !SameValueForTest(got, []any{"TV Shows"}) {
		t.Fatalf("series_library = %v", got)
	}

	writes := h.stack.count()
	second, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(second))
	}
	if got := h.stack.count(); got != writes {
		t.Fatalf("a second run made %d writes", got-writes)
	}

	// A section that does not hold the Arr's folder is not named: the row says the
	// libraries were left unset.
	plex.mu.Lock()
	plex.sections = plex.sections[1:]
	plex.mu.Unlock()
	// The fake keeps the token accepted, so the section read succeeds.
	third, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("third run: %v\n%s", err, Summary(third))
	}
	row = stepByName(t, third, "bazarr/plex")
	if !strings.Contains(row.Detail, "left unset") {
		t.Fatalf("bazarr/plex detail = %q, want it to say the libraries were left unset", row.Detail)
	}
}

// sameValue is apps.SameValue for the test file: it compares a decoded list with the
// []any literals here.
func SameValueForTest(a, b any) bool {
	ab, _ := json.Marshal(a)
	bb, _ := json.Marshal(b)
	return string(ab) == string(bb)
}

// A rehearsal cannot claim Plex, so the Bazarr row names the real run and never the
// claim URL, and nothing is written with a token the server refuses.
func TestWiringBazarrPlexRehearsalNamesTheRealRun(t *testing.T) {
	h := newHarness(t)
	plex := &fakePlexForBazarr{claimed: false, accept: "a-token-no-unclaimed-server-knows"}
	plexSrv := httptest.NewServer(plex.handler())
	bazarrSrv := httptest.NewServer(h.stack.bazarrHandler("bazarr", "/bazarr", "bazarr-key"))
	t.Cleanup(func() { plexSrv.Close(); bazarrSrv.Close() })
	tokenFile := filepath.Join(h.dir, "plex-token")
	if err := os.WriteFile(tokenFile, []byte("plex-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	bazarrKey := filepath.Join(h.dir, "bazarr.key")
	if err := os.WriteFile(bazarrKey, []byte("bazarr-key"), 0o600); err != nil {
		t.Fatal(err)
	}
	sonarrHost, sonarrPort := mustHostPort(t, h.config.Instances[0].URL)
	h.config.Rehearsal = true
	h.config.Plex = &PlexConfig{URL: plexSrv.URL}
	h.config.Bazarrs = []BazarrConfig{{
		Name: "bazarr", URL: bazarrSrv.URL, URLBase: "/bazarr", APIKeyFile: bazarrKey, PlexTokenFile: tokenFile,
		Sonarr: &BazarrSide{Host: sonarrHost, Port: sonarrPort, URLBase: "/sonarr", APIKeyFile: h.config.Instances[0].APIKeyFile, Instance: "sonarr"},
	}}
	h.runner.Config = h.config

	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("an unclaimed server's refusal failed the run: %v\n%s", err, Summary(res))
	}
	row := stepByName(t, res, "bazarr/plex")
	if row.Result != stepPending {
		t.Fatalf("bazarr/plex = %+v, want pending", row)
	}
	assertRehearsalDetail(t, "bazarr/plex", row.Detail)
	if got := h.stack.bazarrValue("bazarr", "plex", "ip"); got != "127.0.0.1" {
		t.Fatalf("Bazarr was written with plex.ip = %v", got)
	}
}
