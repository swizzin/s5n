package setup

import (
	"bufio"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"syscall"
	"unsafe"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/settingsdirs"
	"golang.org/x/sys/unix"
)

// LinuxPathHost is the real host: stat, statfs, /proc/self/mountinfo, mkdir and
// chown. The only implementation that touches a machine; init runs against a fixture.
type LinuxPathHost struct{}

func (LinuxPathHost) Stat(path string) (FileInfo, error) { return statPath(path, false) }

// Lstat is Stat without following a symlink.
func (LinuxPathHost) Lstat(path string) (FileInfo, error) { return statPath(path, true) }

func statPath(path string, link bool) (FileInfo, error) {
	stat := os.Stat
	if link {
		stat = os.Lstat
	}
	info, err := stat(path)
	if err != nil {
		return FileInfo{}, err
	}
	out := FileInfo{IsDir: info.IsDir(), Symlink: info.Mode()&fs.ModeSymlink != 0, Mode: info.Mode().Perm()}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		out.UID = int(st.Uid)
		out.GID = int(st.Gid)
	}
	return out, nil
}

func (LinuxPathHost) StatFS(path string) (FSInfo, error) {
	var st syscall.Statfs_t
	if err := syscall.Statfs(path, &st); err != nil {
		return FSInfo{}, err
	}
	block := int64(st.Bsize)
	return FSInfo{Free: int64(st.Bavail) * block, Total: int64(st.Blocks) * block}, nil
}

func (LinuxPathHost) MountInfo() ([]Mount, error) {
	f, err := os.Open("/proc/self/mountinfo")
	if err != nil {
		return nil, err
	}
	defer f.Close()
	return parseMountInfo(f)
}

func (LinuxPathHost) ReadDir(path string, max int) ([]DirEntry, bool, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, false, err
	}
	defer f.Close()
	// ReadDir(n>0) reports the end of the directory as io.EOF; an empty directory is
	// not a failure.
	entries, err := f.ReadDir(max + 1)
	if err != nil && !errors.Is(err, io.EOF) && len(entries) == 0 {
		return nil, false, err
	}
	more := len(entries) > max
	if more {
		entries = entries[:max]
	}
	out := make([]DirEntry, 0, len(entries))
	for _, e := range entries {
		entry := DirEntry{Name: e.Name(), IsDir: e.IsDir()}
		if !entry.IsDir {
			if info, err := e.Info(); err == nil {
				entry.Size = info.Size()
			}
		}
		out = append(out, entry)
	}
	return out, more, nil
}

// MakeRoot is configure's write for a root it creates: settingsdirs.MakeRoot is the
// one implementation, so configure and apply agree on how a root is made.
func (LinuxPathHost) MakeRoot(path string, uid, gid int) (bool, error) {
	return settingsdirs.MakeRoot(path, uid, gid)
}

// MakeUserRoot makes the default tree's root-owned per-user parent.
func (LinuxPathHost) MakeUserRoot(path string, gid int) (bool, error) {
	return settingsdirs.MakeUserRoot(path, gid)
}

// Users reads the host passwd through the shared parser.
func (LinuxPathHost) Users() ([]homeguard.User, error) { return homeguard.Users() }

// HomeProblem asks the shared home guard whether dir is a passwd home or holds
// account markers.
func (LinuxPathHost) HomeProblem(dir string) string { return homeguard.Problem(dir) }

// HomeBase is the configured HOME base for a new account.
func (LinuxPathHost) HomeBase() (HomeBase, error) { return configuredHomeBase(), nil }

func configuredHomeBase() HomeBase {
	return homeBaseFrom("/etc/default/useradd", "/etc/adduser.conf")
}

func homeBaseFrom(useraddPath, adduserPath string) HomeBase {
	if value := configValue(useraddPath, "HOME"); filepath.IsAbs(value) {
		return HomeBase{Path: value, Source: useraddPath}
	}
	if value := configValue(adduserPath, "DHOME"); filepath.IsAbs(value) {
		return HomeBase{Path: value, Source: adduserPath}
	}
	return HomeBase{Path: "/home"}
}

func configValue(path, key string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	value := ""
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimSpace(raw)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || strings.TrimSpace(k) != key {
			continue
		}
		v = strings.TrimSpace(v)
		if len(v) >= 2 && (v[0] == '"' && v[len(v)-1] == '"' || v[0] == '\'' && v[len(v)-1] == '\'') {
			v = v[1 : len(v)-1]
		}
		if v != "" {
			value = v
		}
	}
	return value
}

// Owned checks the directory a missing root would be made under, without keeping it
// open: the write happens after the last question, so the rule is asked here.
func (LinuxPathHost) Owned(dir string, uid int) error { return safefs.CheckOwned(dir, uid) }

// Readlink is the target of one link, as the host wrote it.
func (LinuxPathHost) Readlink(path string) (string, error) { return os.Readlink(path) }

// Resolve is the path a name really has, links and all.
func (LinuxPathHost) Resolve(path string) (string, error) { return resolveLinks(LinuxPathHost{}, path) }

// Own is the settings directories' write half on the real host.
func (LinuxPathHost) Own(root string, plan settingsdirs.Plan, uid, gid int) (created, given []string, err error) {
	return settingsdirs.Own(root, plan, uid, gid)
}

// CanWrite asks the kernel as uid:gid. The directory is opened as this process is
// (root, in practice), so a parent's permissions do not matter: a pod gets the
// directory bind-mounted. A name is opened inside root's handle and never through a link.
func (LinuxPathHost) CanWrite(root, name string, uid, gid int) Access {
	const flags = unix.O_PATH | unix.O_DIRECTORY | unix.O_CLOEXEC
	fd, err := unix.Open(root, flags, 0)
	if err != nil {
		return AccessUnknown
	}
	defer unix.Close(fd) //nolint:errcheck // a read-only probe
	if name == "" {
		return accessAs(fd, uid, gid)
	}
	sub, err := unix.Openat(fd, name, flags|unix.O_NOFOLLOW, 0)
	switch {
	case errors.Is(err, unix.ENOENT):
		return accessAs(fd, uid, gid)
	case err != nil:
		return AccessUnknown
	}
	defer unix.Close(sub) //nolint:errcheck // a read-only probe
	return accessAs(sub, uid, gid)
}

// accessAs becomes uid:gid on a thread that never comes back: LockOSThread without
// UnlockOSThread ends the thread with the goroutine, so no other goroutine's ids
// move.
func accessAs(fd, uid, gid int) Access {
	euid, egid := os.Geteuid(), os.Getegid()
	done := make(chan Access, 1)
	go func() {
		runtime.LockOSThread()
		if err := becomeID(uid, gid); err != nil {
			// Without root the ids can only be the ones we already have.
			if errors.Is(err, unix.EPERM) && euid == uid && egid == gid {
				done <- checkAccess(fd)
				return
			}
			done <- AccessUnknown
			return
		}
		done <- checkAccess(fd)
	}()
	return <-done
}

// becomeID sets this thread's groups, group and user, in that order, with raw
// syscalls: syscall.Setuid and friends change every thread in the process.
func becomeID(uid, gid int) error {
	groups := []uint32{uint32(gid)}
	if _, _, errno := unix.RawSyscall(unix.SYS_SETGROUPS, uintptr(len(groups)), uintptr(unsafe.Pointer(&groups[0])), 0); errno != 0 {
		return errno
	}
	if _, _, errno := unix.RawSyscall(unix.SYS_SETRESGID, uintptr(gid), uintptr(gid), uintptr(gid)); errno != 0 {
		return errno
	}
	if _, _, errno := unix.RawSyscall(unix.SYS_SETRESUID, uintptr(uid), uintptr(uid), uintptr(uid)); errno != 0 {
		return errno
	}
	return nil
}

// checkAccess is access(2) as the current thread's ids on the opened directory.
func checkAccess(fd int) Access {
	err := unix.Faccessat(fd, ".", unix.W_OK|unix.X_OK, 0)
	// The kernel refuses on the mode before it looks at a read-only mount, which no
	// chown fixes.
	var fs unix.Statfs_t
	if err != nil && unix.Fstatfs(fd, &fs) == nil && fs.Flags&unix.ST_RDONLY != 0 {
		return AccessReadOnly
	}
	switch {
	case err == nil:
		return AccessWritable
	case errors.Is(err, unix.EACCES), errors.Is(err, unix.EPERM):
		return AccessDenied
	case errors.Is(err, unix.EROFS):
		return AccessReadOnly
	}
	return AccessUnknown
}

var _ PathHost = LinuxPathHost{}

// parseMountInfo reads /proc/self/mountinfo:
//
//	36 35 98:0 /mnt1 /mnt2 rw,noatime master:1 - ext3 /dev/root rw,errors=continue
//
// Only the device, mount point, filesystem type and source are kept. Everything
// before the "-" separator is fixed, and the type and source follow it, so the
// optional fields need no parsing.
func parseMountInfo(r io.Reader) ([]Mount, error) {
	scanner := bufio.NewScanner(r)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var out []Mount
	for scanner.Scan() {
		fields := strings.Fields(scanner.Text())
		if len(fields) < 7 {
			continue
		}
		sep := -1
		for i, f := range fields {
			if f == "-" {
				sep = i
				break
			}
		}
		if sep < 6 || sep+2 >= len(fields) {
			continue
		}
		major, minor, ok := splitDevice(fields[2])
		if !ok {
			continue
		}
		out = append(out, Mount{
			Major:  major,
			Minor:  minor,
			Point:  unescapeMount(fields[4]),
			FSType: fields[sep+1],
			Source: unescapeMount(fields[sep+2]),
		})
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

func splitDevice(s string) (int, int, bool) {
	maj, min, ok := strings.Cut(s, ":")
	if !ok {
		return 0, 0, false
	}
	major, err := strconv.Atoi(maj)
	if err != nil {
		return 0, 0, false
	}
	minor, err := strconv.Atoi(min)
	if err != nil {
		return 0, 0, false
	}
	return major, minor, true
}

// unescapeMount decodes mountinfo's octal escapes (\040 is a space).
func unescapeMount(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		if s[i] == '\\' && i+3 < len(s) {
			if n, err := strconv.ParseUint(s[i+1:i+4], 8, 8); err == nil {
				b.WriteByte(byte(n))
				i += 3
				continue
			}
		}
		b.WriteByte(s[i])
	}
	return b.String()
}
