package pickle

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// source is the save path every fixture holds, and target is what a migration moves it
// to.
const (
	source = "/home/seed/downloads/tv"
	target = "/data/downloads/tv"
)

// fixtures are the files make_fixtures.py wrote: what Python 3 writes at protocols 0, 2
// and 4, and two hand-built Python 2 streams (see the script's header).
var fixtures = []string{
	"state-protocol0.bin",
	"state-protocol2.bin",
	"state-protocol4.bin",
	"state-py2-protocol0.bin",
	"state-py2-protocol2.bin",
}

func readFixture(t *testing.T, name string) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func move(path string) (string, bool) {
	if path == source {
		return target, true
	}
	return path, false
}

// TestRewriteMovesTheSavePathInEveryProtocol: the walker reads each fixture, changes the
// one literal a migration cares about, and leaves every other byte alone.
func TestRewriteMovesTheSavePathInEveryProtocol(t *testing.T) {
	for _, name := range fixtures {
		t.Run(name, func(t *testing.T) {
			in := readFixture(t, name)
			before, err := Strings(in)
			if err != nil {
				t.Fatalf("strings: %v", err)
			}
			if count(before, source) != 1 {
				t.Fatalf("the fixture holds %d copies of %s: %q", count(before, source), source, before)
			}
			out, err := Rewrite(in, move)
			if err != nil {
				t.Fatalf("rewrite: %v", err)
			}
			if bytes.Equal(out, in) {
				t.Fatal("the rewrite changed nothing")
			}
			after, err := Strings(out)
			if err != nil {
				t.Fatalf("strings of the rewrite: %v", err)
			}
			if count(after, target) != 1 || count(after, source) != 0 {
				t.Fatalf("the rewrite holds %q", after)
			}
			// Everything that is not the one literal is the same, in the same order.
			want := append([]string(nil), before...)
			for i := range want {
				if want[i] == source {
					want[i] = target
				}
			}
			if strings.Join(after, "\x00") != strings.Join(want, "\x00") {
				t.Fatalf("the rewrite changed another string:\n before %q\n after  %q", before, after)
			}
			if len(out) == len(in) && string(out) == string(in) {
				t.Fatal("the same bytes came back")
			}

			// A rewrite that moves nothing is the input, byte for byte.
			same, err := Rewrite(in, func(path string) (string, bool) { return path, false })
			if err != nil {
				t.Fatalf("no-op rewrite: %v", err)
			}
			if !bytes.Equal(same, in) {
				t.Fatal("a rewrite with nothing to do changed the file")
			}
		})
	}
}

// TestPythonReadsWhatThisPackageWrote is the proof the walker's stream is a pickle: the
// interpreter in this checkout loads the rewritten fixture and answers its save path.
func TestPythonReadsWhatThisPackageWrote(t *testing.T) {
	python, err := exec.LookPath("python3")
	if err != nil {
		t.Skip("python3 is not on PATH")
	}
	for _, name := range fixtures {
		t.Run(name, func(t *testing.T) {
			out, err := Rewrite(readFixture(t, name), move)
			if err != nil {
				t.Fatalf("rewrite: %v", err)
			}
			cmd := exec.Command(python, filepath.Join("testdata", "read_back.py"))
			cmd.Stdin = bytes.NewReader(out)
			var stderr bytes.Buffer
			cmd.Stderr = &stderr
			stdout, err := cmd.Output()
			if err != nil {
				t.Fatalf("python refused the rewrite: %v\n%s", err, stderr.String())
			}
			if got := strings.TrimSpace(string(stdout)); got != target {
				t.Fatalf("python read save_path %q, want %q", got, target)
			}
		})
	}
}

func TestRewriteRefusesWhatItCannotWalk(t *testing.T) {
	cases := map[string][]byte{
		"an unknown opcode":  {0xff, '.'},
		"no STOP":            {'N'},
		"a truncated count":  {'U', 5, 'a', 'b', '.', 0},
		"a tail":             {'N', '.', 'N'},
		"an unquoted STRING": {'S', 'a', '\n', '.'},
		"a bad escape":       {'S', '\\', 'q', '\n', '.'},
		"a lone surrogate":   {'V', '\\', 'u', 'd', '8', '0', '0', '\n', '.'},
	}
	for name, in := range cases {
		if _, err := Rewrite(in, move); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}

// TestRewriteLeavesBytesAlone: a Python 3 bytes object is not a path, so a value that
// looks like one is not rewritten.
func TestRewriteLeavesBytesAlone(t *testing.T) {
	// PROTO 2, BINBYTES "/x" (a Python 3 bytes object), STOP.
	stream := []byte{opProto, 2, opBinBytes, 2, 0, 0, 0, '/', 'x', opStop}
	out, err := Rewrite(stream, func(path string) (string, bool) { return target, true })
	if err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if !bytes.Equal(out, stream) {
		t.Fatalf("a bytes literal was rewritten:\n%q", out)
	}
}

func FuzzRewrite(f *testing.F) {
	for _, name := range fixtures {
		raw, err := os.ReadFile(filepath.Join("testdata", name))
		if err != nil {
			f.Fatal(err)
		}
		f.Add(raw)
	}
	f.Add([]byte{'N', '.'})
	f.Fuzz(func(t *testing.T, in []byte) {
		out, err := Rewrite(in, move)
		if err != nil {
			return
		}
		// Whatever this package wrote must walk: a refused input is fine, a stream it
		// produced and cannot read is the bug.
		if _, err := Strings(out); err != nil {
			t.Fatalf("the rewrite does not walk: %v\nin  %q\nout %q", err, in, out)
		}
	})
}

func count(list []string, want string) int {
	n := 0
	for _, value := range list {
		if value == want {
			n++
		}
	}
	return n
}

// TestSetBoolAfterStopsEveryTorrent: the state's paused attribute is the one Deluge reads
// when it loads a torrent, and a rehearsal must leave every torrent stopped.
func TestSetBoolAfterStopsEveryTorrent(t *testing.T) {
	for _, name := range fixtures {
		t.Run(name, func(t *testing.T) {
			in := readFixture(t, name)
			out, changed, err := SetBoolAfter(in, "paused", true)
			if err != nil {
				t.Fatalf("set paused: %v", err)
			}
			if changed != 1 {
				t.Fatalf("changed %d paused attributes, want the one", changed)
			}
			if _, again, err := SetBoolAfter(out, "paused", true); err != nil || again != 0 {
				t.Fatalf("second run: %v (changed %d)", err, again)
			}
		})
	}
}

// A key this package cannot read is refused: a rehearsal either stops every torrent or
// writes nothing.
func TestSetBoolAfterRefusesANonBoolean(t *testing.T) {
	// PROTO 2, BINUNICODE "paused", BINPUT 0, BINUNICODE "x", STOP.
	stream := []byte{opProto, 2, opBinUnicode, 6, 0, 0, 0, 'p', 'a', 'u', 's', 'e', 'd', opBinPut, 0, opBinUnicode, 1, 0, 0, 0, 'x', opStop}
	if _, _, err := SetBoolAfter(stream, "paused", true); err == nil {
		t.Fatal("a string value was accepted as a boolean")
	}
}
