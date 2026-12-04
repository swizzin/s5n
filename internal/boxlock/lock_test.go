package boxlock

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"
)

// configRoot is a config root the test process can write, with no .box yet.
func configRoot(t *testing.T) string {
	t.Helper()
	root := filepath.Join(t.TempDir(), "config")
	if err := os.Mkdir(root, 0o750); err != nil {
		t.Fatal(err)
	}
	return root
}

func TestSharedLocksNest(t *testing.T) {
	root := configRoot(t)
	first, err := Shared(root, os.Geteuid())
	if err != nil {
		t.Fatalf("first Shared: %v", err)
	}
	defer first.Close()
	second, err := Shared(root, os.Geteuid())
	if err != nil {
		t.Fatalf("second Shared while the first is held: %v", err)
	}
	second.Close()
}

func TestExclusiveIsRefusedWhileShared(t *testing.T) {
	root := configRoot(t)
	held, err := Shared(root, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := Exclusive(root, os.Geteuid()); !errors.Is(err, ErrBusy) {
		t.Fatalf("Exclusive beside a shared lock = %v, want ErrBusy", err)
	}
}

func TestSharedIsRefusedWhileExclusive(t *testing.T) {
	root := configRoot(t)
	held, err := Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := Shared(root, os.Geteuid()); !errors.Is(err, ErrBusy) {
		t.Fatalf("Shared beside an exclusive lock = %v, want ErrBusy", err)
	}
}

func TestBusyNamesTheLockFile(t *testing.T) {
	root := configRoot(t)
	held, err := Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	_, err = Shared(root, os.Geteuid())
	if err == nil || !strings.Contains(err.Error(), Path(root)) {
		t.Fatalf("busy error = %v, want it to name %s", err, Path(root))
	}
}

func TestMissingConfigRootIsNoLock(t *testing.T) {
	root := filepath.Join(t.TempDir(), "not-there")
	l, err := Shared(root, os.Geteuid())
	if err != nil {
		t.Fatalf("Shared on a missing config root = %v, want no error", err)
	}
	if l != nil {
		t.Fatal("Shared on a missing config root returned a lock")
	}
	l.Close()
}

func TestCreatesBoxAndLockForTheirOwner(t *testing.T) {
	root := configRoot(t)
	l, err := Shared(root, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()

	box, err := os.Lstat(filepath.Join(root, ".box"))
	if err != nil {
		t.Fatalf("box did not create .box: %v", err)
	}
	if !box.IsDir() || box.Mode().Perm() != 0o750 {
		t.Fatalf(".box = %v %v, want a directory 0750", box.Mode().Type(), box.Mode().Perm())
	}
	info, err := os.Lstat(Path(root))
	if err != nil {
		t.Fatalf("box did not create the lock file: %v", err)
	}
	if info.Mode().Perm() != 0o600 {
		t.Fatalf("lock mode = %v, want 0600", info.Mode().Perm())
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != os.Geteuid() || int(st.Gid) != os.Getegid() {
		t.Fatalf("lock owner = %+v, want %d:%d", info.Sys(), os.Geteuid(), os.Getegid())
	}
}

// A tree the lock cannot be taken in must not stop a command that ran before there was a
// lock; box preset is the one that refuses it.
func TestSharedGoesAheadWhereTheLockCannotBeTaken(t *testing.T) {
	for name, spoil := range map[string]func(root string) error{
		"linked .box": func(root string) error { return os.Symlink(t.TempDir(), filepath.Join(root, ".box")) },
		"a file at .box": func(root string) error {
			return os.WriteFile(filepath.Join(root, ".box"), nil, 0o600)
		},
		"a directory at the lock": func(root string) error {
			return os.MkdirAll(filepath.Join(root, ".box", "lock"), 0o750)
		},
	} {
		root := t.TempDir()
		if err := spoil(root); err != nil {
			t.Fatal(err)
		}
		if l, err := Shared(root, os.Geteuid()); l != nil || err != nil {
			t.Errorf("%s: Shared = %v, %v; want no lock and no error", name, l, err)
		}
		if l, err := Exclusive(root, os.Geteuid()); l != nil || err == nil {
			t.Errorf("%s: Exclusive = %v, %v; want a refusal", name, l, err)
		}
	}
}

// A lock file already there may be a hard link to somebody else's file, so its mode and
// owner are left as they are.
func TestALockFileAlreadyThereIsNotGivenAway(t *testing.T) {
	root := t.TempDir()
	other := filepath.Join(t.TempDir(), "other")
	if err := os.WriteFile(other, nil, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".box"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, filepath.Join(root, ".box", "lock")); err != nil {
		t.Skip(err)
	}
	l, err := Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	info, err := os.Stat(other)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 {
		t.Fatalf("the linked file's mode is %v, want it left at 0640", info.Mode().Perm())
	}
}

func TestRefusesLinkedBoxDir(t *testing.T) {
	root := configRoot(t)
	sentinel := filepath.Join(t.TempDir(), "sentinel")
	if err := os.Mkdir(sentinel, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sentinel, filepath.Join(root, ".box")); err != nil {
		t.Fatal(err)
	}
	if _, err := Exclusive(root, os.Geteuid()); err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("Exclusive through a symlinked .box = %v, want a refusal", err)
	}
	if entries, err := os.ReadDir(sentinel); err != nil || len(entries) != 0 {
		t.Fatalf("box wrote through the link: %v %v", entries, err)
	}
}

func TestRefusesLinkedLockFile(t *testing.T) {
	root := configRoot(t)
	sentinel := filepath.Join(t.TempDir(), "held")
	if err := os.WriteFile(sentinel, []byte("not box's"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(root, ".box"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(sentinel, Path(root)); err != nil {
		t.Fatal(err)
	}
	if _, err := Exclusive(root, os.Geteuid()); err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("Exclusive through a symlinked lock = %v, want a refusal", err)
	}
	if body, err := os.ReadFile(sentinel); err != nil || string(body) != "not box's" {
		t.Fatalf("box wrote through the link: %q %v", body, err)
	}
}

func TestRefusesAFifo(t *testing.T) {
	root := configRoot(t)
	if err := os.Mkdir(filepath.Join(root, ".box"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := syscall.Mkfifo(Path(root), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := Exclusive(root, os.Geteuid()); err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("Exclusive on a fifo = %v, want a refusal rather than a hang", err)
	}
}

func TestRefusesADirectoryWhereTheLockGoes(t *testing.T) {
	root := configRoot(t)
	if err := os.MkdirAll(Path(root), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Exclusive(root, os.Geteuid()); err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("Exclusive on a directory = %v, want a refusal", err)
	}
}

func TestRefusesAReadOnlyTreeForANonRootUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root writes a read-only tree")
	}
	root := configRoot(t)
	if err := os.Chmod(root, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(root, 0o750) })
	_, err := Exclusive(root, os.Geteuid())
	if err == nil || !strings.Contains(err.Error(), "write") {
		t.Fatalf("Exclusive on a read-only tree = %v, want an error saying it cannot write there", err)
	}
}

// An atomic host makes /srv a link to /var/srv: a config root under one is the tree
// box installed, and its lock is the same lock.
func TestAConfigRootUnderALinkedDirectoryIsLocked(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.MkdirAll(filepath.Join(real, "config"), 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(base, "srv")); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "srv", "config")

	exclusive, err := Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatalf("Exclusive under a linked directory: %v", err)
	}
	if _, err := Shared(root, os.Geteuid()); !errors.Is(err, ErrBusy) {
		t.Errorf("Shared beside an exclusive lock under a linked directory = %v, want ErrBusy", err)
	}
	if err := exclusive.Close(); err != nil {
		t.Fatal(err)
	}
	shared, err := Shared(root, os.Geteuid())
	if err != nil || shared == nil {
		t.Fatalf("Shared under a linked directory = %v, %v; want the lock", shared, err)
	}
	defer shared.Close()
	if _, err := Exclusive(root, os.Geteuid()); !errors.Is(err, ErrBusy) {
		t.Errorf("Exclusive beside a shared lock under a linked directory = %v, want ErrBusy", err)
	}
	if _, err := os.Lstat(filepath.Join(real, "config", ".box", "lock")); err != nil {
		t.Errorf("the lock is not in the tree the link names: %v", err)
	}
}

// The config root's own name is still never followed: a link there is a root the user
// decided, and the directory above it being a link is not.
func TestAConfigRootThatIsALinkIsStillRefused(t *testing.T) {
	base := t.TempDir()
	real := filepath.Join(base, "real")
	if err := os.Mkdir(real, 0o750); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(real, filepath.Join(base, "config")); err != nil {
		t.Fatal(err)
	}
	root := filepath.Join(base, "config")
	if l, err := Shared(root, os.Geteuid()); l != nil || err != nil {
		t.Fatalf("Shared on a config root that is a link = %v, %v; want no lock and no error", l, err)
	}
	if _, err := Exclusive(root, os.Geteuid()); err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("Exclusive on a config root that is a link = %v, want a refusal", err)
	}
	if entries, err := os.ReadDir(real); err != nil || len(entries) != 0 {
		t.Fatalf("box wrote through the root's link: %v, %v", entries, err)
	}
}

// A config root another user owns is not one box anchors on, whatever uid the grant
// names: only the seedbox's own user's, or root's, is.
func TestAConfigRootAnotherUserOwnsIsRefused(t *testing.T) {
	root := configRoot(t)
	owner := os.Geteuid()
	if owner == 0 {
		// Root's tree is trusted whatever the uid; another user's is not, and only
		// root can make one.
		owner = 1
		if err := os.Chown(root, owner, owner); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = os.Chown(root, 0, 0) })
	}
	uid := owner + 1
	if l, err := Shared(root, uid); l != nil || err != nil {
		t.Fatalf("Shared on a config root owned by %d, for %d = %v, %v; want no lock and no error", owner, uid, l, err)
	}
	if _, err := Exclusive(root, uid); err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("Exclusive on a config root owned by %d, for %d = %v, want a refusal", owner, uid, err)
	}
	if _, err := os.Lstat(filepath.Join(root, ".box")); !os.IsNotExist(err) {
		t.Fatalf("box made .box in a tree it does not trust: %v", err)
	}
}

// The holder helper is a separate process the test can kill: a killed process
// closes its descriptors, so the lock goes with it.
func TestLockHolderProcess(t *testing.T) {
	if os.Getenv("S5N_BOXLOCK_TEST") != "hold" {
		return
	}
	l, err := takeForTest(ModeExclusive)
	if err != nil {
		fmt.Fprintf(os.Stderr, "holder: %v\n", err)
		os.Exit(1)
	}
	if err := os.WriteFile(os.Getenv("S5N_BOXLOCK_READY"), []byte("ready"), 0o600); err != nil {
		fmt.Fprintf(os.Stderr, "holder: %v\n", err)
		os.Exit(1)
	}
	time.Sleep(time.Minute)
	l.Close()
}

func TestAKilledHolderFreesTheLock(t *testing.T) {
	root := configRoot(t)
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHolderProcess$")
	cmd.Env = append(os.Environ(),
		"S5N_BOXLOCK_TEST=hold",
		"S5N_BOXLOCK_ROOT="+root,
		"S5N_BOXLOCK_READY="+ready,
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	waitFor(t, ready)

	if _, err := Exclusive(root, os.Geteuid()); !errors.Is(err, ErrBusy) {
		t.Fatalf("Exclusive beside a live holder = %v, want ErrBusy", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	l, err := Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatalf("Exclusive after the holder was killed: %v", err)
	}
	l.Close()
}

// A box that re-executes itself must not refuse itself: O_CLOEXEC closes the
// lock's descriptor at exec, so the new process takes the lock cleanly.
func TestReexecHolderProcess(t *testing.T) {
	if os.Getenv("S5N_BOXLOCK_TEST") != "reexec" {
		return
	}
	l, err := takeForTest(ModeExclusive)
	if err != nil {
		fmt.Fprintf(os.Stderr, "reexec holder: %v\n", err)
		os.Exit(1)
	}
	_ = l
	argv := []string{os.Args[0], "-test.run=^TestReexecChildProcess$"}
	env := append(os.Environ(), "S5N_BOXLOCK_TEST=reexec-child")
	if err := syscall.Exec(os.Args[0], argv, env); err != nil {
		fmt.Fprintf(os.Stderr, "reexec: %v\n", err)
		os.Exit(1)
	}
}

func TestReexecChildProcess(t *testing.T) {
	if os.Getenv("S5N_BOXLOCK_TEST") != "reexec-child" {
		return
	}
	l, err := takeForTest(ModeExclusive)
	if err != nil {
		t.Fatalf("the re-executed box refused itself: %v", err)
	}
	l.Close()
}

func TestTheNewProcessAfterReexecTakesTheLock(t *testing.T) {
	root := configRoot(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestReexecHolderProcess$")
	cmd.Env = append(os.Environ(),
		"S5N_BOXLOCK_TEST=reexec",
		"S5N_BOXLOCK_ROOT="+root,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the re-executed holder failed: %v\n%s", err, out)
	}
}

// waitFor is where a helper says a child holder's lock is taken.
func waitFor(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(path); err == nil {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("%s never appeared", path)
}

// rootHost is the Host a root run locks on in a test: the test user's directory and
// uid stand in for root's, because a test is not root.
func rootHost(t *testing.T) Host {
	t.Helper()
	return Host{Root: true, Dir: filepath.Join(t.TempDir(), "locks"), UID: os.Geteuid()}
}

// fastSleep answers every poll at once, so a test never waits.
func fastSleep(context.Context, time.Duration) error { return nil }

// warnLines is a Host that keeps every line it prints.
func warnLines(host Host) (Host, func() []string) {
	var lines []string
	host.Warn = func(line string) { lines = append(lines, line) }
	return host, func() []string { return lines }
}

func TestRootSharedLocksNest(t *testing.T) {
	root := configRoot(t)
	host := rootHost(t)
	first, err := host.Take(context.Background(), root, os.Geteuid(), ModeShared)
	if err != nil {
		t.Fatalf("first root Shared: %v", err)
	}
	defer first.Close()
	second, err := host.Take(context.Background(), root, os.Geteuid(), ModeShared)
	if err != nil {
		t.Fatalf("second root Shared beside the first: %v", err)
	}
	second.Close()
}

func TestRootAndPresetRefuseEachOther(t *testing.T) {
	root := configRoot(t)
	host := rootHost(t)
	for _, c := range []struct{ held, want Mode }{
		{ModeShared, ModeExclusive},
		{ModeExclusive, ModeShared},
	} {
		lock, err := host.Take(context.Background(), root, os.Geteuid(), c.held)
		if err != nil {
			t.Fatalf("%v: take: %v", c.held, err)
		}
		if _, err := host.Take(context.Background(), root, os.Geteuid(), c.want); !errors.Is(err, ErrBusy) {
			t.Errorf("%v beside %v = %v, want ErrBusy", c.want, c.held, err)
		}
		lock.Close()
	}
}

func TestRootLocksDoNotMeetAcrossConfigRoots(t *testing.T) {
	host := rootHost(t)
	first, err := host.Take(context.Background(), configRoot(t), os.Geteuid(), ModeExclusive)
	if err != nil {
		t.Fatal(err)
	}
	defer first.Close()
	second, err := host.Take(context.Background(), configRoot(t), os.Geteuid(), ModeExclusive)
	if err != nil {
		t.Fatalf("two config roots met: %v", err)
	}
	second.Close()
}

func TestRootLockNamesTheCleanedAbsolutePath(t *testing.T) {
	base := t.TempDir()
	for _, name := range []string{"a", filepath.Join("a", "b"), filepath.Join("a", "c")} {
		if err := os.Mkdir(filepath.Join(base, name), 0o750); err != nil {
			t.Fatal(err)
		}
	}
	host := rootHost(t)
	direct := filepath.Join(base, "a", "c")
	cleaned := filepath.Join(base, "a", "b", "..", "c")
	held, err := host.Take(context.Background(), direct, os.Geteuid(), ModeExclusive)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := host.Take(context.Background(), cleaned, os.Geteuid(), ModeShared); !errors.Is(err, ErrBusy) {
		t.Fatalf("/a/b/../c beside /a/c = %v, want ErrBusy", err)
	}
}

func TestRootWaitsForAUserCommandThenRunsWithoutItsLock(t *testing.T) {
	root := configRoot(t)
	held, err := Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()

	host, lines := warnLines(rootHost(t))
	host.Sleep = fastSleep
	l, err := host.Take(context.Background(), root, os.Geteuid(), ModeShared)
	if err != nil || l == nil {
		t.Fatalf("root beside a user's command = %v, %v; want its own lock", l, err)
	}
	defer l.Close()
	got := lines()
	if len(got) != 2 || !strings.Contains(got[0], "waiting up to") ||
		!strings.Contains(got[1], "without the user's lock") {
		t.Fatalf("root said %q, want one wait line and one warning", got)
	}
	entries, err := os.ReadDir(host.Dir)
	if err != nil || len(entries) != 1 {
		t.Fatalf("root's directory holds %v, %v; want one lock file", entries, err)
	}
	if info, err := entries[0].Info(); err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("root's lock file = %v, %v; want 0600", info, err)
	}
	if info, err := os.Stat(host.Dir); err != nil || info.Mode().Perm() != 0o700 {
		t.Fatalf("root's lock directory = %v, %v; want 0700", info, err)
	}
}

func TestRootTakesTheUserLockWhenItIsReleased(t *testing.T) {
	root := configRoot(t)
	held, err := Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	host, lines := warnLines(rootHost(t))
	host.Sleep = func(context.Context, time.Duration) error {
		held.Close()
		return nil
	}
	l, err := host.Take(context.Background(), root, os.Geteuid(), ModeShared)
	if err != nil || l == nil {
		t.Fatalf("root took no lock: %v, %v", l, err)
	}
	if got := lines(); len(got) != 1 || !strings.Contains(got[0], "waiting up to") {
		t.Fatalf("root said %q, want the wait line alone", got)
	}
	l.Close()
	back, err := Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatalf("the user lock was not held by root: %v", err)
	}
	back.Close()
}

func TestRootCancelDuringTheWaitEndsAtOnce(t *testing.T) {
	root := configRoot(t)
	held, err := Exclusive(root, os.Geteuid())
	if err != nil {
		t.Fatal(err)
	}
	host := rootHost(t)
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	start := time.Now()
	if _, err := host.Take(ctx, root, os.Geteuid(), ModeShared); !errors.Is(err, context.Canceled) {
		t.Fatalf("a cancelled wait = %v, want context.Canceled", err)
	}
	if took := time.Since(start); took > 5*time.Second {
		t.Fatalf("a cancelled wait took %s", took)
	}
	held.Close()
	// Root's own lock went with the cancelled wait, so the next command has it.
	l, err := host.Take(context.Background(), root, os.Geteuid(), ModeExclusive)
	if err != nil || l == nil {
		t.Fatalf("root's lock survived the cancelled wait: %v, %v", l, err)
	}
	l.Close()
}

func TestRootGoesAheadInASpoiledUserTree(t *testing.T) {
	spoiled := map[string]func(t *testing.T, root string) func(){
		"linked .box": func(t *testing.T, root string) func() {
			if err := os.Symlink(t.TempDir(), filepath.Join(root, ".box")); err != nil {
				t.Fatal(err)
			}
			return func() {}
		},
		"a file at .box": func(t *testing.T, root string) func() {
			if err := os.WriteFile(filepath.Join(root, ".box"), nil, 0o600); err != nil {
				t.Fatal(err)
			}
			return func() {}
		},
		"a directory at the lock": func(t *testing.T, root string) func() {
			if err := os.MkdirAll(Path(root), 0o750); err != nil {
				t.Fatal(err)
			}
			return func() {}
		},
		"a fifo at the lock": func(t *testing.T, root string) func() {
			if err := os.MkdirAll(filepath.Dir(Path(root)), 0o750); err != nil {
				t.Fatal(err)
			}
			if err := syscall.Mkfifo(Path(root), 0o600); err != nil {
				t.Fatal(err)
			}
			return func() {}
		},
		"a read-only tree": func(t *testing.T, root string) func() {
			if err := os.Chmod(root, 0o500); err != nil {
				t.Fatal(err)
			}
			return func() { _ = os.Chmod(root, 0o750) }
		},
	}
	for name, spoil := range spoiled {
		t.Run(name, func(t *testing.T) {
			root := configRoot(t)
			restore := spoil(t, root)
			defer restore()
			host, lines := warnLines(rootHost(t))
			l, err := host.Take(context.Background(), root, os.Geteuid(), ModeExclusive)
			if err != nil || l == nil {
				t.Fatalf("preset in %s = %v, %v; root must go ahead", name, l, err)
			}
			l.Close()
			if got := lines(); len(got) != 1 || !strings.Contains(got[0], "without the user's lock") {
				t.Fatalf("%s: root said %q, want one warning", name, got)
			}
		})
	}
}

// badRootDir is one directory root's lock must refuse: inside is the directory a
// refusal must leave empty (a link's target, or the directory itself), and empty means
// the path must still be a regular file.
type badRootDir struct {
	name, path, inside string
	uid                int
}

// badRootDirs is every bad directory once, in the test's own tree.
func badRootDirs(t *testing.T) []badRootDir {
	t.Helper()
	target := t.TempDir()
	link := filepath.Join(t.TempDir(), "locks")
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(t.TempDir(), "locks")
	if err := os.WriteFile(file, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	open, foreign := rootDirWithMode(t, 0o755), rootDirWithMode(t, 0o700)
	return []badRootDir{
		{"a link", link, target, os.Geteuid()},
		{"a file", file, "", os.Geteuid()},
		{"open to group and other", open, open, os.Geteuid()},
		{"not its uid's", foreign, foreign, os.Geteuid() + 1},
	}
}

func rootDirWithMode(t *testing.T, mode os.FileMode) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "locks")
	if err := os.Mkdir(path, mode); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, mode); err != nil {
		t.Fatal(err)
	}
	return path
}

func TestABadRootLockDirectoryIsRefused(t *testing.T) {
	for _, c := range badRootDirs(t) {
		t.Run(c.name, func(t *testing.T) {
			root := configRoot(t)
			host, lines := warnLines(rootHost(t))
			host.Dir, host.UID = c.path, c.uid
			if _, err := host.Take(context.Background(), root, os.Geteuid(), ModeExclusive); err == nil || errors.Is(err, ErrBusy) {
				t.Fatalf("preset with %s for root's directory = %v, want a refusal", c.name, err)
			}
			l, err := host.Take(context.Background(), root, os.Geteuid(), ModeShared)
			if err != nil || l == nil {
				t.Fatalf("a writer with %s for root's directory = %v, %v; want the user's lock", c.name, l, err)
			}
			l.Close()
			if got := lines(); len(got) != 1 || !strings.Contains(got[0], "root's lock is not taken") {
				t.Fatalf("%s: root said %q, want one warning", c.name, got)
			}
			if c.inside == "" {
				if info, err := os.Lstat(c.path); err != nil || !info.Mode().IsRegular() {
					t.Fatalf("box changed the file: %v, %v", info, err)
				}
				return
			}
			if entries, err := os.ReadDir(c.inside); err != nil || len(entries) != 0 {
				t.Fatalf("box wrote into %s: %v, %v", c.name, entries, err)
			}
		})
	}
}

func TestNonRootOpensNoRootLock(t *testing.T) {
	bad := filepath.Join(t.TempDir(), "locks")
	if err := os.WriteFile(bad, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	host, lines := warnLines(Host{Dir: bad})
	l, err := host.Take(context.Background(), configRoot(t), os.Geteuid(), ModeShared)
	if err != nil || l == nil {
		t.Fatalf("a user's lock = %v, %v", l, err)
	}
	l.Close()
	if got := lines(); len(got) != 0 {
		t.Fatalf("a user's run said something about root's lock: %q", got)
	}
	if info, err := os.Lstat(bad); err != nil || !info.Mode().IsRegular() {
		t.Fatalf("a user's run changed root's directory: %v, %v", info, err)
	}
}

// takeForTest is the child holders' one take: root's lock when S5N_BOXLOCK_DIR is
// set, the seedbox user's otherwise.
func takeForTest(mode Mode) (*Lock, error) {
	dir := os.Getenv("S5N_BOXLOCK_DIR")
	return Host{Root: dir != "", Dir: dir, UID: os.Geteuid()}.
		Take(context.Background(), os.Getenv("S5N_BOXLOCK_ROOT"), os.Geteuid(), mode)
}

func TestAKilledRootHolderFreesTheLock(t *testing.T) {
	root := configRoot(t)
	host := rootHost(t)
	ready := filepath.Join(t.TempDir(), "ready")
	cmd := exec.Command(os.Args[0], "-test.run=^TestLockHolderProcess$")
	cmd.Env = append(os.Environ(),
		"S5N_BOXLOCK_TEST=hold",
		"S5N_BOXLOCK_ROOT="+root,
		"S5N_BOXLOCK_DIR="+host.Dir,
		"S5N_BOXLOCK_READY="+ready,
	)
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = cmd.Process.Kill()
		_ = cmd.Wait()
	})
	waitFor(t, ready)

	if _, err := host.Take(context.Background(), root, os.Geteuid(), ModeExclusive); !errors.Is(err, ErrBusy) {
		t.Fatalf("root's lock beside a live holder = %v, want ErrBusy", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	l, err := host.Take(context.Background(), root, os.Geteuid(), ModeExclusive)
	if err != nil {
		t.Fatalf("root's lock after the holder was killed: %v", err)
	}
	l.Close()
}

func TestAReexecRootHolderTakesTheLock(t *testing.T) {
	root := configRoot(t)
	host := rootHost(t)
	cmd := exec.Command(os.Args[0], "-test.run=^TestReexecHolderProcess$")
	cmd.Env = append(os.Environ(),
		"S5N_BOXLOCK_TEST=reexec",
		"S5N_BOXLOCK_ROOT="+root,
		"S5N_BOXLOCK_DIR="+host.Dir,
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("the re-executed root holder failed: %v\n%s", err, out)
	}
}
