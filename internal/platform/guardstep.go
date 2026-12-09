package platform

// The host guard's place in the platform layer: one step whose plan line names
// the networks and the trusted uids, one question before the layer's own confirm
// when root's file has no answer, and the proof that it works, as root and as an
// unprivileged uid.
//
// The write itself is the host's (HostGuard, cmd/box's nftables writer): this file
// decides what to write and what the result means, so a fake host seam covers
// every branch without a socket.

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/hostguard"
)

// The guard's two steps: the write, and the removal an off box asks for.
const (
	StepGuard       StepKind = "host-guard"
	StepGuardRemove StepKind = "host-guard-remove"
)

// UnlessGuard is the guard step's condition while the question is open: the plan
// prints it as one, and the answer settles it.
const UnlessGuard Condition = "unless you say no"

// GuardState is what a run knows about the guard before its first write.
type GuardState struct {
	// Spec is detection's answer: the networks, and the uids and exemptions
	// merged in from the host.
	Spec hostguard.Spec
	// Trusted is the uids the host's process table gave (hostguard.TrustedUIDs),
	// merged into Spec by detection.
	Trusted []int
	// TrustedError is why those uids could not be read: a rule trusting only
	// root can refuse the API server's own dials, so no rule is the answer.
	TrustedError string
	// Targets are the addresses the proof dials.
	Targets []string
	// Warning is why there is no guard step; printed with the plan.
	Warning string
	// On is the answer root's file holds; Ask says it holds none, so this run
	// asks once and keeps the answer with Save.
	On bool
	// Off is the file's no: this run removes the table and the boot unit.
	Off bool
	Ask bool
	// SaveNow is the answer this run decided without asking (--yes, or a cluster
	// box installed itself): Save runs with no question, so no later run asks.
	SaveNow bool
	// Save writes the answer to root's config; nil when this run cannot.
	Save func(on bool) error
	// Installed says box installed this cluster: a refused write or a proof that
	// does not hold then fails the step instead of warning.
	Installed bool
	// PlanOnly shows the plan and writes nothing: the e2e's switch.
	PlanOnly bool
	// StatePath is where a host that cannot filter packets is recorded; empty
	// is hostguard.StatePath.
	StatePath string
	// Record is the file the boot unit replays at boot, hostguard.Path of the cluster
	// record; empty means box cannot tell what the host already loads.
	Record string
	// Now stamps that record; nil is time.Now.
	Now func() time.Time
}

// HostGuard is the host's half: the table, its record, and the connection proof.
// A run that may not touch the packet filter has none.
type HostGuard interface {
	// Write records the inputs where the boot unit reads them and replaces the
	// table with one batch.
	Write(ctx context.Context, spec hostguard.Spec) error
	// Remove deletes the table and the record; absent is not an error.
	Remove(ctx context.Context) error
	// Prove dials each target as root (it must answer) and as an unprivileged uid
	// (it must be refused).
	Prove(ctx context.Context, targets []string) (Proof, error)
}

// Proof is what the guard's connection test found.
type Proof struct {
	// RootConnected says every target answered root. False with an empty Warning
	// means root itself was refused: not "could not test", but a table refusing
	// the wrong uid.
	RootConnected bool
	// UnprivilegedConnected says an unprivileged uid still reached a target.
	UnprivilegedConnected bool
	// Evidence is what the host seam saw when an unprivileged uid reached one: the
	// address, the table the host ran, conntrack's entry for the tuple. Printed
	// with the failure, because the cause is in one of them.
	Evidence []string
	// Warning says why the proof could not run at all (no target, no way to
	// change uid); it is never a pass.
	Warning string
}

// detectGuard reads the cluster and puts the guard's step in the plan: the
// write, the removal an off file asks for, or nothing and a warning that says
// why. A plan-only run still detects and checks; it plans no removal, since it
// writes nothing.
func (d *Decision) detectGuard(ctx context.Context, plan *Plan) {
	g := &d.Guard
	if g.PlanOnly && !g.On && !g.Ask {
		// A plan-only run writes nothing, so an off box's removal is not planned.
		return
	}
	if g.Off {
		plan.Steps = append([]Step{{
			Kind: StepGuardRemove,
			What: "removing the host guard",
			Plan: "host guard: off, so any process on this host can reach every app without the login",
		}}, plan.Steps...)
		return
	}
	if g.TrustedError != "" {
		g.Warning = "the host guard is not available: " + g.TrustedError
		plan.Warnings = append(plan.Warnings, g.Warning)
		return
	}
	if d.GuardReads == nil {
		return
	}
	spec, err := d.readGuard(ctx)
	if err != nil {
		g.Warning = "the host guard is not available: " + err.Error()
		plan.Warnings = append(plan.Warnings, g.Warning)
		return
	}
	g.Spec = spec
	text := "host guard: restricts pod network access from the host"
	if g.Ask {
		// The question's own words are the ones box has always asked it in; the
		// fact box states itself says what the guard restricts.
		text = "host guard: host processes cannot reach the pod network"
	}
	step := Step{
		Kind: StepGuard,
		// A host already loading this table has the guard: the step re-asserts it.
		Already: d.guardRecorded(spec),
		What:    "the host guard (" + spec.String() + ")",
		Plan:    text,
	}
	if g.Ask {
		step.Unless = UnlessGuard
	}
	// Last, not first: the proof dials the Gateway's own pod and Service, which
	// this run installs, so the step that proves the rule comes after them.
	plan.Steps = append(plan.Steps, step)
}

// guardRecorded reports whether the record the boot unit replays already holds this
// table: a host that loads it at boot has the guard, and this run's write is the
// re-assertion of a rule that is there. A file box did not write, or one it cannot
// read, is not a claim the plan makes.
func (d *Decision) guardRecorded(spec hostguard.Spec) bool {
	if d.Guard.Record == "" {
		return false
	}
	raw, err := os.ReadFile(d.Guard.Record)
	if err != nil {
		return false
	}
	if _, err := hostguard.Parse(d.Guard.Record, raw); err != nil {
		return false
	}
	return bytes.Equal(raw, hostguard.Render(spec))
}

// readGuard is detection: the networks, the exemptions, and the live check that
// every address the cluster hands out is inside them.
func (d *Decision) readGuard(ctx context.Context) (hostguard.Spec, error) {
	read, err := d.GuardReads()
	if err != nil {
		return hostguard.Spec{}, err
	}
	spec, err := read.Networks(ctx)
	if err != nil {
		return hostguard.Spec{}, err
	}
	exempt, err := read.Exemptions(ctx)
	if err != nil {
		return hostguard.Spec{}, err
	}
	outside, err := read.Outside(ctx, spec)
	if err != nil {
		return hostguard.Spec{}, err
	}
	if len(outside) > 0 {
		return hostguard.Spec{}, errors.New(strings.Join(outside, ", ") + ": outside the cluster's pod and service networks, so a rule box writes would not cover this cluster")
	}
	if spec.Empty() {
		return hostguard.Spec{}, errors.New("the cluster reports no pod or service network")
	}
	spec.Trusted = d.Guard.Trusted
	spec.Exempt = exempt
	return hostguard.Normalize(spec)
}

// guardTargets is what the proof dials, read when the step runs: the Gateway's
// pod and Service exist by then, and not at the top of the plan.
func (d *Decision) guardTargets(ctx context.Context) []string {
	if d.GuardReads == nil {
		return d.Guard.Targets
	}
	read, err := d.GuardReads()
	if err != nil {
		return d.Guard.Targets
	}
	targets, err := read.Targets(ctx)
	if err != nil {
		return d.Guard.Targets
	}
	return targets
}

// guardCoverage reads every live pod address and Service ClusterIP against the sets
// this run wrote, read when the step runs: detection's own check runs at the top of the
// plan, before the pods that need it exist.
func (d *Decision) guardCoverage(ctx context.Context) ([]string, error) {
	if d.GuardReads == nil {
		return nil, nil
	}
	read, err := d.GuardReads()
	if err != nil {
		return nil, err
	}
	return read.Outside(ctx, d.Guard.Spec)
}

// coverageVerdict is a coverage as one sentence, "" when every address is inside: the
// first address, and how many others, so the one line on screen is actionable.
func coverageVerdict(outside []string) string {
	if len(outside) == 0 {
		return ""
	}
	msg := "the host guard is written, but the cluster has an address outside its networks: " + outside[0]
	if more := len(outside) - 1; more > 0 {
		msg += fmt.Sprintf(" and %d more", more)
	}
	return msg
}

// coverageDetail is what a failed coverage prints: one line per address, then the
// networks the table was written for.
func coverageDetail(outside []string, spec hostguard.Spec) []string {
	out := append([]string{}, outside...)
	return append(out, "the table covers "+strings.Join(spec.Networks(), ", "))
}

// guardStep is the index of the guard's write or removal, -1 for none.
func guardStep(plan Plan) int {
	for i, s := range plan.Steps {
		if s.Kind == StepGuard || s.Kind == StepGuardRemove {
			return i
		}
	}
	return -1
}

// askGuard asks the one question a file with no answer gets, before the layer's
// own confirm, and keeps the answer. A no drops the step: nothing was written. It
// reports whether it asked. An answer this run decided itself is kept instead of
// asked, so the file carries it and no later run asks again.
func (d *Decision) askGuard(plan *Plan) (bool, error) {
	g := &d.Guard
	if g.PlanOnly || guardStep(*plan) < 0 {
		return false, nil
	}
	if !g.Ask {
		if !g.SaveNow {
			return false, nil
		}
		g.SaveNow = false
		return false, d.keepGuardAnswer()
	}
	ok, err := d.Confirm.Ask("keep host processes out of the pod network?", true)
	if err != nil {
		return false, err
	}
	g.On = ok
	g.Ask = false
	if err := d.keepGuardAnswer(); err != nil {
		return true, err
	}
	if !ok {
		*plan = dropGuard(*plan)
	}
	return true, nil
}

// keepGuardAnswer writes the answer into root's config, where the next run reads
// it instead of asking.
func (d *Decision) keepGuardAnswer() error {
	g := &d.Guard
	if g.Save == nil {
		return nil
	}
	if err := g.Save(g.On); err != nil {
		return fmt.Errorf("keep the host guard's answer: %w", err)
	}
	return nil
}

// dropGuard removes the guard's step from a plan whose question was answered no.
// Every other step keeps its own condition.
func dropGuard(plan Plan) Plan {
	steps := make([]Step, 0, len(plan.Steps))
	for _, s := range plan.Steps {
		if s.Kind == StepGuard || s.Kind == StepGuardRemove {
			continue
		}
		steps = append(steps, s)
	}
	plan.Steps = steps
	return plan
}

// applyGuard is the step: write, then prove. A host that does not run the guard
// fails the step only where box installed the cluster; elsewhere it is a warning
// that names what was not done and the command that would.
func (d *Decision) applyGuard(ctx context.Context) error {
	g := d.Guard
	r := d.report()
	if g.PlanOnly {
		r.Detail("host guard: plan only, so box wrote no rule and ran no proof")
		return nil
	}
	if d.HostGuard == nil {
		return errors.New("the plan writes the host guard and this run has no way to change the host's packet filter")
	}
	r.Detail("writing the host guard: " + g.Spec.String())
	if err := d.HostGuard.Write(ctx, g.Spec); err != nil {
		if errors.Is(err, hostguard.ErrNoPacketFilter) {
			// No table and no boot unit; root's answer is left exactly as it was.
			d.guardCannotFilter()
			d.Guard.On = false
			return nil
		}
		if g.Installed {
			return fmt.Errorf("the host guard: %w", err)
		}
		r.Warn("host guard not written: " + guardAdvice(err))
		return nil
	}
	d.guardFilterWorks()
	d.Guard.On = true
	if err := d.guardCovers(ctx); err != nil {
		return err
	}
	targets := d.guardTargets(ctx)
	proof, err := d.HostGuard.Prove(ctx, targets)
	if err != nil {
		proof = Proof{Warning: err.Error()}
	}
	return d.guardProof(proof, targets)
}

// guardCovers is the second proof: every live pod address and Service ClusterIP inside
// the sets this run wrote. A dial proves the rule where it pointed; a set that misses
// an address refuses nothing for it, and the check at the top of the plan ran before
// these pods existed.
func (d *Decision) guardCovers(ctx context.Context) error {
	outside, err := d.guardCoverage(ctx)
	if err != nil {
		d.report().Warn("the host guard's coverage is not proven: " + err.Error())
		return nil
	}
	msg := coverageVerdict(outside)
	if msg == "" {
		d.report().Detail("the host guard covers every address the cluster hands out")
		return nil
	}
	r := d.report()
	for _, line := range coverageDetail(outside, d.Guard.Spec) {
		r.Detail(line)
	}
	if d.Guard.Installed {
		return errors.New(msg)
	}
	r.Warn(msg)
	return nil
}

// guardProof reads the proof: a pass, a warning, or a failure where box owns the
// cluster.
func (d *Decision) guardProof(proof Proof, targets []string) error {
	r := d.report()
	if msg := proofVerdict(proof); msg != "" {
		for _, line := range proof.Evidence {
			r.Detail(line)
		}
		// Only a rule that let an unprivileged process through fails a cluster
		// box installed; a proof that could not run is a warning there too.
		if d.Guard.Installed && proof.Warning == "" && proof.RootConnected {
			return errors.New(msg)
		}
		r.Warn(msg)
		return nil
	}
	r.Detail("the host guard answers: root reaches " + strings.Join(targets, " and ") + ", uid 65534 is refused")
	return nil
}

// proofVerdict is a proof as one sentence, "" when the rule held: the one reading
// the platform step and an update share.
func proofVerdict(proof Proof) string {
	switch {
	case proof.Warning != "":
		return "the host guard is written but not proven: " + proof.Warning
	case !proof.RootConnected:
		return "the host guard is written but not proven: root could not reach the app addresses either, so the table may refuse more than it should"
	case proof.UnprivilegedConnected:
		return "the host guard is written, but an unprivileged process still reached an app address"
	}
	return ""
}

// guardAdvice is what box says about a guard it could not write: the fact and
// the one command that fixes it.
func guardAdvice(err error) string {
	msg := err.Error()
	if strings.Contains(msg, "permission denied") || strings.Contains(msg, "operation not permitted") {
		return "box is not root, or the host refused the write: run `sudo box bootstrap`"
	}
	return msg + ": the host is unchanged; run `sudo box bootstrap` to try again"
}

// guardCannotFilter is a write the host refused because it cannot filter packets:
// a fact, not a failure, so the run carries on and root's answer is untouched. The
// first run says the one line and records when; the ones after leave a log line.
func (d *Decision) guardCannotFilter() {
	r := d.report()
	path := d.Guard.StatePath
	if path == "" {
		path = hostguard.StatePath
	}
	now := time.Now()
	if d.Guard.Now != nil {
		now = d.Guard.Now()
	}
	state, found, err := hostguard.ReadCannotFilter(path)
	if err != nil {
		r.Detail("the host guard's state cannot be read: " + err.Error())
	}
	if found {
		when := "at an unknown time"
		if !state.At.IsZero() {
			when = "on " + state.At.Local().Format("Jan 2 15:04")
		}
		r.Detail(hostguard.GuardOff + " (found " + when + ")")
		return
	}
	if err := hostguard.WriteCannotFilter(path, now); err != nil {
		r.Detail("the host guard's state is not recorded: " + err.Error())
	}
	r.Warn(hostguard.GuardOff)
}

// guardFilterWorks is a table written: a host that could not filter before can
// now, so the record of that goes.
func (d *Decision) guardFilterWorks() {
	path := d.Guard.StatePath
	if path == "" {
		path = hostguard.StatePath
	}
	if err := hostguard.ClearCannotFilter(path); err != nil {
		d.report().Detail("the host guard's cannot-filter record is still there: " + err.Error())
	}
}
