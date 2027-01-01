package platform

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/hostconf"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/say"
)

type fakeGuardCluster struct {
	spec   hostguard.Spec
	exempt []hostguard.Exempt
	// outside is what the live check answers; sequence is one answer per call, for the
	// cluster that gains an address between detection and the step.
	outside  []string
	sequence [][]string
	calls    int
	targets  []string
	err      error
	tr       *trace
}

func (f *fakeGuardCluster) Networks(context.Context) (hostguard.Spec, error) {
	return f.spec, f.err
}

func (f *fakeGuardCluster) Exemptions(context.Context) ([]hostguard.Exempt, error) {
	return f.exempt, f.err
}

func (f *fakeGuardCluster) Outside(context.Context, hostguard.Spec) ([]string, error) {
	if f.err != nil {
		return nil, f.err
	}
	if len(f.sequence) == 0 {
		return f.outside, nil
	}
	i := f.calls
	if i >= len(f.sequence) {
		i = len(f.sequence) - 1
	}
	f.calls++
	return f.sequence[i], nil
}

func (f *fakeGuardCluster) Targets(context.Context) ([]string, error) {
	f.tr.add("guard-targets")
	return f.targets, f.err
}

type fakeGuardHost struct {
	written *hostguard.Spec
	removed int
	proof   Proof
	// writeErr refuses the write as a host without root would.
	writeErr error
	// removeErr refuses the removal the same way.
	removeErr error
	proved    int
}

func (f *fakeGuardHost) Write(_ context.Context, spec hostguard.Spec) error {
	if f.writeErr != nil {
		return f.writeErr
	}
	f.written = &spec
	return nil
}

func (f *fakeGuardHost) Remove(context.Context) error {
	f.removed++
	return f.removeErr
}

func (f *fakeGuardHost) Prove(context.Context, []string) (Proof, error) {
	f.proved++
	return f.proof, nil
}

// guardFixture is a platform run with the guard's seam wired to records.
func guardFixture(t *testing.T, state GuardState) (*fixture, *fakeGuardHost, *fakeGuardCluster) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}
	reads := &fakeGuardCluster{
		spec:    hostguard.Spec{V4: []string{"10.244.0.0/16", "10.96.0.0/12"}},
		exempt:  []hostguard.Exempt{{Addr: "10.96.0.1", Port: 443}},
		targets: []string{"10.96.50.1:80", "10.244.0.7:10000"},
		tr:      f.tr,
	}
	host := &fakeGuardHost{proof: Proof{RootConnected: true}}
	state.StatePath = filepath.Join(t.TempDir(), "guard-state")
	state.Now = func() time.Time { return time.Date(2026, 12, 7, 3, 14, 0, 0, time.UTC) }
	f.d.Guard = state
	f.d.GuardReads = func() (GuardCluster, error) { return reads, nil }
	f.d.HostGuard = host
	return f, host, reads
}

func TestGuardPlanNamesTheNetworksAndWritesOneRule(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{On: true, Trusted: []int{972, 973}})
	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if res.Guard == nil || !*res.Guard {
		t.Fatalf("Result.Guard = %v, want on", res.Guard)
	}
	if host.written == nil {
		t.Fatal("the guard was never written")
	}
	if got, want := strings.Join(host.written.V4, " "), "10.96.0.0/12 10.244.0.0/16"; got != want {
		t.Errorf("networks = %q, want %q", got, want)
	}
	if got, want := strings.Join(host.written.Networks(), " "), "10.96.0.0/12 10.244.0.0/16"; got != want {
		t.Errorf("Networks = %q, want %q", got, want)
	}
	if len(host.written.Trusted) != 3 || host.written.Trusted[1] != 972 || host.written.Trusted[2] != 973 {
		t.Errorf("trusted uids = %v, want root and the two control-plane uids", host.written.Trusted)
	}
	if len(host.written.Exempt) != 1 || host.written.Exempt[0].Port != 443 {
		t.Errorf("exemptions = %v, want the API server", host.written.Exempt)
	}
	if host.proved != 1 {
		t.Errorf("proof ran %d times, want once", host.proved)
	}
	// The proof's addresses are read when the step runs, after the Gateway this
	// run installed: at the top of the plan there is no pod and Service to dial.
	steps := f.tr.String()
	if !strings.Contains(steps, "guard-targets") {
		t.Fatalf("the proof dialled without reading targets: %s", steps)
	}
	lastInstall := strings.LastIndex(steps, "install:")
	targetsAt := strings.Index(steps, "guard-targets")
	if targetsAt < lastInstall {
		t.Errorf("targets read before the installs: %s", steps)
	}
	// The plan's own line names what the rule covers, and it is the first step.
	var planLine string
	for _, s := range res.Plan.Steps {
		if s.Kind == StepGuard {
			planLine = s.What
		}
	}
	if !strings.Contains(planLine, "10.244.0.0/16") || !strings.Contains(planLine, "972") {
		t.Errorf("the plan's guard line = %q, want the networks and uids", planLine)
	}
	if last := res.Plan.Steps[len(res.Plan.Steps)-1]; last.Kind != StepGuard {
		t.Errorf("the guard is not the plan's last step: %v", last.Kind)
	}
}

func TestGuardOffRemovesTheTable(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{Off: true})
	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if host.removed != 1 || host.written != nil {
		t.Fatalf("off removed %d times and wrote %v times, want one removal and no write", host.removed, host.written != nil)
	}
	if res.Guard == nil || *res.Guard {
		t.Fatalf("Result.Guard = %v, want off", res.Guard)
	}
	if res.Plan.Steps[0].Kind != StepGuardRemove {
		t.Errorf("the plan's first step is %v, want the removal", res.Plan.Steps[0].Kind)
	}
}

func TestGuardQuestionComesBeforeTheLayerAndItsAnswerIsKept(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{Ask: true})
	confirm := &scriptedConfirm{answers: map[string]bool{
		"keep host processes out of the pod network?": true,
		"install the platform layer?":                 true,
	}}
	f.d.Confirm = confirm
	saved := []bool{}
	f.d.Guard.Save = func(on bool) error {
		saved = append(saved, on)
		return nil
	}
	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	if len(confirm.questions) < 2 || !strings.Contains(confirm.questions[0], "host processes") {
		t.Fatalf("questions = %v, want the guard's first", confirm.questions)
	}
	if len(saved) != 1 || !saved[0] {
		t.Fatalf("saved answers = %v, want one yes", saved)
	}
	if host.written == nil {
		t.Fatal("a yes wrote nothing")
	}
}

func TestGuardQuestionNoWritesNothing(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{Ask: true})
	confirm := &scriptedConfirm{answers: map[string]bool{
		"keep host processes out of the pod network?": false,
		"install the platform layer?":                 true,
	}}
	f.d.Confirm = confirm
	f.d.Guard.Save = func(bool) error { return nil }
	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if host.written != nil {
		t.Fatal("a no still wrote the guard")
	}
	if res.Guard != nil {
		t.Errorf("Result.Guard = %v, want no step", *res.Guard)
	}
}

func TestGuardDetectionOutsideAnAddressMeansNoRule(t *testing.T) {
	f, host, reads := guardFixture(t, GuardState{On: true})
	reads.outside = []string{"Pod ns/app at 192.0.2.9"}
	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if host.written != nil {
		t.Fatal("a rule was written for an address the sets do not cover")
	}
	if len(res.Plan.Warnings) == 0 || !strings.Contains(res.Plan.Warnings[0], "192.0.2.9") {
		t.Fatalf("plan warnings = %v, want the address named", res.Plan.Warnings)
	}
	for _, s := range res.Plan.Steps {
		if s.Kind == StepGuard {
			t.Errorf("the plan still has a guard step")
		}
	}
}

func TestGuardProofDecidesWhatFailsAndWhatWarns(t *testing.T) {
	for _, tc := range []struct {
		name      string
		installed bool
		proof     Proof
		wantErr   bool
	}{
		{"root refused", true, Proof{RootConnected: false}, false},
		{"unprivileged still connects", true, Proof{RootConnected: true, UnprivilegedConnected: true}, true},
		{"unprivileged still connects on someone else's cluster", false, Proof{RootConnected: true, UnprivilegedConnected: true}, false},
		{"no target", false, Proof{Warning: "no address to dial"}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f, host, _ := guardFixture(t, GuardState{On: true, Installed: tc.installed})
			host.proof = tc.proof
			_, err := f.d.Apply(context.Background(), allInstall)
			if tc.wantErr != (err != nil) {
				t.Fatalf("Apply = %v, want error %v", err, tc.wantErr)
			}
		})
	}
}

// The step proves the table's coverage, not only its dials: a live pod outside the
// sets fails an install box made, and the failure names the pod's address and the
// networks the table was written for.
func TestAStepWhoseClusterHasAnAddressOutsideFails(t *testing.T) {
	f, host, reads := guardFixture(t, GuardState{On: true, Installed: true})
	reads.sequence = [][]string{nil, {"Pod cert-manager/cert-manager-x at 10.88.0.5"}}
	if _, err := f.d.Apply(context.Background(), allInstall); err == nil {
		t.Fatal("Apply = nil, want the coverage failure")
	} else if !strings.Contains(err.Error(), "10.88.0.5") {
		t.Errorf("error = %v, want the address named", err)
	}
	for _, want := range []string{"Pod cert-manager/cert-manager-x at 10.88.0.5", "the table covers ", "10.244.0.0/16", "10.96.0.0/12"} {
		if !strings.Contains(f.log.String(), want) {
			t.Errorf("the log has no %q:\n%s", want, f.log.String())
		}
	}
	if host.proved != 0 {
		t.Errorf("the step dialled %d times after the coverage failed", host.proved)
	}
}

// On a cluster box did not install, the same finding is a warning: the guard is that
// cluster's operator to judge.
func TestAnAddressOutsideWarnsOnAClusterBoxDidNotInstall(t *testing.T) {
	f, _, reads := guardFixture(t, GuardState{On: true})
	reads.sequence = [][]string{nil, {"Pod ns/app at 10.88.0.5"}}
	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatalf("Apply = %v, want a warning", err)
	}
	if !strings.Contains(f.log.String(), "10.88.0.5") {
		t.Errorf("the log does not name the address:\n%s", f.log.String())
	}
}

// A step whose every address is inside says so in the log, so a later failure has the
// coverage it was proven against.
func TestTheStepSaysTheTableCoversEveryAddress(t *testing.T) {
	f, _, _ := guardFixture(t, GuardState{On: true, Installed: true})
	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	if !strings.Contains(f.log.String(), "covers every address the cluster hands out") {
		t.Errorf("the log does not say the table covers the cluster:\n%s", f.log.String())
	}
}

// A table that let an unprivileged process through says what the host saw: the
// address, where the dial came from, the table as the kernel held it. A failure
// nobody can read is a failure nobody can fix.
func TestAFailedProofPrintsWhatTheHostSaw(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{On: true, Installed: true})
	host.proof = Proof{
		RootConnected:         true,
		UnprivilegedConnected: true,
		Evidence: []string{
			"uid 65534 connected to 10.244.0.7:10000",
			"set cluster4 ipv4_addr interval=true elements=2",
		},
	}
	if _, err := f.d.Apply(context.Background(), allInstall); err == nil {
		t.Fatal("Apply = nil, want the failed proof")
	}
	for _, want := range host.proof.Evidence {
		if !strings.Contains(f.log.String(), want) {
			t.Errorf("the log has no %q:\n%s", want, f.log.String())
		}
	}
}

// A host whose kernel cannot filter packets is not a failed install: the step
// says it once, records when, leaves no boot unit, and never touches root's
// answer.
func TestGuardOnAHostThatCannotFilterPacketsCarriesOn(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{On: true, Installed: true})
	host.writeErr = fmt.Errorf("%w: operation not supported", hostguard.ErrNoPacketFilter)
	// The real Save rewrites root's answer from the file it holds; this one does
	// exactly that, so a call would show in the bytes.
	conf := filepath.Join(t.TempDir(), "box.yaml")
	raw := []byte("update:\n  timer: on\n")
	if err := os.WriteFile(conf, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	f.d.Guard.Save = func(on bool) error {
		out, err := hostconf.SetGuard(raw, on)
		if err != nil {
			return err
		}
		return os.WriteFile(conf, out, 0o600)
	}
	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatalf("Apply = %v, want the run to carry on", err)
	}
	if res.Guard == nil || *res.Guard {
		t.Fatalf("Result.Guard = %v, want off, so no boot unit is installed", res.Guard)
	}
	if got, err := os.ReadFile(conf); err != nil || string(got) != string(raw) {
		t.Errorf("box.yaml is not byte for byte what it was (%v):\n%s", err, got)
	}
	state, found, err := hostguard.ReadCannotFilter(f.d.Guard.StatePath)
	if err != nil || !found {
		t.Fatalf("the cannot-filter record is not there: %v", err)
	}
	if state.At.IsZero() || !state.At.Equal(time.Date(2026, 12, 7, 3, 14, 0, 0, time.UTC)) {
		t.Errorf("recorded found = %v, want the run's clock", state.At)
	}
	if got := strings.Count(f.log.String(), "! "+hostguard.GuardOff); got != 1 {
		t.Errorf("the screen says %q %d times, want once:\n%s", hostguard.GuardOff, got, f.log.String())
	}
	if strings.Contains(f.log.String(), "sudo box bootstrap") {
		t.Errorf("a host that cannot filter packets is told to retry as root:\n%s", f.log.String())
	}
	if host.proved != 0 {
		t.Errorf("the proof ran %d times on a rule that was not written", host.proved)
	}
}

// The run after it is quiet: one line in the log, nothing on screen, so a timer's
// wake does not repeat a row a person has already read.
func TestASecondGuardRunOnAHostThatCannotFilterIsQuiet(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{On: true, Installed: true})
	host.writeErr = fmt.Errorf("%w: operation not supported", hostguard.ErrNoPacketFilter)
	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	f.log.Reset()
	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	out := f.log.String()
	if strings.Contains(out, "! "+hostguard.GuardOff) {
		t.Errorf("the second run warned again:\n%s", out)
	}
	if got := strings.Count(out, hostguard.GuardOff); got != 1 {
		t.Errorf("the log carries %q %d times, want one line:\n%s", hostguard.GuardOff, got, out)
	}
}

// A host that can filter again was one that could not before, so the table
// written clears the record.
func TestATableWrittenClearsTheCannotFilterRecord(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{On: true, Installed: true})
	host.writeErr = fmt.Errorf("%w: operation not supported", hostguard.ErrNoPacketFilter)
	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	if _, found, _ := hostguard.ReadCannotFilter(f.d.Guard.StatePath); !found {
		t.Fatal("the first run recorded nothing")
	}
	host.writeErr = nil
	f.log.Reset()
	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if res.Guard == nil || !*res.Guard {
		t.Fatalf("Result.Guard = %v, want on", res.Guard)
	}
	if _, found, err := hostguard.ReadCannotFilter(f.d.Guard.StatePath); found || err != nil {
		t.Errorf("the record is still there after a table was written: found %v, %v", found, err)
	}
}

// Removal on such a host is the same answer: nothing to delete, and the run goes
// on rather than failing the box the table is not on.
func TestGuardRemovalOnAHostThatCannotFilterPacketsCarriesOn(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{Off: true, Installed: true})
	host.removeErr = fmt.Errorf("%w: function not implemented", hostguard.ErrNoPacketFilter)
	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatalf("Apply = %v, want the removal to warn and carry on", err)
	}
	if res.Guard == nil || *res.Guard {
		t.Errorf("Result.Guard = %v, want off", res.Guard)
	}
	if !strings.Contains(f.log.String(), "! "+hostguard.GuardOff) {
		t.Errorf("the screen does not say the guard is off because the kernel cannot filter:\n%s", f.log.String())
	}
}

func TestGuardPlanOnlyWritesAndProvesNothing(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{On: true, PlanOnly: true})
	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if host.written != nil || host.proved != 0 {
		t.Fatalf("plan-only wrote %v and proved %d times", host.written != nil, host.proved)
	}
	if last := res.Plan.Steps[len(res.Plan.Steps)-1]; last.Kind != StepGuard {
		t.Errorf("plan-only did not plan the guard step: %v", last.Kind)
	}
}

// scriptedConfirm answers by question, remembering the order.
type scriptedConfirm struct {
	answers   map[string]bool
	questions []string
}

func (s *scriptedConfirm) Ask(question string, _ bool) (bool, error) {
	s.questions = append(s.questions, question)
	if answer, ok := s.answers[question]; ok {
		return answer, nil
	}
	return false, nil
}

// A guided fresh install's plan is Apply's plan: the guard's detected step and its
// question are in it, so the flow shows what the run will do before it asks.
func TestAGuidedPlanIsThePlansApplyMakes(t *testing.T) {
	f, _, _ := guardFixture(t, GuardState{Ask: true})
	plan, err := f.d.PlanFor(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	var guardItem *say.Item
	items := planItems(plan)
	for i := range items {
		if strings.Contains(items[i].Text, "host guard") {
			guardItem = &items[i]
		}
	}
	if guardItem == nil {
		t.Fatalf("the shown plan has no guard line:\n%s", strings.Join(texts(items), "\n"))
	}
	if guardItem.Mark != say.Question {
		t.Errorf("the guard's plan line is marked %q, want the question it is", guardItem.Mark)
	}

	// The same plan Apply builds, step for step: a flow that shows one thing and
	// applies another is the defect this closes.
	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Plan.Steps) != len(plan.Steps) {
		t.Fatalf("Apply planned %d steps and the shown plan %d", len(res.Plan.Steps), len(plan.Steps))
	}
	for i := range plan.Steps {
		if got, want := res.Plan.Steps[i].Kind, plan.Steps[i].Kind; got != want {
			t.Errorf("step %d is %q in the shown plan and %q in Apply's", i, want, got)
		}
	}
}

// The guard's question is asked once, through the flow's confirmer, and ApplyPlan
// asks nothing again.
func TestTheGuardQuestionIsAskedOnceAndTheApplyAsksNothing(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{Ask: true})
	f.d.CallerConfirms = true
	saved := []bool{}
	f.d.Guard.Save = func(on bool) error {
		saved = append(saved, on)
		return nil
	}
	plan, err := f.d.PlanFor(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	asked, err := f.d.AskGuard(&plan)
	if err != nil {
		t.Fatal(err)
	}
	if !asked {
		t.Error("the flow was not told there was a question to ask")
	}
	if f.confirm.asked != 1 || !strings.Contains(f.confirm.questions[0], "host processes") {
		t.Fatalf("asked %d questions (%v), want the guard's own and nothing else", f.confirm.asked, f.confirm.questions)
	}
	if len(saved) != 1 || !saved[0] {
		t.Fatalf("saved answers = %v, want one yes kept where root's file is", saved)
	}

	res, err := f.d.ApplyPlan(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	if f.confirm.asked != 1 {
		t.Errorf("the apply asked %d more questions, want none: the flow asked already", f.confirm.asked-1)
	}
	if host.written == nil {
		t.Error("the answer yes ran no guard step")
	}
	if res.Guard == nil || !*res.Guard {
		t.Errorf("Result.Guard = %v, want on", res.Guard)
	}
}

// A no drops the step before the apply, and nothing guard-related is written.
func TestAGuidedAnswerOfNoLeavesTheGuardAlone(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{Ask: true})
	f.d.CallerConfirms = true
	f.confirm.answer = false
	saved := []bool{}
	f.d.Guard.Save = func(on bool) error {
		saved = append(saved, on)
		return nil
	}
	plan, err := f.d.PlanFor(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.AskGuard(&plan); err != nil {
		t.Fatal(err)
	}
	for _, s := range plan.Steps {
		if s.Kind == StepGuard {
			t.Error("the plan still has the step the person said no to")
		}
	}
	res, err := f.d.ApplyPlan(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	if host.written != nil || host.removed != 0 {
		t.Error("a no wrote or removed the host's table")
	}
	if res.Guard != nil {
		t.Errorf("Result.Guard = %v, want no step", *res.Guard)
	}
	if len(saved) != 1 || saved[0] {
		t.Fatalf("saved answers = %v, want one no kept", saved)
	}
}

// Detection that cannot answer is the plan's warning, and no question: the same
// sentence the layer's own path prints.
func TestAGuidedPlanWithoutDetectionAsksNothing(t *testing.T) {
	f, _, reads := guardFixture(t, GuardState{Ask: true})
	f.d.CallerConfirms = true
	reads.outside = []string{"Pod ns/app at 192.0.2.9"}
	plan, err := f.d.PlanFor(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	asked, err := f.d.AskGuard(&plan)
	if err != nil {
		t.Fatal(err)
	}
	if asked || f.confirm.asked != 0 {
		t.Errorf("the guard was asked about although detection refused: %v", f.confirm.questions)
	}
	if len(plan.Warnings) == 0 || !strings.Contains(plan.Warnings[0], "the host guard is not available: ") {
		t.Fatalf("plan warnings = %v, want the host guard's own sentence", plan.Warnings)
	}
	rendered := strings.Join(texts(planItems(plan)), "\n")
	if !strings.Contains(rendered, "192.0.2.9") {
		t.Errorf("the shown plan does not carry the warning:\n%s", rendered)
	}
}

// A guard this run decided itself is planned as a fact, not a question, and the
// answer is written with no question put to anyone.
func TestAFreshInstallsGuardIsPlannedAsAFactAndKept(t *testing.T) {
	f, host, _ := guardFixture(t, GuardState{On: true, SaveNow: true})
	f.d.CallerConfirms = true
	saved := []bool{}
	f.d.Guard.Save = func(on bool) error {
		saved = append(saved, on)
		return nil
	}
	plan, err := f.d.PlanFor(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	var guardItem *say.Item
	items := planItems(plan)
	for i := range items {
		if strings.Contains(items[i].Text, "host guard") {
			guardItem = &items[i]
		}
	}
	if guardItem == nil {
		t.Fatalf("the shown plan has no guard line:\n%s", strings.Join(texts(items), "\n"))
	}
	if guardItem.Mark != say.Install {
		t.Errorf("the guard's plan line is marked %q, want the + line box decided", guardItem.Mark)
	}
	if want := "host guard: restricts host access to pod networking"; guardItem.Text != want {
		t.Errorf("the guard's plan line = %q, want %q", guardItem.Text, want)
	}

	asked, err := f.d.AskGuard(&plan)
	if err != nil {
		t.Fatal(err)
	}
	if asked || f.confirm.asked != 0 {
		t.Errorf("the guard was asked about: %v", f.confirm.questions)
	}
	if len(saved) != 1 || !saved[0] {
		t.Fatalf("saved answers = %v, want one yes kept", saved)
	}

	res, err := f.d.ApplyPlan(context.Background(), plan)
	if err != nil {
		t.Fatal(err)
	}
	if host.written == nil {
		t.Fatal("the decided guard ran no step")
	}
	if res.Guard == nil || !*res.Guard {
		t.Errorf("Result.Guard = %v, want on", res.Guard)
	}
	if len(saved) != 1 {
		t.Errorf("the answer was written %d times, want once", len(saved))
	}
}

// A plan-only run decides nothing and writes nothing, the guard's answer included:
// the e2e must not touch root's file.
func TestAPlanOnlyRunKeepsNoGuardAnswer(t *testing.T) {
	f, _, _ := guardFixture(t, GuardState{On: true, SaveNow: true, PlanOnly: true})
	saved := []bool{}
	f.d.Guard.Save = func(on bool) error {
		saved = append(saved, on)
		return nil
	}
	plan, err := f.d.PlanFor(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.AskGuard(&plan); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 0 {
		t.Fatalf("a plan-only run wrote the answer %v", saved)
	}
}

// A guard that cannot be planned takes its answer with it: there is nothing to
// record, and a file saying on over no rule would be a lie.
func TestAGuardThatCannotBePlannedRecordsNoAnswer(t *testing.T) {
	f, _, reads := guardFixture(t, GuardState{On: true, SaveNow: true})
	f.d.CallerConfirms = true
	reads.err = context.DeadlineExceeded
	saved := []bool{}
	f.d.Guard.Save = func(on bool) error {
		saved = append(saved, on)
		return nil
	}
	plan, err := f.d.PlanFor(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.d.AskGuard(&plan); err != nil {
		t.Fatal(err)
	}
	if len(saved) != 0 {
		t.Fatalf("an unplanned guard recorded the answer %v", saved)
	}
	if len(plan.Warnings) == 0 {
		t.Error("an undetectable guard said nothing")
	}
}

// A host that already loads the table box would write has the guard: the plan says
// box re-asserts it rather than that this run turns the guard on.
func TestAGuardTheHostAlreadyLoadsIsNotAnInstall(t *testing.T) {
	dir := t.TempDir()
	record := filepath.Join(dir, "guard.conf")
	// The record box writes: every input the platform detects below, normalized.
	spec, err := hostguard.Normalize(hostguard.Spec{
		V4:      []string{"10.244.0.0/16", "10.96.0.0/12"},
		Exempt:  []hostguard.Exempt{{Addr: "10.96.0.1", Port: 443}},
		Trusted: []int{972, 973},
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(record, hostguard.Render(spec), 0o600); err != nil {
		t.Fatal(err)
	}

	f, _, _ := guardFixture(t, GuardState{On: true, Trusted: []int{972, 973}, Record: record})
	plan, err := f.d.PlanFor(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if got := markOf(t, plan, StepGuard); got != say.Verify {
		t.Fatalf("the guard's plan mark = %q, want a verify: the host loads the table", got)
	}

	// A cluster whose networks moved is a table this host does not have.
	reads := &fakeGuardCluster{spec: hostguard.Spec{V4: []string{"10.200.0.0/16"}}, tr: f.tr}
	f.d.GuardReads = func() (GuardCluster, error) { return reads, nil }
	plan, err = f.d.PlanFor(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if got := markOf(t, plan, StepGuard); got != say.Install {
		t.Fatalf("the guard's plan mark = %q, want an install for a cluster the record does not cover", got)
	}
}

// markOf is the plan's mark for one step's kind.
func markOf(t *testing.T, plan Plan, kind StepKind) say.Mark {
	t.Helper()
	for _, item := range planItems(plan) {
		if s := itemFor(plan, kind); s.Plan != "" && strings.Contains(item.Text, s.Plan) {
			return item.Mark
		}
	}
	t.Fatalf("the plan has no %s step", kind)
	return ""
}

// itemFor is the plan's step of one kind.
func itemFor(plan Plan, kind StepKind) Step {
	for _, s := range plan.Steps {
		if s.Kind == kind {
			return s
		}
	}
	return Step{}
}
