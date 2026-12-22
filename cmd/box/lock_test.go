package main

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/boxlock"
	"github.com/swizzin/s5n/internal/update"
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
	body := fmt.Sprintf("namespace: testbox\nlogin: person\ngateway:\n  host: box.example.com\nallow: [all]\nglobal:\n  puid: %d\nstorage:\n  data:\n    path: %s\n  config:\n    path: %s\n", os.Geteuid(), data, configRoot)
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

func TestWritersRunOneAtATime(t *testing.T) {
	noLockWait(t)
	grant := lockGrant(t, lockConfigRoot(t))
	first, busy, code, err := takeCommandLock(context.Background(), "apply", []string{"--grant", grant})
	if err != nil || busy != "" || code != 0 || !first.Alone() {
		t.Fatalf("first apply: lock %v busy %q code %d err %v", first, busy, code, err)
	}
	defer first.Close()
	for _, command := range []string{"apply", "update", "rollback", "pin", "configure", "preset"} {
		l, busy, code, err := takeCommandLock(context.Background(), command, []string{"--grant=" + grant})
		if err != nil || busy != busyLine || code != 1 || l != nil {
			t.Errorf("%s beside apply: lock %v busy %q code %d err %v", command, l, busy, code, err)
		}
	}
	if l, busy, code, err := takeCommandLock(context.Background(), "update", []string{"--grant", grant, "--check"}); err != nil || busy != "" || code != 0 || l != nil {
		t.Errorf("update --check beside apply: lock %v busy %q code %d err %v", l, busy, code, err)
	}
}

// A person's command waits out a timer wake with nothing to do; the timer never waits.
func TestACommandWaitsForAShortOne(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, err := boxlock.Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	previous := commandLockHost
	commandLockHost = func() boxlock.Host {
		return boxlock.Host{Sleep: func(context.Context, time.Duration) error { return held.Close() }}
	}
	t.Cleanup(func() { commandLockHost = previous })
	if l, busy, _, err := takeCommandLock(context.Background(), "update", []string{"--grant", grant, "--timer"}); l != nil || busy != busyLine || err != nil {
		t.Fatalf("the timer: lock %v busy %q err %v", l, busy, err)
	}
	l, busy, _, err := takeCommandLock(context.Background(), "apply", []string{"--grant", grant})
	if err != nil || busy != "" || !l.Alone() {
		t.Fatalf("apply after the wake: lock %v busy %q err %v", l, busy, err)
	}
	l.Close()
}

// update runs an older box to step a release over the floor, and that box takes the lock.
func TestAnotherBoxCanTakeTheLockInside(t *testing.T) {
	noLockWait(t)
	root := lockConfigRoot(t)
	args := []string{"--grant", lockGrant(t, root)}
	lock, _, _, err := takeCommandLock(context.Background(), "update", args)
	if err != nil {
		t.Fatal(err)
	}
	heldLock = lock
	t.Cleanup(func() { heldLock.Close(); heldLock = nil })
	err = withoutLock(context.Background(), "update", args, func() error {
		inner, err := boxlock.Exclusive(root, os.Geteuid())
		if err != nil {
			return err
		}
		return inner.Close()
	})
	if err != nil || !heldLock.Alone() {
		t.Fatalf("withoutLock = %v, lock %v", err, heldLock)
	}
	if _, err := boxlock.Exclusive(root, os.Geteuid()); err == nil {
		t.Fatal("the lock was not taken again")
	}
}

// noLockWait is a user's run whose polls answer at once.
func noLockWait(t *testing.T) {
	t.Helper()
	previous := commandLockHost
	commandLockHost = func() boxlock.Host { return boxlock.Host{Sleep: fastLockSleep} }
	t.Cleanup(func() { commandLockHost = previous })
}

func TestPresetBlocksAWriter(t *testing.T) {
	noLockWait(t)
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, busy, code, err := takeCommandLock(context.Background(), "preset", []string{"--grant", grant})
	if err != nil || busy != "" || code != 0 || held == nil {
		t.Fatalf("preset: lock %v busy %q code %d err %v", held, busy, code, err)
	}
	defer held.Close()

	l, busy, code, err := takeCommandLock(context.Background(), "apply", []string{"--grant", grant})
	if err != nil || l != nil {
		t.Fatalf("apply beside preset: lock %v err %v", l, err)
	}
	if want := busyLine; busy != want || code != 1 {
		t.Fatalf("apply beside preset = %q, exit %d; want %q, exit 1", busy, code, want)
	}
}

func TestAWriterBlocksPreset(t *testing.T) {
	noLockWait(t)
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, _, _, err := takeCommandLock(context.Background(), "rollback", []string{"--grant", grant})
	if err != nil || held == nil {
		t.Fatalf("rollback: lock %v err %v", held, err)
	}
	defer held.Close()

	l, busy, code, err := takeCommandLock(context.Background(), "preset", []string{"--grant", grant})
	if err != nil || l != nil {
		t.Fatalf("preset beside a writer: lock %v err %v", l, err)
	}
	if want := busyLine; busy != want || code != 1 {
		t.Fatalf("preset beside a writer = %q, exit %d; want %q, exit 1", busy, code, want)
	}
}

func TestTheBusyTimerExitsZero(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, _, _, err := takeCommandLock(context.Background(), "preset", []string{"--grant", grant})
	if err != nil || held == nil {
		t.Fatalf("preset: lock %v err %v", held, err)
	}
	defer held.Close()

	l, busy, code, err := takeCommandLock(context.Background(), "update", []string{"--grant", grant, "--timer"})
	if err != nil || l != nil {
		t.Fatalf("timer beside preset: lock %v err %v", l, err)
	}
	if want := busyLine; busy != want || code != 0 {
		t.Fatalf("timer beside preset = %q, exit %d; want %q, exit 0", busy, code, want)
	}
}

func TestHelpTakesNoLock(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, _, _, err := takeCommandLock(context.Background(), "preset", []string{"--grant", grant})
	if err != nil || held == nil {
		t.Fatalf("preset: lock %v err %v", held, err)
	}
	defer held.Close()

	for _, flag := range []string{"-h", "--help", "-help"} {
		l, busy, code, err := takeCommandLock(context.Background(), "apply", []string{"--grant", grant, flag})
		if err != nil || busy != "" || code != 0 || l != nil {
			t.Errorf("apply %s: lock %v busy %q code %d err %v", flag, l, busy, code, err)
		}
	}
}

func TestDryRunTakesNoLock(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, _, _, err := takeCommandLock(context.Background(), "preset", []string{"--grant", grant})
	if err != nil || held == nil {
		t.Fatalf("preset: lock %v err %v", held, err)
	}
	defer held.Close()

	l, busy, code, err := takeCommandLock(context.Background(), "bootstrap", []string{"--grant", grant, "--dry-run"})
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
	if err := os.WriteFile(noConfig, []byte("namespace: testbox\ngateway:\n  host: box.example.com\nallow: [all]\nstorage:\n  data:\n    path: /srv/data\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_ = root
	for _, grant := range []string{
		filepath.Join(t.TempDir(), "absent.yaml"),
		broken,
		noConfig,
	} {
		l, busy, code, err := takeCommandLock(context.Background(), "apply", []string{"--grant", grant})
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
		l, busy, code, err := takeCommandLock(context.Background(), "apply", args)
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
	l, busy, code, err := takeCommandLock(context.Background(), "migrate", []string{"discover"})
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

// rootLockTest points a command's lock at a root run in a directory this test owns:
// the test user's uid stands in for root's, and every poll answers at once. It
// returns the lines the run printed.
func rootLockTest(t *testing.T, sleep func(context.Context, time.Duration) error) *[]string {
	t.Helper()
	lines := &[]string{}
	dir := filepath.Join(t.TempDir(), "locks")
	previous := commandLockHost
	commandLockHost = func() boxlock.Host {
		return boxlock.Host{
			Root:  true,
			Dir:   dir,
			UID:   os.Geteuid(),
			Sleep: sleep,
			Warn:  func(line string) { *lines = append(*lines, line) },
		}
	}
	t.Cleanup(func() { commandLockHost = previous })
	return lines
}

func fastLockSleep(context.Context, time.Duration) error { return nil }

// A user's command that holds the lock never refuses root's: root waits, says so, and
// runs on its own lock.
func TestARootCommandWaitsForTheUserLockThenRuns(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	held, err := boxlock.Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	lines := rootLockTest(t, fastLockSleep)
	l, busy, code, err := takeCommandLock(context.Background(), "apply", []string{"--grant", grant})
	if err != nil || busy != "" || code != 0 || l == nil {
		t.Fatalf("root apply beside a user's lock: lock %v busy %q code %d err %v", l, busy, code, err)
	}
	defer l.Close()
	if got := *lines; len(got) != 2 || !strings.Contains(got[0], "waiting up to") {
		t.Fatalf("root said %q, want the wait and one warning", got)
	}
}

// A root timer wake a preset keeps out exits 0 and records the skip in update.json.
func TestTheTimerRecordsASkippedCheck(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	record := filepath.Join(t.TempDir(), "cluster.yaml")
	rootLockTest(t, fastLockSleep)
	preset, err := commandLockHost().Take(context.Background(), root, os.Geteuid(), boxlock.ModeExclusive)
	if err != nil || preset == nil {
		t.Fatalf("preset's lock: %v, %v", preset, err)
	}
	defer preset.Close()

	before := time.Now()
	l, busy, code, err := takeCommandLock(context.Background(), "update",
		[]string{"--grant", grant, "--record", record, "--timer"})
	if err != nil || l != nil || code != 0 || busy != busyLine {
		t.Fatalf("the refused timer: lock %v busy %q code %d err %v", l, busy, code, err)
	}
	state, err := update.FileState{Path: update.FilePath(record)}.Load()
	if err != nil {
		t.Fatalf("update.json: %v", err)
	}
	if state.Skipped == nil || state.Skipped.Reason != busyReason {
		t.Fatalf("Skipped = %+v, want %q", state.Skipped, busyReason)
	}
	if state.Skipped.At.Before(before) || state.Skipped.At.After(time.Now()) {
		t.Fatalf("Skipped.At = %v, want this run's clock", state.Skipped.At)
	}
}

// Writing the skip must never fail the wake: a record that cannot be written is one
// warning, and the wake still ends 0.
func TestTheTimerStillExitsZeroWhenTheSkipCannotBeWritten(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	blocker := filepath.Join(t.TempDir(), "record")
	if err := os.WriteFile(blocker, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	record := filepath.Join(blocker, "cluster.yaml")
	lines := rootLockTest(t, fastLockSleep)
	preset, err := commandLockHost().Take(context.Background(), root, os.Geteuid(), boxlock.ModeExclusive)
	if err != nil || preset == nil {
		t.Fatalf("preset's lock: %v, %v", preset, err)
	}
	defer preset.Close()

	_, busy, code, err := takeCommandLock(context.Background(), "update",
		[]string{"--grant", grant, "--record", record, "--timer"})
	if err != nil || code != 0 || busy != busyLine {
		t.Fatalf("the refused timer: busy %q code %d err %v", busy, code, err)
	}
	if got := *lines; len(got) != 1 || !strings.Contains(got[0], "the skipped check is not recorded") {
		t.Fatalf("root said %q, want one warning", got)
	}
}

// A user's timer wake is what it was: refused, exit 0, and nothing written.
func TestANonRootTimerWritesNoSkip(t *testing.T) {
	root := lockConfigRoot(t)
	grant := lockGrant(t, root)
	record := filepath.Join(t.TempDir(), "cluster.yaml")
	previous := commandLockHost
	commandLockHost = func() boxlock.Host { return boxlock.Host{} }
	t.Cleanup(func() { commandLockHost = previous })
	held, err := boxlock.Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	_, busy, code, err := takeCommandLock(context.Background(), "update",
		[]string{"--grant", grant, "--record", record, "--timer"})
	if err != nil || code != 0 || busy != busyLine {
		t.Fatalf("a user's timer: busy %q code %d err %v", busy, code, err)
	}
	if _, err := os.Stat(update.FilePath(record)); !os.IsNotExist(err) {
		t.Fatalf("a user's refused wake wrote update.json: %v", err)
	}
}

func TestTheDispatchTableCoversTheCommandsThatMatter(t *testing.T) {
	want := map[string]boxlock.Mode{
		"bootstrap": boxlock.ModeWriter,
		"apply":     boxlock.ModeWriter,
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
