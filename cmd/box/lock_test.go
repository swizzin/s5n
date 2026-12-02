package main

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/boxlock"
)

// lockGrant writes a grant naming configRoot as its config path and returns the
// file: what a command's --grant points at.
func lockGrant(t *testing.T, configRoot string) string {
	t.Helper()
	data := filepath.Join(t.TempDir(), "data")
	if err := os.Mkdir(data, 0o750); err != nil {
		t.Fatal(err)
	}
	grant := filepath.Join(t.TempDir(), "root.yaml")
	body := fmt.Sprintf("namespace: testbox\nlogin: person\nstorage:\n  data:\n    path: %s\n  config:\n    path: %s\n", data, configRoot)
	if err := os.WriteFile(grant, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return grant
}

func lockConfigRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "config")
	if err := os.Mkdir(root, 0o750); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSharedWritersRunBesideEachOther(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	first, busy, code, err := takeCommandLock("apply", []string{"--grant", grant})
	if err != nil || busy != "" || code != 0 || first == nil {
		t.Fatalf("first apply: lock %v busy %q code %d err %v", first, busy, code, err)
	}
	defer first.Close()
	second, busy, code, err := takeCommandLock("update", []string{"--grant=" + grant})
	if err != nil || busy != "" || code != 0 || second == nil {
		t.Fatalf("update beside apply: lock %v busy %q code %d err %v", second, busy, code, err)
	}
	second.Close()
}

func TestPresetBlocksAWriterWithItsOwnLine(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, busy, code, err := takeCommandLock("preset", []string{"--grant", grant})
	if err != nil || busy != "" || code != 0 || held == nil {
		t.Fatalf("preset: lock %v busy %q code %d err %v", held, busy, code, err)
	}
	defer held.Close()

	l, busy, code, err := takeCommandLock("apply", []string{"--grant", grant})
	if err != nil || l != nil {
		t.Fatalf("apply beside preset: lock %v err %v", l, err)
	}
	if want := "box preset is running: try again when it ends"; busy != want || code != 1 {
		t.Fatalf("apply beside preset = %q, exit %d; want %q, exit 1", busy, code, want)
	}
}

func TestAWriterBlocksPreset(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, _, _, err := takeCommandLock("rollback", []string{"--grant", grant})
	if err != nil || held == nil {
		t.Fatalf("rollback: lock %v err %v", held, err)
	}
	defer held.Close()

	l, busy, code, err := takeCommandLock("preset", []string{"--grant", grant})
	if err != nil || l != nil {
		t.Fatalf("preset beside a writer: lock %v err %v", l, err)
	}
	if want := "another box command is running: try again when it ends"; busy != want || code != 1 {
		t.Fatalf("preset beside a writer = %q, exit %d; want %q, exit 1", busy, code, want)
	}
}

func TestTheBusyTimerExitsZero(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, _, _, err := takeCommandLock("preset", []string{"--grant", grant})
	if err != nil || held == nil {
		t.Fatalf("preset: lock %v err %v", held, err)
	}
	defer held.Close()

	l, busy, code, err := takeCommandLock("update", []string{"--grant", grant, "--timer"})
	if err != nil || l != nil {
		t.Fatalf("timer beside preset: lock %v err %v", l, err)
	}
	if want := "box preset is running: try again when it ends"; busy != want || code != 0 {
		t.Fatalf("timer beside preset = %q, exit %d; want %q, exit 0", busy, code, want)
	}
}

func TestHelpTakesNoLock(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, _, _, err := takeCommandLock("preset", []string{"--grant", grant})
	if err != nil || held == nil {
		t.Fatalf("preset: lock %v err %v", held, err)
	}
	defer held.Close()

	for _, flag := range []string{"-h", "--help", "-help"} {
		l, busy, code, err := takeCommandLock("apply", []string{"--grant", grant, flag})
		if err != nil || busy != "" || code != 0 || l != nil {
			t.Errorf("apply %s: lock %v busy %q code %d err %v", flag, l, busy, code, err)
		}
	}
}

func TestDryRunTakesNoLock(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, _, _, err := takeCommandLock("preset", []string{"--grant", grant})
	if err != nil || held == nil {
		t.Fatalf("preset: lock %v err %v", held, err)
	}
	defer held.Close()

	l, busy, code, err := takeCommandLock("bootstrap", []string{"--grant", grant, "--dry-run"})
	if err != nil || busy != "" || code != 0 || l != nil {
		t.Fatalf("bootstrap --dry-run: lock %v busy %q code %d err %v", l, busy, code, err)
	}
}

func TestNoGrantAndABrokenGrantAreNoLock(t *testing.T) {
	root := lockConfigRoot(t)
	broken := filepath.Join(t.TempDir(), "root.yaml")
	if err := os.WriteFile(broken, []byte("namespace: [\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	noConfig := filepath.Join(t.TempDir(), "root.yaml")
	if err := os.WriteFile(noConfig, []byte("namespace: testbox\nstorage:\n  data:\n    path: /srv/data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = root
	for _, grant := range []string{
		filepath.Join(t.TempDir(), "absent.yaml"),
		broken,
		noConfig,
	} {
		l, busy, code, err := takeCommandLock("apply", []string{"--grant", grant})
		if err != nil || busy != "" || code != 0 || l != nil {
			t.Errorf("%s: lock %v busy %q code %d err %v; want no lock and no error", grant, l, busy, code, err)
		}
	}
}

func TestGrantFlagSpellingsReachTheSameRoot(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	for _, args := range [][]string{
		{"--grant", grant},
		{"-grant", grant},
		{"--grant=" + grant},
		{"-grant=" + grant},
	} {
		l, busy, code, err := takeCommandLock("apply", args)
		if err != nil || busy != "" || code != 0 || l == nil {
			t.Errorf("%v: lock %v busy %q code %d err %v", args, l, busy, code, err)
			continue
		}
		if _, err := os.Stat(filepath.Join(root, ".box", "lock")); err != nil {
			t.Errorf("%v: the lock was not taken under the grant's config root: %v", args, err)
		}
		l.Close()
	}
}

func TestMigrateDiscoverTakesNoLock(t *testing.T) {
	l, busy, code, err := takeCommandLock("migrate", []string{"discover"})
	if err != nil || busy != "" || code != 0 || l != nil {
		t.Fatalf("migrate discover: lock %v busy %q code %d err %v", l, busy, code, err)
	}
}

// packageStringConstants reads every `name = "value"` in the package's const
// blocks, so a command's constant resolves without this test naming it.
func packageStringConstants(t *testing.T) map[string]string {
	t.Helper()
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	assign := regexp.MustCompile(`^\s*([A-Za-z_][A-Za-z0-9_]*)\s*=\s*"([^"]*)"`)
	consts := map[string]string{}
	for _, file := range files {
		src, err := os.ReadFile(file)
		if err != nil {
			t.Fatal(err)
		}
		inConst := false
		for _, line := range strings.Split(string(src), "\n") {
			trimmed := strings.TrimSpace(line)
			if strings.HasPrefix(trimmed, "const (") {
				inConst = true
				continue
			}
			if inConst && trimmed == ")" {
				inConst = false
				continue
			}
			if !inConst {
				continue
			}
			if m := assign.FindStringSubmatch(line); m != nil {
				consts[m[1]] = m[2]
			}
		}
	}
	return consts
}

// dispatchCommands reads main.go's switch and returns every command it
// dispatches, so a new case cannot ship without a lock decision.
func dispatchCommands(t *testing.T) []string {
	t.Helper()
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatal(err)
	}
	consts := packageStringConstants(t)
	var names []string
	inSwitch := false
	for _, line := range strings.Split(string(src), "\n") {
		trimmed := strings.TrimSpace(line)
		if trimmed == "switch os.Args[1] {" {
			inSwitch = true
			continue
		}
		if !inSwitch {
			continue
		}
		if trimmed == "}" {
			inSwitch = false
			continue
		}
		if !strings.HasPrefix(trimmed, "case ") {
			continue
		}
		body := strings.TrimSuffix(strings.TrimPrefix(trimmed, "case "), ":")
		for _, part := range strings.Split(body, ",") {
			name := strings.TrimSpace(part)
			if name == "default" {
				continue
			}
			if value, ok := consts[name]; ok {
				name = value
			} else if strings.HasPrefix(name, `"`) {
				name = strings.Trim(name, `"`)
			} else {
				t.Fatalf("main.go dispatches %q, and this test cannot resolve it to a command name", name)
			}
			names = append(names, name)
		}
	}
	return names
}

func TestEveryDispatchCommandHasALockDecision(t *testing.T) {
	names := dispatchCommands(t)
	if len(names) < 5 {
		t.Fatalf("read %v from main.go's switch: the parse found no commands", names)
	}
	for _, name := range names {
		if _, ok := commandLockMode(name, nil); !ok {
			t.Errorf("main.go dispatches %q, and commandLocks has no decision for it", name)
		}
	}
}

func TestTheDispatchTableCoversTheCommandsThatMatter(t *testing.T) {
	want := map[string]boxlock.Mode{
		"bootstrap": boxlock.ModeShared,
		"apply":     boxlock.ModeShared,
		"status":    boxlock.ModeNone,
		"preset":    boxlock.ModeExclusive,
	}
	for name, mode := range want {
		got, ok := commandLockMode(name, nil)
		if !ok || got != mode {
			t.Errorf("%s = %v, %v; want %v", name, got, ok, mode)
		}
	}
}
