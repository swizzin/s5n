package platform

import (
	"context"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/bootstrap"
)

// found is a cluster where every capability is already there: the read-only probe's
// answer on a box that has a platform layer, which is what the record's decision sees
// on a re-run.
func found() []bootstrap.ComponentResult {
	return []bootstrap.ComponentResult{
		{Component: bootstrap.ComponentGatewayAPI, Action: "use", Outcome: bootstrap.OutcomePresent, Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentLoadBalancer, Action: "probe", Outcome: bootstrap.OutcomeNotProbed, Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentGateway, Action: "use", Outcome: bootstrap.OutcomePresent, Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentCertManager, Action: "use", Outcome: bootstrap.OutcomePresent, Mode: bootstrap.ModeAuto},
	}
}

// old is a box installed by a release before this one: every release box owns runs an
// older version than the pin the release names.
func old() map[string]string {
	return map[string]string{
		"envoy-gateway-system/envoy-gateway": "1.0.0",
		"cert-manager/cert-manager":          "v1.0.0",
		"metallb-system/metallb":             "0.0.1",
	}
}

// A platform the probe found is still box's to move when every release carrying it is
// box's own: the re-run upgrades each of them to the release's pins.
func TestConvergeUpgradesEveryReleaseBoxOwns(t *testing.T) {
	f := newFixture()
	f.rel.versions = old()
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}

	if _, err := f.d.Apply(context.Background(), found()); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, r := range f.rel.installed {
		got[r.Name] = r.Version
	}
	want := map[string]string{
		EnvoyGatewayRelease: pins.EnvoyGateway,
		CertManagerRelease:  pins.CertManager,
		MetalLBRelease:      pins.MetalLB,
	}
	for name, version := range want {
		if got[name] != version {
			t.Errorf("%s: upgraded to %q, want the pin %q", name, got[name], version)
		}
	}
	if len(got) != len(want) {
		t.Errorf("upgraded %v, want the three releases box owns", got)
	}
}

// A release already at the pin is verified, not rewritten: nothing runs Helm.
func TestConvergeLeavesAPlatformAtThePinsAlone(t *testing.T) {
	f := newFixture()
	f.rel.versions = map[string]string{
		"envoy-gateway-system/envoy-gateway": pins.EnvoyGateway,
		"cert-manager/cert-manager":          pins.CertManager,
		"metallb-system/metallb":             pins.MetalLB,
	}
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}

	if _, err := f.d.Apply(context.Background(), found()); err != nil {
		t.Fatal(err)
	}
	if len(f.rel.installed) != 0 {
		t.Fatalf("Helm was called for releases already at the pin: %+v", f.rel.installed)
	}
	if !strings.Contains(f.log.String(), "already at "+pins.CertManager) {
		t.Errorf("the plan did not say the release is already there:\n%s", f.log.String())
	}
}

// Somebody else's implementation is probed, never upgraded: a release without box's
// label is the operator's, so the capability stays what the probe found.
func TestConvergeProbesWhatItDoesNotOwn(t *testing.T) {
	f := newFixture()
	f.rel.versions = old()
	f.rel.unowned = map[string]bool{
		"envoy-gateway-system/envoy-gateway": true,
		"cert-manager/cert-manager":          true,
		"metallb-system/metallb":             true,
	}
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}

	if _, err := f.d.Apply(context.Background(), found()); err != nil {
		t.Fatal(err)
	}
	if len(f.rel.installed) != 0 {
		t.Fatalf("box moved a release it does not own: %+v", f.rel.installed)
	}
	if f.probe.addressCalls == 0 || f.probe.reachCalls == 0 {
		t.Errorf("the address layer was not probed: %d address calls, %d reachability calls", f.probe.addressCalls, f.probe.reachCalls)
	}
}

// A component the operator declared external is never moved, even when box's own
// release is what provides it.
func TestConvergeLeavesAnExternalComponentAlone(t *testing.T) {
	f := newFixture()
	f.rel.versions = old()
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}
	comps := found()
	comps[1].Mode = bootstrap.ModeExternal
	comps[1].Action = "verify"

	if _, err := f.d.Apply(context.Background(), comps); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.rel.installed {
		if r.Name == MetalLBRelease {
			t.Fatalf("box moved a component the operator made external: %+v", r)
		}
	}
	if f.probe.addressCalls == 0 {
		t.Error("the external address layer was not probed")
	}
}
