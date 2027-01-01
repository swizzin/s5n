package main

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/runlog"
	"github.com/swizzin/s5n/internal/say"
)

// hopAt is the pin these tests' release carries.
const hopAt = "v1.37.3+k0s.0"

// hopRun is one converge with a k0s hop that does whatever the test says, and the trace
// of what ran when.
func (c *convergeCase) hopRun(t *testing.T, pins release.Versions, hop func(context.Context, release.Versions) (bootstrap.K0sHopResult, error), order *[]string) converge {
	t.Helper()
	conv := c.converge(pins)
	conv.hop = func(ctx context.Context, got release.Versions) (bootstrap.K0sHopResult, error) {
		*order = append(*order, "hop")
		return hop(ctx, got)
	}
	conv.trim = func(context.Context) (bootstrap.K0sTrimResult, error) {
		*order = append(*order, "trim")
		c.trimmed++
		return c.trimmed2, nil
	}
	return conv
}

// The hop runs before the trim and the platform, and says the two versions in one row.
func TestAHopMovesK0sBeforeThePlatform(t *testing.T) {
	c := newConvergeCase(t)
	var order []string
	var asked string
	conv := c.hopRun(t, release.Versions{K0s: hopAt}, func(_ context.Context, pins release.Versions) (bootstrap.K0sHopResult, error) {
		asked = pins.K0s
		return bootstrap.K0sHopResult{Changed: true, From: "v1.37.2+k0s.1", To: hopAt}, nil
	}, &order)
	if err := conv.run(context.Background()); err != nil {
		t.Fatalf("converge: %v", err)
	}
	if asked != hopAt {
		t.Errorf("the hop was asked for %q, want the release's pin %q", asked, hopAt)
	}
	if got := strings.Join(order, " · "); got != "hop · trim" {
		t.Errorf("the steps ran %q, want the hop first", got)
	}
	if c.decided != 1 {
		t.Errorf("the platform was decided %d times, want once after the hop", c.decided)
	}
	out := c.out.String()
	if !strings.Contains(out, "✓ k0s") || !strings.Contains(out, "v1.37.2+k0s.1 → "+hopAt) {
		t.Errorf("the hop has no row:\n%s", out)
	}
}

// A hop that did not come up leaves one row naming the version it is back on and the log,
// and the hop stops there: no trim, no platform, no chart.
func TestAFailedHopStopsTheHop(t *testing.T) {
	dir := t.TempDir()
	lg, err := runlog.OpenAt(dir, "update")
	if err != nil {
		t.Fatal(err)
	}
	old := runLog
	runLog = lg
	defer func() { runLog = old }()

	c := newConvergeCase(t)
	var order []string
	failure := errors.New("k0s v1.37.3+k0s.0 did not come up (exit status 1); box is back on v1.37.2+k0s.1")
	conv := c.hopRun(t, release.Versions{K0s: hopAt}, func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
		return bootstrap.K0sHopResult{From: "v1.37.2+k0s.1", Restored: true}, failure
	}, &order)
	got := conv.run(context.Background())
	if got == nil {
		t.Fatal("a hop that did not come up carried on")
	}
	if !strings.Contains(got.Error(), "back on v1.37.2+k0s.1") {
		t.Errorf("the failure does not name the version it is back on: %v", got)
	}
	if c.decided != 0 || len(order) != 1 {
		t.Errorf("the hop carried on after the failure: order %q, platform decided %d times", order, c.decided)
	}
	out := c.out.String()
	for _, want := range []string{"✗ k0s", "back on v1.37.2+k0s.1", "the log is " + lg.Path()} {
		if !strings.Contains(out, want) {
			t.Errorf("the failed hop does not say %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "✓") {
		t.Errorf("a failed hop reads as done:\n%s", out)
	}
}

// A hop that could not put the old version back says that, which is the one sentence a
// person has to act on.
func TestAHopThatCannotComeBackSaysSo(t *testing.T) {
	c := newConvergeCase(t)
	var order []string
	conv := c.hopRun(t, release.Versions{K0s: hopAt}, func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
		return bootstrap.K0sHopResult{From: "v1.37.2+k0s.1", RollbackFailed: true}, errors.New("k0s v1.37.3+k0s.0 did not come up")
	}, &order)
	if err := conv.run(context.Background()); err == nil {
		t.Fatal("converge carried on")
	}
	out := c.out.String()
	if !strings.Contains(out, "update failed · rollback to v1.37.2+k0s.1 failed") {
		t.Errorf("the row does not say the old version did not come back:\n%s", out)
	}
}

func TestAHopThatNeverMovedK0sClaimsNoRollback(t *testing.T) {
	for from, want := range map[string]string{"v1.37.2+k0s.1": "update failed · still on v1.37.2+k0s.1", "": "update failed\n"} {
		c := newConvergeCase(t)
		var order []string
		conv := c.hopRun(t, release.Versions{K0s: hopAt}, func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
			return bootstrap.K0sHopResult{From: from}, errors.New("read the kubelet version: apiserver unreachable")
		}, &order)
		if err := conv.run(context.Background()); err == nil {
			t.Fatal("converge carried on")
		}
		if out := c.out.String(); !strings.Contains(out, want) || strings.Contains(out, "rollback") {
			t.Errorf("from %q: the row does not say %q:\n%s", from, want, out)
		}
	}
}

// Only a cluster box installed is box's to move, and only a release that pins a k0s is a
// move at all.
func TestAHopIsSkippedOnAClusterBoxDidNotInstall(t *testing.T) {
	for _, tc := range []struct {
		name   string
		source bootstrap.Source
		pins   release.Versions
		// want is the steps after the hop: the trim is box's on its own cluster too.
		want string
	}{
		{"someone else's cluster", bootstrap.SourceExternal, release.Versions{K0s: hopAt}, ""},
		{"a release that pins no k0s", bootstrap.SourceK0sManaged, release.Versions{}, "trim"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := newConvergeCase(t)
			rec := &bootstrap.Record{
				Source:     tc.source,
				Kubeconfig: "/etc/s5n/kubeconfig",
				Platform: bootstrap.PlatformConfig{
					GatewayAPI: bootstrap.ModeAuto, LoadBalancer: bootstrap.ModeAuto,
					Gateway: bootstrap.ModeAuto, CertManager: bootstrap.ModeAuto,
				},
			}
			if err := (bootstrap.FilesystemRecords{Path: c.record}).Save(rec); err != nil {
				t.Fatal(err)
			}
			var order []string
			conv := c.hopRun(t, tc.pins, func(context.Context, release.Versions) (bootstrap.K0sHopResult, error) {
				t.Error("the hop ran on a box whose k0s is not box's")
				return bootstrap.K0sHopResult{}, nil
			}, &order)
			if err := conv.run(context.Background()); err != nil {
				t.Fatalf("converge: %v", err)
			}
			if got := strings.Join(order, " · "); got != tc.want {
				t.Errorf("the steps ran %q, want %q", got, tc.want)
			}
		})
	}
}

// A check plans the move from the binary's own version and the release's pin, and is
// quiet where the pin is what runs or behind it.
func TestACheckPlansTheK0sMove(t *testing.T) {
	record := newConvergeCase(t).record
	read := func(string) (string, error) { return "v1.37.2+k0s.1", nil }
	row, ok := hopCheck{
		record:  record,
		pins:    release.Versions{K0s: hopAt},
		Running: func() (string, error) { return read("") },
	}.row()
	if !ok {
		t.Fatal("the check planned no move for a newer pin")
	}
	if row.Facts[0] != "v1.37.2+k0s.1 → "+hopAt {
		t.Errorf("the check says %q, want the two versions", row.Facts)
	}
	for _, pins := range []release.Versions{
		{K0s: "v1.37.2+k0s.1"}, // what runs
		{K0s: "v1.37.1+k0s.0"}, // behind it
		{K0s: "not a version"}, // unreadable
		{},                     // no pin
	} {
		if _, ok := (hopCheck{record: record, pins: pins, Running: func() (string, error) { return read("") }}).row(); ok {
			t.Errorf("the check planned a move for %q", pins.K0s)
		}
	}
}

// A check is silent on a box whose k0s is not box's, and one whose binary cannot be read.
func TestACheckIsQuietWhereThereIsNoHop(t *testing.T) {
	c := newConvergeCase(t)
	rec := &bootstrap.Record{
		Source: bootstrap.SourceExternal, Kubeconfig: "/etc/s5n/kubeconfig",
		Platform: bootstrap.PlatformConfig{
			GatewayAPI: bootstrap.ModeAuto, LoadBalancer: bootstrap.ModeAuto,
			Gateway: bootstrap.ModeAuto, CertManager: bootstrap.ModeAuto,
		},
	}
	if err := (bootstrap.FilesystemRecords{Path: c.record}).Save(rec); err != nil {
		t.Fatal(err)
	}
	running := func() (string, error) { return "v1.37.2+k0s.1", nil }
	if _, ok := (hopCheck{record: c.record, pins: release.Versions{K0s: hopAt}, Running: running}).row(); ok {
		t.Error("a check planned a hop on someone else's cluster")
	}
	if _, ok := (hopCheck{record: c.record, pins: release.Versions{K0s: hopAt}, Running: func() (string, error) {
		return "", errors.New("no k0s binary")
	}}).row(); ok {
		t.Error("a check planned a hop it could not read the version for")
	}
}

// The row a check prints is an install-shaped row, not a done one: nothing has moved.
func TestTheCheckRowIsNotARunRow(t *testing.T) {
	var out strings.Builder
	record := newConvergeCase(t).record
	hopCheck{
		record: record, pins: release.Versions{K0s: hopAt},
		out:     &say.Plain{W: &out, Err: &out},
		Running: func() (string, error) { return "v1.37.2+k0s.1", nil },
	}.run()
	if !strings.Contains(out.String(), "~ k0s") || !strings.Contains(out.String(), "v1.37.2+k0s.1 → "+hopAt) {
		t.Errorf("the check printed %q", out.String())
	}
}
