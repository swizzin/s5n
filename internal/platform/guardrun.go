package platform

// The guard's step outside a platform plan: `box update` turns the guard on for a
// box whose record says box installed the cluster and whose file has never
// answered. Detection, the live check, the write and the proof are the step's; the
// difference is what a failure means, because a run with other work to finish
// warns and carries on.

import (
	"context"
	"errors"
	"strings"

	"github.com/swizzin/s5n/internal/hostguard"
)

// GuardResult is what a run outside the plan found: On says the table is written
// and the proof held, Warning says what did not.
type GuardResult struct {
	On      bool
	Warning string
	// CannotFilter says the host's kernel cannot filter packets. The run that
	// first found it already said the one line; the ones after left a log line,
	// so a caller says nothing more on screen.
	CannotFilter bool
}

// RunGuard writes the host guard and proves it, with every failure a warning.
func (d *Decision) RunGuard(ctx context.Context) GuardResult {
	if d.HostGuard == nil {
		return GuardResult{Warning: "this run cannot change the host's packet filter"}
	}
	if d.GuardReads == nil {
		return GuardResult{Warning: "this run cannot read the cluster's networks"}
	}
	spec, err := d.readGuard(ctx)
	if err != nil {
		return GuardResult{Warning: err.Error()}
	}
	d.Guard.Spec = spec
	d.report().Detail("writing the host guard: " + spec.String())
	if err := d.HostGuard.Write(ctx, spec); err != nil {
		if errors.Is(err, hostguard.ErrNoPacketFilter) {
			d.guardCannotFilter()
			return GuardResult{Warning: hostguard.GuardOff, CannotFilter: true}
		}
		return GuardResult{Warning: err.Error()}
	}
	d.guardFilterWorks()
	outside, err := d.guardCoverage(ctx)
	if err != nil {
		return GuardResult{Warning: "the host guard's coverage is not proven: " + err.Error()}
	}
	if msg := coverageVerdict(outside); msg != "" {
		for _, line := range coverageDetail(outside, d.Guard.Spec) {
			d.report().Detail(line)
		}
		return GuardResult{Warning: msg}
	}
	targets := d.guardTargets(ctx)
	proof, err := d.HostGuard.Prove(ctx, targets)
	if err != nil {
		proof = Proof{Warning: err.Error()}
	}
	if warning := proofVerdict(proof); warning != "" {
		for _, line := range proof.Evidence {
			d.report().Detail(line)
		}
		return GuardResult{Warning: warning}
	}
	d.report().Detail("the host guard answers: root reaches " + strings.Join(targets, " and ") + ", uid 65534 is refused")
	return GuardResult{On: true}
}
