package discover

// syncthing.go is what discovery reads off a Syncthing source's home: the image
// keeps its folders beside its config directory, so a folder's path is data the
// chart lays out under /data/sync, and the config the snapshot carries is the
// config directory alone.

import (
	"encoding/xml"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/plan"
)

// syncthingDir is the chart's directory for Syncthing's folders, under the data
// claim (charts/s5n/values.yaml, "The data contract").
const syncthingDir = "/data/sync"

// officialSyncthingHome is where the project's image keeps its home, which is its
// volume's root (Dockerfile:42,49 at v2.1.7 and at v1.27.12).
const officialSyncthingHome = "/var/syncthing"

// syncthingHome is where a source image keeps its home, which is what a stored
// folder path beginning ~ is relative to. The official image sets both HOME and
// STHOMEDIR (Dockerfile:49,55 at v2.1.7 and at v1.27.12); linuxserver sets HOME
// (Dockerfile:46 at master). Any other image is the container's own HOME, and a
// source that sets none has no home box can expand ~ with.
func syncthingHome(in *instance) string {
	repo, _, _ := splitImageRef(in.container.Image)
	switch {
	case repo == "syncthing/syncthing", strings.HasSuffix(repo, "/syncthing/syncthing"):
		return officialSyncthingHome
	case repo == "linuxserver/syncthing", strings.HasSuffix(repo, "/linuxserver/syncthing"):
		return "/config"
	}
	return strings.TrimSpace(in.container.Env["HOME"])
}

// homeRules is every directory a Syncthing folder uses directly under the source's
// home, as a rule onto the chart's sync directory: apply renames each one there
// after the source stops, because a rename is the only move that keeps a folder's
// own files where they are. A folder deeper than one directory maps through the
// top one's rule, and a directory no folder uses stays where it is, named in the
// report.
func (d *discovery) homeRules(in *instance) []plan.PathRule {
	if in.home == "" || in.homeHost == "" || in.kind == plan.Swizzin {
		return nil
	}
	home := path.Clean(in.home)
	// The image was run with the volume itself as its home: the config directory
	// is the home, and every folder in it is inside the config the snapshot
	// carries.
	if home == path.Clean(in.configMount) {
		return nil
	}
	stored, err := d.syncthingFolders(in)
	if err != nil {
		d.note("%s's config.xml could not be read for its folder paths (%v), so the directories it keeps in its home are left as they are", in.name, err)
		return nil
	}
	configTop := ""
	if rel, ok := trimDir(in.configMount, home); ok && rel != "" {
		configTop, _, _ = strings.Cut(rel, "/")
	}
	used := map[string]string{}
	var names []string
	for _, raw := range stored {
		full, ok := plan.ExpandHome(home, raw)
		if !ok {
			continue
		}
		rel, ok := trimDir(full, home)
		if !ok || rel == "" {
			continue
		}
		top, _, _ := strings.Cut(rel, "/")
		if !plainName(top) || top == configTop {
			continue
		}
		if _, seen := used[top]; !seen {
			names = append(names, top)
		}
		used[top] = raw
	}
	sort.Strings(names)
	rules := make([]plan.PathRule, 0, len(names))
	for _, top := range names {
		to := path.Join(syncthingDir, top)
		rules = append(rules, plan.PathRule{
			From: path.Join(home, top),
			To:   to,
			Why:  fmt.Sprintf("rewrite to %s: the folder stored as %s is a directory in the source's home, and the run renames it there", to, used[top]),
		})
	}
	d.noteHomeLeft(in, configTop, used)
	return rules
}

// syncthingFolders is every folder path a Syncthing config.xml stores, as the app
// wrote it: ~/<name>, an absolute path, or nothing at all.
func (d *discovery) syncthingFolders(in *instance) ([]string, error) {
	raw, ok, err := d.appConfig(in).file("config.xml")
	if err != nil || !ok {
		return nil, err
	}
	var conf struct {
		Folders []struct {
			Path string `xml:"path,attr"`
		} `xml:"folder"`
	}
	if err := xml.Unmarshal(raw, &conf); err != nil {
		return nil, err
	}
	out := make([]string, 0, len(conf.Folders))
	for _, f := range conf.Folders {
		if f.Path != "" {
			out = append(out, f.Path)
		}
	}
	return out, nil
}

// noteHomeLeft names every directory in the source's home that no folder uses: the
// run leaves it where it is, and only the report can say so.
func (d *discovery) noteHomeLeft(in *instance, configTop string, used map[string]string) {
	tree, err := d.opt.Config.Open(in.homeHost)
	if err != nil {
		d.note("%s's home %s could not be read (%v), so what is left in it is not listed", in.name, in.homeHost, err)
		return
	}
	defer tree.Close()
	entries, err := tree.ReadDir(".")
	if err != nil {
		d.note("%s's home %s could not be listed (%v), so what is left in it is not listed", in.name, in.homeHost, err)
		return
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() || e.Name() == configTop {
			continue
		}
		if _, ok := used[e.Name()]; ok {
			continue
		}
		names = append(names, e.Name())
	}
	sort.Strings(names)
	for _, name := range names {
		d.note("%s holds no folder, so it is left where it is", path.Join(in.homeHost, name))
	}
}

// plainName reports whether name is one directory name, never a path: a folder
// path is the app's own content, and a name that could climb out of the home is
// not one box renames.
func plainName(name string) bool {
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, `/\`)
}

// addRules is base with every rule of extra whose From no rule names yet: one
// container path is one directory, and a mount that already has a rule keeps it.
func addRules(base, extra []plan.PathRule) []plan.PathRule {
	seen := make(map[string]bool, len(base)+len(extra))
	for _, r := range base {
		seen[r.From] = true
	}
	for _, r := range extra {
		if seen[r.From] {
			continue
		}
		seen[r.From] = true
		base = append(base, r)
	}
	return base
}
