package platform

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/say"
)

// runGuardFixture is the guard's step with no platform plan: the seams an update
// wires, and a cluster that answers with one pod and one Service.
func runGuardFixture(t *testing.T, state GuardState) (*Decision, *fakeGuardHost, *fakeGuardCluster) {
	t.Helper()
	reads := &fakeGuardCluster{
		spec:    hostguard.Spec{V4: []string{"10.244.0.0/16", "10.96.0.0/12"}},
		exempt:  []hostguard.Exempt{{Addr: "10.96.0.1", Port: 443}},
		targets: []string{"10.96.50.1:80", "10.244.0.7:10000"},
	}
	host := &fakeGuardHost{proof: Proof{RootConnected: true}}
	state.StatePath = filepath.Join(t.TempDir(), "guard-state")
	state.Now = func() time.Time { return time.Date(2026, 12, 7, 3, 14, 0, 0, time.UTC) }
	d := &Decision{
		Guard:      state,
		GuardReads: func() (GuardCluster, error) { return reads, nil },
		HostGuard:  host,
	}
	return d, host, reads
}

func TestRunGuardWritesTheSameRuleAsTheStep(t *testing.T) {
	d, host, reads := runGuardFixture(t, GuardState{On: true, Trusted: []int{972, 973}, Installed: true})
	res := d.RunGuard(context.Background())
	if !res.On || res.Warning != "" {
		t.Fatalf("RunGuard = %+v, want the guard on", res)
	}
	if host.written == nil {
		t.Fatal("the guard was never written")
	}
	if got, want := strings.Join(host.written.V4, " "), "10.96.0.0/12 10.244.0.0/16"; got != want {
		t.Errorf("networks = %q, want %q", got, want)
	}
	if len(host.written.Trusted) != 3 || host.written.Trusted[0] != 0 || host.written.Trusted[2] != 973 {
		t.Errorf("trusted uids = %v, want root and the control plane's", host.written.Trusted)
	}
	if len(host.written.Exempt) != 1 || host.written.Exempt[0].Port != 443 {
		t.Errorf("exemptions = %v, want the API server", host.written.Exempt)
	}
	if host.proved != 1 {
		t.Errorf("the proof ran %d times, want once", host.proved)
	}
	if len(reads.targets) != 2 {
		t.Errorf("the proof dialled %v, want the cluster's two addresses", reads.targets)
	}
}

func TestRunGuardWritesNothingWhenDetectionFindsAnAddressOutside(t *testing.T) {
	d, host, reads := runGuardFixture(t, GuardState{On: true, Installed: true})
	reads.outside = []string{"Pod ns/app at 192.0.2.9"}
	res := d.RunGuard(context.Background())
	if res.On {
		t.Fatal("a rule was written for an address the sets do not cover")
	}
	if host.written != nil || host.proved != 0 {
		t.Errorf("detection failed and box still wrote %v and proved %d times", host.written != nil, host.proved)
	}
	if !strings.Contains(res.Warning, "192.0.2.9") {
		t.Errorf("warning = %q, want the address named", res.Warning)
	}
}

// An update never fails over the guard, not even on the cluster box installed: a
// refused write and a proof that does not hold are both warnings here.
func TestRunGuardIsAWarningWhereTheStepWouldFail(t *testing.T) {
	for _, tc := range []struct {
		name  string
		host  *fakeGuardHost
		seam  bool
		proof Proof
		want  string
	}{
		{"root is not root", &fakeGuardHost{writeErr: errors.New("operation not permitted")}, true, Proof{}, "operation not permitted"},
		{"the kernel cannot filter", &fakeGuardHost{writeErr: fmt.Errorf("%w: function not implemented", hostguard.ErrNoPacketFilter)}, true, Proof{}, "host guard off: this kernel can't filter packets"},
		{"root refused too", &fakeGuardHost{proof: Proof{RootConnected: false}}, true, Proof{RootConnected: false}, "root could not reach"},
		{"unprivileged still connects", &fakeGuardHost{proof: Proof{RootConnected: true, UnprivilegedConnected: true}}, true, Proof{RootConnected: true, UnprivilegedConnected: true}, "an unprivileged process still reached"},
		{"nothing to prove with", &fakeGuardHost{proof: Proof{Warning: "no app address to dial"}}, true, Proof{Warning: "no app address to dial"}, "not proven"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d, _, _ := runGuardFixture(t, GuardState{On: true, Installed: true})
			d.HostGuard = tc.host
			res := d.RunGuard(context.Background())
			if res.On {
				t.Fatalf("RunGuard = %+v, want the guard not on", res)
			}
			if !strings.Contains(res.Warning, tc.want) {
				t.Errorf("warning = %q, want %q", res.Warning, tc.want)
			}
		})
	}
}

// The update's turn-on says what a failed proof saw, too: the log is the only place
// the address, the table and conntrack's line are written.
func TestRunGuardPrintsWhatAFailedProofSaw(t *testing.T) {
	d, host, _ := runGuardFixture(t, GuardState{On: true, Installed: true})
	var buf bytes.Buffer
	d.Say = &say.Plain{W: &buf, Log: &buf}
	host.proof = Proof{
		RootConnected:         true,
		UnprivilegedConnected: true,
		Evidence:              []string{"uid 65534 connected to 10.244.0.7:10000"},
	}
	res := d.RunGuard(context.Background())
	if res.On {
		t.Fatalf("RunGuard = %+v, want the guard not on", res)
	}
	if !strings.Contains(buf.String(), "uid 65534 connected to 10.244.0.7:10000") {
		t.Errorf("the log has no address:\n%s", buf.String())
	}
}

// An update is a warning, never a failure, when the cluster has an address outside the
// sets it just wrote: the rule is on, and what it misses is named in the log.
func TestRunGuardWarnsWhenTheClusterHasAnAddressOutside(t *testing.T) {
	d, host, reads := runGuardFixture(t, GuardState{On: true, Installed: true})
	var buf bytes.Buffer
	d.Say = &say.Plain{W: &buf, Log: &buf}
	reads.sequence = [][]string{nil, {"Pod ns/app at 10.88.0.5"}}
	res := d.RunGuard(context.Background())
	if res.On {
		t.Fatalf("RunGuard = %+v, want the guard not on", res)
	}
	if !strings.Contains(res.Warning, "10.88.0.5") {
		t.Errorf("warning = %q, want the address named", res.Warning)
	}
	if !strings.Contains(buf.String(), "the table covers ") {
		t.Errorf("the log does not say what the table covers:\n%s", buf.String())
	}
	if host.proved != 0 {
		t.Errorf("the update dialled %d times after the coverage failed", host.proved)
	}
}

func TestRunGuardWithoutAHostSeamWritesNothing(t *testing.T) {
	for _, tc := range []struct {
		name  string
		build func() *Decision
	}{
		{"no packet filter", func() *Decision {
			d, _, _ := runGuardFixture(t, GuardState{On: true})
			d.HostGuard = nil
			return d
		}},
		{"no cluster read", func() *Decision {
			d, _, _ := runGuardFixture(t, GuardState{On: true})
			d.GuardReads = nil
			return d
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			res := tc.build().RunGuard(context.Background())
			if res.On || res.Warning == "" {
				t.Fatalf("RunGuard = %+v, want a warning", res)
			}
		})
	}
}
