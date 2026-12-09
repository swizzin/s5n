package main

import (
	"strings"
	"testing"
)

// --mount takes <name>=<host directory>, cleans the path, and an empty directory is how
// a mount is dropped. A name the pod cannot carry is refused while the flags are read.
func TestMountFlag(t *testing.T) {
	var m mountFlag
	if err := m.Set("hdd=/mnt/array/media/"); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got := m.values["hdd"]; got != "/mnt/array/media" {
		t.Errorf("hdd = %q, want the cleaned path", got)
	}
	if got := m.String(); got != "hdd=/mnt/array/media" {
		t.Errorf("String() = %q, want the answer typed back", got)
	}
	if err := m.Set("hdd="); err != nil {
		t.Fatalf("Set: %v", err)
	}
	if got, ok := m.values["hdd"]; !ok || got != "" {
		t.Errorf("hdd = %q (present %v), want an empty path that drops it", got, ok)
	}
	if !m.given() {
		t.Error("a flag that was passed is not said to be given")
	}

	for _, tc := range []struct{ value, want string }{
		{"hdd", "takes <name>=<host directory>"},
		{"HDD=/mnt/hdd", "lowercase letters, digits and dashes"},
		{"media=/mnt/hdd", "one of the data contract's directories"},
		{"hdd=relative/path", "give an absolute path"},
	} {
		var bad mountFlag
		err := bad.Set(tc.value)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("Set(%q) error = %v, want %q", tc.value, err, tc.want)
		}
	}
}
