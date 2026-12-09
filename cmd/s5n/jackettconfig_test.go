package main

// jackettconfig_test.go drives the Jackett init container: the chart owns the port,
// the URL base, the listen bind, the update switch and the empty dashboard password,
// so a pod start writes them over whatever the claim held (a migrated source's file
// included), leaves the app's API key and indexers alone, and a second start writes
// nothing.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The file the app leaves behind: the keys the operator owns, among the chart's.
const jackettConfig = `{
  "Port": 9117,
  "AllowExternal": false,
  "APIKey": "0123456789abcdef0123456789abcdef",
  "AdminPassword": "5c0f0a1e2b",
  "InstanceId": "3b1e8f4a2c",
  "BlackholeDir": "/home/seedbox/blackhole",
  "UpdateDisabled": false,
  "BasePathOverride": null,
  "BaseUrlOverride": null,
  "CacheEnabled": true,
  "CacheTtl": 2100
}
`

func TestJackettConfigOwnsTheChartsKeysAndNothingElse(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "Jackett", "ServerConfig.json")
	if err := os.MkdirAll(filepath.Dir(conf), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, []byte(jackettConfig), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--conf", conf, "--port", "9117", "--base-path", "/jackett"}
	if err := runJackettConfig(args); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`"Port": 9117`,
		`"BasePathOverride": "/jackett"`,
		`"BaseUrlOverride": ""`,
		`"AllowExternal": true`,
		`"UpdateDisabled": true`,
		`"AdminPassword": ""`,
		`"BlackholeDir": "/data/downloads/blackhole"`,
	} {
		if !strings.Contains(string(first), want) {
			t.Errorf("the file does not hold %q:\n%s", want, first)
		}
	}
	for _, keep := range []string{`"APIKey": "0123456789abcdef0123456789abcdef"`, `"InstanceId": "3b1e8f4a2c"`} {
		if !strings.Contains(string(first), keep) {
			t.Errorf("the app's own %s did not survive the chart's write:\n%s", keep, first)
		}
	}

	// A second start over its own file writes nothing.
	before, err := os.Stat(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := runJackettConfig(args); err != nil {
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

func TestJackettConfigMakesTheFileOnAFreshClaim(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "Jackett", "ServerConfig.json")
	if err := runJackettConfig([]string{"--conf", conf, "--port", "9117", "--base-path", "/jackett"}); err != nil {
		t.Fatal(err)
	}
	out, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), `"BasePathOverride": "/jackett"`) {
		t.Errorf("a fresh file holds no base path:\n%s", out)
	}
}

func TestJackettConfigNeedsAPort(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "ServerConfig.json")
	if err := runJackettConfig([]string{"--conf", conf}); err == nil {
		t.Fatal("a run with no port was accepted: the Service and the app would disagree")
	}
}
