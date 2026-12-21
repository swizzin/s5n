package apply

// home.go is the one data move that is not a contract rename: an app whose folders
// are directories in its home (Syncthing's official image keeps them beside its
// config) has them renamed into the data root, because a folder is the operator's
// data and a copy would be a second one. The source's home is a tree another user
// owns, so both sides are named through opened handles and the rename is one
// renameat between them.

import (
	"errors"
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/safefs"
	"golang.org/x/sys/unix"
)

// dataPrefix is where the chart mounts the data claim: a rule that lands a folder
// under it is the host rename apply makes.
const dataPrefix = "/data/"

// homeRename is one folder a run moves out of an app's home into the data root.
type homeRename struct {
	// Instance is the plan's name for the app whose home the folder is in.
	Instance string
	// Name is the folder's directory name: one path element, never a path.
	Name string
	// Home is the source home's host directory.
	Home string
	// InBox is where the plan says the folder lands inside the release
	// (/data/sync/<name>), and Rel is the same path under the data root.
	InBox, Rel string
	// Key is the record this rename is kept under in State.Renamed, which cannot
	// collide with a contract rename's.
	Key string
}

// homeRenames is every folder the plan moves out of an app's home: a path rule
// from a directory directly under App.Home onto the data root. A hand-written plan
// without a home has none, and moves nothing.
func homeRenames(p *plan.Plan) []homeRename {
	if p == nil || len(p.Data) == 0 {
		return nil
	}
	var out []homeRename
	for _, name := range planApps(p) {
		app := p.Apps[name]
		if app.Home == "" || app.HomeHost == "" {
			continue
		}
		home := path.Clean(app.Home)
		for _, rule := range app.Paths {
			from := path.Clean(rule.From)
			if path.Dir(from) != home || from == home {
				continue
			}
			rel, ok := strings.CutPrefix(path.Clean(rule.To), dataPrefix)
			if !ok || rel == "" {
				continue
			}
			if homeMoveCovers(p, from) {
				continue
			}
			folder := path.Base(from)
			if !plainName(folder) {
				continue
			}
			out = append(out, homeRename{
				Instance: name,
				Name:     folder,
				Home:     filepath.Clean(app.HomeHost),
				InBox:    path.Clean(rule.To),
				Rel:      rel,
				Key:      rel,
			})
		}
	}
	return out
}

// homeMoveCovers reports whether an explicit homeMoves entry already moves
// from or an ancestor of it, so the Syncthing-style folder derivation skips it.
func homeMoveCovers(p *plan.Plan, from string) bool {
	from = path.Clean(from)
	for _, m := range p.HomeMoves {
		mf := path.Clean(m.From)
		if from == mf || strings.HasPrefix(from, mf+"/") {
			return true
		}
	}
	return false
}

// plainName reports whether name is one directory name, never a path.
func plainName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

// differentFilesystem reports whether two stats are on two filesystems, which
// rename(2) refuses with EXDEV. It is a seam because a test's trees are one
// filesystem, and the refusal is the way out an operator has to read.
var differentFilesystem = func(from, to fs.FileInfo) bool {
	a, ok := from.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	b, ok := to.Sys().(*syscall.Stat_t)
	if !ok {
		return false
	}
	return a.Dev != b.Dev
}

// preflightHome checks every folder a run renames, before it renames any: the
// source is a directory on this host, the target is absent or empty, and both are
// on one filesystem. A rename is the only move a folder may make, so a plan that
// cannot do one is refused here with the command that does it by hand.
func preflightHome(p *plan.Plan, env Env, st *State, data *safefs.Anchor) []string {
	if data == nil || env.Rehearsal {
		// A rehearsal renames nothing, so it has nothing to check.
		return nil
	}
	renames := homeRenames(p)
	if len(renames) == 0 {
		return nil
	}
	var items []string
	opened := map[string]*safefs.Anchor{}
	failed := map[string]bool{}
	defer func() {
		for _, home := range opened {
			home.Close()
		}
	}()
	for _, r := range renames {
		if has(st.Renamed, r.Key) {
			continue
		}
		home, seen := opened[r.Home]
		if !seen && !failed[r.Home] {
			anchor, err := safefs.OpenAnchor(r.Home)
			if err != nil {
				failed[r.Home] = true
				items = append(items, fmt.Sprintf("data: %s is not a directory migrate can rename in: %v", r.Home, err))
			} else {
				opened[r.Home] = anchor
				home = anchor
			}
		}
		if home == nil {
			continue
		}
		if item := homeProblem(data, home, r); item != "" {
			items = append(items, item)
		}
	}
	return items
}

// homeProblem is the one reason a folder cannot be renamed, or "" when it can.
func homeProblem(data, home *safefs.Anchor, r homeRename) string {
	from, to := home.Path(r.Name), data.Path(r.Rel)
	notDir := fmt.Sprintf("data: %s is not a directory: the plan says %s's folder %s becomes %s", from, r.Instance, r.Name, to)
	info, err := home.Root().Lstat(r.Name)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if rootExists(data.Root(), r.Rel) {
			// The operator moved it with the command the refusal printed: the
			// target is where the plan says the folder goes.
			return ""
		}
		return notDir
	case err != nil:
		return notDir
	case info.Mode()&fs.ModeSymlink != 0:
		return fmt.Sprintf("data: %s is a symbolic link, and the run renames the directory itself: replace it with the directory it names before this run", from)
	case !info.IsDir():
		return notDir
	}
	if rootExists(data.Root(), r.Rel) {
		// Only a target holding a file is the operator's data; an empty box-made
		// directory is removed by the rename.
		if empty, err := rootEmptyTree(data.Root(), r.Rel); err != nil || !empty {
			return fmt.Sprintf("data: %s already exists and is not empty, and %s has to become %s: move its contents into %s by hand first", to, from, to, from)
		}
	}
	if parent := targetParent(data, r.Rel); parent != nil && differentFilesystem(info, parent) {
		return fmt.Sprintf("data: %s and %s are on different filesystems, and a folder moves only by a rename: move it by hand first\n  $ %s\n  $ %s", from, to, mkdirLine(path.Dir(to)), mvLine(from, to))
	}
	return ""
}

// targetParent is the directory the rename lands in, for the filesystem question:
// the target's own directory when it is there, and the data root otherwise.
func targetParent(data *safefs.Anchor, rel string) fs.FileInfo {
	for _, dir := range []string{path.Dir(rel), "."} {
		if info, err := data.Root().Stat(dir); err == nil {
			return info
		}
	}
	return nil
}

// renameHome is the folder half of step 6 for a plan without homeMoves: every
// folder the plan moves out of a home is renamed into the data root, after the
// source is stopped. A rename is the only move a folder may make, so the two
// trees are named through the handles they were opened on and the rename is one
// renameat between them.
func (m *migration) renameHome() error {
	if len(m.p.Data) == 0 || m.env.Rehearsal {
		return nil
	}
	renames := homeRenames(m.p)
	if len(renames) == 0 {
		return nil
	}
	data, err := safefs.OpenOwned(m.env.DataRoot, m.env.PUID)
	if err != nil {
		return err
	}
	defer data.Close()
	opened := map[string]*safefs.Anchor{}
	defer func() {
		for _, home := range opened {
			home.Close()
		}
	}()
	for _, r := range renames {
		if has(m.st.Renamed, r.Key) {
			continue
		}
		home, seen := opened[r.Home]
		if !seen {
			anchor, err := safefs.OpenAnchor(r.Home)
			if err != nil {
				return fmt.Errorf("open the source's home: %w", err)
			}
			opened[r.Home] = anchor
			home = anchor
		}
		if err := m.renameOneHome(data, home, r); err != nil {
			return err
		}
	}
	return nil
}

// renameOneHome moves one folder out of the home and records it, so the next run
// skips exactly the folders this one finished.
func (m *migration) renameOneHome(data, home *safefs.Anchor, r homeRename) error {
	from, to := home.Path(r.Name), data.Path(r.Rel)
	if !rootExists(home.Root(), r.Name) && rootExists(data.Root(), r.Rel) {
		// A re-run of a run that renamed but did not record it: the target is
		// what this step leaves behind, so it is done.
		return m.recordRenamed(r.Key)
	}
	info, err := home.Root().Lstat(r.Name)
	if err != nil {
		return fmt.Errorf("rename %s to %s: %w\n  $ %s", from, to, err, mvLine(from, to))
	}
	if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return fmt.Errorf("%s is not a directory, and a folder moves only by a rename: replace it with the directory it names before this run", from)
	}
	if err := ensureDataDir(data, path.Dir(r.Rel), m.env.PUID, m.env.PGID); err != nil {
		return err
	}
	if rootExists(data.Root(), r.Rel) {
		if err := removeEmptyTarget(data, r.Rel); err != nil {
			return err
		}
	}
	if err := renameBetween(home, r.Name, data, r.Rel); err != nil {
		return fmt.Errorf("rename %s to %s: %w\n  $ %s", from, to, err, mvLine(from, to))
	}
	if err := m.recordRenamed(r.Key); err != nil {
		return err
	}
	m.res.Renamed = append(m.res.Renamed, from+" to "+to)
	if note := ownerNoteOf(data, r.Rel, m.env.PUID, m.env.PGID); note != "" {
		m.res.Notes = append(m.res.Notes, note)
	}
	return nil
}

// ensureDataDir makes the directory a rename lands in, when the box's own release
// has not made it yet, and gives it to the seedbox's user: a directory root made
// would leave an app unable to write its folder.
func ensureDataDir(data *safefs.Anchor, dir string, uid, gid int) error {
	if dir == "." || dir == "" || rootExists(data.Root(), dir) {
		return nil
	}
	if err := data.Root().MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("create %s: %w", data.Path(dir), data.Err(dir, err))
	}
	if err := data.Root().Chown(dir, uid, gid); err != nil {
		return fmt.Errorf("hand %s to the seedbox's user %d:%d: %w", data.Path(dir), uid, gid, data.Err(dir, err))
	}
	return nil
}

// renameBetween renames one directory from one opened tree into another: one
// renameat on the two directory handles, so a tree another user can write is never
// named by a path a second time.
func renameBetween(from *safefs.Anchor, name string, to *safefs.Anchor, rel string) error {
	src, err := from.Root().Open(".")
	if err != nil {
		return from.Err(".", err)
	}
	defer src.Close()
	dst, err := to.Root().Open(path.Dir(rel))
	if err != nil {
		return to.Err(path.Dir(rel), err)
	}
	defer dst.Close()
	return unix.Renameat(int(src.Fd()), name, int(dst.Fd()), path.Base(rel))
}

// ownerNoteOf is what a moved folder says when its owner is not the box's: a tree
// of 145 GiB is not chowned, so the operator decides.
func ownerNoteOf(data *safefs.Anchor, rel string, uid, gid int) string {
	info, err := data.Root().Lstat(rel)
	if err != nil {
		return ""
	}
	st, ok := info.Sys().(*syscall.Stat_t)
	if !ok {
		return ""
	}
	return ownerNote(int(st.Uid), int(st.Gid), uid, gid, data.Path(rel))
}

// ownerNote is the sentence ownerNoteOf reads, and "" when the folder is already
// the box's.
func ownerNote(uid, gid, puid, pgid int, at string) string {
	if uid == puid && gid == pgid {
		return ""
	}
	return fmt.Sprintf("%s stays owned by %d:%d, and this box's apps run as %d:%d", at, uid, gid, puid, pgid)
}

// mkdirLine is the command that makes the directory a rename lands in, which the
// run would have made before the rename: the operator's mv needs it.
func mkdirLine(dir string) string {
	return "mkdir -p " + shellQuote(dir)
}

// mvLine is the command that moves one folder by hand, which is the way out of
// every refusal a rename cannot answer.
func mvLine(from, to string) string {
	return "mv " + shellQuote(from) + " " + shellQuote(to)
}

// shellQuote is one path as a shell reads it whole, spaces and all.
func shellQuote(s string) string {
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
