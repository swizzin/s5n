package apply

// home_moves.go is the rename-at-cutover step: the plan's explicit homeMoves
// out of the single owner's home into the chosen data root, sharing one journal
// with the existing contract/library renames and Syncthing home folders. A move
// is one same-filesystem rename between opened handles, never a copy; preflight
// refuses every target that is not absent, and a half-finished journal resumes
// or refuses without guessing.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"sort"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/settingsdirs"
	"golang.org/x/sys/unix"
)

// Move kinds, as the journal and the rollback read them.
const (
	moveKindHome   = "home"
	moveKindData   = "data"
	moveKindMedia  = "media"
	moveKindFolder = "folder"
)

// moveHook is a test seam: a test makes the run stop after the journal write,
// after a rename or after a settled entry. Production never sets it.
var moveHook = func(step string, index int, entry JournalEntry) error { return nil }

// ownerHome names the single owner's passwd home for a plan with homeMoves: the
// plan's apps' homeHost entries when they agree, else the passwd home that
// contains every move's source. Ambiguity or silence is a refusal.
//
//nolint:gocognit // one derivation from app homes and passwd: the cases read plainly in order.
func ownerHome(p *plan.Plan) (string, error) {
	if p == nil || len(p.HomeMoves) == 0 {
		return "", nil
	}
	homes := map[string]bool{}
	for _, name := range planApps(p) {
		if h := strings.TrimSpace(p.Apps[name].HomeHost); h != "" {
			homes[path.Clean(h)] = true
		}
	}
	if len(homes) > 1 {
		list := make([]string, 0, len(homes))
		for h := range homes {
			list = append(list, h)
		}
		sort.Strings(list)
		return "", fmt.Errorf("homeMoves need the owner's home, and the plan's apps name more than one home (%s)", strings.Join(list, ", "))
	}
	candidate := ""
	if len(homes) == 1 {
		for h := range homes {
			candidate = h
		}
	} else {
		users, _ := homeguard.Users()
		found := map[string]bool{}
		for _, u := range users {
			home := strings.TrimSpace(u.Home)
			if home == "" || !path.IsAbs(home) {
				continue
			}
			home = path.Clean(home)
			if homeCoversAll(home, p.HomeMoves) {
				found[home] = true
			}
		}
		if len(found) == 1 {
			for h := range found {
				candidate = h
			}
		} else if len(found) > 1 {
			list := make([]string, 0, len(found))
			for h := range found {
				list = append(list, h)
			}
			sort.Strings(list)
			return "", fmt.Errorf("homeMoves need the owner's home, and more than one passwd home contains their sources (%s)", strings.Join(list, ", "))
		}
	}
	if candidate == "" {
		return "", errors.New("homeMoves need the owner's home to create the ~/data link, and neither the plan's apps' homeHost nor a passwd home names it")
	}
	for _, m := range p.HomeMoves {
		if !homeCovers(candidate, path.Clean(m.From)) {
			return "", fmt.Errorf("homeMoves: from %s is not under the owner's home %s", m.From, candidate)
		}
	}
	return candidate, nil
}

// homeCoversAll reports whether every move's source is strictly under home.
func homeCoversAll(home string, moves []plan.HomeMove) bool {
	for _, m := range moves {
		if !homeCovers(home, path.Clean(m.From)) {
			return false
		}
	}
	return true
}

// homeCovers reports whether p is strictly inside home.
func homeCovers(home, p string) bool {
	home = path.Clean(home)
	return p != home && strings.HasPrefix(p, home+"/")
}

// homeMoveRepoints lists the stored path rules a home move changes, deduped:
// what the confirm and report say is repointed.
func homeMoveRepoints(p *plan.Plan) []string {
	var out []string
	seen := map[string]bool{}
	for _, name := range planApps(p) {
		for _, rule := range p.Apps[name].Paths {
			from := path.Clean(rule.From)
			covered := false
			for _, m := range p.HomeMoves {
				mf := path.Clean(m.From)
				if from == mf || strings.HasPrefix(from, mf+"/") {
					covered = true
					break
				}
			}
			if !covered {
				continue
			}
			label := from + " to " + path.Clean(rule.To)
			if !seen[label] {
				seen[label] = true
				out = append(out, label)
			}
		}
	}
	return out
}

// relUnder returns p's slash path inside root, ok false when p is not under it.
func relUnder(root, p string) (string, bool) {
	root, p = path.Clean(root), path.Clean(p)
	if root == "" || root == "." || root == "/" && p == "/" {
		return "", false
	}
	if p == root {
		return ".", true
	}
	if strings.HasPrefix(p, root+"/") {
		return strings.TrimPrefix(p, root+"/"), true
	}
	return "", false
}

// deviceOf is the filesystem id of a path, for the journal: the path itself if
// it exists, else its nearest existing ancestor.
func deviceOf(p string) uint64 {
	for at := filepath.Clean(p); ; at = filepath.Dir(at) {
		info, err := os.Lstat(at)
		if err == nil {
			if st, ok := info.Sys().(*syscall.Stat_t); ok {
				return uint64(st.Dev)
			}
			return 0
		}
		if at == filepath.Dir(at) {
			return 0
		}
	}
}

// movesForPlan builds the journal every move this plan will make: explicit home
// moves first, then the contract directories, then the library folders, then
// the Syncthing home folders, and the ~/data link when there are home moves.
func movesForPlan(p *plan.Plan, env Env) (*Journal, error) {
	j := &Journal{}
	if p == nil {
		return j, nil
	}
	if len(p.HomeMoves) > 0 {
		primary := p.PrimaryData()
		if primary == nil {
			return nil, errors.New("homeMoves need a primary data entry to hold their targets")
		}
		root := path.Clean(primary.Root)
		home, err := ownerHome(p)
		if err != nil {
			return nil, err
		}
		for _, m := range p.HomeMoves {
			if m.Absent {
				continue
			}
			from, to := path.Clean(m.From), path.Clean(m.To)
			rel, ok := relUnder(root, to)
			if !ok || rel == "." {
				return nil, fmt.Errorf("homeMoves: to %s is not a directory under the plan's data root %s", m.To, primary.Root)
			}
			target := filepath.Join(env.DataRoot, filepath.FromSlash(rel))
			j.Entries = append(j.Entries, JournalEntry{
				Kind: moveKindHome, From: from, To: target,
				Device: deviceOf(from), Phase: journalPlanned, Key: from,
			})
		}
		j.Link = &JournalLink{Path: filepath.Join(home, "data"), Target: root, Phase: linkPlanned}
	}
	if primary := p.PrimaryData(); primary != nil {
		for _, pair := range primary.Renames() {
			fromRel, toRel := path.Clean(pair[0]), path.Clean(pair[1])
			from := filepath.Join(env.DataRoot, filepath.FromSlash(fromRel))
			to := filepath.Join(env.DataRoot, filepath.FromSlash(toRel))
			j.Entries = append(j.Entries, JournalEntry{
				Kind: moveKindData, From: from, To: to,
				Device: deviceOf(from), Phase: journalPlanned, Key: fromRel,
			})
		}
		for _, pair := range primary.MediaRenames() {
			fromRel := path.Join(plan.MediaDir, pair[0])
			toRel := path.Join(plan.MediaDir, pair[1])
			from := filepath.Join(env.DataRoot, filepath.FromSlash(fromRel))
			to := filepath.Join(env.DataRoot, filepath.FromSlash(toRel))
			j.Entries = append(j.Entries, JournalEntry{
				Kind: moveKindMedia, From: from, To: to,
				Device: deviceOf(from), Phase: journalPlanned, Key: mediaKey(pair[0]),
			})
		}
	}
	for _, r := range homeRenames(p) {
		from := filepath.Join(r.Home, r.Name)
		to := filepath.Join(env.DataRoot, filepath.FromSlash(r.Rel))
		j.Entries = append(j.Entries, JournalEntry{
			Kind: moveKindFolder, From: from, To: to,
			Device: deviceOf(from), Phase: journalPlanned, Key: r.Key,
		})
	}
	return j, nil
}

func journaled(p *plan.Plan) bool {
	return p != nil && (len(p.HomeMoves) > 0 || fromSwizzin(p))
}

// moveConflict refuses duplicate or overlapping planned moves before any
// rename: a home move may not share or contain another move's source or target.
func moveConflict(entries []JournalEntry) string {
	for i := range entries {
		for j := i + 1; j < len(entries); j++ {
			a, b := entries[i], entries[j]
			if a.From == b.From {
				return fmt.Sprintf("moves: %s and %s both rename from %s", a.Kind, b.Kind, a.From)
			}
			if a.To == b.To {
				return fmt.Sprintf("moves: %s and %s both rename to %s", a.Kind, b.Kind, a.To)
			}
			if a.Kind != moveKindHome && b.Kind != moveKindHome {
				continue
			}
			if a.Kind == moveKindHome && b.Kind != moveKindHome &&
				(b.From == a.To || strings.HasPrefix(b.From, a.To+"/")) &&
				b.To != a.From && !strings.HasPrefix(b.To, a.From+"/") {
				// The home move lands the tree first, then a library or
				// contract rename inside it runs in the same planned order.
				continue
			}
			if movePathsOverlap(a.From, b.From) || movePathsOverlap(a.To, b.To) || movePathsOverlap(a.From, b.To) || movePathsOverlap(a.To, b.From) {
				return fmt.Sprintf("moves: home move %s and %s %s overlap and cannot both run", journalEntryLabel(a), b.Kind, journalEntryLabel(b))
			}
		}
	}
	return ""
}

// movePathsOverlap reports whether one path equals or contains the other.
func movePathsOverlap(a, b string) bool {
	a, b = path.Clean(a), path.Clean(b)
	return a == b || strings.HasPrefix(a, b+"/") || strings.HasPrefix(b, a+"/")
}

// preflightMoves is the read-only half of the move step: journal compatibility
// and half-finished recovery for every journaled rename, then the strict
// home-move checks that have no journal entry behind them yet. A plan without
// homeMoves keeps the older rename path and touches no journal.
func preflightMoves(p *plan.Plan, planBytes []byte, env Env, data *safefs.Anchor, config *safefs.Anchor) ([]string, error) {
	if env.Rehearsal || !journaled(p) {
		return nil, nil
	}
	digest := PlanDigest(planBytes)
	ref := journalFor(config, env.ConfigRoot, PlanID(planBytes))
	j, err := ref.load()
	if err != nil {
		return nil, err
	}
	if j != nil && journalFullyRolledBack(j) {
		j = nil
	}
	expected, err := movesForPlan(p, env)
	if err != nil {
		return []string{err.Error()}, nil
	}
	if why := moveConflict(expected.Entries); why != "" {
		return []string{why}, nil
	}
	expected.Plan = digest
	if j != nil {
		if why := journalPlanProblem(j, expected, ref.path); why != "" {
			return []string{why}, nil
		}
		if err := validateJournalAuxPaths(env, j, ref.path); err != nil {
			return []string{err.Error()}, nil
		}
	}
	var items []string
	if j != nil {
		journalItems := preflightJournal(j, ref.path, expected, env, data)
		items = append(items, journalItems...)
	}
	if len(p.HomeMoves) > 0 {
		items = append(items, preflightHomeMoves(p, env, data, j)...)
	}
	return items, nil
}

func journalComplete(j *Journal) bool {
	if j == nil || (j.Link != nil && j.Link.Phase != linkCreated) {
		return false
	}
	for _, e := range j.Entries {
		if e.Phase != journalDone {
			return false
		}
	}
	return true
}

// journalFullyRolledBack reports whether every entry and the link were reversed,
// so the host is back at the source and a forward run starts fresh.
func journalFullyRolledBack(j *Journal) bool {
	if j == nil {
		return false
	}
	for _, e := range j.Entries {
		if e.Phase != journalRolledBack {
			return false
		}
	}
	if j.Link != nil && j.Link.Phase != linkRemoved {
		return false
	}
	return true
}

// preflightJournal checks a journal against the plan and the host: a rollback
// phase or a changed plan refuses forward, then every entry must be settled,
// pending, or waiting behind an earlier pending one, and never both present or
// both absent.
//
//nolint:gocognit // one pass over journal phases, host state and pending targets.
func preflightJournal(j *Journal, jpath string, expected *Journal, env Env, data *safefs.Anchor) []string {
	if why := journalPlanProblem(j, expected, jpath); why != "" {
		return []string{why}
	}
	if err := validateJournalAuxPaths(env, j, jpath); err != nil {
		return []string{err.Error()}
	}
	var items []string
	for _, e := range j.Entries {
		switch e.Phase {
		case journalPlanned, journalDone:
		default:
			return []string{fmt.Sprintf("the migration journal %s records %s for %s: apply cannot run forward over a rollback, so finish with `box migrate apply --rollback <snapshot>` or restore the state by hand", jpath, e.Phase, journalEntryLabel(e))}
		}
	}
	if j.Link != nil {
		switch j.Link.Phase {
		case linkPlanned, linkCreated:
		default:
			return []string{fmt.Sprintf("the migration journal %s records the ~/data link %s as %s: apply cannot run forward over a rollback", jpath, j.Link.Path, j.Link.Phase)}
		}
	}
	var pendingTargets []string
	waitingOnPending := func(path string) bool {
		for _, target := range pendingTargets {
			if path == target || strings.HasPrefix(path, target+"/") {
				return true
			}
		}
		return false
	}
	for _, e := range j.Entries {
		fromInfo, fromExists, ferr := lstatAt(env, data, e.From)
		if ferr != nil {
			items = append(items, fmt.Sprintf("the migration journal %s cannot inspect %s: %v", jpath, e.From, ferr))
			continue
		}
		toInfo, toExists, terr := lstatAt(env, data, e.To)
		if terr != nil {
			items = append(items, fmt.Sprintf("the migration journal %s cannot inspect %s: %v", jpath, e.To, terr))
			continue
		}
		if fromExists && fromInfo.Mode()&fs.ModeSymlink != 0 {
			items = append(items, fmt.Sprintf("the migration journal %s names %s, which is a symbolic link: a journaled rename moves the directory itself", jpath, e.From))
			continue
		}
		if toExists && toInfo.Mode()&fs.ModeSymlink != 0 {
			items = append(items, fmt.Sprintf("the migration journal %s names %s, which is a symbolic link: a journaled rename moves the directory itself", jpath, e.To))
			continue
		}
		switch {
		case fromExists && toExists:
			empty, eerr := emptyMoveTarget(env, data, &e)
			if e.Phase != journalDone && eerr == nil && empty {
				// A box-made empty target is removed by the rename itself.
				pendingTargets = append(pendingTargets, e.To)
				continue
			}
			items = append(items, fmt.Sprintf("the migration journal %s has a conflicting entry %s: both %s and %s exist, so apply will not guess which is which", jpath, journalEntryLabel(e), e.From, e.To))
		case !fromExists && !toExists && j.removed(e):
		case !fromExists && !toExists:
			if !waitingOnPending(e.From) {
				items = append(items, fmt.Sprintf("the migration journal %s has a conflicting entry %s: neither %s nor %s exists, so apply cannot infer what happened", jpath, journalEntryLabel(e), e.From, e.To))
				continue
			}
			// A later rename inside a tree an earlier pending move has not
			// created yet may wait; its own target becomes pending too.
			pendingTargets = append(pendingTargets, e.To)
		case fromExists && !toExists:
			pendingTargets = append(pendingTargets, e.To)
		}
	}
	if j.Link != nil {
		items = append(items, preflightJournalLink(j.Link, jpath)...)
	}
	return items
}

// journalPlanProblem names why a journal is not this plan's journal: another
// digest or a different move list, or "" when they are the same. Every path a
// journal carries is checked here before a run uses any of it.
func journalPlanProblem(j, expected *Journal, jpath string) string {
	if j.Plan != expected.Plan {
		return fmt.Sprintf("the migration journal %s belongs to another plan (%s, this plan is %s): remove it only if the source is untouched", jpath, shortDigest(j.Plan), shortDigest(expected.Plan))
	}
	if why := journalMismatch(j, expected); why != "" {
		return fmt.Sprintf("the migration journal %s does not match this plan's moves: %s", jpath, why)
	}
	return ""
}

// validateJournalAuxPaths checks the directories a journal records as created
// or removed are inside the roots this migration may touch: the data root, its
// chosen parent, or under the data root. A tampered journal cannot make
// rollback remove an arbitrary host directory.
func validateJournalAuxPaths(env Env, j *Journal, jpath string) error {
	if env.DataRoot == "" {
		if len(j.CreatedDirs) > 0 || len(j.RemovedDirs) > 0 {
			return fmt.Errorf("the migration journal %s records directories to remove or restore, and this run has no data root", jpath)
		}
		return nil
	}
	dataRoot := filepath.Clean(env.DataRoot)
	chosen := filepath.Dir(dataRoot)
	for _, dir := range j.RemovedDirs {
		clean := filepath.Clean(dir)
		if rel, ok := relUnder(dataRoot, clean); !ok || rel == "." {
			return fmt.Errorf("the migration journal %s records %s as a library directory it removed, which is not inside the data root %s", jpath, dir, env.DataRoot)
		}
	}
	for _, dir := range j.CreatedDirs {
		clean := filepath.Clean(dir)
		if !filepath.IsAbs(clean) || clean == string(filepath.Separator) {
			return fmt.Errorf("the migration journal %s records %s as a directory it created, which this migration may not remove", jpath, dir)
		}
		if _, ok := relUnder(dataRoot, clean); ok {
			continue
		}
		if clean == chosen {
			continue
		}
		return fmt.Errorf("the migration journal %s records %s as a directory it created, which is not inside the data root %s or its chosen parent %s", jpath, dir, env.DataRoot, chosen)
	}
	return nil
}

// journalMismatch names the first difference between a journal and the plan's
// moves, or "" when they are the same.
func journalMismatch(j, expected *Journal) string {
	if len(j.Entries) != len(expected.Entries) {
		return fmt.Sprintf("the journal has %d renames and this plan has %d", len(j.Entries), len(expected.Entries))
	}
	for i := range j.Entries {
		a, b := j.Entries[i], expected.Entries[i]
		if a.Kind != b.Kind || path.Clean(a.From) != path.Clean(b.From) || path.Clean(a.To) != path.Clean(b.To) || a.Key != b.Key {
			return fmt.Sprintf("entry %d is %s %s -> %s and the plan says %s %s -> %s", i, a.Kind, a.From, a.To, b.Kind, b.From, b.To)
		}
	}
	if expected.Link == nil && j.Link != nil {
		return fmt.Sprintf("the journal names a ~/data link at %s and this plan creates none", j.Link.Path)
	}
	if expected.Link != nil && j.Link == nil {
		return fmt.Sprintf("this plan creates the ~/data link %s and the journal has none", expected.Link.Path)
	}
	if expected.Link != nil && j.Link != nil {
		if path.Clean(j.Link.Path) != path.Clean(expected.Link.Path) || path.Clean(j.Link.Target) != path.Clean(expected.Link.Target) {
			return fmt.Sprintf("the journal's link %s -> %s differs from the plan's %s -> %s", j.Link.Path, j.Link.Target, expected.Link.Path, expected.Link.Target)
		}
	}
	return ""
}

// preflightJournalLink checks the ~/data link a journal recorded.
func preflightJournalLink(link *JournalLink, jpath string) []string {
	anchor, err := safefs.OpenAnchor(filepath.Dir(link.Path))
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if link.Phase == linkPlanned {
				return nil
			}
			return []string{fmt.Sprintf("the migration journal %s records the ~/data link %s, and %s no longer exists", jpath, link.Path, filepath.Dir(link.Path))}
		}
		return []string{fmt.Sprintf("the migration journal %s cannot inspect the ~/data link %s: %v", jpath, link.Path, err)}
	}
	defer anchor.Close()
	base := filepath.Base(link.Path)
	info, err := anchor.Root().Lstat(base)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			if link.Phase == linkCreated {
				return []string{fmt.Sprintf("the migration journal %s records the ~/data link %s as created, and it is missing: restore it or roll back", jpath, link.Path)}
			}
			return nil
		}
		return []string{fmt.Sprintf("the migration journal %s cannot inspect the ~/data link %s: %v", jpath, link.Path, anchor.Err(base, err))}
	}
	if info.Mode()&fs.ModeSymlink == 0 {
		return []string{fmt.Sprintf("%s exists and is not a symbolic link, and the migration journal %s records it as the ~/data link to %s", link.Path, jpath, link.Target)}
	}
	target, err := anchor.Root().Readlink(base)
	if err != nil {
		return []string{fmt.Sprintf("the migration journal %s cannot read the ~/data link %s: %v", jpath, link.Path, anchor.Err(base, err))}
	}
	if path.Clean(target) != path.Clean(link.Target) {
		return []string{fmt.Sprintf("%s points at %s, and the migration journal %s recorded it pointing at %s", link.Path, target, jpath, link.Target)}
	}
	return nil
}

// preflightHomeMoves validates every explicit home move: the strict no-clobber
// target, a real source directory, the ~/data path absent, one filesystem, and
// the chosen root's owner and mode.
//
//nolint:gocognit // one pass over link, source, target, parent chain and filesystem checks.
func preflightHomeMoves(p *plan.Plan, env Env, data *safefs.Anchor, j *Journal) []string {
	items := preflightHomeChosen(p, env)
	home, err := ownerHome(p)
	if err != nil {
		return append(items, err.Error())
	}
	linkPath := filepath.Join(home, "data")
	if j == nil {
		if _, exists, lerr := lstatAt(env, nil, linkPath); lerr != nil {
			items = append(items, fmt.Sprintf("homeMoves: cannot inspect %s: %v", linkPath, lerr))
		} else if exists {
			items = append(items, fmt.Sprintf("homeMoves: %s already exists, and apply creates the ~/data link there: move or remove it before this run", linkPath))
		}
	}
	entry := -1
	for _, m := range p.HomeMoves {
		from, to := path.Clean(m.From), path.Clean(m.To)
		if m.Absent {
			switch {
			case !fileExists(from) || journalComplete(j):
			case j != nil:
				items = append(items, fmt.Sprintf("homeMoves: %s wasn't there when the plan was made, and it is now. Rename it, then run this again. Don't run discover again: your other folders have started moving", from))
			default:
				items = append(items, fmt.Sprintf("homeMoves: %s wasn't there when the plan was made, and it is now. Run discover again so the plan moves it", from))
			}
			continue
		}
		entry++
		state, known := journalHomeMoveState(j, entry, from)
		if j != nil && known && state == "waiting" {
			continue
		}
		if j != nil && known && state == "done" {
			target := expectedMoveTarget(p, env, m)
			if info, exists, lerr := lstatAt(env, data, target); lerr == nil && !exists && slices.Contains(j.RemovedDirs, target) {
				continue
			} else if lerr != nil || !exists {
				items = append(items, fmt.Sprintf("homeMoves: target %s is missing, and the migration journal records it done: %v", to, lerr))
			} else if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
				items = append(items, fmt.Sprintf("homeMoves: target %s is not a directory, and the migration journal records it done", to))
			}
			continue
		}
		info, item := checkHomeMoveSource(from, to)
		if item != "" {
			items = append(items, item)
			continue
		}
		target := expectedMoveTarget(p, env, m)
		if item := targetParentProblem(env, data, target); item != "" {
			items = append(items, "homeMoves: "+item)
			continue
		}
		if j == nil {
			if _, exists, lerr := lstatAt(env, data, target); lerr != nil {
				items = append(items, fmt.Sprintf("homeMoves: cannot inspect target %s: %v", to, lerr))
			} else if exists {
				items = append(items, fmt.Sprintf("homeMoves: target %s already exists, and a home move will not overwrite it even when empty: move it aside before this run", to))
			}
		}
		parent, perr := targetParentInfo(env, data, target)
		if perr != nil {
			items = append(items, fmt.Sprintf("homeMoves: %s: %v", to, perr))
			continue
		}
		if parent != nil && differentFilesystem(info, parent) {
			items = append(items, fmt.Sprintf("homeMoves: %s and %s are on different filesystems, and a folder moves only by a rename: move it by hand first\n  $ %s\n  $ %s",
				from, to, mkdirLine(filepath.Dir(to)), mvLine(from, to)))
		}
	}
	return items
}

// homeMoveSupplies reports whether a path under the data root is created or
// filled by one of the plan's home moves, so preflightData does not demand it
// before the move runs.
func homeMoveSupplies(p *plan.Plan, env Env, target string) bool {
	target = filepath.Clean(target)
	for _, m := range p.HomeMoves {
		if m.Absent {
			continue
		}
		mt := filepath.Clean(expectedMoveTarget(p, env, m))
		if target == mt || strings.HasPrefix(mt, target+"/") {
			return true
		}
		if rest, ok := strings.CutPrefix(target, mt+"/"); ok && fileExists(filepath.Join(m.From, rest)) {
			return true
		}
	}
	return false
}

// expectedMoveTarget maps a plan HomeMove's destination onto this run's data root.
func expectedMoveTarget(p *plan.Plan, env Env, m plan.HomeMove) string {
	primary := p.PrimaryData()
	if primary == nil {
		return path.Clean(m.To)
	}
	rel, ok := relUnder(path.Clean(primary.Root), path.Clean(m.To))
	if !ok || rel == "." {
		return path.Clean(m.To)
	}
	return filepath.Join(env.DataRoot, filepath.FromSlash(rel))
}

// journalHomeMoveState reads the host state of one home-move journal entry:
// pending, done or waiting behind an earlier pending entry.
func journalHomeMoveState(j *Journal, index int, from string) (string, bool) {
	if j == nil {
		return "", false
	}
	pending := false
	for i, e := range j.Entries {
		if e.Kind != moveKindHome {
			continue
		}
		fromExists := fileExists(e.From)
		toExists := fileExists(e.To)
		switch {
		case fromExists && !toExists:
			if i == index && path.Clean(e.From) == from {
				return "pending", true
			}
			pending = true
		case !fromExists && (toExists || j.removed(e)):
			if i == index && path.Clean(e.From) == from {
				return "done", true
			}
		default:
			if i == index && path.Clean(e.From) == from {
				if pending {
					return "waiting", true
				}
				return "conflict", true
			}
		}
	}
	return "", false
}

// fileExists reports any entry at path without following the last component.
func fileExists(p string) bool {
	_, err := os.Lstat(p)
	return err == nil
}

// checkHomeMoveSource verifies one home move's source is a real directory, not
// a link, device or fifo, and returns its info for the same-filesystem check.
func checkHomeMoveSource(from, to string) (fs.FileInfo, string) {
	dir := filepath.Dir(from)
	anchor, err := safefs.OpenAnchor(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, fmt.Sprintf("homeMoves: %s does not exist: the plan moves it to %s", from, to)
		}
		return nil, fmt.Sprintf("homeMoves: %s is not a directory migrate can rename in: %v", from, err)
	}
	defer anchor.Close()
	base := filepath.Base(from)
	info, err := anchor.Root().Lstat(base)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return nil, fmt.Sprintf("homeMoves: %s does not exist: the plan moves it to %s", from, to)
	case err != nil:
		return nil, fmt.Sprintf("homeMoves: %s cannot be inspected: %v", from, anchor.Err(base, err))
	case info.Mode()&fs.ModeSymlink != 0:
		return nil, fmt.Sprintf("homeMoves: %s is a symbolic link, and a home move renames the directory itself: replace it with the directory it names before this run", from)
	case !info.IsDir():
		return nil, fmt.Sprintf("homeMoves: %s is not a directory, and the plan moves it to %s by a rename", from, to)
	}
	return info, ""
}

// preflightHomeChosen checks the per-user chosen root is root-owned with the
// seedbox owner's gid and mode 0750, and an existing data root is owned by the
// seedbox's user.
func preflightHomeChosen(p *plan.Plan, env Env) []string {
	var items []string
	if env.DataRoot == "" {
		return nil
	}
	gid := env.PGID
	if gid == 0 && p.Source != nil && p.Source.Owner != nil {
		gid = p.Source.Owner.GID
	}
	if gid == 0 {
		items = append(items, "homeMoves: the seedbox owner's gid cannot be named, so the chosen root's group cannot be checked")
	}
	chosen := filepath.Dir(filepath.Clean(env.DataRoot))
	if info, err := os.Lstat(chosen); err == nil {
		if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
			items = append(items, fmt.Sprintf("homeMoves: %s is not a plain directory: the chosen root must be root:%d 0750", chosen, gid))
		} else {
			st, _ := info.Sys().(*syscall.Stat_t)
			wantUID := 0
			if os.Geteuid() != 0 {
				// A test host cannot chown to root; production enforces root.
				wantUID = os.Geteuid()
			}
			if st == nil || int(st.Uid) != wantUID || (gid != 0 && int(st.Gid) != gid) || info.Mode().Perm() != 0o750 {
				items = append(items, fmt.Sprintf("homeMoves: %s is %s, and the chosen root must be root:%d with mode 0750", chosen, ownerAndMode(info), gid))
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		items = append(items, fmt.Sprintf("homeMoves: read %s: %v", chosen, err))
	}
	if info, err := os.Lstat(env.DataRoot); err == nil {
		if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
			items = append(items, fmt.Sprintf("homeMoves: storage.data.path %s is not a plain directory", env.DataRoot))
		} else {
			st, _ := info.Sys().(*syscall.Stat_t)
			if st == nil || int(st.Uid) != env.PUID || int(st.Gid) != env.PGID {
				items = append(items, fmt.Sprintf("homeMoves: storage.data.path %s is %s, and must be owned by %d:%d", env.DataRoot, ownerAndMode(info), env.PUID, env.PGID))
			}
		}
	} else if !errors.Is(err, fs.ErrNotExist) {
		items = append(items, fmt.Sprintf("homeMoves: read %s: %v", env.DataRoot, err))
	}
	return items
}

// ownerAndMode is one stat as uid:gid and octal mode.
func ownerAndMode(info fs.FileInfo) string {
	st, _ := info.Sys().(*syscall.Stat_t)
	if st == nil {
		return fmt.Sprintf("mode %04o", info.Mode().Perm())
	}
	return fmt.Sprintf("owned by %d:%d with mode %04o", st.Uid, st.Gid, info.Mode().Perm())
}

// targetParentProblem refuses a target whose existing parent chain holds a
// file, link or other non-directory: a rename has to land inside real
// directories, and preflight must say so before the confirm or any write.
func targetParentProblem(env Env, data *safefs.Anchor, target string) string {
	if data == nil || env.DataRoot == "" {
		return ""
	}
	rel, ok := relUnder(env.DataRoot, target)
	if !ok || rel == "." {
		return ""
	}
	dir := path.Dir(filepath.ToSlash(rel))
	if dir == "." || dir == "/" {
		return ""
	}
	cur := ""
	for _, part := range strings.Split(strings.Trim(dir, "/"), "/") {
		if part == "" {
			continue
		}
		cur = path.Join(cur, part)
		info, err := data.Root().Lstat(filepath.ToSlash(cur))
		if errors.Is(err, fs.ErrNotExist) {
			break
		}
		if errors.Is(err, syscall.ENOTDIR) {
			return fmt.Sprintf("%s is not a directory, and a rename has to land inside it", data.Path(cur))
		}
		if err != nil {
			return fmt.Sprintf("inspect %s: %v", data.Path(cur), data.Err(filepath.ToSlash(cur), err))
		}
		if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
			return fmt.Sprintf("%s is not a directory, and a rename has to land inside it", data.Path(cur))
		}
	}
	return ""
}

// lstatAt inspects an absolute path through the data anchor when it is inside
// the data root, else through an anchor on its parent. A missing parent is an
// absent entry, not an error.
func lstatAt(env Env, data *safefs.Anchor, abs string) (fs.FileInfo, bool, error) {
	abs = filepath.Clean(abs)
	if data != nil && env.DataRoot != "" {
		if rel, ok := relUnder(env.DataRoot, abs); ok && rel != "." {
			info, err := data.Root().Lstat(filepath.ToSlash(rel))
			if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
				return nil, false, nil
			}
			if err != nil {
				return nil, false, data.Err(filepath.ToSlash(rel), err)
			}
			return info, true, nil
		}
	}
	dir := filepath.Dir(abs)
	anchor, err := safefs.OpenAnchor(dir)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
			return nil, false, nil
		}
		return nil, false, err
	}
	defer anchor.Close()
	base := filepath.Base(abs)
	info, err := anchor.Root().Lstat(base)
	if errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR) {
		return nil, false, nil
	}
	if err != nil {
		return nil, false, anchor.Err(base, err)
	}
	return info, true, nil
}

// targetParentInfo is the nearest existing directory above target, for the
// filesystem check before its parents are made.
//
//nolint:gocognit // walks the data anchor and host ancestors with the same directory checks.
func targetParentInfo(env Env, data *safefs.Anchor, target string) (fs.FileInfo, error) {
	if data != nil && env.DataRoot != "" {
		if rel, ok := relUnder(env.DataRoot, target); ok && rel != "." {
			dir := path.Dir(filepath.ToSlash(rel))
			for {
				info, err := data.Root().Lstat(dir)
				if err == nil {
					if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
						return nil, fmt.Errorf("%s is not a directory, and a rename has to land inside it", data.Path(dir))
					}
					return info, nil
				}
				if !errors.Is(err, fs.ErrNotExist) {
					return nil, data.Err(dir, err)
				}
				if dir == "." || dir == "/" {
					return nil, err
				}
				dir = path.Dir(dir)
			}
		}
	}
	for dir := filepath.Dir(target); ; dir = filepath.Dir(dir) {
		info, err := os.Lstat(dir)
		if err == nil {
			if info.Mode()&fs.ModeSymlink != 0 || !info.IsDir() {
				return nil, fmt.Errorf("%s is not a directory, and a rename has to land inside it", dir)
			}
			return info, nil
		}
		if !errors.Is(err, fs.ErrNotExist) || dir == filepath.Dir(dir) {
			return nil, err
		}
	}
}

// initJournal loads or writes the run's planned journal before the first
// rename. An existing journal is the one preflight validated and is kept so its
// phases resume. A plan without homeMoves keeps the older rename path and needs
// no journal.
func (m *migration) initJournal() error {
	if m.env.Rehearsal || !journaled(m.p) {
		return nil
	}
	ref := journalFor(m.root, m.env.ConfigRoot, m.id)
	m.journalPath = ref.path
	expected, err := movesForPlan(m.p, m.env)
	if err != nil {
		return err
	}
	expected.Plan = m.st.Plan
	if len(expected.Entries) == 0 && expected.Link == nil {
		return nil
	}
	j, err := ref.load()
	if err != nil {
		return err
	}
	if j != nil && !journalFullyRolledBack(j) {
		if why := journalPlanProblem(j, expected, ref.path); why != "" {
			return errors.New(why)
		}
		if err := validateJournalAuxPaths(m.env, j, ref.path); err != nil {
			return err
		}
		m.journal = j
		return nil
	}
	if err := ref.save(expected); err != nil {
		return err
	}
	m.journal = expected
	return moveHook("planned", -1, JournalEntry{})
}

// executeMoves runs every journaled rename in order and then creates the ~/data
// link. A half-finished journal is resumed entry by entry; a target that is not
// in the journal is never touched. A plan without homeMoves runs the older
// contract, library and home-folder renames and touches no journal.
func (m *migration) executeMoves() error {
	if m.env.Rehearsal || m.p == nil {
		return nil
	}
	if !journaled(m.p) {
		if err := m.renameData(); err != nil {
			return err
		}
		return m.renameHome()
	}
	expected, err := movesForPlan(m.p, m.env)
	if err != nil {
		return err
	}
	if len(expected.Entries) == 0 && expected.Link == nil {
		return nil
	}
	if m.journal == nil {
		return errors.New("the move journal was not prepared before the first rename")
	}
	// The chosen root and data root are made after the confirm, before any
	// rename; every directory the migration makes is journaled for rollback.
	if len(m.p.HomeMoves) > 0 {
		if err := m.ensureMoveRoots(); err != nil {
			return err
		}
	}
	if err := m.runJournalEntries(); err != nil {
		return err
	}
	if m.journal.Link != nil {
		if err := m.createDataLink(); err != nil {
			return err
		}
	}
	return nil
}

// ensureMoveRoots makes <chosen> root:<gid> 0750 and an empty data root
// puid:pgid when absent, recording each directory made.
func (m *migration) ensureMoveRoots() error {
	if m.env.DataRoot == "" {
		return errors.New("homeMoves need the grant's storage.data.path, and this run names none")
	}
	gid := m.env.PGID
	if gid == 0 && m.p.Source != nil && m.p.Source.Owner != nil {
		gid = m.p.Source.Owner.GID
	}
	chosen := filepath.Dir(filepath.Clean(m.env.DataRoot))
	if _, err := os.Lstat(chosen); errors.Is(err, fs.ErrNotExist) {
		if _, err := settingsdirs.MakeUserRoot(chosen, gid); err != nil {
			return fmt.Errorf("create the chosen root %s: %w", chosen, err)
		}
		if err := m.addCreatedDirs([]string{chosen}); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("read %s: %w", chosen, err)
	}
	if _, err := os.Lstat(m.env.DataRoot); errors.Is(err, fs.ErrNotExist) {
		if _, err := settingsdirs.MakeRoot(m.env.DataRoot, m.env.PUID, m.env.PGID); err != nil {
			return fmt.Errorf("create the data root %s: %w", m.env.DataRoot, err)
		}
		if err := m.addCreatedDirs([]string{filepath.Clean(m.env.DataRoot)}); err != nil {
			return err
		}
	} else if err != nil {
		return fmt.Errorf("read %s: %w", m.env.DataRoot, err)
	}
	return nil
}

// saveMoveJournal writes the run's journal through the config root's handle.
func (m *migration) saveMoveJournal() error {
	return journalFor(m.root, m.env.ConfigRoot, m.id).save(m.journal)
}

// addCreatedDirs records directories the migration made in the journal, with
// an fsync, before the rename that needs them.
func (m *migration) addCreatedDirs(dirs []string) error {
	if len(dirs) == 0 {
		return nil
	}
	changed := false
	seen := map[string]bool{}
	for _, d := range m.journal.CreatedDirs {
		seen[d] = true
	}
	for _, d := range dirs {
		d = filepath.Clean(d)
		if seen[d] {
			continue
		}
		seen[d] = true
		m.journal.CreatedDirs = append(m.journal.CreatedDirs, d)
		changed = true
	}
	if !changed {
		return nil
	}
	return m.saveMoveJournal()
}

// runJournalEntries executes each entry in journal order, resuming what is
// pending and marking what is already done.
//
//nolint:gocognit // one loop over journal entries handling every move kind and phase.
func (m *migration) runJournalEntries() error {
	var data *safefs.Anchor
	defer func() {
		if data != nil {
			data.Close()
		}
	}()
	openData := func() (*safefs.Anchor, error) {
		if data != nil {
			return data, nil
		}
		a, err := safefs.OpenOwned(m.env.DataRoot, m.env.PUID)
		if err != nil {
			return nil, err
		}
		data = a
		return data, nil
	}
	if m.env.DataRoot != "" {
		if _, err := os.Lstat(m.env.DataRoot); err == nil {
			if _, err := openData(); err != nil {
				return err
			}
		}
	}
	entries := m.journal.Entries
	for i := range entries {
		e := &entries[i]
		fromInfo, fromExists, err := lstatAt(m.env, data, e.From)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", e.From, err)
		}
		toInfo, toExists, err := lstatAt(m.env, data, e.To)
		if err != nil {
			return fmt.Errorf("inspect %s: %w", e.To, err)
		}
		if fromExists && fromInfo.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("moves: journal entry %s names %s, which is a symbolic link: a journaled rename moves the directory itself", journalEntryLabel(*e), e.From)
		}
		if toExists && toInfo.Mode()&fs.ModeSymlink != 0 {
			return fmt.Errorf("moves: journal entry %s names %s, which is a symbolic link: a journaled rename moves the directory itself", journalEntryLabel(*e), e.To)
		}
		emptyTarget := false
		if fromExists && toExists && e.Kind != moveKindHome {
			emptyTarget, err = emptyMoveTarget(m.env, data, e)
			if err != nil {
				return fmt.Errorf("inspect target %s: %w", e.To, err)
			}
			if !emptyTarget {
				return fmt.Errorf("moves: journal entry %s has both %s and %s: apply does not overwrite either (journal %s)", journalEntryLabel(*e), e.From, e.To, m.journalPath)
			}
		}
		switch {
		case !fromExists && toExists:
			if e.Phase != journalDone {
				e.Phase = journalDone
				if err := m.saveMoveJournal(); err != nil {
					return err
				}
			}
			if err := m.recordMoveKey(e.Key); err != nil {
				return err
			}
			continue
		case !fromExists && !toExists && m.journal.removed(*e):
			if err := m.recordMoveKey(e.Key); err != nil {
				return err
			}
			continue
		case !fromExists && !toExists:
			return fmt.Errorf("moves: journal entry %s has neither %s nor %s: apply stops rather than guess what happened (journal %s)", journalEntryLabel(*e), e.From, e.To, m.journalPath)
		case fromExists && toExists && !emptyTarget:
			return fmt.Errorf("moves: journal entry %s has both %s and %s: apply does not overwrite either (journal %s)", journalEntryLabel(*e), e.From, e.To, m.journalPath)
		}
		// From exists, To is absent (or a box-made empty target): rename.
		switch e.Kind {
		case moveKindHome:
			if _, item := checkHomeMoveSource(e.From, e.To); item != "" {
				return errors.New(item)
			}
			toRel, ok := relUnder(m.env.DataRoot, e.To)
			if !ok || toRel == "." {
				return fmt.Errorf("moves: %s is not under the data root %s", e.To, m.env.DataRoot)
			}
			da, derr := openData()
			if derr != nil {
				return derr
			}
			created, cerr := ensureDataDirTracked(da, path.Dir(toRel), m.env.PUID, m.env.PGID)
			if cerr != nil {
				return cerr
			}
			if err := m.addCreatedDirs(created); err != nil {
				return err
			}
		case moveKindFolder:
			if e.To != "" && m.env.DataRoot != "" {
				toRel, ok := relUnder(m.env.DataRoot, e.To)
				if !ok || toRel == "." {
					return fmt.Errorf("moves: %s is not under the data root %s", e.To, m.env.DataRoot)
				}
				da, derr := openData()
				if derr != nil {
					return derr
				}
				created, cerr := ensureDataDirTracked(da, path.Dir(toRel), m.env.PUID, m.env.PGID)
				if cerr != nil {
					return cerr
				}
				if err := m.addCreatedDirs(created); err != nil {
					return err
				}
				if rootExists(da.Root(), toRel) {
					if err := removeEmptyTarget(da, toRel); err != nil {
						return err
					}
				}
			}
		case moveKindData, moveKindMedia:
			if m.env.DataRoot != "" {
				if toRel, ok := relUnder(m.env.DataRoot, e.To); ok && toRel != "." {
					da, derr := openData()
					if derr != nil {
						return derr
					}
					if rootExists(da.Root(), toRel) {
						if err := removeEmptyTarget(da, toRel); err != nil {
							return err
						}
					}
				}
			}
		default:
			return fmt.Errorf("moves: journal entry %s has unknown kind %q", journalEntryLabel(*e), e.Kind)
		}
		if err := m.renameAbs(e.From, e.To, data); err != nil {
			return fmt.Errorf("rename %s to %s: %w", e.From, e.To, err)
		}
		if err := moveHook("renamed", i, *e); err != nil {
			return err
		}
		e.Phase = journalDone
		if err := m.saveMoveJournal(); err != nil {
			return err
		}
		if err := moveHook("done", i, *e); err != nil {
			return err
		}
		if err := m.recordMoveKey(e.Key); err != nil {
			return err
		}
		m.res.Renamed = append(m.res.Renamed, displayMove(e, m.env))
		if e.Kind == moveKindMedia && m.env.DataRoot != "" {
			if fromRel, ok := relUnder(m.env.DataRoot, e.From); ok && fromRel != "." {
				parent := path.Dir(fromRel)
				toRel, _ := relUnder(m.env.DataRoot, e.To)
				if parent != "." && parent != path.Dir(toRel) {
					da, derr := openData()
					if derr != nil {
						return derr
					}
					if empty, eerr := rootEmptyDir(da.Root(), parent); eerr == nil && empty {
						m.journal.RemovedDirs = append(m.journal.RemovedDirs, da.Path(parent))
						if err := m.saveMoveJournal(); err != nil {
							return err
						}
						_ = da.Root().Remove(parent)
					}
				}
			}
		}
		if (e.Kind == moveKindHome || e.Kind == moveKindFolder) && m.env.DataRoot != "" {
			if toRel, ok := relUnder(m.env.DataRoot, e.To); ok && toRel != "." {
				da, derr := openData()
				if derr != nil {
					return derr
				}
				if note := ownerNoteOf(da, filepath.ToSlash(toRel), m.env.PUID, m.env.PGID); note != "" {
					m.res.Notes = append(m.res.Notes, note)
				}
			}
		}
	}
	return nil
}

// emptyMoveTarget reports whether a non-home entry's existing target is a
// box-made empty directory tree that the rename may remove.
func emptyMoveTarget(env Env, data *safefs.Anchor, e *JournalEntry) (bool, error) {
	if e.Kind == moveKindHome || data == nil || env.DataRoot == "" {
		return false, nil
	}
	rel, ok := relUnder(env.DataRoot, e.To)
	if !ok || rel == "." {
		return false, nil
	}
	return rootEmptyTree(data.Root(), filepath.ToSlash(rel))
}

// displayMove is one rename as Result.Renamed names it: contract and library
// renames as their plan pair, home moves and Syncthing folders as absolute
// from -> to paths.
func displayMove(e *JournalEntry, env Env) string {
	if e.Kind == moveKindData || e.Kind == moveKindMedia {
		if relTo, ok := relUnder(env.DataRoot, e.To); ok && e.Key != "" {
			return e.Key + " to " + relTo
		}
	}
	return e.From + " to " + e.To
}

// recordMoveKey records an entry in State.Renamed for compatibility with the
// per-step state older runs read. An empty key records nothing.
func (m *migration) recordMoveKey(key string) error {
	if key == "" || has(m.st.Renamed, key) {
		return nil
	}
	m.st.Renamed = append(m.st.Renamed, key)
	return saveState(m.root, m.name, m.st)
}

// renameAbs renames one absolute path to another through opened handles: the
// data root's anchor when a side is inside it, else an anchor on its parent.
func (m *migration) renameAbs(from, to string, data *safefs.Anchor) error {
	fromAnchor, fromRel, closeFrom, err := anchorForAbs(m.env, data, from)
	if err != nil {
		return err
	}
	defer closeFrom()
	toAnchor, toRel, closeTo, err := anchorForAbs(m.env, data, to)
	if err != nil {
		return err
	}
	defer closeTo()
	return renameBetweenPaths(fromAnchor, fromRel, toAnchor, toRel)
}

// anchorForAbs resolves an absolute path to an opened anchor and the name inside
// it: the data anchor for paths under the data root, else an anchor on the
// parent directory.
func anchorForAbs(env Env, data *safefs.Anchor, abs string) (*safefs.Anchor, string, func(), error) {
	abs = filepath.Clean(abs)
	if data != nil && env.DataRoot != "" {
		if rel, ok := relUnder(env.DataRoot, abs); ok && rel != "." {
			return data, filepath.ToSlash(rel), func() {}, nil
		}
	}
	anchor, err := safefs.OpenAnchor(filepath.Dir(abs))
	if err != nil {
		return nil, "", func() {}, err
	}
	return anchor, filepath.Base(abs), func() { anchor.Close() }, nil
}

// renameBetweenPaths renames one entry between two anchors, opening each side's
// parent inside its own handle: no side is ever named by a path a second time.
func renameBetweenPaths(from *safefs.Anchor, fromRel string, to *safefs.Anchor, toRel string) error {
	fromRel = filepath.ToSlash(fromRel)
	toRel = filepath.ToSlash(toRel)
	src, err := from.Root().Open(path.Dir(fromRel))
	if err != nil {
		return from.Err(path.Dir(fromRel), err)
	}
	defer src.Close()
	dst, err := to.Root().Open(path.Dir(toRel))
	if err != nil {
		return to.Err(path.Dir(toRel), err)
	}
	defer dst.Close()
	return unix.Renameat(int(src.Fd()), path.Base(fromRel), int(dst.Fd()), path.Base(toRel))
}

// ensureDataDirTracked makes the target's parent directories inside the data
// root and hands each one made to the seedbox's user, returning every host path
// it created so rollback removes only what the migration made.
func ensureDataDirTracked(data *safefs.Anchor, dir string, uid, gid int) ([]string, error) {
	dir = filepath.ToSlash(path.Clean(dir))
	if dir == "." || dir == "" || dir == "/" {
		return nil, nil
	}
	var created []string
	cur := ""
	for _, part := range strings.Split(dir, "/") {
		if part == "" || part == "." {
			continue
		}
		cur = path.Join(cur, part)
		if rootExists(data.Root(), cur) {
			if !rootIsDir(data.Root(), cur) {
				return created, fmt.Errorf("%s is not a directory, and a rename has to land inside it", data.Path(cur))
			}
			continue
		}
		if err := data.Root().Mkdir(cur, 0o755); err != nil {
			return created, fmt.Errorf("create %s: %w", data.Path(cur), data.Err(cur, err))
		}
		if err := data.Root().Chown(cur, uid, gid); err != nil {
			return created, fmt.Errorf("hand %s to the seedbox's user %d:%d: %w", data.Path(cur), uid, gid, data.Err(cur, err))
		}
		created = append(created, data.Path(cur))
	}
	return created, nil
}

// createDataLink makes ~/data -> the data root, journaled, owned by the
// seedbox's user, and never over anything already there.
func (m *migration) createDataLink() error {
	link := m.journal.Link
	anchor, err := safefs.OpenAnchor(filepath.Dir(link.Path))
	if err != nil {
		return fmt.Errorf("open the owner's home for the ~/data link %s: %w", link.Path, err)
	}
	defer anchor.Close()
	base := filepath.Base(link.Path)
	info, err := anchor.Root().Lstat(base)
	if err == nil {
		if info.Mode()&fs.ModeSymlink == 0 {
			return fmt.Errorf("%s appeared while this migration ran and is not a symbolic link: apply will not replace it", link.Path)
		}
		target, rerr := anchor.Root().Readlink(base)
		if rerr != nil {
			return fmt.Errorf("read %s: %w", link.Path, anchor.Err(base, rerr))
		}
		if path.Clean(target) != path.Clean(link.Target) {
			return fmt.Errorf("%s appeared pointing at %s, and the migration links it to %s", link.Path, target, link.Target)
		}
		if link.Phase != linkCreated {
			link.Phase = linkCreated
			link.Created = true
			if err := m.saveMoveJournal(); err != nil {
				return err
			}
		}
		return nil
	}
	if !errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("inspect %s: %w", link.Path, anchor.Err(base, err))
	}
	if link.Phase == linkCreated {
		return fmt.Errorf("%s is missing, and the migration journal records it created: restore it or roll back", link.Path)
	}
	dir, err := anchor.Root().Open(".")
	if err != nil {
		return fmt.Errorf("open %s: %w", filepath.Dir(link.Path), anchor.Err(".", err))
	}
	err = unix.Symlinkat(link.Target, int(dir.Fd()), base)
	dir.Close()
	if err != nil {
		return fmt.Errorf("create the ~/data link %s -> %s: %w", link.Path, link.Target, err)
	}
	if os.Geteuid() == 0 && (linkOwnerUID(m.env) != os.Geteuid() || linkOwnerGID(m.env) != os.Getegid()) {
		if err := anchor.Root().Lchown(base, linkOwnerUID(m.env), linkOwnerGID(m.env)); err != nil {
			return fmt.Errorf("hand %s to the seedbox's user %d:%d: %w", link.Path, linkOwnerUID(m.env), linkOwnerGID(m.env), anchor.Err(base, err))
		}
	}
	link.Phase = linkCreated
	link.Created = true
	if err := m.saveMoveJournal(); err != nil {
		return err
	}
	return moveHook("link", -1, JournalEntry{Kind: "link", From: link.Path, To: link.Target})
}

func linkOwnerUID(env Env) int { return env.PUID }
func linkOwnerGID(env Env) int { return env.PGID }

// shortDigest is a plan digest short enough for a message.
func shortDigest(d string) string {
	if len(d) > 12 {
		return d[:12]
	}
	return d
}
