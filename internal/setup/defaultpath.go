package setup

import (
	"errors"
	"fmt"
	"path/filepath"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/homeguard"
)

// HomeBase is the configured home directory for new accounts: HOME in
// /etc/default/useradd or DHOME in /etc/adduser.conf, with the file it came from.
type HomeBase struct {
	Path   string
	Source string
}

// DefaultLayout is the tree box offers for a seedbox's data and config paths:
// <root>/data and <root>/config, with the reason that filesystem was chosen.
type DefaultLayout struct {
	Root   string
	Reason string
}

// Data is the default data path under the chosen root.
func (l DefaultLayout) Data() string {
	if l.Root == "" {
		return ""
	}
	return filepath.Join(l.Root, "data")
}

// Config is the default config path under the chosen root.
func (l DefaultLayout) Config() string {
	if l.Root == "" {
		return ""
	}
	return filepath.Join(l.Root, "config")
}

// defaultLayout chooses where a seedbox's data and config live by default: on
// the filesystem holding the puid's own passwd home, or with no entry yet the
// configured HOME base under DefaultLogin, naming that absence in the reason.
func (d *Decision) defaultLayout(opts Options, grantNow map[string]any, reRun bool) (DefaultLayout, error) {
	puid := opts.PUID
	if !opts.PUIDSet && reRun {
		if v, ok := intAt(grantNow, "global.puid"); ok {
			puid = v
		}
	}
	users, err := d.Host.Users()
	if err != nil {
		return DefaultLayout{}, fmt.Errorf("read the passwd entries: %w", err)
	}
	mounts, err := d.Host.MountInfo()
	if err != nil {
		return DefaultLayout{}, fmt.Errorf("read the mount table: %w", err)
	}
	base, err := d.Host.HomeBase()
	if err != nil {
		return DefaultLayout{}, fmt.Errorf("read the HOME base: %w", err)
	}
	if !filepath.IsAbs(strings.TrimSpace(base.Path)) {
		base = HomeBase{Path: "/home"}
	}
	span := loginHomeSpan(d.Host, users, mounts)
	if entry, ok := entryForPUID(users, puid); ok {
		return d.accountLayout(entry, puid, span, users, mounts)
	}
	return d.newAccountLayout(opts, puid, base, span, users, mounts)
}

func entryForPUID(users []homeguard.User, puid int) (homeguard.User, bool) {
	if puid <= 0 {
		return homeguard.User{}, false
	}
	return userByUID(users, puid)
}

// accountLayout is the default for a uid with a passwd entry: the entry's name
// and home are the account's, and a home on /, with no usable home, or on an
// unsafe mount falls back to /srv.
func (d *Decision) accountLayout(entry homeguard.User, puid int, span string, users []homeguard.User, mounts []Mount) (DefaultLayout, error) {
	name := entry.Name
	if err := validSeedboxName(name); err != nil {
		return DefaultLayout{}, fmt.Errorf("passwd account name %q for uid %d: %w", name, puid, err)
	}
	home := strings.TrimSpace(entry.Home)
	if home == "" {
		return d.rootFallback(name, span+name+" has no passwd home, so box uses /srv")
	}
	if !filepath.IsAbs(home) {
		return d.rootFallback(name, span+name+"'s passwd home "+home+" is not absolute, so box uses /srv")
	}
	mount, ok := homeFilesystem(d.Host, mounts, home)
	if !ok || mount == "/" {
		return d.rootFallback(name, span+name+"'s home is on /")
	}
	root, ok, why := d.defaultRootOnMount(mount, name, span, users)
	if !ok {
		return d.rootFallback(name, why)
	}
	reason := mount + " is its own filesystem and holds " + name + "'s home"
	if span != "" {
		reason = span + "using " + mount + " for " + name + "'s home"
	}
	return DefaultLayout{Root: root, Reason: reason}, nil
}

// newAccountLayout is the default for a uid with no passwd entry yet: the name
// is DefaultLogin, never the web login or invoking user, and the path follows
// the configured HOME base; the reason says the account does not exist yet.
func (d *Decision) newAccountLayout(opts Options, puid int, base HomeBase, span string, users []homeguard.User, mounts []Mount) (DefaultLayout, error) {
	name := strings.TrimSpace(opts.DefaultLogin)
	if name == "" {
		return DefaultLayout{}, fmt.Errorf("no passwd entry for uid %d and no default login name: pass --data-path and --config-path, or --puid for an account", puid)
	}
	if err := validSeedboxName(name); err != nil {
		return DefaultLayout{}, fmt.Errorf("default login %q: %w", name, err)
	}
	mount, ok := homeFilesystem(d.Host, mounts, base.Path)
	head := fmt.Sprintf("account for uid %d does not exist yet; ", puid)
	if !ok || mount == "/" {
		return d.rootFallback(name, head+span+"the HOME base "+base.Path+" is on /")
	}
	root, ok, why := d.defaultRootOnMount(mount, name, head+span, users)
	if !ok {
		return d.rootFallback(name, why)
	}
	reason := head + span + mount + " is its own filesystem and holds the HOME base " + base.Path
	if span != "" {
		reason = head + span + "using the HOME base " + base.Path + " on " + mount
	}
	return DefaultLayout{Root: root, Reason: reason}, nil
}

// defaultRootOnMount checks the mount and the per-user directory box would make
// on it, returning ok=false with the fallback reason when either is unsafe.
func (d *Decision) defaultRootOnMount(mount, name, span string, users []homeguard.User) (root string, ok bool, why string) {
	if passwdHomeOwner(d.Host, users, mount) != "" {
		return "", false, span + mount + " is a passwd home, so box uses /srv"
	}
	root = seedboxRoot(mount, name)
	if clause := d.Host.HomeProblem(root); clause != "" {
		return "", false, span + root + " " + clause + ", so box uses /srv"
	}
	return root, true, ""
}

// layoutPUID is the uid whose passwd entry names the default tree: the
// flag, the grant on a re-run, the owner of a data path already holding
// files, else the invoking user's id -- the same order owners resolves them,
// without asking a question. dataOwner's one-entry read keeps the two in step.
func (d *Decision) layoutPUID(opts Options, grantNow map[string]any, reRun bool, dataPath string) int {
	if opts.PUIDSet {
		return opts.PUID
	}
	if reRun {
		if v, ok := intAt(grantNow, "global.puid"); ok {
			return v
		}
	}
	if dataPath != "" && !opts.PathsInNode {
		p := strings.TrimSpace(dataPath)
		if resolved, err := d.Host.Resolve(p); err == nil {
			p = resolved
		}
		if uid, _, holds, err := d.dataOwner(p); err == nil && holds {
			return uid
		}
	}
	return opts.PUID
}

// defaultLayoutForPUID is defaultLayout for the resolved seedbox uid.
func (d *Decision) defaultLayoutForPUID(puid int, opts Options, grantNow map[string]any, reRun bool) (DefaultLayout, error) {
	o := opts
	o.PUID = puid
	o.PUIDSet = true
	return d.defaultLayout(o, grantNow, reRun)
}

// passwdHomeOwner names the passwd account whose home is dir itself; empty when
// dir only contains other accounts' homes, which is what a mount like /home does.
func passwdHomeOwner(host PathHost, users []homeguard.User, dir string) string {
	want := canonicalHomePath(host, dir)
	for _, u := range users {
		home := strings.TrimSpace(u.Home)
		if home == "" || !filepath.IsAbs(home) {
			continue
		}
		if canonicalHomePath(host, home) == want {
			return u.Name
		}
	}
	return ""
}

func canonicalHomePath(host PathHost, path string) string {
	path = filepath.Clean(path)
	if resolved, err := host.Resolve(path); err == nil && resolved != "" {
		return filepath.Clean(resolved)
	}
	return path
}

// loginHomeSpan names the mount points real login users' homes span when that is
// more than one, giving the trailing "; " the reason uses so the report says the
// chooser followed the puid user's own home; empty when homes share a filesystem.
func loginHomeSpan(host PathHost, users []homeguard.User, mounts []Mount) string {
	seen := map[string]bool{}
	for _, u := range users {
		if !u.IsLogin() || !filepath.IsAbs(strings.TrimSpace(u.Home)) {
			continue
		}
		if mount, ok := homeFilesystem(host, mounts, u.Home); ok {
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
	return "login homes span " + joinNames(points) + "; "
}

// homeFilesystem is the mount point of the filesystem holding path: its own
// mount point when it is a different superblock from /, else "/". Btrfs
// subvolumes share root's device and count as /; ZFS datasets each get their
// own superblock (openzfs zpl_super.c:311 at zfs-2.2.0 uses set_anon_super), so
// different datasets in one pool count as their own filesystem.
func homeFilesystem(host PathHost, mounts []Mount, path string) (string, bool) {
	if !filepath.IsAbs(path) {
		return "", false
	}
	if resolved, err := host.Resolve(path); err == nil && resolved != "" {
		path = resolved
	}
	m, ok := mountFor(mounts, path)
	if !ok {
		return "", false
	}
	root, rootOK := mountFor(mounts, "/")
	if m.Point == "/" || (rootOK && m.Major == root.Major && m.Minor == root.Minor) {
		return "/", true
	}
	return m.Point, true
}

func userByUID(users []homeguard.User, uid int) (homeguard.User, bool) {
	for _, u := range users {
		if u.UID == uid {
			return u, true
		}
	}
	return homeguard.User{}, false
}

func (d *Decision) rootFallback(name, reason string) (DefaultLayout, error) {
	root := seedboxRoot("/srv", name)
	if clause := d.Host.HomeProblem("/srv"); clause != "" {
		return DefaultLayout{}, fmt.Errorf("/srv %s; box cannot use %s for the default path: pass --data-path and --config-path", clause, root)
	}
	return DefaultLayout{Root: root, Reason: reason}, nil
}

func seedboxRoot(mount, name string) string {
	if mount == "" || mount == "/" {
		return filepath.Join("/srv", "s5n", name)
	}
	return filepath.Join(mount, "s5n", name)
}

func validSeedboxName(name string) error {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\x00") {
		return errors.New("not a directory name")
	}
	return nil
}

// ensureDefaultParent makes the per-user directory of the default tree root-owned
// with group gid (the seedbox owner's group) and mode 0750, when a root being
// created lands strictly inside that default tree. A root at the per-user
// directory itself is the chosen data or config root, owned by the seedbox.
func (d *Decision) ensureDefaultParent(roots []string, layout DefaultLayout, gid int) error {
	if layout.Root == "" {
		return nil
	}
	needed := false
	for _, p := range roots {
		if p != layout.Root && under(p, layout.Root) {
			needed = true
			break
		}
	}
	if !needed {
		return nil
	}
	if _, err := d.Host.MakeUserRoot(layout.Root, gid); err != nil {
		return err
	}
	return nil
}

// validPathBelowDefault refuses a data or config root that is the default
// per-user directory itself: that directory is root:<user> 0750 for the per-user
// tree, not the seedbox-owned root above data and config.
func (d *Decision) validPathBelowDefault(layout DefaultLayout) func(string) error {
	return func(path string) error {
		if err := validHostPath(path); err != nil {
			return err
		}
		return defaultUserDirProblem(path, layout)
	}
}

func defaultUserDirProblem(path string, layout DefaultLayout) error {
	if layout.Root == "" {
		return nil
	}
	root := filepath.Clean(layout.Root)
	if filepath.Clean(strings.TrimSpace(path)) != root {
		return nil
	}
	return fmt.Errorf("%s is the default per-user directory (root:<user> 0750), not a data or config root: use a directory inside it such as %s", root, filepath.Join(root, "data"))
}
