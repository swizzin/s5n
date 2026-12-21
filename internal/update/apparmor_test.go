package update

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/release"
)

// answerChanged runs a box already on 0.4.0 with the AppArmor answer changed.
func (h *harness) answerChanged(t *testing.T, check bool, changed bool) (Result, error) {
	t.Helper()
	return h.u.Run(t.Context(), Options{
		Apply:              release.Options{GrantPath: h.grant, ValuesPath: h.values},
		Check:              check,
		GrantAnswerChanged: changed,
	})
}

// A changed grant answer re-applies the release the box is already on, even when
// no image moves, so the apps roll onto the new values.
func TestAChangedGrantAnswerReappliesACurrentBox(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)

	res, err := h.answerChanged(t, false, true)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if res.Current {
		t.Fatalf("a box whose grant answer changed was called current:\n%s", h.out)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.4.0" || res.Steps[0].To != "0.4.0" {
		t.Fatalf("steps = %+v, want one step on the same release", res.Steps)
	}
	if len(res.Steps[0].Moving) != 0 {
		t.Fatalf("moving = %v, want no image move for a grant answer change", res.Steps[0].Moving)
	}
	if !strings.Contains(h.out.String(), "s5n 0.4.0 · 1 step · no image moves") {
		t.Fatalf("the plan does not name the same-release step:\n%s", h.out)
	}
	if h.confirm.asks != 1 {
		t.Fatalf("confirm asked %d times, want once", h.confirm.asks)
	}
	if len(h.app.calls) != 2 {
		t.Fatalf("applies = %d, want the step's apply and its hooks apply", len(h.app.calls))
	}
	for i, call := range h.app.calls {
		if call.ChartVersion != "0.4.0" {
			t.Fatalf("apply %d installed %q, want the current release 0.4.0", i, call.ChartVersion)
		}
	}
	if !h.app.calls[0].SkipHooks || h.app.calls[1].SkipHooks {
		t.Fatalf("apply hooks = %v, %v; want the step then hooks", h.app.calls[0].SkipHooks, h.app.calls[1].SkipHooks)
	}
	if len(h.scales()) != 0 || len(h.snaps.takes) != 0 {
		t.Fatalf("a grant answer change moved images: scales=%v snapshots=%d", h.scales(), len(h.snaps.takes))
	}
	if len(res.Taken) != 1 || res.Taken[0].From != "0.4.0" || res.Taken[0].To != "0.4.0" {
		t.Fatalf("taken = %+v, want the same-release step", res.Taken)
	}
}

// A failed release recorded as held on the current version does not stop the
// same-release apply a changed grant answer asks for.
func TestAChangedGrantAnswerReappliesACurrentFailedRelease(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.rel.state.Status = "failed"
	h.state.state.Failed = []string{"0.4.0"}

	res, err := h.answerChanged(t, false, true)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.4.0" || res.Steps[0].To != "0.4.0" {
		t.Fatalf("steps = %+v, want one same-release step", res.Steps)
	}
	if len(h.app.calls) == 0 || h.app.calls[0].ChartVersion != "0.4.0" {
		t.Fatalf("applies = %+v, want the current release reapplied", h.app.calls)
	}
}

// A retry with nothing held still re-applies a current box whose AppArmor answer
// changed.
func TestARetryWithAChangedGrantAnswerReappliesACurrentBox(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)

	res, err := h.u.Run(t.Context(), Options{
		Apply:              release.Options{GrantPath: h.grant, ValuesPath: h.values},
		Retry:              true,
		GrantAnswerChanged: true,
	})
	if err != nil {
		t.Fatalf("update --retry: %v\n%s", err, h.out)
	}
	if res.NothingHeld {
		t.Fatalf("retry stopped at nothing held:\n%s", h.out)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.4.0" || res.Steps[0].To != "0.4.0" {
		t.Fatalf("steps = %+v, want one same-release step", res.Steps)
	}
	if len(h.app.calls) == 0 || h.app.calls[0].ChartVersion != "0.4.0" {
		t.Fatalf("applies = %+v, want the current release reapplied", h.app.calls)
	}
}

// Declining an update leaves the previous AppArmor answer in the grant so the next
// update still sees the change and re-applies it.
func TestADeclinedChangedGrantAnswerRestoresTheGrant(t *testing.T) {
	grant, err := os.ReadFile("testdata/grant.yaml")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	grantPath := filepath.Join(dir, "grant.yaml")
	valuesPath := filepath.Join(dir, "values.yaml")
	values, err := os.ReadFile("testdata/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(valuesPath, values, 0o600); err != nil {
		t.Fatal(err)
	}
	updated := strings.Replace(string(grant), "global:\n  puid: 1000\n  pgid: 1000\n", "global:\n  puid: 1000\n  pgid: 1000\n  appArmor: false\n", 1)
	if err := os.WriteFile(grantPath, []byte(updated), 0o600); err != nil {
		t.Fatal(err)
	}
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.confirm.answer = false
	if _, err := h.u.Run(t.Context(), Options{
		Apply:              release.Options{GrantPath: grantPath, ValuesPath: valuesPath},
		GrantAnswerChanged: true,
	}); !errors.Is(err, release.ErrCancelled) {
		t.Fatalf("update decline = %v, want ErrCancelled", err)
	}
	if got := string(mustReadFile(t, grantPath)); !strings.Contains(got, "appArmor: true") {
		t.Fatalf("declined update did not restore the previous answer:\n%s", got)
	}
}

func mustReadFile(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// An unchanged grant answer leaves a current box current: no apply, no question.
func TestAnUnchangedGrantAnswerLeavesACurrentBoxCurrent(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)

	res, err := h.answerChanged(t, false, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !res.Current || len(res.Steps) != 0 {
		t.Fatalf("result = %+v, want current", res)
	}
	if len(h.app.calls) != 0 || h.confirm.asks != 0 || len(h.scales()) != 0 {
		t.Fatalf("a current box wrote: applies=%d asks=%d scales=%v", len(h.app.calls), h.confirm.asks, h.scales())
	}
	if !strings.HasPrefix(h.out.String(), "· s5n 0.4.0 is current") {
		t.Fatalf("first line does not answer:\n%s", h.out)
	}
}

// A newer chart keeps its normal release-to-release step; the changed answer does
// not add a separate same-version step.
func TestAChangedGrantAnswerWithANewerChartTakesTheNormalStep(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)

	res, err := h.answerChanged(t, false, true)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.4.0" || res.Steps[0].To != "0.5.0" {
		t.Fatalf("steps = %+v, want the normal 0.4.0 -> 0.5.0 step", res.Steps)
	}
	if len(res.Steps[0].Moving) != 1 || res.Steps[0].Moving[0] != "sonarr" {
		t.Fatalf("moving = %v, want sonarr", res.Steps[0].Moving)
	}
	if len(h.app.calls) == 0 || h.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the 0.5.0 step applied", h.app.calls)
	}
	if !strings.Contains(h.out.String(), "s5n 0.4.0 → 0.5.0 · 1 step · sonarr moves") {
		t.Fatalf("the plan is not the normal release move:\n%s", h.out)
	}
}

// --check plans the same-version step but writes and applies nothing.
func TestACheckWithAChangedGrantAnswerAppliesNothing(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)

	res, err := h.answerChanged(t, true, true)
	if err != nil {
		t.Fatalf("update --check: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.4.0" || res.Steps[0].To != "0.4.0" {
		t.Fatalf("steps = %+v, want the planned same-release step", res.Steps)
	}
	if len(h.app.calls) != 0 || h.confirm.asks != 0 || len(h.scales()) != 0 || len(h.snaps.takes) != 0 {
		t.Fatalf("--check wrote: applies=%d asks=%d scales=%v snapshots=%d", len(h.app.calls), h.confirm.asks, h.scales(), len(h.snaps.takes))
	}
	if !strings.Contains(h.out.String(), "--check: nothing was written but the check time") {
		t.Fatalf("the check output does not say nothing was written:\n%s", h.out)
	}
}
