package hostguard

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// The record says the fact and when box found it, and clearing it is the run
// that wrote the table.
func TestTheCannotFilterRecordRoundTripsAndClears(t *testing.T) {
	path := filepath.Join(t.TempDir(), "state", "guard-state")
	if _, found, err := ReadCannotFilter(path); found || err != nil {
		t.Fatalf("an absent record read as found %v, %v", found, err)
	}
	at := time.Date(2026, 12, 7, 3, 14, 0, 0, time.UTC)
	if err := WriteCannotFilter(path, at); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if mode := info.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode = %o, want 600", mode)
	}
	got, found, err := ReadCannotFilter(path)
	if err != nil || !found {
		t.Fatalf("ReadCannotFilter = %+v, %v, %v", got, found, err)
	}
	if !got.At.Equal(at) {
		t.Errorf("found = %v, want %v", got.At, at)
	}
	if err := ClearCannotFilter(path); err != nil {
		t.Fatal(err)
	}
	if _, found, err := ReadCannotFilter(path); found || err != nil {
		t.Errorf("after clearing, found %v, %v", found, err)
	}
	// Clearing a record that is not there is not a failure.
	if err := ClearCannotFilter(path); err != nil {
		t.Errorf("clearing an absent record = %v", err)
	}
}

// A file box did not write is still the fact, and its error says why a later run
// cannot read it.
func TestACorruptCannotFilterRecordIsStillTheFact(t *testing.T) {
	path := filepath.Join(t.TempDir(), "guard-state")
	if err := os.WriteFile(path, []byte("found: yesterday\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, found, err := ReadCannotFilter(path); !found || err == nil {
		t.Fatalf("found %v, err %v, want found with a parse error", found, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(raw), "found:") {
		t.Errorf("the fixture is not what the test wrote: %q", raw)
	}
}
