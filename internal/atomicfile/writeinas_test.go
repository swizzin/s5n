package atomicfile

import (
	"os"
	"path/filepath"
	"syscall"
	"testing"
)

// writeInAsRoot is a root over dir, closed when the test ends.
func writeInAsRoot(t *testing.T, dir string) *os.Root {
	t.Helper()
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { root.Close() })
	return root
}

func TestWriteInAsKeepsTheOwnerAndMode(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "qBittorrent.conf")
	if err := os.WriteFile(path, []byte("[BitTorrent]\n"), 0o640); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	root := writeInAsRoot(t, dir)
	if err := WriteInAs(root, "qBittorrent.conf", []byte("[BitTorrent]\nSession\\MaxConnections=1000\n"), 0o640, int(st.Uid), int(st.Gid)); err != nil {
		t.Fatalf("WriteInAs: %v", err)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "[BitTorrent]\nSession\\MaxConnections=1000\n" {
		t.Fatalf("the file holds %q", got)
	}
	info, err = os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Errorf("mode = %o, want 640: the app must be able to read what box wrote", info.Mode().Perm())
	}
	st2 := info.Sys().(*syscall.Stat_t)
	if st2.Uid != st.Uid || st2.Gid != st.Gid {
		t.Errorf("owner = %d:%d, want %d:%d", st2.Uid, st2.Gid, st.Uid, st.Gid)
	}
	// The temporary name is gone: box never leaves one in a directory an app reads.
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	if len(entries) != 1 || entries[0].Name() != "qBittorrent.conf" {
		t.Fatalf("the directory holds %v, want the one file", entries)
	}
}

// A link at the name is replaced, never followed: the write that lands there is box's own
// temp file and the link's target is untouched.
func TestWriteInAsDoesNotFollowALinkAtTheName(t *testing.T) {
	dir := t.TempDir()
	target := filepath.Join(t.TempDir(), "elsewhere.conf")
	if err := os.WriteFile(target, []byte("not box's"), 0o600); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(dir, "qBittorrent.conf")
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	root := writeInAsRoot(t, dir)
	if err := WriteInAs(root, "qBittorrent.conf", []byte("box's"), 0o600, os.Geteuid(), os.Getegid()); err != nil {
		t.Fatalf("WriteInAs: %v", err)
	}
	if got, err := os.ReadFile(target); err != nil || string(got) != "not box's" {
		t.Fatalf("the link's target holds %q (%v), want it untouched", got, err)
	}
	info, err := os.Lstat(path)
	if err != nil {
		t.Fatal(err)
	}
	if !info.Mode().IsRegular() {
		t.Fatalf("the name is still a link: %v", info.Mode())
	}
}
