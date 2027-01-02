package homelink

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/sys/unix"

	"github.com/swizzin/s5n/internal/safefs"
)

func asOwner[T any](path string, uid, gid int, f func() (T, error)) (T, error) {
	return safefs.Within(path, func() (T, error) {
		var out T
		err := as(uid, gid, func() error {
			v, err := f()
			if err != nil {
				return err
			}
			out = v
			return nil
		})
		if err != nil {
			var zero T
			return zero, err
		}
		return out, nil
	})
}

func splitOwnerPath(rel string) (dirs []string, base string, err error) {
	if rel == "" || filepath.IsAbs(rel) {
		return nil, "", fmt.Errorf("%q is not a relative path", rel)
	}
	parts := strings.Split(filepath.ToSlash(rel), "/")
	for _, p := range parts {
		if p == "" || p == "." || p == ".." {
			return nil, "", fmt.Errorf("%q is not a clean relative path", rel)
		}
	}
	if len(parts) == 1 {
		return nil, parts[0], nil
	}
	return parts[:len(parts)-1], parts[len(parts)-1], nil
}

func ownerPathError(op, path string, err error) error {
	if err == nil {
		return nil
	}
	var pe *fs.PathError
	if errors.As(err, &pe) {
		return err
	}
	return &fs.PathError{Op: op, Path: path, Err: err}
}

func openAnchorDir(anchor string) (*os.File, error) {
	fd, err := unix.Open(anchor, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), anchor), nil
}

func openChildDir(parent *os.File, name string, create bool) (*os.File, error) {
	fd, err := unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err == nil {
		return os.NewFile(uintptr(fd), name), nil
	}
	if !create || !errors.Is(err, unix.ENOENT) {
		return nil, err
	}
	if err := unix.Mkdirat(int(parent.Fd()), name, 0o700); err != nil && !errors.Is(err, unix.EEXIST) {
		return nil, err
	} else if err == nil {
		_ = unix.Fsync(int(parent.Fd()))
	}
	fd, err = unix.Openat(int(parent.Fd()), name, unix.O_RDONLY|unix.O_DIRECTORY|unix.O_CLOEXEC|unix.O_NOFOLLOW, 0)
	if err != nil {
		return nil, err
	}
	return os.NewFile(uintptr(fd), name), nil
}

func ownerDir(anchor, rel string, create bool) (*os.File, string, error) {
	dirs, base, err := splitOwnerPath(rel)
	if err != nil {
		return nil, "", err
	}
	cur, err := openAnchorDir(anchor)
	if err != nil {
		return nil, "", ownerPathError("open", anchor, err)
	}
	at := anchor
	for _, name := range dirs {
		next, err := openChildDir(cur, name, create)
		if err != nil {
			cur.Close()
			return nil, "", ownerPathError("open", filepath.Join(at, name), err)
		}
		cur.Close()
		cur = next
		at = filepath.Join(at, name)
	}
	return cur, base, nil
}

func lstatAt(dir *os.File, base, path string) (unix.Stat_t, bool, error) {
	var st unix.Stat_t
	fd, err := unix.Openat(int(dir.Fd()), base, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
	if errors.Is(err, unix.ENOENT) {
		return st, false, nil
	}
	if err != nil {
		return st, false, ownerPathError("stat", path, err)
	}
	defer func() { _ = unix.Close(fd) }()
	if err := unix.Fstat(fd, &st); err != nil {
		return st, false, ownerPathError("stat", path, err)
	}
	return st, true, nil
}

func checkOwnerFile(path string, st unix.Stat_t) error {
	if st.Mode&unix.S_IFMT != unix.S_IFREG {
		return fmt.Errorf("%s is not a regular file", path)
	}
	return nil
}

func checkOwnerUser(path string, st unix.Stat_t, uid int) error {
	if int(st.Uid) != uid && st.Uid != 0 {
		return fmt.Errorf("%s is owned by uid %d. Change its owner or move it away", path, st.Uid)
	}
	return nil
}

func modeOf(st unix.Stat_t) fs.FileMode {
	m := fs.FileMode(st.Mode & 0o777)
	if st.Mode&unix.S_ISUID != 0 {
		m |= fs.ModeSetuid
	}
	if st.Mode&unix.S_ISGID != 0 {
		m |= fs.ModeSetgid
	}
	if st.Mode&unix.S_ISVTX != 0 {
		m |= fs.ModeSticky
	}
	return m
}

func Read(anchor, rel string, uid, gid int, limit int64) ([]byte, fs.FileMode, error) {
	type got struct {
		data []byte
		mode fs.FileMode
	}
	path := filepath.Join(anchor, rel)
	out, err := asOwner(path, uid, gid, func() (got, error) {
		dir, base, err := ownerDir(anchor, rel, false)
		if err != nil {
			return got{}, err
		}
		defer dir.Close()
		fd, err := unix.Openat(int(dir.Fd()), base, unix.O_PATH|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0)
		if errors.Is(err, unix.ENOENT) {
			return got{}, &fs.PathError{Op: "open", Path: path, Err: syscall.ENOENT}
		}
		if err != nil {
			return got{}, ownerPathError("open", path, err)
		}
		var st unix.Stat_t
		if err := unix.Fstat(fd, &st); err != nil {
			_ = unix.Close(fd)
			return got{}, ownerPathError("open", path, err)
		}
		if err := checkOwnerFile(path, st); err != nil {
			_ = unix.Close(fd)
			return got{}, err
		}
		if err := checkOwnerUser(path, st, uid); err != nil {
			_ = unix.Close(fd)
			return got{}, err
		}
		held := os.NewFile(uintptr(fd), path)
		defer held.Close()
		f, err := os.Open("/proc/self/fd/" + strconv.Itoa(int(held.Fd())))
		if err != nil {
			return got{}, ownerPathError("open", path, err)
		}
		defer f.Close()
		data, err := io.ReadAll(io.LimitReader(f, limit+1))
		if err != nil {
			return got{}, ownerPathError("read", path, err)
		}
		if int64(len(data)) > limit {
			return got{}, fmt.Errorf("%s is larger than %d MiB", path, limit>>20)
		}
		return got{data, modeOf(st)}, nil
	})
	return out.data, out.mode, err
}

func Stat(anchor, rel string, uid, gid int) (fs.FileMode, error) {
	path := filepath.Join(anchor, rel)
	return asOwner(path, uid, gid, func() (fs.FileMode, error) {
		dir, base, err := ownerDir(anchor, rel, false)
		if err != nil {
			return 0, err
		}
		defer dir.Close()
		st, exists, err := lstatAt(dir, base, path)
		if err != nil {
			return 0, err
		}
		if !exists {
			return 0, &fs.PathError{Op: "stat", Path: path, Err: syscall.ENOENT}
		}
		if err := checkOwnerFile(path, st); err != nil {
			return 0, err
		}
		if err := checkOwnerUser(path, st, uid); err != nil {
			return 0, err
		}
		return modeOf(st), nil
	})
}

func ownerTemp(dir *os.File, base string) (string, int, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", -1, err
	}
	name := "." + base + ".tmp-" + hex.EncodeToString(b[:])
	fd, err := unix.Openat(int(dir.Fd()), name, unix.O_WRONLY|unix.O_CREAT|unix.O_EXCL|unix.O_NOFOLLOW|unix.O_CLOEXEC, 0o600)
	if err != nil {
		return "", -1, err
	}
	return name, fd, nil
}

func writeAll(fd int, data []byte) error {
	for len(data) > 0 {
		n, err := unix.Write(fd, data)
		if err != nil {
			if errors.Is(err, syscall.EINTR) {
				continue
			}
			return err
		}
		if n == 0 {
			return io.ErrShortWrite
		}
		data = data[n:]
	}
	return nil
}

func Write(anchor, rel string, data []byte, mode fs.FileMode, uid, gid int) error {
	path := filepath.Join(anchor, rel)
	_, err := asOwner(path, uid, gid, func() (struct{}, error) {
		dir, base, err := ownerDir(anchor, rel, true)
		if err != nil {
			return struct{}{}, err
		}
		defer dir.Close()
		if st, exists, err := lstatAt(dir, base, path); err != nil {
			return struct{}{}, err
		} else if exists {
			if err := checkOwnerFile(path, st); err != nil {
				return struct{}{}, err
			}
		}
		tmp, fd, err := ownerTemp(dir, base)
		if err != nil {
			return struct{}{}, ownerPathError("write", path, err)
		}
		committed := false
		defer func() {
			if !committed {
				_ = unix.Unlinkat(int(dir.Fd()), tmp, 0)
			}
		}()
		if err := writeAll(fd, data); err != nil {
			_ = unix.Close(fd)
			return struct{}{}, ownerPathError("write", path, err)
		}
		if err := unix.Fsync(fd); err != nil {
			_ = unix.Close(fd)
			return struct{}{}, ownerPathError("write", path, err)
		}
		if err := unix.Fchmod(fd, uint32(mode.Perm())); err != nil {
			_ = unix.Close(fd)
			return struct{}{}, ownerPathError("write", path, err)
		}
		if err := unix.Close(fd); err != nil {
			return struct{}{}, ownerPathError("write", path, err)
		}
		if err := unix.Renameat(int(dir.Fd()), tmp, int(dir.Fd()), base); err != nil {
			return struct{}{}, ownerPathError("write", path, err)
		}
		committed = true
		_ = unix.Fsync(int(dir.Fd()))
		return struct{}{}, nil
	})
	return err
}

func Remove(anchor, rel string, uid, gid int) error {
	path := filepath.Join(anchor, rel)
	_, err := asOwner(path, uid, gid, func() (struct{}, error) {
		dir, base, err := ownerDir(anchor, rel, false)
		if err != nil {
			return struct{}{}, err
		}
		defer dir.Close()
		st, exists, err := lstatAt(dir, base, path)
		if err != nil {
			return struct{}{}, err
		}
		if !exists {
			return struct{}{}, &fs.PathError{Op: "remove", Path: path, Err: syscall.ENOENT}
		}
		if err := checkOwnerFile(path, st); err != nil {
			return struct{}{}, err
		}
		if err := unix.Unlinkat(int(dir.Fd()), base, 0); err != nil {
			return struct{}{}, ownerPathError("remove", path, err)
		}
		_ = unix.Fsync(int(dir.Fd()))
		return struct{}{}, nil
	})
	return err
}

func SetAside(anchor, rel string, uid, gid int) (string, error) {
	path := filepath.Join(anchor, rel)
	dest := ""
	_, err := asOwner(path, uid, gid, func() (struct{}, error) {
		dir, base, err := ownerDir(anchor, rel, false)
		if err != nil {
			return struct{}{}, err
		}
		defer dir.Close()
		_, exists, err := lstatAt(dir, base, path)
		if err != nil {
			return struct{}{}, err
		}
		if !exists {
			return struct{}{}, &fs.PathError{Op: "rename", Path: path, Err: syscall.ENOENT}
		}
		for i := 1; ; i++ {
			name := base + ".ignored"
			if i > 1 {
				name = fmt.Sprintf("%s.ignored-%d", base, i)
			}
			err := unix.Renameat2(int(dir.Fd()), base, int(dir.Fd()), name, unix.RENAME_NOREPLACE)
			if errors.Is(err, unix.ENOSYS) {
				if _, taken, lerr := lstatAt(dir, name, path); lerr != nil {
					return struct{}{}, lerr
				} else if taken {
					continue
				}
				err = unix.Renameat(int(dir.Fd()), base, int(dir.Fd()), name)
			}
			if errors.Is(err, unix.EEXIST) {
				continue
			}
			if err != nil {
				return struct{}{}, ownerPathError("rename", path, err)
			}
			_ = unix.Fsync(int(dir.Fd()))
			dest = filepath.Join(anchor, filepath.Dir(rel), name)
			return struct{}{}, nil
		}
	})
	return dest, err
}

func Writable(anchor, rel string, uid, gid int) error {
	path := filepath.Join(anchor, rel)
	_, err := asOwner(path, uid, gid, func() (struct{}, error) {
		if rel == "." || rel == "" {
			dir, err := openAnchorDir(anchor)
			if err != nil {
				return struct{}{}, ownerPathError("open", anchor, err)
			}
			defer dir.Close()
			if err := unix.Faccessat(int(dir.Fd()), ".", unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
				return struct{}{}, ownerPathError("write", anchor, err)
			}
			return struct{}{}, nil
		}
		dirs, _, err := splitOwnerPath(rel)
		if err != nil {
			return struct{}{}, err
		}
		cur, err := openAnchorDir(anchor)
		if err != nil {
			return struct{}{}, ownerPathError("open", anchor, err)
		}
		defer func() { cur.Close() }()
		at := anchor
		for _, name := range dirs {
			next, err := openChildDir(cur, name, false)
			if errors.Is(err, unix.ENOENT) {
				if err := unix.Faccessat(int(cur.Fd()), ".", unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
					return struct{}{}, ownerPathError("write", at, err)
				}
				return struct{}{}, nil
			}
			if err != nil {
				return struct{}{}, ownerPathError("write", filepath.Join(at, name), err)
			}
			cur.Close()
			cur = next
			at = filepath.Join(at, name)
		}
		if err := unix.Faccessat(int(cur.Fd()), ".", unix.W_OK|unix.X_OK, unix.AT_EACCESS); err != nil {
			return struct{}{}, ownerPathError("write", at, err)
		}
		return struct{}{}, nil
	})
	return err
}
