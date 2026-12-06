package main

// nzbhydra2config_test.go drives the NZBHydra2 init container: the chart owns
// the port, URL base, login type and update check in nzbhydra.yml, and nothing
// else in the file.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const nzbhydra2Config = `---
auth:
    authType: "FORM"
indexers:
    -   apiKey: "{OBF}2sBpQBXulFmc8c4kQTLQHw=="
        name: "Mock1"
main:
    apiKey: "{OBF}jno6/ulYBgtDfo1UTtw/fQ=="
    port: 8081
    updateCheckEnabled: true
    urlBase: "/old"
`

func TestNzbhydra2ConfigOwnsTheChartsKeysAndNothingElse(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "nzbhydra.yml")
	if err := os.WriteFile(conf, []byte(nzbhydra2Config), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--conf", conf, "--port", "5076", "--base-path", "/nzbhydra2"}
	if err := runNzbhydra2Config(args); err != nil {
		t.Fatalf("runNzbhydra2Config: %v", err)
	}
	out, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		`    urlBase: "/nzbhydra2"`,
		`    port: 5076`,
		`    updateCheckEnabled: false`,
		`    authType: "NONE"`,
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("%s is not in the file:\n%s", want, out)
		}
	}
	for _, keep := range []string{
		`    apiKey: "{OBF}jno6/ulYBgtDfo1UTtw/fQ=="`,
		`    -   apiKey: "{OBF}2sBpQBXulFmc8c4kQTLQHw=="`,
		`        name: "Mock1"`,
	} {
		if !strings.Contains(string(out), keep) {
			t.Errorf("the command changed an operator's key: %q is gone\n%s", keep, out)
		}
	}
	// A second run is what every restart does: it must not touch the file.
	info, err := os.Stat(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := runNzbhydra2Config(args); err != nil {
		t.Fatalf("second run: %v", err)
	}
	again, err := os.Stat(conf)
	if err != nil {
		t.Fatal(err)
	}
	if !again.ModTime().Equal(info.ModTime()) {
		t.Error("a second run rewrote the file although it already held the chart's settings")
	}
}

func TestNzbhydra2ConfigNeedsTheFileTheImageWrites(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "nzbhydra.yml")
	if err := runNzbhydra2Config([]string{"--conf", conf, "--port", "5076", "--base-path", "/nzbhydra2"}); err == nil {
		t.Fatal("the command invented a file: it cannot write the app's whole config")
	}
}

func TestNzbhydra2ConfigNeedsAPort(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "nzbhydra.yml")
	if err := runNzbhydra2Config([]string{"--conf", conf}); err == nil {
		t.Fatal("the command ran without a port")
	}
}
