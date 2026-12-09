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
	"os"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/notice"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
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
}

func (c converge) report() say.Reporter { return say.Or(c.out, nil) }

// run is one converge: k0s moves, k0s's unused components off, the platform at the pins,
// then the guard's boot unit. A failed k0s move stops here, because a chart of a cluster
// that did not come back is not one to move to; a failed platform step stops here; a
// failed trim is one warning, because the apps are unaffected by a component box does not
// use.
func (c converge) run(ctx context.Context) error {
	// The k0s hop goes first, here: it moves the cluster before anything is applied to
	// it.
	if err := c.hopK0s(ctx); err != nil {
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
func (c converge) hopK0s(ctx context.Context) error {
	rec, err := bootstrap.FilesystemRecords{Path: c.record}.Load()
	if err != nil {
		// trimK0s says why, once, and this step has nothing else to read.
		return nil
	}
	if rec == nil || rec.Source != bootstrap.SourceK0sManaged || c.pins.K0s == "" {
		return nil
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
			return nil
		}
		hop = func(ctx context.Context, pins release.Versions) (bootstrap.K0sHopResult, error) {
			return bootstrap.K0sHop{Say: c.out, ReleaseBase: c.releaseBase}.Hop(ctx, pins)
		}
	}
	res, err := hop(ctx, c.pins)
	if err != nil {
		c.hopFailed(res, err)
		return err
	}
	if !res.Changed {
		return nil
	}
	c.report().Rows([]say.Row{{
		Mark:  say.MarkDone,
		Name:  k0sRowName,
		Facts: []string{res.From + " → " + res.To},
	}})
	return nil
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
		Guard:      platform.GuardState{On: true, Installed: true, Trusted: uids, StatePath: guardStatePath()},
		GuardReads: reads,
		HostGuard:  g.Host,
	}
	res := d.RunGuard(ctx)
	if !res.On {
		g.guardNotOn(res)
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
	if g.Post != nil {
		g.Post(notice.Guard(g.Options, true, ""))
	}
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
func (g guardTurnOn) guardNotOn(res platform.GuardResult) {
	if res.CannotFilter {
		return
	}
	g.notOn(res.Warning)
}

// notOn is the one warning, and the one notice, a guard that is not on leaves.
func (g guardTurnOn) notOn(reason string) {
	say.Or(g.out, nil).Warn("the host guard is not on: " + reason + "; this update carried on, and the next one tries again")
	if g.Post != nil {
		g.Post(notice.Guard(g.Options, false, reason))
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
