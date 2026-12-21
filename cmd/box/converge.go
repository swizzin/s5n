package main

// converge.go is bootstrap's host-and-platform half, as one step both bootstrap and
// update run: the platform layer at one release's pins, k0s's unused components off,
// and the host guard's boot unit. bootstrap runs it once, after its first-install
// work; update runs it once per hop, at that hop's release's pins, before the hop's
// chart moves, and it asks nothing. The platform's own decision is what it applies, so
// a component the operator owns is probed and never upgraded.

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"

	"github.com/swizzin/s5n/internal/attention"
	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostapparmor"
	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/notice"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/update"
	"github.com/swizzin/s5n/internal/wait"
)

// converge is one release's host-and-platform half.
type converge struct {
	// record is the cluster record, which is also where the guard's answer, its
	// inputs and its boot unit live.
	record  string
	unitDir string
	// kubeconfig is the run's --kubeconfig, if it gave one: a path that is not the
	// record's stops the platform, as bootstrap's re-run refuses it.
	kubeconfig string
	// pins are the release's platform pins: every component box owns moves to them.
	pins release.Versions
	// acme points the certificates at a test server; empty in every real run.
	acme string
	// out is every line.
	out say.Reporter
	// confirm asks before the platform's own first write; nil never asks.
	confirm platform.Confirmer
	// holdPlan says the caller showed the plan in its own confirm (a migration asks
	// once for platform and apps), so the platform keeps quiet about it.
	holdPlan bool
	// guard is the guard's step when the platform plan carries it: bootstrap's
	// answer, or the question a host box did not install gets.
	guard *guardRun
	// turnOn is update's guard step: a box whose file has never answered gets the
	// rule written, proven and recorded after the platform. bootstrap's answer is the
	// plan's, so it leaves this nil.
	turnOn *guardTurnOn
	// idle says a plan that moves no release is nothing for this run: an update hop
	// whose release pins what is already deployed does not re-apply the manifests.
	idle bool
	// cluster is this run's platform decision; nil re-runs the recorded cluster, as a
	// second bootstrap does. A test replaces it.
	cluster func(ctx context.Context) (bootstrap.Result, error)
	// decision builds the platform's client set; nil builds the real ones.
	decision func(res bootstrap.Result) *platform.Decision
	// trim is the k0s step; nil is this host's.
	trim func(context.Context) (bootstrap.K0sTrimResult, error)
	// hop is the k0s move; nil is this host's, which runs k0s as root.
	hop func(context.Context, release.Versions) (bootstrap.K0sHopResult, error)
	// releaseBase is where a hop downloads k0s from; empty is k0s's own release page.
	releaseBase string
	// namespace and the grant/values paths locate the seedbox's workloads when a
	// confinement needs the apps recreated. Empty namespace loads it from the grant.
	namespace  string
	grantPath  string
	valuesPath string
	// appArmor is the host AppArmor bridge's seam: nil reads and changes this host.
	appArmor *hostAppArmorSeam
}

// hostAppArmorSeam is the host AppArmor bridge's test seam: zero fields read
// and change this host.
type hostAppArmorSeam struct {
	root       string
	run        func(ctx context.Context, name string, args ...string) error
	isRoot     func() bool
	current    func() string
	advertised func(ctx context.Context) bool
	ready      func(ctx context.Context) error
	runInput   func(ctx context.Context, input, name string, args ...string) error
	// recreateWorkloads recreates the stacked workloads after a confinement and
	// returns the app names; nil does the real Kubernetes scan and rollout.
	recreateWorkloads func(ctx context.Context) ([]string, error)
}

func (c converge) report() say.Reporter { return say.Or(c.out, nil) }

// run is one converge: k0s moves, k0s's unused components off, the platform at the pins,
// then the guard's boot unit. A failed k0s move stops here, because a chart of a cluster
// that did not come back is not one to move to; a failed platform step stops here; a
// failed trim is one warning, because the apps are unaffected by a component box does not
// use.
func (c converge) run(ctx context.Context) error {
	// The runtime bridge is installed or retired before the hop, so a k0s hop starts
	// under the drop-in.
	appArmor, err := c.prepareHostAppArmor(ctx)
	if err != nil {
		return err
	}
	wasConfined := appArmor && c.runtimeConfined(c.appArmorSeam())
	// The k0s hop goes first, here: it moves the cluster before anything is applied to
	// it.
	restarted, err := c.hopK0s(ctx)
	if err != nil {
		return err
	}
	if err := c.confineHostRuntime(ctx, appArmor, restarted, wasConfined); err != nil {
		return err
	}
	c.trimK0s(ctx)

	if !c.recorded() {
		return nil
	}
	res, err := c.clusterFor()(ctx)
	if err != nil {
		return err
	}
	if res.Action == bootstrap.ActionStop {
		// A recorded cluster that no longer answers is not one to write to.
		return errors.New(res.Reason)
	}
	d := c.decisionFor(res)
	plan, err := d.PlanFor(ctx, res.Platform)
	if err != nil {
		return err
	}
	if c.idle && !movesReleases(plan) {
		// Nothing to move: the manifests are the plan's, and an update that bumps no
		// platform pin does not re-apply them. The guard is still this run's.
		c.report().Detail("the platform is at this release's pins")
	} else {
		applied, err := d.ApplyPlan(ctx, plan)
		if err != nil {
			return err
		}
		if c.guard != nil {
			afterPlatform(ctx, applied, *c.guard, c.out)
		}
	}
	if c.turnOn != nil {
		c.turnOn.run(ctx)
	}
	return nil
}

// recorded is whether this run read the cluster record, which is what makes the
// platform box's to converge. A host with no record -- a user's update, which has
// namespaced credentials and no record of its own -- plans nothing and says nothing; a
// record that is there and cannot be read is one line in the log, never a screen row.
func (c converge) recorded() bool {
	rec, err := bootstrap.FilesystemRecords{Path: c.record}.Load()
	if err != nil {
		c.report().Detail("the platform is not converged: " + c.record + ": " + err.Error())
		return false
	}
	return rec != nil
}

// clusterFor is the platform decision: the caller's, already made, or the record's
// re-run, which is what a second bootstrap does.
func (c converge) clusterFor() func(context.Context) (bootstrap.Result, error) {
	if c.cluster != nil {
		return c.cluster
	}
	return func(ctx context.Context) (bootstrap.Result, error) {
		return recordedCluster(ctx, c.record, c.kubeconfig)
	}
}

// decisionFor is the platform's clients: the caller's when it built them (a guided
// install's plan belongs to one Decision), else this run's.
func (c converge) decisionFor(res bootstrap.Result) *platform.Decision {
	if c.decision != nil {
		return c.decision(res)
	}
	confirm := c.confirm
	if confirm == nil {
		// Converge never asks: anything that would need an answer is the plan's own
		// warning row, and the hop's chart still runs.
		confirm = answered{}
	}
	return platformDecision(res.Kubeconfig, res.Gateway.Class, c.acme, c.pins, res.Firewall, confirm, c.holdPlan, c.guard, c.out)
}

// movesReleases reports whether a plan moves a release: one box owns whose deployed
// version is not the pin, or one that is not installed at all. The manifests are
// written by every plan that has work, so they are not a reason to run one.
func movesReleases(plan platform.Plan) bool {
	for _, s := range plan.Steps {
		if s.Kind == platform.StepIssuers && s.Rekey {
			return true
		}
		if s.Kind != platform.StepRelease || s.Foreign {
			continue
		}
		if s.InstalledVersion == "" || !platform.AtPin(s.InstalledVersion, s.Release.Version) {
			return true
		}
	}
	return false
}

// recordedCluster is the decision a recorded cluster makes when it is read again: the
// same gates, probe and class a second bootstrap runs, so converge applies bootstrap's
// platform decision and never a copy of it.
func recordedCluster(ctx context.Context, record, kubeconfig string) (bootstrap.Result, error) {
	d := &bootstrap.Decision{
		Source: bootstrap.FilesystemSource{},
		NewProber: func(kc []byte) (bootstrap.Prober, error) {
			return bootstrap.NewHTTPProber(kc, false)
		},
		Records: bootstrap.FilesystemRecords{Path: record},
		// A record exists, so the installer is unreachable; a run that lost it writes
		// nothing.
		Install:  bootstrap.DryRunInstaller{},
		Firewall: bootstrap.Firewalld{},
	}
	res, err := d.Bootstrap(ctx, bootstrap.Options{Kubeconfig: kubeconfig})
	if err != nil {
		return res, err
	}
	return res, nil
}

// hopK0s moves the k0s this host runs to the version this hop's release pins, and puts
// the old version back when the new one does not come up. Only a cluster box installed is
// box's to move. A hop that did not come back stops the hop: the old version is running
// and the chart stays where it is, and the row names both the version and the log.
func (c converge) hopK0s(ctx context.Context) (bool, error) {
	rec, err := bootstrap.FilesystemRecords{Path: c.record}.Load()
	if err != nil {
		// trimK0s says why, once, and this step has nothing else to read.
		return false, nil
	}
	if rec == nil || rec.Source != bootstrap.SourceK0sManaged || c.pins.K0s == "" {
		return false, nil
	}
	hop := c.hop
	if hop == nil {
		// k0s's binary, unit and state are root's: the timer's run is what moves it, and
		// a run that is not root says so rather than failing the chart's move.
		if os.Geteuid() != 0 {
			c.report().Rows([]say.Row{{
				Mark:    say.MarkNeeds,
				Name:    k0sRowName,
				Facts:   []string{c.pins.K0s + " is pinned", "box moves k0s as root"},
				Command: sudoUpdate,
			}})
			return false, nil
		}
		hop = func(ctx context.Context, pins release.Versions) (bootstrap.K0sHopResult, error) {
			return bootstrap.K0sHop{Say: c.out, ReleaseBase: c.releaseBase}.Hop(ctx, pins)
		}
	}
	res, err := hop(ctx, c.pins)
	if err != nil {
		c.hopFailed(res, err)
		return false, err
	}
	if !res.Changed {
		return false, nil
	}
	c.report().Rows([]say.Row{{
		Mark:  say.MarkDone,
		Name:  k0sRowName,
		Facts: []string{res.From + " → " + res.To},
	}})
	return true, nil
}

// hopFailed is the one row a failed hop leaves: the version it is on now, and the log a
// person reads. A hop that could not put the old version back leads with that.
func (c converge) hopFailed(res bootstrap.K0sHopResult, err error) {
	facts := []string{"back on " + res.From}
	if !res.Restored {
		facts = []string{"k0s did not move, and " + res.From + " did not come back"}
	}
	if path := logPath(runLog); path != "" {
		facts = append(facts, "the log is "+path)
	}
	c.report().Rows([]say.Row{{
		Mark:  say.MarkFailed,
		Name:  k0sRowName,
		Facts: facts,
		Why:   err.Error(),
	}})
}

// hopCheck is what `box update --check` says about the k0s move: the row the real run
// would print, from the binary's own version and the release's pin.
type hopCheck struct {
	record string
	pins   release.Versions
	out    say.Reporter
	// Running reads the k0s binary's version; nil reads this host's.
	Running func() (string, error)
}

// run prints the row a real run would print, and changes nothing.
func (c hopCheck) run() {
	if row, ok := c.row(); ok {
		say.Or(c.out, nil).Rows([]say.Row{row})
	}
}

// row is decided from the record, the binary and the pin alone: a check reads no
// cluster. A release pinning a k0s the binary is not older than is no row.
func (c hopCheck) row() (say.Row, bool) {
	rec, err := bootstrap.FilesystemRecords{Path: c.record}.Load()
	if err != nil || rec == nil || rec.Source != bootstrap.SourceK0sManaged || c.pins.K0s == "" {
		return say.Row{}, false
	}
	running := c.Running
	if running == nil {
		running = func() (string, error) { return bootstrap.K0sRunningVersion(context.Background()) }
	}
	from, err := running()
	if err != nil {
		return say.Row{}, false
	}
	old, err := release.ParseK0sVersion(from)
	if err != nil {
		return say.Row{}, false
	}
	pinned, err := release.ParseK0sVersion(c.pins.K0s)
	if err != nil || !pinned.Newer(old) {
		return say.Row{}, false
	}
	return say.Row{
		Mark:  string(say.Change),
		Name:  k0sRowName,
		Facts: []string{from + " → " + c.pins.K0s},
	}, true
}

// trimK0s turns off the k0s components box never uses on a cluster box installed, and
// says which half it changed in one row. Every other box is left alone, because its
// k0s is not box's to change; a failure is a warning that names the one command that
// retries it, since the apps are unaffected.
func (c converge) trimK0s(ctx context.Context) {
	rec, err := bootstrap.FilesystemRecords{Path: c.record}.Load()
	if err != nil {
		c.trimFailed("the cluster record cannot be read: " + err.Error())
		return
	}
	if rec == nil || rec.Source != bootstrap.SourceK0sManaged {
		return
	}
	trim := c.trim
	if trim == nil {
		trim = func(ctx context.Context) (bootstrap.K0sTrimResult, error) {
			return bootstrap.K0sTrim{}.Trim(ctx)
		}
	}
	res, err := trim(ctx)
	if err != nil {
		c.trimFailed(err.Error())
		return
	}
	if res.ConfigEdit != "" {
		c.report().Rows([]say.Row{{
			Mark:  say.MarkNeeds,
			Name:  k0sRowName,
			Facts: []string{res.ConfigEdit},
		}})
	}
	if !res.Changed {
		return
	}
	var facts []string
	if res.Components {
		facts = append(facts, k0sDisabledPhrase()+" off")
	}
	if res.Config {
		facts = append(facts, "kube-router and kube-proxy metrics closed")
	}
	c.report().Rows([]say.Row{{
		Mark:  say.MarkDone,
		Name:  k0sRowName,
		Facts: facts,
	}})
}

// trimFailed is one row: what is still on, why the run could not turn it off, and the
// one command that tries again.
func (c converge) trimFailed(reason string) {
	c.report().Rows([]say.Row{{
		Mark:    say.MarkNeeds,
		Name:    k0sRowName,
		Facts:   []string{"unused components are still on"},
		Why:     reason,
		Command: sudoUpdate,
	}})
}

// hostGuardID is the one condition a guard that is not on leaves open.
const hostGuardID = "host-guard"

// guardTurnOn is what an update does about the host guard: a box whose record says box
// installed the cluster and whose file has never answered gets the rule written and
// proven, its boot unit installed and the answer written with the way back. Every other
// box is left alone, because the question is bootstrap's to ask.
type guardTurnOn struct {
	record   string
	unitDir  string
	planOnly bool
	conf     hostconf.Config
	// release is the box that turns it on, named in the comment: the file has to say
	// who did it.
	release string
	out     say.Reporter
	// Post tells root's notice address; nil posts nothing.
	Post    func(notice.Notice)
	Options notice.Options
	// Attention is the dashboard's record of the same condition; nil records
	// nothing.
	Attention attention.Recorder
	// Kubeconfig, Reads and Host are the guard's seams: nil builds the cluster read
	// from the run's kubeconfig, and a test passes fakes.
	Kubeconfig string
	Reads      func() (platform.GuardCluster, error)
	Host       platform.HostGuard
}

// run turns the guard on, or says once why it is not on. It returns nothing: the
// update's chart work runs either way, so a failure here is one warning.
func (g guardTurnOn) run(ctx context.Context) {
	if g.conf.GuardSet {
		return
	}
	rec, err := bootstrap.FilesystemRecords{Path: g.record}.Load()
	if err != nil {
		g.notOn(ctx, "the cluster record cannot be read: "+err.Error())
		return
	}
	if rec == nil || rec.Source != bootstrap.SourceK0sManaged {
		return
	}
	uids, err := hostguard.TrustedUIDs(hostguard.LinuxProc{})
	if err != nil {
		g.notOn(ctx, err.Error())
		return
	}
	reads := g.Reads
	if reads == nil {
		reads = func() (platform.GuardCluster, error) { return platform.NewGuardCluster(g.Kubeconfig) }
	}
	d := &platform.Decision{
		Say:        g.out,
		Guard:      platform.GuardState{On: true, Installed: true, Trusted: uids, StatePath: guardStatePath()},
		GuardReads: reads,
		HostGuard:  g.Host,
	}
	res := d.RunGuard(ctx)
	if !res.On {
		g.guardNotOn(ctx, res)
		return
	}
	installGuard(ctx, true, g.unitDir, g.record, g.planOnly, unitInLog{g.out})
	if err := g.saveAnswer(); err != nil {
		// The rule is on; only the record of who turned it on is missing, so the next
		// update writes the table again.
		say.Or(g.out, nil).Warn("the host guard is on, but box could not record it in " + hostconf.Path(g.record) + ": " + err.Error())
	}
	// What this run did, and the one way back: an update turns the guard on without
	// anyone answering, so it has to say how to undo it.
	say.Or(g.out, nil).Rows([]say.Row{
		{Mark: say.MarkDone, Name: guardRowName, Facts: []string{"on", "host processes cannot reach the pod network"}},
		{Mark: say.MarkNote, Name: "turn it off", Facts: []string{"set guard.host to off in " + hostconf.FileName + ", then"}, Command: sudoBootstrap},
	})
	g.tell(ctx, true, "")
}

// saveAnswer writes the on line into root's file; a host upgraded by hand has none, and
// the template is what bootstrap would have written.
func (g guardTurnOn) saveAnswer() error {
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

// guardNotOn is what an update says about a guard the platform could not turn
// on. A host that cannot filter packets was already said by the platform, once:
// nothing more on screen, and no notice repeated on every wake.
func (g guardTurnOn) guardNotOn(ctx context.Context, res platform.GuardResult) {
	if res.CannotFilter {
		// Status already says off, and a fact no run can change is not a
		// person's problem: clear what an earlier run recorded, and say nothing.
		g.keepRecord(ctx, func(r *attention.Record) { r.Close(hostGuardID) })
		return
	}
	g.notOn(ctx, res.Warning)
}

// notOn is the one warning, and the one notice, a guard that is not on leaves.
func (g guardTurnOn) notOn(ctx context.Context, reason string) {
	say.Or(g.out, nil).Warn("the host guard is not on: " + reason + "; this update carried on, and the next one tries again")
	g.tell(ctx, false, reason)
}

// tell posts the guard's sentence and records the same condition: one source,
// two outlets, so the webhook and the dashboard's banner agree.
func (g guardTurnOn) tell(ctx context.Context, on bool, reason string) {
	n := notice.Guard(g.Options, on, reason)
	if g.Post != nil {
		g.Post(n)
	}
	g.keepRecord(ctx, func(r *attention.Record) {
		if on {
			r.Close(hostGuardID)
			return
		}
		r.Open(attention.Notice{ID: hostGuardID, Event: n.Event, Text: n.Bare, Command: n.Command}, time.Now())
	})
}

// keepRecord is one edit of the dashboard's record; a failure is one line,
// because the update is the work.
func (g guardTurnOn) keepRecord(ctx context.Context, edit func(*attention.Record)) {
	if err := g.Attention.Apply(ctx, edit); err != nil {
		say.Or(g.out, nil).Warn("not recording what the dashboard shows: " + err.Error())
	}
}

// unitInLog is a reporter whose screen already carries the guard's row: the boot
// unit's own line is the log's.
type unitInLog struct{ say.Reporter }

func (u unitInLog) Muted(text string) { u.Detail(text) }

// guardCheck is what `box update --check` says about the host guard: the row the
// real run would plan, and nothing at all when it would do nothing.
func guardCheck(out say.Reporter, record string, conf hostconf.Config) {
	if row, ok := guardCheckRow(record, conf); ok {
		out.Rows([]say.Row{row})
	}
}

// guardCheckRow is what a check says, from the two facts a turn-on decides on: no
// answer in root's file, and a cluster box installed. Detection needs the cluster, so
// a check does not read it.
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

// convergeCheck is what `box update --check` says about the platform: one row per
// component the run would move to the release's pins, and nothing where it would move
// none. It reads the cluster and writes nothing.
func convergeCheck(ctx context.Context, c converge) error {
	if !c.recorded() {
		return nil
	}
	res, err := c.clusterFor()(ctx)
	if err != nil {
		return err
	}
	if res.Action == bootstrap.ActionStop {
		// The check is advisory: a cluster that no longer answers is status's row,
		// not something a check can plan around.
		c.report().Detail("the platform is not checked: " + res.Reason)
		return nil
	}
	plan, err := c.decisionFor(res).PlanFor(ctx, res.Platform)
	if err != nil {
		return err
	}
	var rows []say.Row
	for _, s := range plan.Steps {
		if s.Kind != platform.StepRelease || s.Foreign || s.InstalledVersion == "" {
			continue
		}
		if platform.AtPin(s.InstalledVersion, s.Release.Version) {
			continue
		}
		rows = append(rows, say.Row{
			Mark:  string(say.Change),
			Name:  s.Release.Name,
			Facts: []string{s.InstalledVersion + " → " + s.Release.Version},
		})
	}
	c.report().Rows(rows)
	return nil
}

// appArmorSeam is this run's host AppArmor seam, or this host's own when the
// caller set none.
func (c converge) appArmorSeam() hostAppArmorSeam {
	if c.appArmor != nil {
		return *c.appArmor
	}
	return hostAppArmorSeam{}
}

// rootOK reports whether this run may write root's host files.
func (s hostAppArmorSeam) rootOK() bool {
	if s.isRoot != nil {
		return s.isRoot()
	}
	return os.Geteuid() == 0
}

// prepareHostAppArmor installs the runtime bridge on a box-installed, enabled
// and restricted host, or retires it when the k0s release manages AppArmor
// itself. An external cluster's runtime is never touched.
func (c converge) prepareHostAppArmor(ctx context.Context) (bool, error) {
	seam := c.appArmorSeam()
	rec, err := bootstrap.FilesystemRecords{Path: c.record}.Load()
	if err != nil || rec == nil || rec.Source != bootstrap.SourceK0sManaged {
		return false, nil
	}
	if !seam.rootOK() {
		return false, nil
	}
	if c.appArmorRetired(ctx, seam) {
		if err := hostapparmor.Remove(ctx, hostapparmor.Options{Root: seam.root, Run: seam.run}); err != nil {
			return false, fmt.Errorf("retire the AppArmor runtime bridge: %w", err)
		}
		return false, nil
	}
	state := hostapparmor.Probe(seam.root)
	if _, err := hostapparmor.Ensure(ctx, hostapparmor.Options{Root: seam.root, Run: seam.run, RunInput: seam.runInput}); err != nil {
		if !state.Enabled || !state.Restricted {
			return false, fmt.Errorf("retire the AppArmor runtime bridge: %w", err)
		}
		return false, fmt.Errorf("confine k0s with the AppArmor runtime profile: %w", err)
	}
	return state.Enabled && state.Restricted, nil
}

// appArmorRetired reports whether the hop's pin reaches the retirement
// release or the running k0s binary advertises box's replacement.
func (c converge) appArmorRetired(ctx context.Context, seam hostAppArmorSeam) bool {
	if bootstrap.K0sManagesAppArmor(c.pins.K0s) {
		return true
	}
	if seam.advertised != nil {
		return seam.advertised(ctx)
	}
	return bootstrap.K0sAdvertisesAppArmorManagement(ctx, bootstrap.K0sBinaryPath)
}

// runtimeLabel reads the running k0s/containerd AppArmor label through the seam.
func (c converge) runtimeLabel(seam hostAppArmorSeam) string {
	if seam.current != nil {
		return seam.current()
	}
	return runningK0sLabel()
}

// runtimeConfined reports whether the running k0s/containerd is already under
// box's runtime profile.
func (c converge) runtimeConfined(seam hostAppArmorSeam) bool {
	return confinedByS5NRuntime(c.runtimeLabel(seam))
}

// confineHostRuntime restarts k0s once under the drop-in when the bridge is
// active and no hop restarted it under the drop-in, then recreates only the
// workloads whose pods carry a stacked host profile. The restart and the
// targeted rollout finish before the trim and platform read the cluster.
func (c converge) confineHostRuntime(ctx context.Context, active, hopRestarted, wasConfined bool) error {
	if !active || wasConfined {
		return nil
	}
	seam := c.appArmorSeam()
	if !hopRestarted {
		if err := runHostCommand(ctx, seam.run, "systemctl", "restart", "k0scontroller"); err != nil {
			return fmt.Errorf("restarting k0s under the AppArmor runtime profile: %w", err)
		}
		ready := seam.ready
		if ready == nil {
			ready = waitForK0sAPI
		}
		if err := ready(ctx); err != nil {
			return fmt.Errorf("waiting for the k0s API after the AppArmor runtime restart: %w", err)
		}
	}
	apps, err := c.recreateSeedboxWorkloads(ctx, seam)
	if err != nil {
		return fmt.Errorf("recreate the apps under the AppArmor runtime profile: %w", err)
	}
	fact := "restarted under the " + hostapparmor.ProfileName + " profile; nothing to recreate"
	if len(apps) > 0 {
		fact = "restarted under the " + hostapparmor.ProfileName + " profile; recreated " + strings.Join(apps, ", ")
	}
	c.report().Rows([]say.Row{{
		Mark:  say.MarkDone,
		Name:  k0sRowName,
		Facts: []string{fact},
	}})
	return nil
}

// recreateSeedboxWorkloads finds container processes whose AppArmor label
// stacks a host path profile inside containerd's profile, maps them to their
// pods and recreates only those pods' owning Deployments or StatefulSets.
func (c converge) recreateSeedboxWorkloads(ctx context.Context, seam hostAppArmorSeam) ([]string, error) {
	if seam.recreateWorkloads != nil {
		return seam.recreateWorkloads(ctx)
	}
	namespace, err := c.seedboxNamespace()
	if err != nil {
		return nil, err
	}
	if namespace == "" {
		return nil, nil
	}
	kc, err := resolveKubeconfig(c.kubeconfig, c.record)
	if err != nil {
		return nil, err
	}
	cs, err := kube.Clientset(kc)
	if err != nil {
		return nil, fmt.Errorf("workload client for %s: %w", namespace, err)
	}
	return recreateStackedWorkloads(ctx, cs, namespace, stackedCgroups("/proc"), update.DefaultHealthWait, 2*time.Second)
}

// seedboxNamespace is the namespace whose workloads the confinement recreates:
// the field when set, else the grant's namespace, else none for a bootstrap
// that has not written a seedbox yet.
func (c converge) seedboxNamespace() (string, error) {
	if c.namespace != "" {
		return c.namespace, nil
	}
	if c.grantPath == "" {
		return "", nil
	}
	if _, err := os.Stat(c.grantPath); errors.Is(err, os.ErrNotExist) {
		return "", nil
	} else if err != nil {
		return "", fmt.Errorf("stat %s: %w", c.grantPath, err)
	}
	sb, err := seedbox.Load(c.grantPath, c.valuesPath)
	if err != nil {
		return "", fmt.Errorf("load seedbox for the AppArmor rollout: %w", err)
	}
	return sb.Namespace()
}

// stackedHostProfile parses a label of the form
// "<containerd profile>//&<host profile> (enforce)" and reports the stacked
// host profile name unless it is the harmless "unconfined".
func stackedHostProfile(label string) (string, bool) {
	label = strings.TrimSpace(label)
	i := strings.Index(label, "//&")
	if i < 0 {
		return "", false
	}
	name := label[i+3:]
	if j := strings.IndexAny(name, " (/"); j >= 0 {
		name = name[:j]
	}
	name = strings.TrimSpace(name)
	if name == "" || name == "unconfined" {
		return "", false
	}
	return name, true
}

// stackedCgroups scans procRoot for processes whose AppArmor label stacks a
// host path profile and returns their cgroup lines.
func stackedCgroups(procRoot string) []string {
	entries, err := os.ReadDir(procRoot)
	if err != nil {
		return nil
	}
	seen := map[string]bool{}
	var out []string
	for _, entry := range entries {
		if !entry.IsDir() || !allDigits(entry.Name()) {
			continue
		}
		dir := filepath.Join(procRoot, entry.Name())
		label := readProcFile(filepath.Join(dir, "attr/apparmor/current"))
		if label == "" {
			label = readProcFile(filepath.Join(dir, "attr/current"))
		}
		if _, ok := stackedHostProfile(label); !ok {
			continue
		}
		cgroup := readProcFile(filepath.Join(dir, "cgroup"))
		if cgroup != "" && !seen[cgroup] {
			seen[cgroup] = true
			out = append(out, cgroup)
		}
	}
	sort.Strings(out)
	return out
}

func allDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

const (
	kindDeployment      = "deployment"
	kindStatefulSet     = "statefulset"
	ownerKindDeployment = "Deployment"
)

type workloadTarget struct {
	kind string
	name string
}

type stackedPod struct {
	name string
	uid  types.UID
}

// recreateStackedWorkloads deletes every pod in namespace whose process
// carries a stacked host profile, then waits until each owning Deployment or
// StatefulSet has a Ready replacement pod with a new UID. It returns the
// sorted app names it recreated.
func recreateStackedWorkloads(ctx context.Context, cs kubernetes.Interface, namespace string, cgroups []string, budget, poll time.Duration) ([]string, error) {
	if len(cgroups) == 0 {
		return nil, nil
	}
	pods, err := cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return nil, fmt.Errorf("list pods in %s: %w", namespace, err)
	}
	targets := map[workloadTarget]map[types.UID]bool{}
	apps := map[string]bool{}
	var stacked []stackedPod
	for i := range pods.Items {
		pod := &pods.Items[i]
		if !podInCgroups(pod.UID, cgroups) {
			continue
		}
		target, app, ok, err := owningWorkload(ctx, cs, namespace, pod)
		if err != nil {
			return nil, err
		}
		if !ok {
			// A Job or bare pod is short-lived: its next run starts under the
			// confined runtime, so there is nothing to recreate here.
			continue
		}
		if targets[target] == nil {
			targets[target] = map[types.UID]bool{}
		}
		targets[target][pod.UID] = true
		stacked = append(stacked, stackedPod{name: pod.Name, uid: pod.UID})
		if app == "" {
			app = target.name
		}
		apps[app] = true
	}
	if len(targets) == 0 {
		return nil, nil
	}
	sort.Slice(stacked, func(i, j int) bool { return stacked[i].name < stacked[j].name })
	for _, pod := range stacked {
		uid := pod.uid
		err := cs.CoreV1().Pods(namespace).Delete(ctx, pod.name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &uid},
		})
		if err != nil && !apierrors.IsNotFound(err) {
			return nil, fmt.Errorf("delete stacked pod %s in %s: %w", pod.name, namespace, err)
		}
	}
	var notReady []string
	waited, err := wait.Until(ctx, budget, poll, func(ctx context.Context) (bool, error) {
		ready, not, err := replacementsReady(ctx, cs, namespace, targets)
		if err != nil {
			return false, err
		}
		notReady = not
		return ready, nil
	})
	if err != nil {
		return nil, err
	}
	if !waited.Done {
		return nil, fmt.Errorf("the recreated workloads are not ready %s after the AppArmor restart: %s", budget, strings.Join(notReady, ", "))
	}
	names := make([]string, 0, len(apps))
	for app := range apps {
		names = append(names, app)
	}
	sort.Strings(names)
	return names, nil
}

// replacementsReady reports whether every target has at least as many Ready
// pods with new UIDs as pods deleted for it. A target still waiting names the
// replacement pod and the init or app container keeping it from Ready.
func replacementsReady(ctx context.Context, cs kubernetes.Interface, namespace string, old map[workloadTarget]map[types.UID]bool) (bool, []string, error) {
	pods, err := cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return false, nil, fmt.Errorf("list pods in %s: %w", namespace, err)
	}
	needDeployments := false
	for target := range old {
		if target.kind == kindDeployment {
			needDeployments = true
			break
		}
	}
	replicaOwners := map[string]string{}
	if needDeployments {
		sets, err := cs.AppsV1().ReplicaSets(namespace).List(ctx, metav1.ListOptions{})
		if err != nil {
			return false, nil, fmt.Errorf("list ReplicaSets in %s: %w", namespace, err)
		}
		for i := range sets.Items {
			rs := &sets.Items[i]
			for _, ref := range rs.OwnerReferences {
				if ref.Kind == ownerKindDeployment {
					replicaOwners[rs.Name] = ref.Name
					break
				}
			}
		}
	}
	ready := map[workloadTarget]int{}
	pending := map[workloadTarget][]*corev1.Pod{}
	for i := range pods.Items {
		pod := &pods.Items[i]
		target, ok := podWorkloadTarget(pod, replicaOwners)
		if !ok {
			continue
		}
		oldUIDs, tracked := old[target]
		if !tracked {
			continue
		}
		if pod.DeletionTimestamp == nil && podRunningAndReady(pod) && !oldUIDs[pod.UID] {
			ready[target]++
			continue
		}
		pending[target] = append(pending[target], pod)
	}
	keys := make([]workloadTarget, 0, len(old))
	for target := range old {
		keys = append(keys, target)
	}
	sort.Slice(keys, func(i, j int) bool {
		return keys[i].kind+"/"+keys[i].name < keys[j].kind+"/"+keys[j].name
	})
	var notReady []string
	for _, target := range keys {
		if ready[target] < len(old[target]) {
			entry := target.kind + "/" + target.name
			if detail := waitingReplacement(pending[target], old[target]); detail != "" {
				entry += " (" + detail + ")"
			}
			notReady = append(notReady, entry)
		}
	}
	return len(notReady) == 0, notReady, nil
}

// waitingReplacement names the replacement pod a target is waiting on, never
// an old pod being deleted; the kubelet's init or app container state is what
// says why the pod is not Ready yet.
func waitingReplacement(pods []*corev1.Pod, old map[types.UID]bool) string {
	var best *corev1.Pod
	for _, pod := range pods {
		if pod.DeletionTimestamp != nil || old[pod.UID] {
			continue
		}
		if best == nil || pod.Name < best.Name {
			best = pod
		}
	}
	if best == nil {
		return ""
	}
	return podWaitDetail(best)
}

// podWaitDetail names the container holding a pod before Ready: a running or
// waiting init container (for example wait-for-login), then the app container,
// then the pod's own phase or Ready condition.
func podWaitDetail(pod *corev1.Pod) string {
	for _, st := range pod.Status.InitContainerStatuses {
		if detail := containerWaitDetail(st, "init container"); detail != "" {
			return pod.Name + ": " + detail
		}
	}
	for _, st := range pod.Status.ContainerStatuses {
		if detail := containerWaitDetail(st, "container"); detail != "" {
			return pod.Name + ": " + detail
		}
	}
	if pod.Status.Phase != "" && pod.Status.Phase != corev1.PodRunning {
		return pod.Name + ": pod is " + strings.ToLower(string(pod.Status.Phase))
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady && cond.Status != corev1.ConditionTrue && cond.Reason != "" {
			return pod.Name + ": pod is not Ready (" + cond.Reason + ")"
		}
	}
	return pod.Name + ": not Ready"
}

// containerWaitDetail describes a container that has not finished its job: a
// waiting reason, a non-zero exit, or a container still running before Ready.
func containerWaitDetail(st corev1.ContainerStatus, role string) string {
	switch {
	case st.State.Waiting != nil:
		reason := strings.TrimSpace(st.State.Waiting.Reason)
		if reason == "" {
			reason = "waiting"
		}
		return role + " " + st.Name + " is waiting (" + reason + ")"
	case st.State.Terminated != nil && st.State.Terminated.ExitCode != 0:
		line := fmt.Sprintf("%s %s exited %d", role, st.Name, st.State.Terminated.ExitCode)
		if reason := strings.TrimSpace(st.State.Terminated.Reason); reason != "" {
			line += " (" + reason + ")"
		}
		return line
	case st.State.Running != nil:
		if role == "init container" {
			return role + " " + st.Name + " is running"
		}
		return role + " " + st.Name + " is running, not Ready"
	}
	return ""
}

// podWorkloadTarget maps a live pod to its Deployment or StatefulSet through
// its owner references; replicaOwners maps ReplicaSet names to their Deployment.
func podWorkloadTarget(pod *corev1.Pod, replicaOwners map[string]string) (workloadTarget, bool) {
	for _, ref := range pod.OwnerReferences {
		switch ref.Kind {
		case "StatefulSet":
			return workloadTarget{kind: kindStatefulSet, name: ref.Name}, true
		case ownerKindDeployment:
			return workloadTarget{kind: kindDeployment, name: ref.Name}, true
		case "ReplicaSet":
			if name, ok := replicaOwners[ref.Name]; ok {
				return workloadTarget{kind: kindDeployment, name: name}, true
			}
		}
	}
	return workloadTarget{}, false
}

func podInCgroups(uid types.UID, cgroups []string) bool {
	id := string(uid)
	under := strings.ReplaceAll(id, "-", "_")
	for _, cgroup := range cgroups {
		if strings.Contains(cgroup, id) || strings.Contains(cgroup, under) {
			return true
		}
	}
	return false
}

// podRunningAndReady reports whether the kubelet has the pod Running with its
// Ready condition true.
func podRunningAndReady(pod *corev1.Pod) bool {
	if pod.Status.Phase != corev1.PodRunning {
		return false
	}
	for _, cond := range pod.Status.Conditions {
		if cond.Type == corev1.PodReady {
			return cond.Status == corev1.ConditionTrue
		}
	}
	return false
}

// owningWorkload returns the Deployment or StatefulSet owning a stacked pod. A
// Job's pod or a bare pod has none (ok is false): it is short-lived and its next
// run starts under the confined runtime. A ReplicaSet without a Deployment is
// unexpected and an error.
func owningWorkload(ctx context.Context, cs kubernetes.Interface, namespace string, pod *corev1.Pod) (target workloadTarget, app string, ok bool, err error) {
	app = pod.Labels["s5n.io/app"]
	if app == "" {
		app = pod.Labels["app.kubernetes.io/name"]
	}
	for _, ref := range pod.OwnerReferences {
		switch ref.Kind {
		case "StatefulSet":
			return workloadTarget{kind: kindStatefulSet, name: ref.Name}, app, true, nil
		case ownerKindDeployment:
			return workloadTarget{kind: kindDeployment, name: ref.Name}, app, true, nil
		case "ReplicaSet":
			rs, err := cs.AppsV1().ReplicaSets(namespace).Get(ctx, ref.Name, metav1.GetOptions{})
			if err != nil {
				return workloadTarget{}, "", false, fmt.Errorf("read ReplicaSet %s of pod %s in %s: %w", ref.Name, pod.Name, namespace, err)
			}
			for _, owner := range rs.OwnerReferences {
				if owner.Kind == ownerKindDeployment {
					return workloadTarget{kind: kindDeployment, name: owner.Name}, app, true, nil
				}
			}
			return workloadTarget{}, "", false, fmt.Errorf("ReplicaSet %s of pod %s has no owning Deployment", ref.Name, pod.Name)
		}
	}
	return workloadTarget{}, app, false, nil
}

// confinedByS5NRuntime reports whether an AppArmor process label names box's
// runtime profile, with or without a mode suffix.
func confinedByS5NRuntime(label string) bool {
	label = strings.TrimSpace(label)
	return label == hostapparmor.ProfileName || strings.HasPrefix(label, hostapparmor.ProfileName+" (")
}

// runningK0sLabel reads the running controller's AppArmor label, or
// containerd's when no k0s process is visible.
func runningK0sLabel() string {
	entries, err := os.ReadDir("/proc")
	if err != nil {
		return ""
	}
	containerdLabel := ""
	for _, entry := range entries {
		if !entry.IsDir() {
			continue
		}
		pid := entry.Name()
		digits := pid != ""
		for _, r := range pid {
			if r < '0' || r > '9' {
				digits = false
				break
			}
		}
		if !digits {
			continue
		}
		comm := readProcFile("/proc/" + pid + "/comm")
		if comm != "k0s" && comm != "containerd" {
			continue
		}
		label := readProcFile("/proc/" + pid + "/attr/apparmor/current")
		if label == "" {
			label = readProcFile("/proc/" + pid + "/attr/current")
		}
		if label == "" {
			continue
		}
		if comm == "k0s" {
			return label
		}
		if containerdLabel == "" {
			containerdLabel = label
		}
	}
	return containerdLabel
}

func readProcFile(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(data))
}

// waitForK0sAPI polls the admin kubeconfig until the restarted controller
// answers, within the same budget the k0s trim restart uses.
func waitForK0sAPI(ctx context.Context) error {
	ready := bootstrap.APIReadiness{ConfigPath: bootstrap.K0sAdminConfig}
	timeout, interval := bootstrap.DefaultTrimTimeout, bootstrap.DefaultTrimInterval
	var last error
	waited, err := wait.Until(ctx, timeout, interval, func(ctx context.Context) (bool, error) {
		last = ready.Ready(ctx)
		return last == nil, nil
	})
	if err != nil {
		return err
	}
	if waited.Done {
		return nil
	}
	return fmt.Errorf("the k0s API is not ready %s after the restart: %w", timeout, last)
}

// runHostCommand runs one host command through the seam or this host.
func runHostCommand(ctx context.Context, run func(context.Context, string, ...string) error, name string, args ...string) error {
	if run != nil {
		return run(ctx, name, args...)
	}
	out, err := exec.CommandContext(ctx, name, args...).CombinedOutput()
	if err != nil {
		if said := strings.TrimSpace(string(out)); said != "" {
			return fmt.Errorf("%s %s: %v: %s", name, strings.Join(args, " "), err, said)
		}
		return fmt.Errorf("%s %s: %w", name, strings.Join(args, " "), err)
	}
	return nil
}
