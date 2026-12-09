// Package syncthing rewrites the config.xml of a Syncthing source so the box it
// becomes is the same device: cert.pem and key.pem travel with the copied home,
// every folder keeps its id and its devices while its path moves through the
// plan, and the source's GUI login goes. Listen addresses, the announce and NAT
// switches and the GUI address are left: the chart's init writes them on every
// start (internal/stconf).
package syncthing

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/stconf"
)

func init() { rewrite.Register("syncthing", rewriter{}) }

// configName is the source's whole state beside its identity files.
const configName = "config.xml"

// identity are the two files that make the device: without them every peer sees a
// new device and has to accept it again.
var identity = []string{"cert.pem", "key.pem"}

type rewriter struct{}

func (rewriter) Check(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	return run(ctx, in, false)
}

func (rewriter) Write(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	return run(ctx, in, true)
}

// run is both passes, so the two reports stay identical.
func run(ctx context.Context, in rewrite.Input, write bool) (rewrite.Report, error) {
	rep := rewrite.Report{App: in.App}
	if err := ctx.Err(); err != nil {
		return rep, err
	}
	path := filepath.Join(in.Dir, configName)
	raw, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			rep.Notes = append(rep.Notes,
				configName+" is not in the staged config, so the chart's init writes a fresh one and this box is a new device")
			return rep, nil
		}
		return rep, fmt.Errorf("syncthing: %w", err)
	}
	if err := checkIdentity(in.Dir); err != nil {
		return rep, err
	}

	counts := map[[2]string]int{}
	note := func(where, what string) { counts[[2]string{where, what}]++ }
	loginDropped := false
	var homeGap error
	out, changed, err := stconf.Edit(raw, func(root *stconf.Element) {
		homeGap = rewriteFolders(in, root, &rep, note)
		loginDropped = rewriteGUI(root, note)
		rep.Left = append(rep.Left, leftByTheChart(root)...)
	})
	if err != nil {
		return rep, fmt.Errorf("syncthing: %s: %w", configName, err)
	}
	if homeGap != nil {
		return rep, fmt.Errorf("syncthing: %w", homeGap)
	}
	for key, n := range counts {
		rep.Changes = append(rep.Changes, rewrite.Change{File: configName, Where: key[0], What: key[1], Count: n})
	}
	sort.Slice(rep.Changes, func(i, j int) bool {
		if rep.Changes[i].Where != rep.Changes[j].Where {
			return rep.Changes[i].Where < rep.Changes[j].Where
		}
		return rep.Changes[i].What < rep.Changes[j].What
	})
	if loginDropped {
		rep.Notes = append(rep.Notes, "its own login is switched off; you sign in through the box")
	}

	if write && rep.Blocked() {
		return rep, fmt.Errorf("syncthing: the plan does not settle every folder path; nothing was written")
	}
	if !write || !changed {
		return rep, nil
	}
	info, err := os.Stat(path)
	if err != nil {
		return rep, fmt.Errorf("syncthing: %w", err)
	}
	if err := atomicfile.Write(path, out, info.Mode()); err != nil {
		return rep, fmt.Errorf("syncthing: %w", err)
	}
	return rep, nil
}

// checkIdentity is the one thing a copied home cannot be migrated without: a
// device's own certificate and key.
func checkIdentity(dir string) error {
	var missing []string
	for _, name := range identity {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			if errors.Is(err, fs.ErrNotExist) {
				missing = append(missing, name)
				continue
			}
			return fmt.Errorf("syncthing: %w", err)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("syncthing: %s is not in the staged config, so the box would be a new device and every peer would have to pair again", strings.Join(missing, " and "))
	}
	return nil
}

// rewriteFolders moves every stored folder path through the plan; a path no rule
// covers is a gap for the operator, since a folder is live state rather than a
// setting a default can stand in for. A path written from the image's home is
// expanded first and written absolute: box's own filesystem has no such home.
func rewriteFolders(in rewrite.Input, root *stconf.Element, rep *rewrite.Report, note func(where, what string)) error {
	home := ""
	if in.Plan != nil {
		home = in.Plan.Apps[in.App].Home
	}
	for _, folder := range root.Children("folder") {
		stored, ok := folder.Attr("path")
		if !ok || stored == "" {
			continue
		}
		expanded, ok := plan.ExpandHome(home, stored)
		if !ok {
			return fmt.Errorf("%s stores its path as %s, and the source image sets no HOME for box to expand it with: name the folder by the directory the app saw", folderWhere(folder), stored)
		}
		moved, covered := settle(in, expanded)
		if !covered {
			rep.Uncovered = append(rep.Uncovered, plan.Uncovered{
				App: in.App, File: configName, Key: folderWhere(folder) + "/path", Path: expanded,
			})
			continue
		}
		if moved == stored {
			continue
		}
		folder.SetAttr("path", moved)
		note(folderWhere(folder)+"/path", "path")
	}
	return nil
}

// settle is a stored folder path through the plan. A path already under a rule's
// target is the box's own: a Write that runs after another over the same staged
// copy reads the target it wrote, and that is not a gap.
func settle(in rewrite.Input, stored string) (string, bool) {
	if moved, ok := in.Plan.Rewrite(in.App, stored); ok {
		return moved, true
	}
	for _, rule := range in.Plan.Apps[in.App].Paths {
		if stored == rule.To || strings.HasPrefix(stored, rule.To+"/") {
			return stored, true
		}
	}
	return stored, false
}

// folderWhere names one folder in the report by its id, which is what Syncthing
// keys a folder by; the id never changes, so two folders stay apart.
func folderWhere(folder *stconf.Element) string {
	if id, ok := folder.Attr("id"); ok && id != "" {
		return "folder[" + id + "]"
	}
	return "folder"
}

// rewriteGUI drops the GUI's own login: the box's login is the login and the
// route speaks plain HTTP to the pod. The API key stays, since the app's own
// clients hold it. It reports whether a login was removed.
func rewriteGUI(root *stconf.Element, note func(where, what string)) bool {
	gui := root.Child("gui")
	if gui == nil {
		return false
	}
	dropped := false
	// An absent tls attribute is false already; a true one makes the route's plain
	// HTTP answer nothing.
	if tls, ok := gui.Attr("tls"); ok && !strings.EqualFold(tls, "false") {
		gui.SetAttr("tls", "false")
		note("gui/tls", "TLS")
	}
	// authMode is a login of its own even with no user: LDAP stays on when only
	// the user and password go.
	for _, name := range []string{"user", "password", "authMode"} {
		if child := gui.Child(name); child != nil {
			child.Remove()
			note("gui/"+name, "own login")
			dropped = true
		}
	}
	return dropped
}

// leftByTheChart is every value the chart's init owns and writes at each start, so
// the source's is not carried: the report says so instead of a silent difference.
func leftByTheChart(root *stconf.Element) []rewrite.Left {
	var out []rewrite.Left
	add := func(where, value, why, detail string) {
		out = append(out, rewrite.Left{File: configName, Where: where, What: value, Why: why, Detail: detail})
	}
	if opts := root.Child("options"); opts != nil {
		for _, listen := range opts.Children("listenAddress") {
			add("options/listenAddress", listen.Text(),
				"the chart's own start writes the box's sync port every time",
				fmt.Sprintf("%s is where peers dial this box, and the chart's init writes tcp:// and quic:// on the box's sync port at every start: a peer that dials a fixed address is pointed at the port the run kept or picked, which the install names", listen.Text()))
		}
		for _, name := range []string{"localAnnounceEnabled", "natEnabled", "startBrowser"} {
			if child := opts.Child(name); child != nil {
				add("options/"+name, child.Text(),
					"the chart's own start switches it off every time",
					fmt.Sprintf("%s is %s in the source; the chart's init writes false, because the box is one pod behind one Service and a browser to open has no display", name, child.Text()))
			}
		}
	}
	if gui := root.Child("gui"); gui != nil {
		if address := gui.Child("address"); address != nil {
			add("gui/address", address.Text(),
				"the chart's own start writes the box's GUI port every time",
				fmt.Sprintf("the GUI answered on %s at the source; the chart's init writes the box's GUI port at every start, so the route reaches it there", address.Text()))
		}
	}
	if def := root.Child("defaults"); def != nil {
		if folder := def.Child("folder"); folder != nil {
			if stored, ok := folder.Attr("path"); ok && stored != "" {
				add("defaults/folder@path", stored,
					"the chart's own start puts a new folder under /data/sync",
					"a folder added on the box starts at /data/sync; the source's default is not carried, and every existing folder keeps its own path that the run rewrote")
			}
		}
	}
	return out
}
