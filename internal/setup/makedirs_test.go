package setup

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A root configure creates after asking must be a plain directory: a link at the name
// is refused by name, and neither it nor what it points at is given away. A real tree
// proves it, because the rule is an open handle and a fixture cannot stand in for it.
func TestMakeDirsRefusesALinkedRoot(t *testing.T) {
	root := t.TempDir()
	config := filepath.Join(root, "config")
	target := filepath.Join(root, "etc")
	for _, dir := range []string{config, target} {
		if err := os.Mkdir(dir, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	linked := filepath.Join(config, "alpha")
	if err := os.Symlink(target, linked); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(target)
	if err != nil {
		t.Fatal(err)
	}

	d := &Decision{Host: LinuxPathHost{}}
	created, err := d.makeDirs([]string{filepath.Join(config, "beta"), linked}, os.Geteuid(), os.Getegid())
	if err == nil {
		t.Fatalf("a settings directory that is a link to %s was accepted", target)
	}
	if !strings.Contains(err.Error(), linked) {
		t.Fatalf("the refusal does not name the link: %v", err)
	}
	// The plain directory before it was made as usual, and the link's target is as it
	// was.
	if len(created) != 1 || created[0] != filepath.Join(config, "beta") {
		t.Fatalf("created = %v, want only the plain directory", created)
	}
	after, statErr := os.Lstat(target)
	if statErr != nil {
		t.Fatal(statErr)
	}
	if !os.SameFile(before, after) || after.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("%s, what the link names, was changed", target)
	}
}

// Something that is not a directory at a root is refused by name too: a box cannot
// keep its tree under a file.
func TestMakeDirsRefusesAFileInPlaceOfARoot(t *testing.T) {
	root := t.TempDir()
	file := filepath.Join(root, "alpha")
	if err := os.WriteFile(file, nil, 0o644); err != nil {
		t.Fatal(err)
	}
	d := &Decision{Host: LinuxPathHost{}}
	if _, err := d.makeDirs([]string{file}, os.Geteuid(), os.Getegid()); err == nil || !strings.Contains(err.Error(), file) {
		t.Fatalf("a file at a settings path was not refused by name: %v", err)
	}
}

// Two roots as a fresh host has them: the missing one is made and reported, and the one
// that is already there is neither reported nor touched — its owner is whoever set the
// box up, not a later run's to change.
func TestMakeDirsMakesTheMissingRootAndLeavesTheOneThatIsThere(t *testing.T) {
	root := t.TempDir()
	existing := filepath.Join(root, "alpha")
	if err := os.Mkdir(existing, 0o750); err != nil {
		t.Fatal(err)
	}
	fresh := filepath.Join(root, "beta", "gamma")

	d := &Decision{Host: LinuxPathHost{}}
	created, err := d.makeDirs([]string{existing, fresh}, os.Geteuid(), os.Getegid())
	if err != nil {
		t.Fatal(err)
	}
	if len(created) != 1 || created[0] != fresh {
		t.Fatalf("created = %v, want only the missing root", created)
	}
	if info, err := os.Lstat(fresh); err != nil || !info.IsDir() {
		t.Fatalf("%s was not created as a directory: %v", fresh, err)
	}
	if info, err := os.Lstat(existing); err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("%s is not the 0750 it was: %v", existing, err)
	}
}

// The guided run asks about each missing root and makes exactly those, in
// data-then-config order, with the receipt row saying how many.
func TestGuidedConfigureMakesTheRootsItAskedAbout(t *testing.T) {
	h := newHarness(t)
	delete(h.host.dirs, "/srv/s5n/data")
	delete(h.host.dirs, "/srv/s5n/config")
	h.prompt.inputs = []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}
	// No apps: the settings directories are then nothing, and the receipt counts the
	// two roots alone.
	h.prompt.multis = [][]string{{}}
	h.prompt.confirms = []bool{true, true}

	res, err := h.run(h.options())
	if err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if got, want := strings.Join(h.host.mkdirs, " "), "/srv/s5n/data /srv/s5n/config"; got != want {
		t.Fatalf("the host made %q, want %q", got, want)
	}
	if got, want := strings.Join(res.Created, " "), "/srv/s5n/data /srv/s5n/config"; got != want {
		t.Fatalf("created = %q, want %q", got, want)
	}
	if got := h.host.owners["/srv/s5n/data"]; got != (owner{1000, 1000}) {
		t.Fatalf("the new data root's owner = %+v, want 1000:1000", got)
	}
	out := h.out.String()
	if !strings.Contains(out, "✓ directories") || !strings.Contains(out, "2 made") {
		t.Fatalf("the receipt does not say two directories were made:\n%s", out)
	}
}

// A run whose roots are both there asks nothing and makes nothing: the two path answers
// are taken as they are.
func TestUnattendedConfigureMakesNoRoot(t *testing.T) {
	h := newHarness(t)
	opts := h.unattended()
	opts.Apps = []string{"none"}
	res, err := h.run(opts)
	if err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if len(h.host.mkdirs) != 0 {
		t.Fatalf("the host made %v, want nothing: both roots were there", h.host.mkdirs)
	}
	for _, root := range []string{"/srv/s5n/data", "/srv/s5n/config"} {
		if contains(res.Created, root) {
			t.Fatalf("created = %v, want the roots that were there left out", res.Created)
		}
	}
}
