package trconf

import (
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
)

// TestSealWritesOnlyTheChartsKeys is the contract: the daemon's own settings file is
// taken as it wrote it, the keys box owns are replaced, and a person's password, an
// incomplete directory and every other key survive byte for byte.
func TestSealWritesOnlyTheChartsKeys(t *testing.T) {
	existing, err := os.ReadFile(filepath.Join("testdata", "settings.json"))
	if err != nil {
		t.Fatalf("read the fixture: %v", err)
	}
	out, changed, err := Seal(existing, Settings{
		RPCURL:      "/transmission/",
		RPCPort:     9091,
		PeerPort:    30000,
		DownloadDir: "/data/downloads",
	})
	if err != nil {
		t.Fatalf("Seal: %v", err)
	}
	if !changed {
		t.Fatal("Seal wrote nothing into a file that asks for a login")
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("the sealed file is not JSON: %v\n%s", err, out)
	}
	want := map[string]any{
		"rpc-enabled":                 true,
		"rpc-bind-address":            "0.0.0.0",
		"rpc-port":                    float64(9091),
		"rpc-url":                     "/transmission/",
		"rpc-authentication-required": false,
		"rpc-whitelist-enabled":       false,
		"rpc-host-whitelist-enabled":  false,
		"peer-port":                   float64(30000),
		"peer-port-random-on-start":   false,
		"download-dir":                "/data/downloads",
	}
	for key, value := range want {
		if got[key] != value {
			t.Errorf("%s = %#v, want %#v", key, got[key], value)
		}
	}
	// The incomplete directory is the operator's, as qBittorrent's temporary path is:
	// a migration rewrites it, and the init container must not put it back.
	if got["incomplete-dir"] != "/config/Incomplete" || got["incomplete-dir-enabled"] != false {
		t.Errorf("incomplete-dir = %#v/%#v, want the file's own", got["incomplete-dir"], got["incomplete-dir-enabled"])
	}
	// The blocklist is PeerBanHelper's: it writes both keys over the RPC after the
	// daemon starts, and a reset here would send the next start fetching nowhere
	// (Transmission.java:124-141 at v9.5.4).
	for key, value := range map[string]any{
		"blocklist-enabled": false,
		"blocklist-url":     "http://www.example.com/blocklist",
	} {
		if got[key] != value {
			t.Errorf("%s = %#v, want the file's own %#v", key, got[key], value)
		}
	}
	// A secret and an unrelated setting are untouched.
	for key, value := range map[string]any{
		"rpc-password":         "{f1d2d2f924e986ac86fdf7b36c94bcdf32beec15",
		"rpc-username":         "transmission",
		"speed-limit-down":     float64(100),
		"watch-dir":            "/config/watch",
		"start-added-torrents": true,
	} {
		if got[key] != value {
			t.Errorf("%s = %#v, want the file's own %#v", key, got[key], value)
		}
	}
}

// A second run is a no-op: the init container runs at every start.
func TestSealIsIdempotent(t *testing.T) {
	first, changed, err := Seal(nil, Settings{RPCURL: "/transmission/", RPCPort: 9091, PeerPort: 30000, DownloadDir: "/data/downloads"})
	if err != nil || !changed {
		t.Fatalf("first Seal: changed %v, %v", changed, err)
	}
	again, changed, err := Seal(first, Settings{RPCURL: "/transmission/", RPCPort: 9091, PeerPort: 30000, DownloadDir: "/data/downloads"})
	if err != nil {
		t.Fatalf("second Seal: %v", err)
	}
	if changed {
		t.Fatalf("a second run rewrote the file:\n%s", again)
	}
	if string(again) != string(first) {
		t.Fatalf("a second run changed the bytes:\n%s\nwant\n%s", again, first)
	}
}

// A file that is not a JSON object is refused before anything is written: guessing
// would replace a config the daemon reads whole.
func TestSealRefusesWhatIsNotAnObject(t *testing.T) {
	for name, raw := range map[string]string{
		"an array":    `[1, 2]`,
		"a string":    `"settings"`,
		"two objects": `{} {}`,
		"truncated":   `{"rpc-port":`,
	} {
		t.Run(name, func(t *testing.T) {
			out, changed, err := Seal([]byte(raw), Settings{RPCURL: "/transmission/", RPCPort: 9091, PeerPort: 30000, DownloadDir: "/data/downloads"})
			if err == nil {
				t.Fatalf("Seal accepted %s", raw)
			}
			if changed || string(out) != raw {
				t.Fatalf("a refused run changed the bytes to %q", out)
			}
		})
	}
}
