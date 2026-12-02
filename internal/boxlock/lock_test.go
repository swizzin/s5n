package boxlock

import (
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
	first, err := Shared(root)
	if err != nil {
		t.Fatalf("first Shared: %v", err)
	}
	defer first.Close()
	second, err := Shared(root)
	if err != nil {
		t.Fatalf("second Shared while the first is held: %v", err)
	}
	second.Close()
}

func TestExclusiveIsRefusedWhileShared(t *testing.T) {
	root := configRoot(t)
	held, err := Shared(root)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := Exclusive(root); !errors.Is(err, ErrBusy) {
		t.Fatalf("Exclusive beside a shared lock = %v, want ErrBusy", err)
	}
}

func TestSharedIsRefusedWhileExclusive(t *testing.T) {
	root := configRoot(t)
	held, err := Exclusive(root)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	if _, err := Shared(root); !errors.Is(err, ErrBusy) {
		t.Fatalf("Shared beside an exclusive lock = %v, want ErrBusy", err)
	}
}

func TestBusyNamesTheLockFile(t *testing.T) {
	root := configRoot(t)
	held, err := Exclusive(root)
	if err != nil {
		t.Fatal(err)
	}
	defer held.Close()
	_, err = Shared(root)
	if err == nil || !strings.Contains(err.Error(), Path(root)) {
		t.Fatalf("busy error = %v, want it to name %s", err, Path(root))
	}
}

func TestMissingConfigRootIsNoLock(t *testing.T) {
	root := filepath.Join(t.TempDir(), "not-there")
	l, err := Shared(root)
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
	l, err := Shared(root)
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
		if l, err := Shared(root); l != nil || err != nil {
			t.Errorf("%s: Shared = %v, %v; want no lock and no error", name, l, err)
		}
		if l, err := Exclusive(root); l != nil || err == nil {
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
	l, err := Exclusive(root)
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
	if _, err := Exclusive(root); err == nil || errors.Is(err, ErrBusy) {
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
	if _, err := Exclusive(root); err == nil || errors.Is(err, ErrBusy) {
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
	if _, err := Exclusive(root); err == nil || errors.Is(err, ErrBusy) {
		t.Fatalf("Exclusive on a fifo = %v, want a refusal rather than a hang", err)
	}
}

func TestRefusesADirectoryWhereTheLockGoes(t *testing.T) {
	root := configRoot(t)
	if err := os.MkdirAll(Path(root), 0o700); err != nil {
		t.Fatal(err)
	}
	if _, err := Exclusive(root); err == nil || errors.Is(err, ErrBusy) {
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
	_, err := Exclusive(root)
	if err == nil || !strings.Contains(err.Error(), "write") {
		t.Fatalf("Exclusive on a read-only tree = %v, want an error saying it cannot write there", err)
	}
}

// The holder helper is a separate process the test can kill: a killed process
// closes its descriptors, so the lock goes with it.
func TestLockHolderProcess(t *testing.T) {
	if os.Getenv("S5N_BOXLOCK_TEST") != "hold" {
		return
	}
	l, err := Exclusive(os.Getenv("S5N_BOXLOCK_ROOT"))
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

	if _, err := Exclusive(root); !errors.Is(err, ErrBusy) {
		t.Fatalf("Exclusive beside a live holder = %v, want ErrBusy", err)
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	l, err := Exclusive(root)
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
	l, err := Exclusive(os.Getenv("S5N_BOXLOCK_ROOT"))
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
	l, err := Exclusive(os.Getenv("S5N_BOXLOCK_ROOT"))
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
