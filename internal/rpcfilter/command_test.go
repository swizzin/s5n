package rpcfilter

import (
	"strings"
	"testing"
)

// TestReadCommandFollowsRTorrentsGrammar pins the reader to rTorrent's own
// argument grammar (rpc/parse.cc:117-168 at v0.16.29): ',' separates arguments,
// ';' ends the command, a quote or a backslash escapes what follows, and an
// empty argument list is one empty argument. A loader's extra argument is a
// command string, so what this reader refuses is exactly what could run.
func TestReadCommandFollowsRTorrentsGrammar(t *testing.T) {
	for _, tc := range []struct {
		name string
		in   string
		args []string
	}{
		{"a bare getter", "d.name=", []string{""}},
		{"a getter with a literal", "d.custom=tags", []string{"tags"}},
		{"a quoted value with a space", `d.custom1.set="my label"`, []string{"my label"}},
		{"a quoted value with an escaped quote", `d.custom1.set="a\"b"`, []string{`a"b`}},
		{"an escaped comma", `d.custom1.set=a\,b`, []string{"a,b"}},
		{"a quoted comma", `d.custom1.set="a,b"`, []string{"a,b"}},
		{"a path", `d.directory_base.set="/data/downloads/tv"`, []string{"/data/downloads/tv"}},
		{"a trailing comma leaves one empty argument", "d.name=,", []string{"", ""}},
		// pyrosimple's tracker field, torrent/engine.py:423 at 2.14.2.
		{"a nested multicall", "t.multicall=,t.url=,t.is_enabled=", []string{"", "t.url=", "t.is_enabled="}},
		// go-rtorrent writes every value quoted, rtorrent.go:211-216 at v1.13.0.
		{"go-rtorrent's label", `d.custom1.set="tv"`, []string{"tv"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c, err := readCommand(tc.in)
			if err != nil {
				t.Fatalf("readCommand(%q): %v", tc.in, err)
			}
			if got, want := strings.Join(c.args, "\x00"), strings.Join(tc.args, "\x00"); got != want {
				t.Errorf("args = %q, want %q", c.args, tc.args)
			}
		})
	}
}

// TestReadCommandRefusesWhatWouldRunMore is why the reader exists: each input
// here is a string rTorrent would evaluate, expand or continue, and each must be
// refused before a decision is taken about the request.
func TestReadCommandRefusesWhatWouldRunMore(t *testing.T) {
	for _, tc := range []struct{ name, in string }{
		{"a variable reference", "d.custom1.set=$execute=cat,/etc/passwd"},
		{"a variable reference mid-value", "d.custom1.set=tv$execute.capture=cat"},
		{"a variable reference in quotes", `d.custom1.set="$execute=cat"`},
		{"a second command", "d.custom1.set=tv;execute=cat,/etc/passwd"},
		{"a second command after a quoted value", `d.custom1.set="tv";execute=cat`},
		{"a block", "d.custom1.set={a=1}"},
		{"a function reference", "view.filter=,main,(false)"},
		{"unquoted junk after a value", "d.custom1.set=my label"},
		{"an unterminated quote", `d.custom1.set="tv`},
		{"a trailing escape", `d.custom1.set=tv\`},
		{"no equals sign", "d.custom1.set"},
		{"a name that starts with a digit", "1d.name="},
		{"a name longer than a command name may be", strings.Repeat("d", maxCommandName+1) + "="},
		{"an empty string", ""},
		{"a newline", "d.custom1.set=tv\nx=1"},
		{"a NUL", "d.custom1.set=tv\x00x=1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if c, err := readCommand(tc.in); err == nil {
				t.Fatalf("readCommand(%q) accepted it as %q", tc.in, c.args)
			}
		})
	}
}

// FuzzReadCommand proves the reader answers with a command or an error for any
// bytes: a panic here would take the pod down from one request.
func FuzzReadCommand(f *testing.F) {
	for _, seed := range []string{
		"d.name=",
		`d.custom1.set="tv"`,
		"t.multicall=,t.url=,t.is_enabled=",
		"$x=1",
		`a="\`,
	} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, in string) {
		c, err := readCommand(in)
		if err != nil {
			return
		}
		if len(c.args) == 0 {
			t.Fatalf("readCommand(%q) returned a command with no arguments", in)
		}
		for _, a := range c.args {
			if strings.ContainsRune(a, '$') {
				t.Fatalf("readCommand(%q) let a value through that rTorrent would expand", in)
			}
		}
	})
}
