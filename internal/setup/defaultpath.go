package setup

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/seedpath"
)

// HomeBase is the configured home directory for new accounts: HOME in
// /etc/default/useradd or DHOME in /etc/adduser.conf, with the file it came from.
type HomeBase struct {
	Path   string
	Source string
}

// DefaultLayout is the tree box offers for a seedbox's data and config paths:
// <root>/data and <root>/config, with the reason that filesystem was chosen.
type DefaultLayout = seedpath.Layout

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
	if err := seedpath.ValidName(name); err != nil {
		return DefaultLayout{}, fmt.Errorf("passwd account name %q for uid %d: %w", name, puid, err)
	}
	home := strings.TrimSpace(entry.Home)
	if home == "" {
		return d.rootFallback(users, name, span+name+" has no passwd home, so box uses /srv")
	}
	if !filepath.IsAbs(home) {
		return d.rootFallback(users, name, span+name+"'s passwd home "+home+" is not absolute, so box uses /srv")
	}
	mount, ok := seedpath.HomeFilesystem(d.Host, mounts, home)
	if !ok || mount == "/" {
		return d.rootFallback(users, name, span+name+"'s home is on /")
	}
	root, ok, why := d.defaultRootOnMount(mount, name, span, users)
	if !ok {
		return d.rootFallback(users, name, why)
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
	if err := seedpath.ValidName(name); err != nil {
		return DefaultLayout{}, fmt.Errorf("default login %q: %w", name, err)
	}
	mount, ok := seedpath.HomeFilesystem(d.Host, mounts, base.Path)
	head := fmt.Sprintf("account for uid %d does not exist yet; ", puid)
	if !ok || mount == "/" {
		return d.rootFallback(users, name, head+span+"the HOME base "+base.Path+" is on /")
	}
	root, ok, why := d.defaultRootOnMount(mount, name, head+span, users)
	if !ok {
		return d.rootFallback(users, name, why)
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
	return seedpath.RootOnMount(d.Host, users, mount, name, span)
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

// canonicalHomePath and the helpers below are setup's names for the shared
// seedpath selection, kept so setup tests read the same calls.
func canonicalHomePath(host PathHost, path string) string {
	return seedpath.CanonicalHomePath(host, path)
}

func loginHomeSpan(host PathHost, users []homeguard.User, mounts []Mount) string {
	return seedpath.LoginHomeSpan(host, users, mounts)
}

func seedboxRoot(mount, name string) string {
	return seedpath.SeedboxRoot(mount, name)
}

func userByUID(users []homeguard.User, uid int) (homeguard.User, bool) {
	for _, u := range users {
		if u.UID == uid {
			return u, true
		}
	}
	return homeguard.User{}, false
}

func (d *Decision) rootFallback(users []homeguard.User, name, reason string) (DefaultLayout, error) {
	root := seedboxRoot("/srv", name)
	if err := seedpath.SrvProblem(d.Host, users, root); err != nil {
		return DefaultLayout{}, fmt.Errorf("%w. Pass --data-path and --config-path", err)
	}
	return DefaultLayout{Root: root, Reason: reason}, nil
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
