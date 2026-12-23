package deluge

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/delconf"
	"github.com/swizzin/s5n/internal/migrate/bencode"
	"github.com/swizzin/s5n/internal/migrate/pickle"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

func testPlan() *plan.Plan {
	return &plan.Plan{
		Version: plan.Version,
		Data:    []plan.Data{{Root: "/srv/library", Downloads: "Downloads", Media: "media"}},
		Apps: map[string]plan.App{
			"deluge": {Paths: []plan.PathRule{
				{From: "/home/seed", To: "/srv/library"},
				{From: "/home/seed/downloads", To: "/data/downloads"},
			}},
		},
	}
}

// twoObjects writes a Deluge config file: the version header and the settings, which is
// how deluge/config.py:450-490 saves one.
func twoObjects(format, file int, body string) []byte {
	head, _ := json.Marshal(map[string]int{"format": format, "file": file})
	return append(append(head, '\n'), body...)
}

// sourceDir is a staged config the app wrote: the daemon's settings, one torrent's
// place in the queue, and the resume data beside it.
func sourceDir(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, coreRel), twoObjects(1, 1, `{
		"download_location": "/home/seed/downloads",
		"torrentfiles_location": "/home/seed/downloads",
		"move_completed_path": "/home/seed/downloads",
		"move_completed": true,
		"listen_ports": [6881, 6891],
		"max_connections_global": 400,
		"enabled_plugins": ["Label"]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, webRel), twoObjects(1, 2, `{
		"port": 8111,
		"base": "/",
		"pkey": "ssl/daemon.pkey",
		"cert": "/home/seed/deluge.cert"
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "state"), 0o755); err != nil {
		t.Fatal(err)
	}
	state, err := os.ReadFile(filepath.Join("..", "pickle", "testdata", "state-protocol2.bin"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, stateRel), state, 0o600); err != nil {
		t.Fatal(err)
	}
	resume, err := bencode.Encode(bencode.Value{Kind: bencode.Dict, Dict: []bencode.Field{
		{Key: []byte("0123456789abcdef0123456789abcdef01234567"), Value: bencode.Value{
			Kind: bencode.String, Bytes: nestedResume(t),
		}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, resumeRel), resume, 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// nestedResume is one torrent's resume data as libtorrent writes it, stored as a bencoded
// string inside the state file (torrentmanager.py's save_resume_data_file).
func nestedResume(t *testing.T) []byte {
	t.Helper()
	raw, err := bencode.Encode(bencode.Value{Kind: bencode.Dict, Dict: []bencode.Field{
		{Key: []byte("name"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte("Example")}},
		{Key: []byte("save_path"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte("/home/seed/downloads/tv")}},
		{Key: []byte("total_downloaded"), Value: bencode.Value{Kind: bencode.Int, Int: 1234}},
	}})
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func readConfig(t *testing.T, path string) map[string]json.RawMessage {
	t.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	fields, _, err := parseConfig(raw)
	if err != nil {
		t.Fatalf("%s: %v", path, err)
	}
	return fields
}

func str(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("%s is not a string", raw)
	}
	return s
}

// The daemon's two paths, the resume data's one and the state's one move through the
// plan; nothing else in any file changes, and Check writes nothing.
func TestTheStoredPathsMoveAndNothingElseDoes(t *testing.T) {
	dir := sourceDir(t)
	before := snapshot(t, dir)
	in := rewrite.Input{App: "deluge", Dir: dir, Plan: testPlan()}
	r := rewriter{}

	rep, err := r.Check(t.Context(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Uncovered) != 0 {
		t.Fatalf("uncovered = %v", rep.Uncovered)
	}
	if len(rep.Changes) != 6 {
		t.Fatalf("changes = %v, want core.conf's three, web.conf's one and the two torrent files' paths", rep.Changes)
	}
	if !sameFiles(before, snapshot(t, dir)) {
		t.Fatal("Check wrote a file")
	}

	if _, err := r.Write(t.Context(), in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	core := readConfig(t, filepath.Join(dir, coreRel))
	for _, key := range []string{"download_location", "torrentfiles_location", "move_completed_path"} {
		if got := str(t, core[key]); got != "/data/downloads" {
			t.Errorf("core.conf %s = %q, want /data/downloads", key, got)
		}
	}
	if string(core["move_completed"]) != "true" {
		t.Errorf("move_completed = %s, want the source's true", core["move_completed"])
	}
	if string(core["max_connections_global"]) != "400" {
		t.Errorf("a person's setting was dropped: %s", core["max_connections_global"])
	}
	web := readConfig(t, filepath.Join(dir, webRel))
	if got := str(t, web["cert"]); got != "/srv/library/deluge.cert" {
		t.Errorf("web.conf cert = %q, want the plan's path", got)
	}
	if got := str(t, web["pkey"]); got != "ssl/daemon.pkey" {
		t.Errorf("web.conf pkey = %q: a relative path stays inside the config", got)
	}
	if string(web["port"]) != "8111" {
		t.Errorf("web.conf port = %s, want the source's", web["port"])
	}
	stateRaw, err := os.ReadFile(filepath.Join(dir, stateRel))
	if err != nil {
		t.Fatal(err)
	}
	values, err := pickle.Strings(stateRaw)
	if err != nil {
		t.Fatalf("the rewritten state does not walk: %v", err)
	}
	if !contains(values, "/data/downloads/tv") {
		t.Fatalf("the state's save path did not move: %q", values)
	}
	if contains(values, "/home/seed/downloads/tv") {
		t.Fatalf("the state still holds the source's path: %q", values)
	}
	resume := readResume(t, dir)
	if got := resumeString(resume, "save_path"); got != "/data/downloads/tv" {
		t.Errorf("resume save_path = %q", got)
	}
}

// A rehearsal stops every torrent, and nothing else about the state changes.
func TestARehearsalStopsEveryTorrent(t *testing.T) {
	dir := sourceDir(t)
	in := rewrite.Input{App: "deluge", Dir: dir, Plan: testPlan(), Rehearsal: true}
	r := rewriter{}
	rep, err := r.Write(t.Context(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if rep.Stopped != 1 {
		t.Fatalf("stopped = %d, want the one torrent", rep.Stopped)
	}
	stateRaw, err := os.ReadFile(filepath.Join(dir, stateRel))
	if err != nil {
		t.Fatal(err)
	}
	paused, changed, err := pickle.SetBoolAfter(stateRaw, "paused", true)
	if err != nil || changed != 0 {
		t.Fatalf("the state is not already paused: %v (changed %d)", err, changed)
	}
	if !bytes.Equal(paused, stateRaw) {
		t.Fatal("the state's paused attribute is not true")
	}
	// libtorrent writes its own paused flag into resume data, and it is read back with
	// the flags (write_resume_data.cpp:90 at v2.1.3), so a rehearsal stops both.
	resume := readResume(t, dir)
	if f := resume.Lookup("paused"); f == nil || f.Kind != bencode.Int || f.Int != 1 {
		t.Fatalf("the resume data's paused = %v, want 1", f)
	}
}

// A path the plan does not cover stops the run before anything is written.
func TestAnUncoveredPathRefusesTheWrite(t *testing.T) {
	dir := sourceDir(t)
	path := filepath.Join(dir, coreRel)
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, bytes.Replace(raw, []byte("/home/seed/downloads"), []byte("/elsewhere/downloads"), 1), 0o600); err != nil {
		t.Fatal(err)
	}
	before := snapshot(t, dir)
	in := rewrite.Input{App: "deluge", Dir: dir, Plan: testPlan()}
	r := rewriter{}
	rep, err := r.Check(t.Context(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Uncovered) != 1 {
		t.Fatalf("uncovered = %v, want the one path", rep.Uncovered)
	}
	if _, err := r.Write(t.Context(), in); err == nil {
		t.Fatal("Write accepted an uncovered path")
	}
	if !sameFiles(before, snapshot(t, dir)) {
		t.Fatal("a refused run wrote a file")
	}
}

// The two ports a source announced are read from its own config, so configure can keep
// them.
func TestPortsComeFromTheSource(t *testing.T) {
	dir := sourceDir(t)
	if port, ok := PeerPort(dir); !ok || port != 6881 {
		t.Fatalf("PeerPort = %d (%v), want the state fixture's 6881", port, ok)
	}
	if port, ok := WebPort(dir); !ok || port != 8111 {
		t.Fatalf("WebPort = %d (%v), want 8111", port, ok)
	}
}

// A watch folder is where a person drops a .torrent, in core.conf for a 1.x source and
// in the AutoAdd plugin's own file for a 2.x one, so both move with the tree they live in:
// a migrated client watching the source's folder instead loads nothing.
func TestTheAutoAddWatchFoldersMove(t *testing.T) {
	dir := sourceDir(t)
	if err := os.WriteFile(filepath.Join(dir, coreRel), twoObjects(1, 1, `{
		"download_location": "/home/seed/downloads",
		"torrentfiles_location": "/home/seed/downloads",
		"move_completed_path": "/home/seed/downloads",
		"autoadd_location": "/home/seed/downloads/watch"
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, autoaddRel), twoObjects(1, 1, `{
		"watchdirs": {
			"1": {"enabled": true, "path": "/home/seed/downloads/watch",
			      "abspath": "/home/seed/downloads/watch",
			      "download_location": "/home/seed/downloads/tv",
			      "move_completed_path": "/home/seed/downloads"},
			"2": {"enabled": false, "path": "elsewhere", "abspath": "elsewhere"}
		},
		"next_id": 3
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "deluge", Dir: dir, Plan: testPlan()}
	rep, err := (rewriter{}).Write(t.Context(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(rep.Uncovered) != 0 {
		t.Fatalf("uncovered = %v", rep.Uncovered)
	}
	core := readConfig(t, filepath.Join(dir, coreRel))
	if got := str(t, core["autoadd_location"]); got != "/data/downloads/watch" {
		t.Errorf("core.conf autoadd_location = %q, want /data/downloads/watch", got)
	}
	raw, err := os.ReadFile(filepath.Join(dir, autoaddRel))
	if err != nil {
		t.Fatal(err)
	}
	fields, _, err := parseConfig(raw)
	if err != nil {
		t.Fatalf("the rewritten autoadd.conf does not parse: %v", err)
	}
	var watchdirs map[string]map[string]json.RawMessage
	if err := json.Unmarshal(fields["watchdirs"], &watchdirs); err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"path":                "/data/downloads/watch",
		"abspath":             "/data/downloads/watch",
		"download_location":   "/data/downloads/tv",
		"move_completed_path": "/data/downloads",
	} {
		if got := str(t, watchdirs["1"][key]); got != want {
			t.Errorf("watchdirs.1.%s = %q, want %q", key, got, want)
		}
	}
	// A watch folder that is not an absolute path is inside the config tree, which the
	// app moves with, and the plugin's own other keys are the app's.
	if got := str(t, watchdirs["2"]["path"]); got != "elsewhere" {
		t.Errorf("watchdirs.2.path = %q, want the source's relative path", got)
	}
	if string(fields["next_id"]) != "3" {
		t.Errorf("next_id = %s, want the source's 3", fields["next_id"])
	}
}

// A plugin state with no watch folder is not a failure: the plugin wrote one because it
// had been enabled, and every folder it ever had was removed from its own page.
func TestAnEmptyAutoAddIsCarried(t *testing.T) {
	dir := sourceDir(t)
	body := twoObjects(1, 1, `{"next_id": 1}`)
	if err := os.WriteFile(filepath.Join(dir, autoaddRel), body, 0o600); err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "deluge", Dir: dir, Plan: testPlan()}
	rep, err := (rewriter{}).Write(t.Context(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(rep.Uncovered) != 0 {
		t.Fatalf("uncovered = %v", rep.Uncovered)
	}
	after, err := os.ReadFile(filepath.Join(dir, autoaddRel))
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(after, body) {
		t.Fatalf("a file with no watch folder was rewritten:\n%s", after)
	}
}

// The plugin scan directory and the GeoIP database are the image's own: a source on a
// distribution package keeps its plugins under a path this image does not scan, and its
// GeoIP database is one this image never installs.
func TestTheImagesOwnSettingsAreTheChartImages(t *testing.T) {
	dir := sourceDir(t)
	if err := os.WriteFile(filepath.Join(dir, coreRel), twoObjects(1, 1, `{
		"download_location": "/home/seed/downloads",
		"plugins_location": "/usr/lib/python3/dist-packages/deluge/plugins",
		"geoip_db_location": "/var/lib/GeoIP/GeoIP.dat"
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "deluge", Dir: dir, Plan: testPlan()}
	rep, err := (rewriter{}).Write(t.Context(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	core := readConfig(t, filepath.Join(dir, coreRel))
	for key, want := range map[string]string{
		"plugins_location":  "/config/plugins",
		"geoip_db_location": "/usr/share/GeoIP/GeoIP.dat",
	} {
		if got := str(t, core[key]); got != want {
			t.Errorf("%s = %q, want the image's %q", key, got, want)
		}
	}
	notes := strings.Join(rep.Notes, "\n")
	for _, key := range []string{"plugins_location", "geoip_db_location"} {
		if !strings.Contains(notes, key+": set for the chart's image") {
			t.Errorf("no note says %s is set for the chart's image:\n%s", key, notes)
		}
	}
}

// The two lists of directories the UI remembers are history: a rule that covers one is
// rewritten so the list still names a directory that exists, and one no rule covers is
// left as it is rather than refusing the migration for a record of a save.
func TestTheDirectoryHistoryFollowsThePlanAndIsNeverAGap(t *testing.T) {
	dir := sourceDir(t)
	if err := os.WriteFile(filepath.Join(dir, coreRel), twoObjects(1, 1, `{
		"download_location": "/home/seed/downloads",
		"download_location_paths_list": ["/home/seed/downloads", "/mnt/elsewhere/old"],
		"move_completed_paths_list": ["/home/seed/downloads"]
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "deluge", Dir: dir, Plan: testPlan()}
	rep, err := (rewriter{}).Write(t.Context(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if len(rep.Uncovered) != 0 {
		t.Fatalf("uncovered = %v, want none for a list of directories the UI remembers", rep.Uncovered)
	}
	core := readConfig(t, filepath.Join(dir, coreRel))
	var list []string
	if err := json.Unmarshal(core["download_location_paths_list"], &list); err != nil {
		t.Fatal(err)
	}
	want := []string{"/data/downloads", "/mnt/elsewhere/old"}
	if len(list) != len(want) || list[0] != want[0] || list[1] != want[1] {
		t.Errorf("download_location_paths_list = %q, want %q", list, want)
	}
}

// A file this package cannot read is refused, not replaced: it is the app's, and a
// person's settings are the loss.
func TestAMalformedConfigIsRefused(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, coreRel), []byte(`{"format": 1}`), 0o600); err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "deluge", Dir: dir, Plan: testPlan()}
	if _, err := (rewriter{}).Check(t.Context(), in); err == nil {
		t.Fatal("a file with one object was accepted")
	}
}

func readResume(t *testing.T, dir string) *bencode.Value {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, resumeRel))
	if err != nil {
		t.Fatal(err)
	}
	top, err := bencode.Decode(raw)
	if err != nil {
		t.Fatalf("decode torrents.fastresume: %v", err)
	}
	if len(top.Dict) != 1 || top.Dict[0].Value.Kind != bencode.String {
		t.Fatalf("torrents.fastresume is not one hash to a bencoded string")
	}
	inner, err := bencode.Decode(top.Dict[0].Value.Bytes)
	if err != nil {
		t.Fatalf("decode the nested resume: %v", err)
	}
	return &inner
}

func resumeString(v *bencode.Value, key string) string {
	f := v.Lookup(key)
	if f == nil || f.Kind != bencode.String {
		return ""
	}
	return string(f.Bytes)
}

func contains(list []string, want string) bool {
	for _, have := range list {
		if have == want {
			return true
		}
	}
	return false
}

func snapshot(t *testing.T, dir string) map[string]string {
	t.Helper()
	out := map[string]string{}
	err := filepath.Walk(dir, func(path string, info os.FileInfo, err error) error {
		if err != nil || info.IsDir() {
			return err
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		out[strings.TrimPrefix(path, dir)] = string(raw)
		return nil
	})
	if err != nil {
		t.Fatal(err)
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

func TestTheOldServersDaemonIsDropped(t *testing.T) {
	dir := sourceDir(t)
	file := filepath.Join(dir, hostsRel)
	if err := os.WriteFile(file, twoObjects(1, 3, `{"hosts": [["old", "127.0.0.1", 24709, "alice", "pw"], ["far", "10.0.0.9", 58846, "bob", "pw"], ["named", "localhost", 24709, "alice", "pw"]]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "deluge", Dir: dir, Plan: testPlan()}
	rep, err := rewriter{}.Write(t.Context(), in)
	if err != nil {
		t.Fatal(err)
	}
	if got := string(readConfig(t, file)["hosts"]); got != `[["far","10.0.0.9",58846,"bob","pw"]]` {
		t.Errorf("hosts = %s, want the far daemon alone", got)
	}
	dropped := 0
	for _, c := range rep.Changes {
		if c.File == hostsRel && c.What == "dropped" {
			dropped = c.Count
		}
	}
	if dropped != 2 {
		t.Errorf("changes = %+v, want two dropped daemons", rep.Changes)
	}
}

func TestADeluge13HostListBecomesHostlistConf(t *testing.T) {
	dir := sourceDir(t)
	old := filepath.Join(dir, oldHostsRel)
	if err := os.WriteFile(old, twoObjects(1, 1, `{"hosts": [["old", "127.0.0.1", 58846, "localclient", "pw"], ["far", "10.0.0.9", 58846, "bob", "pw"]]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (rewriter{}).Write(t.Context(), rewrite.Input{App: "deluge", Dir: dir, Plan: testPlan()}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("%s is still there (%v), and Deluge 2 will put it over box's list", oldHostsRel, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, hostsRel))
	if err != nil {
		t.Fatal(err)
	}
	sealed, _, err := delconf.SealHostlist(raw, delconf.Settings{HostID: delconf.HostID, DaemonPassword: "box"})
	if err != nil {
		t.Fatal(err)
	}
	want := `"hosts":[["localclient","127.0.0.1",58846,"localclient","box"],["far","10.0.0.9",58846,"bob","pw"]]`
	if !strings.Contains(string(sealed), want) || !strings.HasPrefix(string(sealed), `{"file":3,"format":1}`) && !strings.HasPrefix(string(sealed), `{"format":1,"file":3}`) {
		t.Errorf("the sealed list is %s, want %s", sealed, want)
	}
}

func TestAnEmptyHostListIsLeftForTheChart(t *testing.T) {
	dir := sourceDir(t)
	if err := os.WriteFile(filepath.Join(dir, hostsRel), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := (rewriter{}).Write(t.Context(), rewrite.Input{App: "deluge", Dir: dir, Plan: testPlan()}); err != nil {
		t.Fatal(err)
	}
}
