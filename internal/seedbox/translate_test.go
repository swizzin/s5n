package seedbox

import (
	"os"
	"path/filepath"
	"testing"
)

func TestTranslatePathTurnsMovedPathsBackWhileRootGrantExists(t *testing.T) {
	h := newLookupHost(t)
	oldGrant := filepath.Join(h.grantDir, "root.yaml")
	newGrant := filepath.Join(h.grantDir, "alice.yaml")
	oldValues := filepath.Join(h.home, ".config", "box", "values.yaml")
	h.record(t, oldGrant, newGrant, oldValues)
	if err := os.WriteFile(oldGrant, []byte("namespace: x\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := TranslatePath(newGrant); got != oldGrant {
		t.Fatalf("TranslatePath(%s) with root.yaml and a record = %q, want %q", newGrant, got, oldGrant)
	}
	if got := TranslatePath(h.values); got != oldValues {
		t.Fatalf("TranslatePath(%s) with root.yaml and a record = %q, want %q", h.values, got, oldValues)
	}
	if err := os.Remove(h.recordPath); err != nil {
		t.Fatal(err)
	}
	if got := TranslatePath(newGrant); got != newGrant {
		t.Fatalf("TranslatePath(%s) with root.yaml and no record = %q, want it unchanged", newGrant, got)
	}
	if got := TranslatePath(h.values); got != h.values {
		t.Fatalf("TranslatePath(%s) with root.yaml and no record = %q, want it unchanged", h.values, got)
	}
}
