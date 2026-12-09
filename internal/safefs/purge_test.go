package safefs

import (
	"os"
	"path/filepath"
	"testing"
)

// Purge deletes a tree box did not make, through the handle that opened it: a
// seedbox user's config directory is theirs, and `box remove --purge` is theirs to
// delete.
func TestPurgeDeletesATreeBoxDidNotMake(t *testing.T) {
	root := t.TempDir()
	dir := filepath.Join(root, "sonarr")
	if err := os.MkdirAll(filepath.Join(dir, "config"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "config", "sonarr.db"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	at, err := OpenAnchor(root)
	if err != nil {
		t.Fatal(err)
	}
	defer at.Close()
	tree, err := Open(at, "sonarr")
	if err != nil {
		t.Fatal(err)
	}
	defer tree.Close()
	if err := tree.Remove(); err == nil {
		t.Fatal("Remove deleted a tree box did not make")
	}
	if err := tree.Purge(); err != nil {
		t.Fatalf("Purge: %v", err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Fatalf("%s is still there: %v", dir, err)
	}
}
