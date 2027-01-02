package setup

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

func useWritesAsOwner(t *testing.T, fn func(string) (bool, error)) {
	t.Helper()
	old := writesAsOwner
	writesAsOwner = fn
	t.Cleanup(func() { writesAsOwner = old })
}

func TestEnsureWriteDirsLeavesTheSettingsFolderToTheOwner(t *testing.T) {
	base := t.TempDir()
	grant := filepath.Join(base, "seedboxes", "alice.yaml")
	values := filepath.Join(base, "home", ".config", "s5n", "values.yaml")
	var checked string
	useWritesAsOwner(t, func(path string) (bool, error) {
		checked = path
		return true, nil
	})
	if err := ensureWriteDirs(Options{GrantPath: grant, ValuesPath: values}); err != nil {
		t.Fatal(err)
	}
	if checked != values {
		t.Fatalf("WritesAsOwner checked %q, want %q", checked, values)
	}
	if _, err := os.Stat(filepath.Dir(grant)); err != nil {
		t.Fatalf("grant folder was not made: %v", err)
	}
	if _, err := os.Stat(filepath.Dir(values)); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("settings folder exists when the owner writes it: %v", err)
	}
}

func TestEnsureWriteDirsMakesTheFolderWithoutTheOwner(t *testing.T) {
	base := t.TempDir()
	grant := filepath.Join(base, "seedboxes", "alice.yaml")
	values := filepath.Join(base, "values", "values.yaml")
	useWritesAsOwner(t, func(string) (bool, error) { return false, nil })
	if err := ensureWriteDirs(Options{GrantPath: grant, ValuesPath: values}); err != nil {
		t.Fatal(err)
	}
	info, err := os.Stat(filepath.Dir(values))
	if err != nil || !info.IsDir() {
		t.Fatalf("settings folder = %v, %v, want a folder", info, err)
	}
}

func TestEnsureWriteDirsReturnsTheOwnershipError(t *testing.T) {
	base := t.TempDir()
	boom := errors.New("ownership unknown")
	useWritesAsOwner(t, func(string) (bool, error) { return false, boom })
	err := ensureWriteDirs(Options{
		GrantPath:  filepath.Join(base, "seedboxes", "alice.yaml"),
		ValuesPath: filepath.Join(base, "values", "values.yaml"),
	})
	if !errors.Is(err, boom) {
		t.Fatalf("ensureWriteDirs = %v, want %v", err, boom)
	}
}
