package main

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/selfupdate"
)

// boxInstallTest is the install against a directory: the host will run the unit,
// and every seam is a value the test chose.
func boxInstallTest(t *testing.T, target string) (*unitBox, *bytes.Buffer) {
	t.Helper()
	var buf bytes.Buffer
	return &unitBox{
		root: true, systemd: true,
		own:    func() (string, error) { return filepath.Join(t.TempDir(), "box"), nil },
		target: target, version: "0.7.0",
	}, &buf
}

func TestUnitBoxInstallsTheRunningBox(t *testing.T) {
	target := filepath.Join(t.TempDir(), "usr-local-bin", "box")
	if err := os.MkdirAll(filepath.Dir(target), 0o755); err != nil {
		t.Fatal(err)
	}
	box, buf := boxInstallTest(t, target)
	box.install = selfupdate.InstallRunning

	path, ok := box.binary(&say.Plain{W: buf})
	if !ok || path != target {
		t.Fatalf("binary = %q, %v, want the installed box", path, ok)
	}
	running, err := os.ReadFile("/proc/self/exe")
	if err != nil {
		t.Fatal(err)
	}
	installed, err := os.ReadFile(target)
	if err != nil {
		t.Fatalf("the running box was not installed: %v", err)
	}
	if !bytes.Equal(installed, running) {
		t.Fatal("the installed file is not the binary that was running")
	}
	if want := "✓ box            installed at " + target + "\n"; !strings.Contains(buf.String(), want) {
		t.Fatalf("the row is not %q:\n%s", want, buf.String())
	}
}

func TestUnitBoxLeavesANewerInstalledBox(t *testing.T) {
	box, buf := boxInstallTest(t, "/usr/local/bin/box")
	var asked selfupdate.InstallOptions
	box.install = func(o selfupdate.InstallOptions) (selfupdate.Installed, error) {
		asked = o
		return selfupdate.Installed{Path: o.Path, Kept: "0.7.1"}, nil
	}
	path, ok := box.binary(&say.Plain{W: buf})
	if !ok || path != "/usr/local/bin/box" {
		t.Fatalf("binary = %q, %v, want the newer box already there", path, ok)
	}
	if asked.Path != "/usr/local/bin/box" || asked.Version != "0.7.0" {
		t.Fatalf("the install was asked for %+v", asked)
	}
	want := "· box            0.7.1 is newer, so it runs from /usr/local/bin/box\n"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("the row is not %q:\n%s", want, buf.String())
	}
}

func TestUnitBoxSaysNothingWhenThisIsTheInstalledBox(t *testing.T) {
	box, buf := boxInstallTest(t, "/usr/local/bin/box")
	box.install = func(o selfupdate.InstallOptions) (selfupdate.Installed, error) {
		return selfupdate.Installed{Path: o.Path}, nil
	}
	if path, ok := box.binary(&say.Plain{W: buf}); !ok || path != "/usr/local/bin/box" {
		t.Fatalf("binary = %q, %v", path, ok)
	}
	if buf.Len() != 0 {
		t.Fatalf("a run already on the installed box said something:\n%s", buf.String())
	}
}

// One install per process: the second unit asks and gets the same answer, with
// no second row and no second copy.
func TestUnitBoxInstallsOnce(t *testing.T) {
	box, buf := boxInstallTest(t, "/usr/local/bin/box")
	var calls int
	box.install = func(o selfupdate.InstallOptions) (selfupdate.Installed, error) {
		calls++
		return selfupdate.Installed{Path: o.Path, Changed: true}, nil
	}
	for i := 0; i < 2; i++ {
		if path, ok := box.binary(&say.Plain{W: buf}); !ok || path != "/usr/local/bin/box" {
			t.Fatalf("binary = %q, %v", path, ok)
		}
	}
	if calls != 1 {
		t.Fatalf("the install ran %d times, want once", calls)
	}
	if got := strings.Count(buf.String(), "installed at /usr/local/bin/box"); got != 1 {
		t.Fatalf("the install row printed %d times:\n%s", got, buf.String())
	}
}

func TestUnitBoxInstallsNothingForAUnitDir(t *testing.T) {
	own := filepath.Join(t.TempDir(), "box")
	box := &unitBox{
		unitDir: t.TempDir(),
		own:     func() (string, error) { return own, nil },
		install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
			t.Fatal("a --unit-dir run installed box")
			return selfupdate.Installed{}, nil
		},
	}
	if path, ok := box.binary(&say.Plain{W: &bytes.Buffer{}}); !ok || path != own {
		t.Fatalf("binary = %q, %v, want this process's box %s", path, ok, own)
	}
}

// A failed install falls back only to a file root alone can replace, and says
// what did not happen.
func TestUnitBoxFallsBackToARootOwnedBox(t *testing.T) {
	own := filepath.Join(t.TempDir(), "box")
	box := &unitBox{
		root: true, systemd: true, target: "/usr/local/bin/box",
		own: func() (string, error) { return own, nil },
		install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
			return selfupdate.Installed{}, errors.New("read-only file system")
		},
		rootFile: func(string) error { return nil },
	}
	var buf bytes.Buffer
	path, ok := box.binary(&say.Plain{W: &buf})
	if !ok || path != own {
		t.Fatalf("binary = %q, %v, want the root-owned file %s", path, ok, own)
	}
	want := "! box            not installed at /usr/local/bin/box: read-only file system\n"
	if !strings.Contains(buf.String(), want) {
		t.Fatalf("the row is not %q:\n%s", want, buf.String())
	}
}

// A file a user can replace is never what a root unit runs: the unit is skipped
// instead, with the reason.
func TestUnitBoxRefusesAnUnsafeBox(t *testing.T) {
	box := &unitBox{
		root: true, systemd: true, target: "/usr/local/bin/box",
		own: func() (string, error) { return "/home/example/box", nil },
		install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
			return selfupdate.Installed{}, errors.New("read-only file system")
		},
		rootFile: func(string) error { return errors.New("/home/example is not root's") },
	}
	var buf bytes.Buffer
	if path, ok := box.binary(&say.Plain{W: &buf}); ok {
		t.Fatalf("binary = %q, want no path a unit may run", path)
	}
	if want := "box is not at /usr/local/bin/box and the running one is not root's alone"; box.why != want {
		t.Fatalf("why = %q, want %q", box.why, want)
	}
}

// A host that is not root, or has no systemd, never installs: nothing there
// runs a unit.
func TestUnitBoxInstallsNothingWhereNoUnitRuns(t *testing.T) {
	for _, c := range []struct {
		name          string
		root, systemd bool
	}{
		{"a user", false, true},
		{"root without systemd", true, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			own := filepath.Join(t.TempDir(), "box")
			box := &unitBox{
				root: c.root, systemd: c.systemd,
				own: func() (string, error) { return own, nil },
				install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
					t.Fatal("a host that runs no unit installed box")
					return selfupdate.Installed{}, nil
				},
			}
			if path, ok := box.binary(&say.Plain{W: &bytes.Buffer{}}); !ok || path != own {
				t.Fatalf("binary = %q, %v, want this process's box %s", path, ok, own)
			}
		})
	}
}

// The unit's own file is the one root alone can replace; RootFile is the rule,
// and boxPath resolves a link so the file it asks about is the one that runs.
func TestUnitBoxUsesTheRootFileRule(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("as root every file is root's own")
	}
	own, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	box := &unitBox{
		root: true, systemd: true, target: "/usr/local/bin/box",
		own: func() (string, error) { return boxPath() },
		install: func(selfupdate.InstallOptions) (selfupdate.Installed, error) {
			return selfupdate.Installed{}, errors.New("read-only file system")
		},
	}
	if path, ok := box.binary(&say.Plain{W: &bytes.Buffer{}, Err: &bytes.Buffer{}}); ok {
		t.Fatalf("binary = %q, want no unit for the test binary at %s", path, own)
	}
}
