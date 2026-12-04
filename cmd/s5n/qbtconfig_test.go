package main

// qbtconfig_test.go drives the qBittorrent init container: the chart passes a variant's
// tuning here, and it must reach the file only where the file has none of its own.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/qbtconf"
)

func TestQbtConfigSeedsTheDiskQueueSizeOnlyWhereTheFileHasNone(t *testing.T) {
	dir := t.TempDir()
	password := filepath.Join(dir, "password")
	if err := os.WriteFile(password, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "qBittorrent.conf")
	args := func(size string) []string {
		return []string{"--conf", conf, "--password-file", password, "--disk-queue-size", size}
	}

	// A fresh box on a 10 Gbit libtorrent 2.1 build: the credential and the queue the
	// variant was measured with.
	if err := runQbtConfig(args("536870912")); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	doc := qbtconf.Parse(data)
	if v, ok := doc.Get("BitTorrent", `Session\DiskQueueSize`); !ok || v != "536870912" {
		t.Fatalf("[BitTorrent] Session\\DiskQueueSize = %q (present %v), want 536870912:\n%s", v, ok, data)
	}

	// Any other variant passes no size, and the value the file holds stays as it is.
	if err := runQbtConfig(args("0")); err != nil {
		t.Fatal(err)
	}
	again, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(data) {
		t.Fatalf("a run with no seed rewrote the file:\n%s", again)
	}
	if strings.Count(string(again), `Session\DiskQueueSize`) != 1 {
		t.Fatalf("the file holds more than one disk queue size:\n%s", again)
	}
}

// The preset is seeded once, and a later preset leaves the file alone: the key the first
// one left at its stock default must not fill in from the second.
func TestQbtConfigSeedsAPresetOnce(t *testing.T) {
	dir := t.TempDir()
	password := filepath.Join(dir, "password")
	if err := os.WriteFile(password, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "qBittorrent.conf")
	run := func(preset string) {
		t.Helper()
		if err := runQbtConfig([]string{"--conf", conf, "--password-file", password, "--preset", preset}); err != nil {
			t.Fatal(err)
		}
	}

	run("1g")
	first, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	doc := qbtconf.Parse(first)
	if v, ok := doc.Get("s5n", "Preset"); !ok || v != "1g" {
		t.Fatalf("[s5n] Preset = %q (present %v), want 1g:\n%s", v, ok, first)
	}
	if v, ok := doc.Get("BitTorrent", `Session\FilePoolSize`); !ok || v != "5000" {
		t.Fatalf("Session\\FilePoolSize = %q (present %v), want the 1g value 5000:\n%s", v, ok, first)
	}

	run("10g+")
	again, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	if string(again) != string(first) {
		t.Fatalf("a second preset rewrote a seeded file:\n%s", again)
	}
}

// The chart names the build's libtorrent line, and 10g+ queues less on 1.2.
func TestQbtConfigSeedsTheDiskQueueOfItsLibtorrentLine(t *testing.T) {
	for line, want := range map[string]string{"": "536870912", "2.1": "536870912", "1.2": "134217728"} {
		dir := t.TempDir()
		password := filepath.Join(dir, "password")
		if err := os.WriteFile(password, []byte("s3cret\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		conf := filepath.Join(dir, "qBittorrent.conf")
		args := []string{"--conf", conf, "--password-file", password, "--preset", "10g+", "--libtorrent", line}
		if err := runQbtConfig(args); err != nil {
			t.Fatal(err)
		}
		data, err := os.ReadFile(conf)
		if err != nil {
			t.Fatal(err)
		}
		if v, _ := qbtconf.Parse(data).Get("BitTorrent", `Session\DiskQueueSize`); v != want {
			t.Errorf("libtorrent %q: DiskQueueSize = %q, want %q", line, v, want)
		}
	}
}

// No --preset writes no tuning: today's credential and disk queue seed, and no marker.
func TestQbtConfigWithNoPresetWritesNoTuning(t *testing.T) {
	dir := t.TempDir()
	password := filepath.Join(dir, "password")
	if err := os.WriteFile(password, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "qBittorrent.conf")
	if err := runQbtConfig([]string{"--conf", conf, "--password-file", password, "--disk-queue-size", "536870912"}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	doc := qbtconf.Parse(data)
	if _, ok := doc.Get("s5n", "Preset"); ok {
		t.Fatalf("a run with no preset wrote the marker:\n%s", data)
	}
	for _, key := range []string{`Session\SendBufferWatermark`, `Session\FilePoolSize`, `Session\BTProtocol`} {
		if _, ok := doc.Get("BitTorrent", key); ok {
			t.Errorf("a run with no preset wrote %s:\n%s", key, data)
		}
	}
	if v, ok := doc.Get("BitTorrent", `Session\DiskQueueSize`); !ok || v != "536870912" {
		t.Fatalf("Session\\DiskQueueSize = %q (present %v), want 536870912:\n%s", v, ok, data)
	}
}

// A bad name is refused before the file is written, and the refusal names the three.
func TestQbtConfigRefusesAnUnknownPreset(t *testing.T) {
	dir := t.TempDir()
	password := filepath.Join(dir, "password")
	if err := os.WriteFile(password, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "qBittorrent.conf")
	err := runQbtConfig([]string{"--conf", conf, "--password-file", password, "--preset", "20g"})
	if err == nil {
		t.Fatal("an unknown preset was accepted")
	}
	for _, name := range qbtconf.Presets() {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal names %q but not %q: %v", err, name, err)
		}
	}
	if _, statErr := os.Stat(conf); !os.IsNotExist(statErr) {
		t.Fatalf("a refused run wrote %s (stat: %v)", conf, statErr)
	}
}

// box configure offers the schema's list, and the init container takes the same names: one
// table, or an answer box writes is refused by the container.
func TestTheChartPresetEnumIsTheTable(t *testing.T) {
	raw, err := os.ReadFile("../../charts/s5n/values.schema.json")
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties struct {
			Apps struct {
				Properties map[string]struct {
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"properties"`
			} `json:"apps"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("values.schema.json: %v", err)
	}
	app, ok := schema.Properties.Apps.Properties["qbittorrent"]
	if !ok {
		t.Fatal("values.schema.json has no apps.qbittorrent")
	}
	var preset struct {
		Type        string   `json:"type"`
		Enum        []string `json:"enum"`
		Default     string   `json:"default"`
		Description string   `json:"description"`
	}
	if err := json.Unmarshal(app.Properties["preset"], &preset); err != nil {
		t.Fatalf("apps.qbittorrent.preset: %v", err)
	}
	if preset.Type != "string" {
		t.Fatalf("preset is %q, want a string", preset.Type)
	}
	want := append([]string{""}, qbtconf.Presets()...)
	if strings.Join(preset.Enum, ",") != strings.Join(want, ",") {
		t.Fatalf("the schema lists %v, the code %v (the lists must match exactly)", preset.Enum, want)
	}
	if preset.Default != "" {
		t.Fatalf("the schema default is %q, want empty (seed nothing)", preset.Default)
	}
	if preset.Description == "" {
		t.Fatal("the schema has no description for the preset")
	}
}

// The chart renders the list box derived into the init container's environment:
// the value is comma-separated CIDRs, and the file must carry exactly that.
func TestQbtConfigTakesTheLoginSkipListFromTheEnvironment(t *testing.T) {
	dir := t.TempDir()
	password := filepath.Join(dir, "password")
	if err := os.WriteFile(password, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "qBittorrent.conf")
	t.Setenv("S5N_QBT_AUTH_BYPASS", " 10.244.0.0/24,fd00:10:244::/64 ,")
	if err := runQbtConfig([]string{"--conf", conf, "--password-file", password}); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	want := "10.244.0.0/24, fd00:10:244::/64"
	if v, ok := qbtconf.Parse(data).Get("WebUI", "AuthSubnetWhitelist"); !ok || v != want {
		t.Fatalf("AuthSubnetWhitelist = %q (present %v), want %q:\n%s", v, ok, want, data)
	}
}

// A malformed entry is refused before the file is written: qBittorrent would
// otherwise run with a list that trusts nothing the chart meant to trust.
func TestQbtConfigRefusesAMalformedLoginSkipList(t *testing.T) {
	dir := t.TempDir()
	password := filepath.Join(dir, "password")
	if err := os.WriteFile(password, []byte("s3cret\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	conf := filepath.Join(dir, "qBittorrent.conf")
	t.Setenv("S5N_QBT_AUTH_BYPASS", "10.244.0.0")
	if err := runQbtConfig([]string{"--conf", conf, "--password-file", password}); err == nil {
		t.Fatal("a malformed login-skip list was accepted")
	}
	if _, err := os.Stat(conf); !os.IsNotExist(err) {
		t.Fatalf("a refused run wrote %s (stat: %v)", conf, err)
	}
}
