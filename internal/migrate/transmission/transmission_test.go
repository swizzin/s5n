package transmission

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/bencode"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

func testPlan() *plan.Plan {
	return &plan.Plan{
		Version: plan.Version,
		Data:    []plan.Data{{Root: "/srv/library", Downloads: "Downloads", Media: "media"}},
		Apps: map[string]plan.App{
			"transmission": {Paths: []plan.PathRule{
				{From: "/config", To: "/config"},
				{From: "/downloads", To: "/data/downloads"},
			}},
		},
	}
}

func settingsJSON(t *testing.T, body string) []byte {
	t.Helper()
	if !json.Valid([]byte(body)) {
		t.Fatalf("the fixture is not JSON: %s", body)
	}
	return []byte(body)
}

func resumeBytes(t *testing.T, destination, incomplete string, paused int64) []byte {
	t.Helper()
	v := bencode.Value{Kind: bencode.Dict, Dict: []bencode.Field{
		{Key: []byte("added_date"), Value: bencode.Value{Kind: bencode.Int, Int: 1700000000}},
		{Key: []byte("destination"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte(destination)}},
		{Key: []byte("incomplete_dir"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte(incomplete)}},
		{Key: []byte("name"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte("Example")}},
		{Key: []byte("paused"), Value: bencode.Value{Kind: bencode.Int, Int: paused}},
	}}
	raw, err := bencode.Encode(v)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// sourceDir is a staged config the pinned image wrote: settings.json in the daemon's
// own kebab-case spelling, one resume file and the .torrent beside it.
func sourceDir(t *testing.T, destination, incomplete string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, settingsRel), settingsJSON(t, `{
		"download-dir": "/downloads",
		"incomplete-dir": "/downloads/incomplete",
		"incomplete-dir-enabled": true,
		"peer-port": 51413,
		"rpc-url": "/transmission/",
		"rpc-authentication-required": true
	}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, resumeRel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, resumeRel, "abc.resume"), resumeBytes(t, destination, incomplete, 0), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, torrentsRel), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, torrentsRel, "abc.torrent"), []byte("d4:infod4:name7:Exampleee"), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

func readResume(t *testing.T, dir string) *bencode.Value {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, resumeRel, "abc.resume"))
	if err != nil {
		t.Fatal(err)
	}
	v, err := bencode.Decode(raw)
	if err != nil {
		t.Fatalf("decode resume: %v", err)
	}
	return &v
}

func resumeString(v *bencode.Value, key string) string {
	f := v.Lookup(key)
	if f == nil || f.Kind != bencode.String {
		return ""
	}
	return string(f.Bytes)
}

// The two settings and every resume path move through the plan, nothing else in either
// file changes, and Check writes nothing.
func TestTheStoredPathsMoveAndNothingElseDoes(t *testing.T) {
	dir := sourceDir(t, "/downloads/Film", "/downloads/incomplete")
	beforeSettings, err := os.ReadFile(filepath.Join(dir, settingsRel))
	if err != nil {
		t.Fatal(err)
	}
	beforeResume, err := os.ReadFile(filepath.Join(dir, resumeRel, "abc.resume"))
	if err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "transmission", Dir: dir, Plan: testPlan()}
	r := rewriter{}

	rep, err := r.Check(t.Context(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Uncovered) != 0 {
		t.Fatalf("uncovered = %v, want none", rep.Uncovered)
	}
	if len(rep.Changes) != 4 {
		t.Fatalf("changes = %v, want the two settings and the two resume paths", rep.Changes)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, settingsRel)); !bytes.Equal(after, beforeSettings) {
		t.Fatal("Check wrote settings.json")
	}
	if after, _ := os.ReadFile(filepath.Join(dir, resumeRel, "abc.resume")); !bytes.Equal(after, beforeResume) {
		t.Fatal("Check wrote the resume file")
	}

	if _, err := r.Write(t.Context(), in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	fields, err := parseSettings(mustRead(t, filepath.Join(dir, settingsRel)))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"download-dir":   "/data/downloads",
		"incomplete-dir": "/data/downloads/incomplete",
	} {
		if got, _ := stringValue(fields[key]); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	// The login is not this package's: the init container turns it off, and a rewrite
	// that did so here would be a settings change the plan never showed.
	if string(fields["rpc-authentication-required"]) != "true" {
		t.Errorf("rpc-authentication-required = %s, want the source's true", fields["rpc-authentication-required"])
	}
	v := readResume(t, dir)
	if got := resumeString(v, "destination"); got != "/data/downloads/Film" {
		t.Errorf("resume destination = %q, want /data/downloads/Film", got)
	}
	if got := resumeString(v, "incomplete_dir"); got != "/data/downloads/incomplete" {
		t.Errorf("resume incomplete_dir = %q, want /data/downloads/incomplete", got)
	}
	if got := resumeString(v, "name"); got != "Example" {
		t.Errorf("resume name = %q, want the source's Example", got)
	}
	if f := v.Lookup("paused"); f == nil || f.Int != 0 {
		t.Errorf("paused = %v, want the source's 0", f)
	}
	if f := v.Lookup("added_date"); f == nil || f.Int != 1700000000 {
		t.Errorf("added_date = %v, want the source's 1700000000", f)
	}
}

// A rehearsal's torrents come out paused: the lock closes the pod's egress, and one
// that starts would announce the moment the gate opens.
func TestARehearsalPausesEveryTorrent(t *testing.T) {
	dir := sourceDir(t, "/downloads/Film", "/downloads/incomplete")
	in := rewrite.Input{App: "transmission", Dir: dir, Plan: testPlan(), Rehearsal: true}
	r := rewriter{}
	rep, err := r.Check(t.Context(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if rep.Stopped != 1 {
		t.Fatalf("Check stopped %d torrents, want 1", rep.Stopped)
	}
	if f := readResume(t, dir).Lookup("paused"); f == nil || f.Int != 0 {
		t.Fatal("Check paused a torrent; only Write may")
	}
	rep, err = r.Write(t.Context(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	if rep.Stopped != 1 {
		t.Fatalf("Write stopped %d torrents, want 1", rep.Stopped)
	}
	if f := readResume(t, dir).Lookup("paused"); f == nil || f.Int != 1 {
		t.Fatalf("paused = %v, want 1", f)
	}
}

// A path no rule covers is a gap the whole run refuses on, and Write leaves the tree
// as Check found it.
func TestAnUncoveredPathStopsTheWrite(t *testing.T) {
	dir := sourceDir(t, "/elsewhere/Film", "/downloads/incomplete")
	before, err := os.ReadFile(filepath.Join(dir, resumeRel, "abc.resume"))
	if err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "transmission", Dir: dir, Plan: testPlan()}
	r := rewriter{}
	rep, err := r.Check(t.Context(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Uncovered) != 1 || rep.Uncovered[0].Path != "/elsewhere/Film" {
		t.Fatalf("uncovered = %v, want /elsewhere/Film", rep.Uncovered)
	}
	var gaps *plan.UncoveredError
	if _, err := r.Write(t.Context(), in); !errors.As(err, &gaps) {
		t.Fatalf("Write = %v, want an UncoveredError", err)
	}
	if after, _ := os.ReadFile(filepath.Join(dir, resumeRel, "abc.resume")); !bytes.Equal(after, before) {
		t.Fatal("a refused Write changed the resume file")
	}
	if fields, _ := parseSettings(mustRead(t, filepath.Join(dir, settingsRel))); string(fields["download-dir"]) != `"/downloads"` {
		t.Fatalf("a refused Write changed download-dir to %s", fields["download-dir"])
	}
}

// 4.1.4 writes kebab-case by default and reads snake_case too; a source that chose the
// newer spelling is rewritten in it rather than given a second key of the same name.
func TestTheSnakeCaseSpellingMovesToo(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, settingsRel), []byte(`{"download_dir":"/downloads","incomplete_dir":"/downloads/inc"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "transmission", Dir: dir, Plan: testPlan()}
	if _, err := (rewriter{}).Write(t.Context(), in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	fields, err := parseSettings(mustRead(t, filepath.Join(dir, settingsRel)))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"download_dir":   "/data/downloads",
		"incomplete_dir": "/data/downloads/inc",
	} {
		if got, _ := stringValue(fields[key]); got != want {
			t.Errorf("%s = %q, want %q", key, got, want)
		}
	}
	if _, ok := fields["download-dir"]; ok {
		t.Error("the run added a kebab-case key beside the file's own")
	}
}

// The source's peer port is read from its own settings, and an absent one is no
// number to keep.
func TestPeerPortComesFromTheSource(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, settingsRel), []byte(`{"peer-port": 51413}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if port, ok := PeerPort(dir); !ok || port != 51413 {
		t.Fatalf("PeerPort = %d (%v), want 51413", port, ok)
	}
	if err := os.WriteFile(filepath.Join(dir, settingsRel), []byte(`{"rpc-port": 9091}`), 0o600); err != nil {
		t.Fatal(err)
	}
	if port, ok := PeerPort(dir); ok {
		t.Fatalf("PeerPort = %d, want no port when the file names none", port)
	}
}

// A config with no settings.json is not a Transmission source box can rewrite.
func TestNoSettingsIsRefusedByName(t *testing.T) {
	in := rewrite.Input{App: "transmission", Dir: t.TempDir(), Plan: testPlan()}
	if _, err := (rewriter{}).Check(t.Context(), in); err == nil || !bytes.Contains([]byte(err.Error()), []byte(settingsRel)) {
		t.Fatalf("Check = %v, want a refusal naming %s", err, settingsRel)
	}
}

func mustRead(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// writeSettings writes one settings.json, which is all a source that stored a path this
// package has to decide about needs.
func writeSettings(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, settingsRel), settingsJSON(t, body), 0o600); err != nil {
		t.Fatal(err)
	}
	return dir
}

// The watch directory is where a person drops a .torrent, so it is their data and
// moves with the downloads tree: a migrated client watching the source's folder
// instead loads nothing, and the folder is empty because nothing writes there.
func TestTheWatchDirectoryMovesWithTheDownloads(t *testing.T) {
	dir := writeSettings(t, `{
		"download-dir": "/downloads",
		"watch-dir": "/downloads/watch",
		"watch-dir-enabled": true,
		"trash-original-torrent-files": false
	}`)
	in := rewrite.Input{App: "transmission", Dir: dir, Plan: testPlan()}
	rep, err := (rewriter{}).Write(t.Context(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	fields, err := parseSettings(mustRead(t, filepath.Join(dir, settingsRel)))
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := stringValue(fields["watch-dir"]); got != "/data/downloads/watch" {
		t.Errorf("watch-dir = %q, want /data/downloads/watch", got)
	}
	if string(fields["watch-dir-enabled"]) != "true" {
		t.Errorf("watch-dir-enabled = %s, want the source's true", fields["watch-dir-enabled"])
	}
	var named bool
	for _, c := range rep.Changes {
		if c.Where == "watch-dir" {
			named = true
		}
	}
	if !named {
		t.Errorf("the plan does not name watch-dir: %v", rep.Changes)
	}
}

// A hook's script is the source image's, and a pidfile is the source daemon's: the
// chart's image runs its hooks with no script and is the pod's one process, so both
// take the image's values and the plan says which script went.
func TestAHookAndItsPidfileAreTheImagesOwn(t *testing.T) {
	dir := writeSettings(t, `{
		"download-dir": "/downloads",
		"pidfile": "/var/run/transmission/transmission.pid",
		"script-torrent-done-enabled": true,
		"script-torrent-done-filename": "/usr/local/bin/transmission-postprocess.sh",
		"script-torrent-added-enabled": false,
		"script-torrent-added-filename": "",
		"script_torrent_done_seeding_filename": "/home/someone/bin/seeded.sh"
	}`)
	in := rewrite.Input{App: "transmission", Dir: dir, Plan: testPlan()}
	rep, err := (rewriter{}).Write(t.Context(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	fields, err := parseSettings(mustRead(t, filepath.Join(dir, settingsRel)))
	if err != nil {
		t.Fatal(err)
	}
	for key, want := range map[string]string{
		"pidfile":                              `""`,
		"script-torrent-done-filename":         `""`,
		"script-torrent-done-enabled":          "false",
		"script_torrent_done_seeding_filename": `""`,
		"script-torrent-added-filename":        `""`,
	} {
		if got := string(fields[key]); got != want {
			t.Errorf("%s = %s, want %s", key, got, want)
		}
	}
	notes := strings.Join(rep.Notes, "\n")
	for _, want := range []string{"/usr/local/bin/transmission-postprocess.sh", "/home/someone/bin/seeded.sh", "/var/run/transmission/transmission.pid"} {
		if !strings.Contains(notes, want) {
			t.Errorf("the plan does not say %s is the source's: %v", want, rep.Notes)
		}
	}
	// A second pass has nothing left to decide.
	rep2, err := (rewriter{}).Check(t.Context(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep2.Changes) != 0 {
		t.Errorf("after Write, Check still reports %v", rep2.Changes)
	}
}
