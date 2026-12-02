package selfupdate

import (
	"bytes"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
)

// runningBox is this test process's own binary: the bytes an install copies,
// because /proc/self/exe is the file that is running.
func runningBox(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatalf("reading the running binary: %v", err)
	}
	return data
}

func installTarget(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.Mkdir(filepath.Join(dir, "bin"), 0o755); err != nil {
		t.Fatal(err)
	}
	return filepath.Join(dir, "bin", "box")
}

func TestInstallRunningCopiesTheRunningBinary(t *testing.T) {
	target := installTarget(t)
	want := runningBox(t)

	got, err := InstallRunning(InstallOptions{Path: target, Version: "0.7.0"})
	if err != nil {
		t.Fatalf("InstallRunning: %v", err)
	}
	if !got.Changed || got.Path != target || got.Kept != "" {
		t.Fatalf("InstallRunning = %+v, want a change at %s", got, target)
	}
	copied, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("reading the installed box: %v", err)
	}
	if !bytes.Equal(copied, want) {
		t.Fatal("the installed file is not a copy of the binary that is running")
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if perm := info.Mode().Perm(); perm != 0o755 {
		t.Fatalf("the installed box is mode %04o, want 0755", perm)
	}
	if _, err := os.Stat(target + ".previous"); !errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("a first install kept a previous box: %v", err)
	}
}

func TestInstallRunningKeepsTheBoxItReplaces(t *testing.T) {
	target := installTarget(t)
	old := []byte("the box that was here")
	if err := os.WriteFile(target, old, 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := InstallRunning(InstallOptions{Path: target, Version: "0.7.0",
		InstalledVersion: func(string) (string, error) { return "0.6.8", nil }})
	if err != nil {
		t.Fatalf("InstallRunning: %v", err)
	}
	if !got.Changed {
		t.Fatalf("InstallRunning = %+v, want the older box replaced", got)
	}
	previous, err := os.ReadFile(target + ".previous")
	if err != nil {
		t.Fatalf("the box that was replaced was not kept: %v", err)
	}
	if !bytes.Equal(previous, old) {
		t.Fatalf("box.previous is %q, want the box that was there", previous)
	}
}

func TestInstallRunningDoesNothingWhenThisIsTheInstalledBox(t *testing.T) {
	target := installTarget(t)
	want := runningBox(t)
	if err := os.WriteFile(target, want, 0o755); err != nil {
		t.Fatal(err)
	}

	// Self is the file at the target: the same inode is running.
	got, err := InstallRunning(InstallOptions{Path: target, Version: "0.7.0", Self: target,
		InstalledVersion: func(string) (string, error) {
			t.Fatal("a run from the installed box asked it for its version")
			return "", nil
		}})
	if err != nil {
		t.Fatalf("InstallRunning: %v", err)
	}
	if got.Changed || got.Path != target {
		t.Fatalf("InstallRunning = %+v, want nothing changed at %s", got, target)
	}
	if info, err := os.Stat(target); err != nil || info.Size() != int64(len(want)) {
		t.Fatalf("the installed box changed: %v", err)
	}
}

func TestInstallRunningLeavesANewerInstalledBox(t *testing.T) {
	target := installTarget(t)
	installed := []byte("a newer box")
	if err := os.WriteFile(target, installed, 0o755); err != nil {
		t.Fatal(err)
	}

	got, err := InstallRunning(InstallOptions{Path: target, Version: "0.7.0",
		InstalledVersion: func(path string) (string, error) {
			if path != target {
				t.Fatalf("read the version of %s, want %s", path, target)
			}
			return "0.7.1", nil
		}})
	if err != nil {
		t.Fatalf("InstallRunning: %v", err)
	}
	if got.Changed || got.Kept != "0.7.1" {
		t.Fatalf("InstallRunning = %+v, want 0.7.1 kept", got)
	}
	if data, err := os.ReadFile(target); err != nil || !bytes.Equal(data, installed) {
		t.Fatalf("the newer box was replaced: %v", err)
	}
}

func TestInstallRunningReplacesAnOlderOrEqualInstalledBox(t *testing.T) {
	for _, c := range []struct {
		name      string
		running   string
		installed string
	}{
		{name: "an older release", running: "0.7.0", installed: "0.6.8"},
		{name: "the same release", running: "0.7.0", installed: "0.7.0"},
		{name: "a development build ahead of the release", running: "0.7.0-dev.0f11cb6", installed: "0.6.8"},
		{name: "an installed box that cannot answer its version", running: "0.7.0", installed: "garbage"},
	} {
		t.Run(c.name, func(t *testing.T) {
			target := installTarget(t)
			if err := os.WriteFile(target, []byte("another box"), 0o755); err != nil {
				t.Fatal(err)
			}
			got, err := InstallRunning(InstallOptions{Path: target, Version: c.running,
				InstalledVersion: func(string) (string, error) { return c.installed, nil }})
			if err != nil {
				t.Fatalf("InstallRunning: %v", err)
			}
			if !got.Changed || got.Kept != "" {
				t.Fatalf("InstallRunning = %+v, want a change over %q", got, c.installed)
			}
			if data, err := os.ReadFile(target); err != nil || !bytes.Equal(data, runningBox(t)) {
				t.Fatalf("the target is not the running binary: %v", err)
			}
		})
	}
}

func TestInstallRunningReplacesABoxThatDoesNotAnswer(t *testing.T) {
	target := installTarget(t)
	if err := os.WriteFile(target, []byte("not a box"), 0o755); err != nil {
		t.Fatal(err)
	}
	got, err := InstallRunning(InstallOptions{Path: target, Version: "0.7.0",
		InstalledVersion: func(string) (string, error) { return "", errors.New("exec format error") }})
	if err != nil {
		t.Fatalf("InstallRunning: %v", err)
	}
	if !got.Changed {
		t.Fatalf("InstallRunning = %+v, want the file replaced", got)
	}
}

func TestInstallRunningRefusesNoPath(t *testing.T) {
	if _, err := InstallRunning(InstallOptions{Version: "0.7.0"}); err == nil {
		t.Fatal("InstallRunning ran with no target")
	}
}
