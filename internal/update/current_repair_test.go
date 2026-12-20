package update

import (
	"context"
	"testing"

	"github.com/swizzin/s5n/internal/release"
)

type currentRepairHosts struct {
	missing int
	ensured int
}

func (h *currentRepairHosts) Missing(context.Context, release.HostPlan) ([]string, error) {
	h.missing++
	return []string{"box.example.test"}, nil
}

func (h *currentRepairHosts) Ensure(context.Context, release.HostPlan) error {
	h.ensured++
	return nil
}

type currentRepairAnchor struct{ planned int }

func (a *currentRepairAnchor) Plan(context.Context, release.AnchorPlan) (string, error) {
	a.planned++
	return "replace the host CA ConfigMap testbox/s5n-host-ca", nil
}

func (a *currentRepairAnchor) Ensure(context.Context, release.AnchorPlan) error { return nil }

// A release already at the target can still have a half-finished root re-key:
// its serving leaf and host-CA anchor still name the old root. Update must
// converge the pins and run the host/anchor repair even when no chart moves.
func TestACurrentUpdateRepairsHostTLSOutsideTheRelease(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	hosts := &currentRepairHosts{}
	anchor := &currentRepairAnchor{}
	h.u.Apply = func(ctx context.Context, opts release.Options) (release.Result, error) {
		if !opts.OutsideOnly {
			t.Fatal("current-update repair was not an OutsideOnly apply")
		}
		if opts.ChartVersion != "0.4.0" {
			t.Fatalf("current-update repair loaded chart %q, want the installed 0.4.0", opts.ChartVersion)
		}
		if opts.Hosts == nil || opts.Anchor == nil {
			t.Fatal("current-update repair lost the host or anchor step")
		}
		if _, err := opts.Hosts.Missing(ctx, release.HostPlan{Domain: "box.example.test", Hosts: []string{"box.example.test"}}); err != nil {
			return release.Result{}, err
		}
		if _, err := opts.Anchor.Plan(ctx, release.AnchorPlan{Domain: "box.example.test", Namespace: "testbox"}); err != nil {
			return release.Result{}, err
		}
		return release.Result{}, nil
	}
	opts := release.Options{
		GrantPath:  h.grant,
		ValuesPath: h.values,
		Hosts:      hosts,
		Anchor:     anchor,
	}
	res, err := h.u.Run(context.Background(), Options{Apply: opts})
	if err != nil {
		t.Fatal(err)
	}
	if !res.Current {
		t.Fatalf("result = %+v, want current", res)
	}
	if hosts.missing == 0 || anchor.planned == 0 {
		t.Fatalf("current update repaired no stale state: host checks=%d anchor plans=%d", hosts.missing, anchor.planned)
	}
}

// A box-only release leaves the chart current, so update's current path must
// still converge the host: the AppArmor bridge's loaded containerd profile is
// repaired there even when no k0s hop or chart move happens.
func TestACurrentUpdateRunsTheHostConverge(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	var converged []Step
	h.u.Converge = func(_ context.Context, step Step) error {
		converged = append(converged, step)
		return nil
	}
	res, err := h.run(t, false)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Current {
		t.Fatalf("result = %+v, want current", res)
	}
	if len(converged) != 1 || converged[0].From != "0.4.0" || converged[0].To != "0.4.0" {
		t.Fatalf("current update converged %+v, want the current release once", converged)
	}
	if len(h.app.calls) != 0 || h.confirm.asks != 0 {
		t.Fatalf("current converge moved the release or asked: applies=%d asks=%d", len(h.app.calls), h.confirm.asks)
	}
}
