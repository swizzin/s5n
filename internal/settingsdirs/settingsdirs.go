// Package settingsdirs is where box decides where an app keeps its settings on the
// host, and makes the directory. `box configure` and `box apply` both plan with Read
// and write with Own: configure creates them all, apply the one an instance enabled
// by hand needs. A directory already there with another owner is refused rather than
// chowned, naming the path and its owner.
package settingsdirs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/safefs"
)

// Reader is the host as the plan needs it: one call over a path.
type Reader interface {
	// Lstat reports a path without following a symlink.
	Lstat(path string) (Stat, error)
}

// Host is the host as this package needs it: the read over a path and the write on
// one, so both of box's host seams (setup's probes and the plain os one) can be an
// implementation.
type Host interface {
	Reader
	// Own does a plan inside root, every name resolved from a handle on it.
	Own(root string, plan Plan, uid, gid int) (created []string, err error)
}

// Stat is what Lstat reports: what a settings directory must be, and who owns it.
type Stat struct {
	IsDir   bool
	Symlink bool
	UID     int
	GID     int
}

// LinuxHost is the real host.
type LinuxHost struct{}

func (LinuxHost) Lstat(path string) (Stat, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Stat{}, err
	}
	return statOf(info), nil
}

// Own is the settings directories' write half on a real host.
func (LinuxHost) Own(root string, plan Plan, uid, gid int) (created []string, err error) {
	return Own(root, plan, uid, gid)
}

// statOf is what this package keeps of a file: the shape and the owner.
func statOf(info os.FileInfo) Stat {
	out := Stat{IsDir: info.IsDir(), Symlink: info.Mode()&fs.ModeSymlink != 0}
	if st, ok := info.Sys().(*syscall.Stat_t); ok {
		out.UID = int(st.Uid)
		out.GID = int(st.Gid)
	}
	return out
}

// Plan is what a run does to the settings directories: create the ones that are not
// there.
type Plan struct {
	Missing []string
}

// Work reports whether the plan is anything a run does: an empty one is no write.
func (p Plan) Work() bool { return len(p.Missing) > 0 }

// SettingsDirs is the per-instance list under the config path, named as the chart
// names the workload. The instances come from the grant's values, so this agrees
// with the chart without box knowing which apps are Arrs; configure creates them
// and update copies them.
func SettingsDirs(configPath string, apps []string, values map[string]any) []string {
	var out []string
	for _, name := range apps {
		entry, _ := lookupPath(values, "apps."+name)
		cfg, _ := entry.(map[string]any)
		instances, hasInstances := cfg["instances"].([]any)
		if !hasInstances {
			out = append(out, filepath.Join(configPath, name))
			continue
		}
		for _, raw := range instances {
			inst, _ := raw.(map[string]any)
			enabled, _ := inst["enabled"].(bool)
			if !enabled {
				continue
			}
			suffix, _ := inst["suffix"].(string)
			dir := name
			if suffix != "" {
				dir = name + "-" + suffix
			}
			out = append(out, filepath.Join(configPath, dir))
		}
	}
	return out
}

// Read reads every path and reports, in that order, the ones that are not there: what
// a plan shows before a person answers. A path that is a link, not a directory, or
// owned by another uid:gid is refused by name, because box neither follows a link nor
// chowns an existing directory it did not make.
func Read(h Reader, paths []string, uid, gid int) (Plan, error) {
	var plan Plan
	for _, p := range paths {
		st, err := h.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			plan.Missing = append(plan.Missing, p)
		case err != nil:
			return plan, fmt.Errorf("read %s: %w", p, err)
		default:
			if err := check(p, st); err != nil {
				return plan, err
			}
			if err := checkOwner(p, st, uid, gid); err != nil {
				return plan, err
			}
		}
	}
	return plan, nil
}

// Own does a plan on a real host: it creates the missing directories. Every name is
// resolved from an anchor on root, which the box's owner can write, so a link planted
// at a name -- or above root -- cannot move the change anywhere else, and only the
// directory itself is written, never what it holds. It makes no decision of its own:
// what is missing is Read's, and an existing directory with another owner is refused.
func Own(root string, plan Plan, uid, gid int) (created []string, err error) {
	if !plan.Work() {
		return nil, nil
	}
	anchor, err := safefs.OpenOwned(root, uid)
	if err != nil {
		return nil, err
	}
	defer anchor.Close()
	for _, p := range plan.Missing {
		made, err := place(anchor, root, p, uid, gid)
		if err != nil {
			return created, err
		}
		if made {
			created = append(created, p)
		}
	}
	return created, nil
}

// place makes one settings directory exist with the box's owner, reporting whether it
// made it. Missing, it creates the directory; already there with the box's owner it
// leaves it alone, and another owner is refused. A name read as a link, as anything
// but a directory, or as a directory that is not the one opened afterwards, is refused.
func place(anchor *safefs.Anchor, root, path string, uid, gid int) (made bool, err error) {
	name, err := inside(root, path)
	if err != nil {
		return false, err
	}
	before, err := anchor.Root().Lstat(name)
	if errors.Is(err, fs.ErrNotExist) {
		tree, err := safefs.Make(anchor, name, 0o775)
		if err != nil {
			return false, fmt.Errorf("create %s: %w", path, err)
		}
		err = tree.Chown(uid, gid)
		if cerr := tree.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return false, fmt.Errorf("give %s to %d:%d: %w", path, uid, gid, err)
		}
		return true, nil
	}
	if err != nil {
		return false, anchor.Err(name, err)
	}
	st := statOf(before)
	if err := check(path, st); err != nil {
		return false, err
	}
	if err := checkOwner(path, st, uid, gid); err != nil {
		return false, err
	}
	tree, err := safefs.Open(anchor, name)
	if err != nil {
		return false, err
	}
	defer tree.Close()
	at, err := tree.Root().Stat(".")
	if err != nil {
		return false, err
	}
	if !os.SameFile(before, at) {
		return false, fmt.Errorf("%s was replaced while box read it, so box leaves it alone", path)
	}
	return false, nil
}

// inside is the name of path under root, refused when path is not one: a plan built
// from another root names nothing box may write.
func inside(root, path string) (string, error) {
	rel, err := filepath.Rel(root, path)
	if err != nil {
		return "", fmt.Errorf("%s is not inside %s: %w", path, root, err)
	}
	name := filepath.ToSlash(rel)
	if !fs.ValidPath(name) || name == "." {
		return "", fmt.Errorf("%s is not a directory inside %s", path, root)
	}
	return name, nil
}

// MakeRoot makes a missing root with uid:gid and reports whether it made one: the nearest
// directory that is there is opened once, each level below it is made inside that handle,
// and only the root itself is given to uid:gid. One already there keeps its owner.
func MakeRoot(path string, uid, gid int) (made bool, err error) {
	if !filepath.IsAbs(path) {
		return false, fmt.Errorf("%s is not an absolute path, and box makes a root only where the box's files name it in full", path)
	}
	path = filepath.Clean(path)
	anchorAt, err := nearestDir(path)
	if err != nil {
		return false, err
	}
	if anchorAt == path {
		info, err := os.Lstat(path)
		if err != nil {
			return false, fmt.Errorf("read %s: %w", path, err)
		}
		return false, check(path, statOf(info))
	}
	anchor, err := safefs.OpenOwned(anchorAt, uid)
	if err != nil {
		return false, fmt.Errorf("box creates %s inside it: %w", path, err)
	}
	defer anchor.Close()
	names, err := namesUnder(anchorAt, path)
	if err != nil {
		return false, err
	}
	for i := range names {
		// The levels above the root stay root's and nobody else's to write.
		mode := fs.FileMode(0o755)
		if i == len(names)-1 {
			mode = 0o775
		}
		tree, err := safefs.Make(anchor, strings.Join(names[:i+1], "/"), mode)
		if err != nil {
			return false, fmt.Errorf("create %s: %w", path, err)
		}
		if i == len(names)-1 {
			err = tree.Chown(uid, gid)
			if cerr := tree.Close(); err == nil {
				err = cerr
			}
			if err != nil {
				return false, fmt.Errorf("give %s to %d:%d: %w", path, uid, gid, err)
			}
			continue
		}
		if err := tree.Close(); err != nil {
			return false, fmt.Errorf("create %s: %w", path, err)
		}
	}
	return true, nil
}

// nearestDir walks up to the first name that is there: the directory a missing root is
// made under, and the filesystem it lands on.
func nearestDir(path string) (string, error) {
	for at := path; ; {
		_, err := os.Lstat(at)
		switch {
		case err == nil:
			return at, nil
		case !errors.Is(err, fs.ErrNotExist):
			return "", fmt.Errorf("read %s: %w", at, err)
		}
		parent := filepath.Dir(at)
		if parent == at {
			return "", fmt.Errorf("%s has no directory above it that exists", path)
		}
		at = parent
	}
}

// namesUnder is every level a missing path needs, one name per call, each made in turn
// from the anchor.
func namesUnder(anchorAt, path string) ([]string, error) {
	rel, err := filepath.Rel(anchorAt, path)
	if err != nil {
		return nil, fmt.Errorf("%s is not under %s: %w", path, anchorAt, err)
	}
	names := strings.Split(filepath.ToSlash(rel), "/")
	for _, name := range names {
		if !fs.ValidPath(name) || name == "." {
			return nil, fmt.Errorf("%s is not a name inside %s", name, anchorAt)
		}
	}
	return names, nil
}

// check refuses a path that is not a plain directory, naming what to do about it.
// Both commands create these, so the sentence names no command.
func check(p string, st Stat) error {
	switch {
	case st.Symlink:
		return fmt.Errorf("%s is a symlink: an app's settings directory must be a plain directory, and box never follows a link to one; replace the link with a plain directory (move what it points to there), then run this again", p)
	case !st.IsDir:
		return fmt.Errorf("%s is not a directory: an app keeps its settings there; move it aside, then run this again", p)
	}
	return nil
}

// checkOwner refuses a settings directory owned by anyone other than the box's ids.
// Box creates a missing one for them and never changes an existing directory's owner.
func checkOwner(p string, st Stat, uid, gid int) error {
	if st.UID != uid || st.GID != gid {
		return fmt.Errorf("%s is owned by %d:%d, want %d:%d: box creates missing settings directories and never chowns an existing one; chown it yourself, then run this again", p, st.UID, st.GID, uid, gid)
	}
	return nil
}

// lookupPath reads a dotted values path, treating a miss as nil.
func lookupPath(values map[string]any, path string) (any, bool) {
	var cur any = values
	for _, key := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[key]; !ok {
			return nil, false
		}
	}
	return cur, true
}
