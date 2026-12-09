package main

// deluge_config_test.go drives Deluge's init container: the chart passes the route's
// prefix, the granted peer port, the data paths and two generated credentials, and
// both processes must read them from the files their config lives in.

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func runDeluge(t *testing.T, dir string, extra ...string) {
	t.Helper()
	keys := filepath.Join(dir, "keys")
	if err := os.MkdirAll(keys, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "deluge-web-password"), []byte("web-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "deluge-daemon-password"), []byte("daemon-password\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"--config-dir", filepath.Join(dir, "config"),
		"--base", "/deluge",
		"--port", "8112",
		"--peer-port", "30000",
		"--download-dir", "/data/downloads",
		"--torrentfiles-dir", "/config/torrentfiles",
		"--web-password-file", filepath.Join(keys, "deluge-web-password"),
		"--daemon-password-file", filepath.Join(keys, "deluge-daemon-password"),
	}
	if err := runDelugeConfig(append(args, extra...)); err != nil {
		t.Fatalf("run: %v", err)
	}
}

func TestDelugeConfigSealsBothProcessesSettings(t *testing.T) {
	dir := t.TempDir()
	runDeluge(t, dir)
	conf := filepath.Join(dir, "config")

	if auth, err := os.ReadFile(filepath.Join(conf, "auth")); err != nil {
		t.Fatal(err)
	} else if !strings.Contains(string(auth), "localclient:daemon-password:10") {
		t.Fatalf("auth = %s", auth)
	}
	web := readDelugeJSON(t, filepath.Join(conf, "web.conf"))
	for key, want := range map[string]any{
		"base":           "/deluge",
		"port":           float64(8112),
		"default_daemon": "localclient",
	} {
		if web[key] != want {
			t.Errorf("web.conf %s = %#v, want %#v", key, web[key], want)
		}
	}
	if web["pwd_sha1"] == "" || web["pwd_sha1"] == nil {
		t.Error("web.conf holds no password hash")
	}
	core := readDelugeJSON(t, filepath.Join(conf, "core.conf"))
	if got := core["listen_ports"]; !sameList(got, 30000.0, 30000.0) {
		t.Errorf("core.conf listen_ports = %#v", got)
	}
	if core["download_location"] != "/data/downloads" {
		t.Errorf("core.conf download_location = %#v", core["download_location"])
	}
	if core["allow_remote"] != true {
		t.Errorf("core.conf allow_remote = %#v with the thin client off: autobrr dials the daemon from its pod", core["allow_remote"])
	}

	// A second run changes nothing: the same files, byte for byte.
	before := readAll(t, conf)
	runDeluge(t, dir)
	if after := readAll(t, conf); !sameFiles(before, after) {
		t.Fatalf("a second run rewrote a file:\nbefore %v\nafter %v", before, after)
	}
}

func TestDelugeConfigSeedsAPresetOnlyWhenThereIsNone(t *testing.T) {
	dir := t.TempDir()
	runDeluge(t, dir, "--preset=10g+", "--libtorrent=2.1")
	preset := filepath.Join(dir, "config", "session-settings.json")
	raw, err := os.ReadFile(preset)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["max_queued_disk_bytes"] != float64(512*1024*1024) {
		t.Fatalf("max_queued_disk_bytes = %v", got["max_queued_disk_bytes"])
	}
	if got["piece_extent_affinity"] != true {
		t.Fatalf("piece_extent_affinity = %#v, want true", got["piece_extent_affinity"])
	}

	// A person's later edit wins: a second run leaves the file alone.
	person := []byte(`{"max_queued_disk_bytes": 1}`)
	if err := os.WriteFile(preset, person, 0o600); err != nil {
		t.Fatal(err)
	}
	runDeluge(t, dir, "--preset=10g+", "--libtorrent=2.1")
	if now, err := os.ReadFile(preset); err != nil {
		t.Fatal(err)
	} else if string(now) != string(person) {
		t.Fatalf("a person's preset was overwritten:\n%s", now)
	}
}

func TestDelugeConfigNeedsThePeerPortAndTheCredentials(t *testing.T) {
	dir := t.TempDir()
	conf := filepath.Join(dir, "config")
	if err := runDelugeConfig([]string{"--config-dir", conf}); err == nil {
		t.Fatal("a run with no peer port was accepted")
	}
	if _, err := os.Stat(conf); !os.IsNotExist(err) {
		t.Fatalf("a refused run created %s", conf)
	}
}

func TestDelugeConfigTakesTheLoginSkipListFromTheEnvironment(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("S5N_DELUGE_AUTH_BYPASS", "10.42.0.0/15,10.43.0.2/31")
	runDeluge(t, dir)
	web := readDelugeJSON(t, filepath.Join(dir, "config", "web.conf"))
	if !sameList(web["auth_bypass_subnets"], "10.42.0.0/15", "10.43.0.2/31") {
		t.Fatalf("auth_bypass_subnets = %#v", web["auth_bypass_subnets"])
	}
}

// A plain helm install derives no subnet list, and the web UI then keeps the same private
// ranges qBittorrent's login skip does: one box cannot have two skip lists.
func TestDelugeConfigKeepsThePrivateRangesWithNoList(t *testing.T) {
	dir := t.TempDir()
	runDeluge(t, dir)
	web := readDelugeJSON(t, filepath.Join(dir, "config", "web.conf"))
	if !sameList(web["auth_bypass_subnets"], "10.0.0.0/8", "172.16.0.0/12", "192.168.0.0/16", "100.64.0.0/10", "fc00::/7") {
		t.Fatalf("auth_bypass_subnets = %#v, want the private ranges", web["auth_bypass_subnets"])
	}
}

// The thin client is a second listening port and an account: the account arrives from
// flags, and a run that turns the switch off takes the account away with it.
func TestDelugeConfigOpensTheDaemonForTheThinClient(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.MkdirAll(keys, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "thin"), []byte("thin-password"), 0o600); err != nil {
		t.Fatal(err)
	}
	runDeluge(t, dir, "--thin-client", "--thin-user=alice", "--thin-password-file="+filepath.Join(keys, "thin"))
	auth, err := os.ReadFile(filepath.Join(dir, "config", "auth"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(auth), "alice:thin-password:10") {
		t.Fatalf("auth = %s", auth)
	}
	core := readDelugeJSON(t, filepath.Join(dir, "config", "core.conf"))
	if core["allow_remote"] != true {
		t.Fatalf("allow_remote = %#v with the thin client on", core["allow_remote"])
	}
	// Off, the name still arrives and the line goes: the Secret's key is gone with the
	// switch, so nothing could rotate it.
	runDeluge(t, dir, "--thin-user=alice")
	auth, err = os.ReadFile(filepath.Join(dir, "config", "auth"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(auth), "alice:") {
		t.Fatalf("the desktop client's account outlived its switch:\n%s", auth)
	}
}

// autobrr's Deluge downloader signs in to the daemon's own RPC port: the chart passes the
// switch and the generated password, and the account is NORMAL because adding a torrent
// and setting its label need no more.
func TestDelugeConfigWritesAutobrrsDaemonAccount(t *testing.T) {
	dir := t.TempDir()
	keys := filepath.Join(dir, "keys")
	if err := os.MkdirAll(keys, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(keys, "autobrr"), []byte("autobrr-password"), 0o600); err != nil {
		t.Fatal(err)
	}
	runDeluge(t, dir, "--autobrr", "--autobrr-password-file="+filepath.Join(keys, "autobrr"))
	auth, err := os.ReadFile(filepath.Join(dir, "config", "auth"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(auth), "autobrr:autobrr-password:5") {
		t.Fatalf("auth holds no NORMAL autobrr account:\n%s", auth)
	}
	before := readAll(t, filepath.Join(dir, "config"))
	runDeluge(t, dir, "--autobrr", "--autobrr-password-file="+filepath.Join(keys, "autobrr"))
	if after := readAll(t, filepath.Join(dir, "config")); !sameFiles(before, after) {
		t.Fatalf("a second run rewrote a file:\nbefore %v\nafter %v", before, after)
	}
}

func readDelugeJSON(t *testing.T, path string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.SplitN(string(raw), "\n", 2)
	if len(lines) != 2 {
		t.Fatalf("%s holds no version header and settings:\n%s", path, raw)
	}
	var conf map[string]any
	if err := json.Unmarshal([]byte(lines[1]), &conf); err != nil {
		t.Fatalf("%s settings: %v", path, err)
	}
	return conf
}

func readAll(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if e.IsDir() {
			continue
		}
		raw, err := os.ReadFile(filepath.Join(dir, e.Name()))
		if err != nil {
			t.Fatal(err)
		}
		out[e.Name()] = string(raw)
	}
	return out
}

func sameFiles(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func sameList(got any, want ...any) bool {
	list, ok := got.([]any)
	if !ok || len(list) != len(want) {
		return false
	}
	for i := range want {
		if list[i] != want[i] {
			return false
		}
	}
	return true
}
