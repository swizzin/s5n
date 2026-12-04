package release

import (
	"errors"

	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/settingsdirs"
)

// configDirs is apply's host work outside the release: one settings directory per
// enabled instance under the config path, and what this run makes or gives back.
type configDirs struct {
	host settingsdirs.Host
	root string
	plan settingsdirs.Plan
	uid  int
	gid  int
}

// planConfigDirs reads every enabled instance's settings directory on the host.
// What the read names is a write the run shows before its question: a missing
// directory -- a kubelet that creates it makes it root-owned -- and one whose owner
// is not the box's ids, which is what an older install left behind (docs/box.md,
// "apply and update"). The list and the write are configure's rules, so both
// commands agree on which directories there are and who owns them.
func planConfigDirs(opts Options, values map[string]any, vols []seedbox.Volume) (configDirs, error) {
	var dirs configDirs
	root := configRoot(vols)
	// --paths-in-node skips the host stat, so it skips this too: the e2e's paths
	// are inside a node the test cannot reach.
	if opts.PathsInNode || root == "" {
		return dirs, nil
	}
	if opts.Dirs == nil {
		return dirs, errors.New("no host: apply gives each enabled instance a settings directory of its own")
	}
	uid, gid, err := BoxOwner(values)
	if err != nil {
		return dirs, err
	}
	dirs = configDirs{host: opts.Dirs, root: root, uid: uid, gid: gid}
	paths := settingsdirs.SettingsDirs(root, EnabledApps(values), values)
	dirs.plan, err = settingsdirs.Read(opts.Dirs, paths, uid, gid)
	if err != nil {
		return dirs, err
	}
	return dirs, nil
}

// ensure does the plan the screen showed, through the one implementation: every name
// is resolved from a handle on the config path, which the box's owner can write. It
// is called after the confirm and before any cluster write, so a refusal leaves the
// cluster as it was; a directory left by a later failure is harmless, unlike a
// volume.
func (d configDirs) ensure() (created, given []string, err error) {
	if !d.plan.Work() {
		return nil, nil, nil
	}
	return d.host.Own(d.root, d.plan, d.uid, d.gid)
}

// BoxOwner is the uid:gid every file on the box belongs to, from the merged values:
// the grant owns it and the schema requires it. A pod box runs in the namespace runs
// as it too, or the ids policy refuses the pod.
func BoxOwner(values map[string]any) (int, int, error) {
	uid, uok := numberAt(values, "global.puid")
	gid, gok := numberAt(values, "global.pgid")
	if !uok || !gok {
		return 0, 0, errors.New("values.global.puid and values.global.pgid are missing, and every directory box makes is owned by them")
	}
	return uid, gid, nil
}

// numberAt reads one dotted values path as an integer; YAML's and JSON's integers
// are one, the way box compares them elsewhere.
func numberAt(values map[string]any, path string) (int, bool) {
	v, ok := valueAt(values, path)
	if !ok {
		return 0, false
	}
	switch n := v.(type) {
	case int:
		return n, true
	case int64:
		return int(n), true
	case float64:
		return int(n), true
	}
	return 0, false
}
