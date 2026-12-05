package main

// transmission_config_test.go drives Transmission's init container: the chart passes
// the route's prefix, the granted peer port and the data paths, and the app must read
// them from the file its own settings live in.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

func TestTransmissionConfigSealsTheChartsSettings(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "settings.json")
	existing, err := os.ReadFile(filepath.Join("..", "..", "internal", "trconf", "testdata", "settings.json"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(conf, existing, 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{"--conf", conf, "--port", "9091", "--rpc-url", "/transmission/", "--peer-port", "30000", "--download-dir", "/data/downloads"}
	if err := runTransmissionConfig(args); err != nil {
		t.Fatalf("run: %v", err)
	}
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(data, &got); err != nil {
		t.Fatalf("%s is not JSON: %v", conf, err)
	}
	for key, want := range map[string]any{
		"rpc-url":                     "/transmission/",
		"rpc-port":                    float64(9091),
		"rpc-authentication-required": false,
		"rpc-whitelist-enabled":       false,
		"rpc-host-whitelist-enabled":  false,
		"peer-port":                   float64(30000),
		"peer-port-random-on-start":   false,
		"download-dir":                "/data/downloads",
	} {
		if got[key] != want {
			t.Errorf("%s = %#v, want %#v", key, got[key], want)
		}
	}
	if got["rpc-password"] == "" {
		t.Error("the run dropped the password a person or a source had")
	}

	// A second run writes nothing.
	if err := runTransmissionConfig(args); err != nil {
		t.Fatalf("second run: %v", err)
	}
	again, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(data) {
		t.Fatalf("a second run rewrote the file:\n%s", again)
	}
}

// No peer port is no setting the chart can make: a box's peers must be told a number
// the grant holds, so the run refuses before it touches the file.
func TestTransmissionConfigRequiresThePeerPort(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "settings.json")
	existing := []byte(`{"peer-port": 51413}`)
	if err := os.WriteFile(conf, existing, 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runTransmissionConfig([]string{"--conf", conf}); err == nil {
		t.Fatal("a run with no peer port was accepted")
	}
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != string(existing) {
		t.Fatalf("a refused run changed the file to %s", data)
	}
}
