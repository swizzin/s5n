package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/setup"
)

// The app commands: `box install` and `box remove` turn an allowed app on and off
// in the user's values; `box allow` and `box disallow` change the grant root owns.
// Each ends in the same apply, so grant, values and release agree
// (docs/box.md, "The grant allows apps; values turns them on").
const (
	// applyAgain is the line a written-but-unapplied command prints.
	applyAgain = "box apply"

	installCmd  = "install"
	removeCmd   = "remove"
	allowCmd    = "allow"
	disallowCmd = "disallow"
)

// appFlags are every app command's flags: apply's, and the two the commands add.
type appFlags struct {
	*applyFlags
	instance *string
	purge    *bool
	plain    *bool
}

func addAppFlags(fs *flag.FlagSet, purge, takesInstance bool) *appFlags {
	o := &appFlags{applyFlags: addApplyFlags(fs)}
	o.plain = fs.Bool("plain", false, "ask with plain line prompts, not forms")
	if takesInstance {
		o.instance = fs.String("instance", "", "one instance of the app, by its suffix (e.g. 4k); empty means the app itself")
	}
	if purge {
		o.purge = fs.Bool("purge", false, "delete the app's config directory after the apply has taken it down")
	}
	return o
}

// appArgs reads the app first, then the flags after it, the way pinArgs does.
func appArgs(fs *flag.FlagSet, command string, args []string) (string, error) {
	if err := fs.Parse(args); err != nil {
		return "", err
	}
	rest := fs.Args()
	if len(rest) < 1 || strings.TrimSpace(rest[0]) == "" {
		return "", fmt.Errorf("box %s takes an app: box %s <app>", command, command)
	}
	app := rest[0]
	if err := fs.Parse(rest[1:]); err != nil {
		return "", err
	}
	if fs.NArg() != 0 {
		return "", fmt.Errorf("box %s takes no more arguments: %s", command, strings.Join(fs.Args(), " "))
	}
	return app, nil
}

// appTarget is one workload an app command names: the catalog app and, for an
// instance, its suffix.
type appTarget struct {
	App    string
	Suffix string
}

// Name is the workload's name, the way the chart and the login spell it.
func (t appTarget) Name() string {
	if t.Suffix == "" {
		return t.App
	}
	return t.App + "-" + t.Suffix
}

// target turns an app and an --instance value into one workload. `4k` and
// `sonarr-4k` both name sonarr's 4k instance.
func target(app, instance string) appTarget {
	instance = strings.TrimSpace(instance)
	if instance == "" || instance == app {
		return appTarget{App: app}
	}
	if suffix, ok := strings.CutPrefix(instance, app+"-"); ok {
		return appTarget{App: app, Suffix: suffix}
	}
	return appTarget{App: app, Suffix: instance}
}

// appFiles is the release, its catalog and the two files: what every app command
// reads before it writes.
type appFiles struct {
	sb    *seedbox.Seedbox
	chart release.Chart
	cat   *catalog.Catalog
	base  map[string]any
}

func loadAppFiles(ctx context.Context, o *appFlags, out say.Reporter, record string) (appFiles, error) {
	var f appFiles
	sb, err := seedbox.Load(*o.grantPath, *o.valuesPath)
	if err != nil {
		return f, err
	}
	kc, err := release.ResolveKubeconfig(*o.kubeconfig, os.Getenv("KUBECONFIG"), bootstrap.FilesystemRecords{Path: record})
	if err != nil {
		return f, err
	}
	pf := &pinFlags{applyFlags: o.applyFlags, record: &record}
	chart, err := installedChart(ctx, chartSource(out), kc, pf)
	if err != nil {
		return f, err
	}
	if len(chart.Catalog) == 0 {
		return f, fmt.Errorf("the release on chart %s ships no catalog, so box cannot name an app it carries", chart.Version)
	}
	cat, err := catalog.Parse(chart.Ref+"/"+catalog.FileName, chart.Catalog, chart.Values, chart.Schema)
	if err != nil {
		return f, err
	}
	sb.Groups = cat.AppGroups()
	base, err := seedbox.Base(seedbox.Chart{Values: chart.Values, Schema: chart.Schema})
	if err != nil {
		return f, err
	}
	f.sb, f.chart, f.cat, f.base = sb, chart, cat, base
	return f, nil
}

// resolveWord names the apps a word allows or disallows: an app, or a catalog
// group's apps.
func (f appFiles) resolveWord(word string) ([]string, error) {
	word = strings.TrimSpace(word)
	if _, ok := f.cat.App(word); ok {
		return []string{word}, nil
	}
	var apps []string
	for _, app := range f.cat.Apps() {
		if app.Group == word {
			apps = append(apps, app.Name)
		}
	}
	if len(apps) == 0 {
		return nil, fmt.Errorf("%q is neither an app nor a catalog group this release names", word)
	}
	return apps, nil
}

// allowWords is the grant's allow list as written.
func (f appFiles) allowWords() []string {
	apps, _ := f.sb.Grant.Map()["allow"].([]any)
	out := make([]string, 0, len(apps))
	for _, item := range apps {
		word, _ := item.(string)
		if strings.TrimSpace(word) != "" {
			out = append(out, strings.TrimSpace(word))
		}
	}
	return out
}

// grantedInstances is an app's instance suffixes in the grant.
func (f appFiles) grantedInstances(app string) map[string]bool {
	out := map[string]bool{}
	apps, _ := f.sb.Grant.Map()["apps"].(map[string]any)
	entry, _ := apps[app].(map[string]any)
	list, _ := entry["instances"].([]any)
	for _, raw := range list {
		inst, _ := raw.(map[string]any)
		suffix, _ := inst["suffix"].(string)
		out[suffix] = true
	}
	return out
}

// running is the workloads the effective values render for one app.
func (f appFiles) running(app string) []string {
	values, err := f.sb.Effective(seedbox.Chart{Values: f.chart.Values, Schema: f.chart.Schema})
	if err != nil {
		return nil
	}
	var out []string
	for _, inst := range seedbox.Instances(values) {
		if inst.App == app {
			out = append(out, inst.Name)
		}
	}
	return out
}

// setRun writes the instance names an app runs; the values' box-only key.
func (f appFiles) setRun(app string, names []string) error {
	sort.Strings(names)
	return f.sb.SetValue("apps."+app+"."+seedbox.ValuesRunKey, names)
}

// startsWithCheck refuses a user's run of a root-only command.
func requireRoot(command string) error {
	if os.Geteuid() != 0 {
		return fmt.Errorf("box %s changes the grant, which is root's: run it as root", command)
	}
	return nil
}

// runAppCommand is install and remove: one app's switch in the user's values, then
// the same apply `box apply` runs.
func runAppCommand(ctx context.Context, command string, args []string, install bool) {
	pathsInNode, args, err := takePathsInNode(args)
	if err != nil {
		fail(err)
	}
	fs := flag.NewFlagSet(command, flag.ExitOnError)
	if install {
		usageFor(fs, installHelp)
	} else {
		usageFor(fs, removeHelp)
	}
	o := addAppFlags(fs, !install, true)
	app, err := appArgs(fs, command, args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "box: %v\n", err)
		os.Exit(2)
	}
	o.pathsInNode = pathsInNode
	runAppOnce(ctx, o, target(app, *o.instance), install)
}

// runAppOnce is install or remove over one workload.
func runAppOnce(ctx context.Context, o *appFlags, t appTarget, install bool) {
	if *o.valuesPath == "" {
		fmt.Fprintln(os.Stderr, "box: no values file: pass --values")
		os.Exit(2)
	}
	out := newOutput(terminalSet(*o.plain), *o.yes, startupTheme(*o.valuesPath))
	defer out.Close()
	files, err := loadAppFiles(ctx, o, out, bootstrap.RecordPath)
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	allowed, err := files.sb.Allowed()
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	if !allowed.Has(t.App) {
		out.Error(fmt.Errorf("apps.%s is not allowed on this box: run `box allow %s` as root first", t.App, t.App))
		os.Exit(1)
	}
	if t.Suffix != "" && !files.grantedInstances(t.App)[t.Suffix] {
		out.Error(fmt.Errorf("%s is not an instance the grant holds: run `box allow %s --instance %s` as root first", t.Name(), t.App, t.Suffix))
		os.Exit(1)
	}
	edits := []seedbox.Edit{{Path: "apps." + t.App + ".enabled", Value: install}}
	names := files.running(t.App)
	if t.Suffix != "" {
		names = toggleName(names, t.Name(), install)
		edits = append(edits, seedbox.Edit{Path: "apps." + t.App + "." + seedbox.ValuesRunKey, Value: names})
	}
	if err := files.sb.SetValues(edits); err != nil {
		out.Error(err)
		os.Exit(1)
	}
	applyAndReport(ctx, o, out, files, []appTarget{t})
}

// toggleName adds or removes one workload from a list of names.
func toggleName(names []string, name string, add bool) []string {
	out := make([]string, 0, len(names)+1)
	found := false
	for _, got := range names {
		if got == name {
			found = true
			if !add {
				continue
			}
		}
		out = append(out, got)
	}
	if add && !found {
		out = append(out, name)
	}
	return out
}

// applyAndReport runs the apply every command ends in, then deletes the config
// directory when --purge asked for it and the app is off.
func applyAndReport(ctx context.Context, o *appFlags, out say.Reporter, files appFiles, targets []appTarget) {
	t := targets[0]
	res, err := applyRoot(ctx, o.applyFlags, bootstrap.RecordPath, setup.NetResolver{}, *o.yes, out, &files.chart)
	if err != nil {
		if errors.Is(err, release.ErrCancelled) {
			out.Rows([]say.Row{{Mark: say.MarkNeeds, Facts: []string{t.Name() + " is written and not applied"}, Command: applyAgain}})
			os.Exit(1)
		}
		out.Error(portRangeHint(err))
		os.Exit(1)
	}
	if res.Host != "" {
		out.Banner("seedbox ready", res.Host)
	}
	showAppPasswords(out, res)
	if o.purge == nil || !*o.purge {
		return
	}
	for _, target := range targets {
		if err := purgeConfig(ctx, out, files, target); err != nil {
			out.Error(err)
			os.Exit(1)
		}
	}
}

// purgeConfig deletes one workload's config directory through the config root's
// own handle, so a link in the path is refused rather than followed.
func purgeConfig(_ context.Context, out say.Reporter, files appFiles, t appTarget) error {
	vols, err := files.sb.Storage()
	if err != nil {
		return err
	}
	root := ""
	for _, v := range vols {
		if v.Kind == volumeConfig {
			root = v.Path
		}
	}
	if root == "" {
		return errors.New("the grant names no config path, so box has no directory to delete")
	}
	uid, _ := files.sb.Owner()
	at, err := safefs.OpenOwned(root, uid)
	if err != nil {
		return err
	}
	defer at.Close()
	names := []string{t.Name()}
	if t.Suffix == "" {
		// Every directory the workload could have: an app's own and each of its
		// instances, matched by name in the root box owns.
		entries, err := readDir(at, ".")
		if err != nil {
			return err
		}
		names = names[:0]
		for _, name := range entries {
			if name == t.App || strings.HasPrefix(name, t.App+"-") {
				names = append(names, name)
			}
		}
		if len(names) == 0 {
			names = []string{t.App}
		}
	}
	for _, name := range names {
		tree, err := safefs.Open(at, name)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return err
		}
		path := tree.Dir()
		if err := tree.Purge(); err != nil {
			tree.Close()
			return err
		}
		tree.Close()
		out.Rows([]say.Row{{Mark: say.MarkDone, Name: name, Facts: []string{"deleted " + path}}})
	}
	return nil
}

// readDir lists one directory inside an anchor, nothing outside it.
func readDir(a *safefs.Anchor, name string) ([]string, error) {
	dir, err := a.Root().Open(name)
	if err != nil {
		return nil, err
	}
	defer dir.Close()
	entries, err := dir.ReadDir(-1)
	if err != nil {
		return nil, err
	}
	out := make([]string, 0, len(entries))
	for _, entry := range entries {
		out = append(out, entry.Name())
	}
	return out, nil
}

// runAllowCommand is allow and disallow: the grant's allow list, its ports and,
// for allow, an instance entry; then the values and the apply.
func runAllowCommand(ctx context.Context, command string, args []string, allow bool) {
	pathsInNode, args, err := takePathsInNode(args)
	if err != nil {
		fail(err)
	}
	fs := flag.NewFlagSet(command, flag.ExitOnError)
	if allow {
		usageFor(fs, allowHelp)
	} else {
		usageFor(fs, disallowHelp)
	}
	o := addAppFlags(fs, !allow, allow)
	word, err := appArgs(fs, command, args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "box: %v\n", err)
		os.Exit(2)
	}
	o.pathsInNode = pathsInNode
	runAllowOnce(ctx, o, command, word, allow)
}

// runAllowOnce is allow or disallow over one app or group.
//
//nolint:gocognit // one command's reads, its grant edit, its values edit and its apply read best in order
func runAllowOnce(ctx context.Context, o *appFlags, command, word string, allow bool) {
	if err := requireRoot(command); err != nil {
		fmt.Fprintf(os.Stderr, "box: %v\n", err)
		os.Exit(1)
	}
	if *o.valuesPath == "" {
		fmt.Fprintln(os.Stderr, "box: no values file: pass --values")
		os.Exit(2)
	}
	out := newOutput(terminalSet(*o.plain), *o.yes, startupTheme(*o.valuesPath))
	defer out.Close()
	files, err := loadAppFiles(ctx, o, out, bootstrap.RecordPath)
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	apps, err := files.resolveWord(word)
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	words := files.allowWords()
	updated := allowAfter(words, word, apps, allow, files.cat)
	edits := []seedbox.Edit{{Path: "allow", Value: updated}}
	// The instance entry comes before the apply: root grants it, the user runs it.
	if allow && *o.instance != "" && len(apps) == 1 {
		t := target(apps[0], *o.instance)
		entry, err := files.instanceEntry(t)
		if err != nil {
			out.Error(err)
			os.Exit(1)
		}
		if entry != nil {
			index := len(files.grantedInstances(apps[0]))
			edits = append(edits, seedbox.Edit{Path: fmt.Sprintf("apps.%s.instances[%d]", apps[0], index), Value: entry})
		}
	}
	// Ports: allow picks one for every allowed app that declares one; disallow
	// deletes the ones its apps held.
	if allow {
		granted, err := allowedApps(files.cat, updated)
		if err != nil {
			out.Error(err)
			os.Exit(1)
		}
		ports, err := setup.AssignPorts(ctx, files.cat, files.chart.Schema, granted, files.sb.Grant.Map(), nodePorts(*o.kubeconfig), nil)
		if err != nil {
			out.Error(err)
			os.Exit(1)
		}
		for key, port := range ports {
			if portRecorded(files.sb.Grant.Map(), key) {
				continue
			}
			edits = append(edits, seedbox.Edit{Path: key, Value: port})
		}
	}
	if err := editGrant(files.sb, edits); err != nil {
		out.Error(err)
		os.Exit(1)
	}
	if !allow {
		for _, app := range apps {
			if err := removeAppPorts(files, app); err != nil {
				out.Error(err)
				os.Exit(1)
			}
			if err := files.sb.SetValue("apps."+app+".enabled", false); err != nil {
				out.Error(err)
				os.Exit(1)
			}
			if err := files.setRun(app, nil); err != nil {
				out.Error(err)
				os.Exit(1)
			}
		}
	}
	var targets []appTarget
	for _, app := range apps {
		targets = append(targets, appTarget{App: app})
	}
	applyAndReport(ctx, o, out, files, targets)
}

// allowedApps expands an allow list to app names for the port picker.
func allowedApps(cat *catalog.Catalog, words []string) ([]string, error) {
	var out []string
	for _, word := range words {
		if word == seedbox.All {
			return cat.Names(), nil
		}
		apps, err := groupOf(cat, word)
		if err != nil {
			return nil, err
		}
		out = append(out, apps...)
	}
	return out, nil
}

// allowAfter is the new allow list: a word added, or the named apps taken out of
// an expanded list, never a group that would widen what stays.
//
//nolint:gocognit // an allow list is five small cases: all, a group, an app, and the word itself
func allowAfter(words []string, word string, apps []string, allow bool, cat *catalog.Catalog) []string {
	remove := map[string]bool{}
	for _, app := range apps {
		remove[app] = true
	}
	if allow {
		for _, got := range words {
			if got == word || got == seedbox.All {
				return words
			}
		}
		return append(append([]string{}, words...), word)
	}
	var kept []string
	for _, got := range words {
		if got == seedbox.All {
			for _, name := range cat.Names() {
				if !remove[name] {
					kept = append(kept, name)
				}
			}
			continue
		}
		if got == word {
			continue
		}
		if groupApps, err := groupOf(cat, got); err == nil {
			for _, name := range groupApps {
				if !remove[name] {
					kept = append(kept, name)
				}
			}
			continue
		}
		if remove[got] {
			continue
		}
		kept = append(kept, got)
	}
	kept = dedupeWords(kept)
	if len(kept) == len(cat.Names()) {
		return []string{seedbox.All}
	}
	return kept
}

// groupOf is a group's apps; a word that is an app returns one app.
func groupOf(cat *catalog.Catalog, word string) ([]string, error) {
	if _, ok := cat.App(word); ok {
		return []string{word}, nil
	}
	var out []string
	for _, app := range cat.Apps() {
		if app.Group == word {
			out = append(out, app.Name)
		}
	}
	if len(out) == 0 {
		return nil, fmt.Errorf("%q names no app", word)
	}
	return out, nil
}

func dedupeWords(words []string) []string {
	seen := map[string]bool{}
	out := make([]string, 0, len(words))
	for _, word := range words {
		if !seen[word] {
			seen[word] = true
			out = append(out, word)
		}
	}
	return out
}

// instanceEntry is the grant entry an --instance adds, copied from the chart's
// default entry when it has one so a category matches what the release expects.
func (f appFiles) instanceEntry(t appTarget) (map[string]any, error) {
	if t.Suffix == "" {
		return nil, nil
	}
	apps, _ := f.base["apps"].(map[string]any)
	entry, _ := apps[t.App].(map[string]any)
	list, ok := entry["instances"].([]any)
	if !ok {
		return nil, fmt.Errorf("apps.%s takes no second instance, so there is nothing to allow for %q", t.App, t.Suffix)
	}
	hasCategory := false
	var template map[string]any
	for _, raw := range list {
		inst, _ := raw.(map[string]any)
		if _, ok := inst["category"]; ok {
			hasCategory = true
		}
		if suffix, _ := inst["suffix"].(string); suffix == t.Suffix {
			template = inst
		}
	}
	out := map[string]any{"suffix": t.Suffix}
	if template != nil {
		for k, v := range template {
			if k != "enabled" {
				out[k] = v
			}
		}
		return out, nil
	}
	if hasCategory {
		out["category"] = t.App + "-" + t.Suffix
	}
	return out, nil
}

// editGrant writes several grant keys in one save.
func editGrant(sb *seedbox.Seedbox, edits []seedbox.Edit) error {
	editor := sb.Grant.Editor()
	if err := editor.SetAll(edits); err != nil {
		return err
	}
	return editor.Save()
}

// removeAppPorts deletes every port key the catalog declares for one app.
func removeAppPorts(files appFiles, app string) error {
	for _, port := range files.cat.NodePorts() {
		if port.App != app {
			continue
		}
		if !portRecorded(files.sb.Grant.Map(), port.Key) {
			continue
		}
		if err := files.sb.DeleteGrant(port.Key); err != nil {
			return err
		}
	}
	return nil
}

// portRecorded reports whether the grant already holds a port at path.
func portRecorded(grant map[string]any, path string) bool {
	var cur any = grant
	for _, key := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return false
		}
		cur = m[key]
	}
	switch cur.(type) {
	case int, int64, float64:
		return true
	}
	return false
}

// fail prints a dev-flag parse error and stops, as every command does.
func fail(err error) {
	fmt.Fprintf(os.Stderr, "box: %v\n", err)
	os.Exit(2)
}
