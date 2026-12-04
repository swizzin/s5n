package safefs

// safefs_test.go proves the handle, not the path, is the tree: what box writes is
// found again at the directory it was opened on, and a name that is a link out of the
// directory holding it is refused rather than followed. anchor_test.go is the
// directory the run is opened on.

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A tree swapped for a link after box made it is not given to the owner at the
// link's target: the directory box wrote into is the one that moves.
func TestGiveRefusesATreeReplacedByALink(t *testing.T) {
	base := t.TempDir()
	anchor := anchorAt(t, base)
	dir := filepath.Join(base, "tree")
	tree, err := Make(anchor, "tree", 0o700)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	defer tree.Close()
	if err := tree.Root().WriteFile("settings.conf", []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Chmod(outside, 0o701); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(base, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}

	if err := tree.Give(os.Geteuid(), os.Getegid(), 0o750); err == nil {
		t.Fatalf("%s, a link out of %s, was given to %d:%d", dir, base, os.Geteuid(), os.Getegid())
	} else if got := err.Error(); got == "" || !contains(got, dir) {
		t.Errorf("the refusal does not name the tree: %v", err)
	}
	info, err := os.Lstat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o701 {
		t.Errorf("%s, the link's target, is %04o, want the 0701 it had", outside, info.Mode().Perm())
	}
	if _, err := os.Stat(filepath.Join(moved, "settings.conf")); err != nil {
		t.Errorf("the tree box wrote is not where it was moved to: %v", err)
	}
}

// A tree swapped for a link after it was opened is not given away either: a chown
// that leaves the mode alone is the same name, and the same refusal.
func TestChownRefusesATreeReplacedByALink(t *testing.T) {
	base := t.TempDir()
	anchor := anchorAt(t, base)
	dir := filepath.Join(base, "tree")
	tree, err := Make(anchor, "tree", 0o700)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	defer tree.Close()
	outside := t.TempDir()
	if err := os.Chmod(outside, 0o701); err != nil {
		t.Fatal(err)
	}
	moved := filepath.Join(base, "moved")
	if err := os.Rename(dir, moved); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, dir); err != nil {
		t.Fatal(err)
	}

	if err := tree.Chown(os.Geteuid(), os.Getegid()); err == nil {
		t.Fatalf("%s, a link out of %s, was given to %d:%d", dir, base, os.Geteuid(), os.Getegid())
	} else if got := err.Error(); got == "" || !contains(got, dir) {
		t.Errorf("the refusal does not name the tree: %v", err)
	}
	info, err := os.Lstat(outside)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o701 {
		t.Errorf("%s, the link's target, is %04o, want the 0701 it had", outside, info.Mode().Perm())
	}
}

// Chown changes the owner and nothing else: a settings directory box did not make
// keeps the mode it was given.
func TestChownLeavesTheModeAlone(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tree")
	tree, err := Make(anchorAt(t, filepath.Dir(dir)), "tree", 0o711)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	defer tree.Close()
	if err := tree.Chown(os.Geteuid(), os.Getegid()); err != nil {
		t.Fatalf("Chown: %v", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o711 {
		t.Errorf("%s is %04o after a chown, want the 0711 it had", dir, info.Mode().Perm())
	}
}

// A directory that is a link out of the directory holding it is not a tree: opened,
// it would be whatever the link names, which is the one thing this package exists to
// refuse.
func TestOpenRefusesALinkOutOfTheDirectoryHoldingIt(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(base, "app")); err != nil {
		t.Fatal(err)
	}
	if _, err := Open(anchorAt(t, base), "app"); err == nil {
		t.Fatalf("%s is a link to %s and was opened as a tree", filepath.Join(base, "app"), outside)
	}
}

// Make gives the tree the mode it was asked for, whatever the process umask is, and
// a name that is already there is a refusal: box fills a tree it made.
func TestMakeSetsTheModeAndRefusesAnExistingName(t *testing.T) {
	base := t.TempDir()
	anchor := anchorAt(t, base)
	dir := filepath.Join(base, "tree")
	tree, err := Make(anchor, "tree", 0o700)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	defer tree.Close()
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o700 {
		t.Errorf("%s is %04o, want 0700", dir, info.Mode().Perm())
	}
	if _, err := Make(anchor, "tree", 0o700); err == nil {
		t.Errorf("%s was made twice", dir)
	}
}

// Give sets the mode it is asked for on the tree it opened, after the chown that
// would otherwise clear the bits it sets.
func TestGiveSetsTheModeOfTheTreeItOpened(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "tree")
	tree, err := Make(anchorAt(t, filepath.Dir(dir)), "tree", 0o700)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	defer tree.Close()
	if err := tree.Give(os.Geteuid(), os.Getegid(), 0o751); err != nil {
		t.Fatalf("Give: %v", err)
	}
	info, err := os.Lstat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o751 {
		t.Errorf("%s is %04o, want 0751", dir, info.Mode().Perm())
	}
}

func contains(s, sub string) bool { return strings.Contains(s, sub) }

// Remove deletes a tree box made, resolved from the anchor, and refuses one it only
// opened: that is a seedbox user's config directory.
func TestRemoveDeletesOnlyATreeBoxMade(t *testing.T) {
	base := t.TempDir()
	anchor := anchorAt(t, base)
	dir := filepath.Join(base, "tree")
	made, err := Make(anchor, "tree", 0o700)
	if err != nil {
		t.Fatalf("Make: %v", err)
	}
	if err := made.Root().WriteFile("settings.conf", []byte("mine\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	theirs, err := Open(anchor, "tree")
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	if err := theirs.Remove(); err == nil {
		t.Errorf("%s was removed from a tree box only opened", dir)
	}
	if _, err := os.Lstat(dir); err != nil {
		t.Fatalf("%s is gone after a refused removal: %v", dir, err)
	}
	theirs.Close()

	if err := made.Remove(); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := os.Lstat(dir); !os.IsNotExist(err) {
		t.Errorf("%s is still there after Remove: %v", dir, err)
	}
	made.Close()
}

// The anchor itself is a tree: a run whose work is the config root it anchored on
// works through the root's own handle, and the tree closes the anchor with it.
func TestOpenSelfIsTheAnchorAsATree(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "config"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(base, "srv")); err != nil {
		t.Fatal(err)
	}
	// The root's own name is a real directory under a linked one: the parent is
	// followed, the root is not the link it was named through.
	dir := filepath.Join(base, "srv", "config")
	anchor, err := OpenOwned(dir, os.Geteuid())
	if err != nil {
		t.Fatalf("OpenOwned(%s): %v", dir, err)
	}
	tree, err := OpenSelf(anchor)
	if err != nil {
		anchor.Close()
		t.Fatalf("OpenSelf: %v", err)
	}
	if tree.Dir() != dir {
		t.Errorf("the tree is %s, want the anchor's %s", tree.Dir(), dir)
	}
	if err := tree.Root().Mkdir("made", 0o750); err != nil {
		t.Fatalf("write in the anchor: %v", err)
	}
	if info, err := os.Lstat(filepath.Join(real, "config", "made")); err != nil || !info.IsDir() {
		t.Errorf("the tree did not write where the root is: %v, %v", info, err)
	}
	if err := tree.Remove(); err == nil {
		t.Error("the anchor was removed as a tree box made")
	}
	if err := tree.Close(); err != nil {
		t.Fatalf("Close: %v", err)
	}
}

// anchorAt opens dir as the anchor a test works in, which every tree in it is named
// against.
func anchorAt(t *testing.T, dir string) *Anchor {
	t.Helper()
	anchor, err := OpenAnchor(dir)
	if err != nil {
		t.Fatalf("OpenAnchor(%s): %v", dir, err)
	}
	t.Cleanup(func() { anchor.Close() })
	return anchor
}
