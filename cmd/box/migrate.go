package main

// migrate.go is `box migrate`: the read half and the dispatch. `discover` reads
// an install box did not make and writes a snapshot -- plan, manifests, report,
// and a rehearsal's config trees -- changing nothing. A snapshot is one archive
// (internal/archive, internal/migrate/bundle) in /var/lib/s5n/migrate/, named
// for its time and mode; a survey holds no configs, so a rehearsal or final
// snapshot is the one that carries them (docs/box.md, "migrate").

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"time"

	"go.yaml.in/yaml/v3" // only cmd/box may import it (AGENTS.md): the plan is a YAML file and cmd/s5n stays stdlib-only

	"github.com/swizzin/s5n/internal/archive"
	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/migrate/apply"
	"github.com/swizzin/s5n/internal/migrate/bundle"
	"github.com/swizzin/s5n/internal/migrate/carry"
	"github.com/swizzin/s5n/internal/migrate/discover"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/report"
	"github.com/swizzin/s5n/internal/migrate/space"
	"github.com/swizzin/s5n/internal/migrate/work"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/setup"
)

// The command names, spelled once.
const (
	migrateCmd         = "migrate"
	configureCmd       = "configure"
	migrateDiscoverCmd = "discover"
	migrateCutoverCmd  = "cutover"
	migrateApplyCmd    = "apply"
)

func runMigrate(ctx context.Context, args []string) {
	if len(args) == 0 {
		fmt.Fprint(os.Stderr, migrateUsage)
		os.Exit(2)
	}
	if isHelpCommand(args[0]) {
		if len(args) > 1 {
			// `box migrate help <command>` is `box migrate <command> -h`.
			os.Args = []string{os.Args[0], migrateCmd, args[1], "-h"}
			runMigrate(ctx, os.Args[2:])
			return
		}
		fmt.Print(migrateUsage)
		return
	}
	switch args[0] {
	case migrateDiscoverCmd:
		runMigrateDiscover(ctx, args[1:])
	case migrateCutoverCmd:
		runMigrateCutover(ctx, args[1:])
	case migrateApplyCmd:
		runMigrateApply(ctx, args[1:])
	default:
		usageError(fmt.Errorf("migrate has no command %q", args[0]), migrateUsage)
	}
}

// namespaces is a repeatable --namespace.
type namespaces []string

func (n *namespaces) String() string { return strings.Join(*n, ",") }

func (n *namespaces) Set(v string) error {
	v = strings.TrimSpace(v)
	if v == "" {
		return errors.New("an empty namespace: name one, or leave --namespace out for every namespace")
	}
	*n = append(*n, v)
	return nil
}

// discoverOptions is what discover and cutover share to read one source.
type discoverOptions struct {
	// Out is the snapshot file; empty means bundle.Dir with a name from mode
	// and time.
	Out        string
	FromDir    string
	Kubeconfig string
	Namespaces []string
	Root       string
	// DataPath is --data-path: the source's data root, which a source running no
	// download client has nothing to anchor (discover.Options.DataPath).
	DataPath string
	// Source is --source: kubernetes, swizzin, or auto (swizzin when --root
	// holds swizzin locks and no Kubernetes source is named).
	Source string
	// chart is the release this run installs: its blessed variants map source
	// images. cutover points it at its apply's flags, so both name one release.
	chart *chartFlags
	// Charts is where that release comes from; nil is the published repository.
	Charts release.ChartSource
	// Rehearsal copies configs in and may only be applied locked.
	Rehearsal bool
	// Box is the writing version, as the manifest records it.
	Box string
	// Now is the clock behind the name and manifest; nil is time.Now.
	Now func() time.Time
	// ValuesPath is the values this read is for: its categories are the ones the
	// release renders. Empty is the chart's own values.
	ValuesPath string
	// Prompt asks the defaults Settle took; nil takes them all and says so.
	Prompt setup.Prompter
	// Plain is --plain: line prompts even on a terminal.
	Plain bool
	// Minimal carries each media server's state alone; it rebuilds the rest.
	Minimal bool
	// PlexMinimal is the old name for Minimal, kept for one release.
	PlexMinimal bool
	// Export carries everything in the snapshot, for one applied on another
	// machine; the default leaves a media server's bulk on this host.
	Export bool
	// HostID is this host's machine-id, which a snapshot records beside whatever
	// it leaves here; empty is a host box cannot name.
	HostID string
	// TargetConfig is this host's seedbox config path: a same-host cutover
	// writes two copies on one filesystem. Empty when there is no box to ask.
	TargetConfig string
	// Disk and CarrySize answer the room questions; nil uses the real ones.
	Disk      space.Disk
	CarrySize func(instance, dir string) (int64, error)
	// Work is the private directory for database copies, beside the snapshot
	// (internal/migrate/work): a source's config can be gigabytes.
	Work string
}

func (o discoverOptions) clock() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// addDiscoverFlags registers the shared read flags and returns the namespaces.
func addDiscoverFlags(fs *flag.FlagSet, o *discoverOptions, outUsage string) *namespaces {
	fs.StringVar(&o.Out, "out", "", outUsage)
	fs.StringVar(&o.FromDir, "from-dir", "", "read saved manifests from this directory instead of a cluster")
	fs.StringVar(&o.Kubeconfig, "kubeconfig", "", "the source cluster's kubeconfig; no other is tried")
	fs.StringVar(&o.Root, "root", "/", "read the apps' config directories under this root (default: /)")
	fs.StringVar(&o.DataPath, "data-path", "", "the source's data root, for a source running no download client (default: asked)")
	fs.StringVar(&o.Source, "source", "auto", "the source platform: kubernetes or swizzin (default: auto, detects both and refuses if both are present)")
	fs.BoolVar(&o.Minimal, "minimal", false, "carry only each media server's state; it rebuilds the rest")
	fs.BoolVar(&o.PlexMinimal, "plex-minimal", false, "the old name for --minimal")
	var ns namespaces
	fs.Var(&ns, "namespace", "read only this namespace (repeatable; default: every namespace)")
	return &ns
}

// dataRootAsker is the question a read with no download client asks, or nil when
// there is no terminal: an unattended run refuses and names --data-path.
func (o discoverOptions) dataRootAsker() func(string) (string, error) {
	if o.Prompt == nil {
		return nil
	}
	return func(fallback string) (string, error) {
		return o.Prompt.Input(setup.Input{
			Key:      "migrate.data-path",
			Prompt:   "the source's data root?",
			Help:     "the directory its downloads and its library are under; box adopts it as the seedbox's data path",
			Default:  fallback,
			Validate: dataRootAnswer,
		})
	}
}

// dataRootAnswer is the question's rule: one absolute directory, which is the
// most box can check before discovery reads the tree.
func dataRootAnswer(answer string) error {
	answer = strings.TrimSpace(answer)
	if answer == "" {
		return errors.New("box needs the directory the source's data is under")
	}
	if !filepath.IsAbs(answer) {
		return fmt.Errorf("%s is not an absolute path", answer)
	}
	return nil
}

func runMigrateDiscover(ctx context.Context, args []string) {
	fs := flag.NewFlagSet("migrate discover", flag.ExitOnError)
	usageFor(fs, migrateDiscoverHelp)
	o := discoverOptions{Box: version}
	ns := addDiscoverFlags(fs, &o, "write the snapshot here (default: "+bundle.Dir+"/migrate-<time>-survey.tar.gz)")
	// The read names its release the same way the install it leads to does.
	o.chart = addChartFlags(fs, chartVersionInstalls)
	rehearsal := fs.Bool("rehearsal", false, "for a rehearsal box: the apps' configs, media servers' state only")
	plain := fs.Bool("plain", false, "ask with plain line prompts, not forms")
	if err := fs.Parse(args); err != nil {
		fatal(err, 2)
	}
	o.Namespaces = *ns
	if fs.NArg() != 0 {
		fatal(fmt.Errorf("migrate discover takes no arguments: %s", strings.Join(fs.Args(), " ")), 2)
	}
	o.Rehearsal = *rehearsal
	o.Plain = *plain
	out := newOutput(terminalSet(o.Plain), false, "")
	defer out.Close()
	if isTerminal(os.Stdin) {
		// With a terminal, ask about the defaults; without one, take them and
		// say so.
		o.Prompt = newPrompt(out, terminalSet(o.Plain), startupTheme(""))
	}
	text, err := migrateDiscover(ctx, o, out)
	if err != nil {
		if text != "" {
			out.Line(text)
		}
		out.Error(err)
		os.Exit(1)
	}
}

// settleMinimal folds the old flag into --minimal and says so.
func (o *discoverOptions) settleMinimal(out say.Reporter) {
	if !o.PlexMinimal {
		return
	}
	o.Minimal = true
	out.Warn("--plex-minimal is the old name for --minimal")
}

// oppositeCarries refuses --export with --minimal: one carries everything in the
// snapshot and the other each media server's state alone.
func oppositeCarries(export, minimal bool) error {
	if !export || !minimal {
		return nil
	}
	return errors.New("--export carries everything in the snapshot and --minimal carries each media server's state alone: they are opposite answers, so name one")
}

// settleHost names this host for a read that has not been told: a read always sees
// the directories of the machine it runs on.
func (o *discoverOptions) settleHost() {
	if o.HostID == "" {
		o.HostID = hostIdentity()
	}
}

// migrationRead is one read: plan, bytes, gaps, unsettled defaults and text.
type migrationRead struct {
	plan *plan.Plan
	// src holds the pods left and the installing distribution, for the stop
	// proof and reset recipe.
	src discover.Source
	// inventory is the observation the plan was built from, with each app's
	// ConfigTree for settle and the snapshot.
	inventory discover.Inventory
	// settled is what the checks could not settle, for the report and questions.
	settled apply.Settled
	// chart is the release this plan is for: variants, catalog and endpoints.
	chart release.Chart
	// raw is the plan's YAML, carried in the snapshot.
	raw      []byte
	report   discover.Report
	versions []apply.AppVersion
	// doc is the report the snapshot carries as report.txt and writes beside it.
	doc report.Doc
	// text is doc as text, which is what a snapshot's report.txt entry holds.
	text string
}

// setReport builds the report; screen and archive share one document.
func (r *migrationRead) setReport(mode archive.Mode, snapshot string, o discoverOptions, failure error) {
	r.doc = readReport(*r, mode, snapshot, o.clock(), o.Box, failure)
	r.text = r.doc.Text()
}

// migrateDiscover is the command without the exit; the returned text is the
// report, carried even on an error.
func migrateDiscover(ctx context.Context, o discoverOptions, out say.Reporter) (string, error) {
	o.settleHost()
	o.settleMinimal(out)
	mode := archive.ModeSurvey
	if o.Rehearsal {
		mode = archive.ModeRehearsal
	}
	// Working directory beside the snapshot, never in $TMPDIR.
	dir, done, err := work.New(filepath.Dir(snapshotPath(o, mode)))
	if err != nil {
		return "", err
	}
	defer done()
	o.Work = dir
	read, err := readSource(ctx, o, mode)
	if err != nil {
		return read.text, err
	}
	// Check the very bytes the snapshot will carry; anything unsettled is asked
	// about or written as a default.
	if err := settleRead(ctx, o, &read); err != nil {
		read.setReport(mode, "", o, err)
		return read.text, err
	}
	if err := askDefaults(&read, out, o); err != nil {
		read.setReport(mode, "", o, err)
		return read.text, err
	}
	// Name the file before writing, so the report inside can name it.
	path := freeSnapshotPath(o, mode)
	// Settle what the snapshot carries before writing; the decision goes into
	// the plan apply reads.
	short, err := decideSnapshotCarry(&read, o, path, mode)
	if err != nil {
		read.setReport(mode, "", o, err)
		return read.text, err
	}
	// What the snapshot leaves out is part of the page the operator reads.
	if mode != archive.ModeSurvey {
		read.report.Notes = append(read.report.Notes, carryLines(read.plan)...)
		read.report.Notes = append(read.report.Notes, short...)
	}
	if err := encodeRead(&read); err != nil {
		read.setReport(mode, "", o, err)
		return read.text, err
	}
	read.setReport(mode, path, o, nil)
	wrote, err := writeSnapshot(path, mode, o, read, out)
	if err != nil {
		return read.text, err
	}
	read.digest("box migrate discover", out)
	read.downgradeRows(out)
	out.Detail("wrote " + wrote.Path + " (" + string(mode) + ")")
	// End with the count of decisions box took; the report names each reason.
	read.defaultsRow(out)
	return read.text, nil
}

// readSource reads the source and builds the plan; nothing is written.
func readSource(ctx context.Context, o discoverOptions, mode archive.Mode) (migrationRead, error) {
	var read migrationRead
	root := o.Root
	if root == "" {
		root = "/"
	}
	src, err := discoverSource(o)
	if err != nil {
		return read, err
	}
	read.src = src
	// The blessed variants are the chart's; no variants means no plan, rather
	// than every app silently on the default image.
	chart, err := o.loadChart(ctx)
	if err != nil {
		read.setReport(mode, "", o, err)
		return read, err
	}
	if len(chart.Variants) == 0 {
		err := fmt.Errorf("chart %s ships no variants.yaml, so no source image can be mapped onto one of its blessed variants", chart.Ref)
		read.setReport(mode, "", o, err)
		return read, err
	}
	read.chart = chart
	// Ask the release for its categories: the library renames onto them.
	values, err := pendingFor(o.ValuesPath, chart)
	if err != nil {
		read.setReport(mode, "", o, err)
		return read, err
	}
	dopt := discover.Options{
		Namespaces: o.Namespaces,
		Variants:   chart.Variants,
		Categories: apply.Categories(values),
		// Each app's config directory, read through a handle on it.
		Config: discover.HostConfig{Root: root},
		// A database is copied before opening, into the run's working directory.
		TempDir: o.Work,
		// The plan records the host its directories are on.
		MachineID: o.HostID,
		// A source with no download client has the person name its data root:
		// the flag, or the one question a guided read asks.
		DataPath:    o.DataPath,
		AskDataRoot: o.dataRootAsker(),
	}
	if src.Kind() == plan.Swizzin {
		// Stored paths and the chooser target are logical host paths; resolve
		// them under --root so a fixture host answers as a real one does.
		dopt.Device = rootDevice(root)
		dopt.RootDir = rootDir(root)
	}
	res, derr := discover.Read(ctx, src, dopt)
	read.plan, read.report, read.inventory = res.Plan, res.Report, res.Inventory
	if derr != nil {
		read.setReport(mode, "", o, derr)
		return read, derr
	}
	cat, err := catalog.Parse(chart.Ref+"/"+catalog.FileName, chart.Catalog, chart.Values, chart.Schema)
	if err != nil {
		read.setReport(mode, "", o, err)
		return read, err
	}
	read.versions = apply.Versions(read.plan, cat.Names(), chartImage(chart, values))
	return read, nil
}

// pendingFor is this read's values over the chart's. A read that cannot work them
// out refuses: every directory would keep the source's name and the Arrs would get a
// second root folder.
func pendingFor(valuesPath string, chart release.Chart) (map[string]any, error) {
	values, err := seedbox.Pending(seedbox.Chart{Values: chart.Values, Schema: chart.Schema}, valuesPath)
	if err != nil {
		return nil, fmt.Errorf("the values this read is for name no categories: %w", err)
	}
	return values, nil
}

// settleRead runs every rewriter's check over the configs and writes what they
// could not settle as defaults with reasons: a gap reaching apply would be a
// refusal after the downtime. The checks read the bytes the snapshot copies.
func settleRead(ctx context.Context, o discoverOptions, read *migrationRead) error {
	in, err := settleInput(read, o.Root, o.Work)
	if err != nil {
		return err
	}
	settledPlan, called, err := apply.Settle(ctx, read.plan, in)
	if err != nil {
		return err
	}
	read.plan, read.settled = settledPlan, called
	return nil
}

// snapshotPath is --out, or bundle.Dir with mode and time.
func snapshotPath(o discoverOptions, mode archive.Mode) string {
	if strings.TrimSpace(o.Out) != "" {
		return o.Out
	}
	return filepath.Join(bundle.Dir, bundle.FileName(mode, o.clock()))
}

// freeSnapshotPath moves a name carried to the next second rather than refusing
// over the clock; --out is the operator's file and is never renamed.
func freeSnapshotPath(o discoverOptions, mode archive.Mode) string {
	path := snapshotPath(o, mode)
	if strings.TrimSpace(o.Out) != "" {
		return path
	}
	at := o.clock()
	for i := 0; i < 60; i++ {
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return path
		}
		path = filepath.Join(bundle.Dir, bundle.FileName(mode, at.Add(time.Duration(i+1)*time.Second)))
	}
	return path
}

// writeSnapshot writes one read; only a rehearsal or final carries configs, so
// a survey can be taken on a running source. out shows each app while it is copied,
// because a config that is also a library is the minutes a cutover spends.
func writeSnapshot(path string, mode archive.Mode, o discoverOptions, read migrationRead, out say.Reporter) (bundle.Written, error) {
	s := bundle.Snapshot{
		Mode:   mode,
		Plan:   read.raw,
		Report: []byte(read.text),
		Source: read.report.Raw,
		Box:    o.Box,
		Now:    o.Now,
	}
	if mode != archive.ModeSurvey {
		root := o.Root
		if root == "" {
			root = "/"
		}
		names := make([]string, 0, len(read.plan.Apps))
		for name := range read.plan.Apps {
			names = append(names, name)
		}
		sort.Strings(names)
		// Multi-entry trees are normalized into a private work directory beside
		// the snapshot; a single-dir tree is copied from its own host directory.
		var workDir string
		var done func()
		var anchor *safefs.Anchor
		var err error
		defer func() {
			if anchor != nil {
				anchor.Close()
			}
			if done != nil {
				done()
			}
		}()
		under := o.Work
		if under == "" {
			under = filepath.Dir(path)
		}
		for _, name := range names {
			tree, ok := read.configTree(name)
			if !ok {
				return bundle.Written{}, fmt.Errorf("%s: the read holds no config tree for it, so the snapshot cannot carry its config", name)
			}
			dir := ""
			if from, ok := tree.IdentityDir(); ok {
				dir = filepath.Join(root, from)
			} else {
				if anchor == nil {
					workDir, done, err = work.New(under)
					if err != nil {
						return bundle.Written{}, err
					}
					anchor, err = safefs.OpenAnchor(workDir)
					if err != nil {
						return bundle.Written{}, err
					}
				}
				if err := tree.Materialize(discover.HostConfig{Root: root}, anchor, name); err != nil {
					return bundle.Written{}, fmt.Errorf("%s: materialize its config tree: %w", name, err)
				}
				dir = filepath.Join(workDir, name)
			}
			app := bundle.Config{Instance: name, Dir: dir}
			// An app carrying more than state travels as its plan says; every
			// other app's whole tree goes in. A carry by reference holds the state
			// alone: the tree stays on the host and apply copies it there.
			if carry, ok := discover.SnapshotCarry(name, read.plan.Apps[name].Carry == plan.CarryFull); ok {
				app.Sub = carry.Sub
				if home, err := discover.SnapshotHome(name, app.Dir); err == nil {
					app.Sub = home
				}
				app.Skip = carry.Skip
				app.Required = carry.Required
				app.Files = make([]bundle.File, len(carry.Files))
				for i, f := range carry.Files {
					app.Files[i] = bundle.File{Path: f.Path, Required: f.Required}
				}
			}
			s.Configs = append(s.Configs, app)
		}
	}
	// A survey holds no configs and copies nothing: it says nothing new.
	if len(s.Configs) > 0 && out != nil {
		s.Step, s.Seal = snapshotOps(out)
	}
	wrote, err := bundle.Write(path, s)
	if err != nil {
		return wrote, err
	}
	// The same report beside the file, to read where it was taken.
	if err := report.Write(report.Name(path), read.doc); err != nil {
		return wrote, err
	}
	return wrote, nil
}

// snapshotOps are the steps a snapshot's write shows: one per app as its config is
// copied, then the archive's own close, which syncs every byte just written.
func snapshotOps(out say.Reporter) (func(string) func(error), func() func(error)) {
	step := func(instance string) func(error) {
		return finishOp(out.Start(say.Op{
			Name:  instance,
			Label: "copying " + instance,
			Plain: "copying " + instance,
		}), "copied")
	}
	seal := func() func(error) {
		return finishOp(out.Start(say.Op{
			Name:  "snapshot",
			Label: "writing the snapshot",
			Plain: "writing the snapshot",
		}), "written")
	}
	return step, seal
}

// finishOp is the done of one step: a failure is the row that says what stopped it,
// and the caller still returns the error once.
func finishOp(h say.Handle, fact string) func(error) {
	return func(err error) {
		if err != nil {
			h.Failed(err)
			return
		}
		h.Done(fact)
	}
}

// configTree is one instance's config tree from the observation.
func (r *migrationRead) configTree(name string) (discover.ConfigTree, bool) {
	app, ok := r.inventory.App(name)
	if !ok || len(app.Config.Entries) == 0 {
		return discover.ConfigTree{}, false
	}
	return app.Config, true
}

// carrySizeTree sizes a full carry through the app's config tree. A single-dir
// tree is walked where it lives; a multi-entry tree is materialized into a
// private work directory first, the same normalized tree the snapshot writes.
func (o discoverOptions) carrySizeTree(name string, tree discover.ConfigTree, root, snapshotPath string) (int64, error) {
	if from, ok := tree.IdentityDir(); ok {
		return o.carrySize(name, filepath.Join(root, from))
	}
	under := o.Work
	if under == "" {
		under = filepath.Dir(snapshotPath)
	}
	tmp, done, err := work.New(under)
	if err != nil {
		return 0, err
	}
	defer done()
	anchor, err := safefs.OpenAnchor(tmp)
	if err != nil {
		return 0, err
	}
	defer anchor.Close()
	if err := tree.Materialize(discover.HostConfig{Root: root}, anchor, name); err != nil {
		return 0, fmt.Errorf("%s: materialize its config tree: %w", name, err)
	}
	return o.carrySize(name, filepath.Join(tmp, name))
}

// decideSnapshotCarry writes into the plan whether each oversized app travels
// whole or as state, and returns the line for an app that did not fit, with
// numbers. A survey settles the answer without measuring.
func decideSnapshotCarry(read *migrationRead, o discoverOptions, path string, mode archive.Mode) ([]string, error) {
	if read.plan == nil {
		return nil, nil
	}
	if err := oppositeCarries(o.Export, o.Minimal); err != nil {
		return nil, err
	}
	root := o.Root
	if root == "" {
		root = "/"
	}
	var places []space.Place
	var short []string
	for _, name := range sortedKeys(read.plan.Apps) {
		// Only an app carrying more than state has a scope choice.
		scope, ok := discover.SnapshotCarry(name, true)
		if !ok {
			continue
		}
		tree, ok := read.configTree(name)
		if !ok {
			return nil, fmt.Errorf("%s: the read holds no config tree for it", name)
		}
		app := read.plan.Apps[name]
		// A rehearsal box is thrown away, so it gets each media server's state alone.
		full := !o.Minimal && mode != archive.ModeRehearsal
		// A final snapshot taken on the host it reads from leaves the bulk there by
		// default: it is copied at apply, on this machine, and never written twice.
		// A multi-entry tree has no single host directory to leave, so it travels
		// in the snapshot through the same materialized tree.
		if full && mode == archive.ModeFinal && !o.Export && read.plan.Source != nil && o.HostID != "" {
			if from, ok := tree.IdentityDir(); ok {
				dir := filepath.Join(root, from)
				bulk, err := carry.Bulk(name, dir)
				if err != nil {
					return nil, fmt.Errorf("%s: its whole data would stay on this host, and box cannot walk %s: %w", name, dir, err)
				}
				app.Carry = plan.CarryReference
				app.Bulk = &plan.Reference{Path: dir, Bytes: bulk.Bytes, Files: bulk.Files, Fingerprint: bulk.Fingerprint}
				read.plan.Source.MachineID = o.HostID
				read.plan.Apps[name] = app
				continue
			}
		}
		var why string
		if full && mode != archive.ModeSurvey {
			size, err := o.carrySizeTree(name, tree, root, path)
			if err != nil {
				return nil, fmt.Errorf("%s: its whole data would be carried, and box cannot size %s: %w", name, tree.DisplayPath(), err)
			}
			if places == nil {
				if places, err = o.writePlaces(path); err != nil {
					return nil, err
				}
			}
			if v := space.Choose(size, places); !v.Fits() {
				full = false
				why = fmt.Sprintf("%s: its whole data needs %s and %s is free at %s; carried its state instead, so %s",
					name, space.Human(v.Need), space.Human(v.Short.Free), v.Short.Path, scope.Rebuild)
			}
		}
		if full {
			app.Carry = plan.CarryFull
		} else {
			app.Carry = plan.CarryMinimal
		}
		read.plan.Apps[name] = app
		if why != "" {
			short = append(short, why)
		}
	}
	return short, nil
}

// writePlaces is the filesystems a full carry needs; a same-host cutover counts
// its two copies on one filesystem twice.
func (o discoverOptions) writePlaces(snapshot string) ([]space.Place, error) {
	dir := filepath.Dir(snapshot)
	free, err := o.freeAt(dir)
	if err != nil {
		return nil, fmt.Errorf("the room a snapshot needs at %s: %w", dir, err)
	}
	places := []space.Place{{Path: dir, Free: free, Copies: 1}}
	if strings.TrimSpace(o.TargetConfig) == "" {
		return places, nil
	}
	same, err := o.disk().Same(dir, o.TargetConfig)
	if err != nil {
		return nil, fmt.Errorf("the room a snapshot needs beside %s: %w", o.TargetConfig, err)
	}
	if same {
		places[0].Copies = 2
		return places, nil
	}
	free, err = o.freeAt(o.TargetConfig)
	if err != nil {
		return nil, fmt.Errorf("the room a snapshot needs at %s: %w", o.TargetConfig, err)
	}
	return append(places, space.Place{Path: o.TargetConfig, Free: free}), nil
}

// freeAt is a filesystem's free space through the caller's answer.
func (o discoverOptions) freeAt(path string) (int64, error) { return o.disk().Free(path) }

// disk is the filesystems this read asks about, or the host's.
func (o discoverOptions) disk() space.Disk {
	if o.Disk != nil {
		return o.Disk
	}
	return space.Real{}
}

// carrySize is a full carry's bytes through the caller's answer.
func (o discoverOptions) carrySize(instance, dir string) (int64, error) {
	if o.CarrySize != nil {
		return o.CarrySize(instance, dir)
	}
	size, _, err := discover.SnapshotSize(instance, dir)
	return size, err
}

// discoverSource picks the source --source names, or auto-detects every source
// probe on the host and refuses when more than one is present.
func discoverSource(o discoverOptions) (discover.Source, error) {
	probes := sourceProbes(o)
	name := strings.ToLower(strings.TrimSpace(o.Source))
	if name != "" && name != "auto" {
		probe, ok := findSourceProbe(probes, name)
		if !ok {
			return nil, fmt.Errorf("--source %q is not a source: name %s", o.Source, sourceNames(probes))
		}
		return probe.Build()
	}
	found := discover.DetectProbes(probes)
	switch len(found) {
	case 0:
		// None means today's Kubernetes message: the same resolveKubeconfig
		// refusal the command gave before detection existed.
		_, err := resolveKubeconfig(o.Kubeconfig, sourceRecordPath)
		if err != nil {
			return nil, err
		}
		return nil, errors.New("no source found to read: pass --source kubernetes or --source swizzin")
	case 1:
		if found[0].Err != nil {
			return nil, found[0].Err
		}
		return found[0].Build()
	default:
		return nil, discover.MultiSourceError(found)
	}
}

// loadChart is the release this plan is for. internal/admission and
// internal/catalog parse it, so a plan cannot name a variant or app the release
// lacks.
func (o discoverOptions) loadChart(ctx context.Context) (release.Chart, error) {
	return (&chartRelease{flags: o.chart, source: o.Charts}).load(ctx)
}

// settleInput is Settle's apps, source config trees, targets and work directory.
func settleInput(read *migrationRead, root, workDir string) (apply.SettleInput, error) {
	var in apply.SettleInput
	chart := read.chart
	cat, err := catalog.Parse(chart.Ref+"/"+catalog.FileName, chart.Catalog, chart.Values, chart.Schema)
	if err != nil {
		return in, err
	}
	// The chart's values are what a rewritten address points at; the source host
	// has no seedbox files to ask.
	var chartValues map[string]any
	if err := yaml.Unmarshal(chart.Values, &chartValues); err != nil {
		return in, fmt.Errorf("%s: read the chart's values: %w", chart.Ref, err)
	}
	targets, err := apply.Targets(chartValues, cat.Names(), sortedKeys(read.plan.Apps))
	if err != nil {
		return in, err
	}
	if root == "" {
		root = "/"
	}
	return apply.SettleInput{
		Catalog: cat.Names(),
		Work:    workDir,
		// The observation's config trees, the bytes apply will rewrite; a survey
		// still checks, so it reports what apply would have refused.
		Configs: read.configTree,
		Host:    discover.HostConfig{Root: root},
		Targets: targets,
	}, nil
}

// askDefaults asks each unsettled address, or takes every default and says so
// with the count; the report and run log keep each reason (rules 4 and 7).
func askDefaults(read *migrationRead, out say.Reporter, o discoverOptions) error {
	if read.settled.Empty() {
		return nil
	}
	if o.Prompt == nil {
		for _, line := range read.settled.Defaults().Lines() {
			out.Detail(line)
		}
		return nil
	}
	asker := &settleAsker{out: out, prompt: o.Prompt, apps: sortedKeys(read.plan.Apps)}
	decided, err := apply.Decide(read.plan, read.settled, asker.ask)
	if err != nil {
		return err
	}
	read.settled = decided
	return nil
}

// encodeRead refuses a plan that does not read back: a dropped field would be a
// rule that silently does nothing.
func encodeRead(read *migrationRead) error {
	raw, err := yaml.Marshal(read.plan)
	if err != nil {
		return fmt.Errorf("write the plan: %w", err)
	}
	back, err := plan.Parse(raw)
	if err != nil {
		return fmt.Errorf("the plan does not read back: %w", err)
	}
	if !reflect.DeepEqual(read.plan, back) {
		return errors.New("the plan does not read back as the plan this run built; this is a bug in box")
	}
	read.raw = raw
	return nil
}

// carryLines is one line per app carrying more than state, in report and screen;
// a survey says nothing.
func carryLines(p *plan.Plan) []string {
	if p == nil {
		return nil
	}
	names := make([]string, 0, len(p.Apps))
	for name := range p.Apps {
		names = append(names, name)
	}
	sort.Strings(names)
	var out []string
	for _, name := range names {
		app := p.Apps[name]
		if app.Carry == plan.CarryReference && app.Bulk != nil {
			// The tree is not in the snapshot: the page says where it is, and the
			// size that stayed behind.
			out = append(out, carry.RefNote(name, app.Bulk.Path, app.Bulk.Bytes))
			continue
		}
		carry, ok := discover.SnapshotCarry(name, app.Carry == plan.CarryFull)
		if ok && carry.Note != "" {
			out = append(out, carry.Note)
		}
	}
	return out
}
