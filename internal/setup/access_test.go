package setup

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"runtime"
	"testing"

	"golang.org/x/sys/unix"
)

// The real check asks the kernel as the box's user: the modes, groups, ACLs and a
// read-only mount all count, so a directory the owner alone can write is writable
// and one that is only readable is not.
func TestCanWriteAsTheBoxUser(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("becoming another user is root's alone")
	}
	dir := t.TempDir()
	const uid, gid = 4242, 4343
	if err := os.Chown(dir, uid, gid); err != nil {
		t.Fatal(err)
	}
	host := LinuxPathHost{}
	for _, tc := range []struct {
		name string
		mode os.FileMode
		want Access
	}{
		{"owner writes", 0o700, AccessWritable},
		{"owner reads only", 0o500, AccessDenied},
		{"no write for anyone", 0o555, AccessDenied},
		{"everyone writes", 0o777, AccessWritable},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if err := os.Chmod(dir, tc.mode); err != nil {
				t.Fatal(err)
			}
			got := host.CanWrite(dir, "", uid, gid)
			if got != tc.want {
				t.Fatalf("mode %04o = %v, want %v", tc.mode, got, tc.want)
			}
		})
	}
}

// Without root the ids are already ours: a plain access is the answer, and the
// mode still decides.
func TestCanWriteAsTheInvokingUser(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root's own ids are always writable, so the mode is not what decides")
	}
	dir := t.TempDir()
	uid, gid := os.Geteuid(), os.Getegid()
	host := LinuxPathHost{}

	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	if got := host.CanWrite(dir, "", uid, gid); got != AccessDenied {
		t.Fatalf("a 0500 directory = %v, want denied", got)
	}
	if err := os.Chmod(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := host.CanWrite(dir, "", uid, gid); got != AccessWritable {
		t.Fatalf("a 0700 directory = %v, want writable", got)
	}
}

// The id change lives on its own thread: another goroutine, pinned to a thread of
// its own, reads the same ids before and after the check.
func TestCanWriteLeavesOtherThreadsAlone(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("changing to another user is root's alone")
	}
	dir := t.TempDir()
	if err := os.Chmod(dir, 0o777); err != nil {
		t.Fatal(err)
	}
	before := make(chan int, 1)
	after := make(chan int, 1)
	release := make(chan struct{})
	go func() {
		runtime.LockOSThread()
		before <- os.Geteuid()
		<-release
		after <- os.Geteuid()
	}()
	pinned := <-before
	if got := (LinuxPathHost{}).CanWrite(dir, "", 4242, 4343); got != AccessWritable {
		t.Fatalf("CanWrite = %v, want writable", got)
	}
	close(release)
	if got := <-after; got != pinned {
		t.Fatalf("another thread's uid changed from %d to %d", pinned, got)
	}
}

// Another owner's directory is writable through its group, and through an ACL that
// names the box's user: the owner alone never decides.
func TestCanWriteThroughAGroupOrAnACL(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("becoming another user is root's alone")
	}
	const uid, gid = 4242, 4343
	host := LinuxPathHost{}
	group := t.TempDir()
	if err := os.Chown(group, 0, gid); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(group, 0o770); err != nil {
		t.Fatal(err)
	}
	if got := host.CanWrite(group, "", uid, gid); got != AccessWritable {
		t.Fatalf("a directory its group writes = %v, want writable", got)
	}
	acl := t.TempDir()
	if err := os.Chmod(acl, 0o700); err != nil {
		t.Fatal(err)
	}
	if got := host.CanWrite(acl, "", uid, gid); got != AccessDenied {
		t.Fatalf("root's own directory = %v, want denied", got)
	}
	// The kernel's ACL form: version 2, then tag, permission and id per entry.
	const none = 0xffffffff
	value := binary.LittleEndian.AppendUint32(nil, 2)
	for _, e := range []struct {
		tag, perm uint16
		id        uint32
	}{{0x01, 7, none}, {0x02, 7, uid}, {0x04, 0, none}, {0x10, 7, none}, {0x20, 0, none}} {
		value = binary.LittleEndian.AppendUint16(value, e.tag)
		value = binary.LittleEndian.AppendUint16(value, e.perm)
		value = binary.LittleEndian.AppendUint32(value, e.id)
	}
	if err := unix.Setxattr(acl, "system.posix_acl_access", value, 0); err != nil {
		t.Skipf("this filesystem takes no ACL: %v", err)
	}
	if got := host.CanWrite(acl, "", uid, gid); got != AccessWritable {
		t.Fatalf("a directory an ACL opens = %v, want writable", got)
	}
}

// A link at downloads/ or media/ is never followed, a missing name asks the root, and a
// file there is unknown.
func TestCanWriteNeverFollowsALink(t *testing.T) {
	root, elsewhere := t.TempDir(), t.TempDir()
	if err := os.Symlink(elsewhere, filepath.Join(root, "downloads")); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "media"), nil, 0o600); err != nil {
		t.Fatal(err)
	}
	host, uid, gid := LinuxPathHost{}, os.Geteuid(), os.Getegid()
	for name, want := range map[string]Access{"downloads": AccessUnknown, "media": AccessUnknown, "gone": AccessWritable} {
		if got := host.CanWrite(root, name, uid, gid); got != want {
			t.Errorf("%s = %v, want %v", name, got, want)
		}
	}
}
