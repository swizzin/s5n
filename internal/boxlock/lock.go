// Package boxlock keeps other box commands out while `box preset` has qBittorrent
// stopped: it takes the lock exclusive, and every command that writes takes it
// shared, so writers still run beside each other.
//
// A user's command locks <config root>/.box/lock, a tree the seedbox's user owns: it
// is anchored on the config root itself, never on a link at that name, and a config
// root that is not there is no lock. Root's command locks a file of its own under
// RootDir, a directory only root can enter, and then takes the user's lock too as a
// courtesy, so a user's command can never keep root's out.
package boxlock

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"
	"time"

	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/say"
)

// RootDir is where root's locks live: a directory only root can enter, so a lock there
// is not one a seedbox's user can hold. /run is tmpfs, so a reboot clears it.
const RootDir = "/run/s5n-locks"

const (
	// boxDir is box's own directory under a config root, the same one the
	// snapshots use: no app sees it and nothing there is rendered into a pod.
	boxDir = ".box"
	// lockName is the file every command flocks.
	lockName = "lock"
	// lockFileMode is the lock file's mode; the config root's owner owns it.
	lockFileMode fs.FileMode = 0o600
	// boxDirMode is the mode internal/snapshot makes .box with.
	boxDirMode fs.FileMode = 0o750
	// rootDirMode is what box makes RootDir with: root's own, and nobody else's.
	rootDirMode fs.FileMode = 0o700
	// rootWait is how long root waits for the seedbox user's lock, one rootPoll at a
	// time, and rootPoll is that time's poll.
	rootWait = 2 * time.Minute
	rootPoll = time.Second
)

// The two lines root leaves while it takes the seedbox user's lock: when the wait
// begins, and why it went on without the lock.
var (
	rootWaitLine = "waiting up to " + say.Duration(rootWait) + " for another box command to finish"
	rootHeldLine = "another box command is still running: box goes on without the user's lock"
)

// ErrBusy says another box command holds the lock. A caller that wraps it in a
// line for the operator should not print it as a failure of this run.
var ErrBusy = errors.New("another box command holds the lock")

// Mode is what a command asks the lock for: none, shared beside other writers,
// or exclusive on its own.
type Mode int

const (
	// ModeNone is a command that writes nothing: it takes no lock.
	ModeNone Mode = iota
	// ModeShared is a writer: it runs beside every other shared holder.
	ModeShared
	// ModeExclusive is `box preset`: nothing else may hold the lock beside it.
	ModeExclusive
)

// Lock is a held flock on one config root's lock file, or two when root holds its own
// and the seedbox user's. The files are never removed: unlinking one would let a later
// command lock a different inode while this one still held the old.
type Lock struct {
	files []*os.File
	tree  *safefs.Tree
}

// Path is where one config root's lock lives.
func Path(configRoot string) string {
	return filepath.Join(configRoot, boxDir, lockName)
}

// Shared takes the lock a writer takes; two writers hold it together. uid is who the
// config root belongs to: the seedbox's user, or root. ErrBusy is its only error: a
// lock that cannot be taken must not stop a command that runs without one, and
// Exclusive refuses the same tree.
func Shared(configRoot string, uid int) (*Lock, error) {
	l, err := take(configRoot, uid, ModeShared)
	if err != nil && !errors.Is(err, ErrBusy) {
		return nil, nil
	}
	return l, err
}

// Exclusive takes the lock `box preset` takes: no other box command holds one
// beside it. A missing config root is no lock and no error.
func Exclusive(configRoot string, uid int) (*Lock, error) {
	return take(configRoot, uid, ModeExclusive)
}

// Host is the host a command's lock is taken on: whether this run is root, where
// root's lock directory is, and what waits a poll and says a line. A test sets all of
// them, because it is not root and would otherwise wait for real.
type Host struct {
	// Root says this run is euid 0.
	Root bool
	// Dir is root's lock directory; UID is the user it must belong to: root's.
	Dir string
	UID int
	// Sleep waits one poll; nil waits for real. Every poll is rootPoll long.
	Sleep func(context.Context, time.Duration) error
	// Warn prints a line: the wait beginning, or why root went on without a lock.
	Warn func(string)
}

// Take takes the lock one command runs under for configRoot, which belongs to uid:
// the user's as it is today, or as root the user's beneath root's own. ErrBusy is the
// only refusal; every other fault with a lock this run does not need is a warning and
// the command runs.
func (h Host) Take(ctx context.Context, configRoot string, uid int, mode Mode) (*Lock, error) {
	if configRoot == "" || mode == ModeNone {
		return nil, nil
	}
	if !h.Root {
		return take(configRoot, uid, mode)
	}
	root, err := h.takeRoot(configRoot, mode)
	switch {
	case errors.Is(err, ErrBusy):
		return nil, err
	case err != nil && mode == ModeExclusive:
		return nil, err
	case err != nil:
		h.warn("root's lock is not taken: " + err.Error() + "; this command goes on without it")
	}
	user, err := h.courtesy(ctx, configRoot, uid, mode)
	if err != nil {
		root.Close()
		return nil, err
	}
	return keep(root, user), nil
}

// takeRoot takes root's own lock for configRoot in h.Dir, making the directory when it
// is absent. It is a file named for the config root's cleaned absolute path, so two
// spellings of it are one lock.
func (h Host) takeRoot(configRoot string, mode Mode) (*Lock, error) {
	if err := prepareRootDir(h.Dir, h.UID); err != nil {
		return nil, err
	}
	name, err := rootName(configRoot)
	if err != nil {
		return nil, err
	}
	path := filepath.Join(h.Dir, name)
	f, created, err := openRoot(path)
	if err != nil {
		return nil, err
	}
	closef := func(err error) (*Lock, error) {
		f.Close()
		return nil, err
	}
	stat, err := f.Stat()
	if err != nil {
		return closef(err)
	}
	if !stat.Mode().IsRegular() {
		return closef(fmt.Errorf("%s: it is not a regular file, and box locks the file it creates", path))
	}
	if created {
		if err := f.Chmod(lockFileMode); err != nil {
			return closef(err)
		}
	}
	how := syscall.LOCK_SH
	if mode == ModeExclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return closef(fmt.Errorf("%s: %w", path, ErrBusy))
		}
		return closef(err)
	}
	return &Lock{files: []*os.File{f}}, nil
}

// courtesy takes the seedbox user's lock beside root's, as a courtesy to the user's own
// commands: it waits for one that is running, and a lock still held at the end, or any
// fault in that tree, is one warning and no lock. Only a cancelled context stops it.
func (h Host) courtesy(ctx context.Context, configRoot string, uid int, mode Mode) (*Lock, error) {
	user, err := take(configRoot, uid, mode)
	if !errors.Is(err, ErrBusy) {
		h.spoiled(err)
		return user, nil
	}
	h.warn(rootWaitLine)
	for waited := time.Duration(0); waited < rootWait; waited += rootPoll {
		if serr := h.sleep(ctx, rootPoll); serr != nil {
			return nil, serr
		}
		if user, err = take(configRoot, uid, mode); !errors.Is(err, ErrBusy) {
			h.spoiled(err)
			return user, nil
		}
	}
	h.warn(rootHeldLine)
	return nil, nil
}

// spoiled says the user's tree would not hold a lock, and root goes on without one.
// It says nothing about a lock it never needed: there is none when the tree is absent.
func (h Host) spoiled(err error) {
	if err != nil {
		h.warn(err.Error() + "; box goes on without the user's lock")
	}
}

func (h Host) warn(line string) {
	if h.Warn != nil {
		h.Warn(line)
	}
}

// sleep waits rootPoll, or returns the context's error at once.
func (h Host) sleep(ctx context.Context, d time.Duration) error {
	if h.Sleep != nil {
		return h.Sleep(ctx, d)
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// keep joins two locks so one Close releases both; either may be nil.
func keep(first, second *Lock) *Lock {
	switch {
	case first == nil:
		return second
	case second == nil:
		return first
	}
	first.files = append(first.files, second.files...)
	first.tree = second.tree
	return first
}

// Close releases the lock. A nil Lock is no lock, which is what a missing config
// root returns.
func (l *Lock) Close() error {
	if l == nil {
		return nil
	}
	var err error
	for _, f := range l.files {
		if cerr := f.Close(); err == nil {
			err = cerr
		}
	}
	l.files = nil
	if l.tree != nil {
		if terr := l.tree.Close(); err == nil {
			err = terr
		}
		l.tree = nil
	}
	return err
}

// take opens the config root as an anchor of its owner's: a link at the root's own
// name is refused, and one above it is followed, which is how /srv on an atomic host
// reaches the tree box installed under /var/srv.
func take(configRoot string, uid int, mode Mode) (*Lock, error) {
	if configRoot == "" {
		return nil, nil
	}
	anchor, err := safefs.OpenOwned(configRoot, uid)
	if err != nil {
		// A fresh host has no config root yet: there is nothing to lock, and
		// the command that would create it writes alone.
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	tree, err := safefs.OpenSelf(anchor)
	if err != nil {
		anchor.Close()
		return nil, err
	}
	l, err := takeIn(tree, mode)
	if err != nil {
		tree.Close()
		return nil, err
	}
	return l, nil
}

// takeIn locks the file inside an open tree and never removes it.
func takeIn(tree *safefs.Tree, mode Mode) (*Lock, error) {
	if err := ensureBox(tree); err != nil {
		return nil, err
	}
	if err := refuseLink(tree, filepath.Join(boxDir, lockName)); err != nil {
		return nil, err
	}
	f, created, err := openLock(tree.Root(), filepath.Join(boxDir, lockName))
	if err != nil {
		return nil, writeError(tree, filepath.Join(boxDir, lockName), err)
	}
	closef := func(err error) (*Lock, error) {
		f.Close()
		return nil, err
	}
	stat, err := f.Stat()
	if err != nil {
		return closef(tree.Err(lockName, err))
	}
	if !stat.Mode().IsRegular() {
		return closef(fmt.Errorf("%s: it is not a regular file, and box locks the file it creates", tree.Path(filepath.Join(boxDir, lockName))))
	}
	// The name is checked after the open too: a link swapped in between the check
	// above and here would have opened whatever it points at inside the tree.
	named, err := tree.Root().Lstat(filepath.Join(boxDir, lockName))
	if err != nil || named.Mode()&fs.ModeSymlink != 0 || !os.SameFile(named, stat) {
		return closef(fmt.Errorf("%s: it changed while box opened it; remove it and box makes a new one", tree.Path(filepath.Join(boxDir, lockName))))
	}
	// Only a file this run made is given away: one already there may be a hard link to
	// a file that is not box's.
	if created {
		if err := f.Chmod(lockFileMode); err != nil {
			return closef(tree.Err(lockName, err))
		}
		if os.Geteuid() == 0 {
			uid, gid, err := ownerOf(tree)
			if err != nil {
				return closef(err)
			}
			if err := f.Chown(uid, gid); err != nil {
				return closef(tree.Err(lockName, err))
			}
		}
	}
	how := syscall.LOCK_SH
	if mode == ModeExclusive {
		how = syscall.LOCK_EX
	}
	if err := syscall.Flock(int(f.Fd()), how|syscall.LOCK_NB); err != nil {
		if errors.Is(err, syscall.EWOULDBLOCK) || errors.Is(err, syscall.EAGAIN) {
			return closef(fmt.Errorf("%s: %w", tree.Path(filepath.Join(boxDir, lockName)), ErrBusy))
		}
		return closef(tree.Err(lockName, err))
	}
	return &Lock{files: []*os.File{f}, tree: tree}, nil
}

// openLock opens the lock file, making it when there is none. O_NONBLOCK makes a fifo
// a refusal rather than a wait.
func openLock(root *os.Root, name string) (f *os.File, created bool, err error) {
	const flags = os.O_RDONLY | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	f, err = root.OpenFile(name, flags|os.O_CREATE|os.O_EXCL, lockFileMode)
	if err == nil {
		return f, true, nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return nil, false, err
	}
	f, err = root.OpenFile(name, flags, 0)
	return f, false, err
}

// rootName is the file one config root locks in root's directory: the sha256 of its
// cleaned absolute path, so /a/b/../c and /a/c are one lock.
func rootName(configRoot string) (string, error) {
	abs, err := filepath.Abs(configRoot)
	if err != nil {
		return "", fmt.Errorf("lock %s: %w", configRoot, err)
	}
	sum := sha256.Sum256([]byte(abs))
	return hex.EncodeToString(sum[:]), nil
}

// prepareRootDir makes root's lock directory when it is absent, and refuses one that is
// a link, not a directory, not uid's, or open to group or other: only the file itself
// may be handed to anyone else.
func prepareRootDir(dir string, uid int) error {
	info, err := os.Lstat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		if err := os.Mkdir(dir, rootDirMode); err != nil && !errors.Is(err, fs.ErrExist) { //nolint:forbidigo // root's own directory under /run
			return err
		}
		info, err = os.Lstat(dir)
	}
	if err != nil {
		return err
	}
	switch {
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Errorf("%s: it is a symbolic link, and box makes root's lock directory itself", dir)
	case !info.IsDir():
		return fmt.Errorf("%s: it is not a directory, and box keeps root's locks in one", dir)
	case info.Mode().Perm()&0o077 != 0:
		return fmt.Errorf("%s: it is open to group or other, and a lock there would not be root's alone", dir)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok || int(st.Uid) != uid {
		return fmt.Errorf("%s: it does not belong to the user root's locks are for", dir)
	}
	return nil
}

// openRoot opens a root lock file, making it when there is none. O_NOFOLLOW refuses a
// link at the name, and O_NONBLOCK makes a fifo a refusal rather than a wait.
func openRoot(path string) (f *os.File, created bool, err error) {
	const flags = os.O_RDONLY | syscall.O_NOFOLLOW | syscall.O_NONBLOCK | syscall.O_CLOEXEC
	f, err = os.OpenFile(path, flags|os.O_CREATE|os.O_EXCL, lockFileMode) //nolint:forbidigo // root's own directory under /run
	if err == nil {
		return f, true, nil
	}
	if !errors.Is(err, fs.ErrExist) {
		return nil, false, err
	}
	f, err = os.OpenFile(path, flags, 0) //nolint:forbidigo // root's own directory under /run
	return f, false, err
}

// ensureBox makes .box when it is absent, and leaves one that is there alone: it
// is the seedbox's own tree, and only a link at it is refused.
func ensureBox(tree *safefs.Tree) error {
	if err := refuseLink(tree, boxDir); err != nil {
		return err
	}
	info, err := tree.Root().Lstat(boxDir)
	if err == nil {
		if !info.IsDir() {
			return fmt.Errorf("%s: %w", tree.Path(boxDir), syscall.ENOTDIR)
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return tree.Err(boxDir, err)
	}
	if err := tree.Root().Mkdir(boxDir, boxDirMode); err != nil {
		return writeError(tree, boxDir, err)
	}
	if os.Geteuid() != 0 {
		return nil
	}
	uid, gid, err := ownerOf(tree)
	if err != nil {
		return err
	}
	if err := tree.Root().Lchown(boxDir, uid, gid); err != nil {
		return tree.Err(boxDir, err)
	}
	return nil
}

// refuseLink refuses a symbolic link at name: box writes .box and its lock itself,
// so a link there can only be someone pointing root's write somewhere.
func refuseLink(tree *safefs.Tree, name string) error {
	info, err := tree.Root().Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return tree.Err(name, err)
	}
	if info.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("%s: it is a symbolic link, and box writes %s itself; remove it and box makes a new one", tree.Path(name), filepath.Base(name))
	}
	return nil
}

// ownerOf reads who the config root belongs to: as root that is the seedbox's
// user, and otherwise whoever box runs as.
func ownerOf(tree *safefs.Tree) (uid, gid int, err error) {
	info, err := tree.Root().Stat(".")
	if err != nil {
		return 0, 0, tree.Err(".", err)
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return 0, 0, fmt.Errorf("%s: cannot read its owner, and root has to hand the lock to the seedbox's user", tree.Dir())
	}
	return int(st.Uid), int(st.Gid), nil
}

// writeError says a tree would not take box's lock, in the terms the operator can
// act on: a non-root user needs a config root it can write.
func writeError(tree *safefs.Tree, name string, err error) error {
	if !errors.Is(err, fs.ErrPermission) && !errors.Is(err, syscall.EROFS) {
		return tree.Err(name, err)
	}
	return fmt.Errorf("%s: box cannot create its lock there, so a non-root user needs a config root it can write: %w", tree.Path(name), err)
}
