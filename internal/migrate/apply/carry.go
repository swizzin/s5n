package apply

// carry.go is what a run stages of a config that is more than its state: the tree,
// or the state alone when the config root cannot hold it. The snapshot's copy is
// the read's decision in the plan; this is the other end, which may be a smaller
// filesystem. A run that finds no room carries less and says so, rather than
// failing after the install with an unusable snapshot.

import (
	"fmt"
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
		if d.Full && m.env.Bulk != nil && !m.env.Bulk.HoldsTree(name) {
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
				d.Full = false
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

// carrySize is the whole data's bytes, from the verifying pass when it can say.
func (m *migration) carrySize(name string) (int64, error) {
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
