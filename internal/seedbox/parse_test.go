package seedbox

import (
	"github.com/swizzin/s5n/internal/say"
	"strings"
	"testing"
)

func TestParseErrorsKeepControlCharactersOffTheTerminal(t *testing.T) {
	cases := map[string]struct {
		body   string
		errors bool
	}{
		"app name":  {"apps:\n  \"\\e]0;PWNED\\a\\e[2J\": {enabled: true}\n", false},
		"yaml tag":  {"a: !!int \"\\e]0;PWNED\\a\\e[2J\"\n", true},
		"dup key":   {"\"\\e[2J\": 1\n\"\\e[2J\": 2\n", true},
		"bad alias": {"a: *\x1b[2J\n", true},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			f := newMoveFixture(t)
			ownedWrite(t, f.oldValues, tc.body, f.uid, f.gid)
			sb, err := Load(f.oldGrant, f.oldValues)
			if err == nil {
				_, err = sb.Merge()
			}
			if err == nil && tc.errors {
				t.Fatal("expected an error naming the file text")
			}
			if err == nil {
				return
			}
			if strings.ContainsRune(err.Error(), 0x1b) {
				t.Fatalf("raw escape in error: %q", err.Error())
			}
			var b strings.Builder
			(&say.Plain{W: &b}).Error(err)
			if strings.ContainsRune(b.String(), 0x1b) {
				t.Fatalf("raw escape reached the terminal: %q", b.String())
			}
		})
	}
}
