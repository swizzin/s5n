package phpser

import (
	"fmt"
	"strings"
	"testing"
)

func serString(s string) string { return fmt.Sprintf(`s:%d:"%s";`, len(s), s) }
func serInt(n int) string       { return fmt.Sprintf("i:%d;", n) }

// TestWalkRewritesAStringAndItsLength: PHP reads the byte count, so a path that grew
// or shrank and kept its old length is a settings file PHP cannot read.
func TestWalkRewritesAStringAndItsLength(t *testing.T) {
	in := `a:2:{` + serString("path") + serString("/home/u/torrents") + serString("count") + serInt(5) + `}`
	out, changed, err := Walk([]byte(in), func(s string) (string, bool) {
		if s == "/home/u/torrents" {
			return "/data/downloads", true
		}
		return s, false
	})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("Walk reported no change")
	}
	want := `a:2:{` + serString("path") + serString("/data/downloads") + serString("count") + serInt(5) + `}`
	if string(out) != want {
		t.Fatalf("Walk wrote\n%s\nwant\n%s", out, want)
	}
}

// TestWalkBytesUntouched: an unchanged document is returned as the same bytes, not
// re-encoded, so a file with a spelling this package would normalise stays as PHP
// wrote it.
func TestWalkBytesUntouched(t *testing.T) {
	in := `a:1:{` + serString("n") + `d:1.50;}`
	out, changed, err := Walk([]byte(in), func(s string) (string, bool) { return s, false })
	if err != nil || changed {
		t.Fatalf("Walk = %q, %v, %v", out, changed, err)
	}
	if string(out) != in {
		t.Fatalf("Walk rewrote an unchanged document:\n%s", out)
	}
}

// TestWalkNestedObjectsAndArrays: ruTorrent stores a plugin's settings as an array of
// objects, and a path below both has to be found.
func TestWalkNestedObjectsAndArrays(t *testing.T) {
	class := "stdClass"
	in := `a:1:{` + serString("plugin") + `O:8:"` + class + `":1:{` + serString("dir") + serString("/srv/rutorrent/share") + `}}`
	out, changed, err := Walk([]byte(in), func(s string) (string, bool) {
		if s == "/srv/rutorrent/share" {
			return "/config/rutorrent/share", true
		}
		return s, false
	})
	if err != nil || !changed {
		t.Fatalf("Walk changed=%v err=%v", changed, err)
	}
	want := `a:1:{` + serString("plugin") + `O:8:"` + class + `":1:{` + serString("dir") + serString("/config/rutorrent/share") + `}}`
	if string(out) != want {
		t.Fatalf("Walk wrote\n%s\nwant\n%s", out, want)
	}
}

func TestWalkRefusesWhatItCannotWalk(t *testing.T) {
	for _, tc := range []struct{ name, in, want string }{
		{"reference", `a:1:{i:0;R:1;}`, "references"},
		{"custom", `C:3:"Foo":0:{}`, "references"},
		{"enum", `E:7:"Foo:Bar";`, "references"},
		{"truncated", `a:1:{` + serString("a"), "truncated"},
		{"bad length", `s:99:"short";`, "runs past"},
		{"wrong length", `s:3:"abcd";`, "disagrees"},
		{"trailing", serString("a") + "x", "trailing"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, _, err := Walk([]byte(tc.in), nil); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Walk(%q) = %v, want one naming %q", tc.in, err, tc.want)
			}
		})
	}
}
