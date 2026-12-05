package main

// netronomeconfig_test.go drives the Netronome init container: the chart owns the
// app's config.toml, so a pod start writes it over whatever the claim held (a
// migrated source's file included), and a second start leaves it alone.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNetronomeConfigOwnsTheFile(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "config.toml")
	if err := os.WriteFile(conf, []byte("[server]\nport = 7000\nbase_url = \"/\"\nwhitelist = []\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{"--conf", conf, "--port", "7575", "--base-url", "/netronome", "--database", "/config/netronome.db"}
	if err := runNetronomeConfig(args); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"port = 7575", `base_url = "/netronome"`, `path = "/config/netronome.db"`, "0.0.0.0/0"} {
		if !strings.Contains(string(first), want) {
			t.Errorf("the file does not hold %q:\n%s", want, first)
		}
	}
	if strings.Contains(string(first), "port = 7000") {
		t.Errorf("the claim's own settings survived the chart's write:\n%s", first)
	}

	// A second start over its own file writes nothing.
	before, err := os.Stat(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := runNetronomeConfig(args); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(conf)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Errorf("a second start rewrote the file:\n%s", second)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("a second start touched the file, and the app restarts on a changed config")
	}
}
