package setup

// mounts.go is `--mount`: a host directory root grants beside the data root, served at
// /data/<name> in every app. It writes the grant, refuses a name or path the pod cannot
// carry, and makes the directory under the data root a nested mount hides.

import (
	"errors"
	"fmt"
	"io/fs"
	"path/filepath"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/seedbox"
)

// mountKind is the report's first column for a mount, whose name follows it.
const mountKind = "mount "

// mountTarget is one granted mount after --mount and the grant are settled.
type mountTarget struct {
	name string
	path string
	// change says the grant's path for this mount is new or different.
	change bool
	// repath says an existing mount is asked for another directory: old is the one the
	// grant holds, and a volume never changes its path in place.
	repath bool
	old    string
	// remove says the grant no longer names it, so the grant loses the key.
	remove bool
	// dropAll says this removal is the last mount, so the whole branch goes.
	dropAll bool
}

// decideMounts settles --mount against the grant: with no flag every mount stays, and
// a flag adds or changes one, or (with an empty directory) drops it. Every name, path
// and overlap is checked before anything is written.
func (d *Decision) decideMounts(opts Options, grantNow map[string]any, dataPath, configPath string, uid, gid int, installed bool) (all, edits []mountTarget, err error) {
	current, err := grantMounts(grantNow)
	if err != nil {
		return nil, nil, err
	}
	final := make(map[string]string, len(current))
	for name, path := range current {
		final[name] = path
	}
	var targets []mountTarget
	if opts.MountsSet {
		for _, name := range sortedMountNames(opts.Mounts) {
			path := strings.TrimSpace(opts.Mounts[name])
			was, had := final[name]
			switch {
			case path == "" && had:
				delete(final, name)
				targets = append(targets, mountTarget{name: name, path: was, remove: true})
			case path == "":
			default:
				final[name] = path
				targets = append(targets, mountTarget{name: name, path: path, change: !had || was != path, repath: had && was != path, old: was})
			}
		}
	}
	changed := make(map[string]bool, len(targets))
	for _, t := range targets {
		changed[t.name] = t.change
	}
	for _, name := range sortedMountNames(final) {
		all = append(all, mountTarget{name: name, path: final[name], change: changed[name]})
	}
	// The deletions run before the writes, so the removal that takes the last mount
	// the grant holds must take the branch: an empty mapping cannot be left behind.
	left := len(current)
	for i := range targets {
		if !targets[i].remove {
			continue
		}
		left--
		if left == 0 {
			targets[i].dropAll = true
		}
	}
	edits = targets
	if installed {
		for _, t := range targets {
			if t.repath {
				return nil, nil, fmt.Errorf("--mount %s: this box's volume already backs %s, and a volume's path never changes in place: drop it with --mount %s= and grant %s on the next run",
					t.name, t.old, t.name, t.path)
			}
		}
	}
	if len(final) == 0 {
		return all, edits, nil
	}

	seen := make(map[string]string, len(final))
	for _, name := range sortedMountNames(final) {
		path := final[name]
		if err := seedbox.ValidMountName(name); err != nil {
			return nil, nil, fmt.Errorf("--mount %s: %w", name, err)
		}
		if err := validHostPath(path); err != nil {
			return nil, nil, fmt.Errorf("--mount %s %q: %w", name, path, err)
		}
		clean := filepath.Clean(path)
		if other, ok := seen[clean]; ok {
			return nil, nil, fmt.Errorf("--mount %s and --mount %s are both %s: one host directory is one mount", other, name, clean)
		}
		seen[clean] = name
		for _, root := range []struct{ name, path string }{{"--data-path", dataPath}, {"--config-path", configPath}} {
			if under(clean, filepath.Clean(root.path)) || under(filepath.Clean(root.path), clean) {
				return nil, nil, fmt.Errorf("--mount %s %s overlaps %s %s: a mount is served inside the data tree, so grant a directory outside it", name, clean, root.name, root.path)
			}
		}
	}

	if opts.PathsInNode {
		return all, edits, nil
	}
	for _, name := range sortedMountNames(final) {
		path := filepath.Clean(final[name])
		info, err := d.Host.Lstat(path)
		switch {
		case errors.Is(err, fs.ErrNotExist):
			return nil, nil, fmt.Errorf("--mount %s %s does not exist: create it (or mount its disk), then run configure again", name, path)
		case err != nil:
			return nil, nil, fmt.Errorf("read %s: %w", path, err)
		}
		if info.Symlink || !info.IsDir {
			return nil, nil, fmt.Errorf("--mount %s %s is not a plain directory: box serves a directory, never a link", name, path)
		}
		if access := d.Host.CanWrite(path, "", uid, gid); access != AccessWritable && access != AccessUnknown {
			d.report().Warn(fmt.Sprintf("%s is %s for this box's user (%d:%d), so the apps cannot write there: give it to them before you add files", path, access, uid, gid))
		}
		// A nested mount hides whatever is already at its mount point, so a directory
		// with files in it is refused rather than silently covered.
		point := filepath.Join(dataPath, name)
		pointInfo, err := d.Host.Lstat(point)
		switch {
		case errors.Is(err, fs.ErrNotExist):
		case err != nil:
			return nil, nil, fmt.Errorf("read %s: %w", point, err)
		case pointInfo.Symlink || !pointInfo.IsDir:
			return nil, nil, fmt.Errorf("%s is not a plain directory, and the mount at /data/%s lands on it: move it away, then run configure again", point, name)
		default:
			entries, _, err := d.Host.ReadDir(point, 1)
			if err != nil {
				return nil, nil, fmt.Errorf("read %s: %w", point, err)
			}
			if len(entries) > 0 {
				return nil, nil, fmt.Errorf("%s already holds files, and the mount at /data/%s would hide them: move them out, then run configure again", point, name)
			}
		}
	}
	return all, edits, nil
}

// grantMounts reads the grant's mounts as name -> path, refusing a shape box could not
// install later.
func grantMounts(grant map[string]any) (map[string]string, error) {
	out := map[string]string{}
	raw, ok := lookupPath(grant, "storage.mounts")
	if !ok || raw == nil {
		return out, nil
	}
	table, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("storage.mounts is not a mapping of names to host directories")
	}
	for name, entry := range table {
		m, ok := entry.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("storage.mounts.%s is not a host directory", name)
		}
		path, ok := m["path"].(string)
		if !ok || strings.TrimSpace(path) == "" {
			return nil, fmt.Errorf("storage.mounts.%s.path is missing: box needs the host directory this mount serves", name)
		}
		out[name] = path
	}
	return out, nil
}

// sortedMountNames sorts a mount map's names, so a run asks and writes in one order.
func sortedMountNames(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for name := range m {
		out = append(out, name)
	}
	sort.Strings(out)
	return out
}

// mountAnswers are the grant edits --mount asked for: the paths it set, then the mounts
// it dropped. The last removal removes the whole storage.mounts branch, which an empty
// mapping cannot be left as.
func mountAnswers(targets []mountTarget) []answer {
	var out []answer
	for _, t := range targets {
		if t.remove {
			continue
		}
		out = append(out, answer{key: "storage.mounts." + t.name + ".path", value: t.path})
	}
	for _, t := range targets {
		if !t.remove {
			continue
		}
		key := "storage.mounts." + t.name
		if t.dropAll {
			key = "storage.mounts"
		}
		out = append(out, answer{key: key, remove: true})
	}
	return out
}

// ensureMountpoints makes the directory under the data root each mount lands on: the
// runtime would create it as root, and the nested mount then hides a directory the apps
// cannot own. It creates missing ones and gives wrong-owned ones to the box's ids.
func (d *Decision) ensureMountpoints(dataPath string, targets []mountTarget, uid, gid int) (created, given []string, err error) {
	var paths []string
	for _, t := range targets {
		if t.remove {
			continue
		}
		paths = append(paths, filepath.Join(dataPath, t.name))
	}
	if len(paths) == 0 {
		return nil, nil, nil
	}
	return d.ownSettings(dataPath, paths, uid, gid)
}

// warnMountFilesystems says once, per mount, that an import into it is a copy: the
// hardlink the Arrs rely on needs one filesystem, and it is worth saying before the files
// are there. Only a box with both a download client and a media server can hit it.
func (d *Decision) warnMountFilesystems(targets []mountTarget, data Mount, apps []string, dataPath string) {
	if !(hasAny(apps, downloadClients) && hasAny(apps, mediaServers)) {
		return
	}
	if data.Point == "" {
		return
	}
	mounts, err := d.Host.MountInfo()
	if err != nil {
		return
	}
	for _, t := range targets {
		if t.remove {
			continue
		}
		m, ok := mountFor(mounts, filepath.Clean(t.path))
		if !ok || (m.Major == data.Major && m.Minor == data.Minor) {
			continue
		}
		d.report().Warn(fmt.Sprintf("downloads cannot hardlink into /data/%s: it is on another filesystem than %s", t.name, dataPath))
	}
}

// The apps the hardlink warning is about: what downloads, and what reads the files.
var (
	downloadClients = []string{"qbittorrent", "sabnzbd"}
	mediaServers    = []string{"plex", "jellyfin"}
)

func hasAny(list, wants []string) bool {
	for _, want := range wants {
		if contains(list, want) {
			return true
		}
	}
	return false
}
