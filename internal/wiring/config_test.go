package wiring

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The wiring config is the chart's render, naming only the objects the Job
// reconciles. The decode is strict, so a key the Job does not act on is a loud
// failure rather than one quietly ignored.
func TestConfigRefusesAKeyItDoesNotReconcile(t *testing.T) {
	for _, app := range []string{"exampleapp"} {
		t.Run(app, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wiring.json")
			cfg := `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,` +
				`"instances":[],` +
				`"qbittorrent":{"url":"http://qbittorrent:8080"},` +
				`"` + app + `":{"url":"http://` + app + `:1234"}}`
			if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err == nil {
				t.Fatalf("a config naming %q loaded: the Job would ignore a key the chart meant it to act on", app)
			} else if !strings.Contains(err.Error(), `unknown field "`+app+`"`) {
				t.Fatalf("error = %v, want an unknown-field refusal naming %q", err, app)
			}
		})
	}
}

// qui and autobrr own their user tables, so the Job signs in and registers their
// connections; a render that leaves a field out names the app.
func TestConfigAcceptsQuiAndAutobrr(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wiring.json")
	cfg := `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,` +
		`"instances":[],` +
		`"qbittorrent":{"url":"http://qbittorrent:8080"},` +
		`"qui":{"url":"http://qui:7476","urlBase":"/qui","username":"s5n","passwordFile":"/etc/s5n/keys/qui-password"},` +
		`"autobrr":{"url":"http://autobrr:7474","urlBase":"/autobrr","username":"s5n","passwordFile":"/etc/s5n/keys/autobrr-password"}}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatalf("a render with both apps was refused: %v", err)
	}
	if c.Qui == nil || c.Autobrr == nil {
		t.Fatalf("qui = %+v, autobrr = %+v", c.Qui, c.Autobrr)
	}

	// One app's password file missing names the app and the field.
	broken := strings.Replace(cfg, `"passwordFile":"/etc/s5n/keys/qui-password"`, `"passwordFile":""`, 1)
	if err := os.WriteFile(path, []byte(broken), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("a qui block with no password file loaded")
	} else if !strings.Contains(err.Error(), "qui: passwordFile is empty") {
		t.Fatalf("error = %v, want it to name qui's passwordFile", err)
	}
}

// The qBittorrent block carries a URL and nothing else: the Job has no password to
// read, and an unknown key is refused by name.
func TestConfigRefusesAQbitCredential(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wiring.json")
	cfg := `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,"instances":[],` +
		`"qbittorrent":{"url":"http://qbittorrent:8080","passwordFile":"/etc/s5n/keys/qbittorrent-password"}}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("a qBittorrent block with a password file loaded")
	} else if !strings.Contains(err.Error(), `unknown field "passwordFile"`) {
		t.Fatalf("error = %v, want an unknown-field refusal naming passwordFile", err)
	}
}

// A release with no wired app is valid: a seedbox can be installed with apps off,
// and the Job then has nothing per-app to do.
func TestConfigAcceptsAReleaseWithNoWiredApp(t *testing.T) {
	for name, cfg := range map[string]string{
		// The box `box migrate apply` adopts into, with its apps still off.
		"prowlarr only": `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,"instances":[],` +
			`"prowlarr":{"url":"http://prowlarr:9696","urlBase":"/prowlarr","selfUrl":"http://prowlarr:9696/prowlarr",` +
			`"apiKeyFile":"/etc/s5n/keys/prowlarr-apikey","savePath":"/data/downloads"}}`,
		// Every app off: the receipt is all the Job has to publish.
		"nothing at all": `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,"instances":[]}`,
	} {
		t.Run(name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "wiring.json")
			if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
				t.Fatal(err)
			}
			if _, err := Load(path); err != nil {
				t.Fatalf("a release with no wired app was refused: %v", err)
			}
		})
	}
}

// Maintainerr's Plex connection is a row in its own settings, and its BASE_PATH
// covers every route -- API and health alike.
func TestConfigAcceptsMaintainerr(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wiring.json")
	cfg := `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,` +
		`"instances":[],` +
		`"plex":{"url":"http://plex:32400"},` +
		`"maintainerr":{"url":"http://maintainerr:6246","urlBase":"/maintainerr","plexTokenFile":"/etc/s5n/keys/plex-token"}}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatalf("a render with maintainerr was refused: %v", err)
	}
	if c.Maintainerr == nil || c.Maintainerr.URLBase != "/maintainerr" {
		t.Fatalf("maintainerr = %+v", c.Maintainerr)
	}

	// With neither media server there is nothing for it to act on.
	cfg = `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,` +
		`"instances":[],` +
		`"maintainerr":{"url":"http://maintainerr:6246","urlBase":"/maintainerr"}}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Load(path); err == nil {
		t.Fatal("maintainerr without plex was accepted")
	}
}

// Maintainerr acts on one media server, so a Jellyfin box is a box it can run on: its
// server is set up in its own UI, which the Job skips rather than waiting on.
func TestConfigAcceptsMaintainerrOnAJellyfinBox(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wiring.json")
	cfg := `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,` +
		`"instances":[],` +
		`"jellyfin":{"url":"http://jellyfin:8096","username":"alice",` +
		`"userPasswordFile":"/etc/s5n/keys/jellyfin-user-password",` +
		`"boxPasswordFile":"/etc/s5n/keys/jellyfin-box-password","libraries":[]},` +
		`"routes":{"jellyfin":true},` +
		`"maintainerr":{"url":"http://maintainerr:6246","urlBase":"/maintainerr"}}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := Load(path)
	if err != nil {
		t.Fatalf("maintainerr on a Jellyfin box was refused: %v", err)
	}
	if c.Maintainerr == nil || c.Jellyfin == nil {
		t.Fatalf("config = %+v, want both apps", c)
	}

	// With neither media server there is nothing for it to act on.
	cfg = `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,` +
		`"instances":[],` +
		`"maintainerr":{"url":"http://maintainerr:6246","urlBase":"/maintainerr"}}`
	if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = Load(path)
	if err == nil || !strings.Contains(err.Error(), "neither plex nor jellyfin") {
		t.Fatalf("error = %v, want a refusal naming both media servers", err)
	}
}

// A rehearsal box has no internet, so the chart says so in the render: the Job then
// waits for the real run instead of naming a claim URL that box cannot reach.
func TestConfigReadsTheRehearsalFlag(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wiring.json")
	write := func(extra string) {
		t.Helper()
		cfg := `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,"instances":[]` + extra + `}`
		if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write(`, "rehearsal": true`)
	c, err := Load(path)
	if err != nil {
		t.Fatalf("a rehearsal render was refused: %v", err)
	}
	if !c.Rehearsal {
		t.Fatal("rehearsal = false, want the chart's true")
	}

	write("")
	c, err = Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if c.Rehearsal {
		t.Fatal("a render with no rehearsal key read as a rehearsal")
	}
}

// The chart renders each running routed app's route state, and the Job reads it
// strictly: an app whose route is off gives the Job no public address to hand out
// (#226), and a config missing the state is refused, never treated as published.
func TestConfigReadsTheChartsRouteState(t *testing.T) {
	path := filepath.Join(t.TempDir(), "wiring.json")
	write := func(extra string) (*Config, error) {
		t.Helper()
		cfg := `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,"instances":[]` + extra + `}`
		if err := os.WriteFile(path, []byte(cfg), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	seerr := `, "seerrs": [{"name":"seerr","url":"http://seerr:5055","publicUrl":"https://seerr.example.test",` +
		`"settingsFile":"/config/seerr/settings.json","mediaServer":"plex"}]`

	c, err := write(seerr + `, "routes": {"seerr": false}`)
	if err != nil {
		t.Fatalf("a current render was refused: %v", err)
	}
	if c.published(appSeerr) {
		t.Fatal("apps.seerr.route is off in the render and the Job read it as published")
	}
	c, err = write(seerr + `, "routes": {"seerr": true}`)
	if err != nil {
		t.Fatalf("a current render was refused: %v", err)
	}
	if !c.published(appSeerr) {
		t.Fatal("apps.seerr.route is on in the render and the Job read it as unpublished")
	}

	if _, err := write(seerr); err == nil {
		t.Fatal("a config with no routes key loaded: the Job would treat the app as published")
	} else if !strings.Contains(err.Error(), "routes") {
		t.Fatalf("error = %v, want it to name routes", err)
	}
	if _, err := write(seerr + `, "routes": {}`); err == nil {
		t.Fatal("a routes map missing the running app's entry loaded")
	} else if !strings.Contains(err.Error(), "seerr") {
		t.Fatalf("error = %v, want it to name seerr", err)
	}
	if _, err := write(`, "routes": {"seerr": true}`); err == nil {
		t.Fatal("a routes map naming an app the config does not run loaded")
	}
}

// The current chart renders downloadCategory on every instance, the library's own
// instance key and a Seerr's mediaServer. A config missing one is not that shape.
func TestConfigRequiresTheCurrentWiringFields(t *testing.T) {
	write := func(body string) (*Config, error) {
		t.Helper()
		path := filepath.Join(t.TempDir(), "wiring.json")
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
		return Load(path)
	}
	base := `{"namespace":"seedbox","configMap":"s5n-wiring","timeoutSeconds":300,"instances":[],`

	t.Run("instance without downloadCategory", func(t *testing.T) {
		_, err := write(base + `"instances":[{"name":"sonarr","kind":"sonarr","url":"http://sonarr:8989",` +
			`"urlBase":"/sonarr","apiKeyFile":"/k","category":"tv","savePath":"/data/downloads/tv",` +
			`"rootFolder":"/data/media/tv"}]}`)
		if err == nil {
			t.Fatal("an instance with no downloadCategory loaded and was backfilled from category")
		}
		if !strings.Contains(err.Error(), "downloadCategory") {
			t.Fatalf("error = %v, want it to name downloadCategory", err)
		}
	})

	t.Run("jellyfin library without instance", func(t *testing.T) {
		_, err := write(base + `"jellyfin":{"url":"http://jellyfin:8096","username":"alice",` +
			`"userPasswordFile":"/u","boxPasswordFile":"/b","libraries":[{"name":"TV",` +
			`"collectionType":"tvshows","path":"/data/media/tv"}]},` +
			`"routes":{"jellyfin":true}}`)
		if err == nil {
			t.Fatal("a Jellyfin library with no instance key loaded and was keyed by its name")
		}
		if !strings.Contains(err.Error(), "instance") {
			t.Fatalf("error = %v, want it to name instance", err)
		}
	})
}
