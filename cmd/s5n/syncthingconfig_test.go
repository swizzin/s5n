package main

// syncthingconfig_test.go drives the Syncthing init container: the chart's listen
// addresses and GUI address reach config.xml before the app reads it, the directory a new
// folder starts in exists, and a restart over a box that already has both changes nothing.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestSyncthingConfigWritesTheSettingsAndMakesTheFolder(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "syncthing", "config.xml")
	folder := filepath.Join(dir, "data", "sync")
	args := []string{"--conf", conf, "--gui-port", "8384", "--sync-port", "32437", "--folder", folder}

	if err := runSyncthingConfig(args); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"<listenAddress>tcp://:32437</listenAddress>",
		"<listenAddress>quic://:32437</listenAddress>",
		"<address>0.0.0.0:8384</address>",
		`path="` + folder + `"`,
	} {
		if !strings.Contains(string(data), want) {
			t.Fatalf("the config has no %s:\n%s", want, data)
		}
	}
	if info, err := os.Stat(folder); err != nil || !info.IsDir() {
		t.Fatalf("the folder a new one starts in was not made: %v", err)
	}

	// A restart: the file is the same bytes, so no save reaches the app's own config.
	if err := runSyncthingConfig(args); err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(data) {
		t.Fatalf("a second run rewrote the config:\n%s\nwant\n%s", again, data)
	}
}

// The app's own config is not this step's to empty: a config.xml an earlier run of
// Syncthing wrote keeps its device identity and its own options.
func TestSyncthingConfigKeepsWhatTheAppWrote(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "config.xml")
	existing := `<configuration version="52">
    <device id="AAAAAAA-BBBBBBB-CCCCCCC-DDDDDDD-EEEEEEE-FFFFFFF-GGGGGGG-HHHHHHH" name="box"></device>
    <gui enabled="false"><address>127.0.0.1:8384</address></gui>
    <options><listenAddress>default</listenAddress></options>
</configuration>
`
	if err := os.WriteFile(conf, []byte(existing), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runSyncthingConfig([]string{"--conf", conf, "--gui-port", "8384", "--sync-port", "32437", "--folder", filepath.Join(dir, "data", "sync")}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `id="AAAAAAA-BBBBBBB-CCCCCCC-DDDDDDD-EEEEEEE-FFFFFFF-GGGGGGG-HHHHHHH"`) {
		t.Fatalf("the device identity was dropped:\n%s", data)
	}
	if !strings.Contains(string(data), "<gui enabled=\"true\">") {
		t.Fatalf("the GUI is still disabled:\n%s", data)
	}
}

// The sync port is the node port, and a run that names none stops rather than writing a
// config the Service cannot reach.
func TestSyncthingConfigNeedsTheSyncPort(t *testing.T) {
	dir := t.TempDir()
	err := runSyncthingConfig([]string{"--conf", filepath.Join(dir, "config.xml"), "--gui-port", "8384"})
	if err == nil {
		t.Fatal("a run with no sync port wrote a config")
	}
	if _, statErr := os.Stat(filepath.Join(dir, "config.xml")); !os.IsNotExist(statErr) {
		t.Fatal("a refused run wrote the config anyway")
	}
}
