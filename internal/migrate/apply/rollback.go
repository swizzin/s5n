package apply

// rollback.go is `box migrate apply --rollback <snapshot>`: the way back from a
// journaled migration before the new box has written anything. It removes only
// the ~/data link the journal recorded, reverses every done rename in reverse
// journal order through the same handles and checks, removes only the empty
// directories the migration made, and stops with a refusal when new-box data
// exists instead of renaming under running apps.

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/say"
)

// RollbackResult is what one rollback did, for the command to print and a test
// to assert.
type RollbackResult struct {
	Renamed     []string
	RemovedLink string
	RemovedDirs []string
	// RemovedConfigs are the apps whose copied settings came out of the config root.
	RemovedConfigs []string
	Restart        []string
}

// Rollback reverses a migration's journaled renames. It refuses while any new
// app has been switched on or the seedbox records values written, because new
// data may exist that a rename back would misplace; it is idempotent and
// resumable from a half-finished rollback's journal phases.
//
//nolint:gocognit // rollback refuses, removes the link, reverses entries and cleans up in one legible order.
func Rollback(ctx context.Context, p *plan.Plan, planBytes []byte, env Env) (RollbackResult, error) {
	var res RollbackResult
	if p == nil {
		return res, errors.New("no plan: rollback needs the snapshot's plan to find its journal")
	}
	if err := ctx.Err(); err != nil {
		return res, err
	}
	id := PlanID(planBytes)
	digest := PlanDigest(planBytes)

	// Refuse before touching anything when the new box may hold new data.
	if env.ConfigRoot == "" {
		return res, errors.New("rollback needs the seedbox's config root to find the migration journal")
	}
	configRoot, err := openRoot(env.ConfigRoot, env)
	if err != nil {
		return res, fmt.Errorf("read the seedbox's migration record: %w", err)
	}
	defer configRoot.Close()
	st, err := loadState(configRoot, stateName(id))
	if err != nil {
		return res, err
	}
	var switchedOn []string
	for _, name := range planApps(p) {
		if env.Enabled != nil && env.Enabled(name) {
			switchedOn = append(switchedOn, name)
		}
	}
	if st.Values || len(switchedOn) > 0 {
		who := "your new apps have been turned on"
		if len(switchedOn) > 0 {
			who = strings.Join(switchedOn, ", ") + " can be running on s5n"
		}
		return res, fmt.Errorf("%s, so box will not roll back. The new apps may have written into the moved data. Stop them, decide what to keep and move the data back by hand", who)
	}
	ref := journalFor(configRoot, env.ConfigRoot, id)
	jpath := ref.path
	j, err := ref.load()
	if err != nil {
		return res, err
	}
	if j == nil && fromSwizzin(p) && len(st.Renamed) == 0 {
		defer say.Unbroken()()
		if err := stopNewApps(ctx, env); err != nil {
			return res, err
		}
		if err := dropCopies(configRoot, p, id, st, &res); err != nil {
			return res, err
		}
		res.Restart = rollbackRestart(p, env)
		return res, nil
	}
	if j == nil {
		return res, fmt.Errorf("no journal for this plan at %s, so there is nothing to roll back", jpath)
	}
	// Never trust a path from the journal: it lives in a tree the seedbox's
	// user owns, so check it is exactly the moves this plan makes on this host
	// before touching the link, the data or any app.
	expected, err := movesForPlan(p, env)
	if err != nil {
		return res, err
	}
	expected.Plan = digest
	if why := journalPlanProblem(j, expected, jpath); why != "" {
		return res, errors.New(why)
	}
	if err := validateJournalAuxPaths(env, j, jpath); err != nil {
		return res, err
	}

	// Open the data root through a handle when it exists; every entry under it
	// is named inside that handle.
	var data *safefs.Anchor
	if env.DataRoot != "" {
		if _, err := os.Lstat(env.DataRoot); err == nil {
			a, aerr := safefs.OpenOwned(env.DataRoot, env.PUID)
			if aerr != nil {
				return res, fmt.Errorf("open the data root %s for rollback: %w", env.DataRoot, aerr)
			}
			data = a
			defer data.Close()
		} else if !errors.Is(err, fs.ErrNotExist) {
			return res, fmt.Errorf("read the data root %s: %w", env.DataRoot, err)
		}
	}
	if len(j.RemovedDirs) > 0 && data == nil {
		return res, fmt.Errorf("the migration journal %s records empty library directories it removed, and the data root %s is not there to restore them into", jpath, env.DataRoot)
	}
	// Prove the journal can be reversed before stopping live apps or touching
	// the host: a missing/foreign journal or a changed link must refuse with no
	// side effects.
	if err := validateRollbackLink(j, jpath); err != nil {
		return res, err
	}
	if err := validateRollbackEntries(env, data, j, jpath); err != nil {
		return res, err
	}
	defer say.Unbroken()()
	if err := stopNewApps(ctx, env); err != nil {
		return res, err
	}
	if j.Link != nil {
		if err := rollbackLink(j, ref, &res); err != nil {
			return res, err
		}
	}
	if len(j.RemovedDirs) > 0 {
		for _, dir := range j.RemovedDirs {
			rel, ok := relUnder(env.DataRoot, dir)
			if !ok || rel == "." || !j.needsBack(dir) {
				continue
			}
			if _, err := ensureDataDirTracked(data, rel, env.PUID, env.PGID); err != nil {
				return res, fmt.Errorf("restore the library directory %s for rollback: %w", dir, err)
			}
		}
	}
	removedKeys := map[string]bool{}
	for i := len(j.Entries) - 1; i >= 0; i-- {
		e := &j.Entries[i]
		if err := rollbackEntry(env, data, j, ref, e, &res, removedKeys); err != nil {
			return res, err
		}
	}
	// Remove only directories the journal recorded this migration made, deepest
	// first, and only while empty.
	removeCreatedDirs(env, data, j, &res)
	var kept []string
	for _, k := range st.Renamed {
		if !removedKeys[k] {
			kept = append(kept, k)
		}
	}
	st.Renamed = kept
	if err := dropCopies(configRoot, p, id, st, &res); err != nil {
		return res, err
	}
	res.Restart = rollbackRestart(p, env)
	return res, nil
}

func stopNewApps(ctx context.Context, env Env) error {
	if env.RunningNewApps == nil {
		return nil
	}
	running, err := env.RunningNewApps(ctx)
	if err != nil {
		return fmt.Errorf("check whether the new apps are running: %w", err)
	}
	if len(running) > 0 {
		if env.StopNewApps == nil {
			return fmt.Errorf("%s still running on the new box. Stop them, then run this again", strings.Join(running, ", "))
		}
		if err := env.StopNewApps(ctx, running); err != nil {
			return fmt.Errorf("stop the new apps before rolling back: %w", err)
		}
		again, err := env.RunningNewApps(ctx)
		if err != nil {
			return fmt.Errorf("check whether the new apps stopped: %w", err)
		}
		if len(again) > 0 {
			return fmt.Errorf("%s still running on the new box. Stop them, then run this again", strings.Join(again, ", "))
		}
	}
	return nil
}

func discardedName(id string) string { return path.Join(stateName(id), "discarded") }

// finishRollback ends a rollback that stopped while it set the copied settings aside, so
// a new run doesn't take an app without its settings for one that is done.
func finishRollback(p *plan.Plan, id string, env Env) error {
	if env.Rehearsal || env.ConfigRoot == "" {
		return nil
	}
	config, err := openRoot(env.ConfigRoot, env)
	if err != nil {
		return nil //nolint:nilerr // preflight reports a config root it can't open
	}
	defer config.Close()
	if !rootExists(config.Root(), discardedName(id)) {
		return nil
	}
	st, err := loadState(config, stateName(id))
	if err != nil {
		return err
	}
	if st.Values {
		_ = config.Root().RemoveAll(discardedName(id))
		return nil
	}
	return dropCopies(config, p, id, st, &RollbackResult{})
}

func dropCopies(config *safefs.Anchor, p *plan.Plan, id string, st *State, res *RollbackResult) error {
	discarded := discardedName(id)
	if st.Plan != "" && !st.RolledBack {
		if err := config.Root().Mkdir(discarded, 0o700); err != nil && !errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("set aside the copied settings: %w", err)
		}
		for _, name := range planApps(p) {
			if !rootExists(config.Root(), name) {
				continue
			}
			to := path.Join(discarded, name)
			if err := config.Root().RemoveAll(to); err != nil {
				return fmt.Errorf("set aside the copied settings in %s: %w", config.Path(name), err)
			}
			if err := config.Root().Rename(name, to); err != nil {
				return fmt.Errorf("set aside the copied settings in %s: %w", config.Path(name), err)
			}
			res.RemovedConfigs = append(res.RemovedConfigs, name)
		}
		if err := saveState(config, stateName(id), &State{Plan: st.Plan, Renamed: st.Renamed, RolledBack: true}); err != nil {
			return err
		}
	}
	_ = config.Root().RemoveAll(discarded)
	return nil
}

// validateRollbackLink checks the ~/data link can be reversed without touching
// it, so a refusal happens before any app is stopped.
func validateRollbackLink(j *Journal, jpath string) error {
	link := j.Link
	if link == nil {
		return nil
	}
	parent := filepath.Dir(link.Path)
	anchor, err := safefs.OpenAnchor(parent)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) && link.Phase == linkPlanned {
			return nil
		}
		return fmt.Errorf("open %s for the ~/data link %s: %w", parent, link.Path, err)
	}
	defer anchor.Close()
	base := filepath.Base(link.Path)
	info, err := anchor.Root().Lstat(base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("inspect %s for rollback: %w", link.Path, anchor.Err(base, err))
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return fmt.Errorf("%s is not a symbolic link, and the migration journal %s recorded it as the ~/data link: box will not remove it", link.Path, jpath)
	}
	target, err := anchor.Root().Readlink(base)
	if err != nil {
		return fmt.Errorf("read %s for rollback: %w", link.Path, anchor.Err(base, err))
	}
	if filepath.Clean(target) != filepath.Clean(link.Target) {
		return fmt.Errorf("%s now points at %s, not %s as the migration journal %s recorded: rollback will not remove a link someone changed", link.Path, target, link.Target, jpath)
	}
	return nil
}

// validateRollbackEntries checks every journal entry can be reversed, without
// changing a phase or renaming anything.
//
//nolint:gocognit // one pass over each entry's phase, symlinks and host state.
func validateRollbackEntries(env Env, data *safefs.Anchor, j *Journal, jpath string) error {
	for i := len(j.Entries) - 1; i >= 0; i-- {
		e := j.Entries[i]
		fromInfo, fromExists, err := lstatAt(env, data, e.From)
		if err != nil {
			return fmt.Errorf("inspect %s for rollback: %w", e.From, err)
		}
		toInfo, toExists, err := lstatAt(env, data, e.To)
		if err != nil {
			return fmt.Errorf("inspect %s for rollback: %w", e.To, err)
		}
		if fromExists && fromInfo.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("the migration journal %s names %s, which is a symbolic link: rollback moves the directory itself", jpath, e.From)
		}
		if toExists && toInfo.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("the migration journal %s names %s, which is a symbolic link: rollback moves the directory itself", jpath, e.To)
		}
		switch e.Phase {
		case journalPlanned, journalDone, journalRollback, journalRolledBack:
		default:
			return fmt.Errorf("the migration journal %s records %s for %s, which rollback cannot read", jpath, e.Phase, journalEntryLabel(e))
		}
		if e.Phase == journalRolledBack {
			if !toExists && (fromExists || j.wentHome(e)) {
				continue
			}
			return fmt.Errorf("the migration journal %s marks %s rolled back, but the host state disagrees: %s exists=%v, %s exists=%v", jpath, journalEntryLabel(e), e.From, fromExists, e.To, toExists)
		}
		if fromExists && toExists {
			return fmt.Errorf("the migration journal %s has a conflicting entry %s: both %s and %s exist, so rollback will not guess", jpath, journalEntryLabel(e), e.From, e.To)
		}
		if !fromExists && !toExists && j.removed(e) {
			continue
		}
		if !fromExists && !toExists {
			return fmt.Errorf("the migration journal %s has a conflicting entry %s: neither %s nor %s exists, so rollback cannot infer what happened", jpath, journalEntryLabel(e), e.From, e.To)
		}
		if fromExists && !toExists {
			if e.Phase == journalDone {
				return fmt.Errorf("the migration journal %s marks %s done, but %s is already back at %s: inspect the host before rolling back again", jpath, journalEntryLabel(e), e.From, e.To)
			}
			continue
		}
		if parent, perr := targetParentInfo(env, data, e.From); perr == nil && parent != nil && differentFilesystem(toInfo, parent) {
			return fmt.Errorf("rollback: %s and %s are on different filesystems, and a folder moves only by a rename: move it back by hand first\n  $ %s\n  $ %s",
				e.To, e.From, mkdirLine(filepath.Dir(e.From)), mvLine(e.To, e.From))
		}
	}
	return nil
}

// rollbackLink removes the ~/data link only when it still points at the data
// root the journal recorded; a changed target refuses.
func rollbackLink(j *Journal, ref journalRef, res *RollbackResult) error {
	link := j.Link
	parent := filepath.Dir(link.Path)
	anchor, err := safefs.OpenAnchor(parent)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) && link.Phase == linkPlanned {
			if link.Phase != linkRemoved {
				link.Phase = linkRemoved
				return ref.save(j)
			}
			return nil
		}
		return fmt.Errorf("open %s for the ~/data link %s: %w", parent, link.Path, err)
	}
	defer anchor.Close()
	base := filepath.Base(link.Path)
	info, err := anchor.Root().Lstat(base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if link.Phase != linkRemoved {
				link.Phase = linkRemoved
				if err := ref.save(j); err != nil {
					return err
				}
			}
			return nil
		}
		return fmt.Errorf("inspect %s for rollback: %w", link.Path, anchor.Err(base, err))
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return fmt.Errorf("%s is not a symbolic link, and the migration journal %s recorded it as the ~/data link: box will not remove it", link.Path, ref.path)
	}
	target, err := anchor.Root().Readlink(base)
	if err != nil {
		return fmt.Errorf("read %s for rollback: %w", link.Path, anchor.Err(base, err))
	}
	if filepath.Clean(target) != filepath.Clean(link.Target) {
		return fmt.Errorf("%s now points at %s, not %s as the migration journal %s recorded: rollback will not remove a link someone changed", link.Path, target, link.Target, ref.path)
	}
	link.Phase = linkRollback
	if err := ref.save(j); err != nil {
		return err
	}
	if err := anchor.Root().Remove(base); err != nil {
		return fmt.Errorf("remove the ~/data link %s: %w", link.Path, anchor.Err(base, err))
	}
	link.Phase = linkRemoved
	if err := ref.save(j); err != nil {
		return err
	}
	res.RemovedLink = link.Path
	return moveHook("link-removed", -1, JournalEntry{Kind: "link", From: link.Path, To: link.Target})
}

// rollbackEntry reverses one journal entry, resuming from its phase and the
// host state without overwriting anything.
//
//nolint:gocognit // one entry's phase and host state, with each refusal explicit.
func rollbackEntry(env Env, data *safefs.Anchor, j *Journal, ref journalRef, e *JournalEntry, res *RollbackResult, removedKeys map[string]bool) error {
	fromInfo, fromExists, err := lstatAt(env, data, e.From)
	if err != nil {
		return fmt.Errorf("inspect %s for rollback: %w", e.From, err)
	}
	toInfo, toExists, err := lstatAt(env, data, e.To)
	if err != nil {
		return fmt.Errorf("inspect %s for rollback: %w", e.To, err)
	}
	if fromExists && fromInfo.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("the migration journal %s names %s, which is a symbolic link: rollback moves the directory itself", ref.path, e.From)
	}
	if toExists && toInfo.Mode()&fs.ModeSymlink != 0 {
		return fmt.Errorf("the migration journal %s names %s, which is a symbolic link: rollback moves the directory itself", ref.path, e.To)
	}
	switch e.Phase {
	case journalPlanned, journalDone, journalRollback, journalRolledBack:
	default:
		return fmt.Errorf("the migration journal %s records %s for %s, which rollback cannot read", ref.path, e.Phase, journalEntryLabel(*e))
	}
	if e.Phase == journalRolledBack {
		if !toExists && (fromExists || j.wentHome(*e)) {
			if e.Key != "" {
				removedKeys[e.Key] = true
			}
			return nil
		}
		return fmt.Errorf("the migration journal %s marks %s rolled back, but the host state disagrees: %s exists=%v, %s exists=%v", ref.path, journalEntryLabel(*e), e.From, fromExists, e.To, toExists)
	}
	if fromExists && toExists {
		return fmt.Errorf("the migration journal %s has a conflicting entry %s: both %s and %s exist, so rollback will not guess", ref.path, journalEntryLabel(*e), e.From, e.To)
	}
	if !fromExists && !toExists {
		return fmt.Errorf("the migration journal %s has a conflicting entry %s: neither %s nor %s exists, so rollback cannot infer what happened", ref.path, journalEntryLabel(*e), e.From, e.To)
	}
	if fromExists && !toExists {
		switch e.Phase {
		case journalDone:
			return fmt.Errorf("the migration journal %s marks %s done, but %s is already back at %s: inspect the host before rolling back again", ref.path, journalEntryLabel(*e), e.From, e.To)
		case journalPlanned:
			e.Phase = journalRolledBack
			if err := ref.save(j); err != nil {
				return err
			}
		case journalRollback:
			e.Phase = journalRolledBack
			if err := ref.save(j); err != nil {
				return err
			}
		}
		if e.Key != "" {
			removedKeys[e.Key] = true
		}
		return nil
	}
	// To exists and From is absent: reverse the rename, after the same
	// no-overwrite and same-filesystem checks forward used.
	if parent, perr := targetParentInfo(env, data, e.From); perr == nil && parent != nil && differentFilesystem(toInfo, parent) {
		return fmt.Errorf("rollback: %s and %s are on different filesystems, and a folder moves only by a rename: move it back by hand first\n  $ %s\n  $ %s",
			e.To, e.From, mkdirLine(filepath.Dir(e.From)), mvLine(e.To, e.From))
	}
	e.Phase = journalRollback
	if err := ref.save(j); err != nil {
		return err
	}
	if err := renameAbsPublic(env, data, e.To, e.From); err != nil {
		return fmt.Errorf("rollback: rename %s to %s: %w", e.To, e.From, err)
	}
	e.Phase = journalRolledBack
	if err := ref.save(j); err != nil {
		return err
	}
	if e.Key != "" {
		removedKeys[e.Key] = true
	}
	labelFrom, labelTo := e.To, e.From
	if e.Kind == moveKindData || e.Kind == moveKindMedia {
		if relFrom, ok := relUnder(env.DataRoot, e.To); ok {
			labelFrom = relFrom
		}
		if relTo, ok := relUnder(env.DataRoot, e.From); ok {
			labelTo = relTo
		}
	}
	res.Renamed = append(res.Renamed, labelFrom+" to "+labelTo)
	// The index is the entry's journal position; a test crash seam uses it.
	idx := -1
	for i := range j.Entries {
		if j.Entries[i].From == e.From && j.Entries[i].To == e.To {
			idx = i
			break
		}
	}
	return moveHook("rolledback", idx, *e)
}

// renameAbsPublic is renameAbs without a migration receiver, for rollback.
func renameAbsPublic(env Env, data *safefs.Anchor, from, to string) error {
	m := &migration{env: env}
	return m.renameAbs(from, to, data)
}

// removeCreatedDirs deletes the empty directories the journal recorded as made
// by this migration, deepest first. A directory that holds anything is kept.
// Paths under the data root are removed through its anchor; the chosen parent
// is removed through an anchor on its own parent. Nothing outside those roots
// is touched.
func removeCreatedDirs(env Env, data *safefs.Anchor, j *Journal, res *RollbackResult) {
	if len(j.CreatedDirs) == 0 || env.DataRoot == "" {
		return
	}
	dataRoot := filepath.Clean(env.DataRoot)
	chosen := filepath.Dir(dataRoot)
	dirs := append([]string(nil), j.CreatedDirs...)
	sort.Slice(dirs, func(i, j int) bool {
		di := strings.Count(filepath.Clean(dirs[i]), string(filepath.Separator))
		dj := strings.Count(filepath.Clean(dirs[j]), string(filepath.Separator))
		if di != dj {
			return di > dj
		}
		return dirs[i] > dirs[j]
	})
	for _, dir := range dirs {
		clean := filepath.Clean(dir)
		if data != nil {
			if rel, ok := relUnder(dataRoot, clean); ok && rel != "." {
				if removeEmptyDirIn(data.Root(), rel, clean, res) {
					continue
				}
				continue
			}
		}
		if clean != dataRoot && clean != chosen {
			continue
		}
		anchor, err := safefs.OpenAnchor(filepath.Dir(clean))
		if err != nil {
			continue
		}
		if removeEmptyDirIn(anchor.Root(), filepath.Base(clean), clean, res) {
			anchor.Close()
			continue
		}
		anchor.Close()
	}
}

// removeEmptyDirIn removes name inside root when it is a plain empty directory,
// and records the host path it removed.
func removeEmptyDirIn(root *os.Root, name, host string, res *RollbackResult) bool {
	info, err := root.Lstat(name)
	if err != nil || info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
		return false
	}
	empty, err := rootEmptyDir(root, name)
	if err != nil || !empty {
		return false
	}
	if err := root.Remove(name); err != nil {
		return false
	}
	res.RemovedDirs = append(res.RemovedDirs, host)
	return true
}

// rollbackRestart is the operator's source restart suggestion: app units first,
// nginx last for swizzin.
//
//nolint:gocognit // the swizzin unit ordering and fallback read plainly in one pass.
func rollbackRestart(p *plan.Plan, env Env) []string {
	if !fromSwizzin(p) {
		return nil
	}
	units := append([]string(nil), env.RestartUnits...)
	if len(units) == 0 {
		seen := map[string]bool{}
		for _, name := range planApps(p) {
			app := p.Apps[name]
			if app.Kind == plan.Swizzin && app.Source != "" {
				u := app.Source
				if !strings.HasSuffix(u, ".service") {
					u += ".service"
				}
				if !seen[u] {
					seen[u] = true
					units = append(units, u)
				}
			}
		}
		units = append(units, "nginx.service")
	}
	var appUnits []string
	seen := map[string]bool{}
	hasNginx := false
	for _, u := range units {
		u = strings.TrimSpace(u)
		if u == "" {
			continue
		}
		if u == "nginx" || u == "nginx.service" {
			hasNginx = true
			continue
		}
		if !seen[u] {
			seen[u] = true
			appUnits = append(appUnits, u)
		}
	}
	sort.Strings(appUnits)
	var cmds []string
	if len(appUnits) > 0 {
		cmds = append(cmds, "sudo systemctl start "+strings.Join(appUnits, " "))
	}
	if hasNginx || len(env.RestartUnits) == 0 {
		cmds = append(cmds, "sudo systemctl start nginx")
	}
	return cmds
}

func fromSwizzin(p *plan.Plan) bool {
	for _, app := range p.Apps {
		if app.Kind == plan.Swizzin {
			return true
		}
	}
	return p.Source != nil && slices.Contains(p.Source.Kinds, plan.Swizzin)
}
