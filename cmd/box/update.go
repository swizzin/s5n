package main

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"
	"time"

	"github.com/Masterminds/semver/v3"
	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/attention"
	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostapparmor"
	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/notice"
	"github.com/swizzin/s5n/internal/playback"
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
	retry       *bool
	plain       *bool
	timer       *bool
	record      *string
	holdBox     *bool
	rollbackBox *bool
	// releaseBase is the e2e's k0s fixture server, a dev switch and not a flag.
	releaseBase string
	// boxReleases is the e2e's box release page, a dev switch and not a flag.
	boxReleases string
}

func addUpdateFlags(fs *flag.FlagSet) *updateFlags {
	o := &updateFlags{
		applyFlags: addApplyFlags(fs),
		check:      fs.Bool("check", false, "show what update would do; change nothing"),
		retry:      fs.Bool("retry", false, "take the newest held release again, and nothing else (default: off)"),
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

// stepOptions adds the cluster-derived values: claims, per-host TLS and holds.
func (o *updateFlags) stepOptions(kc string, out say.Reporter, resolver setup.Resolver, holds *boxHolds) release.Options {
	opts := o.applyFlags.options()
	opts.BoxValues = boxValues(kc)
	// Per-host TLS writes a listener before the pods move. Only a box that owns the
	// cluster's platform can have re-keyed the root, so only its update re-issues a
	// self-signed host whose chain no longer matches the root and rewrites the host
	// CA anchor; a user's namespaced update keeps its old reads.
	hosts := applyHosts{kubeconfig: kc, out: out, resolver: resolver}
	if updateOwnsPlatform(*o.record) {
		opts.Hosts = updateHosts{applyHosts: hosts}
		opts.Anchor = hostCA(kc, out, "")
	} else {
		opts.Hosts = hosts
	}
	// Apply the same holds `box apply` does, so a step does not undo a rollback.
	opts.Holds = holds.values
	return opts
}

// updateOwnsPlatform reports whether the cluster record names a cluster box
// installed and its platform manages. A missing or unreadable record is not one.
func updateOwnsPlatform(recordPath string) bool {
	rec, err := bootstrap.FilesystemRecords{Path: recordPath}.Load()
	return err == nil && rec != nil && rec.Source == bootstrap.SourceK0sManaged
}

// runOptions keeps stepOptions: plain options would install default claims, no
// listener, and the image a rollback avoided.
func (o *updateFlags) runOptions(step release.Options, grantAnswerChanged bool) update.Options {
	return update.Options{
		Apply:              step,
		Check:              *o.check,
		Retry:              *o.retry,
		GrantAnswerChanged: grantAnswerChanged,
		Timer:              *o.timer,
	}
}

// appArmorAnswerChange is what updateSeedbox found or did to the grant's AppArmor
// answer.
type appArmorAnswerChange struct {
	Changed   bool
	Rewritten bool
	Before    bool
	After     bool
	// NeedsRestart says the parser is there, but containerd started without it.
	NeedsRestart bool
}

// updateSeedbox loads the grant and values and splices the host's AppArmor answer
// when it differs. A check reports the difference without writing the grant.
func updateSeedbox(grantPath, valuesPath string, pathsInNode, check bool) (*seedbox.Seedbox, appArmorAnswerChange, error) {
	change := appArmorAnswerChange{}
	sb, err := seedbox.Load(grantPath, valuesPath)
	if err != nil {
		return nil, change, err
	}
	change.Before = grantAppArmor(sb)
	answer, needsRestart := appArmorAnswerFrom(change.Before, pathsInNode)
	change.NeedsRestart = needsRestart
	change.Changed = change.Before != answer
	change.After = answer
	if !change.Changed || check {
		return sb, change, nil
	}
	if err := sb.SetGrant("global.appArmor", answer); err != nil {
		return nil, change, fmt.Errorf("write the AppArmor answer to %s: %w", grantPath, err)
	}
	change.Rewritten = true
	return sb, change, nil
}

// reportAppArmorChange prints one row when the answer flips true to false, or
// stays off until the server restarts.
func reportAppArmorChange(out say.Reporter, change appArmorAnswerChange) {
	if change.Changed && change.Before && !change.After {
		out.Rows([]say.Row{appArmorOffRow()})
	}
	if change.NeedsRestart {
		out.Rows([]say.Row{appArmorRestartRow()})
	}
}

// retireUnsupportedHostAppArmor removes a stale bridge on a parser-less host
// before update plans, since a failed release stops it before converge does.
func retireUnsupportedHostAppArmor(ctx context.Context, rec *bootstrap.Record) error {
	if rec == nil || rec.Source != bootstrap.SourceK0sManaged {
		return nil
	}
	if hostAppArmorRoot == "" && geteuid() != 0 {
		return nil
	}
	if hostapparmor.Enabled(hostAppArmorRoot) {
		return nil
	}
	if _, err := hostAppArmorEnsure(ctx, hostapparmor.Options{Root: hostAppArmorRoot}); err != nil {
		return fmt.Errorf("retire the AppArmor runtime bridge: %w", err)
	}
	return nil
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
	h, err := newHelm(kubeconfig, namespace)
	if err != nil {
		return nil, err
	}
	h.Timeout = update.DefaultHealthWait
	h.HooksOnly = true
	return h, nil
}

// retryRefusal answers what --retry cannot be combined with: it names the release
// itself, and it runs the update. --hold-box is not one: it holds box's own
// replacement, and --retry takes a chart release, so each names a different thing.
func retryRefusal(o *updateFlags) error {
	if !*o.retry {
		return nil
	}
	switch {
	case strings.TrimSpace(*o.chart.version) != "":
		return errors.New("--retry takes no --chart-version: it names the newest held release itself")
	case *o.check:
		return errors.New("--retry runs the update, so it cannot be a --check")
	case *o.timer:
		return errors.New("a timer run never names a release, so --retry cannot be a --timer run")
	}
	return nil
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
			h.Updating = true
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
		fatal(err, 2)
	}
	dnsFile, args, err := takeDevFlag(args, "dns-file")
	if err != nil {
		fatal(err, 2)
	}
	boxReleases, args, err := takeDevFlag(args, "box-releases")
	if err != nil {
		fatal(err, 2)
	}
	// --k0s-release-base is the e2e's fixture server: the k0s it serves is the one box
	// downloads, and the chart's sum is the fixture's.
	k0sReleaseBase, args, err := takeDevFlag(args, "k0s-release-base")
	if err != nil {
		fatal(err, 2)
	}
	var resolver setup.Resolver = setup.NetResolver{}
	if dnsFile != "" {
		resolver = setup.FileResolver{Path: dnsFile}
	}

	fs := flag.NewFlagSet("update", flag.ExitOnError)
	usageFor(fs, updateHelp)
	o := addUpdateFlags(fs)
	if err := parseNoArgs(fs, "update", args); err != nil {
		fatal(err, 2)
	}
	o.pathsInNode = pathsInNode
	o.releaseBase = k0sReleaseBase
	o.boxReleases = boxReleases
	if *o.valuesPath == "" {
		// No values file is said before replacing box or opening the cluster.
		fatal(errors.New("no values file: pass --values"), 2)
	}
	if *o.timer && *o.check {
		// A timer run is the update; a check would never move a box.
		fatal(errors.New("--timer runs the update the timer would, so it cannot be a --check"), 2)
	}
	if err := retryRefusal(o); err != nil {
		fatal(err, 2)
	}

	yes, plain := o.unattended()
	out := newOutput(terminalSet(plain), yes, lenientTheme(*o.valuesPath))
	defer out.Close()
	// The confirms below are the update's, not the setup questions'.
	setPhase(out, "update")

	if *o.timer {
		// The timer's own decision needs root's file and update.json before any
		// stone: off and not-due wakes change nothing.
		conf, _, err := hostconf.Load(hostconf.Path(*o.record))
		if err != nil {
			out.Error(err)
			os.Exit(1)
		}
		if conf.HoldBox {
			// The flag and the file are one decision.
			*o.holdBox = true
		}
		charts := func(ctx context.Context) error { return updateCharts(ctx, o, out, resolver, conf) }
		t := timerRun{
			Conf:  conf,
			Path:  hostconf.Path(*o.record),
			State: update.FileState{Path: o.statePath()},
			Out:   out,
			Stones: func(ctx context.Context) (bool, error) {
				return floorStones(ctx, o, out, yes, plain, func(kc, namespace string) stoneMachine {
					return stoneMachineFor(o, out, kc, namespace)
				})
			},
			Update: timerUpdate(o, func(ctx context.Context) error {
				return updateRun{
					Box:    newBoxUpdate(out, os.Args[1:], os.Environ(), o.selfUpdateOptions(boxReleases)),
					Charts: charts,
				}.run(ctx)
			}),
			// Read health here, so it happens even if the chart half stopped.
			Health: func(ctx context.Context) { healthOnly(ctx, o, out, conf) },
		}
		// A timer never rolls back the box; --rollback-box is root's hand.
		if err := t.run(ctx); err != nil {
			out.Error(err)
			os.Exit(exitStatus(err))
		}
		return
	}

	// Below the install floor, older published boxes step the release over it
	// before this binary reads the old install's files or replaces box.
	handled, floorErr, valuesErr := updateBeforeStrict(ctx, o, out, yes, plain, func(kc, namespace string) stoneMachine {
		return stoneMachineFor(o, out, kc, namespace)
	})
	if floorErr != nil {
		out.Error(floorErr)
		os.Exit(exitStatus(floorErr))
	}
	if valuesErr != nil {
		fatal(valuesErr, 1)
	}
	if handled {
		return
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
		os.Exit(exitStatus(err))
	}
}

// stoneMachineFor builds the stone pass a run steps over the floor with. Tests
// replace it to drive update --check below the floor without a cluster.
var stoneMachineFor = func(o *updateFlags, out say.Reporter, kc, namespace string) stoneMachine {
	return newStoneMachine(o, out, kc, namespace)
}

// updateBeforeStrict runs the stone pass, then resolves the theme from
// values.yaml for a run that still has update work. A stone steps an old
// install before this strict parse; handled true means --check listed stones.
func updateBeforeStrict(ctx context.Context, o *updateFlags, out say.Reporter, yes, plain bool, machine func(kc, namespace string) stoneMachine) (handled bool, floorErr, valuesErr error) {
	handled, floorErr = floorStones(ctx, o, out, yes, plain, machine)
	if floorErr != nil || handled {
		return handled, floorErr, nil
	}
	_, valuesErr = themeName(*o.valuesPath)
	return false, nil, valuesErr
}

// timerUpdate is a due timer wake's work after its stones: the strict
// values/theme read runs before the box and chart work.
func timerUpdate(o *updateFlags, run func(context.Context) error) func(context.Context) error {
	return func(ctx context.Context) error {
		if _, err := themeName(*o.valuesPath); err != nil {
			return err
		}
		return run(ctx)
	}
}

// exitStatus is the code a failed update exits with: a stepping stone's own
// status when one failed, else 1.
func exitStatus(err error) int {
	var exit selfupdate.StoneExit
	if errors.As(err, &exit) && exit.Code > 0 {
		return exit.Code
	}
	return 1
}

// updateCharts is the chart half: plan, steps, applies. It returns failures
// instead of exiting, because a timer's wake reads health after it whatever it
// returned.
func updateCharts(ctx context.Context, o *updateFlags, out say.Reporter, resolver setup.Resolver, conf hostconf.Config) error {
	yes, _ := o.unattended()

	// Reuse bootstrap's cluster, as apply does.
	kc, err := resolveKubeconfig(*o.kubeconfig, *o.record)
	if err != nil {
		return err
	}

	// The cluster record and the host's AppArmor answer are read before the
	// plan: the plan and every step's apply must see the modified grant.
	rec, err := bootstrap.FilesystemRecords{Path: *o.record}.Load()
	if err != nil {
		return fmt.Errorf("read cluster record: %w", err)
	}
	sb, answer, err := updateSeedbox(*o.grantPath, *o.valuesPath, o.pathsInNode, *o.check)
	if err != nil {
		return err
	}
	answerChanged := answer.Changed
	reportAppArmorChange(out, answer)
	if !*o.check && !o.pathsInNode {
		if err := retireUnsupportedHostAppArmor(ctx, rec); err != nil {
			return err
		}
	}
	warnExternalAppArmorRecord(rec, o.pathsInNode, out)
	// The grant gives the notices the namespace and the box's name.
	namespace, err := sb.Namespace()
	if err != nil {
		return err
	}
	if !*o.check {
		defer sayLeftStopped(ctx, kc, namespace, out)
		if _, err := finishRollbacks(ctx, o.applyFlags, *o.record, kc, namespace, resolver, yes, out); err != nil {
			return err
		}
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
	// The dashboard's record is the same conditions: one source, two outlets.
	attentionRec := recorderFor(kc, namespace, out)
	tell := func(n update.Notice) {
		body := noticeFrom(noticeOpts, n)
		post(body)
		if err := recordUpdate(ctx, attentionRec, n, body, time.Now()); err != nil {
			out.Warn("not recording what the dashboard shows: " + err.Error())
		}
	}

	// The host and the platform, per hop: k0s's unused components off, the platform at
	// the hop's release's pins, and the guard on a box whose file has never answered.
	// A check changes nothing, so it says below what a run would do.
	conv := converge{
		record:      *o.record,
		kubeconfig:  *o.kubeconfig,
		releaseBase: o.releaseBase,
		grantPath:   *o.grantPath,
		valuesPath:  *o.valuesPath,
		out:         out,
		idle:        true,
		turnOn: &guardTurnOn{
			record:     *o.record,
			planOnly:   hostGuardPlanOnly,
			conf:       conf,
			release:    version,
			out:        out,
			Post:       post,
			Options:    noticeOpts,
			Attention:  attentionRec,
			Kubeconfig: kc,
			Host:       guardRun{record: *o.record, planOnly: hostGuardPlanOnly}.host(),
		},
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
		// The host and platform first, at this hop's release's pins: a new chart may
		// lean on the new platform, never the other way round.
		Converge: func(ctx context.Context, step update.Step) error {
			ch, err := charts.Load(ctx, release.ChartRef{Repo: stepOpts.ChartRepo, Version: step.To})
			if err != nil {
				return err
			}
			hop := conv
			hop.pins = ch.Pins
			return hop.run(ctx)
		},
		Holds: update.FileHolds{},
		// A tag pin is re-resolved on every update: a rebuilt tag is a move.
		Pins:     release.Registry{},
		PinStore: update.FilePins{},
		// The one-minor rule: what the k0s on a cluster box installed runs, and each
		// release's pin. A box whose cluster is not box's answers "" and reads none.
		K0sRunning: func(ctx context.Context) (string, error) {
			rec, err := bootstrap.FilesystemRecords{Path: *o.record}.Load()
			if err != nil || rec == nil || rec.Source != bootstrap.SourceK0sManaged {
				return "", nil
			}
			return bootstrap.K0sRunningVersion(ctx)
		},
		K0sPin: func(ctx context.Context, version string) (string, error) {
			ch, err := charts.Load(ctx, release.ChartRef{Repo: stepOpts.ChartRepo, Version: version})
			if err != nil {
				return "", err
			}
			return ch.Pins.K0s, nil
		},
		Confirm:      confirmer(out, yes),
		State:        update.FileState{Path: o.statePath()},
		Notify:       func(_ context.Context, n update.Notice) { tell(n) },
		BoxVersion:   version,
		Floor:        update.InstallFloor,
		Say:          out,
		PlaybackHold: conf.PlaybackHold,
		PlaybackHTTP: playbackProxyDoer(kc, namespace),
		OpenSecret: func(namespace string) (playback.SecretReader, error) {
			return release.NewSecret(kc, namespace)
		},
	}
	res, err := up.Run(ctx, o.runOptions(stepOpts, answerChanged))
	if err != nil {
		if errors.Is(err, release.ErrCancelled) {
			return err
		}
		return reportUpdateFailure(out, res, portRangeHint(err))
	}
	// A check changes nothing: it says what a run would turn off, turn on and move,
	// from the record, the unit and the releases the cluster reports.
	if *o.check {
		target, err := charts.Load(ctx, release.ChartRef{Repo: stepOpts.ChartRepo, Version: res.Target})
		if err != nil {
			return err
		}
		// The k0s move comes first in a run, and so in a check: the binary's own
		// version against the release's pin.
		hopCheck{record: *o.record, pins: target.Pins, out: out}.run()
		trimCheck{record: *o.record, out: out}.run()
		guardCheck(out, *o.record, conf)
		check := conv
		check.pins = target.Pins
		if err := convergeCheck(ctx, check); err != nil {
			return err
		}
		return nil
	}
	return nil
}

// stoneMachine is the stepping-stone half of update: what release is installed,
// what charts are published, and how one stone is fetched and run. The fields
// are functions so tests watch the flow without a cluster or a release.
type stoneMachine struct {
	Floor     string
	History   []update.FloorRaise
	Installed func(context.Context) (string, bool, error)
	Releases  func(context.Context, string) ([]release.Published, error)
	Run       func(context.Context, string, []string, io.Reader, io.Writer, io.Writer) error
}

// floorRecords is the floor-stable read of the cluster record: only its
// kubeconfig line, ignoring every other key. That line's shape never changes
// across an install-floor raise, so a raised floor may delete bootstrap's strict
// parser without breaking stones.
type floorRecords struct{ path string }

const floorKubeconfigKey = "kubeconfig"

func (r floorRecords) RecordedKubeconfig() (string, bool, error) {
	data, err := os.ReadFile(r.path)
	if errors.Is(err, fs.ErrNotExist) {
		return "", false, nil
	}
	if err != nil {
		return "", false, err
	}
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, "\r")
		if line == "" || strings.HasPrefix(line, " ") || strings.HasPrefix(line, "\t") {
			continue
		}
		trimmed := strings.TrimSpace(line)
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, val, ok := strings.Cut(trimmed, ":")
		if !ok || strings.TrimSpace(key) != floorKubeconfigKey {
			continue
		}
		return floorUnquote(strings.TrimSpace(val)), true, nil
	}
	return "", true, nil
}

func floorUnquote(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// floorKubeconfig resolves the kubeconfig for the stone pass through
// floorRecords. The record's kubeconfig-line shape is floor-stable: it never
// changes across an install-floor raise.
func floorKubeconfig(flag, record string) (string, error) {
	return release.ResolveKubeconfig(flag, os.Getenv("KUBECONFIG"), floorRecords{path: record})
}

// floorNamespace reads only the grant's top-level namespace key, ignoring every
// other key. That key's shape is floor-stable: it never changes across an
// install-floor raise, and seedbox.Namespace reads the same key.
func floorNamespace(grantPath string) (string, error) {
	if grantPath == "" {
		return "", errors.New("no grant path: a seedbox cannot exist without a grant")
	}
	data, err := os.ReadFile(grantPath)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", fmt.Errorf("seedbox grant %s does not exist. Run `sudo box configure`", grantPath)
		}
		return "", fmt.Errorf("read %s: %w", grantPath, err)
	}
	var doc map[string]any
	if err := yaml.Unmarshal(data, &doc); err != nil {
		return "", fmt.Errorf("%s: %w", grantPath, err)
	}
	ns, _ := doc["namespace"].(string)
	if strings.TrimSpace(ns) == "" {
		return "", fmt.Errorf("%s: namespace is missing or is not a valid name", grantPath)
	}
	return ns, nil
}

// floorStones is the stone pass at the top of update. It reads only the two
// floor-stable values before building the machine: the record's kubeconfig and
// the grant's namespace. Nothing from hostconf or the strict grant parser is
// read before the stones run.
//
// A box whose install cannot be read here (no record, no grant, a cluster that
// does not answer) has nothing this pass can step: it says so and steps aside,
// so box can still replace itself, and the chart half refuses as it always has.
// Once the installed release is known, every failure stops the run.
func floorStones(ctx context.Context, o *updateFlags, out say.Reporter, yes, plain bool, machine func(kc, namespace string) stoneMachine) (bool, error) {
	if *o.rollbackBox {
		// --rollback-box reverts box only; the chart stays where it is.
		return false, nil
	}
	skip := func(err error) (bool, error) {
		out.Warn("not checking the install floor: " + err.Error())
		return false, nil
	}
	kc, err := floorKubeconfig(*o.kubeconfig, *o.record)
	if err != nil {
		return skip(err)
	}
	namespace, err := floorNamespace(*o.grantPath)
	if err != nil {
		return skip(err)
	}
	m := machine(kc, namespace)
	version, exists, err := m.Installed(ctx)
	if err != nil {
		return skip(err)
	}
	// stepOver's first read is this one; later reads follow each stone.
	read, first := m.Installed, true
	m.Installed = func(ctx context.Context) (string, bool, error) {
		if first {
			first = false
			return version, exists, nil
		}
		return read(ctx)
	}
	return m.stepOver(ctx, out, o, yes, plain)
}

// newStoneMachine builds the stepping-stone pass from the floor-stable reads.
func newStoneMachine(o *updateFlags, out say.Reporter, kc, namespace string) stoneMachine {
	charts := updateChartSource(out)
	repo := o.chart.ref().Repo
	return stoneMachine{
		Floor:   update.InstallFloor,
		History: update.FloorHistory,
		Installed: func(ctx context.Context) (string, bool, error) {
			h, err := updateHelm(kc, namespace)
			if err != nil {
				return "", false, err
			}
			state, err := h.State(ctx)
			if err != nil {
				return "", false, err
			}
			return state.ChartVersion, state.Exists, nil
		},
		Releases: func(ctx context.Context, installed string) ([]release.Published, error) {
			return charts.Releases(ctx, release.ChartRef{Repo: repo}, installed)
		},
		Run: func(ctx context.Context, stoneVersion string, args []string, in io.Reader, stdout, stderr io.Writer) error {
			return withoutLock(ctx, os.Args[1], os.Args[2:], func() error {
				return selfupdate.RunStone(ctx, o.selfUpdateOptions(o.boxReleases), stoneVersion, args, in, stdout, stderr)
			})
		},
	}
}

func (m stoneMachine) floor() string {
	if m.Floor != "" {
		return m.Floor
	}
	return update.InstallFloor
}

func (m stoneMachine) history() []update.FloorRaise {
	if m.History != nil {
		return m.History
	}
	return update.FloorHistory
}

// sayStone prints the two plain lines box prints before running a stone.
func sayStone(out say.Reporter, step update.StoneStep, floor string) {
	out.Line(fmt.Sprintf("release %s is below the install floor %s", step.Installed, floor))
	out.Line(fmt.Sprintf("updating to %s with box %s", step.Reach, step.Stone))
}

// stoneArgs is the stone's own update command. It takes the held box, the
// reach it may install, the run's non-default file and chart flags, and the
// unattended answers; every flag existed at box-v0.8.32, the oldest stone.
func stoneArgs(o *updateFlags, yes, plain bool, step update.StoneStep) []string {
	args := []string{updateCmd, "--hold-box", "--chart-version", step.Reach}
	defaultValues := ""
	if home, err := os.UserHomeDir(); err == nil {
		defaultValues = seedbox.ValuesPath(home)
	}
	if *o.valuesPath != defaultValues {
		args = append(args, "--values", *o.valuesPath)
	}
	if *o.grantPath != seedbox.GrantPath("root") {
		args = append(args, "--grant", *o.grantPath)
	}
	if *o.kubeconfig != "" {
		args = append(args, "--kubeconfig", *o.kubeconfig)
	}
	if *o.record != bootstrap.RecordPath {
		args = append(args, "--record", *o.record)
	}
	if *o.chart.repo != release.DefaultChartRepo {
		args = append(args, "--chart-repo", *o.chart.repo)
	}
	if yes {
		args = append(args, "--yes")
	}
	if plain {
		args = append(args, "--plain")
	}
	return args
}

// stoneTarget is the named --chart-version, refused when it is below floor.
func stoneTarget(o *updateFlags, floor string) (*semver.Version, error) {
	target := strings.TrimSpace(*o.chart.version)
	if target == "" {
		return nil, nil
	}
	targetV, err := semver.NewVersion(target)
	if err != nil {
		return nil, fmt.Errorf("--chart-version %q is not a version: %v", target, err)
	}
	floorV, err := semver.NewVersion(strings.TrimSpace(floor))
	if err != nil {
		return nil, fmt.Errorf("install floor %q is not a version: %v", floor, err)
	}
	if targetV.LessThan(floorV) {
		return nil, fmt.Errorf("--chart-version %s is below the install floor %s: box does not move a release below the floor and no stepping stone ran",
			target, floor)
	}
	return targetV, nil
}

// stoneReleasesUpTo keeps the releases a stone may reach when the operator
// named a --chart-version: none of them may pass that target.
func stoneReleasesUpTo(releases []release.Published, target *semver.Version) []release.Published {
	if target == nil {
		return releases
	}
	kept := make([]release.Published, 0, len(releases))
	for _, r := range releases {
		v, err := semver.NewVersion(strings.TrimSpace(r.Version))
		if err != nil || !v.GreaterThan(target) {
			kept = append(kept, r)
		}
	}
	return kept
}

// stepOver runs the stepping stones an install below floor needs, re-reading
// the installed release after each. --check prints the stones and runs none,
// returning true so the run stops before reading the old install.
func (m stoneMachine) stepOver(ctx context.Context, out say.Reporter, o *updateFlags, yes, plain bool) (bool, error) {
	floor := m.floor()
	target, err := stoneTarget(o, floor)
	if err != nil {
		return false, err
	}
	ran := map[string]bool{}
	for {
		installed, exists, err := m.Installed(ctx)
		if err != nil {
			return false, err
		}
		if !exists {
			return false, nil
		}
		below, err := update.BelowFloor(installed, floor)
		if err != nil {
			return false, err
		}
		if !below {
			return false, nil
		}
		if err := update.CheckOldestRelease(installed); err != nil {
			return false, err
		}
		releases, err := m.Releases(ctx, installed)
		if err != nil {
			return false, err
		}
		releases = stoneReleasesUpTo(releases, target)
		if *o.check {
			steps, err := update.PlanStones(installed, floor, m.history(), releases)
			if err != nil {
				return false, err
			}
			for _, step := range steps {
				sayStone(out, step, floor)
			}
			return true, nil
		}
		step, err := update.NextStone(installed, floor, m.history(), releases)
		if err != nil {
			return false, err
		}
		if step == nil {
			return false, fmt.Errorf("no stepping stone takes release %s over the install floor %s. This is a bug in box; please report it", installed, floor)
		}
		if ran[step.Stone] {
			return false, fmt.Errorf("box %s left the release at %s, below the install floor %s",
				step.Stone, step.Installed, floor)
		}
		ran[step.Stone] = true
		sayStone(out, *step, floor)
		if err := m.Run(ctx, step.Stone, stoneArgs(o, yes, plain, *step), os.Stdin, os.Stdout, os.Stderr); err != nil {
			return false, err
		}
		out.Line(fmt.Sprintf("updated to %s with box %s", step.Reach, step.Stone))
	}
}

// stoppedID is the one condition a step that did not pass leaves open.
const stoppedID = "stopped"

// rolledBackID is the id an app box put back keeps while the update's hold on it
// stands; the timer's wake clears it once the hold is gone (closeReleasedHolds).
const rolledBackID = "rolled-back:"

// recordUpdate is what a step's event means for the dashboard: a stopped step
// opens one condition, a step that moved closes it and the put-back apps it
// moved, and a put-back app opens its own.
func recordUpdate(ctx context.Context, rec attention.Recorder, n update.Notice, body notice.Notice, at time.Time) error {
	return rec.Apply(ctx, func(r *attention.Record) {
		switch n.Event {
		case update.EventStopped:
			r.Open(attention.Notice{ID: stoppedID, Event: body.Event, Text: body.Bare, Command: body.Command}, at)
		case update.EventRolledBack:
			// An app box could not name has no id a person can find again.
			if app := rolledBackApp(n); app != "" {
				r.Open(attention.Notice{ID: rolledBackID + app, Event: body.Event, Text: body.Bare, Command: body.Command}, at)
			}
		default:
			r.Close(stoppedID)
			for _, app := range n.Apps {
				r.Close(rolledBackID + app.App)
			}
		}
	})
}

// rolledBackApp is the app a put-back event names, or none.
func rolledBackApp(n update.Notice) string {
	if len(n.Apps) == 0 {
		return ""
	}
	return n.Apps[0].App
}

// reportUpdateFailure puts a failure's reason on screen once, as drawn. Before a
// plan the chart gets the ✗ row; after it the step's row carries the reason
// (rule 2).
func reportUpdateFailure(out say.Reporter, res update.Result, err error) error {
	if res.Target == "" {
		if subject, ok := say.SubjectOf(err); ok {
			out.Rows([]say.Row{{Mark: say.MarkFailed, Name: subject.Name, Facts: subject.Facts, Why: subject.Why, Command: subject.Command}})
			return say.Reported{Err: err}
		}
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
