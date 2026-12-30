package update

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/release"
)

// retry is `box update --retry` through the harness.
func (h *harness) retry(t *testing.T) (Result, error) {
	t.Helper()
	return h.u.Run(context.Background(), Options{
		Apply: release.Options{GrantPath: h.grant, ValuesPath: h.values},
		Retry: true,
	})
}

func TestARetryTakesTheHeldReleaseAgain(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.state.state.Failed = []string{"0.5.0"}

	res, err := h.retry(t)
	if err != nil {
		t.Fatalf("update --retry: %v\n%s", err, h.out)
	}
	if res.Target != "0.5.0" || res.Retried != "0.5.0" {
		t.Fatalf("result = %+v, want the held release 0.5.0 taken", res)
	}
	if res.Current || res.NothingHeld {
		t.Fatalf("result = %+v, want a real update", res)
	}
	out := h.out.String()
	if !strings.Contains(out, "s5n 0.4.0 → 0.5.0") {
		t.Fatalf("the plan's first line does not name the held release:\n%s", out)
	}
	if !strings.Contains(out, "s5n 0.5.0 failed to update on this box before; this run takes it") {
		t.Fatalf("the plan does not say why it is that release:\n%s", out)
	}
	if h.confirm.asks != 1 {
		t.Fatalf("asked %d questions, want the one confirm", h.confirm.asks)
	}
	if len(h.app.calls) == 0 {
		t.Fatalf("--retry took no step")
	}
	if len(h.state.state.Failed) != 0 {
		t.Fatalf("Failed = %v after the retry passed, want the hold cleared", h.state.state.Failed)
	}
	if h.state.state.LastStep == nil || h.state.state.LastStep.Outcome != OutcomeOK {
		t.Fatalf("LastStep = %+v, want a passing step recorded", h.state.state.LastStep)
	}
}

func TestARetryThatFailsHoldsTheReleaseAgain(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.state.state.Failed = []string{"0.5.0"}
	h.app.errFor["0.5.0"] = errors.New("helm: timed out waiting for the condition")

	_, err := h.retry(t)
	if err == nil {
		t.Fatalf("a retry whose step failed said it passed\n%s", h.out)
	}
	if !reflect.DeepEqual(h.state.state.Failed, []string{"0.5.0"}) {
		t.Fatalf("Failed = %v, want the release held again", h.state.state.Failed)
	}
	if h.state.state.LastStep == nil || h.state.state.LastStep.Outcome != OutcomeFailed {
		t.Fatalf("LastStep = %+v, want the failure recorded as any failed step is", h.state.state.LastStep)
	}
}

// A held release the box already runs is the failure a person is looking at: retry
// says so, and names the rollback for the app still down.
func TestARetryOfTheReleaseTheBoxAlreadyRunsNamesTheWayOut(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.rel.state.ChartVersion = "0.5.0"
	h.state.state.Failed = []string{"0.5.0"}
	h.state.state.LastStep = &StepRecord{
		From: "0.4.0", To: "0.5.0", At: h.now, Outcome: OutcomeFailed,
		Gate: gateHealth, Moved: []string{"sonarr"},
	}
	h.cluster.notReady = []string{"sonarr"}

	res, err := h.retry(t)
	if err != nil {
		t.Fatalf("update --retry: %v\n%s", err, h.out)
	}
	if !res.NothingHeld || res.Retried != "0.5.0" {
		t.Fatalf("result = %+v, want the held release the box already runs", res)
	}
	out := h.out.String()
	if !strings.Contains(out, "nothing to retry: 0.5.0 is installed and its update failed at its health gate") {
		t.Fatalf("the run does not say why there is nothing to retry:\n%s", out)
	}
	if !strings.Contains(out, "$ sudo box rollback sonarr") {
		t.Fatalf("the run does not name the rollback for the app that is down:\n%s", out)
	}
	if len(h.app.calls) != 0 || h.confirm.asks != 0 || h.state.saves != 0 {
		t.Fatalf("a retry with nothing to take wrote: applies=%d asks=%d saves=%d", len(h.app.calls), h.confirm.asks, h.state.saves)
	}
}

func TestARetryTakesTheNewestHeldRelease(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.charts.publish("0.6.0", "0.4.0", "0.4.0", digestC)
	h.state.state.Failed = []string{"0.5.0", "0.6.0"}

	res, err := h.retry(t)
	if err != nil {
		t.Fatalf("update --retry: %v\n%s", err, h.out)
	}
	if res.Retried != "0.6.0" {
		t.Fatalf("Retried = %q, want the newest held release 0.6.0", res.Retried)
	}
	if len(h.state.state.Failed) != 0 {
		t.Fatalf("Failed = %v after a passing step past both, want none", h.state.state.Failed)
	}
}

func TestARetryWithNothingHeldSaysSoAndWritesNothing(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)

	res, err := h.retry(t)
	if err != nil {
		t.Fatalf("update --retry with nothing held: %v\n%s", err, h.out)
	}
	if !res.NothingHeld || res.Retried != "" {
		t.Fatalf("result = %+v, want nothing held", res)
	}
	if got := strings.TrimSpace(h.out.String()); got != "· nothing is held" {
		t.Fatalf("output = %q, want the one line", got)
	}
	if len(h.app.calls) != 0 || len(h.scales()) != 0 || len(h.snaps.takes) != 0 {
		t.Fatalf("a retry with nothing held wrote: applies=%d scales=%v", len(h.app.calls), h.scales())
	}
	if h.confirm.asks != 0 {
		t.Fatalf("asked %d questions with nothing held, want none", h.confirm.asks)
	}
	if h.state.saves != 0 || len(h.charts.floors) != 0 {
		t.Fatalf("read or wrote: state saves=%d registry reads=%v", h.state.saves, h.charts.floors)
	}
}

func TestARetryKeepsThePinInTheRollbackCommand(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.rel.state.ChartVersion = "0.5.0"
	h.state.state.Failed = []string{"0.5.0"}
	h.state.state.LastStep = &StepRecord{
		From: "0.4.0", To: "0.5.0", At: h.now, Outcome: OutcomeFailed,
		Gate: gateHealth, Moved: []string{"sonarr"},
	}
	h.cluster.notReady = []string{"sonarr"}
	path := filepath.Join(t.TempDir(), "values.yaml")
	body := "wiring:\n  timeoutSeconds: 300\napps:\n  sonarr:\n    enabled: true\n    run: [sonarr]\n    image:\n      tag: \"5.0.0\"\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	h.values = path

	res, err := h.retry(t)
	if err != nil {
		t.Fatalf("update --retry: %v\n%s", err, h.out)
	}
	if !res.NothingHeld || res.Retried != "0.5.0" {
		t.Fatalf("result = %+v, want the held release the box already runs", res)
	}
	out := h.out.String()
	if !strings.Contains(out, "$ sudo box rollback sonarr --pin") {
		t.Fatalf("retry's rollback row dropped --pin for a pinned app with a run list:\n%s", out)
	}
}

func TestAStableBoxNeverRetriesACandidate(t *testing.T) {
	h := newHarness(t)
	h.u.BoxVersion = "0.5.0"
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0-rc.1", "0.4.0", "0.4.0", digestB)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestC)
	h.state.state.Failed = []string{"0.5.0-rc.1"}

	res, err := h.retry(t)
	if err != nil {
		t.Fatalf("update --retry: %v\n%s", err, h.out)
	}
	if !res.NothingHeld || res.Retried != "" {
		t.Fatalf("result = %+v, want nothing held for a stable box", res)
	}
	if len(h.app.calls) != 0 || h.confirm.asks != 0 || h.state.saves != 0 {
		t.Fatalf("a retry with nothing to take wrote: applies=%d asks=%d saves=%d", len(h.app.calls), h.confirm.asks, h.state.saves)
	}
}

func TestAStableBoxRetriesTheReleaseBelowAHeldCandidate(t *testing.T) {
	h := newHarness(t)
	h.u.BoxVersion = "0.6.0"
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.charts.publish("0.6.0-rc.1", "0.4.0", "0.4.0", digestC)
	h.state.state.Failed = []string{"0.5.0", "0.6.0-rc.1"}

	res, err := h.retry(t)
	if err != nil {
		t.Fatalf("update --retry: %v\n%s", err, h.out)
	}
	if res.Retried != "0.5.0" || res.Target != "0.5.0" {
		t.Fatalf("Retried %q, Target %q; want the held stable release 0.5.0", res.Retried, res.Target)
	}
}

func TestACandidateBoxRetriesItsHeldCandidate(t *testing.T) {
	h := newHarness(t)
	h.u.BoxVersion = "0.5.0-rc.2"
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0-rc.1", "0.4.0", "0.4.0", digestB)
	h.state.state.Failed = []string{"0.5.0-rc.1"}

	res, err := h.retry(t)
	if err != nil {
		t.Fatalf("update --retry: %v\n%s", err, h.out)
	}
	if res.Retried != "0.5.0-rc.1" || res.Target != "0.5.0-rc.1" {
		t.Fatalf("Retried %q, Target %q; want the held candidate", res.Retried, res.Target)
	}
}

func TestAStableBoxRunningAFailedCandidateIsToldTheWayOut(t *testing.T) {
	h := newHarness(t)
	h.u.BoxVersion = "0.5.0"
	h.charts.publish("0.5.0-rc.1", "0.4.0", "0.4.0", digestB)
	h.rel.state.ChartVersion = "0.5.0-rc.1"
	h.state.state.Failed = []string{"0.5.0-rc.1"}
	h.state.state.LastStep = &StepRecord{
		From: "0.4.0", To: "0.5.0-rc.1", At: h.now, Outcome: OutcomeFailed,
		Gate: gateHealth, Moved: []string{"sonarr"},
	}
	h.cluster.notReady = []string{"sonarr"}

	res, err := h.retry(t)
	if err != nil {
		t.Fatalf("update --retry: %v\n%s", err, h.out)
	}
	if !res.NothingHeld || !strings.Contains(h.out.String(), "$ sudo box rollback sonarr") {
		t.Fatalf("NothingHeld %v, want the rollback for the app that is down:\n%s", res.NothingHeld, h.out)
	}
}

func TestAStableBoxDoesNotReportAHeldCandidateAsSkipped(t *testing.T) {
	h := newHarness(t)
	h.u.BoxVersion = "0.6.0"
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.state.state.Failed = []string{"0.5.0", "0.6.0-rc.1"}

	res, err := h.run(t, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !reflect.DeepEqual(res.Skipped, []string{"0.5.0"}) || strings.Contains(h.out.String(), "0.6.0-rc.1") {
		t.Fatalf("Skipped = %v, want only the release this box would take:\n%s", res.Skipped, h.out)
	}
}
