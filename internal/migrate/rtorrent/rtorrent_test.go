package rtorrent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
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
			"rtorrent": {Paths: []plan.PathRule{
				{From: "/config", To: "/config"},
				{From: "/home/u/torrents", To: "/data/downloads"},
				{From: "/home/u/.sessions", To: "/config/sessions"},
				{From: "/home/u/rwatch", To: "/data/downloads/watch"},
			}},
		},
	}
}

func write(t *testing.T, dir, name, body string) {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, dir, name string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func run(t *testing.T, dir string, rehearsal bool) (rewrite.Report, error) {
	t.Helper()
	in := rewrite.Input{App: "rtorrent", Dir: dir, Plan: testPlan(), Rehearsal: rehearsal}
	return rewriter{}.Write(context.Background(), in)
}

const sourceRC = `# swizzin's own rc
directory.default.set = /home/u/torrents/rtorrent
network.port_range.set = 50000-51500
network.port_random.set = yes
session.path.set = /home/u/.sessions/
network.scgi.open_local = /var/run/u/.rtorrent.sock
execute.nothrow = chmod,777,/var/run/u/.rtorrent.sock
execute2 = chmod,"g+w,o=",/var/run/u/.rtorrent.sock
schedule2 = chmod_scgi_socket, 0, 0, "execute2=chmod,\"g+w,o=\",/var/run/u/.rtorrent.sock"
schedule2 = watch_directory,5,5,load.start=/home/u/rwatch/*.torrent
execute = {sh,-c,/usr/bin/php /srv/rutorrent/php/initplugins.php u &}
max_peers = 100
dht = auto
encryption = allow_incoming,try_outgoing,enable_retry
`

// TestPeerPortReadsTheRcRange: the source's peers dial the first number of the range its
// rc set, under either the 0.16 name or the one an older rc holds.
func TestPeerPortReadsTheRcRange(t *testing.T) {
	for _, tc := range []struct {
		name, file, body string
		want             int
		wantOK           bool
	}{
		{name: "0.16's canonical name", file: rcRel, body: "network.listen.port.range.set = 30042-30051\n", want: 30042, wantOK: true},
		{name: "swizzin's old name", file: rcRel, body: "network.port_range.set = 50000-51500\n", want: 50000, wantOK: true},
		{name: "a dotfile", file: rcDotRel, body: "# mine\nport_range.set = 51000-51100\n", want: 51000, wantOK: true},
		{name: "commented out", file: rcRel, body: "# network.listen.port.range.set = 30042-30051\n", wantOK: false},
		{name: "none", file: rcRel, body: "throttle.max_peers.normal.set = 100\n", wantOK: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, tc.file, tc.body)
			got, ok := PeerPort(dir)
			if got != tc.want || ok != tc.wantOK {
				t.Errorf("PeerPort = %d, %v; want %d, %v", got, ok, tc.want, tc.wantOK)
			}
		})
	}
}

// TestRCTranslation: the person's settings survive with 0.16's names, the paths move,
// and the keys the chart's rc owns are gone rather than left as dead settings.
func TestRCTranslation(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, rcRel, sourceRC)
	rep, err := run(t, dir, false)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if len(rep.Uncovered) != 0 {
		t.Fatalf("uncovered: %v", rep.Uncovered)
	}
	out := read(t, dir, rcRel)
	for _, want := range []string{
		"schedule = watch_directory,5,5,load.start=/data/downloads/watch/*.torrent",
		"throttle.max_peers.normal.set = 100",
		"dht.mode.set = auto",
		"encryption = allow_incoming,try_outgoing,enable_retry",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the rewritten rc has no %q:\n%s", want, out)
		}
	}
	for _, gone := range []string{
		"directory.default.set =", "session.path.set =", "network.scgi.open_local =",
		"execute.nothrow =", "execute2", "schedule2", "network.port_range", "network.port_random",
		"initplugins.php",
		"network.listen.port.range.set", "network.listen.port.random.set",
	} {
		if strings.Contains(out, gone) {
			t.Errorf("the rewritten rc still holds %q:\n%s", gone, out)
		}
	}
	if len(rep.Changes) == 0 {
		t.Fatal("the report names no change")
	}
}

// TestDotRCIsWrittenAsRtorrentRC: the chart imports /config/rtorrent.rc, so a source's
// own filename must not leave the person's settings unread.
func TestDotRCIsWrittenAsRtorrentRC(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, rcDotRel, "# mine\nthrottle.max_peers.normal.set = 42\n")
	if _, err := run(t, dir, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	if got := read(t, dir, rcRel); !strings.Contains(got, "42") {
		t.Fatalf("rtorrent.rc has no seeded setting:\n%s", got)
	}
}

// TestDotSessionsAreWrittenUnderTheChartsName: a source that kept its session files in
// ~/.sessions has no sessions/ directory, which the chart creates only when the daemon
// starts, so the rewrite makes it rather than stopping the migration on a missing one.
func TestDotSessionsAreWrittenUnderTheChartsName(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, rcRel, "# mine\nsession.path.set = /home/u/.sessions\n")
	dot := filepath.Join(dir, dotSessionsRel)
	if err := os.MkdirAll(dot, 0o755); err != nil {
		t.Fatal(err)
	}
	sessionTorrentIn(t, dot, "abc.torrent", 1)
	if _, err := os.Stat(filepath.Join(dir, sessionsRel)); err == nil {
		t.Fatalf("%s is there before the rewrite: not the shape a ~/.sessions source has", sessionsRel)
	}
	if _, err := run(t, dir, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	v := decodeSession(t, dir, "abc.torrent")
	if got := benchString(v, "directory"); got != "/data/downloads/Show" {
		t.Fatalf("directory = %q, want the box's download path", got)
	}
}

// TestEverySessionFileIsCarried: the chart reads sessions/, and rTorrent keeps a
// torrent's metainfo and its two resume files apart, so a file whose bytes this package
// does not move is written there too: without the metainfo the box has no torrent at all.
func TestEverySessionFileIsCarried(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, rcRel, "# mine\n")
	dot := filepath.Join(dir, dotSessionsRel)
	if err := os.MkdirAll(dot, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, dot, "abc.torrent", "d4:infod4:name4:Showee")
	sessionTorrentIn(t, dot, "abc.torrent.libtorrent_resume", 1)
	sessionTorrentIn(t, dot, "abc.torrent.rtorrent", 1)
	if _, err := run(t, dir, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	for _, name := range []string{"abc.torrent", "abc.torrent.libtorrent_resume", "abc.torrent.rtorrent"} {
		if _, err := os.Stat(filepath.Join(dir, sessionsRel, name)); err != nil {
			t.Fatalf("%s is not in %s: %v", name, sessionsRel, err)
		}
	}
	if got := read(t, dir, filepath.Join(sessionsRel, "abc.torrent")); got != "d4:infod4:name4:Showee" {
		t.Fatalf("the metainfo came back as %q, want its own bytes", got)
	}
}

func sessionTorrent(t *testing.T, dir, name string, state int64) {
	t.Helper()
	sessionTorrentIn(t, filepath.Join(dir, sessionsRel), name, state)
}

// sessionTorrentIn writes one session file into the directory a source kept it in.
func sessionTorrentIn(t *testing.T, where, name string, state int64) {
	t.Helper()
	v := bencode.Value{Kind: bencode.Dict, Dict: []bencode.Field{
		{Key: []byte("info"), Value: bencode.Value{Kind: bencode.Dict, Dict: []bencode.Field{
			{Key: []byte("name"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte("Show")}},
		}}},
		{Key: []byte("rtorrent"), Value: bencode.Value{Kind: bencode.Dict, Dict: []bencode.Field{
			{Key: []byte("custom1"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte("tv")}},
			{Key: []byte("directory"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte("/home/u/torrents/Show")}},
			{Key: []byte("state"), Value: bencode.Value{Kind: bencode.Int, Int: state}},
			{Key: []byte("tied_to_file"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte("/home/u/rwatch/show.torrent")}},
		}}},
	}}
	raw, err := bencode.Encode(v)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(where, name), raw, 0o600); err != nil {
		t.Fatal(err)
	}
}

func decodeSession(t *testing.T, dir, name string) *bencode.Value {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, sessionsRel, name))
	if err != nil {
		t.Fatal(err)
	}
	v, err := bencode.Decode(raw)
	if err != nil {
		t.Fatalf("decode %s: %v", name, err)
	}
	return &v
}

func benchString(v *bencode.Value, key string) string {
	rt := v.Lookup("rtorrent")
	if rt == nil {
		return ""
	}
	f := rt.Lookup(key)
	if f == nil || f.Kind != bencode.String {
		return ""
	}
	return string(f.Bytes)
}

// TestSessionDirectoryMoves: the per-torrent directory and its tied file move through
// the plan, and a key that is not a path (custom1's label) is untouched.
func TestSessionDirectoryMoves(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, rcRel, "# mine\n")
	if err := os.MkdirAll(filepath.Join(dir, sessionsRel), 0o755); err != nil {
		t.Fatal(err)
	}
	sessionTorrent(t, dir, "abc.torrent.rtorrent", 1)
	if _, err := run(t, dir, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	v := decodeSession(t, dir, "abc.torrent.rtorrent")
	if got := benchString(v, "directory"); got != "/data/downloads/Show" {
		t.Fatalf("directory = %q, want the box's download path", got)
	}
	if got := benchString(v, "tied_to_file"); got != "/data/downloads/watch/show.torrent" {
		t.Fatalf("tied_to_file = %q, want it moved with its watch directory", got)
	}
	if got := benchString(v, "custom1"); got != "tv" {
		t.Fatalf("custom1 = %q, want the label untouched", got)
	}
}

// TestRehearsalStopsEveryTorrent: a rehearsal's copy must not announce or seed, so each
// session's d.state is written stopped and the report says how many.
func TestRehearsalStopsEveryTorrent(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, rcRel, "# mine\n")
	if err := os.MkdirAll(filepath.Join(dir, sessionsRel), 0o755); err != nil {
		t.Fatal(err)
	}
	sessionTorrent(t, dir, "abc.torrent", 1)
	sessionTorrent(t, dir, "abc.torrent.rtorrent", 1)
	rep, err := run(t, dir, true)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if rep.Stopped != 1 {
		t.Fatalf("Stopped = %d, want one torrent", rep.Stopped)
	}
	for _, name := range []string{"abc.torrent", "abc.torrent.rtorrent"} {
		v := decodeSession(t, dir, name)
		if got := v.Lookup("rtorrent").Lookup("state"); got == nil || got.Int != 0 {
			t.Fatalf("%s: state = %+v, want 0", name, got)
		}
	}
}

// TestRehearsalCountsATorrentOnce: a 0.16 session is three files and only the keys file
// carries d.state, so the count is per torrent, whatever file carries the state.
func TestRehearsalCountsATorrentOnce(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, rcRel, "# mine\n")
	sessions := filepath.Join(dir, sessionsRel)
	if err := os.MkdirAll(sessions, 0o755); err != nil {
		t.Fatal(err)
	}
	// What download_storer writes: the metainfo, the keys, libtorrent's resume.
	write(t, sessions, "abc.torrent", "d4:infod4:name4:Showee")
	write(t, sessions, "abc.torrent.libtorrent_resume", "d4:infod4:name4:Showee")
	sessionTorrentIn(t, sessions, "abc.torrent.rtorrent", 1)
	rep, err := run(t, dir, true)
	if err != nil {
		t.Fatalf("write: %v", err)
	}
	if rep.Stopped != 1 {
		t.Fatalf("Stopped = %d, want one torrent", rep.Stopped)
	}
	if got := decodeSession(t, dir, "abc.torrent.rtorrent").Lookup("rtorrent").Lookup("state"); got == nil || got.Int != 0 {
		t.Fatalf("abc.torrent.rtorrent: state = %+v, want 0", got)
	}
	if got := read(t, dir, filepath.Join(sessionsRel, "abc.torrent")); got != "d4:infod4:name4:Showee" {
		t.Fatalf("the metainfo came back as %q, want its own bytes", got)
	}
}

// TestDotSessionsIsRemovedFromTheStagedCopy: a source's ~/.sessions holds the same
// torrents the chart's sessions/ now carries, so the staged copy keeps one of them.
func TestDotSessionsIsRemovedFromTheStagedCopy(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, rcRel, "# mine\nsession.path.set = /home/u/.sessions\n")
	dot := filepath.Join(dir, dotSessionsRel)
	if err := os.MkdirAll(dot, 0o755); err != nil {
		t.Fatal(err)
	}
	sessionTorrentIn(t, dot, "abc.torrent.rtorrent", 1)
	if _, err := run(t, dir, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	if _, err := os.Stat(dot); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("%s is still beside the chart's %s: %v", dotSessionsRel, sessionsRel, err)
	}
	if _, err := os.Stat(filepath.Join(dir, sessionsRel, "abc.torrent.rtorrent")); err != nil {
		t.Fatalf("the session file is not under %s: %v", sessionsRel, err)
	}
}

// TestUncoveredPathBlocks: a torrent pointing at a directory no rule covers is a gap,
// not something to guess at, and Write writes nothing.
func TestUncoveredPathBlocks(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, rcRel, "schedule = watch_directory,5,5,load.start=/elsewhere/*.torrent\n")
	in := rewrite.Input{App: "rtorrent", Dir: dir, Plan: testPlan()}
	if _, err := (rewriter{}).Write(context.Background(), in); err == nil {
		t.Fatal("Write accepted an rc whose directory no rule covers")
	}
	if got := read(t, dir, rcRel); !strings.Contains(got, "/elsewhere") {
		t.Fatalf("Write changed a file it refused:\n%s", got)
	}
}

// TestAnExecuteLineRunsTheImagesPhp: a source names PHP at the path its own image keeps
// it, and Alpine's binary carries its version. The chart's image links
// /usr/local/bin/php for the plugin scripts, so a line left as the source wrote it runs
// nothing at all.
func TestAnExecuteLineRunsTheImagesPhp(t *testing.T) {
	for _, source := range []string{"/usr/bin/php", "/usr/bin/php7.4", "/usr/bin/php8.1", "/usr/bin/php84"} {
		t.Run(source, func(t *testing.T) {
			dir := t.TempDir()
			write(t, dir, rcRel, "# mine\nexecute.nothrow = "+source+",/config/scripts/event.php\n"+
				"execute = {"+source+",-q,/config/scripts/other.php}\n")
			rep, err := run(t, dir, false)
			if err != nil {
				t.Fatalf("write: %v", err)
			}
			if len(rep.Uncovered) != 0 {
				t.Fatalf("uncovered: %v", rep.Uncovered)
			}
			out := read(t, dir, rcRel)
			for _, want := range []string{
				"execute.nothrow = /usr/local/bin/php,/config/scripts/event.php",
				"execute = {/usr/local/bin/php,-q,/config/scripts/other.php}",
			} {
				if !strings.Contains(out, want) {
					t.Errorf("the rewritten rc has no %q:\n%s", want, out)
				}
			}
			if strings.Contains(out, source) {
				t.Errorf("the rewritten rc still runs the source's %s:\n%s", source, out)
			}
		})
	}
}

// TestAnExecuteLineTheImageCannotRunIsAGap: a line naming a program the chart's image
// does not have is one box cannot decide -- it would run nothing, or the wrong thing --
// so it is a gap naming the line, and Write writes nothing. A line a person's own script
// is on, or one the plan covers, is not a program path and is carried.
func TestAnExecuteLineTheImageCannotRunIsAGap(t *testing.T) {
	dir := t.TempDir()
	line := "execute = /usr/bin/screen,-dmS,rtorrent"
	write(t, dir, rcRel, "# mine\n"+line+"\nexecute.nothrow = /home/u/bin/mine.sh,/data/downloads\n")
	in := rewrite.Input{App: "rtorrent", Dir: dir, Plan: testPlan()}
	rep, err := (rewriter{}).Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Uncovered) != 1 || rep.Uncovered[0].Path != "/usr/bin/screen" {
		t.Fatalf("uncovered = %v, want the program the line runs", rep.Uncovered)
	}
	if got := rep.Uncovered[0].String(); !strings.Contains(got, line) {
		t.Fatalf("the gap does not name the line: %q", got)
	}
	if _, err := (rewriter{}).Write(context.Background(), in); err == nil {
		t.Fatal("Write accepted an execute line the image cannot run")
	}
	if got := read(t, dir, rcRel); !strings.Contains(got, line) {
		t.Fatalf("Write changed a file it refused:\n%s", got)
	}
	// A person's own script is not a program the image has to carry: it travels with
	// their tree, and box has no opinion about it.
	write(t, dir, rcRel, "# mine\nexecute.nothrow = /home/u/bin/mine.sh,/data/downloads\n")
	rep, err = (rewriter{}).Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Uncovered) != 0 {
		t.Fatalf("uncovered = %v, want none for a person's own script", rep.Uncovered)
	}
}

// TestRutorrentSettingsMove: the settings cache is PHP serialize(), so a rewritten path
// must carry its new byte length or PHP reads nothing.
func TestRutorrentSettingsMove(t *testing.T) {
	dir := t.TempDir()
	write(t, dir, rcRel, "# mine\n")
	value := `/home/u/torrents/Show`
	name := "rutorrent/share/users/u/settings/torrents.dat"
	write(t, dir, name, fmt.Sprintf(`a:2:{s:5:"label";s:2:"tv";s:3:"dir";s:%d:"%s";}`, len(value), value))
	if _, err := run(t, dir, false); err != nil {
		t.Fatalf("write: %v", err)
	}
	out := read(t, dir, name)
	want := `/data/downloads/Show`
	if !strings.Contains(out, fmt.Sprintf(`s:%d:"%s"`, len(want), want)) {
		t.Fatalf("the rewritten settings do not hold the new path and length:\n%s", out)
	}
}
