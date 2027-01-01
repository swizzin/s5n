package bootstrap

import (
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

type IPv6Setup int

const (
	IPv6SetupNone IPv6Setup = iota
	IPv6SetupRunning
	IPv6SetupInterrupted
)

func IPv6SetupPath(record string) string {
	return filepath.Join(filepath.Dir(record), "enabling-ipv6")
}

func ReadIPv6Setup(path string) IPv6Setup {
	f, err := os.Open(path)
	if err != nil {
		return IPv6SetupNone
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_SH|syscall.LOCK_NB); errors.Is(err, syscall.EWOULDBLOCK) {
		return IPv6SetupRunning
	}
	return IPv6SetupInterrupted
}

type ipv6Marker struct{ file *os.File }

func markIPv6Setup(path string) (*ipv6Marker, error) {
	f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o644) //nolint:forbidigo // box's own file: /etc/s5n is root's 0755, or root's --record
	if err != nil {
		return nil, err
	}
	if err := errors.Join(f.Chmod(0o644), syscall.Flock(int(f.Fd()), syscall.LOCK_EX), f.Sync(), syncDir(filepath.Dir(path))); err != nil {
		_ = f.Close()
		return nil, err
	}
	return &ipv6Marker{f}, nil
}

func syncDir(dir string) error {
	d, err := os.Open(dir)
	if err != nil {
		return err
	}
	defer d.Close()
	return d.Sync()
}

func ipv6SetupArchive(path string) string {
	data, _ := os.ReadFile(path)
	return strings.TrimSpace(string(data))
}

func (m *ipv6Marker) write(archive string) error {
	if err := m.file.Truncate(0); err != nil {
		return err
	}
	if _, err := m.file.WriteAt([]byte(archive), 0); err != nil {
		return err
	}
	return m.file.Sync()
}

func (m *ipv6Marker) remove() error {
	err := os.Remove(m.file.Name()) //nolint:forbidigo // box's own file: /etc/s5n is root's 0755, or root's --record
	if errors.Is(err, fs.ErrNotExist) {
		err = nil
	}
	return errors.Join(err, m.file.Close())
}

func (m *ipv6Marker) leave() { _ = m.file.Close() }
