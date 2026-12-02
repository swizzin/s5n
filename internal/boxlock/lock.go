// Package boxlock keeps other box commands out while `box preset` has qBittorrent
// stopped: it takes the lock exclusive, and every command that writes takes it
// shared, so writers still run beside each other.
//
// The lock is an flock on <config root>/.box/lock, a tree the seedbox's user can
// write: it is opened through internal/safefs and never through a link, and a config
// root that is not there is no lock.
package boxlock

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"syscall"

	"github.com/swizzin/s5n/internal/safefs"
)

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

// Lock is a held flock on one config root's lock file. The file is never removed:
// unlinking it would let a later command lock a different inode while this one
// still held the old.
type Lock struct {
	file *os.File
	tree *safefs.Tree
}

// Path is where one config root's lock lives.
func Path(configRoot string) string {
	return filepath.Join(configRoot, boxDir, lockName)
}

// Shared takes the lock a writer takes; two writers hold it together. ErrBusy is its
// only error: a lock that cannot be taken must not stop a command that runs without
// one, and Exclusive refuses the same tree.
func Shared(configRoot string) (*Lock, error) {
	l, err := take(configRoot, ModeShared)
	if err != nil && !errors.Is(err, ErrBusy) {
		return nil, nil
	}
	return l, err
}

// Exclusive takes the lock `box preset` takes: no other box command holds one
// beside it. A missing config root is no lock and no error.
func Exclusive(configRoot string) (*Lock, error) {
	return take(configRoot, ModeExclusive)
}

// Close releases the lock. A nil Lock is no lock, which is what a missing config
// root returns.
func (l *Lock) Close() error {
	if l == nil {
		return nil
	}
	var err error
	if l.file != nil {
		err = l.file.Close()
		l.file = nil
	}
	if l.tree != nil {
		if terr := l.tree.Close(); err == nil {
			err = terr
		}
		l.tree = nil
	}
	return err
}

func take(configRoot string, mode Mode) (*Lock, error) {
	if configRoot == "" {
		return nil, nil
	}
	tree, err := safefs.OpenAt(configRoot)
	if err != nil {
		// A fresh host has no config root yet: there is nothing to lock, and
		// the command that would create it writes alone.
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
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
	return &Lock{file: f, tree: tree}, nil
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
