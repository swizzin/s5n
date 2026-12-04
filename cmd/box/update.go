package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/notice"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/selfupdate"
	"github.com/swizzin/s5n/internal/setup"
	"github.com/swizzin/s5n/internal/update"
)

// updateFlags are apply's flags plus update's own; a value so the mapping is
// testable without a cluster.
type updateFlags struct {
	*applyFlags
	check       *bool
	plain       *bool
	timer       *bool
	record      *string
	holdBox     *bool
	rollbackBox *bool
}

func addUpdateFlags(fs *flag.FlagSet) *updateFlags {
	o := &updateFlags{
		applyFlags: addApplyFlags(fs),
		check:      fs.Bool("check", false, "show what update would do; change nothing"),
		plain:      fs.Bool("plain", false, "ask with plain line prompts, not forms"),
		timer:      fs.Bool("timer", false, "run as the update timer: check only when one is due, and post notices"),
		// The record is bootstrap's; update writes its state beside it. apply and
		// rollback write no state and take no such flag.
		record:      fs.String("record", bootstrap.RecordPath, "the cluster record (default: "+bootstrap.RecordPath+")"),
		holdBox:     fs.Bool("hold-box", false, "update the seedbox only, and keep this box"),
		rollbackBox: fs.Bool("rollback-box", false, "put back the box the last update replaced, and nothing else (root only)"),
	}
	// apply's --chart-version means "installed"; update's means "move to".
	if f := fs.Lookup("chart-version"); f != nil {
		f.Usage = chartVersionInstalls
	}
	return o
}

// statePath is update.json beside the cluster record, which is why --record
// exists: a non-default record must not fail the update on its own bookkeeping.
func (o *updateFlags) statePath() string { return update.FilePath(*o.record) }

// options is what the Updater runs every step's apply with.
func (o *updateFlags) options() update.Options {
	return update.Options{Apply: o.applyFlags.options(), Check: *o.check}
}

// stepOptions adds the cluster-derived values: claims, per-host TLS and holds.
func (o *updateFlags) stepOptions(kc string, out say.Reporter, resolver setup.Resolver, holds *boxHolds) release.Options {
	opts := o.applyFlags.options()
	opts.BoxValues = boxValues(kc)
	// Per-host TLS writes a listener before the pods move.
	opts.Hosts = applyHosts{kubeconfig: kc, out: out, resolver: resolver}
	// Apply the same holds `box apply` does, so a step does not undo a rollback.
	opts.Holds = holds.values
	return opts
}

// runOptions keeps stepOptions: plain options would install default claims, no
// listener, and the image a rollback avoided.
func (o *updateFlags) runOptions(step release.Options) update.Options {
	return update.Options{Apply: step, Check: *o.check}
}

// selfUpdateOptions is the version, release page, package and hold.
func (o *updateFlags) selfUpdateOptions(baseURL string) selfupdate.Options {
	return selfupdate.Options{
		Version:  version,
		BaseURL:  baseURL,
		Packaged: packaged,
		Hold:     *o.holdBox,
	}
}

// updateHelm gives the handle the health gate's budget and hooks-only waiting:
// Helm v4's status watcher reads a crashloop as failed and waits the full
// thirty-five minutes, so the step's gate must judge first. `box apply` keeps
// Helm's own wait because nothing else gates it.
func updateHelm(kubeconfig, namespace string) (*release.Helm, error) {
	h, err := release.NewHelm(kubeconfig, namespace, release.ReleaseName)
	if err != nil {
		return nil, err
	}
	h.Timeout = update.DefaultHealthWait
	h.HooksOnly = true
	return h, nil
}

// updateChartSource is one OCIChart, so the settled release is each step's
// install, from one cache.
func updateChartSource(out say.Reporter) *release.OCIChart {
	return &release.OCIChart{BoxVersion: version, Say: out, VerifyChart: selfupdate.VerifyChartSignature, ReleasesURL: chartReleases}
}

// applierFor is the apply each update step runs: the move runs no hooks (the gate
// judges first), and the apply that keeps the state runs them.
func applierFor(charts release.ChartSource, out say.Reporter, kc string, skipHooks bool) *release.Applier {
	return &release.Applier{
		Charts: charts,
		// The update already asked; a second question would come after it moved.
		Confirm:         answered{},
		Say:             out,
		ReceiptByCaller: true,
		Open: func(namespace string) (release.ReleaseClient, error) {
			h, err := updateHelm(kc, namespace)
			if err != nil {
				return nil, err
			}
			h.SkipHooks = skipHooks
			return h, nil
		},
		OpenSecret: func(namespace string) (release.SecretKeys, error) {
			return release.NewSecret(kc, namespace)
		},
		OpenStorage: func(namespace string) (release.StorageClient, error) {
			return release.NewStorage(kc, namespace)
		},
	}
}

// runUpdate replaces box when a newer release verifies, then moves the chart
// through its upgrade-from floors.
func runUpdate(ctx context.Context, args []string) {
	// apply's dev switches, out of --help: --paths-in-node, --dns-file, and
	// --box-releases for the self-update e2e's own page.
	pathsInNode, args, err := takePathsInNode(args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "box: %v\n", err)
		os.Exit(2)
	}
	dnsFile, args, err := takeDevFlag(args, "dns-file")
	if err != nil {
		fmt.Fprintf(os.Stderr, "box: %v\n", err)
		os.Exit(2)
	}
	boxReleases, args, err := takeDevFlag(args, "box-releases")
	if err != nil {
		fmt.Fprintf(os.Stderr, "box: %v\n", err)
		os.Exit(2)
	}
	var resolver setup.Resolver = setup.NetResolver{}
	if dnsFile != "" {
		resolver = setup.FileResolver{Path: dnsFile}
	}

	fs := flag.NewFlagSet("update", flag.ExitOnError)
	usageFor(fs, updateHelp)
	o := addUpdateFlags(fs)
	if err := parseNoArgs(fs, "update", args); err != nil {
		fmt.Fprintf(os.Stderr, "box: %v\n", err)
		os.Exit(2)
	}
	o.pathsInNode = pathsInNode
	if *o.valuesPath == "" {
		// No values file is said before replacing box or opening the cluster.
		fmt.Fprintln(os.Stderr, "box: no values file: pass --values")
		os.Exit(2)
	}
	if *o.timer && *o.check {
		// A timer run is the update; a check would never move a box.
		fmt.Fprintln(os.Stderr, "box: --timer runs the update the timer would, so it cannot be a --check")
		os.Exit(2)
	}

	yes, plain := o.unattended()
	out := newOutput(terminalSet(plain), yes, startupTheme(*o.valuesPath))
	defer out.Close()
	if err := hostFiles(out, *o.record, *o.grantPath); err != nil {
		out.Error(err)
		os.Exit(1)
	}

	// Every update reads root's config: it says whether to take a new box, and a
	// parse failure refuses by line rather than silently stopping updates.
	conf, _, err := hostconf.Load(hostconf.Path(*o.record))
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	if conf.HoldBox {
		// The flag and the file are one decision.
		*o.holdBox = true
	}
	if *o.timer {
		charts := func(ctx context.Context) error { return updateCharts(ctx, o, out, resolver, conf) }
		t := timerRun{
			Conf:  conf,
			Path:  hostconf.Path(*o.record),
			State: update.FileState{Path: o.statePath()},
			Out:   out,
			Update: func(ctx context.Context) error {
				return updateRun{
					Box:    newBoxUpdate(out, os.Args[1:], os.Environ(), o.selfUpdateOptions(boxReleases)),
					Charts: charts,
				}.run(ctx)
			},
			// Read health here, so it happens even if the chart half stopped.
			Health: func(ctx context.Context) { healthOnly(ctx, o, out, conf) },
		}
		// A timer never rolls back the box; --rollback-box is root's hand.
		if err := t.run(ctx); err != nil {
			out.Error(err)
			os.Exit(1)
		}
		return
	}

	// Replace box first, so the release settled on meets min-box. It re-executes
	// with these arguments, so the chart work is handed to the run.
	su := newBoxUpdate(out, os.Args[1:], os.Environ(), o.selfUpdateOptions(boxReleases))
	su.RollbackBox = *o.rollbackBox
	su.CheckOnly = *o.check
	run := updateRun{
		Box:    su,
		Charts: func(ctx context.Context) error { return updateCharts(ctx, o, out, resolver, conf) },
	}
	if err := run.run(ctx); err != nil {
		if errors.Is(err, release.ErrCancelled) {
			// A declined question is an answer, not a fault.
			os.Exit(1)
		}
		out.Error(err)
		os.Exit(1)
	}
}

// guardOnUpdate is what an update does about the host guard: a box whose record
// says box installed the cluster and whose file has never answered gets the rule
// written and proven, its boot unit installed and the answer written with the way
// back. Every other box is left alone, because the question is bootstrap's to ask.
type guardOnUpdate struct {
	record   string
	unitDir  string
	planOnly bool
	conf     hostconf.Config
	// release is the box that turns it on, named in the comment: the file has to
	// say who did it.
	release string
	out     say.Reporter
	// Post tells root's notice address; nil posts nothing.
	Post    func(notice.Notice)
	Options notice.Options
	// Kubeconfig, Reads and Host are the guard's seams: nil builds the cluster
	// read from the run's kubeconfig, and a test passes fakes.
	Kubeconfig string
	Reads      func() (platform.GuardCluster, error)
	Host       platform.HostGuard
}

// run turns the guard on, or says once why it is not on. It returns nothing: an
// update's chart work runs either way, so a failure here is one warning.
func (g guardOnUpdate) run(ctx context.Context) {
	if g.conf.GuardSet {
		return
	}
	rec, err := bootstrap.FilesystemRecords{Path: g.record}.Load()
	if err != nil {
		g.notOn("the cluster record cannot be read: " + err.Error())
		return
	}
	if rec == nil || rec.Source != bootstrap.SourceK0sManaged {
		return
	}
	uids, err := hostguard.TrustedUIDs(hostguard.LinuxProc{})
	if err != nil {
		g.notOn(err.Error())
		return
	}
	reads := g.Reads
	if reads == nil {
		reads = func() (platform.GuardCluster, error) { return platform.NewGuardCluster(g.Kubeconfig) }
	}
	d := &platform.Decision{
		Say:        g.out,
		Guard:      platform.GuardState{On: true, Installed: true, Trusted: uids},
		GuardReads: reads,
		HostGuard:  g.Host,
	}
	res := d.RunGuard(ctx)
	if !res.On {
		g.notOn(res.Warning)
		return
	}
	installGuard(ctx, true, g.unitDir, g.record, g.planOnly, unitInLog{g.out})
	if err := g.saveAnswer(); err != nil {
		// The rule is on; only the record of who turned it on is missing, so the
		// next update writes the table again.
		say.Or(g.out, nil).Warn("the host guard is on, but box could not record it in " + hostconf.Path(g.record) + ": " + err.Error())
	}
	// What this run did, and the one way back: an update turns the guard on without
	// anyone answering, so it has to say how to undo it.
	say.Or(g.out, nil).Rows([]say.Row{
		{Mark: say.MarkDone, Name: guardRowName, Facts: []string{"on", "host processes cannot reach the pod network"}},
		{Mark: say.MarkNote, Name: "turn it off", Facts: []string{"set guard.host to off in " + hostconf.FileName + ", then"}, Command: sudoBootstrap},
	})
	if g.Post != nil {
		g.Post(notice.Guard(g.Options, true, ""))
	}
}

// guardCheck is what `box update --check` says about the host guard: the row the
// real run would plan, and nothing at all when it would do nothing.
func guardCheck(out say.Reporter, record string, conf hostconf.Config) {
	if row, ok := guardCheckRow(record, conf); ok {
		out.Rows([]say.Row{row})
	}
}

// guardCheckRow is what a check says, from the two facts guardOnUpdate decides on:
// no answer in root's file, and a cluster box installed. Detection needs the
// cluster, so a check does not read it.
func guardCheckRow(record string, conf hostconf.Config) (say.Row, bool) {
	if conf.GuardSet {
		return say.Row{}, false
	}
	rec, err := bootstrap.FilesystemRecords{Path: record}.Load()
	if err != nil || rec == nil || rec.Source != bootstrap.SourceK0sManaged {
		return say.Row{}, false
	}
	return say.Row{Mark: string(say.Install), Name: guardRowName, Facts: []string{"this update would turn it on", "host processes cannot reach the pod network"}}, true
}

// unitInLog is a reporter whose screen already carries the guard's row: the boot
// unit's own line is the log's.
type unitInLog struct{ say.Reporter }

func (u unitInLog) Muted(text string) { u.Detail(text) }

// saveAnswer writes the on line into root's file; a host upgraded by hand has
// none, and the template is what bootstrap would have written.
func (g guardOnUpdate) saveAnswer() error {
	path := hostconf.Path(g.record)
	raw, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		raw = hostconf.Template()
	} else if err != nil {
		return err
	}
	out, err := hostconf.SetGuardOn(raw, g.release)
	if err != nil {
		return err
	}
	return hostconf.Write(path, out)
}

// notOn is the one warning, and the one notice, a guard that is not on leaves.
func (g guardOnUpdate) notOn(reason string) {
	say.Or(g.out, nil).Warn("the host guard is not on: " + reason + "; this update carried on, and the next one tries again")
	if g.Post != nil {
		g.Post(notice.Guard(g.Options, false, reason))
	}
}

// updateCharts is the chart half: plan, steps, applies. It returns failures
// instead of exiting, because a timer's wake reads health after it whatever it
// returned.
func updateCharts(ctx context.Context, o *updateFlags, out say.Reporter, resolver setup.Resolver, conf hostconf.Config) error {
	yes, _ := o.unattended()

	// Reuse bootstrap's cluster, as apply does.
	kc, err := release.ResolveKubeconfig(*o.kubeconfig, os.Getenv("KUBECONFIG"), bootstrap.FilesystemRecords{Path: *o.record})
	if err != nil {
		return err
	}

	// The grant gives the notices the namespace and the box's name.
	sb, err := seedbox.Load(*o.grantPath, *o.valuesPath)
	if err != nil {
		return err
	}
	namespace, err := sb.Namespace()
	if err != nil {
		return err
	}
	// The notice address is a secret: keep it out of the log.
	redact(conf.NoticeURL)
	poster := notice.Poster{URL: conf.NoticeURL}
	noticeOpts := notice.Options{Box: grantDomain(sb), Seedbox: namespace}
	post := func(n notice.Notice) {
		// A failed notice is one line: the update is the work.
		if err := poster.Post(ctx, n); err != nil {
			out.Warn(err.Error())
		}
	}

	// Two host steps before the chart moves: a k0s box box installed gets its unused
	// components turned off, and one that has never answered the guard question gets
	// it turned on. A check changes nothing, so it says below what a run would do.
	if !*o.check {
		trimOnUpdate{record: *o.record, out: out}.run(ctx)
		guardOnUpdate{
			record:     *o.record,
			planOnly:   hostGuardPlanOnly,
			conf:       conf,
			release:    version,
			out:        out,
			Post:       post,
			Options:    noticeOpts,
			Kubeconfig: kc,
			Host:       guardRun{record: *o.record, planOnly: hostGuardPlanOnly}.host(),
		}.run(ctx)
	}

	// One chart source: the settled release is each step's install.
	charts := updateChartSource(out)
	// Each step applies with these; the Updater swaps only the release.
	holds := newBoxHolds(out)
	stepOpts := o.stepOptions(kc, out, resolver, holds)

	// OpenSnapshots copies under the grant's config root before the move.
	up := &update.Updater{
		Charts: charts,
		Open: func(namespace string) (update.Release, error) {
			return updateHelm(kc, namespace)
		},
		OpenCluster: func(namespace string) (update.Cluster, error) {
			return update.NewWorkloads(kc, namespace, release.ReleaseName)
		},
		OpenSnapshots: func(namespace string, values map[string]any) (update.Snapshotter, error) {
			sb, err := seedbox.Load(*o.grantPath, *o.valuesPath)
			if err != nil {
				return nil, err
			}
			root, err := update.ConfigRoot(sb)
			if err != nil {
				return nil, err
			}
			return &update.ConfigSnapshots{
				ConfigRoot: root,
				Values:     values,
				Globs: func(ctx context.Context, version string) (map[string][]string, error) {
					ch, err := charts.Load(ctx, release.ChartRef{Repo: stepOpts.ChartRepo, Version: version})
					if err != nil {
						return nil, err
					}
					return update.ChartGlobs(ch)
				},
			}, nil
		},
		Apply: func(ctx context.Context, opts release.Options) (release.Result, error) {
			return applyThenSettle(ctx, applierFor(charts, out, kc, opts.SkipHooks).Apply, opts, holds)
		},
		Holds: update.FileHolds{},
		// A tag pin is re-resolved on every update: a rebuilt tag is a move.
		Pins:     release.Registry{},
		PinStore: update.FilePins{},
		Confirm:  confirmer(out, yes),
		State:    update.FileState{Path: o.statePath()},
		Notify: func(ctx context.Context, n update.Notice) {
			post(noticeFrom(noticeOpts, n))
		},
		BoxVersion: version,
		Say:        out,
	}
	res, err := up.Run(ctx, o.runOptions(stepOpts))
	if err != nil {
		if errors.Is(err, release.ErrCancelled) {
			return err
		}
		return reportUpdateFailure(out, res, portRangeHint(err))
	}
	// A check is silent no longer: the plan says what a real run would turn off and
	// turn on, from the record and the unit, and reads no cluster.
	if *o.check {
		trimCheck{record: *o.record, out: out}.run()
		guardCheck(out, *o.record, conf)
	}
	return nil
}

// reportUpdateFailure puts a failure's reason on screen once, as drawn. Before a
// plan the chart gets the ✗ row; after it the step's row carries the reason
// (rule 2).
func reportUpdateFailure(out say.Reporter, res update.Result, err error) error {
	if res.Target == "" {
		out.Rows([]say.Row{{Mark: say.MarkFailed, Name: "chart", Facts: []string{err.Error()}}})
	} else {
		out.Note(err.Error())
	}
	if len(res.Steps) == 0 && len(res.Taken) == 0 {
		out.Rows([]say.Row{{Mark: say.MarkNote, Facts: []string{"nothing on this box changed"}}})
		out.Detail("the files are the only place this run wanted to write, and it wrote none of them")
	}
	return say.Reported{Err: err}
}
