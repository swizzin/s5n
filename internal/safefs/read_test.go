package safefs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

const reader = 4310

func write(t *testing.T, path, body string) string {
	t.Helper()
	if err := os.WriteFile(path, []byte(body), 0o640); err != nil {
		t.Fatal(err)
	}
	return path
}

func link(t *testing.T, target, path string) string {
	t.Helper()
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	return path
}

func refused(t *testing.T, path, why string) {
	t.Helper()
	data, _, err := ReadFile(path, 1<<20)
	if err == nil {
		t.Fatalf("%s was read: %q", path, data)
	}
	if !strings.Contains(err.Error(), why) || !strings.Contains(err.Error(), path) {
		t.Errorf("the refusal names neither the file nor why (%q): %v", why, err)
	}
}

func reads(t *testing.T, path, want string) {
	t.Helper()
	data, _, err := ReadFile(path, 1<<20)
	if err != nil || string(data) != want {
		t.Errorf("%s: got %q, %v, want %q", path, data, err, want)
	}
}

func TestReadFileReturnsTheBytesAndMode(t *testing.T) {
	path := write(t, filepath.Join(t.TempDir(), "values.yaml"), "a: 1\n")
	data, mode, err := ReadFile(path, 5)
	if err != nil || string(data) != "a: 1\n" || mode.Perm() != 0o640 {
		t.Fatalf("got %q, %v, %v", data, mode, err)
	}
}

func TestReadFileKeepsTheKernelsReason(t *testing.T) {
	dir := t.TempDir()
	file := write(t, filepath.Join(dir, "file"), "")
	if _, _, err := ReadFile(filepath.Join(dir, "no", "values.yaml"), 1); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing folder is %v, want ErrNotExist", err)
	}
	if _, _, err := ReadFile(filepath.Join(file, "values.yaml"), 1); !errors.Is(err, syscall.ENOTDIR) {
		t.Errorf("a file used as a folder is %v, want ENOTDIR", err)
	}
	if os.Geteuid() == 0 {
		return
	}
	if err := os.Chmod(file, 0); err != nil {
		t.Fatal(err)
	}
	if _, _, err := ReadFile(file, 1); !errors.Is(err, fs.ErrPermission) {
		t.Errorf("an unreadable file is %v, want ErrPermission", err)
	}
}

func TestReadFileRefusesWhatIsNotARegularFile(t *testing.T) {
	dir := t.TempDir()
	pipe := filepath.Join(dir, "pipe")
	if err := syscall.Mkfifo(pipe, 0o600); err != nil {
		t.Fatal(err)
	}
	refused(t, pipe, "not a regular file")
	refused(t, dir, "not a regular file")
	refused(t, "/dev/zero", "not a regular file")
}

func TestReadFileRefusesALargeFile(t *testing.T) {
	refused(t, write(t, filepath.Join(t.TempDir(), "values.yaml"), strings.Repeat("a", 1<<20+1)), "larger than 1 MiB")
}

func TestReadFileGivesUpOnAFilesystemThatDoesNotAnswer(t *testing.T) {
	hold := make(chan struct{})
	defer close(hold)
	_, err := within("f", time.Millisecond, func() (int, error) { <-hold; return 0, nil })
	if err == nil || !strings.Contains(err.Error(), "reading f timed out") {
		t.Fatalf("got %v", err)
	}
}

func TestReadFileFollowsALinkYouMade(t *testing.T) {
	dir := t.TempDir()
	write(t, filepath.Join(dir, "real"), "mine")
	reads(t, link(t, "real", filepath.Join(dir, "values.yaml")), "mine")
}

func theirs(t *testing.T) (home, secret string) {
	t.Helper()
	if os.Geteuid() != 0 {
		t.Skip("giving a folder to another user needs root")
	}
	base, err := os.MkdirTemp("/var", "safefs-read-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	home = filepath.Join(base, "home")
	if err := os.Mkdir(home, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(home, reader, reader); err != nil {
		t.Fatal(err)
	}
	return home, write(t, filepath.Join(base, "secret"), "root's")
}

func TestRootReadsFilesInAHomeSomeoneElseOwns(t *testing.T) {
	home, _ := theirs(t)
	reads(t, write(t, filepath.Join(home, "made-by-root"), "a"), "a")
	own := write(t, filepath.Join(home, "own"), "b")
	if err := os.Chown(own, reader, reader); err != nil {
		t.Fatal(err)
	}
	reads(t, own, "b")
	if err := os.Link(own, filepath.Join(home, "own-2")); err != nil {
		t.Fatal(err)
	}
	reads(t, own, "b")
}

func TestRootDoesNotFollowALinkSomeoneElseControls(t *testing.T) {
	home, secret := theirs(t)
	refused(t, link(t, secret, filepath.Join(home, "values.yaml")), "a symlink another user can change")
	refused(t, filepath.Join(link(t, filepath.Dir(secret), filepath.Join(home, ".config")), "secret"), "a symlink another user can change")
	refused(t, link(t, filepath.Join(home, "values.yaml"), filepath.Join(filepath.Dir(secret), "roots-link")), "a symlink another user can change")
}

func TestRootFollowsALinkOnlyRootCanChange(t *testing.T) {
	home, secret := theirs(t)
	base := filepath.Dir(secret)
	reads(t, link(t, "secret", filepath.Join(base, "relative")), "root's")
	reads(t, link(t, "home/../secret", filepath.Join(base, "dotted")), "root's")
	write(t, filepath.Join(home, "values.yaml"), "a")
	reads(t, filepath.Join(link(t, home, filepath.Join(base, "link")), "values.yaml"), "a")
	link(t, "loop", filepath.Join(base, "loop"))
	refused(t, filepath.Join(base, "loop"), "too many levels")
}

func TestRootReadsTheFileTheKernelWouldOpen(t *testing.T) {
	_, secret := theirs(t)
	base := filepath.Dir(secret)
	deep := filepath.Join(base, "b", "c")
	if err := os.MkdirAll(deep, 0o755); err != nil {
		t.Fatal(err)
	}
	write(t, filepath.Join(base, "b", "values.yaml"), "kernel")
	write(t, filepath.Join(base, "values.yaml"), "as text")
	path := link(t, deep, filepath.Join(base, "link")) + "/../values.yaml"
	reads(t, path, "kernel")
	t.Chdir(filepath.Join(base, "link"))
	reads(t, "../values.yaml", "kernel")
}

func TestRootNeverTakesAnOpenFileForAMissingOne(t *testing.T) {
	_, secret := theirs(t)
	if info, err := os.Stat("/proc"); err != nil || info.Sys().(*syscall.Stat_t).Uid != 0 {
		t.Skip("/proc is not root's here")
	}
	r, w, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	defer w.Close()
	refused(t, fmt.Sprintf("/dev/fd/%d", r.Fd()), "not a regular file")
	gone, err := os.Open(secret)
	if err != nil {
		t.Fatal(err)
	}
	defer gone.Close()
	if err := os.Remove(secret); err != nil {
		t.Fatal(err)
	}
	reads(t, fmt.Sprintf("/dev/fd/%d", gone.Fd()), "root's")
}

func TestRootDoesNotFollowALinkInASharedStickyFolder(t *testing.T) {
	_, secret := theirs(t)
	shared := filepath.Join(filepath.Dir(secret), "tmp")
	if err := os.Mkdir(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(shared, 0o777|fs.ModeSticky); err != nil {
		t.Fatal(err)
	}
	path := link(t, secret, filepath.Join(shared, "values.yaml"))
	if err := os.Lchown(path, reader, reader); err != nil {
		t.Fatal(err)
	}
	refused(t, path, "a symlink another user can change")
}
