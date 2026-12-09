package safefs

// anchor_test.go pins the directory a run is opened on: a link at its name is not a
// root box works in, whatever it points at, and only a directory the seedbox's user or
// root owns can anchor root's work.

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// A link at the name is refused even when it stays inside the directory holding it:
// os.OpenRoot would follow it, and a name that decides what the root is has been
// decided by the user who owns that directory.
func TestOpenAnchorRefusesALinkAtTheName(t *testing.T) {
	base := t.TempDir()
	if err := os.Mkdir(filepath.Join(base, "real"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(base, "real"), filepath.Join(base, "config")); err != nil {
		t.Fatal(err)
	}
	_, err := OpenAnchor(filepath.Join(base, "config"))
	if err == nil {
		t.Fatalf("%s, a link to %s, was opened as a root", filepath.Join(base, "config"), filepath.Join(base, "real"))
	}
	if !strings.Contains(err.Error(), filepath.Join(base, "config")) || !strings.Contains(err.Error(), "link") {
		t.Errorf("the refusal does not name the root and why: %v", err)
	}
}

// The config root box configure made is a directory it opened, never the link a user put
// at its name: a swapped root would anchor every create, write and rename of the run.
func TestOpenOwnedRefusesAConfigRootThatIsALink(t *testing.T) {
	base := t.TempDir()
	outside := t.TempDir()
	if err := os.Symlink(outside, filepath.Join(base, "config")); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenOwned(filepath.Join(base, "config"), os.Geteuid()); err == nil {
		t.Fatalf("%s, a link to %s, was taken as the config root", filepath.Join(base, "config"), outside)
	}
}

// A root someone else owns is not a root root's work is anchored on: only the
// seedbox's own user's, or root's.
func TestOpenOwnedRefusesADirectoryOwnedByAnotherUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("giving a directory to another user needs root")
	}
	dir := t.TempDir()
	if err := os.Chown(dir, 4310, 4311); err != nil {
		t.Fatal(err)
	}
	if _, err := OpenOwned(dir, 4311); err == nil {
		t.Fatalf("%s, owned by 4310, was taken as the root for 4311", dir)
	} else if !strings.Contains(err.Error(), "4310") {
		t.Errorf("the refusal does not name the owner: %v", err)
	}
}

// The rule itself: the seedbox's user and root own a root box works in, and nobody
// else does.
func TestOwnsAnchorIsTheSeedboxUserOrRoot(t *testing.T) {
	uid := os.Geteuid()
	if !ownsAnchor(&syscall.Stat_t{Uid: uint32(uid)}, uid) {
		t.Errorf("the seedbox's own user %d was refused its root", uid)
	}
	if !ownsAnchor(&syscall.Stat_t{Uid: 0}, 4310) {
		t.Error("root, which box configure leaves a root as, was refused")
	}
	if ownsAnchor(&syscall.Stat_t{Uid: 4310}, 4311) {
		t.Error("a third user's directory was accepted as the root for 4311")
	}
}

// A root-owned directory is only a root box can trust when the user could not have
// chosen it: reached through a directory that user owns, a link swapped in above it
// leads box to any root-owned directory of that name.
func TestOpenOwnedRefusesARootOwnedDirectoryTheUserCouldHaveChosen(t *testing.T) {
	me := os.Geteuid()
	if me == 0 {
		t.Skip("as root every directory is the user's own")
	}
	if info, err := os.Stat("/usr"); err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Skip("this host has no root-owned /usr to stand in for a system directory")
	}
	base := t.TempDir()
	if err := os.Symlink("/", filepath.Join(base, "up")); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(base, "up", "usr")
	if anchor, err := OpenOwned(dir, me); err == nil {
		anchor.Close()
		t.Fatalf("%s, root's /usr reached through %s, which uid %d owns, was taken as a root to work in", dir, base, me)
	} else if !strings.Contains(err.Error(), base) {
		t.Errorf("the refusal does not name the directory the user owns: %v", err)
	}
	// The same directory by a path only root can change is a root box trusts.
	anchor, err := OpenOwned("/usr", me)
	if err != nil {
		t.Fatalf("/usr, under root-owned directories only, was refused: %v", err)
	}
	anchor.Close()
}

// A unit may run a file only when root alone can replace it: root's file, and
// every directory above it.
func TestRootFileIsRootsAlone(t *testing.T) {
	me := os.Geteuid()
	if me == 0 {
		t.Skip("as root every file is root's own")
	}
	dir := t.TempDir()
	mine := filepath.Join(dir, "box")
	if err := os.WriteFile(mine, []byte("box"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := RootFile(mine); err == nil {
		t.Fatalf("%s, a file the user owns in a directory the user owns, was trusted", mine)
	}
	// boxPath resolves links, so the file this asks about is the one that runs.
	if err := RootFile("/usr/bin/env"); err != nil {
		t.Skipf("this host has no root-owned /usr/bin/env to stand in for a system file: %v", err)
	}
}

// A link is refused even when root owns it: what a unit runs is the file it names.
func TestRootFileRefusesALink(t *testing.T) {
	link := filepath.Join(t.TempDir(), "box")
	if err := os.Symlink("/usr/bin/env", link); err != nil {
		t.Fatal(err)
	}
	if err := RootFile(link); err == nil || !strings.Contains(err.Error(), "not a regular file") {
		t.Fatalf("RootFile(%s -> /usr/bin/env) = %v, want a refusal naming the link", link, err)
	}
}

// A link root made in a directory only root can change names a directory box may
// open: nobody else could have aimed it, so following it is root's own choice.
func TestRootLinkFollowsALinkRootMade(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("making a link root owns needs root")
	}
	base := t.TempDir()
	target := filepath.Join(base, "library")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "config")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	got, err := RootLink(link)
	if err != nil {
		t.Fatalf("RootLink(%s), a link root made, was refused: %v", link, err)
	}
	if got != target {
		t.Errorf("RootLink(%s) = %q, want the directory it names, %q", link, got, target)
	}
}

// A link in a directory someone other than root can change is refused: that user
// could have aimed it anywhere, and the refusal names the directory to use instead.
func TestRootLinkRefusesALinkOthersCanReplace(t *testing.T) {
	base := t.TempDir()
	if err := os.Chmod(base, 0o777); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "library")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "config")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	got, err := RootLink(link)
	if err == nil {
		t.Fatalf("RootLink(%s) = %q, want a refusal", link, got)
	}
	if !strings.Contains(err.Error(), "someone other than root could change") || !strings.Contains(err.Error(), target) {
		t.Errorf("the refusal does not say why the link is refused and which directory to use instead: %v", err)
	}
}

// A link another user owns is refused however root-only the directory holding it is:
// that user chose what box would open.
func TestRootLinkRefusesALinkAnotherUserOwns(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("giving a link to another user needs root")
	}
	base := t.TempDir()
	target := filepath.Join(base, "library")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "config")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if err := os.Lchown(link, 4310, 4310); err != nil {
		t.Fatal(err)
	}
	if _, err := RootLink(link); err == nil || !strings.Contains(err.Error(), "someone other than root could change") {
		t.Fatalf("RootLink(%s), owned by 4310, = %v, want a refusal", link, err)
	}
}

// A directory is not a link to follow, and the caller has its own answer for one.
func TestRootLinkReportsAPathThatIsNoLink(t *testing.T) {
	if _, err := RootLink(t.TempDir()); !errors.Is(err, ErrNotLink) {
		t.Fatalf("RootLink(a directory) = %v, want ErrNotLink", err)
	}
}

// CheckOwned is the same rule without the handle: a caller that refuses a question
// now and writes after the last answer asks it about the directory it would make the
// root under. It refuses what OpenOwned refuses, and holds nothing open.
func TestCheckOwnedIsTheRuleWithoutTheHandle(t *testing.T) {
	me := os.Geteuid()
	base := t.TempDir()
	mine := filepath.Join(base, "mine")
	if err := os.Mkdir(mine, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := CheckOwned(mine, me); err != nil {
		t.Fatalf("%s, the user's own directory, was refused: %v", mine, err)
	}
	// Nothing is held: the directory can go straight away.
	if err := os.Remove(mine); err != nil {
		t.Fatalf("a checked directory is still held open: %v", err)
	}

	if err := os.Symlink(base, filepath.Join(base, "link")); err != nil {
		t.Fatal(err)
	}
	if err := CheckOwned(filepath.Join(base, "link"), me); err == nil || !strings.Contains(err.Error(), "link") {
		t.Fatalf("a link was accepted as the directory to make a root under: %v", err)
	}

	if me != 0 {
		return
	}
	other := filepath.Join(base, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(other, 4310, 4311); err != nil {
		t.Fatal(err)
	}
	if err := CheckOwned(other, 4311); err == nil {
		t.Fatalf("%s, owned by 4310, was accepted for 4311", other)
	}
}
