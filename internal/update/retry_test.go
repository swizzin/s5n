package update

import (
	"context"
	"errors"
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
