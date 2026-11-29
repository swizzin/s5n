// Package settingsdirs is where box decides where an app keeps its settings on the
// host, and makes the directory. `box configure` creates them all, and `box apply`
// creates the one an instance enabled by hand needs: a kubelet creating a missing
// subPath makes it root-owned, and the app then cannot save (docs/box.md, "apply
// and update").
package settingsdirs

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
)

// Host is the host as this package needs it: three calls over paths, so both of
// box's host seams (setup's probes and the plain os one) can be an implementation.
type Host interface {
	// Lstat reports a path without following a symlink.
	Lstat(path string) (Stat, error)
	// MkdirAll creates a directory and its parents.
	MkdirAll(path string, mode fs.FileMode) error
	// Lchown sets a path's owner without following a symlink.
	Lchown(path string, uid, gid int) error
}

// Stat is what Lstat reports: the two facts a settings directory must have.
type Stat struct {
	IsDir   bool
	Symlink bool
}

// LinuxHost is the real host.
type LinuxHost struct{}

func (LinuxHost) Lstat(path string) (Stat, error) {
	info, err := os.Lstat(path)
	if err != nil {
		return Stat{}, err
	}
	return Stat{IsDir: info.IsDir(), Symlink: info.Mode()&fs.ModeSymlink != 0}, nil
}

func (LinuxHost) MkdirAll(path string, mode fs.FileMode) error { return os.MkdirAll(path, mode) }

func (LinuxHost) Lchown(path string, uid, gid int) error { return os.Lchown(path, uid, gid) }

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

// Missing lists the directories in paths that are not there yet, in that order:
// what a plan shows before a person answers. A path that is a link or not a
// directory is refused by name, because neither is one box could own for an app.
func Missing(h Host, paths []string, uid, gid int) ([]string, error) {
	var out []string
	for _, p := range paths {
		st, err := h.Lstat(p)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			out = append(out, p)
		case err != nil:
			return out, fmt.Errorf("read %s: %w", p, err)
		default:
			if err := check(p, st, uid, gid); err != nil {
				return out, err
			}
		}
	}
	return out, nil
}

// Make creates every path with uid:gid and reports the ones it wrote. Every run
// re-owns its paths, as root, in a config path the box's owner can write: each one
// must be a directory of its own, never a link, or a settings directory replaced
// by a link to /etc would hand /etc to that owner. MkdirAll accepts a link to a
// directory, so the check is an Lstat after it, and the chown is an Lchown: a link
// swapped in after the check is owned itself, not followed. A link here never
// worked anyway -- the kubelet refuses a subPath that resolves outside its volume.
func Make(h Host, paths []string, uid, gid int) ([]string, error) {
	seen := map[string]bool{}
	var created []string
	for _, p := range paths {
		if p == "" || seen[p] {
			continue
		}
		seen[p] = true
		if err := h.MkdirAll(p, 0o775); err != nil {
			return created, fmt.Errorf("create %s: %w", p, err)
		}
		st, err := h.Lstat(p)
		if err != nil {
			return created, fmt.Errorf("check %s: %w", p, err)
		}
		if err := check(p, st, uid, gid); err != nil {
			return created, err
		}
		if err := h.Lchown(p, uid, gid); err != nil {
			return created, fmt.Errorf("give %s to %d:%d: %w", p, uid, gid, err)
		}
		created = append(created, p)
	}
	return created, nil
}

// check refuses a path that is not a plain directory, naming what to do about it.
// Both commands create these, so the sentence names no command.
func check(p string, st Stat, uid, gid int) error {
	switch {
	case st.Symlink:
		return fmt.Errorf("%s is a symlink: box gives this directory to %d:%d and does not follow a link to do it; replace the link with a plain directory (move what it points to there), then run this again", p, uid, gid)
	case !st.IsDir:
		return fmt.Errorf("%s is not a directory: an app keeps its settings there; move it aside, then run this again", p)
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
