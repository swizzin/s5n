package main

import (
	"context"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

// convergePins is a release's platform pins: not this checkout's, so a version read
// anywhere else shows up.
var convergePins = release.Versions{
	Authelia:     "docker.io/example/authelia:1.0.0@sha256:" + strings.Repeat("d", 64),
	K0s:          "v9.8.0+k0s.1",
	EnvoyGateway: "1.10.0",
	MetalLB:      "0.16.2",
	CertManager:  "v1.21.3",
}

// convergePlatform is what the read-only probe reports on a box that already has its
// platform: the three releases are "used" until Manage makes them box's.
func convergePlatform() []bootstrap.ComponentResult {
	return []bootstrap.ComponentResult{
		{Component: bootstrap.ComponentGatewayAPI, Action: "use", Outcome: bootstrap.OutcomePresent, Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentLoadBalancer, Action: "probe", Outcome: bootstrap.OutcomeNotProbed, Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentGateway, Action: "use", Outcome: bootstrap.OutcomePresent, Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentCertManager, Action: "use", Outcome: bootstrap.OutcomePresent, Mode: bootstrap.ModeAuto},
	}
}

// fakeConvergeReleases is the platform's Helm half.
type fakeConvergeReleases struct {
	versions  map[string]string
	unowned   map[string]bool
	installed []platform.Release
}

func (f *fakeConvergeReleases) Version(_ context.Context, name, namespace string) (string, bool, bool, error) {
	key := namespace + "/" + name
	version, ok := f.versions[key]
	return version, ok && !f.unowned[key], ok, nil
}

func (f *fakeConvergeReleases) Install(_ context.Context, spec platform.Release) error {
	f.installed = append(f.installed, spec)
	return nil
}

// fakeConvergeCluster is the platform's cluster half: everything allowed, everything
// ready at once, and nothing written unless a step runs.
type fakeConvergeCluster struct {
	writes int
}

func (f *fakeConvergeCluster) Allowed(context.Context, platform.Access) (bool, error) {
	return true, nil
}

func (f *fakeConvergeCluster) PrimaryInternalIP(context.Context) (string, error) {
	return "192.0.2.10", nil
}

// Get answers absent: this fake is a cluster box installs the platform into, so the
// plan has nothing to find already there.
func (f *fakeConvergeCluster) Get(context.Context, string, string, string, string, string) (map[string]any, bool, error) {
	return nil, false, nil
}

func (f *fakeConvergeCluster) Apply(context.Context, []map[string]any) error {
	f.writes++
	return nil
}

func (f *fakeConvergeCluster) Await(context.Context, platform.Wait) error { return nil }

func (f *fakeConvergeCluster) CertificateReady(context.Context, string, string) (bool, string, error) {
	return true, "", nil
}

// LuaEnabled answers on, as box's own install leaves it: off would make a release at
// its pin refresh, which is a different test.
func (f *fakeConvergeCluster) LuaEnabled(context.Context) (bool, error) { return true, nil }

// fakeConvergeProbe answers with an address: whether MetalLB is installed is then a
// decision about ownership, not about the Gateway.
type fakeConvergeProbe struct{ asked int }

func (f *fakeConvergeProbe) Address(context.Context, time.Duration) (platform.GatewayAnswer, error) {
	f.asked++
	return platform.GatewayAnswer{Address: "192.0.2.10", Status: "True", ProxyReady: true}, nil
}

func (f *fakeConvergeProbe) Reachable(context.Context, string, time.Duration) (int, error) {
	return 404, nil
}

// convergeCase is one update hop's converge over a temp host: the record says what
// the cluster is, the platform's clients are fakes, and the trim counts its calls.
type convergeCase struct {
	record       string
	appArmorRoot string
	out          strings.Builder
	rel          *fakeConvergeReleases
	cluster      *fakeConvergeCluster
	probe        *fakeConvergeProbe
	// decision is what the recorded cluster answers, and decided counts the times it
	// was asked at all.
	decision bootstrap.Result
	decided  int
	trimmed  int
	trimmed2 bootstrap.K0sTrimResult
}

func newConvergeCase(t *testing.T) *convergeCase {
	t.Helper()
	c := &convergeCase{
		record:       filepath.Join(t.TempDir(), "cluster.yaml"),
		appArmorRoot: t.TempDir(),
		rel:          &fakeConvergeReleases{versions: map[string]string{}, unowned: map[string]bool{}},
		cluster:      &fakeConvergeCluster{},
		probe:        &fakeConvergeProbe{},
	}
	rec := &bootstrap.Record{
		Source:     bootstrap.SourceK0sManaged,
		Kubeconfig: "/etc/s5n/kubeconfig",
		Platform: bootstrap.PlatformConfig{
			GatewayAPI: bootstrap.ModeAuto, LoadBalancer: bootstrap.ModeAuto,
			Gateway: bootstrap.ModeAuto, CertManager: bootstrap.ModeAuto,
		},
		GatewayClass: "eg",
	}
	if err := (bootstrap.FilesystemRecords{Path: c.record}).Save(rec); err != nil {
		t.Fatal(err)
	}
	c.decision = bootstrap.Result{
		Action:       bootstrap.ActionUseManaged,
		Source:       bootstrap.SourceK0sManaged,
		Kubeconfig:   "/etc/s5n/kubeconfig",
		Distribution: bootstrap.DistK0s,
		Nodes:        1,
		Platform:     convergePlatform(),
		Gateway:      bootstrap.GatewayChoice{Class: "eg"},
	}
	return c
}

func (c *convergeCase) converge(pins release.Versions) converge {
	out := &say.Plain{W: &c.out, Err: &c.out, Log: &c.out}
	return converge{
		record: c.record,
		pins:   pins,
		out:    out,
		idle:   true,
		appArmor: &hostAppArmorSeam{
			root:       c.appArmorRoot,
			isRoot:     func() bool { return true },
			advertised: func(context.Context) bool { return false },
		},
		cluster: func(context.Context) (bootstrap.Result, error) {
			c.decided++
			return c.decision, nil
		},
		trim: func(context.Context) (bootstrap.K0sTrimResult, error) {
			c.trimmed++
			return c.trimmed2, nil
		},
		decision: func(res bootstrap.Result) *platform.Decision {
			return &platform.Decision{
				GatewayClass: res.Gateway.Class,
				Pins:         pins,
				Open:         func() (platform.Cluster, error) { return c.cluster, nil },
				Releases:     c.rel,
				Probe:        func() (platform.GatewayProbe, error) { return c.probe, nil },
				Confirm:      answered{},
				Say:          out,
			}
		},
	}
}

// A hop moves the platform to its release's pins: every release box owns, at the
// version the release names.
func TestAHopMovesThePlatformToItsReleasePins(t *testing.T) {
	c := newConvergeCase(t)
	c.rel.versions = map[string]string{
		"envoy-gateway-system/envoy-gateway": "1.0.0",
		"cert-manager/cert-manager":          "v1.0.0",
		"metallb-system/metallb":             "0.0.1",
	}
	if err := c.converge(convergePins).run(context.Background()); err != nil {
		t.Fatalf("the hop: %v\n%s", err, c.out.String())
	}
	got := map[string]string{}
	for _, r := range c.rel.installed {
		got[r.Name] = r.Version
	}
	for name, want := range map[string]string{
		platform.EnvoyGatewayRelease: convergePins.EnvoyGateway,
		platform.CertManagerRelease:  convergePins.CertManager,
		platform.MetalLBRelease:      convergePins.MetalLB,
	} {
		if got[name] != want {
			t.Errorf("%s: moved to %q, want %q", name, got[name], want)
		}
	}
	if c.trimmed != 1 {
		t.Errorf("the k0s trim ran %d times, want once", c.trimmed)
	}
}

// A hop whose pins are the ones deployed changes nothing at all: no Helm, no
// manifest, no probe. An update that bumps no platform pin says one line in the log.
func TestAHopWithItsPinsDeployedChangesNothing(t *testing.T) {
	c := newConvergeCase(t)
	c.rel.versions = map[string]string{
		"envoy-gateway-system/envoy-gateway": convergePins.EnvoyGateway,
		"cert-manager/cert-manager":          convergePins.CertManager,
		"metallb-system/metallb":             convergePins.MetalLB,
	}
	if err := c.converge(convergePins).run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if len(c.rel.installed) != 0 {
		t.Fatalf("a hop at its pins ran Helm: %+v", c.rel.installed)
	}
	if c.cluster.writes != 0 || c.probe.asked != 0 {
		t.Errorf("a hop at its pins wrote %d object sets and probed %d times", c.cluster.writes, c.probe.asked)
	}
	if !strings.Contains(c.out.String(), "the platform is at this release's pins") {
		t.Errorf("the hop said nothing about the platform:\n%s", c.out.String())
	}
}

// Somebody else's implementation is probed and never upgraded: the hop stops at the
// Gateway's address, which is what the operator's own layer has to answer.
func TestAHopProbesTheComponentItDoesNotOwn(t *testing.T) {
	c := newConvergeCase(t)
	c.rel.versions = map[string]string{"envoy-gateway-system/envoy-gateway": "1.0.0"}
	c.rel.unowned["envoy-gateway-system/envoy-gateway"] = true
	if err := c.converge(convergePins).run(context.Background()); err != nil {
		t.Fatal(err)
	}
	for _, r := range c.rel.installed {
		if r.Name == platform.EnvoyGatewayRelease {
			t.Fatalf("box moved an Envoy Gateway it does not own: %+v", r)
		}
	}
	if c.probe.asked == 0 {
		t.Error("the operator's Gateway was not probed")
	}
}

// A host with no record has no platform to apply and says nothing: a user's update has
// namespaced credentials, no record of its own, and never touches the platform.
func TestAConvergeWithoutARecordPlansNothing(t *testing.T) {
	c := newConvergeCase(t)
	c.record = filepath.Join(t.TempDir(), "absent.yaml")
	if err := c.converge(convergePins).run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if c.decided != 0 || c.trimmed != 0 || len(c.rel.installed) != 0 || c.cluster.writes != 0 {
		t.Errorf("a host with no record was converged: decision %d, trim %d, installs %+v, writes %d",
			c.decided, c.trimmed, c.rel.installed, c.cluster.writes)
	}
	if out := c.out.String(); out != "" {
		t.Errorf("a host with no record said %q, want nothing", out)
	}
}

// A recorded cluster that no longer answers is not one to write to: the hop stops
// with the decision's own reason.
func TestAHopStopsWhereTheRecordedClusterStopped(t *testing.T) {
	c := newConvergeCase(t)
	c.decision = bootstrap.Result{Action: bootstrap.ActionStop, Reason: "recorded cluster did not answer /version: connection refused"}
	err := c.converge(convergePins).run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("err = %v, want the decision's reason", err)
	}
	if len(c.rel.installed) != 0 || c.cluster.writes != 0 {
		t.Error("a stopped decision still wrote to the cluster")
	}
}

// The check reads and does not write: one row per component that would move, and
// nothing where none would.
func TestACheckNamesTheComponentsThatWouldMove(t *testing.T) {
	c := newConvergeCase(t)
	c.rel.versions = map[string]string{
		"envoy-gateway-system/envoy-gateway": "1.0.0",
		"cert-manager/cert-manager":          convergePins.CertManager,
		"metallb-system/metallb":             "0.0.1",
	}
	if err := convergeCheck(context.Background(), c.converge(convergePins)); err != nil {
		t.Fatal(err)
	}
	out := c.out.String()
	if !strings.Contains(out, "envoy-gateway") || !strings.Contains(out, "1.0.0 → "+convergePins.EnvoyGateway) {
		t.Errorf("the check does not plan the Envoy Gateway move:\n%s", out)
	}
	if !strings.Contains(out, "metallb") || !strings.Contains(out, "0.0.1 → "+convergePins.MetalLB) {
		t.Errorf("the check does not plan the MetalLB move:\n%s", out)
	}
	if strings.Contains(out, "cert-manager ") {
		t.Errorf("the check plans a release already at its pin:\n%s", out)
	}
	if len(c.rel.installed) != 0 || c.cluster.writes != 0 {
		t.Error("the check wrote to the cluster")
	}
}

// A decision that fails to read stops the hop with its error, before any write.
func TestAHopStopsWhereItsDecisionFails(t *testing.T) {
	c := newConvergeCase(t)
	conv := c.converge(convergePins)
	conv.cluster = func(context.Context) (bootstrap.Result, error) {
		return bootstrap.Result{}, errors.New("platform probe: the API server refused the list")
	}
	if err := conv.run(context.Background()); err == nil || !strings.Contains(err.Error(), "refused the list") {
		t.Fatalf("err = %v, want the decision's error", err)
	}
}

// A platform plan that only re-keys box's root is work for an otherwise idle
// update; skipping ApplyPlan would leave a P-256 root in place forever.
func TestAPlannedRootRekeyIsPlatformWork(t *testing.T) {
	plan := platform.Plan{Steps: []platform.Step{{
		Kind:  platform.StepIssuers,
		Rekey: true,
		What:  "cert-manager ClusterIssuers and box's root",
	}}}
	if !movesReleases(plan) {
		t.Fatal("movesReleases ignored a planned root re-key")
	}
	if movesReleases(platform.Plan{Steps: []platform.Step{{Kind: platform.StepIssuers}}}) {
		t.Fatal("movesReleases treated a plain issuer step as work")
	}
}
