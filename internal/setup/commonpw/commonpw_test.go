package commonpw

import (
	"strings"
	"testing"
)

// The embedded file is the whole list: a build that lost it would accept every
// password, which is the failure the list exists to prevent.
func TestTheListIsTheWholeFile(t *testing.T) {
	if got, want := Len(), 10000; got != want {
		t.Fatalf("the list holds %d passwords, want %d", got, want)
	}
}

// The list is compared without case, because it carries both: entry 810 is
// "PASSWORD" and entry 2 is "password".
func TestTheListIgnoresCase(t *testing.T) {
	for _, password := range []string{"password", "PASSWORD", "PassWord", "123qweasdzxc"} {
		if !Is(password) {
			t.Errorf("%q is on the list and was accepted", password)
		}
	}
	if Is("a much longer passphrase") {
		t.Error("a password nobody has used was reported as common")
	}
	if Is("") {
		t.Error("the empty password was reported as common")
	}
}

// Every entry is a password box could have been given: no whitespace, nothing
// empty, nothing huge, and each one found by its own spelling.
func TestEveryEntryIsOnePassword(t *testing.T) {
	for i, line := range strings.Split(strings.TrimSpace(list), "\n") {
		if line == "" {
			t.Fatalf("line %d is empty", i+1)
		}
		if strings.ContainsAny(line, " \t\r") {
			t.Fatalf("line %d holds whitespace: %q", i+1, line)
		}
		if len(line) > 64 {
			t.Fatalf("line %d is %d bytes, longer than 64", i+1, len(line))
		}
		if !Is(line) {
			t.Fatalf("line %d (%q) is in the file and not in the set", i+1, line)
		}
	}
}
