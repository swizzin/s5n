package homelink

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"golang.org/x/sys/unix"
)

func TestOwnerFileReadsWritesAndRemoves(t *testing.T) {
	uid, gid := os.Geteuid(), os.Getegid()
	home := t.TempDir()
	if err := Write(home, ".config/s5n/values.yaml", []byte("apps:\n  a: 1\n"), 0o640, uid, gid); err != nil {
		t.Fatalf("write: %v", err)
	}
	for _, dir := range []string{".config", ".config/s5n"} {
		info, err := os.Stat(filepath.Join(home, dir))
		if err != nil {
			t.Fatal(err)
		}
		st := info.Sys().(*syscall.Stat_t)
		if !info.IsDir() || info.Mode().Perm() != 0o700 || int(st.Uid) != uid || int(st.Gid) != gid {
			t.Errorf("%s = %v owned %d:%d, want a 0700 directory owned %d:%d", dir, info.Mode(), st.Uid, st.Gid, uid, gid)
		}
	}
	target := filepath.Join(home, ".config/s5n/values.yaml")
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	if info.Mode().Perm() != 0o640 || int(st.Uid) != uid || int(st.Gid) != gid {
		t.Fatalf("values = %v owned %d:%d, want 0640 owned %d:%d", info.Mode(), st.Uid, st.Gid, uid, gid)
	}
	data, mode, err := Read(home, ".config/s5n/values.yaml", uid, gid, 1<<20)
	if err != nil {
		t.Fatalf("read: %v", err)
	}
	if string(data) != "apps:\n  a: 1\n" || mode.Perm() != 0o640 {
		t.Fatalf("read = %q %v, want the bytes and 0640", data, mode.Perm())
	}
	gotMode, err := Stat(home, ".config/s5n/values.yaml", uid, gid)
	if err != nil || gotMode.Perm() != 0o640 {
		t.Fatalf("stat = %v, %v, want 0640", gotMode, err)
	}
	if err := Write(home, ".config/s5n/values.yaml", []byte("x: 2\n"), 0o644, uid, gid); err != nil {
		t.Fatalf("rewrite: %v", err)
	}
	if data, _, err := Read(home, ".config/s5n/values.yaml", uid, gid, 1<<20); err != nil || string(data) != "x: 2\n" {
		t.Fatalf("after rewrite read = %q, %v", data, err)
	}
	if err := Remove(home, ".config/s5n/values.yaml", uid, gid); err != nil {
		t.Fatalf("remove: %v", err)
	}
	if _, _, err := Read(home, ".config/s5n/values.yaml", uid, gid, 1<<20); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("read after remove = %v, want not exist", err)
	}
	if err := Remove(home, ".config/s5n/values.yaml", uid, gid); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("remove after remove = %v, want not exist", err)
	}
	if err := Writable(home, ".config/s5n/values.yaml", uid, gid); err != nil {
		t.Fatalf("writable existing tree: %v", err)
	}
	fresh := t.TempDir()
	if err := Writable(fresh, ".config/s5n/values.yaml", uid, gid); err != nil {
		t.Fatalf("writable fresh home: %v", err)
	}
	if _, err := os.Stat(filepath.Join(fresh, ".config")); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("ownerWritable made .config: %v", err)
	}
}

//nolint:gocognit // one test walks the table of cases
func TestOwnerFileRefusesHostileNames(t *testing.T) {
	uid, gid := os.Geteuid(), os.Getegid()
	targetDir := t.TempDir()
	secret := filepath.Join(targetDir, "secret")
	if err := os.WriteFile(secret, []byte("root's secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := map[string]func(home, path string) error{
		"a symlink to a file": func(home, path string) error {
			return os.Symlink(secret, path)
		},
		"a symlink for .config": func(home, path string) error {
			return os.Symlink(targetDir, filepath.Join(home, ".config"))
		},
		"a pipe": func(home, path string) error {
			return unix.Mkfifo(path, 0o600)
		},
		"a folder": func(home, path string) error {
			return os.Mkdir(path, 0o700)
		},
	}
	for name, put := range cases {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			values := filepath.Join(home, ".config", "s5n", "values.yaml")
			if name == "a symlink for .config" {
				if err := put(home, values); err != nil {
					t.Fatal(err)
				}
			} else {
				if err := os.MkdirAll(filepath.Dir(values), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := put(home, values); err != nil {
					t.Fatal(err)
				}
			}
			if _, _, err := Read(home, ".config/s5n/values.yaml", uid, gid, 1<<20); err == nil {
				t.Errorf("read succeeded")
			}
			if _, err := Stat(home, ".config/s5n/values.yaml", uid, gid); err == nil {
				t.Errorf("stat succeeded")
			}
			if err := Write(home, ".config/s5n/values.yaml", []byte("mine"), 0o640, uid, gid); err == nil {
				t.Errorf("write succeeded")
			}
			if err := Remove(home, ".config/s5n/values.yaml", uid, gid); err == nil {
				t.Errorf("remove succeeded")
			}
			got, err := os.ReadFile(secret)
			if err != nil || string(got) != "root's secret" {
				t.Fatalf("the target changed: %q, %v", got, err)
			}
			if info, err := os.Lstat(values); err == nil && name == "a symlink to a file" && info.Mode()&fs.ModeSymlink == 0 {
				t.Errorf("the symlink was replaced: %v", info.Mode())
			}
		})
	}
}

func TestOwnerFileActsAsAnotherUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	const uid, gid = 4310, 4311
	base, err := os.MkdirTemp("/var", "ownerfile-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(home, uid, gid); err != nil {
		t.Fatal(err)
	}
	rootOnly := filepath.Join(base, "root-only")
	if err := os.Mkdir(rootOnly, 0o700); err != nil {
		t.Fatal(err)
	}
	secret := filepath.Join(rootOnly, "secret")
	if err := os.WriteFile(secret, []byte("root's secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := Writable(home, ".config/s5n/values.yaml", uid, gid); err != nil {
		t.Fatalf("writable home: %v", err)
	}
	if err := Writable(rootOnly, "values.yaml", uid, gid); err == nil {
		t.Fatal("root-only folder reported writable by uid 4310")
	}
	if err := Write(home, ".config/s5n/values.yaml", []byte("x: 1\n"), 0o640, uid, gid); err != nil {
		t.Fatalf("write as uid 4310: %v", err)
	}
	info, err := os.Stat(filepath.Join(home, ".config/s5n/values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	st := info.Sys().(*syscall.Stat_t)
	if int(st.Uid) != uid || int(st.Gid) != gid || info.Mode().Perm() != 0o640 {
		t.Fatalf("written file owned %d:%d mode %v, want %d:%d 0640", st.Uid, st.Gid, info.Mode(), uid, gid)
	}
	if data, _, err := Read(home, ".config/s5n/values.yaml", uid, gid, 1<<20); err != nil || string(data) != "x: 1\n" {
		t.Fatalf("read as uid 4310 = %q, %v", data, err)
	}
	rootFile := filepath.Join(home, ".config/s5n/root-values.yaml")
	if err := os.WriteFile(rootFile, []byte("root: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(rootFile, 0, 0); err != nil {
		t.Fatal(err)
	}
	if data, _, err := Read(home, ".config/s5n/root-values.yaml", uid, gid, 1<<20); err != nil || string(data) != "root: 1\n" {
		t.Fatalf("read root-owned 0644 file as uid 4310 = %q, %v", data, err)
	}
	hostile := filepath.Join(base, "hostile")
	if err := os.Mkdir(hostile, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(hostile, uid, gid); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(secret, filepath.Join(hostile, "values.yaml")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Read(hostile, "values.yaml", uid, gid, 1<<20); err == nil {
		t.Fatal("read a root-owned target through a symlink")
	}
	if err := Write(hostile, "values.yaml", []byte("x"), 0o640, uid, gid); err == nil {
		t.Fatal("wrote through a symlink to a root file")
	}
	if err := Remove(hostile, "values.yaml", uid, gid); err == nil {
		t.Fatal("removed a symlink to a root file")
	}
	if got, err := os.ReadFile(secret); err != nil || string(got) != "root's secret" {
		t.Fatalf("the root file changed: %q, %v", got, err)
	}
	if _, err := os.Stat(secret); err != nil {
		t.Fatalf("the root file is gone: %v", err)
	}
}

func TestOwnerFileReadsRootOwnedFile(t *testing.T) {
	uid, gid := os.Geteuid(), os.Getegid()
	home := t.TempDir()
	if err := os.MkdirAll(filepath.Join(home, ".config/box"), 0o755); err != nil {
		t.Fatal(err)
	}
	values := filepath.Join(home, ".config/box/values.yaml")
	if err := os.WriteFile(values, []byte("x: 1\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(values, 0o644); err != nil {
		t.Fatal(err)
	}
	if os.Geteuid() == 0 {
		if err := os.Chown(values, 0, 0); err != nil {
			t.Fatal(err)
		}
	}
	data, mode, err := Read(home, ".config/box/values.yaml", uid, gid, 1<<20)
	if err != nil || string(data) != "x: 1\n" || mode.Perm() != 0o644 {
		t.Fatalf("Read root-owned 0644 = %q %v, %v", data, mode, err)
	}
}

func TestOwnerFileRefusesAnotherUsersFile(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root")
	}
	const uid, gid, other = 4310, 4311, 4312
	base, err := os.MkdirTemp("/var", "ownerfile-other-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	if err := os.Chmod(base, 0o755); err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	if err := os.Mkdir(home, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Chown(home, uid, gid); err != nil {
		t.Fatal(err)
	}
	if err := Write(home, ".config/s5n/values.yaml", []byte("x: 1\n"), 0o644, uid, gid); err != nil {
		t.Fatalf("write: %v", err)
	}
	if err := os.Chown(filepath.Join(home, ".config/s5n/values.yaml"), other, gid); err != nil {
		t.Fatal(err)
	}
	if _, _, err := Read(home, ".config/s5n/values.yaml", uid, gid, 1<<20); err == nil {
		t.Fatal("Read accepted a file owned by another user")
	}
	if _, err := Stat(home, ".config/s5n/values.yaml", uid, gid); err == nil {
		t.Fatal("Stat accepted a file owned by another user")
	}
}

func TestOwnerFileHardLinkDoesNotChangeTarget(t *testing.T) {
	uid, gid := os.Geteuid(), os.Getegid()
	home := t.TempDir()
	secret := filepath.Join(t.TempDir(), "secret")
	if err := os.WriteFile(secret, []byte("root's secret"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(secret, filepath.Join(home, "values.yaml")); err != nil {
		t.Fatal(err)
	}
	if err := Write(home, "values.yaml", []byte("mine"), 0o640, uid, gid); err != nil {
		t.Fatalf("Write over a hard link: %v", err)
	}
	if got, err := os.ReadFile(secret); err != nil || string(got) != "root's secret" {
		t.Fatalf("target after Write = %q, %v", got, err)
	}
	if got, err := os.ReadFile(filepath.Join(home, "values.yaml")); err != nil || string(got) != "mine" {
		t.Fatalf("written file = %q, %v", got, err)
	}
}
