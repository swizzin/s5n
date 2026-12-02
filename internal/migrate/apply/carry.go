package apply

// carry.go is what a run stages of a config that is more than its state: the tree,
// or the state alone when the config root cannot hold it. The snapshot's copy is
// the read's decision in the plan; this is the other end, which may be a smaller
// filesystem. A run that finds no room carries less and says so, rather than
// failing after the install with an unusable snapshot.

import (
	"fmt"
	"io/fs"
	"path"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/carry"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/space"
	"github.com/swizzin/s5n/internal/safefs"
)

// Bulk is what a snapshot holds beyond the extract the checks read: the artwork
// and thumbnails a full carry adds. A run stages it once, straight from the
// snapshot into the staging tree, and its numbers come from the verifying pass.
type Bulk interface {
	// HoldsTree reports whether the snapshot's copy of one instance is its whole
	HoldsTree(instance string) bool
	// Measure is what staging one instance writes at the config root, counted as
	// the snapshot was verified.
	Measure(instance string) (Staged, error)
	// Stage writes one instance's whole config into dst, a name inside the run's
	// config root, owned by uid:gid.
	Stage(instance string, config *safefs.Anchor, dst string, uid, gid int) (Staged, error)
}

// carryDecision is one app's carry for this run: whether its whole data is
// staged, and the sentence saying why it is not when the plan said it would be.
type carryDecision struct {
	Full bool
	// From is the directory this run copies the bulk from, when the snapshot left
	// it on this host; empty means the snapshot's bytes are all there is.
	From string
	// Short is the line with the numbers, empty when the run carries what the
	// plan says.
	Short string
}

// decideCarry settles every trimmed app's carry for this run from the plan and
// the room at the config root. It reads; it writes nothing.
func (m *migration) decideCarry() error {
	for _, name := range planApps(m.p) {
		catalogApp := CatalogApp(name, m.env.Catalog)
		_, trimmed := carry.For(catalogApp, true)
		if !trimmed {
			continue
		}
		app := m.p.Apps[name]
		d := carryDecision{Full: app.Carry == plan.CarryFull}
		if app.Carry == plan.CarryReference {
			// The tree is not in the snapshot: this run copies it from the host
			// that recorded it, or carries the state alone and says why.
			d.Full, d.From, d.Short = m.reference(name, catalogApp, app)
		}
		if d.Full && d.From == "" && m.env.Bulk != nil && !m.env.Bulk.HoldsTree(name) {
			// A hand-edited plan claiming whole data over a state snapshot: the run
			// stages the state and says what the bytes are.
			d.Full = false
		}
		if d.Full {
			size, err := m.carrySize(name)
			if err != nil {
				return err
			}
			free, err := m.freeAt(m.env.ConfigRoot)
			if err != nil {
				return fmt.Errorf("apps.%s: the room its whole data needs at %s: %w", name, m.env.ConfigRoot, err)
			}
			// One copy: the staging tree is what moves into place. Bytes already
			// extracted beside it are spent, so the remaining room is asked.
			if v := space.Choose(size, []space.Place{{Path: m.env.ConfigRoot, Free: free}}); !v.Fits() {
				d.Full, d.From = false, ""
				state, _ := carry.For(catalogApp, false)
				d.Short = fmt.Sprintf("%s: its whole data needs %s and %s is free at %s; carrying its state instead, so %s",
					name, space.Human(v.Need), space.Human(v.Short.Free), v.Short.Path, state.Rebuild)
			}
		}
		if m.carry == nil {
			m.carry = map[string]carryDecision{}
		}
		m.carry[name] = d
	}
	return nil
}

// reference resolves the tree a snapshot recorded on the host it read: it is used
// when this is that host, the path still holds a Plex home, and the tree is the one
// walked. Anything else carries the state alone with a row saying what was missing,
// because a stale directory at the same path is another tree.
func (m *migration) reference(name, app string, planned plan.App) (full bool, from, short string) {
	rec, scope := planned.Bulk, mustScope(app, false)
	if rec == nil {
		return false, "", fmt.Sprintf("%s: the plan says its whole data stayed on the host that read it, and records no tree; carrying its state alone, so %s", name, scope.Rebuild)
	}
	fall := func(why string) string {
		return fmt.Sprintf("%s: %s; carrying its state alone, so %s", name, why, scope.Rebuild)
	}
	// The identity first: a directory at the same path on another machine is
	// another tree, whatever it holds.
	recorded := ""
	if m.p.Source != nil {
		recorded = m.p.Source.MachineID
	}
	switch {
	case recorded == "":
		return false, "", fall(fmt.Sprintf("the snapshot does not name the host it left its whole data on, and %s could be another machine's", rec.Path))
	case m.env.HostID == "":
		return false, "", fall(fmt.Sprintf("this host has no machine-id to match the record at %s against", rec.Path))
	case recorded != m.env.HostID:
		return false, "", fall(fmt.Sprintf("the snapshot left its whole data at %s on another host", rec.Path))
	}
	tree, err := carry.Bulk(app, rec.Path)
	switch {
	case err != nil && !isDir(rec.Path):
		return false, "", fall(fmt.Sprintf("%s is gone, and the snapshot left its whole data there", rec.Path))
	case err != nil:
		return false, "", fall(fmt.Sprintf("%s is not the tree the snapshot recorded: %v", rec.Path, err))
	}
	if !tree.Same(carry.Tree{Files: rec.Files, Bytes: rec.Bytes, Fingerprint: rec.Fingerprint}) {
		return false, "", fall(fmt.Sprintf("%s is not the tree the snapshot recorded: %s in %d files then, %s in %d now",
			rec.Path, space.Human(rec.Bytes), rec.Files, space.Human(tree.Bytes), tree.Files))
	}
	return true, rec.Path, ""
}

// mustScope is an app's scope for a carry the caller has already checked.
func mustScope(app string, full bool) carry.Scope {
	scope, _ := carry.For(app, full)
	return scope
}

// carrySize is the whole data's bytes, from the verifying pass when it can say.
func (m *migration) carrySize(name string) (int64, error) {
	if app := m.p.Apps[name]; app.Carry == plan.CarryReference && app.Bulk != nil {
		// The record's numbers, and the state the snapshot carries that lands
		// beside the copy: the tree is not in the snapshot to be counted.
		staged, err := m.referenceSize(name)
		if err != nil {
			return 0, err
		}
		return staged.Bytes, nil
	}
	if m.env.Bulk != nil {
		staged, err := m.env.Bulk.Measure(name)
		if err != nil {
			return 0, fmt.Errorf("apps.%s: the plan carries its whole data, and this run cannot size the snapshot's copy of it: %w", name, err)
		}
		return staged.Bytes, nil
	}
	dir := filepath.Join(m.env.Configs, name)
	size, err := carry.Size(CatalogApp(name, m.env.Catalog), dir)
	if err != nil {
		return 0, fmt.Errorf("apps.%s: the plan carries its whole data, and this run cannot size %s: %w", name, dir, err)
	}
	return size, nil
}

// referenceSize is what a copy by reference writes at the config root: the tree the
// snapshot recorded, and the state it carries that lands beside it.
func (m *migration) referenceSize(name string) (Staged, error) {
	rec := m.p.Apps[name].Bulk
	staged := Staged{App: name, Files: rec.Files, Bytes: rec.Bytes}
	if m.env.Bulk == nil {
		return staged, nil
	}
	state, err := m.env.Bulk.Measure(name)
	if err != nil {
		return Staged{}, fmt.Errorf("apps.%s: the plan copies its whole data from this host, and this run cannot size the state the snapshot carries: %w", name, err)
	}
	staged.Files += state.Files
	staged.Bytes += state.Bytes
	return staged, nil
}

// carryOf is one app's carry, defaulting to the plan's answer for an app
// decideCarry did not look at (every app whose config is its state).
func (m *migration) carryOf(name string) carryDecision {
	if d, ok := m.carry[name]; ok {
		return d
	}
	return carryDecision{Full: m.p.Apps[name].Carry == plan.CarryFull}
}

// freeAt is how much room a filesystem has, through the caller's answer when it
// gave one.
func (m *migration) freeAt(path string) (int64, error) {
	disk := m.env.Disk
	if disk == nil {
		disk = space.Real{}
	}
	return disk.Free(path)
}

// carried is what an app's config holds after staging, following the bytes written
// rather than the plan: tree when it lands, state when not.
func (m *migration) carried(name string) (note, phrase string) {
	if d := m.carryOf(name); d.From != "" && m.p.Apps[name].Bulk != nil {
		rec := m.p.Apps[name].Bulk
		return appText(name, carry.CopiedNote(m.appOf(name), d.From, rec.Bytes)), carry.RefSummary(d.From, rec.Bytes)
	}
	scope, ok := carry.For(m.appOf(name), m.carryOf(name).Full)
	if !ok {
		return "", ""
	}
	return appText(name, scope.Note), scope.Summary
}

// appText is one line of a report with the instance it belongs to taken off:
func appText(name, line string) string {
	return strings.TrimSpace(strings.TrimPrefix(line, name+": "))
}

// appOf is an instance's catalog app.
func (m *migration) appOf(name string) string { return CatalogApp(name, m.env.Catalog) }

// stageState stages an app's config as this run's carry says: the tree, or the
// files its scope names under the app's home.
func stageState(config *safefs.Anchor, dst, src, app string, scope carry.Scope, uid, gid int) (Staged, error) {
	if len(scope.Files) == 0 {
		return copyTree(config, dst, src, uid, gid)
	}
	return copyFiles(config, dst, src, stateNames(app, src, scope), uid, gid)
}

// stageFromSource stages an app's whole data as a snapshot that left it on this host
// says: the state out of the snapshot, then the tree the snapshot did not carry,
// streamed file by file from the directory the read recorded. The source is read and
// never written, because it is the way back.
func stageFromSource(config *safefs.Anchor, dst, src, from, app string, uid, gid int) (Staged, error) {
	state, err := stageState(config, dst, src, app, mustScope(app, false), uid, gid)
	if err != nil {
		return Staged{}, err
	}
	bulk, err := copyLeftover(config, dst, from, app, uid, gid)
	if err != nil {
		return Staged{}, err
	}
	return Staged{Files: state.Files + bulk.Files, Bytes: state.Bytes + bulk.Bytes}, nil
}

// copyLeftover copies what the snapshot left at from into dst, the tree the state
// already made: the directories the app rebuilds and the state itself are left out,
// so nothing the snapshot carries is copied over itself.
func copyLeftover(config *safefs.Anchor, dst, from, app string, uid, gid int) (Staged, error) {
	left, err := carry.Leftover(app, from)
	if err != nil {
		return Staged{}, err
	}
	c, err := openCopier(config, dst, from, uid, gid, true, true)
	if err != nil {
		return Staged{}, err
	}
	defer c.close()
	c.left = &left
	if err := fs.WalkDir(c.src.Root().FS(), ".", c.entry); err != nil {
		return c.st, err
	}
	if err := c.handOff(); err != nil {
		return c.st, err
	}
	return c.st, nil
}

// measureState is stageState counted without a copy.
func measureState(config *safefs.Anchor, dst, src, app string, scope carry.Scope) (Staged, error) {
	if len(scope.Files) == 0 {
		return measureTree(config, dst, src)
	}
	return measureFiles(config, dst, src, stateNames(app, src, scope))
}

// stateNames is a scope's files under the app's home, relative to its config
// directory.
func stateNames(app, dir string, scope carry.Scope) []string {
	home := homeRelative(app, dir, scope.Sub)
	names := make([]string, len(scope.Files))
	for i, f := range scope.Files {
		names[i] = path.Join(home, f.Path)
	}
	return names
}

// homeRelative is the app's home inside its config directory, empty for the root.
func homeRelative(app, dir, sub string) string {
	if home, err := carry.Home(app, dir); err == nil {
		return filepath.ToSlash(home)
	}
	return sub
}
