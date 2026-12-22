package discover

// swizzin_data.go turns a swizzin source's stored paths into the plan's data
// roots and homeMoves: top-level data trees inside the single owner's home are
// renamed into the chosen data root, outside-home trees stay where they are as
// extra roots, and every stored path gets a path rule under the data contract.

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
)

// swizzinTop is one top-level data tree under the owner's home.
type swizzinTop struct {
	download bool
	media    bool
}

// findSwizzinData is findData for a swizzin source: the shared chooser already
// named the data root; stored paths decide the home moves and extra roots.
//
//nolint:gocognit // gathers stored paths, classifies top trees, checks moves and settles extra roots.
func (d *discovery) findSwizzinData(ctx context.Context) ([]plan.Data, error) {
	layout := d.inv.Layout
	home := path.Clean(layout.Home)
	dataRoot := path.Clean(layout.DataRoot)
	if layout.User == "" || home == "/" || home == "." || dataRoot == "/" || dataRoot == "." {
		return nil, fmt.Errorf("the swizzin layout names user %q, home %q and data root %q, which is not a single user's home tree", layout.User, layout.Home, layout.DataRoot)
	}
	placed, err := d.rootFolderPaths(ctx)
	if err != nil {
		return nil, err
	}
	stored, err := d.storedPaths(ctx, placed)
	if err != nil {
		return nil, err
	}

	tops := map[string]*swizzinTop{}
	var outside []storedPath
	d.swizzinInside = nil
	real := map[string]bool{home: true}
	for _, sp := range stored {
		host := path.Clean(sp.host)
		if err := swizzinOwnerCheck(sp, host, layout); err != nil {
			return nil, err
		}
		if _, ok := trimDir(host, dataRoot); ok {
			// Already under the chosen data root: no move or extra root needed,
			// but a rule still maps its stored path into the contract.
			d.swizzinInside = append(d.swizzinInside, host)
			continue
		}
		if host == home {
			return nil, fmt.Errorf("%s uses %s itself as a folder, and box can't move a whole home. Point %s at a folder inside it, then run discover again", sp.app, home, sp.app)
		}
		top, ok := topUnderHome(host, home)
		if !ok {
			outside = append(outside, sp)
			continue
		}
		if top, ok = d.belowSettings(top, host); !ok {
			return nil, fmt.Errorf("%s stored %s in a folder that also holds an app's settings. Move the downloads or media to a folder of its own, update %s, then run discover again", sp.app, sp.host, sp.app)
		}
		if strings.Contains(strings.TrimPrefix(top, home), "/.") {
			return nil, fmt.Errorf("%s stored %s under %s, a dotfile directory: a home move never moves dotfiles or credential directories, so move the data into a plain directory under the home and run discover again",
				sp.app, sp.host, top)
		}
		if link, target, err := d.linkOnTheWay(top, home, host, real); err != nil {
			return nil, err
		} else if link != "" {
			return nil, fmt.Errorf("%s uses %s, and %s is a link to %s. The link will break when your folders move. Point %s at the real one, or replace the link with it, then run discover again", sp.app, host, link, target, sp.app)
		}
		ti := tops[top]
		if ti == nil {
			ti = &swizzinTop{}
			tops[top] = ti
		}
		if isDownloadClientApp(d.catalogOf(sp.app)) {
			ti.download = true
		} else {
			ti.media = true
		}
	}

	var downloads, media []string
	for top, ti := range tops {
		switch {
		case ti.download && ti.media:
			return nil, fmt.Errorf("%s holds both download and library data, and a home move renames one directory and cannot split it: move one tree out of it and run discover again", top)
		case ti.download:
			downloads = append(downloads, top)
		case ti.media:
			media = append(media, top)
		}
	}
	sort.Strings(downloads)
	sort.Strings(media)

	var moves []plan.HomeMove
	takenLabels := map[string]bool{}
	downloadsRel, mediaRel := "", ""
	if len(downloads) > 0 {
		downloadsRel = plan.DownloadsDir
		for _, top := range downloads {
			target := path.Join(dataRoot, plan.DownloadsDir)
			if len(downloads) > 1 {
				target = path.Join(target, swizzinLabel(top, home, takenLabels))
			}
			moves = append(moves, plan.HomeMove{From: top, To: target})
		}
	}
	if len(media) > 0 {
		mediaRel = plan.MediaDir
		for _, top := range media {
			target := path.Join(dataRoot, plan.MediaDir)
			if len(media) > 1 {
				target = path.Join(target, swizzinLabel(top, home, takenLabels))
			} else if path.Base(top) == "music" && d.byApp(navidromeApp) != nil {
				target = path.Join(target, "music")
			}
			moves = append(moves, plan.HomeMove{From: top, To: target})
		}
	}
	sort.Slice(moves, func(i, j int) bool { return moves[i].From < moves[j].From })

	// Failsafes for each home move: same filesystem as the chosen data root,
	// target absent, source checked against the home guard's rule.
	for i := range moves {
		m := &moves[i]
		if err := d.checkSwizzinMove(*m, dataRoot, layout); err != nil {
			return nil, err
		}
		if _, err := d.swizzinLstat(m.From); errors.Is(err, fs.ErrNotExist) {
			m.Absent = true
			d.note("an app's settings name %s, which doesn't exist. The setting will change to %s and nothing will move", m.From, m.To)
		}
	}

	data := &plan.Data{Root: dataRoot, Downloads: downloadsRel, Media: mediaRel}
	if mediaRel != "" {
		data.Folders = d.mediaFolders(dataRoot, mediaRel, movedPlaces(d.existingPlaces(placed), moves))
	}
	entries := []plan.Data{*data}

	// Outside-home stored paths stay where they are and become extra roots.
	if len(outside) > 0 {
		extra, err := d.swizzinExtraRoots(outside, dataRoot, layout)
		if err != nil {
			return nil, err
		}
		entries = append(entries, extra...)
	}
	if err := checkRootsApart(entries); err != nil {
		return nil, err
	}
	d.homeMoves = moves
	return entries, nil
}

// swizzinOwnerCheck refuses a stored path under another login user's home (the
// box is multi-user) or under a non-login account's home (cross-owner).
func swizzinOwnerCheck(sp storedPath, host string, layout *SeedLayout) error {
	host = path.Clean(host)
	users := layout.Users
	owners := map[string]bool{layout.User: true}
	var crossUser, crossHome string
	for _, u := range users {
		name := strings.TrimSpace(u.Name)
		if name == "" || name == layout.User {
			continue
		}
		home := strings.TrimSpace(u.Home)
		if home == "" || !path.IsAbs(home) {
			continue
		}
		home = path.Clean(home)
		if host != home && !strings.HasPrefix(host, home+"/") {
			continue
		}
		if u.IsLogin() {
			owners[name] = true
			continue
		}
		if crossUser == "" || name < crossUser {
			crossUser, crossHome = name, home
		}
	}
	if len(owners) > 1 {
		names := make([]string, 0, len(owners))
		for name := range owners {
			names = append(names, name)
		}
		sort.Strings(names)
		return fmt.Errorf("this box has %d swizzin users: box migrates a single-user box today; multi-user migration comes with `box adduser` (users: %s)",
			len(names), strings.Join(names, ", "))
	}
	if crossUser != "" {
		return fmt.Errorf("%s stored %s under %s's home %s, not the single swizzin owner %s's: cross-owner paths are not migrated, so move it under %s or run discover on a single-user box",
			sp.app, sp.host, crossUser, crossHome, layout.User, layout.Home)
	}
	return nil
}

// catalogOf is the catalog app behind a box instance name.
func (d *discovery) catalogOf(instance string) string {
	for _, in := range d.instances {
		if in.name == instance {
			return in.app
		}
	}
	app, _ := instanceApp(instance)
	return app
}

// isDownloadClientApp reports whether app is one of the download clients.
func isDownloadClientApp(app string) bool {
	for _, c := range downloadClients {
		if c.app == app {
			return true
		}
	}
	return false
}

func (d *discovery) belowSettings(top, host string) (string, bool) {
	for d.holdsSettings(top) {
		rest, ok := strings.CutPrefix(host, top+"/")
		if !ok {
			return "", false
		}
		next, _, _ := strings.Cut(rest, "/")
		top = path.Join(top, next)
	}
	return top, true
}

func (d *discovery) holdsSettings(dir string) bool {
	for _, in := range d.instances {
		for _, e := range in.config.Entries {
			if e.From == dir || strings.HasPrefix(e.From, dir+"/") {
				return true
			}
		}
	}
	return false
}

// topUnderHome is the first directory of p below home, or false when p is the
// home itself or outside it.
func topUnderHome(p, home string) (string, bool) {
	p, home = path.Clean(p), path.Clean(home)
	rel, ok := strings.CutPrefix(p, home+"/")
	if !ok || rel == "" {
		return "", false
	}
	seg, _, _ := strings.Cut(rel, "/")
	if seg == "" || seg == "." || seg == ".." {
		return "", false
	}
	return path.Join(home, seg), true
}

// swizzinLabel turns a moved tree's base name into a safe target segment.
func swizzinLabel(top, home string, taken map[string]bool) string {
	label := safeLabel(path.Base(top))
	if parent := path.Dir(top); taken[label] && parent != home {
		label = safeLabel(path.Base(parent))
	}
	candidate := label
	for n := 2; taken[candidate]; n++ {
		candidate = fmt.Sprintf("%s-%d", label, n)
	}
	taken[candidate] = true
	return candidate
}

func safeLabel(name string) string {
	base := strings.ToLower(name)
	var b strings.Builder
	lastDash := false
	for _, r := range base {
		ok := (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '.' || r == '_'
		if ok {
			b.WriteRune(r)
			lastDash = false
			continue
		}
		if b.Len() > 0 && !lastDash {
			b.WriteByte('-')
			lastDash = true
		}
	}
	label := strings.Trim(b.String(), "-.")
	if label == "" || label == "." || label == ".." {
		label = "data"
	}
	return label
}

// checkSwizzinMove refuses a home move across filesystems, onto an existing
// target, from a symlink or non-directory, or into an unsafe target.
func (d *discovery) checkSwizzinMove(m plan.HomeMove, dataRoot string, layout *SeedLayout) error {
	root := d.inv.Host.Root
	if problem := swizzinHomeProblem(m.To, layout.Users, root); problem != "" {
		return fmt.Errorf("home move target %s %s", m.To, problem)
	}
	info, err := d.swizzinLstat(m.From)
	switch {
	case err == nil:
		if info.Mode()&os.ModeSymlink != 0 {
			return fmt.Errorf("home move source %s is a symlink, and box only moves real folders. Point the apps that use it at the folder it leads to, then run discover again", m.From)
		}
		if !info.IsDir() {
			return fmt.Errorf("home move source %s is not a directory: a home move renames one directory tree", m.From)
		}
	case errors.Is(err, fs.ErrNotExist):
		// A stored path the app would create (a watch folder or category) may
		// not exist yet; the plan marks its move absent.
	default:
		return fmt.Errorf("check home move source %s: %w", m.From, err)
	}
	fromDev, err := d.device(m.From)
	if err != nil {
		return fmt.Errorf("read the filesystem of %s for its home move: %w", m.From, err)
	}
	rootDev, err := d.device(dataRoot)
	if err != nil {
		return fmt.Errorf("read the filesystem of the data root %s: %w", dataRoot, err)
	}
	if fromDev != rootDev {
		return fmt.Errorf("%s cannot be renamed to %s: they are on different filesystems. If %s is a disk of its own, mount it outside the home and update the apps that use it. Then run discover again", m.From, m.To, m.From)
	}
	if _, err := d.swizzinLstat(m.To); err == nil {
		return fmt.Errorf("home move target %s already exists: a home move never overwrites, creates or merges into an existing path, so move it away (or rename it) and run discover again", m.To)
	} else if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("check home move target %s: %w", m.To, err)
	}
	return nil
}

// swizzinHomeProblem is the shared home guard's refusal for a logical path
// under the source root: passwd homes, marker directories and markers held in
// the directory itself, all read through the root seam rather than the host.
func swizzinHomeProblem(logical string, users []homeguard.User, root string) string {
	logical = path.Clean("/" + strings.TrimPrefix(logical, "/"))
	if logical == "/" {
		return "is the filesystem root"
	}
	var parts []string
	for _, marker := range []string{".ssh", ".kube", ".config/box"} {
		ms := "/" + marker
		if logical == ms || strings.HasPrefix(logical, ms+"/") || strings.Contains(logical, ms+"/") {
			parts = append(parts, "is the "+marker+" directory")
		}
	}
	var same, above []string
	for _, u := range users {
		home := strings.TrimSpace(u.Home)
		if home == "" || !path.IsAbs(home) {
			continue
		}
		home = path.Clean(home)
		switch {
		case home == logical:
			same = append(same, u.Name)
		case strings.HasPrefix(home, logical+"/"):
			above = append(above, fmt.Sprintf("%s (%s)", u.Name, home))
		}
	}
	if len(same) > 0 {
		sort.Strings(same)
		parts = append(parts, "is the login home of "+strings.Join(same, ", "))
	}
	if len(above) > 0 {
		sort.Strings(above)
		parts = append(parts, "contains the login homes of "+strings.Join(above, ", "))
	}
	var held []string
	for _, marker := range []string{".ssh", ".kube", ".config/box"} {
		_, err := swizzinLstatAt(root, path.Join(logical, marker))
		switch {
		case err == nil:
			held = append(held, marker)
		case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
		default:
			return fmt.Sprintf("cannot be checked for %s: %v", marker, err)
		}
	}
	if len(held) > 0 {
		sort.Strings(held)
		parts = append(parts, "holds "+strings.Join(held, ", "))
	}
	if len(parts) == 0 {
		return ""
	}
	return strings.Join(parts, " and ")
}

// swizzinLstat stats a logical source path under the source host root.
func (d *discovery) swizzinLstat(logical string) (fs.FileInfo, error) {
	return swizzinLstatAt(d.inv.Host.Root, logical)
}

// swizzinLstatAt stats a logical path under root through an os.Root handle, so
// a link cannot escape the fixture or host root.
func swizzinLstatAt(root, logical string) (fs.FileInfo, error) {
	if root == "" {
		root = "/"
	}
	root = filepath.Clean(root)
	if resolved, err := filepath.EvalSymlinks(root); err == nil {
		root = resolved
	}
	logical = path.Clean(logical)
	if !path.IsAbs(logical) {
		return nil, fmt.Errorf("%q is not an absolute host path", logical)
	}
	rel := strings.TrimPrefix(logical, "/")
	if rel == "" {
		rel = "."
	}
	handle, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer handle.Close()
	return handle.Lstat(filepath.FromSlash(rel))
}

func (d *discovery) linkOnTheWay(top, home, host string, real map[string]bool) (string, string, error) {
	rel, _ := trimDir(host, home)
	for at := home; ; {
		if !real[at] {
			info, err := d.swizzinLstat(at)
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				return "", "", nil
			}
			if err != nil {
				return "", "", fmt.Errorf("check %s: %w", at, err)
			}
			if info.Mode()&os.ModeSymlink != 0 {
				target, err := os.Readlink(HostPath(HostConfig{Root: d.inv.Host.Root}, at))
				if err != nil {
					return "", "", fmt.Errorf("read the link %s: %w", at, err)
				}
				inside, ok := trimDir(path.Join(path.Dir(at), target), top)
				if path.IsAbs(target) || !ok || inside == "" || at == top {
					return at, target, nil
				}
			}
			real[at] = true
		}
		if rel == "" {
			return "", "", nil
		}
		var next string
		next, rel, _ = strings.Cut(rel, "/")
		at = path.Join(at, next)
	}
}

func (d *discovery) existingPlaces(list []placed) []placed {
	out := make([]placed, 0, len(list))
	for _, p := range list {
		if _, err := d.swizzinLstat(p.host); !errors.Is(err, fs.ErrNotExist) {
			out = append(out, p)
		}
	}
	return out
}

// movedPlaces maps each library root folder through its home move, so the
// media folder logic sees the tree at its target path.
func movedPlaces(list []placed, moves []plan.HomeMove) []placed {
	out := make([]placed, 0, len(list))
	for _, p := range list {
		host := path.Clean(p.host)
		for _, m := range moves {
			if rest, ok := trimDir(host, m.From); ok {
				p.host = path.Join(m.To, rest)
				break
			}
		}
		out = append(out, p)
	}
	return out
}

// swizzinExtraRoots groups outside-home stored paths by filesystem and returns
// one extra plan.Data per common directory.
func (d *discovery) swizzinExtraRoots(outside []storedPath, dataRoot string, layout *SeedLayout) ([]plan.Data, error) {
	byDev := map[uint64][]storedPath{}
	for _, sp := range outside {
		host := path.Clean(sp.host)
		if _, ok := trimDir(host, dataRoot); ok {
			continue
		}
		dev, err := d.device(host)
		if err != nil {
			return nil, fmt.Errorf("read the filesystem of %s (%s stored it): %w", host, sp.app, err)
		}
		byDev[dev] = append(byDev[dev], sp)
	}
	devs := make([]uint64, 0, len(byDev))
	for dev := range byDev {
		devs = append(devs, dev)
	}
	sort.Slice(devs, func(i, j int) bool { return devs[i] < devs[j] })
	taken := map[string]bool{}
	seenRoot := map[string]bool{}
	var entries []plan.Data
	root := d.inv.Host.Root
	for _, dev := range devs {
		list := byDev[dev]
		paths := make([]string, len(list))
		apps := map[string]bool{}
		for i, s := range list {
			paths[i] = path.Clean(s.host)
			apps[s.app] = true
		}
		rootDir := commonDir(paths)
		if d.opt.RootDir != nil {
			rootDir = d.opt.RootDir(rootDir)
		} else {
			rootDir = existingDirRoot(rootDir)
		}
		if seenRoot[rootDir] {
			continue
		}
		seenRoot[rootDir] = true
		if problem := plan.RootProblem(rootDir); problem != "" {
			for _, sp := range list {
				if _, err := d.swizzinLstat(sp.host); errors.Is(err, fs.ErrNotExist) {
					return nil, fmt.Errorf("%s uses %s, which doesn't exist. Mount it, or remove it from %s, then run discover again", sp.app, sp.host, sp.app)
				}
			}
			return nil, fmt.Errorf("data root: %s", problem)
		}
		if problem := swizzinHomeProblem(rootDir, layout.Users, root); problem != "" {
			return nil, fmt.Errorf("data root: %s %s", rootDir, problem)
		}
		name := deriveMountName(rootDir, taken)
		taken[name] = true
		entries = append(entries, plan.Data{Root: rootDir, Mount: name})
		d.note("%s is outside the swizzin user's home, served at /data/%s (%s stored paths there)", rootDir, name, strings.Join(sortedKeysOf(apps), ", "))
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].Root < entries[j].Root })
	return entries, nil
}

// swizzinMoveRuleTo maps a home move's target into the container contract,
// applying category folder renames only when the target lies under the media
// directory.
func swizzinMoveRuleTo(target, root string, data *plan.Data) string {
	base := imageDataRoot + strings.TrimPrefix(target, root)
	if data == nil || data.Media == "" {
		return base
	}
	mediaTarget := path.Join(root, data.Media)
	rel, ok := trimDir(target, mediaTarget)
	if !ok || rel == "" {
		return base
	}
	for _, f := range data.Folders {
		if rel == f.From {
			return path.Join(imageDataRoot, data.Media, f.To)
		}
		if tail, ok := strings.CutPrefix(rel, f.From+"/"); ok {
			return path.Join(imageDataRoot, data.Media, f.To, tail)
		}
	}
	return base
}

// swizzinRules is the per-app path table for a swizzin source: the home moves,
// category folder renames inside media, stored paths under the chosen data
// root, and outside-home extra roots.
//
//nolint:gocognit // one pass over moves, media folder renames and extra roots.
func (d *discovery) swizzinRules(data []plan.Data) []plan.PathRule {
	primary := (*plan.Data)(nil)
	for i := range data {
		if data[i].Mount == "" {
			primary = &data[i]
			break
		}
	}
	var out []plan.PathRule
	if primary != nil && primary.Root != "" {
		root := path.Clean(primary.Root)
		for _, m := range d.homeMoves {
			if !strings.HasPrefix(m.To, root+"/") {
				continue
			}
			out = append(out, plan.PathRule{From: m.From, To: swizzinMoveRuleTo(m.To, root, primary)})
		}
		if primary.Media != "" {
			mediaTarget := path.Join(root, primary.Media)
			for _, m := range d.homeMoves {
				if m.To != mediaTarget && !strings.HasPrefix(m.To, mediaTarget+"/") {
					continue
				}
				for _, f := range primary.Folders {
					folderTarget := path.Join(mediaTarget, f.From)
					rest, ok := trimDir(folderTarget, m.To)
					if !ok {
						continue
					}
					from := path.Join(m.From, rest)
					if from == m.From {
						// The move's own rule already lands on the renamed folder.
						continue
					}
					out = append(out, plan.PathRule{From: from, To: path.Join(imageDataRoot, plan.MediaDir, f.To)})
				}
			}
		}
		for _, host := range d.swizzinInside {
			host = path.Clean(host)
			rel, ok := trimDir(host, root)
			if !ok {
				continue
			}
			to := imageDataRoot
			if rel != "" {
				to = contractPath(rel, primary)
			}
			out = append(out, plan.PathRule{From: host, To: to})
		}
	}
	for _, dta := range data {
		if dta.Mount != "" {
			out = append(out, plan.PathRule{From: dta.Root, To: "/data/" + dta.Mount})
		}
	}
	return out
}
