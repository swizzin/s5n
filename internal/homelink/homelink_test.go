package homelink

import (
	"errors"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestMakeNeverReplacesWhatHasTheName(t *testing.T) {
	const target = "/srv/s5n/alice/config"
	elsewhere := t.TempDir()
	for name, tc := range map[string]struct {
		put  func(path string) error
		want Outcome
		link string
	}{
		"nothing":       {want: Made, link: target},
		"the same link": {put: func(p string) error { return os.Symlink(target+"/", p) }, want: Already, link: target + "/"},
		"another link":  {put: func(p string) error { return os.Symlink(elsewhere, p) }, want: Taken, link: elsewhere},
		"a broken link": {put: func(p string) error { return os.Symlink("/no/such", p) }, want: Taken, link: "/no/such"},
		"a file":        {put: func(p string) error { return os.WriteFile(p, []byte("mine"), 0o600) }, want: Taken},
		"a folder":      {put: func(p string) error { return os.Mkdir(p, 0o700) }, want: Taken},
	} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			path := filepath.Join(home, "config")
			if tc.put != nil {
				if err := tc.put(path); err != nil {
					t.Fatal(err)
				}
			}
			got, err := Make(home, "config", target, os.Geteuid(), os.Getegid())
			if err != nil || got != tc.want {
				t.Fatalf("Make = %v, %v, want %v", got, err, tc.want)
			}
			if link, _ := os.Readlink(path); link != tc.link {
				t.Errorf("the name links to %q, want %q", link, tc.link)
			}
		})
	}
	if left, _ := os.ReadDir(elsewhere); len(left) != 0 {
		t.Errorf("Make wrote through a link: %v", left)
	}
}

func TestRootActsWithTheUsersRights(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	const uid, gid = 4310, 4311
	base, err := os.MkdirTemp("/var", "homelink-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	home, rootOnly := filepath.Join(base, "home"), filepath.Join(base, "root-only")
	for _, dir := range []string{home, rootOnly} {
		if err := os.Mkdir(dir, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chown(home, uid, gid); err != nil {
		t.Fatal(err)
	}
	if err := Writable(home, ".", uid, gid); err != nil {
		t.Errorf("the user's own home: %v", err)
	}
	if got, err := Make(home, "config", "/x", uid, gid); err != nil || got != Made {
		t.Fatalf("Make = %v, %v", got, err)
	}
	info, err := os.Lstat(filepath.Join(home, "config"))
	if err != nil {
		t.Fatal(err)
	}
	if st := info.Sys().(*syscall.Stat_t); st.Uid != uid || st.Gid != gid {
		t.Errorf("the link belongs to %d:%d", st.Uid, st.Gid)
	}

	if err := Writable(rootOnly, ".", uid, gid); !errors.Is(err, unix.EACCES) {
		t.Errorf("Writable on root's folder = %v, want EACCES", err)
	}
	if err := os.Symlink(rootOnly, filepath.Join(home, "swapped")); err != nil {
		t.Fatal(err)
	}
	for _, dir := range []string{rootOnly, filepath.Join(home, "swapped")} {
		if _, err := Make(dir, "config", "/x", uid, gid); !errors.Is(err, unix.EACCES) {
			t.Errorf("Make in %s = %v, want EACCES", dir, err)
		}
	}
	for range 50 {
		if err := os.WriteFile(filepath.Join(rootOnly, "still-root"), nil, 0o600); err != nil {
			t.Fatalf("root lost its rights: %v", err)
		}
	}
}
