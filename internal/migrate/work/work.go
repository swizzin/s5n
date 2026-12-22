// Package work holds a migrate run's private working copies: beside the
// snapshot, never in $TMPDIR, which is a tmpfs on some hosts and a source's
// state can be gigabytes.
package work

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/swizzin/s5n/internal/say"
)

// New makes a 0700 directory under under, the snapshot file's own directory,
// which it creates 0700 when it is not there, and the function that removes it.
func New(under string) (string, func(), error) {
	none := func() {}
	if under == "" {
		return "", none, errors.New("no directory for a working copy: a migrate run keeps what it extracts beside its snapshot")
	}
	if info, err := os.Stat(under); err == nil {
		if !info.IsDir() {
			return "", none, fmt.Errorf("a private directory beside %s: it is not a directory", under)
		}
	} else if errors.Is(err, fs.ErrNotExist) {
		if err := os.MkdirAll(under, 0o700); err != nil { //nolint:forbidigo // a snapshot's directory: /var/lib/s5n/migrate is root's 0700, or root's --out
			return "", none, fmt.Errorf("a private directory beside %s: %w", under, err)
		}
	} else {
		return "", none, fmt.Errorf("a private directory beside %s: %w", under, err)
	}
	removeAbandoned(under)
	dir, err := os.MkdirTemp(under, prefix) //nolint:forbidigo // a 0700 directory under a random name: mkdir is atomic, nothing can be planted
	if err != nil {
		return "", none, fmt.Errorf("a private directory in %s: %w", under, err)
	}
	lock, lockErr := hold(dir)
	remove := func() {
		os.RemoveAll(dir) //nolint:forbidigo // the 0700 directory this run made under a random name
		if lockErr == nil {
			lock.Close()
		}
	}
	forget := say.BeforeQuit(remove)
	return dir, func() { remove(); forget() }, nil
}

const prefix = "box-work-"

const startingUp = time.Minute

func hold(dir string) (*os.File, error) {
	f, err := os.Open(dir)
	if err != nil {
		return nil, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		return nil, err
	}
	return f, nil
}

func removeAbandoned(under string) {
	entries, err := os.ReadDir(under)
	if err != nil {
		return
	}
	for _, e := range entries {
		if !e.IsDir() || !strings.HasPrefix(e.Name(), prefix) {
			continue
		}
		info, err := e.Info()
		if err != nil || time.Since(info.ModTime()) < startingUp {
			continue
		}
		dir := filepath.Join(under, e.Name())
		lock, err := hold(dir)
		if err != nil {
			continue
		}
		os.RemoveAll(dir) //nolint:forbidigo // a 0700 directory an earlier run made here and no run holds
		lock.Close()
	}
}
