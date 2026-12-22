// Package seedpath chooses where a seedbox's data and config roots live:
// <mount>/s5n/<user> on the filesystem holding the user's passwd home, or
// /srv/s5n/<user> when the home is on / or its mount is unsafe. It is shared by
// configure's default paths and migrate's swizzin reader, which both choose the
// same tree for the user's home.
package seedpath

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/swizzin/s5n/internal/homeguard"
)

// Host is the host filesystem's read side for path selection.
type Host interface {
	// Resolve is the path a name really has: links in the part that exists are
	// followed, and a missing tail is re-appended.
	Resolve(path string) (string, error)
	// HomeProblem refuses a directory that is a passwd home or holds account
	// markers, empty when it is safe.
	HomeProblem(dir string) string
}

// Resolver is the link-resolution half of Host.
type Resolver interface {
	Resolve(path string) (string, error)
}

// Mount is one entry of /proc/self/mountinfo, reduced to what path selection
// and the path report need.
type Mount struct {
	Major, Minor int
	Point        string
	FSType       string
	Source       string
}

// MajorMinor is the device in the one column a path row has for it.
func (m Mount) MajorMinor() string {
	if m.Point == "" {
		return "-"
	}
	return fmt.Sprintf("%d:%d", m.Major, m.Minor)
}

// Layout is the tree offered for a seedbox's data and config paths: <root>/data
// and <root>/config, with the reason that filesystem was chosen.
type Layout struct {
	Root   string
	Reason string
}

// Data is the default data path under the chosen root.
func (l Layout) Data() string {
	if l.Root == "" {
		return ""
	}
	return filepath.Join(l.Root, "data")
}

// Config is the default config path under the chosen root.
func (l Layout) Config() string {
	if l.Root == "" {
		return ""
	}
	return filepath.Join(l.Root, "config")
}

// CanonicalHomePath resolves the links in a home path and falls back to the
// clean path when it does not exist.
func CanonicalHomePath(host Resolver, path string) string {
	path = filepath.Clean(path)
	if host != nil {
		if resolved, err := host.Resolve(path); err == nil && resolved != "" {
			return filepath.Clean(resolved)
		}
	}
	return path
}

// PasswdHomeOwner names the passwd account whose home is dir itself; empty when
// dir only contains other accounts' homes, which is what a mount like /home does.
func PasswdHomeOwner(host Resolver, users []homeguard.User, dir string) string {
	want := CanonicalHomePath(host, dir)
	for _, u := range users {
		home := strings.TrimSpace(u.Home)
		if home == "" || !filepath.IsAbs(home) {
			continue
		}
		if CanonicalHomePath(host, home) == want {
			return u.Name
		}
	}
	return ""
}

// LoginHomeSpan names the mount points real login users' homes span when that is
// more than one, giving the trailing "; " the reason uses so the report says the
// chooser followed the puid user's own home; empty when homes share a filesystem.
func LoginHomeSpan(host Resolver, users []homeguard.User, mounts []Mount) string {
	seen := map[string]bool{}
	for _, u := range users {
		if !u.IsLogin() || !filepath.IsAbs(strings.TrimSpace(u.Home)) {
			continue
		}
		if mount, ok := HomeFilesystem(host, mounts, u.Home); ok {
			seen[mount] = true
		}
	}
	if len(seen) < 2 {
		return ""
	}
	points := make([]string, 0, len(seen))
	for point := range seen {
		points = append(points, point)
	}
	sort.Strings(points)
	return "login homes span " + joinAnd(points) + "; "
}

// HomeFilesystem is the mount point of the filesystem holding path: its own
// mount point when it is a different superblock from /, else "/". Btrfs
// subvolumes share root's device and count as /; ZFS datasets each get their
// own superblock (openzfs zpl_super.c:311 at zfs-2.2.0 uses set_anon_super), so
// different datasets in one pool count as their own filesystem.
func HomeFilesystem(host Resolver, mounts []Mount, path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	if host != nil {
		if resolved, err := host.Resolve(path); err == nil && resolved != "" {
			path = resolved
		}
	}
	m, ok := MountFor(mounts, path)
	if !ok {
		return "", false
	}
	root, rootOK := MountFor(mounts, "/")
	if m.Point == "/" || (rootOK && m.Major == root.Major && m.Minor == root.Minor) {
		return "/", true
	}
	return m.Point, true
}

// MountFor picks the longest mount point that is a prefix of path, by element.
func MountFor(mounts []Mount, path string) (Mount, bool) {
	best := Mount{}
	found := false
	for _, m := range mounts {
		if m.Point == "" {
			continue
		}
		if !Under(path, m.Point) {
			continue
		}
		if !found || len(m.Point) > len(best.Point) {
			best, found = m, true
		}
	}
	return best, found
}

// Under reports whether path is the mount point itself or below it.
func Under(path, point string) bool {
	if point == string(filepath.Separator) {
		return strings.HasPrefix(path, string(filepath.Separator))
	}
	if path == point {
		return true
	}
	return strings.HasPrefix(path, strings.TrimSuffix(point, "/")+"/")
}

// SeedboxRoot is the per-user tree root under mount: /srv/s5n/<name> for /.
func SeedboxRoot(mount, name string) string {
	if mount == "" || mount == "/" {
		return filepath.Join("/srv", "s5n", name)
	}
	return filepath.Join(mount, "s5n", name)
}

// RootOnMount checks the mount and the per-user directory box would make on it,
// returning ok=false with the fallback reason when either is unsafe.
func RootOnMount(host Host, users []homeguard.User, mount, name, span string) (root string, ok bool, why string) {
	if PasswdHomeOwner(host, users, mount) != "" {
		return "", false, span + mount + " is a passwd home, so box uses /srv"
	}
	root = SeedboxRoot(mount, name)
	if clause := host.HomeProblem(root); clause != "" {
		return "", false, span + root + " " + clause + ", so box uses /srv"
	}
	return root, true, ""
}

func SrvProblem(host Host, users []homeguard.User, root string) error {
	if owner := PasswdHomeOwner(host, users, "/srv"); owner != "" {
		return fmt.Errorf("/srv is the home of %s, so box can't put the seedbox in %s", owner, root)
	}
	if clause := host.HomeProblem(root); clause != "" {
		return fmt.Errorf("%s %s", root, clause)
	}
	return nil
}

// Choice is a selected layout or the fallback reason when /srv was chosen.
type Choice struct {
	Layout
	// Fallback is true when the home's mount was unsafe and /srv was chosen.
	Fallback bool
}

// ChooseHome selects the seedbox root for a passwd account's home: the home's
// own filesystem's <mount>/s5n/<name>, else /srv/s5n/<name>, refusing when /srv
// itself is a passwd home.
func ChooseHome(host Host, users []homeguard.User, mounts []Mount, name, home string) (Choice, error) {
	if err := ValidName(name); err != nil {
		return Choice{}, fmt.Errorf("account name %q: %w", name, err)
	}
	fallback := func(reason string) (Choice, error) {
		root := SeedboxRoot("/srv", name)
		if err := SrvProblem(host, users, root); err != nil {
			return Choice{}, err
		}
		return Choice{Layout: Layout{Root: root, Reason: reason}, Fallback: true}, nil
	}
	home = strings.TrimSpace(home)
	if home == "" {
		return fallback(name + " has no passwd home, so box uses /srv")
	}
	if !filepath.IsAbs(home) {
		return fallback(name + "'s passwd home " + home + " is not absolute, so box uses /srv")
	}
	mount, ok := HomeFilesystem(host, mounts, home)
	if !ok || mount == "/" {
		return fallback(name + "'s home is on /")
	}
	root, ok, why := RootOnMount(host, users, mount, name, "")
	if !ok {
		return fallback(why)
	}
	return Choice{Layout: Layout{Root: root, Reason: mount + " is its own filesystem and holds " + name + "'s home"}}, nil
}

// joinAnd joins two names with "and" and three or more with commas and "and".
func joinAnd(names []string) string {
	switch len(names) {
	case 0:
		return ""
	case 1:
		return names[0]
	case 2:
		return names[0] + " and " + names[1]
	}
	return strings.Join(names[:len(names)-1], ", ") + " and " + names[len(names)-1]
}

// ValidName refuses a name that is not one directory name.
func ValidName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return errors.New("not a directory name")
	}
	return nil
}

// ParseMountInfo reads /proc/self/mountinfo:
//
//	36 35 98:0 /mnt1 /mnt2 rw,noatime master:1 - ext3 /dev/root rw,errors=continue
//
// Only the device, mount point, filesystem type and source are kept. Everything
// before the "-" separator is fixed, and the type and source follow it, so the
// optional fields need no parsing.
func ParseMountInfo(r io.Reader) ([]Mount, error) {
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
