package discover

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/seedbox"
)

// canonicalPath resolves the links in the part of p that exists, leaving a
// missing tail as written: two mounts that spell one directory through a link
// are one directory when their roots are compared.
func canonicalPath(p string) string {
	if p == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(p); err == nil {
		return resolved
	}
	var tail []string
	cur := p
	for {
		resolved, err := filepath.EvalSymlinks(cur)
		if err == nil {
			for i := len(tail) - 1; i >= 0; i-- {
				resolved = filepath.Join(resolved, tail[i])
			}
			return resolved
		}
		parent := filepath.Dir(cur)
		if parent == cur {
			return p
		}
		tail = append(tail, filepath.Base(cur))
		cur = parent
	}
}

// existingDirRoot walks root up to the nearest existing directory. A data root
// is a directory box mounts; a stored path that names a file, or one the app
// would have created, therefore resolves to the directory that holds it.
func existingDirRoot(root string) string {
	for {
		info, err := os.Stat(root)
		if err == nil {
			if info.IsDir() {
				return root
			}
		} else if !errors.Is(err, fs.ErrNotExist) {
			return root
		}
		parent := path.Dir(root)
		if parent == root {
			return root
		}
		root = parent
	}
}

// device returns the filesystem id of a host path. The real one is st_dev; a
// test hands its own through Options.Device. A stored path may not exist yet (a
// watch folder or a category the app would create), so a missing path takes its
// nearest existing ancestor's filesystem rather than becoming one of its own.
func (d *discovery) device(p string) (uint64, error) {
	if d.opt.Device != nil {
		return d.opt.Device(p)
	}
	for {
		var st syscall.Stat_t
		err := syscall.Stat(p, &st)
		if err == nil {
			return uint64(st.Dev), nil
		}
		if !errors.Is(err, fs.ErrNotExist) {
			return 0, err
		}
		parent := path.Dir(p)
		if parent == p {
			return 0, err
		}
		p = parent
	}
}

// expandData settles the plan's data roots from every path the apps stored. The
// primary root's filesystem widens to hold every stored path on it, and every
// other filesystem gets its own root as an extra mount.
func (d *discovery) expandData(ctx context.Context, primary *plan.Data, placed []placed) ([]plan.Data, error) {
	primary.Root = canonicalPath(primary.Root)
	if problem := plan.RootProblem(primary.Root); problem != "" {
		return nil, fmt.Errorf("data root: %s", problem)
	}
	if problem := homeguard.Problem(primary.Root); problem != "" {
		return nil, fmt.Errorf("data root: %s %s", primary.Root, problem)
	}
	stored, err := d.storedPaths(ctx, placed)
	if err != nil {
		return nil, err
	}
	if len(stored) == 0 {
		return []plan.Data{*primary}, nil
	}
	rootDev, err := d.device(primary.Root)
	if err != nil {
		return nil, fmt.Errorf("read the filesystem of %s: %w", primary.Root, err)
	}
	groups, err := d.groupStoredPaths(stored)
	if err != nil {
		return nil, err
	}
	primaryStored := groups[rootDev]
	delete(groups, rootDev)
	if err := widenPrimary(primary, primaryStored); err != nil {
		return nil, err
	}
	if primary.Why != "" {
		d.note("%s", primary.Why)
	}
	entries := []plan.Data{*primary}
	extra, err := d.extraRoots(groups)
	if err != nil {
		return nil, err
	}
	taken := map[string]bool{}
	for _, g := range extra {
		name := deriveMountName(g.root, taken)
		taken[name] = true
		entries = append(entries, plan.Data{Root: g.root, Mount: name})
		apps := sortedKeysOf(g.apps)
		d.note("%s is another filesystem, served at /data/%s (%s stored paths there); hardlinks do not cross filesystems, so the Arrs copy on import there",
			g.root, name, strings.Join(apps, ", "))
	}
	if err := checkRootsApart(entries); err != nil {
		return nil, err
	}
	return entries, nil
}

// checkRootsApart refuses roots that overlap: one filesystem mounted inside
// another data root cannot be a second root side by side at /data.
func checkRootsApart(entries []plan.Data) error {
	for i := range entries {
		for j := range entries {
			if i == j {
				continue
			}
			a, b := entries[i].Root, entries[j].Root
			if a == b {
				return fmt.Errorf("data root: %s is both %s and %s; move one tree beside the other with mv (a rename on one filesystem is instant and keeps hardlinks), then run discover again", a, entries[i].Mount, entries[j].Mount)
			}
			if strings.HasPrefix(a, b+"/") {
				return fmt.Errorf("data root: %s is inside %s on another filesystem; move one tree beside the other with mv (a rename on one filesystem is instant and keeps hardlinks), then run discover again", a, b)
			}
		}
	}
	return nil
}

// groupStoredPaths groups every stored host path by filesystem.
func (d *discovery) groupStoredPaths(stored []storedPath) (map[uint64][]storedPath, error) {
	groups := map[uint64][]storedPath{}
	for _, s := range stored {
		dev, err := d.device(s.host)
		if err != nil {
			return nil, fmt.Errorf("read the filesystem of %s (%s stored it): %w", s.host, s.app, err)
		}
		groups[dev] = append(groups[dev], s)
	}
	return groups, nil
}

// widenPrimary widens the primary root to hold the stored paths on its
// filesystem, and recomputes its relative downloads and media paths.
func widenPrimary(primary *plan.Data, paths []storedPath) error {
	if len(paths) == 0 {
		return nil
	}
	all := []string{primary.Root}
	for _, s := range paths {
		all = append(all, s.host)
	}
	wider := commonDir(all)
	if wider == primary.Root {
		return nil
	}
	if problem := plan.RootProblem(wider); problem != "" {
		return fmt.Errorf("data root: %s", problem)
	}
	if problem := homeguard.Problem(wider); problem != "" {
		return fmt.Errorf("data root: %s %s", wider, problem)
	}
	oldRoot := primary.Root
	oldDownloads := relativeUnder(oldRoot, primary.Downloads)
	oldMedia := relativeUnder(oldRoot, primary.Media)
	primary.Root = wider
	if rel, ok := trimDir(oldDownloads, wider); ok && rel != "" {
		primary.Downloads = rel
	}
	if rel, ok := trimDir(oldMedia, wider); ok && rel != "" {
		primary.Media = rel
	}
	cause := storedCause(paths, oldRoot)
	primary.Why = fmt.Sprintf("the data root is %s, not %s, because %s stored %s", wider, oldRoot, cause.app, cause.container)
	return nil
}

// relativeUnder is a data directory's host path under root, empty when absent.
func relativeUnder(root, rel string) string {
	if rel == "" {
		return ""
	}
	return path.Join(root, rel)
}

// rootGroup is one extra filesystem's common root and the apps that stored
// paths on it.
type rootGroup struct {
	root string
	apps map[string]bool
}

// extraRoots settles each non-primary filesystem's deepest common directory.
func (d *discovery) extraRoots(groups map[uint64][]storedPath) ([]rootGroup, error) {
	byRoot := map[string]*rootGroup{}
	var order []string
	for _, list := range groups {
		paths := make([]string, len(list))
		for i, s := range list {
			paths[i] = s.host
		}
		root := commonDir(paths)
		if d.opt.RootDir != nil {
			root = d.opt.RootDir(root)
		} else {
			root = existingDirRoot(root)
		}
		if problem := plan.RootProblem(root); problem != "" {
			return nil, fmt.Errorf("data root: %s", problem)
		}
		if problem := homeguard.Problem(root); problem != "" {
			return nil, fmt.Errorf("data root: %s %s", root, problem)
		}
		g, ok := byRoot[root]
		if !ok {
			g = &rootGroup{root: root, apps: map[string]bool{}}
			byRoot[root] = g
			order = append(order, root)
		}
		for _, s := range list {
			g.apps[s.app] = true
		}
	}
	sort.Strings(order)
	out := make([]rootGroup, 0, len(order))
	for _, root := range order {
		out = append(out, *byRoot[root])
	}
	return out, nil
}

// storedCause is the stored path that made the root wider than its anchor: one
// outside the anchored root, earliest in app order.
func storedCause(paths []storedPath, anchored string) storedPath {
	for _, s := range paths {
		if _, ok := trimDir(s.host, anchored); !ok {
			return s
		}
	}
	if len(paths) > 0 {
		return paths[0]
	}
	return storedPath{}
}

// commonDir is the deepest directory every path is under, at segment boundaries.
func commonDir(paths []string) string {
	if len(paths) == 0 {
		return ""
	}
	var common []string
	first := true
	for _, p := range paths {
		clean := path.Clean(p)
		if !path.IsAbs(clean) {
			continue
		}
		var parts []string
		if clean != "/" {
			parts = strings.Split(strings.TrimPrefix(clean, "/"), "/")
		}
		if first {
			common, first = parts, false
			continue
		}
		n := 0
		for n < len(common) && n < len(parts) && common[n] == parts[n] {
			n++
		}
		common = common[:n]
	}
	if first {
		return ""
	}
	if len(common) == 0 {
		return "/"
	}
	return "/" + strings.Join(common, "/")
}

// deriveMountName turns a root's base name into a grant mount name: lowercase
// letters, digits and dashes under seedbox's rule, suffixed when taken.
func deriveMountName(root string, taken map[string]bool) string {
	raw := strings.ToLower(path.Base(root))
	var b strings.Builder
	lastDash := false
	for _, r := range raw {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-'
		if ok {
			if r == '-' && (b.Len() == 0 || lastDash) {
				continue
			}
			b.WriteRune(r)
			lastDash = r == '-'
			continue
		}
		if b.Len() > 0 && !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	name := strings.Trim(b.String(), "-")
	if name == "" {
		name = "data"
	}
	if len(name) > seedbox.MaxMountName {
		name = strings.Trim(name[:seedbox.MaxMountName], "-")
	}
	base := name
	for suffix := 1; ; suffix++ {
		candidate := base
		if suffix > 1 {
			tail := fmt.Sprintf("-%d", suffix)
			cut := base
			if len(cut)+len(tail) > seedbox.MaxMountName {
				cut = strings.Trim(cut[:seedbox.MaxMountName-len(tail)], "-")
			}
			candidate = cut + tail
		}
		if !taken[candidate] && seedbox.ValidMountName(candidate) == nil {
			return candidate
		}
	}
}
