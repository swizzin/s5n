package delconf

import (
	"encoding/json"
	"strings"
	"testing"
)

func settings() Settings {
	return Settings{
		Base:            "/deluge",
		WebPort:         8112,
		HostID:          HostID,
		DaemonPassword:  "daemon-password",
		WebPassword:     "web-password",
		BypassSubnets:   []string{"10.42.0.0/15", "10.43.0.2/31"},
		ThinUser:        "",
		PeerPort:        30000,
		DownloadDir:     "/data/downloads",
		TorrentFilesDir: "/config/torrentfiles",
	}
}

func TestSealWebTurnsTheLoginOffForTheRelease(t *testing.T) {
	out, changed, err := SealWeb(nil, settings())
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("a first start wrote nothing")
	}
	version, conf := split(t, out)
	if version["format"] != float64(1) || version["file"] != float64(2) {
		t.Fatalf("version header = %v, want format 1 file 2", version)
	}
	for key, want := range map[string]any{
		"base":           "/deluge",
		"port":           float64(8112),
		"interface":      "0.0.0.0",
		"https":          false,
		"default_daemon": HostID,
	} {
		if conf[key] != want {
			t.Errorf("web.conf %s = %#v, want %#v", key, conf[key], want)
		}
	}
	if got := conf["auth_bypass_subnets"]; !sameStrings(got, []string{"10.42.0.0/15", "10.43.0.2/31"}) {
		t.Errorf("auth_bypass_subnets = %#v", got)
	}
	salt, _ := conf["pwd_salt"].(string)
	hash, _ := conf["pwd_sha1"].(string)
	if want := webHash(salt, "web-password"); len(salt) != 40 || hash != want {
		t.Fatalf("pwd_salt/pwd_sha1 = %q/%q, want a 40-char salt and %q", salt, hash, want)
	}

	// A second run is a no-op, and a person's own keys survive it.
	if _, _, err := SealWeb(append(out, 0), settings()); err == nil {
		t.Fatal("trailing bytes were accepted")
	}
	person := replace(t, out, `"port":8112`, `"port":8112,"session_timeout":600,"theme":"white"`)
	again, changed, err := SealWeb(person, settings())
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatalf("a second run rewrote web.conf:\n%s", again)
	}
	_, conf = split(t, again)
	if conf["session_timeout"] != float64(600) || conf["theme"] != "white" {
		t.Fatalf("a person's keys were dropped: %#v", conf)
	}
}

func TestSealWebSetsThePasswordFromTheSecret(t *testing.T) {
	s := settings()
	s.WebPassword = "another-password"
	out, _, err := SealWeb(nil, s)
	if err != nil {
		t.Fatal(err)
	}
	_, conf := split(t, out)
	salt := conf["pwd_salt"].(string)
	if conf["pwd_sha1"] != webHash(salt, "another-password") {
		t.Fatal("pwd_sha1 does not hash the Secret's password")
	}
}

func TestSealWebRefusesAFileItCannotRead(t *testing.T) {
	for _, bad := range []string{`{"format": 1, "file": 2}`, `{} {"format": 1, "file": 2}`, `not json`} {
		if _, _, err := SealWeb([]byte(bad), settings()); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
}

func TestSealAuthOwnsTheDaemonLineAndLeavesTheRest(t *testing.T) {
	existing := []byte("localclient:old:10\nsomeone:their:5\n")
	out, changed, err := SealAuth(existing, settings())
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("the daemon line was left as it was")
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	if lines[0] != "localclient:daemon-password:10" {
		t.Errorf("localclient line = %q", lines[0])
	}
	if lines[1] != "someone:their:5" {
		t.Errorf("a person's account was changed to %q", lines[1])
	}
	again, changed, err := SealAuth(out, settings())
	if err != nil {
		t.Fatal(err)
	}
	if changed || string(again) != string(out) {
		t.Fatalf("a second run rewrote auth:\n%s", again)
	}
}

func TestSealAuthAddsAndRemovesTheThinClientAccount(t *testing.T) {
	s := settings()
	s.ThinClient = true
	s.ThinUser = "alice"
	s.ThinPassword = "thin-password"
	out, _, err := SealAuth(nil, s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), "\nalice:thin-password:10") && !strings.HasPrefix(string(out), "alice:thin-password:10") {
		t.Fatalf("auth holds no thin-client account:\n%s", out)
	}
	s.ThinClient = false
	off, changed, err := SealAuth(out, s)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("the thin-client account stayed when the switch went off")
	}
	if strings.Contains(string(off), "alice:") {
		t.Fatalf("the thin-client account outlived the switch:\n%s", off)
	}
}

func TestSealAuthAddsTheAutobrrAccountAtNormalLevel(t *testing.T) {
	s := settings()
	s.Autobrr = true
	s.AutobrrUser = AutobrrUser
	s.AutobrrPassword = "autobrr-password"
	out, _, err := SealAuth([]byte("someone:their:5\n"), s)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(out), AutobrrUser+":autobrr-password:5\n") {
		t.Fatalf("auth holds no autobrr account at NORMAL:\n%s", out)
	}
	if !strings.Contains(string(out), "someone:their:5\n") {
		t.Fatalf("a person's account was changed:\n%s", out)
	}
	again, changed, err := SealAuth(out, s)
	if err != nil {
		t.Fatal(err)
	}
	if changed || string(again) != string(out) {
		t.Fatalf("a second run rewrote auth:\n%s", again)
	}
	// Off, the line goes: the Secret key is gone, so nothing could rotate it.
	s.Autobrr = false
	s.AutobrrPassword = ""
	off, changed, err := SealAuth(out, s)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("the autobrr account stayed when autobrr went off")
	}
	if strings.Contains(string(off), AutobrrUser+":") {
		t.Fatalf("the autobrr account outlived the app:\n%s", off)
	}
}

// A box login that happens to be autobrr is one account, and the desktop client needs
// the higher level: the thin client's line wins.
func TestSealAuthKeepsOneAccountWhenTheNamesMeet(t *testing.T) {
	s := settings()
	s.ThinClient = true
	s.ThinUser = AutobrrUser
	s.ThinPassword = "thin-password"
	s.Autobrr = true
	s.AutobrrUser = AutobrrUser
	s.AutobrrPassword = "autobrr-password"
	out, _, err := SealAuth(nil, s)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(out), AutobrrUser+":") != 1 {
		t.Fatalf("auth holds the name more than once:\n%s", out)
	}
	if !strings.Contains(string(out), AutobrrUser+":thin-password:10") {
		t.Fatalf("the one account is not the desktop client's admin line:\n%s", out)
	}
}

func TestSealAuthRefusesALineItCannotRead(t *testing.T) {
	if _, _, err := SealAuth([]byte("localclient:no-level\n"), settings()); err == nil {
		t.Fatal("a malformed auth line was accepted")
	}
}

func TestSealHostlistPointsTheWebAtTheDaemon(t *testing.T) {
	out, changed, err := SealHostlist(nil, settings())
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("a first start wrote nothing")
	}
	version, conf := split(t, out)
	if version["format"] != float64(1) || version["file"] != float64(3) {
		t.Fatalf("version header = %v, want format 1 file 3", version)
	}
	hosts, _ := conf["hosts"].([]any)
	if len(hosts) != 1 {
		t.Fatalf("hosts = %#v", conf["hosts"])
	}
	entry, _ := hosts[0].([]any)
	if len(entry) != 5 || entry[0] != HostID || entry[1] != "127.0.0.1" || entry[2] != float64(58846) || entry[3] != HostID || entry[4] != "daemon-password" {
		t.Fatalf("localhost entry = %#v", entry)
	}

	// A person's other daemons stay, byte for byte in their own fields.
	person := replace(t, out, `["localclient","127.0.0.1",58846,"localclient","daemon-password"]`,
		`["localclient","127.0.0.1",58846,"localclient","daemon-password"],["faraway","10.0.0.9",58846,"bob","pw"]`)
	kept, changed, err := SealHostlist(person, settings())
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Fatalf("a second run rewrote hostlist.conf:\n%s", kept)
	}
	_, conf = split(t, kept)
	if hosts, _ := conf["hosts"].([]any); len(hosts) != 2 {
		t.Fatalf("a person's daemon was dropped: %#v", conf["hosts"])
	}
}

func TestSealHostlistPutsItsDaemonFirst(t *testing.T) {
	first, _, err := SealHostlist(nil, settings())
	if err != nil {
		t.Fatal(err)
	}
	ours := `["localclient","127.0.0.1",58846,"localclient","daemon-password"]`
	for name, hosts := range map[string]string{
		"before it is there": `["old","127.0.0.1",24709,"alice","pw"]`,
		"after another":      `["old","127.0.0.1",24709,"alice","pw"],` + ours,
	} {
		out, changed, err := SealHostlist(replace(t, first, ours, hosts), settings())
		if err != nil || !changed {
			t.Fatalf("%s: changed %v, %v", name, changed, err)
		}
		_, conf := split(t, out)
		got, _ := conf["hosts"].([]any)
		if len(got) != 2 || got[0].([]any)[0] != HostID || got[1].([]any)[0] != "old" {
			t.Errorf("%s: hosts = %v, want box's first and the other kept", name, got)
		}
		if _, changed, err := SealHostlist(out, settings()); err != nil || changed {
			t.Errorf("%s: a second run changed %v, %v", name, changed, err)
		}
	}
}

func TestSealCoreHoldsTheDataContract(t *testing.T) {
	s := settings()
	out, changed, err := SealCore(nil, s)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("a first start wrote nothing")
	}
	version, conf := split(t, out)
	if version["format"] != float64(1) || version["file"] != float64(1) {
		t.Fatalf("version header = %v, want format 1 file 1", version)
	}
	for key, want := range map[string]any{
		"download_location":     "/data/downloads",
		"torrentfiles_location": "/config/torrentfiles",
		"move_completed":        false,
		"listen_ports":          []any{float64(30000), float64(30000)},
		"random_port":           false,
		"allow_remote":          true,
		"daemon_port":           float64(RPCPort),
	} {
		if !sameValue(conf[key], want) {
			t.Errorf("core.conf %s = %#v, want %#v", key, conf[key], want)
		}
	}
	if !sameStrings(conf["enabled_plugins"], []string{"Label", "SessionSettings"}) {
		t.Errorf("enabled_plugins = %#v", conf["enabled_plugins"])
	}

	// The daemon answers the pod network whatever the desktop switch says: autobrr's
	// Deluge downloader dials 58846 from its own pod, and the NetworkPolicy, not this
	// key, decides who may.
	s.ThinClient = true
	out, _, err = SealCore(nil, s)
	if err != nil {
		t.Fatal(err)
	}
	_, conf = split(t, out)
	if conf["allow_remote"] != true {
		t.Error("the thin client turned allow_remote off")
	}
}

func TestSealCoreKeepsAPersonsPluginsAndPaths(t *testing.T) {
	existing := []byte(`{"format": 1, "file": 1}
{"enabled_plugins": ["Extractor"], "download_location": "/srv/torrents", "max_connections_global": 400}`)
	out, _, err := SealCore(existing, settings())
	if err != nil {
		t.Fatal(err)
	}
	_, conf := split(t, out)
	if !sameStrings(conf["enabled_plugins"], []string{"Extractor", "Label", "SessionSettings"}) {
		t.Errorf("enabled_plugins = %#v", conf["enabled_plugins"])
	}
	if conf["download_location"] != "/data/downloads" {
		t.Errorf("download_location = %#v", conf["download_location"])
	}
	if conf["max_connections_global"] != float64(400) {
		t.Errorf("a person's setting was dropped: %#v", conf["max_connections_global"])
	}
	again, changed, err := SealCore(out, settings())
	if err != nil {
		t.Fatal(err)
	}
	if changed || string(again) != string(out) {
		t.Fatalf("a second run rewrote core.conf:\n%s", again)
	}
}

func split(t *testing.T, raw []byte) (map[string]any, map[string]any) {
	t.Helper()
	dec := json.NewDecoder(strings.NewReader(string(raw)))
	var version, conf map[string]any
	if err := dec.Decode(&version); err != nil {
		t.Fatalf("first object: %v\n%s", err, raw)
	}
	if err := dec.Decode(&conf); err != nil {
		t.Fatalf("second object: %v\n%s", err, raw)
	}
	return version, conf
}

func replace(t *testing.T, raw []byte, old, new string) []byte {
	t.Helper()
	if !strings.Contains(string(raw), old) {
		t.Fatalf("%s is not in the file:\n%s", old, raw)
	}
	return []byte(strings.Replace(string(raw), old, new, 1))
}

func sameStrings(got any, want []string) bool {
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

func sameValue(got, want any) bool {
	switch w := want.(type) {
	case []any:
		g, ok := got.([]any)
		if !ok || len(g) != len(w) {
			return false
		}
		for i := range w {
			if g[i] != w[i] {
				return false
			}
		}
		return true
	default:
		return got == want
	}
}
