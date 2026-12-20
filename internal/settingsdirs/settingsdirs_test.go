package settingsdirs

// settingsdirs_test.go pins the plan a run shows and the write it makes: a missing
// directory is created, one with the wrong owner is given back, and neither can be
// steered out of the config root by a link. The write runs on a real tree, because
// the anchor is the thing under test and a fixture cannot stand in for it.

import (
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
)

// planHost is the read half as a test says the host is: a path not named is missing.
type planHost map[string]Stat

func (h planHost) Lstat(path string) (Stat, error) {
	st, ok := h[path]
	if !ok {
		return Stat{}, fs.ErrNotExist
	}
	return st, nil
}

// A directory whose owner is not the box's ids is a write the run has to show, beside
// the ones it has to create, and one that is already right is neither.
func TestReadNamesTheMissingDirectoriesAndTheWrongOwner(t *testing.T) {
	right := Stat{IsDir: true, UID: 1000, GID: 1000}
	h := planHost{
		"/srv/s5n/config/sonarr":      right,
		"/srv/s5n/config/qbittorrent": {IsDir: true, UID: 1000, GID: 1000},
		"/srv/s5n/config/radarr-4k":   {IsDir: true, UID: 0, GID: 0},
		"/srv/s5n/config/prowlarr":    {IsDir: true, UID: 1000, GID: 0},
	}
	plan, err := Read(h, []string{
		"/srv/s5n/config/sonarr",
		"/srv/s5n/config/qbittorrent",
		"/srv/s5n/config/plex",
		"/srv/s5n/config/radarr-4k",
		"/srv/s5n/config/prowlarr",
	}, 1000, 1000)
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	if got := strings.Join(plan.Missing, " "); got != "/srv/s5n/config/plex" {
		t.Errorf("missing = %q, want the one that is not there", got)
	}
	if got := strings.Join(plan.Wrong, " "); got != "/srv/s5n/config/radarr-4k /srv/s5n/config/prowlarr" {
		t.Errorf("wrong = %q, want the root-owned one and the one with the wrong group", got)
	}
}

// A missing directory is created with the mode configure gives one and the box's
// owner, not left to the kubelet, which would make it root's.
func TestOwnCreatesAMissingDirectoryForTheBoxOwner(t *testing.T) {
	gid := secondGroup(t)
	root := configRoot(t)
	alpha := filepath.Join(root, "alpha")

	created, given, err := Own(root, Plan{Missing: []string{alpha}}, os.Geteuid(), gid)
	if err != nil {
		t.Fatalf("Own: %v", err)
	}
	if len(created) != 1 || created[0] != alpha || len(given) != 0 {
		t.Fatalf("created %v, given %v, want the one directory made", created, given)
	}
	assertOwner(t, alpha, os.Geteuid(), gid)
	if info, err := os.Lstat(alpha); err != nil || info.Mode().Perm() != 0o775 {
		t.Fatalf("%s is %04o, want 0775: %v", alpha, info.Mode().Perm(), err)
	}
}

// An existing directory with the wrong owner is given to the box's ids and keeps the
// mode it was made with: box changes one thing, not two.
func TestOwnGivesAnExistingDirectoryAndKeepsItsMode(t *testing.T) {
	gid := secondGroup(t)
	root := configRoot(t)
	sonarr := filepath.Join(root, "sonarr")
	if err := os.Mkdir(sonarr, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(sonarr, 0o711); err != nil {
		t.Fatal(err)
	}

	created, given, err := Own(root, Plan{Wrong: []string{sonarr}}, os.Geteuid(), gid)
	if err != nil {
		t.Fatalf("Own: %v", err)
	}
	if len(created) != 0 || len(given) != 1 || given[0] != sonarr {
		t.Fatalf("created %v, given %v, want the one directory given", created, given)
	}
	assertOwner(t, sonarr, os.Geteuid(), gid)
	if info, err := os.Lstat(sonarr); err != nil || info.Mode().Perm() != 0o711 {
		t.Fatalf("%s is %04o after a give, want the 0711 it had: %v", sonarr, info.Mode().Perm(), err)
	}
}

// The plan is read before the question and the write comes after it, so the
// directory read as a plain one can be a link by the time box gives it: the link is
// refused, and what it points at keeps everything it had.
func TestOwnRefusesALinkSwappedInAtTheSettingsDirectory(t *testing.T) {
	root := configRoot(t)
	sonarr := filepath.Join(root, "sonarr")
	if err := os.Mkdir(sonarr, 0o700); err != nil {
		t.Fatal(err)
	}
	outside := t.TempDir()
	if err := os.Chmod(outside, 0o701); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(sonarr); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(outside, sonarr); err != nil {
		t.Fatal(err)
	}

	_, _, err := Own(root, Plan{Wrong: []string{sonarr}}, os.Geteuid(), os.Getegid())
	if err == nil {
		t.Fatalf("%s, a link to %s, was given away", sonarr, outside)
	}
	if !strings.Contains(err.Error(), sonarr) || !strings.Contains(err.Error(), "symlink") {
		t.Errorf("the refusal does not name the link: %v", err)
	}
	if info, statErr := os.Lstat(outside); statErr != nil || info.Mode().Perm() != 0o701 {
		t.Fatalf("%s, the link's target, is %04o, want the 0701 it had: %v", outside, info.Mode().Perm(), statErr)
	}
}

// The plan is read before the question, and the kubelet makes a missing subPath too:
// a directory that appeared in between is given to the box's owner, not refused, so
// a pod starting during the question cannot stop the run.
func TestOwnGivesADirectoryThatAppearedSinceTheRead(t *testing.T) {
	gid := secondGroup(t)
	root := configRoot(t)
	sonarr := filepath.Join(root, "sonarr")
	if err := os.Mkdir(sonarr, 0o755); err != nil {
		t.Fatal(err)
	}

	created, given, err := Own(root, Plan{Missing: []string{sonarr}}, os.Geteuid(), gid)
	if err != nil {
		t.Fatalf("Own: %v", err)
	}
	if len(created) != 0 || len(given) != 1 || given[0] != sonarr {
		t.Fatalf("created %v, given %v, want the one directory given", created, given)
	}
	assertOwner(t, sonarr, os.Geteuid(), gid)
	if info, err := os.Lstat(sonarr); err != nil || info.Mode().Perm() != 0o755 {
		t.Fatalf("%s is %04o, want the 0755 the kubelet made: %v", sonarr, info.Mode().Perm(), err)
	}
}

// A link above the config root would make every name in the plan mean something else:
// the root is opened without following it, so the run stops instead.
func TestOwnRefusesALinkedConfigRoot(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	other := filepath.Join(base, "other")
	for _, dir := range []string{real, other} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(filepath.Join(dir, "sonarr"), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	root := filepath.Join(base, "config")
	if err := os.Symlink(other, root); err != nil {
		t.Fatal(err)
	}
	before, err := os.Lstat(filepath.Join(other, "sonarr"))
	if err != nil {
		t.Fatal(err)
	}

	_, _, err = Own(root, Plan{Wrong: []string{filepath.Join(root, "sonarr")}}, os.Geteuid(), os.Getegid())
	if err == nil {
		t.Fatalf("%s, a link to %s, was taken as the config root", root, other)
	}
	after, statErr := os.Lstat(filepath.Join(other, "sonarr"))
	if statErr != nil {
		t.Fatal(statErr)
	}
	if !os.SameFile(before, after) || !after.IsDir() || after.Mode().Perm() != before.Mode().Perm() {
		t.Fatalf("%s, reached through the link, was written", filepath.Join(other, "sonarr"))
	}
}

// Something that is not a directory at an instance's path is refused by name: an app
// keeps its settings in a directory, and box does not make one out of a file.
func TestOwnRefusesAFileInPlaceOfADirectory(t *testing.T) {
	root := configRoot(t)
	sonarr := filepath.Join(root, "sonarr")
	if err := os.WriteFile(sonarr, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	_, _, err := Own(root, Plan{Wrong: []string{sonarr}}, os.Geteuid(), os.Getegid())
	if err == nil || !strings.Contains(err.Error(), sonarr) {
		t.Fatalf("a file at a settings path was not refused by name: %v", err)
	}
	if _, _, err := Own(root, Plan{Missing: []string{sonarr}}, os.Geteuid(), os.Getegid()); err == nil || !strings.Contains(err.Error(), sonarr) {
		t.Fatalf("a file at a missing settings path was not refused by name: %v", err)
	}
}

// A plan with nothing in it leaves the host alone: a re-run writes nothing.
func TestOwnWithNothingToDoTouchesNothing(t *testing.T) {
	created, given, err := Own("/nonexistent/config", Plan{}, os.Geteuid(), os.Getegid())
	if err != nil || len(created) != 0 || len(given) != 0 {
		t.Fatalf("an empty plan = %v, %v, %v, want no work and no error", created, given, err)
	}
}

// A root is made from the nearest directory that is there, opened once: a link named on
// the way is refused, and nothing appears where it points.
func TestMakeRootRefusesALinkOnTheWay(t *testing.T) {
	base := t.TempDir()
	target := filepath.Join(base, "target")
	if err := os.Mkdir(target, 0o755); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(link, "data")

	made, err := MakeRoot(root, os.Geteuid(), os.Getegid())
	if err == nil {
		t.Fatalf("%s, under the link %s, was made", root, link)
	}
	if made {
		t.Fatalf("%s was reported made beside the refusal", root)
	}
	if !strings.Contains(err.Error(), link) || !strings.Contains(err.Error(), "symbolic link") {
		t.Errorf("the refusal does not name the link: %v", err)
	}
	if _, err := os.Lstat(filepath.Join(target, "data")); err == nil {
		t.Fatalf("%s, where the link points, was written", filepath.Join(target, "data"))
	}
}

// Every level a missing root needs is made, and the root itself is the one the
// box's owner gets; the levels above it stay the account that ran the command.
func TestMakeRootMakesAChainForTheBoxOwner(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "one", "two", "three")

	made, err := MakeRoot(root, os.Geteuid(), os.Getegid())
	if err != nil {
		t.Fatalf("MakeRoot: %v", err)
	}
	if !made {
		t.Fatalf("%s was not reported as made", root)
	}
	for _, dir := range []string{filepath.Join(base, "one"), filepath.Join(base, "one", "two"), root} {
		if info, err := os.Lstat(dir); err != nil || !info.IsDir() {
			t.Fatalf("%s was not made as a directory: %v", dir, err)
		}
	}
	assertOwner(t, root, os.Geteuid(), os.Getegid())
	assertOwner(t, filepath.Join(base, "one"), os.Geteuid(), os.Getegid())
	if info, err := os.Lstat(root); err != nil || info.Mode().Perm() != 0o775 {
		t.Fatalf("%s is %04o, want 0775: %v", root, info.Mode().Perm(), err)
	}
	for _, dir := range []string{filepath.Join(base, "one"), filepath.Join(base, "one", "two")} {
		if info, err := os.Lstat(dir); err != nil || info.Mode().Perm() != 0o755 {
			t.Fatalf("%s is %04o, want 0755: the levels above the root are no one else's to write: %v", dir, info.Mode().Perm(), err)
		}
	}
}

// A root that is already there is left exactly as it is: its mode, its owner and
// everything under it belong to whoever set the box up.
func TestMakeRootLeavesADirectoryThatIsAlreadyThere(t *testing.T) {
	base := t.TempDir()
	root := filepath.Join(base, "data")
	if err := os.Mkdir(root, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(root, 0o750); err != nil {
		t.Fatal(err)
	}

	made, err := MakeRoot(root, os.Geteuid(), os.Getegid())
	if err != nil {
		t.Fatalf("MakeRoot: %v", err)
	}
	if made {
		t.Fatalf("%s was reported made, and it was there", root)
	}
	info, err := os.Lstat(root)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o750 {
		t.Fatalf("%s is %04o after MakeRoot, want the 0750 it had", root, info.Mode().Perm())
	}
}

// A file or a link at the root is refused by name: box makes a directory, and it
// does not follow a link to do it.
func TestMakeRootRefusesAFileOrALinkAtTheRoot(t *testing.T) {
	base := t.TempDir()
	file := filepath.Join(base, "file")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := MakeRoot(file, os.Geteuid(), os.Getegid()); err == nil || !strings.Contains(err.Error(), file) {
		t.Fatalf("a file at a root was not refused by name: %v", err)
	}

	link := filepath.Join(base, "link")
	if err := os.Symlink(base, link); err != nil {
		t.Fatal(err)
	}
	_, err := MakeRoot(link, os.Geteuid(), os.Getegid())
	if err == nil || !strings.Contains(err.Error(), link) || !strings.Contains(err.Error(), "symlink") {
		t.Fatalf("a link at a root was not refused by name: %v", err)
	}
}

// A root cannot be made inside a directory another user owns: that user decides what
// the name means, and box does not trust a directory it is not allowed to work in.
func TestMakeRootRefusesAnAncestorOwnedByAnotherUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: the fixture gives a directory to a uid this test does not have")
	}
	base := t.TempDir()
	other := filepath.Join(base, "other")
	if err := os.Mkdir(other, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(other, 12345, 12345); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(other, "data")

	_, err := MakeRoot(root, 1000, 1000)
	if err == nil || !strings.Contains(err.Error(), other) {
		t.Fatalf("a root inside %s, owned by another user, was not refused by name: %v", other, err)
	}
	if _, statErr := os.Lstat(root); statErr == nil {
		t.Fatalf("%s was made inside %s", root, other)
	}
}

// configRoot is a config root as configure leaves one: a directory owned by the
// user the box belongs to.
func configRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "config")
	if err := os.Mkdir(root, 0o755); err != nil {
		t.Fatal(err)
	}
	return root
}

// secondGroup is a group this user is in, other than its own: the only owner change
// a test can watch without root.
func secondGroup(t *testing.T) int {
	t.Helper()
	groups, err := os.Getgroups()
	if err != nil {
		t.Fatal(err)
	}
	for _, gid := range groups {
		if gid != os.Getegid() {
			return gid
		}
	}
	t.Skip("no second group to give a directory to without root")
	return -1
}

// ownerOf is a file's uid and gid, as the kernel recorded them.
func ownerOf(info os.FileInfo) [2]int {
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return [2]int{-1, -1}
	}
	return [2]int{int(st.Uid), int(st.Gid)}
}

// assertOwner is what a give or a create is proved by: the directory's own owner.
func assertOwner(t *testing.T, path string, uid, gid int) {
	t.Helper()
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := ownerOf(info); got != [2]int{uid, gid} {
		t.Fatalf("%s is owned by %d:%d, want %d:%d", path, got[0], got[1], uid, gid)
	}
}

// The default tree's per-user directory is root-owned with the seedbox's group
// and 0750, while its parents stay root's.
func TestMakeUserRootMakesRootOwnedUserDir0750(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: the default per-user directory is owned by root")
	}
	base := t.TempDir()
	root := filepath.Join(base, "home", "s5n", "alice")
	made, err := MakeUserRoot(root, 1000)
	if err != nil {
		t.Fatalf("MakeUserRoot: %v", err)
	}
	if !made {
		t.Fatalf("%s was not reported as made", root)
	}
	assertOwner(t, root, 0, 1000)
	if info, err := os.Lstat(root); err != nil || info.Mode().Perm() != 0o750 {
		t.Fatalf("%s is %04o, want 0750: %v", root, info.Mode().Perm(), err)
	}
	for _, dir := range []string{filepath.Join(base, "home"), filepath.Join(base, "home", "s5n")} {
		info, err := os.Lstat(dir)
		if err != nil || !info.IsDir() {
			t.Fatalf("%s was not made as a directory: %v", dir, err)
		}
		if info.Mode().Perm() != 0o755 {
			t.Fatalf("%s is %04o, want 0755", dir, info.Mode().Perm())
		}
	}
}
