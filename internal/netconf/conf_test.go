package netconf

import (
	"strings"
	"testing"
)

// TestWritesTheChartsConfiguration: the file the app reads is the chart's, in the
// spelling its own config file documents (the [auth] note about a whitelist for a
// reverse proxy is internal/config/config.go:726-732 at v0.17.0).
func TestWritesTheChartsConfiguration(t *testing.T) {
	out, changed := Write(nil, Config{Port: 7575, BaseURL: "/netronome", Database: "/config/netronome.db"})
	if !changed {
		t.Fatal("Write left an absent file unchanged")
	}
	for _, want := range []string{
		"check_for_updates = false",
		"type = \"sqlite\"",
		"path = \"/config/netronome.db\"",
		"host = \"0.0.0.0\"",
		"port = 7575",
		"base_url = \"/netronome\"",
		"whitelist = [\"0.0.0.0/0\", \"::/0\"]",
		"trusted_proxies = []",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the file has no %q:\n%s", want, out)
		}
	}
	// A box without its own prefix still serves at the root.
	root, _ := Write(nil, Config{Port: 7575, BaseURL: "", Database: "/config/netronome.db"})
	if !strings.Contains(string(root), "base_url = \"/\"") {
		t.Errorf("an empty prefix is not the root:\n%s", root)
	}
}

// TestASecondStartOverItsOwnFileWritesNothing: the init container runs on every
// pod start, and a rewrite would restart the app for nothing.
func TestASecondStartOverItsOwnFileWritesNothing(t *testing.T) {
	cfg := Config{Port: 7575, BaseURL: "/netronome", Database: "/config/netronome.db"}
	first, _ := Write(nil, cfg)
	out, changed := Write(first, cfg)
	if changed {
		t.Error("a second start over its own file reported a change")
	}
	if string(out) != string(first) {
		t.Errorf("a second start rendered another file:\n%s", out)
	}
}

// TestAnotherPortIsAnotherFile: the chart's port is the one the app listens on.
func TestAnotherPortIsAnotherFile(t *testing.T) {
	first, _ := Write(nil, Config{Port: 7575, BaseURL: "/netronome", Database: "/config/netronome.db"})
	out, changed := Write(first, Config{Port: 8080, BaseURL: "/netronome", Database: "/config/netronome.db"})
	if !changed {
		t.Fatal("a changed port reported no change")
	}
	if !strings.Contains(string(out), "port = 8080") {
		t.Errorf("the file does not hold the chart's port:\n%s", out)
	}
}
