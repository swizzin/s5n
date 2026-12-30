package update

import (
	"slices"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/release"
)

func TestAnUpdateFinishesTheOneThatWasKilled(t *testing.T) {
	for name, tc := range map[string]struct {
		unfinished string
		offered    []string
		failed     []string
		want       string
	}{
		"still offered":                {unfinished: "0.5.0", offered: []string{"0.5.0"}, want: "0.5.0"},
		"a newer one is out":           {unfinished: "0.5.0", offered: []string{"0.5.0", "0.6.0"}, want: "0.6.0"},
		"no longer offered":            {unfinished: "0.5.0", want: "0.5.0"},
		"only an older one is offered": {unfinished: "0.6.0", offered: []string{"0.5.0"}, want: "0.6.0"},
		"it had failed before":         {unfinished: "0.5.0", offered: []string{"0.5.0"}, failed: []string{"0.5.0"}, want: "0.5.0"},
		"the same release, for a pin":  {unfinished: "0.4.0", want: "0.4.0"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.u.BoxVersion = "0.9.0"
			h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
			for _, version := range []string{"0.5.0", "0.6.0"} {
				h.charts.publish(version, "0.4.0", "0.4.0", digestB)
			}
			h.charts.releases = slices.DeleteFunc(h.charts.releases, func(r release.Published) bool {
				return r.Version != "0.4.0" && !slices.Contains(tc.offered, r.Version)
			})
			h.rel.state.UnfinishedUpdate = tc.unfinished
			h.state.state.Failed = tc.failed
			res, err := h.run(t, false)
			if err != nil {
				t.Fatalf("update: %v\n%s", err, h.out)
			}
			if res.Current || res.Target != tc.want || len(h.app.calls) == 0 {
				t.Fatalf("Current %v, Target %q, %d applies; want %s installed:\n%s", res.Current, res.Target, len(h.app.calls), tc.want, h.out)
			}
			if slices.Contains(res.Skipped, tc.want) {
				t.Errorf("Skipped = %v names the release this run installed", res.Skipped)
			}
		})
	}
}

func TestAnUnfinishedUpdateIsNeverUndoneByAnOlderRelease(t *testing.T) {
	setup := func(t *testing.T) *harness {
		h := newHarness(t)
		h.u.BoxVersion = "0.9.0"
		h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
		h.charts.publish("0.4.5", "0.4.0", "0.4.0", digestB)
		h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestC)
		h.rel.state.UnfinishedUpdate = "0.5.0"
		h.state.state.Failed = []string{"0.4.5"}
		return h
	}
	t.Run("--retry", func(t *testing.T) {
		h := setup(t)
		res, err := h.retry(t)
		if err != nil || res.Target != "0.5.0" || res.Retried != "" {
			t.Fatalf("Target %q, Retried %q, err %v; want the unfinished 0.5.0", res.Target, res.Retried, err)
		}
	})
	for _, version := range []string{"0.4.0", "0.4.5"} {
		t.Run("--chart-version "+version, func(t *testing.T) {
			h := setup(t)
			_, err := h.u.Run(t.Context(), Options{Apply: release.Options{GrantPath: h.grant, ValuesPath: h.values, ChartVersion: version}})
			if err == nil || !strings.Contains(err.Error(), "never moves a release backwards") || len(h.app.calls) != 0 {
				t.Fatalf("err = %v after %d applies, want a refusal and none", err, len(h.app.calls))
			}
		})
	}
}
