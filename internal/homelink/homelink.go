// Package homelink puts a link in a seedbox user's home. The user owns that directory and
// can swap any name in it at any moment, so root never writes there with its own rights: the
// kernel checks each call against the user's, and a swap wins nothing they couldn't do alone.
package homelink

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"

	"golang.org/x/sys/unix"
)

type Outcome int

const (
	Made Outcome = iota
	Already
	Taken
)

func Make(home, name, target string, uid, gid int) (Outcome, error) {
	out := Taken
	err := as(uid, gid, func() error {
		dir, err := unix.Open(home, unix.O_PATH|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
		if err != nil {
			return fmt.Errorf("open %s as uid %d: %w", home, uid, err)
		}
		defer func() { _ = unix.Close(dir) }()
		err = unix.Symlinkat(target, dir, name)
		if err == nil {
			out = Made
			return nil
		}
		if !errors.Is(err, unix.EEXIST) {
			return fmt.Errorf("link %s to %s as uid %d: %w", filepath.Join(home, name), target, uid, err)
		}
		buf := make([]byte, unix.PathMax)
		if n, rerr := unix.Readlinkat(dir, name, buf); rerr == nil && filepath.Clean(string(buf[:n])) == filepath.Clean(target) {
			out = Already
		}
		return nil
	})
	return out, err
}

func Writable(home string, uid, gid int) error {
	return as(uid, gid, func() error {
		return unix.Faccessat(unix.AT_FDCWD, home, unix.W_OK|unix.X_OK, unix.AT_EACCESS)
	})
}

// Leaving uid 0 drops the capabilities that pass over file permissions, on this thread only:
// https://man7.org/linux/man-pages/man7/capabilities.7.html
func as(uid, gid int, f func() error) error {
	if os.Geteuid() == uid {
		return f()
	}
	if os.Geteuid() != 0 {
		return fmt.Errorf("only root can act as uid %d", uid)
	}
	done := make(chan error, 1)
	go func() {
		// Go ends a thread whose goroutine exits locked: https://pkg.go.dev/runtime#LockOSThread
		runtime.LockOSThread()
		done <- func() error {
			if _, _, errno := unix.RawSyscall(unix.SYS_SETGROUPS, 0, 0, 0); errno != 0 {
				return fmt.Errorf("drop root's groups: %w", errno)
			}
			// Neither call reports a failure: https://man7.org/linux/man-pages/man2/setfsuid.2.html
			_, _ = unix.SetfsgidRetGid(gid)
			_, _ = unix.SetfsuidRetUid(uid)
			nowGID, _ := unix.SetfsgidRetGid(-1)
			nowUID, _ := unix.SetfsuidRetUid(-1)
			if nowUID != uid || nowGID != gid {
				return fmt.Errorf("act as %d:%d: the kernel kept %d:%d", uid, gid, nowUID, nowGID)
			}
			return f()
		}()
	}()
	return <-done
}
