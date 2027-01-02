package safefs

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"syscall"
	"time"

	"golang.org/x/sys/unix"
)

const readWait = 30 * time.Second

const maxLinks = 40

var errSteered = errors.New("uses a symlink another user can change. Pass the real path")

func ReadFile(path string, limit int64) ([]byte, fs.FileMode, error) {
	type result struct {
		data []byte
		mode fs.FileMode
	}
	got, err := Within(path, func() (result, error) {
		data, mode, err := readFile(path, limit)
		return result{data, mode}, err
	})
	if errors.Is(err, errSteered) {
		return nil, 0, fmt.Errorf("%s %w", path, err)
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		err = pe.Err
	}
	if no := syscall.Errno(0); errors.As(err, &no) {
		return nil, 0, &fs.PathError{Op: "read", Path: path, Err: no}
	}
	if err != nil {
		return nil, 0, err
	}
	return got.data, got.mode, nil
}

func Within[T any](path string, f func() (T, error)) (T, error) {
	return within(path, readWait, f)
}

func within[T any](path string, wait time.Duration, f func() (T, error)) (T, error) {
	type answer struct {
		value T
		err   error
	}
	done := make(chan answer, 1)
	go func() {
		value, err := f()
		done <- answer{value, err}
	}()
	select {
	case a := <-done:
		return a.value, a.err
	case <-time.After(wait):
		var none T
		return none, fmt.Errorf("reading %s timed out after %s", path, wait)
	}
}

func readFile(path string, limit int64) ([]byte, fs.FileMode, error) {
	held, err := hold(path)
	if err != nil {
		return nil, 0, err
	}
	defer held.Close()
	info, err := held.Stat()
	if err != nil {
		return nil, 0, err
	}
	if !info.Mode().IsRegular() {
		return nil, 0, fmt.Errorf("%s is not a regular file", path)
	}
	// An O_PATH handle is opened for reading through its /proc name, which is the same
	// file whatever its path names by now: https://man7.org/linux/man-pages/man2/open.2.html
	f, err := os.Open(fmt.Sprintf("/proc/self/fd/%d", held.Fd()))
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, 0, err
	}
	if int64(len(data)) > limit {
		return nil, 0, fmt.Errorf("%s is larger than %d MiB", path, limit>>20)
	}
	return data, info.Mode(), nil
}

// An O_PATH open runs no driver and waits on no pipe, so what the path names is known
// before anything is opened: https://man7.org/linux/man-pages/man2/open.2.html
func hold(path string) (*os.File, error) {
	if os.Geteuid() != 0 {
		return openPath(unix.AT_FDCWD, path, 0)
	}
	names := strings.Split(path, "/")
	start := "."
	if names[0] == "" {
		start = "/"
	}
	at, err := openPath(unix.AT_FDCWD, start, unix.O_DIRECTORY)
	if err != nil {
		return nil, err
	}
	for links := 0; len(names) > 0; {
		alone, err := rootsFolder(at)
		if err != nil {
			at.Close()
			return nil, err
		}
		if !alone {
			next, err := openUnlinked(at, strings.Join(names, "/"))
			at.Close()
			return next, err
		}
		next, target, err := step(at, names[0])
		if err != nil {
			at.Close()
			return nil, err
		}
		names = names[1:]
		if next != nil {
			at.Close()
			at = next
			continue
		}
		if links++; links > maxLinks {
			at.Close()
			return nil, unix.ELOOP
		}
		names = append(strings.Split(target, "/"), names...)
		if names[0] != "" {
			continue
		}
		at.Close()
		if at, err = openPath(unix.AT_FDCWD, "/", unix.O_DIRECTORY); err != nil {
			return nil, err
		}
	}
	return at, nil
}

func step(at *os.File, name string) (next *os.File, target string, err error) {
	if name == "" {
		name = "."
	}
	next, err = openPath(int(at.Fd()), name, unix.O_NOFOLLOW)
	if err != nil {
		return nil, "", err
	}
	info, err := next.Stat()
	if err != nil {
		next.Close()
		return nil, "", err
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return next, "", nil
	}
	defer next.Close()
	if st, ok := info.Sys().(*syscall.Stat_t); !ok || st.Uid != 0 {
		return nil, "", errSteered
	}
	kind, err := filesystem(next)
	if err != nil {
		return nil, "", err
	}
	// A link in /proc opens the file itself, and its text may name nothing:
	// https://man7.org/linux/man-pages/man7/symlink.7.html
	if kind == unix.PROC_SUPER_MAGIC {
		next, err = openPath(int(at.Fd()), name, 0)
		return next, "", err
	}
	buf := make([]byte, unix.PathMax)
	n, err := unix.Readlinkat(int(next.Fd()), "", buf)
	return nil, string(buf[:n]), err
}

func openPath(at int, name string, flags int) (*os.File, error) {
	fd, err := unix.Openat(at, name, unix.O_PATH|unix.O_CLOEXEC|flags, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func openUnlinked(at *os.File, rest string) (*os.File, error) {
	fd, err := unix.Openat2(int(at.Fd()), "./"+rest, &unix.OpenHow{
		Flags:   unix.O_PATH | unix.O_CLOEXEC,
		Resolve: unix.RESOLVE_NO_SYMLINKS,
	})
	if errors.Is(err, unix.ELOOP) {
		return nil, errSteered
	}
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), rest), nil
}

// A FUSE mount says whatever the user who mounted it likes about who owns a file:
// https://man7.org/linux/man-pages/man4/fuse.4.html
func rootsFolder(dir *os.File) (bool, error) {
	info, err := dir.Stat()
	if err != nil {
		return false, err
	}
	kind, err := filesystem(dir)
	return rootKeeps(info) && kind != unix.FUSE_SUPER_MAGIC, err
}

func filesystem(f *os.File) (int64, error) {
	var st unix.Statfs_t
	err := unix.Fstatfs(int(f.Fd()), &st)
	return int64(st.Type), err
}
