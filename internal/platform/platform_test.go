package platform

import (
	"bytes"
	"context"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/release/releasetest"
	"github.com/swizzin/s5n/internal/say"
)

// pins is this checkout's platform pins, read through the parser box uses, so a
// Renovate bump cannot fail the suite.
var pins = releasetest.MustPins()

// trace records the writes in order, so the ordering assertions are about side effects
// rather than the text box printed.
type trace struct{ steps []string }

func (t *trace) add(step string) {
	if t != nil {
		t.steps = append(t.steps, step)
	}
}

func (t *trace) String() string { return strings.Join(t.steps, ",") }

type fakeReleases struct {
	versions map[string]string
	// unowned names releases that exist without box's label.
	unowned   map[string]bool
	installed []Release
	err       error
	tr        *trace
}

func (f *fakeReleases) key(name, namespace string) string { return namespace + "/" + name }

func (f *fakeReleases) Version(_ context.Context, name, namespace string) (string, bool, bool, error) {
	if f.err != nil {
		return "", false, false, f.err
	}
	key := f.key(name, namespace)
	v, ok := f.versions[key]
	return v, ok && !f.unowned[key], ok, nil
}

func (f *fakeReleases) Install(_ context.Context, spec Release) error {
	if f.err != nil {
		return f.err
	}
	f.installed = append(f.installed, spec)
	f.tr.add("install:" + spec.Name)
	return nil
}

type fakeCluster struct {
	// mu is Denied's concurrency: the access questions go out together.
	mu            sync.Mutex
	deny          string
	denyNamespace string
	ip            string
	// lua is the running Envoy Gateway configuration's answer; box's own install
	// writes it, so a fixture without a release at its pin never reads it.
	lua       bool
	writes    [][]map[string]any
	awaits    []Wait
	allowed   []Access
	applyErrs []error
	tr        *trace
	// certNotReady is how many Certificate reads still answer "not ready".
	certNotReady int
	// certReason is what a not-ready Certificate says; certReads counts the polls.
	certReason string
	certReads  int
	// objects is what Get answers, by kind/namespace/name: an object the test did
	// not put there is absent.
	objects map[string]map[string]any
}

// Get answers from the objects the test put there.
func (f *fakeCluster) Get(_ context.Context, _, _, kind, namespace, name string) (map[string]any, bool, error) {
	obj, ok := f.objects[kind+"/"+namespace+"/"+name]
	return obj, ok, nil
}

func (f *fakeCluster) Allowed(_ context.Context, a Access) (bool, error) {
	f.mu.Lock()
	f.allowed = append(f.allowed, a)
	f.mu.Unlock()
	if a.Resource == f.deny && (f.denyNamespace == "" || a.Namespace == f.denyNamespace) {
		return false, nil
	}
	return true, nil
}

func (f *fakeCluster) PrimaryInternalIP(context.Context) (string, error) {
	if f.ip == "" {
		return "192.0.2.10", nil
	}
	return f.ip, nil
}

func (f *fakeCluster) Apply(_ context.Context, docs []map[string]any) error {
	if len(f.applyErrs) > 0 {
		err := f.applyErrs[0]
		f.applyErrs = f.applyErrs[1:]
		if err != nil {
			return err
		}
	}
	f.writes = append(f.writes, docs)
	kind, _, _ := objectMeta(docs[0])
	f.tr.add("apply:" + kind)
	return nil
}

func (f *fakeCluster) Await(_ context.Context, w Wait) error {
	f.awaits = append(f.awaits, w)
	f.tr.add("await:" + w.String())
	return nil
}

func (f *fakeCluster) LuaEnabled(context.Context) (bool, error) { return f.lua, nil }

func (f *fakeCluster) CertificateReady(_ context.Context, _, _ string) (bool, string, error) {
	f.tr.add("certificate-ready")
	f.certReads++
	if f.certNotReady > 0 {
		f.certNotReady--
		return false, f.certReason, nil
	}
	return true, "", nil
}

type fakeConfirm struct {
	answer bool
	asked  int
	// questions are the ones asked, in order, for a flow with more than one.
	questions []string
	tr        *trace
}

func (f *fakeConfirm) Ask(question string, _ bool) (bool, error) {
	f.asked++
	f.questions = append(f.questions, question)
	f.tr.add("confirm")
	return f.answer, nil
}

// fakeProbe answers Address calls in sequence, the last repeating.
type fakeProbe struct {
	answers      []GatewayAnswer
	addressErr   error
	reachCode    int
	reachErr     error
	addressCalls int
	reachCalls   int
	reached      string
	reachRetry   time.Duration
	addressWaits []time.Duration
	tr           *trace
}

func (f *fakeProbe) Address(_ context.Context, timeout time.Duration) (GatewayAnswer, error) {
	f.addressCalls++
	f.addressWaits = append(f.addressWaits, timeout)
	f.tr.add("address")
	if f.addressErr != nil {
		return GatewayAnswer{}, f.addressErr
	}
	if len(f.answers) == 0 {
		return GatewayAnswer{}, nil
	}
	answer := f.answers[0]
	if len(f.answers) > 1 {
		f.answers = f.answers[1:]
	}
	// An answer with an address means Programmed with a complete proxy rollout too,
	// unless a test says otherwise.
	if answer.Address != "" && answer.Status == "" {
		answer.Status = "True"
		answer.ProxyReady = true
	}
	return answer, nil
}

func (f *fakeProbe) Reachable(_ context.Context, address string, retry time.Duration) (int, error) {
	f.reachCalls++
	f.reached = address
	f.reachRetry = retry
	f.tr.add("reach")
	if f.reachErr != nil {
		return 0, f.reachErr
	}
	return f.reachCode, nil
}

// fixture is one Decision wired to recording fakes.
type fixture struct {
	d       *Decision
	cl      *fakeCluster
	rel     *fakeReleases
	confirm *fakeConfirm
	probe   *fakeProbe
	log     *bytes.Buffer
	tr      *trace
	// opened and probes count how often each client was built.
	opened int
	probes int
}

func newFixture() *fixture {
	f := &fixture{
		tr:      &trace{},
		log:     &bytes.Buffer{},
		cl:      &fakeCluster{lua: true, objects: map[string]map[string]any{}},
		rel:     &fakeReleases{},
		confirm: &fakeConfirm{answer: true},
		probe:   &fakeProbe{reachCode: 404},
	}
	f.cl.tr = f.tr
	f.rel.tr = f.tr
	f.confirm.tr = f.tr
	f.probe.tr = f.tr
	f.d = &Decision{
		GatewayClass: "eg",
		Pins:         pins,
		Open: func() (Cluster, error) {
			f.opened++
			return f.cl, nil
		},
		Releases: f.rel,
		Probe: func() (GatewayProbe, error) {
			f.probes++
			return f.probe, nil
		},
		Confirm: f.confirm,
		// One buffer for screen and log, with the detail lines in their place.
		Say: &say.Plain{W: f.log, Log: f.log},
	}
	return f
}

func components(actions map[bootstrap.PlatformComponent]string) []bootstrap.ComponentResult {
	order := []bootstrap.PlatformComponent{
		bootstrap.ComponentGatewayAPI,
		bootstrap.ComponentLoadBalancer,
		bootstrap.ComponentGateway,
		bootstrap.ComponentCertManager,
	}
	out := make([]bootstrap.ComponentResult, 0, len(order))
	for _, c := range order {
		out = append(out, bootstrap.ComponentResult{Component: c, Action: actions[c], Mode: bootstrap.ModeAuto})
	}
	return out
}

var allInstall = []bootstrap.ComponentResult{
	{Component: bootstrap.ComponentGatewayAPI, Action: "install", Mode: bootstrap.ModeAuto},
	{Component: bootstrap.ComponentLoadBalancer, Action: "install", Mode: bootstrap.ModeAuto},
	{Component: bootstrap.ComponentGateway, Action: "install", Mode: bootstrap.ModeAuto},
	{Component: bootstrap.ComponentCertManager, Action: "install", Mode: bootstrap.ModeAuto},
}

// notProbed is what read-only probes produce on an empty cluster: Envoy and its Gateway
// are installs, the LoadBalancer the deferred question.
func notProbed(mode bootstrap.PlatformMode) []bootstrap.ComponentResult {
	action := "probe"
	if mode == bootstrap.ModeExternal {
		action = "verify"
	}
	return []bootstrap.ComponentResult{
		{Component: bootstrap.ComponentGatewayAPI, Action: "install", Outcome: bootstrap.OutcomeAbsent, Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentLoadBalancer, Action: action, Outcome: bootstrap.OutcomeNotProbed, Mode: mode},
		{Component: bootstrap.ComponentGateway, Action: "install", Outcome: bootstrap.OutcomeAbsent, Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentCertManager, Action: "use", Outcome: bootstrap.OutcomePresent, Mode: bootstrap.ModeAuto},
	}
}

// The plan's versions are the release's pins, not this package's constants; the
// fixture's are not HEAD's, so a value read elsewhere shows up.
func TestBuildPlanInstallsTheChartVersionsFromTheRelease(t *testing.T) {
	fixture := release.Versions{
		Authelia:     "docker.io/example/authelia:1.0.0@sha256:" + strings.Repeat("d", 64),
		K0s:          "v9.8.0+k0s.1",
		EnvoyGateway: "8.8.8",
		MetalLB:      "8.8.8",
		CertManager:  "v8.8.8",
	}
	plan, err := BuildPlan(fixture, allInstall, "eg", "")
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		EnvoyGatewayRelease: "8.8.8",
		CertManagerRelease:  "v8.8.8",
		MetalLBRelease:      "8.8.8",
	}
	seen := map[string]bool{}
	for _, s := range plan.Steps {
		if s.Kind != StepRelease {
			continue
		}
		wantVersion, ok := want[s.Release.Name]
		if !ok {
			t.Errorf("unexpected release %s in the plan", s.Release.Name)
			continue
		}
		seen[s.Release.Name] = true
		if s.Release.Version != wantVersion {
			t.Errorf("%s: version = %q, want the release's pin %q", s.Release.Name, s.Release.Version, wantVersion)
		}
	}
	for name := range want {
		if !seen[name] {
			t.Errorf("%s: not in the plan at all", name)
		}
	}

	// The chart's own pins build the plan the e2e asserts.
	shipped, err := BuildPlan(pins, allInstall, "eg", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range shipped.Steps {
		if s.Kind != StepRelease {
			continue
		}
		if got, want := s.Release.Version, map[string]string{
			EnvoyGatewayRelease: pins.EnvoyGateway,
			CertManagerRelease:  pins.CertManager,
			MetalLBRelease:      pins.MetalLB,
		}[s.Release.Name]; got != want || want == "" {
			t.Errorf("%s: version = %q, want the chart's pin %q", s.Release.Name, got, want)
		}
	}
}

// Only an install becomes a release; a used component is never installed or rewritten,
// but box's Gateway is on every path and the policy closes the plan.
func TestBuildPlanInstallsOnlyInstallActions(t *testing.T) {
	plan, err := BuildPlan(pins, components(map[bootstrap.PlatformComponent]string{
		bootstrap.ComponentGatewayAPI:   "use",
		bootstrap.ComponentLoadBalancer: "use",
		bootstrap.ComponentGateway:      "use",
		bootstrap.ComponentCertManager:  "verify",
	}), "nginx", "")
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Steps) != 4 || plan.Steps[0].Kind != StepManifests || plan.Steps[3].Kind != StepManifests {
		t.Fatalf("using every capability must leave the Gateway, the issuers, its HTTP check, and the policy, got %+v", plan.Steps)
	}
	if plan.Steps[1].Kind != StepIssuers || plan.Steps[2].Kind != StepReachable {
		t.Fatalf("the issuers and the Gateway's HTTP check are not among the steps: %+v", plan.Steps)
	}
	if !strings.Contains(plan.Steps[0].What, "GatewayClass nginx") {
		t.Fatalf("the Gateway was not planned on the chosen class: %q", plan.Steps[0].What)
	}
	// A foreign class is never rewritten: no GatewayClass document when box does not
	// install the implementation.
	for _, doc := range plan.Steps[0].Documents {
		if kind, _, _ := objectMeta(doc); kind == "GatewayClass" {
			t.Fatal("box planned to write a GatewayClass it does not own")
		}
	}
	if len(plan.NotHandled) != 0 {
		t.Fatalf("nothing installs, so nothing is unhandled: %v", plan.NotHandled)
	}

	plan, err = BuildPlan(pins, allInstall, "eg", "")
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, s := range plan.Steps {
		switch s.Kind {
		case StepRelease:
			got = append(got, "release/"+s.Release.Name)
		case StepPool:
			got = append(got, "pool")
		case StepManifests:
			if strings.Contains(s.What, "GatewayClass") {
				got = append(got, "gateway")
			} else {
				got = append(got, "policy")
			}
		case StepReachable:
			got = append(got, "reachable")
		}
	}
	want := []string{"release/envoy-gateway", "release/cert-manager", "release/metallb", "pool", "gateway", "reachable", "policy"}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Fatalf("plan order = %v, want %v", got, want)
	}
	if len(plan.NotHandled) != 0 {
		t.Fatalf("every install is handled, so nothing is unhandled: %v", plan.NotHandled)
	}
	var certManager *Release
	for _, s := range plan.Steps {
		if s.Kind == StepRelease && s.Release.Name == CertManagerRelease {
			r := s.Release
			certManager = &r
		}
	}
	if certManager == nil || certManager.Version != pins.CertManager {
		t.Fatalf("cert-manager was not planned at its pin: %+v", certManager)
	}
	crds, _ := certManager.Values["crds"].(map[string]any)
	config, _ := certManager.Values["config"].(map[string]any)
	gwapi, _ := config["gatewayAPI"].(map[string]any)
	if crds["enabled"] != true || gwapi["enabled"] != true {
		t.Fatalf("cert-manager values = %v, want its CRDs and Gateway API support on", certManager.Values)
	}
}

// auto applies the Gateway, asks, installs MetalLB only on "no address", then checks
// reachability: the Gateway's own status decides.
func TestBuildPlanMakesMetalLBConditionalWhenUnprobed(t *testing.T) {
	plan, err := BuildPlan(pins, notProbed(bootstrap.ModeAuto), "eg", "")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []StepKind
	var conditional []string
	for _, s := range plan.Steps {
		kinds = append(kinds, s.Kind)
		if s.Unless != "" {
			if s.Unless != UnlessGatewayAddress {
				t.Fatalf("%s step carries an unknown condition %q", s.Kind, s.Unless)
			}
			conditional = append(conditional, string(s.Kind)+"/"+s.Release.Name)
		}
	}
	want := []StepKind{StepRelease, StepManifests, StepIssuers, StepGatewayAddress, StepRelease, StepPool, StepReachable, StepManifests}
	if len(kinds) != len(want) {
		t.Fatalf("plan = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("plan = %v, want %v", kinds, want)
		}
	}
	if plan.Steps[0].Release.Name != EnvoyGatewayRelease || plan.Steps[4].Release.Name != MetalLBRelease {
		t.Fatalf("plan releases = %s, %s", plan.Steps[0].Release.Name, plan.Steps[4].Release.Name)
	}
	if got := strings.Join(conditional, ","); got != "release/metallb,metallb-pool/" {
		t.Fatalf("conditional steps = %q, want MetalLB and its pool only", got)
	}
	if plan.Steps[3].Mode != bootstrap.ModeAuto {
		t.Fatalf("the address question does not run in auto mode: %+v", plan.Steps[3])
	}
	// The policy is never conditional: tenancy is not an address question.
	if plan.Steps[len(plan.Steps)-1].Unless != "" {
		t.Fatal("the admission policy was made conditional")
	}
}

// A re-run writes the Gateway again but still asks the Gateway already there, which
// keeps a second bootstrap from installing MetalLB beside another operator's.
func TestBuildPlanAsksAboutTheGatewayItDidNotWrite(t *testing.T) {
	comps := []bootstrap.ComponentResult{
		{Component: bootstrap.ComponentGatewayAPI, Action: "use", Outcome: bootstrap.OutcomePresent, Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentLoadBalancer, Action: "probe", Outcome: bootstrap.OutcomeNotProbed, Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentGateway, Action: "use", Outcome: bootstrap.OutcomePresent, Mode: bootstrap.ModeAuto},
		{Component: bootstrap.ComponentCertManager, Action: "use", Outcome: bootstrap.OutcomePresent, Mode: bootstrap.ModeAuto},
	}
	plan, err := BuildPlan(pins, comps, "nginx", "")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []StepKind
	for _, s := range plan.Steps {
		kinds = append(kinds, s.Kind)
	}
	want := []StepKind{StepManifests, StepIssuers, StepGatewayAddress, StepRelease, StepPool, StepReachable, StepManifests}
	if len(kinds) != len(want) {
		t.Fatalf("plan = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("plan = %v, want %v", kinds, want)
		}
	}
	if !strings.Contains(plan.Steps[0].What, "GatewayClass nginx") {
		t.Fatalf("the Gateway was not written on the used class: %q", plan.Steps[0].What)
	}
	if plan.Steps[3].Unless != UnlessGatewayAddress || plan.Steps[4].Unless != UnlessGatewayAddress {
		t.Fatal("MetalLB is not conditional on a Gateway box did not write")
	}
}

// managed installs box's own address layer before the Gateway, asking nothing.
func TestBuildPlanManagedInstallsMetalLBWithoutAQuestion(t *testing.T) {
	comps := notProbed(bootstrap.ModeManaged)
	comps[1].Action = "install"
	plan, err := BuildPlan(pins, comps, "eg", "")
	if err != nil {
		t.Fatal(err)
	}
	var kinds []StepKind
	for _, s := range plan.Steps {
		kinds = append(kinds, s.Kind)
		if s.Unless != "" {
			t.Fatalf("managed mode planned a conditional step: %+v", s)
		}
	}
	want := []StepKind{StepRelease, StepRelease, StepPool, StepManifests, StepIssuers, StepReachable, StepManifests}
	if len(kinds) != len(want) {
		t.Fatalf("managed plan = %v, want %v", kinds, want)
	}
	for i := range want {
		if kinds[i] != want[i] {
			t.Fatalf("managed plan = %v, want %v", kinds, want)
		}
	}
	if plan.Steps[1].Release.Name != MetalLBRelease {
		t.Fatalf("managed mode installs %s before the Gateway, want MetalLB", plan.Steps[1].Release.Name)
	}
}

// external writes nothing for the address layer: the question verifies the operator's.
func TestBuildPlanExternalVerifiesWithTheGatewayAddress(t *testing.T) {
	plan, err := BuildPlan(pins, notProbed(bootstrap.ModeExternal), "eg", "")
	if err != nil {
		t.Fatal(err)
	}
	for _, s := range plan.Steps {
		if s.Component == bootstrap.ComponentLoadBalancer && s.Kind != StepGatewayAddress && s.Kind != StepReachable {
			t.Fatalf("external mode planned a write for the address layer: %+v", s)
		}
	}
	question := false
	for _, s := range plan.Steps {
		if s.Kind == StepGatewayAddress {
			question = true
			if s.Mode != bootstrap.ModeExternal {
				t.Fatalf("the question runs in %s mode, want external", s.Mode)
			}
		}
	}
	if !question {
		t.Fatal("external mode planned no verification of the Gateway's address")
	}
}

// A conflict stops box in every mode, before any client exists.
func TestBuildPlanRefusesConflict(t *testing.T) {
	comps := components(map[bootstrap.PlatformComponent]string{
		bootstrap.ComponentGateway: "stop",
	})
	plan, err := BuildPlan(pins, comps, "eg", "")
	if err == nil || !strings.Contains(err.Error(), "platform conflict") {
		t.Fatalf("want a conflict refusal, got %v (%+v)", err, plan)
	}
	f := newFixture()
	if _, err := f.d.Apply(context.Background(), comps); err == nil {
		t.Fatal("Apply accepted a conflict")
	}
	if f.opened != 0 {
		t.Fatal("Apply opened a cluster client for a conflict")
	}
}

// A no writes nothing -- no release, no manifest, no pool -- and asks nothing.
func TestApplyRefusalWritesNothing(t *testing.T) {
	f := newFixture()
	f.confirm.answer = false

	_, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto))
	if !errors.Is(err, ErrCancelled) {
		t.Fatalf("want ErrCancelled, got %v", err)
	}
	if !strings.Contains(f.log.String(), "oh heck, nvm") {
		t.Fatalf("the refusal has no voice: %q", f.log.String())
	}
	if len(f.rel.installed) != 0 || len(f.cl.writes) != 0 || len(f.cl.awaits) != 0 {
		t.Fatalf("a refusal wrote: %d releases, %d applies, %d waits", len(f.rel.installed), len(f.cl.writes), len(f.cl.awaits))
	}
	if f.probe.addressCalls != 0 || f.probes != 0 {
		t.Fatalf("a refusal asked about the Gateway: %d answers, %d probes built", f.probe.addressCalls, f.probes)
	}
	if got := f.tr.String(); got != "confirm" {
		t.Fatalf("a refusal did more than ask: %s", got)
	}
	if f.confirm.asked != 1 {
		t.Fatalf("asked %d times, want once", f.confirm.asked)
	}
	// The plan was still printed before the question: that is the review.
	if !strings.Contains(f.log.String(), "Envoy Gateway "+pins.EnvoyGateway) {
		t.Fatalf("the plan did not name the pinned Envoy Gateway: %q", f.log.String())
	}
	if !strings.Contains(f.log.String(), "? MetalLB "+pins.MetalLB+", unless the Gateway gets an address without it") {
		t.Fatalf("the plan did not say MetalLB is conditional: %q", f.log.String())
	}
	if !strings.Contains(f.log.String(), "plan: ? Gateway s5n-gateway/s5n getting an address") {
		t.Fatalf("the plan did not say it waits for the Gateway's address: %q", f.log.String())
	}
}

// Missing RBAC is refused before the confirm and before any write.
func TestApplyRefusesWithoutAccess(t *testing.T) {
	f := newFixture()
	f.cl.deny = "customresourcedefinitions"

	_, err := f.d.Apply(context.Background(), allInstall)
	if err == nil || !strings.Contains(err.Error(), "custom resource definitions") {
		t.Fatalf("want an RBAC refusal naming the CRDs, got %v", err)
	}
	if f.confirm.asked != 0 {
		t.Fatal("box asked before it knew it could do the work")
	}
	if len(f.rel.installed) != 0 || len(f.cl.writes) != 0 {
		t.Fatalf("an RBAC refusal wrote: %d releases, %d applies", len(f.rel.installed), len(f.cl.writes))
	}
	if f.probe.addressCalls != 0 {
		t.Fatal("an RBAC refusal asked about the Gateway")
	}
}

// Every platform step that showed a live line leaves its ✓ row before the next one
// starts: a run where Envoy Gateway flashed by and collapsed into the MetalLB line
// read as though the install never happened.
func TestEachPlatformStepLeavesItsRowBeforeTheNextStarts(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}
	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	out := f.log.String()
	for _, row := range []string{"✓ Envoy Gateway", "✓ cert-manager", "✓ MetalLB", "✓ admission policies"} {
		if !strings.Contains(out, row) {
			t.Errorf("no %q row:\n%s", row, out)
		}
	}
	// Each component's row is on screen before the next component says what it is
	// doing, so the live line it replaces is never the only thing that happened.
	for _, pair := range [][2]string{
		{"✓ Envoy Gateway ", "installing cert-manager"},
		{"✓ cert-manager ", "installing MetalLB"},
		{"✓ MetalLB ", "applying GatewayClass eg and Gateway"},
	} {
		row, next := strings.Index(out, pair[0]), strings.Index(out, pair[1])
		if row < 0 || next < 0 {
			t.Fatalf("%q or %q is missing:\n%s", pair[0], pair[1], out)
		}
		if row > next {
			t.Errorf("%q comes after %q:\n%s", pair[0], pair[1], out)
		}
	}
	// The Gateway's address is still a fact on its own row, at the end.
	if !strings.Contains(out, "✓ Gateway address  192.0.2.10 · ") {
		t.Errorf("the Gateway's row does not carry the address it answers on:\n%s", out)
	}
}

// The whole install in order, readiness after each component: the managed shape.
func TestApplyInstallsInOrder(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}

	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.rel.installed) != 3 ||
		f.rel.installed[0].Name != EnvoyGatewayRelease || f.rel.installed[0].Version != pins.EnvoyGateway ||
		f.rel.installed[1].Name != CertManagerRelease || f.rel.installed[1].Version != pins.CertManager ||
		f.rel.installed[2].Name != MetalLBRelease || f.rel.installed[2].Version != pins.MetalLB {
		t.Fatalf("releases = %+v", f.rel.installed)
	}
	if len(f.cl.writes) != 5 {
		t.Fatalf("applies = %d, want pool, gateway, the root's wave, the CA issuer, policy", len(f.cl.writes))
	}
	if kind, ns, name := objectMeta(f.cl.writes[0][0]); kind != "IPAddressPool" || ns != MetalLBNamespace || name != MetalLBPoolName {
		t.Fatalf("first apply is %s %s/%s, want the MetalLB pool", kind, ns, name)
	}
	if pool := f.cl.writes[0][0]; !strings.Contains(pool["spec"].(map[string]any)["addresses"].([]any)[0].(string), "192.0.2.10/32") {
		t.Fatalf("pool addresses = %v", pool["spec"])
	}
	if kind, ns, name := objectMeta(f.cl.writes[1][0]); kind != "Namespace" || name != GatewayNamespace {
		t.Fatalf("second apply is %s %s/%s, want the Gateway's namespace", kind, ns, name)
	}
	if kind, _, name := objectMeta(f.cl.writes[1][1]); kind != "GatewayClass" || name != "eg" {
		t.Fatalf("second apply's second doc is %s %s, want the GatewayClass", kind, name)
	}
	if kind, ns, name := objectMeta(f.cl.writes[1][2]); kind != "Gateway" || ns != GatewayNamespace || name != GatewayName {
		t.Fatalf("second apply's third doc is %s %s/%s", kind, ns, name)
	}
	if kind, _, name := objectMeta(f.cl.writes[2][0]); kind != "ClusterIssuer" || name != LetsEncryptIssuer {
		t.Fatalf("third apply starts with %s %s, want the cert-manager issuers", kind, name)
	}
	// The root rides the wave with the issuers that make it possible; the CA issuer
	// that signs with it is the wave after.
	if kind, ns, name := objectMeta(f.cl.writes[2][2]); kind != "Certificate" || ns != CertManagerNamespace || name != RootCertificateName {
		t.Fatalf("the root Certificate is %s %s/%s in the first issuer wave", kind, ns, name)
	}
	if kind, _, name := objectMeta(f.cl.writes[3][0]); kind != "ClusterIssuer" || name != SelfSignedIssuer {
		t.Fatalf("fourth apply starts with %s %s, want the CA issuer after the root", kind, name)
	}
	if kind, _, _ := objectMeta(f.cl.writes[4][0]); kind != "Namespace" {
		t.Fatalf("fifth apply starts with %s, want the policy's namespace", kind)
	}

	var waits []string
	for _, w := range f.cl.awaits {
		waits = append(waits, w.String())
	}
	want := []string{
		"Deployment envoy-gateway-system/envoy-gateway",
		"Deployment cert-manager/cert-manager",
		"Deployment cert-manager/cert-manager-webhook",
		"Deployment cert-manager/cert-manager-cainjector",
		"Deployment metallb-system/metallb-controller",
		"DaemonSet metallb-system/metallb-speaker",
		"DNS kube-system/kube-dns",
	}
	if strings.Join(waits, ",") != strings.Join(want, ",") {
		t.Fatalf("waits = %v, want %v", waits, want)
	}
	// No question in managed mode, but reachability still runs: an address nobody can
	// reach is not an install.
	if f.probe.addressCalls != 1 || f.probe.reachCalls != 1 {
		t.Fatalf("address calls = %d, reach calls = %d, want the reachability check only", f.probe.addressCalls, f.probe.reachCalls)
	}
	if len(res.Installed) == 0 || !strings.Contains(f.log.String(), "✓ Envoy Gateway") {
		t.Fatalf("result/log do not report the install: %+v %q", res, f.log.String())
	}
}

// When the Gateway gets an address on its own, MetalLB and its pool are skipped.
func TestApplySkipsMetalLBWhenTheGatewayGetsAnAddress(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "10.0.0.50"}}

	_, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto))
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range f.rel.installed {
		if r.Name == MetalLBRelease {
			t.Fatal("MetalLB was installed although the Gateway got an address")
		}
	}
	for _, docs := range f.cl.writes {
		if kind, _, _ := objectMeta(docs[0]); kind == "IPAddressPool" {
			t.Fatal("the MetalLB pool was applied although the Gateway got an address")
		}
	}
	if f.probe.addressCalls != 2 {
		t.Fatalf("address calls = %d, want the question and the reachability check", f.probe.addressCalls)
	}
	if f.probe.reached != "10.0.0.50" {
		t.Fatalf("the reachability check used %q, want the Gateway's address", f.probe.reached)
	}
	if f.probe.addressWaits[0] != AddressTimeout {
		t.Fatalf("the question waited %s, want %s", f.probe.addressWaits[0], AddressTimeout)
	}
	if AddressTimeout != 15*time.Second {
		t.Fatalf("the address question is %s, want the 15s docs/box.md specifies", AddressTimeout)
	}
	if ProbeTimeout != 60*time.Second {
		t.Fatalf("the Programmed wait is %s, want the 60s docs/box.md specifies", ProbeTimeout)
	}
	if ReachTimeout != 30*time.Second {
		t.Fatalf("the reachability retry is %s, want 30s", ReachTimeout)
	}
	// Ordering: the Gateway is applied, then asked, then the check.
	got := f.tr.String()
	want := []string{
		"confirm",
		"install:" + EnvoyGatewayRelease,
		"await:Deployment envoy-gateway-system/envoy-gateway",
		"await:DNS kube-system/kube-dns",
		"apply:Namespace",
		"apply:ClusterIssuer",
		"certificate-ready",
		"apply:ClusterIssuer",
		"address",
		"address",
		"reach",
		"apply:Namespace",
	}
	if strings.Join(want, ",") != got {
		t.Fatalf("trace = %s, want %s", got, strings.Join(want, ","))
	}
	if !strings.Contains(f.log.String(), "the Gateway already has an address: 10.0.0.50") {
		t.Fatalf("box did not say what answered: %q", f.log.String())
	}
	if !strings.Contains(f.log.String(), "the Gateway answers on 10.0.0.50:80 (HTTP 404)") {
		t.Fatalf("box did not print the reachability result: %q", f.log.String())
	}
}

// The proxy gets its readiness listener over xDS and resolves the controller by
// name: the Gateway is applied only once cluster DNS has an answer.
func TestApplyWaitsForClusterDNSBeforeApplyingTheGateway(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "10.0.0.50"}}

	if _, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto)); err != nil {
		t.Fatal(err)
	}
	got := f.tr.String()
	dns := strings.Index(got, "await:DNS kube-system/kube-dns")
	gw := strings.Index(got, "apply:Namespace")
	if dns < 0 || gw < 0 || dns > gw {
		t.Fatalf("trace = %s, want the cluster DNS wait before the Gateway is applied", got)
	}
}

// AddressNotAssigned installs MetalLB and the pool, waits again, then checks.
func TestApplyInstallsMetalLBOnAddressNotAssigned(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{
		{Reason: gatewayAddressNotAssigned},
		{Address: "192.0.2.10"},
	}

	if _, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto)); err != nil {
		t.Fatal(err)
	}
	if len(f.rel.installed) != 2 || f.rel.installed[1].Name != MetalLBRelease {
		t.Fatalf("releases = %+v, want Envoy Gateway then MetalLB", f.rel.installed)
	}
	if len(f.cl.writes) != 5 {
		t.Fatalf("applies = %d, want pool, gateway, the root's wave, the CA issuer, policy", len(f.cl.writes))
	}
	// The Gateway and its issuers come before the question, so the pool is the fourth
	// write.
	if kind, _, name := objectMeta(f.cl.writes[3][0]); kind != "IPAddressPool" || name != MetalLBPoolName {
		t.Fatalf("the pool was not applied after the Gateway: %s %s", kind, name)
	}
	got := f.tr.String()
	want := []string{
		"confirm",
		"install:" + EnvoyGatewayRelease,
		"await:Deployment envoy-gateway-system/envoy-gateway",
		"await:DNS kube-system/kube-dns",
		"apply:Namespace",
		"apply:ClusterIssuer",
		"certificate-ready",
		"apply:ClusterIssuer",
		"address",
		"install:" + MetalLBRelease,
		"await:Deployment metallb-system/metallb-controller",
		"await:DaemonSet metallb-system/metallb-speaker",
		"apply:IPAddressPool",
		"address",
		"reach",
		"apply:Namespace",
	}
	if strings.Join(want, ",") != got {
		t.Fatalf("trace = %s, want %s", got, strings.Join(want, ","))
	}
	if !strings.Contains(f.log.String(), "the Gateway has no address ("+gatewayAddressNotAssigned+") after waiting up to 15s; installing MetalLB") {
		t.Fatalf("box did not say why it installed MetalLB: %q", f.log.String())
	}
	if f.probe.reached != "192.0.2.10" {
		t.Fatalf("the reachability check used %q", f.probe.reached)
	}
}

// An address with a Programmed reason other than AddressNotAssigned stops: box must
// not install MetalLB over a Gateway with an address it cannot call ready.
func TestApplyStopsOnAnAddressThatIsNotProgrammed(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{
		Address: "172.18.255.239",
		Status:  "False",
		Reason:  "NoResources",
		Message: "Envoy replicas unavailable",
	}}

	_, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto))
	if err == nil {
		t.Fatal("box accepted a Gateway with an address it will not call Programmed")
	}
	for _, want := range []string{"has address 172.18.255.239 but is not Programmed", "NoResources", "Envoy replicas unavailable"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
	for _, r := range f.rel.installed {
		if r.Name == MetalLBRelease {
			t.Fatal("MetalLB was installed over an address that already existed")
		}
	}
	if f.probe.reachCalls != 0 {
		t.Fatal("the reachability check ran on a Gateway that had already failed")
	}
}

// A Gateway whose controller says Programmed while its Envoy proxy rollout is still
// incomplete is refused with the proxy's state, not called ready on the condition alone.
func TestApplyStopsWhenProgrammedButProxyRolloutIncomplete(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{
		Address: "172.18.255.239",
		Status:  "True",
		Reason:  "Programmed",
		Message: "Address assigned",
	}}

	_, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto))
	if err == nil {
		t.Fatal("box accepted a Gateway with an incomplete proxy rollout")
	}
	for _, want := range []string{"has address 172.18.255.239 but its Envoy proxy rollout is not complete", "Programmed: Address assigned"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
	if len(f.rel.installed) != 1 || f.rel.installed[0].Name != EnvoyGatewayRelease {
		t.Fatalf("releases = %+v, want only Envoy Gateway", f.rel.installed)
	}
}

// The short deadline only decides "no address": a Gateway with an address still
// rolling out gets the rest of the wait and is used as it is.
func TestApplyWaitsOutASettlingGatewayPastTheShortDeadline(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{
		{Address: "192.0.2.10", Status: "False", Reason: "NoResources"},
		{Address: "192.0.2.10"},
	}

	if _, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto)); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.rel.installed {
		if r.Name == MetalLBRelease {
			t.Fatal("MetalLB was installed over a Gateway that was still settling")
		}
	}
	if len(f.probe.addressWaits) < 2 || f.probe.addressWaits[0] != AddressTimeout || f.probe.addressWaits[1] != ProbeTimeout-AddressTimeout {
		t.Fatalf("address waits = %v, want %s then the rest of %s", f.probe.addressWaits, AddressTimeout, ProbeTimeout)
	}
	if !strings.Contains(f.log.String(), "the Gateway is still settling (NoResources); waiting up to another 45s") {
		t.Fatalf("box did not say why it kept waiting: %q", f.log.String())
	}
}

// In external mode the operator's LoadBalancer gets the whole wait: a short deadline
// would only refuse a slow one.
func TestApplyExternalGetsTheWholeWait(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "203.0.113.9"}}

	if _, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeExternal)); err != nil {
		t.Fatal(err)
	}
	if f.probe.addressWaits[0] != ProbeTimeout {
		t.Fatalf("external mode waited %s, want %s", f.probe.addressWaits[0], ProbeTimeout)
	}
}

// A Gateway failing for a reason MetalLB cannot answer stops too.
func TestApplyStopsOnAnotherReasonWithNoAddress(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Status: "False", Reason: "AddressNotUsable", Message: "One or more Gateway addresses cannot be used"}}

	_, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto))
	if err == nil || !strings.Contains(err.Error(), "AddressNotUsable") {
		t.Fatalf("want the Gateway's own reason, got %v", err)
	}
	for _, r := range f.rel.installed {
		if r.Name == MetalLBRelease {
			t.Fatal("MetalLB was installed over a Gateway failing for another reason")
		}
	}
}

// The last check is the one that matters: an address in the API server that
// nothing answers on is not a working platform.
func TestApplyFailsWhenNothingAnswersOnTheAddress(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "10.0.0.50"}}
	f.probe.reachErr = errors.New("dial tcp 10.0.0.50:80: connect: connection refused")

	_, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto))
	if err == nil {
		t.Fatal("box accepted an address nothing answers on")
	}
	for _, want := range []string{
		"the Gateway has address 10.0.0.50, but nothing answers on 10.0.0.50:80 from this host",
		"connection refused",
	} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
	if strings.Contains(f.log.String(), "answers on 10.0.0.50:80 (HTTP") {
		t.Fatalf("box reported a pass it did not get: %q", f.log.String())
	}
}

// external mode: no MetalLB ever. A Gateway with no address stops bootstrap
// with a reason of box's own.
func TestApplyExternalWithoutAnAddressStops(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Reason: gatewayAddressNotAssigned}}

	_, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeExternal))
	if err == nil {
		t.Fatal("external mode installed a platform with no address behind it")
	}
	for _, want := range []string{"external", "got no address within 1m0s", "platform.loadbalancer.mode=auto"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
	// The Gateway itself has to be applied before anything can be asked about
	// it; nothing the address layer would write is.
	for _, r := range f.rel.installed {
		if r.Name == MetalLBRelease {
			t.Fatal("external mode installed MetalLB")
		}
	}
	for _, docs := range f.cl.writes {
		if kind, _, _ := objectMeta(docs[0]); kind == "IPAddressPool" || kind == "L2Advertisement" {
			t.Fatal("external mode applied MetalLB's pool")
		}
	}
	if f.probe.reachCalls != 0 {
		t.Fatal("the reachability check ran with no address")
	}
}

// external mode with an address: the rest proceeds, and box says the address
// layer is the operator's.
func TestApplyExternalWithAnAddressInstallsTheRest(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "203.0.113.9"}}

	if _, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeExternal)); err != nil {
		t.Fatal(err)
	}
	if len(f.rel.installed) != 1 || f.rel.installed[0].Name != EnvoyGatewayRelease {
		t.Fatalf("releases = %+v, want only Envoy Gateway", f.rel.installed)
	}
	if !strings.Contains(f.log.String(), "the Gateway has an address from the external LoadBalancer: 203.0.113.9") {
		t.Fatalf("box did not report the external address: %q", f.log.String())
	}
	if f.probe.reached != "203.0.113.9" {
		t.Fatalf("the reachability check used %q", f.probe.reached)
	}
}

// box's own MetalLB is not a question: a second bootstrap verifies it as
// before and never asks whether the Gateway could have done without it.
func TestApplyVerifiesBoxMetalLBWithoutAsking(t *testing.T) {
	f := newFixture()
	f.rel.versions = map[string]string{"metallb-system/metallb": pins.MetalLB}
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}

	if _, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto)); err != nil {
		t.Fatal(err)
	}
	for _, r := range f.rel.installed {
		if r.Name == MetalLBRelease {
			t.Fatalf("Helm was called for MetalLB already at its pinned version: %+v", f.rel.installed)
		}
	}
	if !strings.Contains(f.log.String(), "· MetalLB "+pins.MetalLB+"\n") {
		t.Fatalf("the plan did not verify MetalLB: %q", f.log.String())
	}
	if strings.Contains(f.log.String(), "? MetalLB") {
		t.Fatalf("a release already deployed was printed as a question: %q", f.log.String())
	}
	if strings.Contains(f.log.String(), "getting an address") {
		t.Fatalf("box asked whether the Gateway needed MetalLB it already owns: %q", f.log.String())
	}
	// One read, from the reachability check; no question.
	if f.probe.addressCalls != 1 || f.probe.reachCalls != 1 {
		t.Fatalf("address calls = %d, reach calls = %d", f.probe.addressCalls, f.probe.reachCalls)
	}
	if !strings.Contains(f.log.String(), "applied IPAddressPool "+MetalLBPoolName) {
		t.Fatalf("the pool was not applied: %q", f.log.String())
	}
}

// The controller box installs carries the Lua extension on: the login's filter
// needs it, and a controller without it fails every /auth request with a 500.
func TestEnvoyGatewayInstallsWithLuaEnabled(t *testing.T) {
	plan, err := BuildPlan(pins, allInstall, "eg", "")
	if err != nil {
		t.Fatal(err)
	}
	var spec Release
	for _, s := range plan.Steps {
		if s.Kind == StepRelease && s.Release.Name == EnvoyGatewayRelease {
			spec = s.Release
		}
	}
	if spec.Name == "" {
		t.Fatal("the plan installs no Envoy Gateway")
	}
	config, _ := spec.Values["config"].(map[string]any)
	gateway, _ := config["envoyGateway"].(map[string]any)
	apis, _ := gateway["extensionApis"].(map[string]any)
	if on, _ := apis["enableLua"].(bool); !on {
		t.Fatalf("Envoy Gateway values = %v, want extensionApis.enableLua true", spec.Values)
	}
	// The chart puts no checksum of its configuration on the controller's pod, so a
	// flag change alone leaves the running controller on the old file until the
	// kubelet syncs the mount. The annotation changes the pod template, Helm rolls the
	// controller and waits for it, and the filter is written only after.
	deployment, _ := spec.Values["deployment"].(map[string]any)
	pod, _ := deployment["pod"].(map[string]any)
	annotations, _ := pod["annotations"].(map[string]any)
	if annotations[LuaAnnotation] != "on" {
		t.Fatalf("Envoy Gateway values = %v, want the controller's pod annotated %s: on", spec.Values, LuaAnnotation)
	}
}

// A release at its pin can still lack a value box writes today: a box installed
// before the Lua flag existed gets the Helm call that adds it, once.
func TestApplyRefreshesAPinnedEnvoyGatewayWithoutLua(t *testing.T) {
	f := newFixture()
	f.cl.lua = false
	f.rel.versions = map[string]string{
		"envoy-gateway-system/envoy-gateway": pins.EnvoyGateway,
		"cert-manager/cert-manager":          pins.CertManager,
		"metallb-system/metallb":             pins.MetalLB,
	}
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}

	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	var envoy *Release
	for i := range f.rel.installed {
		if f.rel.installed[i].Name == EnvoyGatewayRelease {
			envoy = &f.rel.installed[i]
		}
	}
	if envoy == nil {
		t.Fatalf("Helm was not called for a pinned Envoy Gateway whose configuration has Lua off: %+v", f.rel.installed)
	}
	config, _ := envoy.Values["config"].(map[string]any)
	gateway, _ := config["envoyGateway"].(map[string]any)
	apis, _ := gateway["extensionApis"].(map[string]any)
	if on, _ := apis["enableLua"].(bool); !on {
		t.Fatalf("the refresh values = %v, want extensionApis.enableLua true", envoy.Values)
	}
}

// The controller's configuration is a YAML document in a ConfigMap; only its
// extensionApis.enableLua says the Lua extension is on, and a document box cannot
// read says no.
func TestLuaEnabledReadsTheExtensionApis(t *testing.T) {
	cases := map[string]bool{
		"apiVersion: gateway.envoyproxy.io/v1alpha1\nkind: EnvoyGateway\nextensionApis:\n  enableLua: true\n":  true,
		"apiVersion: gateway.envoyproxy.io/v1alpha1\nkind: EnvoyGateway\nextensionApis:\n  enableLua: false\n": false,
		"apiVersion: gateway.envoyproxy.io/v1alpha1\nkind: EnvoyGateway\n":                                     false,
		"not: [valid\n": false,
		"":              false,
	}
	for configuration, want := range cases {
		if got := LuaEnabled(configuration); got != want {
			t.Errorf("LuaEnabled(%q) = %v, want %v", configuration, got, want)
		}
	}
}

// A release already at the pinned version is verified, not sent to Helm: a
// second bootstrap must do no writes, and piling up Helm revisions is a write.
func TestApplyVerifiesPinnedReleases(t *testing.T) {
	f := newFixture()
	f.rel.versions = map[string]string{
		"envoy-gateway-system/envoy-gateway": pins.EnvoyGateway,
		"cert-manager/cert-manager":          pins.CertManager,
		"metallb-system/metallb":             pins.MetalLB,
	}
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}

	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	if len(f.rel.installed) != 0 {
		t.Fatalf("Helm was called for releases already at their pinned version: %+v", f.rel.installed)
	}
	if !strings.Contains(f.log.String(), "already at "+pins.EnvoyGateway) {
		t.Fatalf("the plan did not say the release is already there: %q", f.log.String())
	}
	// Readiness is still checked: a no-op run is verification, not silence.
	if len(f.cl.awaits) != 7 {
		t.Fatalf("waits = %v, want every readiness check", f.cl.awaits)
	}
}

// A release at another version is an upgrade — including MetalLB's, which is
// never skipped in favour of an address box's own older copy provides.
func TestApplyUpgradesAnotherVersion(t *testing.T) {
	f := newFixture()
	f.rel.versions = map[string]string{
		"envoy-gateway-system/envoy-gateway": "1.9.2",
		"metallb-system/metallb":             "0.15.0",
	}
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}

	if _, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto)); err != nil {
		t.Fatal(err)
	}
	var upgraded []string
	for _, r := range f.rel.installed {
		upgraded = append(upgraded, r.Name)
	}
	if strings.Join(upgraded, ",") != EnvoyGatewayRelease+","+MetalLBRelease {
		t.Fatalf("upgrades = %v, want Envoy Gateway and MetalLB", upgraded)
	}
	if !strings.Contains(f.log.String(), "~ MetalLB 0.15.0 → "+pins.MetalLB) {
		t.Fatalf("the plan did not mark the MetalLB upgrade: %q", f.log.String())
	}
}

// MetalLB's webhook answers a moment after its pods are Ready. The pool apply
// is retried until it accepts, and the error is box's own.
func TestApplyRetriesThePool(t *testing.T) {
	f := newFixture()
	f.cl.applyErrs = []error{errors.New("no endpoints available for service \"metallb-webhook-service\""), nil}
	f.rel.versions = map[string]string{"metallb-system/metallb": pins.MetalLB}
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}
	f.d.PoolTimeout = time.Second
	f.d.Poll = time.Millisecond

	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	if len(f.cl.writes) != 5 {
		t.Fatalf("applies = %d, want the pool retried, then the gateway, the root's wave, the CA issuer and policy", len(f.cl.writes))
	}
	if !strings.Contains(f.log.String(), "applied IPAddressPool s5n-pool (192.0.2.10/32)") {
		t.Fatalf("the pool was not reported: %q", f.log.String())
	}
}

func TestApplyInstallsCertManager(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}

	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.NotHandled) != 0 {
		t.Fatalf("cert-manager was left unhandled: %+v", res.NotHandled)
	}
	if want := "installing cert-manager " + pins.CertManager + " (Helm, cert-manager)"; !strings.Contains(f.log.String(), want) {
		t.Fatalf("cert-manager was not printed: %q", f.log.String())
	}
}

// TestTheGatewayPinsPathNormalisation: the login's bypass regexes and an app's
// own routes must read the same path, so the policy that travels with the Gateway
// refuses escaped slashes and keeps merging adjacent ones. Envoy normalises dot
// segments on the way in whatever this says; the other two are the fields that can
// otherwise be a default, and a default is not a pin.
func TestTheGatewayPinsPathNormalisation(t *testing.T) {
	docs, err := gatewayObjects("eg", true)
	if err != nil {
		t.Fatal(err)
	}
	var policy map[string]any
	for _, doc := range docs {
		if kind, _, _ := objectMeta(doc); kind == "ClientTrafficPolicy" {
			policy = doc
		}
	}
	if policy == nil {
		t.Fatal("the Gateway manifest carries no ClientTrafficPolicy: the path the login judges is Envoy Gateway's default, not a pin")
	}
	if kind, ns, name := objectMeta(policy); ns != GatewayNamespace || name != "s5n-paths" {
		t.Fatalf("policy = %s %s/%s, want %s/s5n-paths", kind, ns, name, GatewayNamespace)
	}
	spec, _ := policy["spec"].(map[string]any)
	ref, _ := spec["targetRef"].(map[string]any)
	if ref == nil || ref["group"] != "gateway.networking.k8s.io" || ref["kind"] != "Gateway" || ref["name"] != GatewayName {
		t.Fatalf("targetRef = %v, want Gateway %s", ref, GatewayName)
	}
	path, _ := spec["path"].(map[string]any)
	if path == nil {
		t.Fatal("the policy sets no path: every field is still the implementation's default")
	}
	if got := path["escapedSlashesAction"]; got != "RejectRequest" {
		t.Errorf("escapedSlashesAction = %v, want RejectRequest", got)
	}
	if got, ok := path["disableMergeSlashes"].(bool); !ok || got {
		t.Errorf("disableMergeSlashes = %v (set %v), want false pinned: adjacent slashes merge", got, ok)
	}
}

// The embedded manifests are what the e2e applies with kubectl.
func TestEmbeddedManifests(t *testing.T) {
	docs, err := ParseManifests(gatewayManifest)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 4 {
		t.Fatalf("gateway manifest has %d documents, want namespace + GatewayClass + Gateway + ClientTrafficPolicy", len(docs))
	}
	if kind, _, name := objectMeta(docs[0]); kind != "Namespace" || name != GatewayNamespace {
		t.Fatalf("first document = %s %s", kind, name)
	}
	if kind, _, name := objectMeta(docs[1]); kind != "GatewayClass" || name != "eg" {
		t.Fatalf("second document = %s %s", kind, name)
	}
	if kind, ns, name := objectMeta(docs[2]); kind != "Gateway" || ns != GatewayNamespace || name != GatewayName {
		t.Fatalf("third document = %s %s/%s", kind, ns, name)
	}
	if kind, ns, name := objectMeta(docs[3]); kind != "ClientTrafficPolicy" || ns != GatewayNamespace || name != "s5n-paths" {
		t.Fatalf("fourth document = %s %s/%s", kind, ns, name)
	}

	docs, err = ParseManifests(admissionPolicy)
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) < 3 {
		t.Fatalf("policy manifest has %d documents", len(docs))
	}
	if kind, _, name := objectMeta(docs[0]); kind != "Namespace" || name != "s5n-system" {
		t.Fatalf("policy manifest starts with %s %s", kind, name)
	}
	policies := 0
	for _, d := range docs {
		if kind, _, _ := objectMeta(d); kind == "ValidatingAdmissionPolicy" {
			policies++
		}
	}
	// Five: the image rule, the granted Service, the granted ids (what keeps a
	// pod from running as another user's), the login (what keeps a namespace
	// from removing or overriding the SecurityPolicy root put on the Gateway)
	// and the /auth path rule (what keeps a route under the sign-in path from
	// being served without one).
	if policies != 5 {
		t.Fatalf("policy manifest has %d policies, want 5", policies)
	}
}

// A same-named release box did not install is the operator's. When the
// Gateway's own address means MetalLB is not needed, box leaves it alone and
// does not even call Helm about it.
func TestApplyLeavesAForeignMetalLBAlone(t *testing.T) {
	f := newFixture()
	f.rel.versions = map[string]string{"metallb-system/metallb": "0.15.0"}
	f.rel.unowned = map[string]bool{"metallb-system/metallb": true}
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}

	res, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto))
	if err != nil {
		t.Fatal(err)
	}
	for _, v := range res.Verified {
		if v == MetalLBRelease {
			t.Fatalf("box verified a release it does not own: %v", res.Verified)
		}
	}
	if strings.Contains(f.log.String(), "already at 0.15.0") {
		t.Fatalf("box treated an operator's release as its own: %q", f.log.String())
	}
	for _, r := range f.rel.installed {
		if r.Name == MetalLBRelease {
			t.Fatalf("box called Helm for a release it does not own: %+v", f.rel.installed)
		}
	}
}

// If MetalLB is actually needed and the name is taken by a release box did not
// install, box stops rather than upgrading it into box's version.
func TestApplyRefusesToUpgradeAForeignMetalLB(t *testing.T) {
	f := newFixture()
	f.rel.versions = map[string]string{"metallb-system/metallb": "0.15.0"}
	f.rel.unowned = map[string]bool{"metallb-system/metallb": true}
	f.probe.answers = []GatewayAnswer{
		{Reason: gatewayAddressNotAssigned},
		{Reason: gatewayAddressNotAssigned},
	}

	_, err := f.d.Apply(context.Background(), notProbed(bootstrap.ModeAuto))
	if err == nil {
		t.Fatal("box accepted a platform that needs MetalLB but cannot install it")
	}
	for _, want := range []string{"metallb", "did not install it", "will not upgrade"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
	for _, r := range f.rel.installed {
		if r.Name == MetalLBRelease {
			t.Fatalf("box upgraded an operator's release: %+v", f.rel.installed)
		}
	}
}

// An unconditional release step -- Envoy Gateway when box has to install the
// implementation -- is refused before the confirm and before any write.
func TestApplyRefusesAForeignEnvoyBeforeTheConfirm(t *testing.T) {
	f := newFixture()
	f.rel.versions = map[string]string{"envoy-gateway-system/envoy-gateway": "1.8.0"}
	f.rel.unowned = map[string]bool{"envoy-gateway-system/envoy-gateway": true}

	_, err := f.d.Apply(context.Background(), allInstall)
	if err == nil || !strings.Contains(err.Error(), "did not install it") {
		t.Fatalf("want a refusal naming the operator's release, got %v", err)
	}
	if f.confirm.asked != 0 {
		t.Fatal("box asked to install before refusing another operator's release")
	}
	if len(f.rel.installed) != 0 || len(f.cl.writes) != 0 {
		t.Fatalf("a refusal wrote: %d releases, %d applies", len(f.rel.installed), len(f.cl.writes))
	}
}

// The embedded issuers are root's contract: a production ACME issuer that
// solves HTTP-01 through the s5n Gateway's port-80 listener, a bootstrap issuer
// that signs the box root, the root itself, and the CA issuer every host's
// certificate names. There is no ACME email: Let's Encrypt stopped sending
// expiry mail.
func TestEmbeddedIssuers(t *testing.T) {
	docs, err := issuerObjects("")
	if err != nil {
		t.Fatal(err)
	}
	if len(docs) != 4 {
		t.Fatalf("issuer manifest has %d documents, want two ClusterIssuers, the root Certificate and the CA issuer", len(docs))
	}
	byName := map[string]map[string]any{}
	for _, doc := range docs {
		kind, _, name := objectMeta(doc)
		if kind != "ClusterIssuer" && kind != "Certificate" {
			t.Fatalf("%s %s is neither a ClusterIssuer nor a Certificate", kind, name)
		}
		byName[name] = doc
	}
	le := byName[LetsEncryptIssuer]
	if le == nil {
		t.Fatalf("no %s", LetsEncryptIssuer)
	}
	acme, _ := le["spec"].(map[string]any)["acme"].(map[string]any)
	if acme["server"] != "https://acme-v02.api.letsencrypt.org/directory" {
		t.Fatalf("ACME server = %v, want Let's Encrypt production", acme["server"])
	}
	if _, ok := acme["email"]; ok {
		t.Fatal("the issuer sets an email address")
	}
	solvers, _ := acme["solvers"].([]any)
	if len(solvers) != 1 {
		t.Fatalf("solvers = %v", acme["solvers"])
	}
	solver, _ := solvers[0].(map[string]any)["http01"].(map[string]any)
	gw, _ := solver["gatewayHTTPRoute"].(map[string]any)
	parentRefs, _ := gw["parentRefs"].([]any)
	if len(parentRefs) != 1 {
		t.Fatalf("parentRefs = %v", gw["parentRefs"])
	}
	ref, _ := parentRefs[0].(map[string]any)
	// No sectionName: the solver route must attach to the generic http listener
	// and to every per-host http-<host> listener that admits its namespace. A
	// pinned sectionName would stop matching once a host has its own listener.
	if ref["name"] != GatewayName || ref["namespace"] != GatewayNamespace {
		t.Fatalf("the solver does not attach to the s5n Gateway: %v", ref)
	}
	if _, ok := ref["sectionName"]; ok {
		t.Fatalf("the solver pins a listener section: %v", ref)
	}

	// The bootstrap issuer is the one object still allowed to be self-signed,
	// and it signs only the root.
	bootstrap := byName[BootstrapIssuer]
	if bootstrap == nil {
		t.Fatalf("no %s", BootstrapIssuer)
	}
	if _, ok := bootstrap["spec"].(map[string]any)["selfSigned"]; !ok {
		t.Fatalf("%s is not self-signed: %v", BootstrapIssuer, bootstrap["spec"])
	}

	// The root is a CA Certificate in cert-manager -- the namespace a
	// ClusterIssuer's ca.secretName is read from -- with a long life and a
	// year's renewal margin, ECDSA P-384, and no key anywhere in this file.
	root := byName[RootCertificateName]
	if root == nil {
		t.Fatalf("no %s", RootCertificateName)
	}
	if kind, ns, _ := objectMeta(root); kind != "Certificate" || ns != CertManagerNamespace {
		t.Fatalf("the root is %s in %q, want a Certificate in %s", kind, ns, CertManagerNamespace)
	}
	spec, _ := root["spec"].(map[string]any)
	if spec["isCA"] != true {
		t.Fatalf("the root is not a CA: %v", spec)
	}
	if spec["secretName"] != RootSecretName {
		t.Fatalf("the root's secretName = %v, want %s (the name the CA issuer reads)", spec["secretName"], RootSecretName)
	}
	if spec["duration"] != "87600h" || spec["renewBefore"] != "8760h" {
		t.Fatalf("the root lives %v and renews %v before expiry, want ten years and one", spec["duration"], spec["renewBefore"])
	}
	key, _ := spec["privateKey"].(map[string]any)
	if key["algorithm"] != "ECDSA" || key["size"] != float64(384) {
		t.Fatalf("the root's key = %v, want ECDSA P-384", spec["privateKey"])
	}
	// A rotated root key would orphan every anchor copied into a seedbox
	// namespace the moment the root renews.
	if key["rotationPolicy"] != "Never" {
		t.Fatalf("the root's key rotationPolicy = %v, want Never", key["rotationPolicy"])
	}
	issuerRef, _ := spec["issuerRef"].(map[string]any)
	if issuerRef["name"] != BootstrapIssuer || issuerRef["kind"] != "ClusterIssuer" {
		t.Fatalf("the root is signed by %v, want %s", issuerRef, BootstrapIssuer)
	}

	// And the issuer every host names is the CA over that root: this is the
	// name 0.3.0 wrote on every Certificate, so it cannot be renamed.
	ca := byName[SelfSignedIssuer]
	if ca == nil {
		t.Fatalf("no %s", SelfSignedIssuer)
	}
	caSpec, _ := ca["spec"].(map[string]any)
	if _, ok := caSpec["selfSigned"]; ok {
		t.Fatalf("%s is still a bare self-signed issuer: %v", SelfSignedIssuer, caSpec)
	}
	caSpecs, _ := caSpec["ca"].(map[string]any)
	if caSpecs["secretName"] != RootSecretName {
		t.Fatalf("%s signs with %v, want the box root's Secret %s", SelfSignedIssuer, caSpec["ca"], RootSecretName)
	}
}

// The only ACME server override in the tree: a development run points the
// production issuer at its test server, and that server's own certificate is
// self-signed, so the test issuer skips verifying it. A real run keeps the
// manifest byte for byte.
func TestIssuerOverrideIsForTestServersOnly(t *testing.T) {
	const testServer = "https://pebble.pebble.svc:14000/dir"
	docs, err := issuerObjects(testServer)
	if err != nil {
		t.Fatal(err)
	}
	acme, _ := docs[0]["spec"].(map[string]any)["acme"].(map[string]any)
	if acme["server"] != testServer || acme["skipTLSVerify"] != true {
		t.Fatalf("overridden acme = %v", acme)
	}
	plain, err := issuerObjects("")
	if err != nil {
		t.Fatal(err)
	}
	prod, _ := plain[0]["spec"].(map[string]any)["acme"].(map[string]any)
	if _, ok := prod["skipTLSVerify"]; ok {
		t.Fatal("a production issuer skips ACME endpoint verification")
	}
}

// cert-manager's webhook can refuse the first apply while its certificate is
// still being injected, exactly like MetalLB's; the issuer apply is retried,
// bounded, and the error is box's own.
func TestApplyRetriesTheIssuers(t *testing.T) {
	f := newFixture()
	f.cl.applyErrs = []error{nil, nil, errors.New("failed calling webhook: no endpoints available"), nil}
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}
	f.d.WebhookTimeout = time.Second
	f.d.Poll = time.Millisecond

	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if len(f.cl.writes) != 5 {
		t.Fatalf("applies = %d, want the root's wave retried, the CA issuer, the gateway and pool, and the policy", len(f.cl.writes))
	}
	if !strings.Contains(f.log.String(), "applied ClusterIssuers "+LetsEncryptIssuer) {
		t.Fatalf("the issuers were not reported: %q", f.log.String())
	}
	found := false
	for _, name := range res.Installed {
		if strings.Contains(name, LetsEncryptIssuer) {
			found = true
		}
	}
	if !found {
		t.Fatalf("the issuers are not in the result: %+v", res.Installed)
	}
}

// The root Certificate is issued a moment after the issuer that signs it is
// accepted, and the CA issuer that signs every host's certificate with it is
// applied only once it is Ready: an issuer pointing at a Secret that is not
// there yet would make every host's Certificate wait on the wrong problem.
func TestApplyWaitsForTheRootBeforeTheCAIssuer(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}
	f.cl.certNotReady = 3
	f.cl.certReason = "IssuerNotReady: the referenced issuer is not ready"
	f.d.RootTimeout = time.Second
	f.d.Poll = time.Millisecond

	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	if f.cl.certReads != 4 {
		t.Fatalf("the root was polled %d times, want three not-ready answers and one ready", f.cl.certReads)
	}
	// The corner of the trace that is the design: every poll, then the CA
	// issuer. Nothing applies s5n-selfsigned while the root is still issuing.
	want := "apply:ClusterIssuer" + strings.Repeat(",certificate-ready", 4) + ",apply:ClusterIssuer"
	if !strings.Contains(f.tr.String(), want) {
		t.Fatalf("trace = %s\nwant it to contain %s", f.tr.String(), want)
	}
}

// A root that never issues is a stop that names cert-manager's reason: without
// it, every host's certificate is issued by a CA that is not there, and the
// anchor box would write is not what anything chains to.
func TestApplyStopsWhenTheRootNeverIssues(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}
	f.cl.certNotReady = 1 << 30
	f.cl.certReason = "IssuerNotReady: the referenced issuer is not ready"
	f.d.RootTimeout = 30 * time.Millisecond
	f.d.Poll = time.Millisecond

	_, err := f.d.Apply(context.Background(), allInstall)
	if err == nil {
		t.Fatal("box carried on without the box root")
	}
	for _, want := range []string{RootCertificateName, "IssuerNotReady", "box bootstrap"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %q: %v", want, err)
		}
	}
	// The CA issuer was never applied: an issuer over a missing Secret is the
	// state box is trying to avoid, not to write.
	for _, docs := range f.cl.writes {
		for _, doc := range docs {
			if kind, _, name := objectMeta(doc); kind == "ClusterIssuer" && name == SelfSignedIssuer {
				t.Fatal("the CA issuer was applied while the root was not Ready")
			}
		}
	}
}

// fakeFirewall records the one host change the plan can make.
type fakeFirewall struct {
	cidrs []string
	err   error
	tr    *trace
}

func (f *fakeFirewall) Trust(_ context.Context, cidrs []string) error {
	if f.err != nil {
		return f.err
	}
	f.cidrs = append([]string(nil), cidrs...)
	f.tr.add("trust:" + strings.Join(cidrs, ","))
	return nil
}

// TestApplyTrustsTheHostsFirewallBeforeAnythingIsInstalled: on a host where box
// installed k0s and firewalld is running, the cluster's networks enter
// firewalld's trusted zone first, because every app the platform installs is
// reached through that host.
func TestApplyTrustsTheHostsFirewallBeforeAnythingIsInstalled(t *testing.T) {
	f := newFixture()
	fw := &fakeFirewall{tr: f.tr}
	f.d.Firewall = bootstrap.FirewallState{Active: true, CIDRs: []string{"10.244.0.0/16", "10.96.0.0/12"}}
	f.d.HostFirewall = fw
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}

	res, err := f.d.Apply(context.Background(), allInstall)
	if err != nil {
		t.Fatal(err)
	}
	if got, want := strings.Join(fw.cidrs, ","), "10.244.0.0/16,10.96.0.0/12"; got != want {
		t.Fatalf("box trusted %q, want %q", got, want)
	}
	if f.tr.steps[0] != "confirm" || len(f.tr.steps) < 2 || f.tr.steps[1] != "trust:10.244.0.0/16,10.96.0.0/12" {
		t.Fatalf("the firewall is not the first write after the confirm: %v", f.tr.steps)
	}
	if !strings.Contains(f.log.String(), "plan: + firewalld trusted zone") {
		t.Fatalf("the plan does not carry the host line:\n%s", f.log.String())
	}
	if !strings.Contains(f.log.String(), "firewalld trusts 10.244.0.0/16 and 10.96.0.0/12") {
		t.Fatalf("the run does not say what the host now trusts:\n%s", f.log.String())
	}
	if len(res.Installed) == 0 || res.Installed[0] != "firewalld trusted zone" {
		t.Fatalf("the result does not record the host change: %v", res.Installed)
	}
}

// A refused host change stops before a release is installed: a box whose pods
// cannot reach each other is not one to carry on installing.
func TestApplyStopsWhenTheFirewallRefuses(t *testing.T) {
	f := newFixture()
	f.d.Firewall = bootstrap.FirewallState{Active: true, CIDRs: []string{"10.244.0.0/16"}}
	f.d.HostFirewall = &fakeFirewall{err: errors.New("firewall-cmd: Authorization failed")}

	_, err := f.d.Apply(context.Background(), allInstall)
	if err == nil || !strings.Contains(err.Error(), "Authorization failed") {
		t.Fatalf("want the firewall's refusal, got %v", err)
	}
	if len(f.rel.installed) != 0 || len(f.cl.writes) != 0 {
		t.Fatalf("a refused firewall change still wrote: %d releases, %d applies", len(f.rel.installed), len(f.cl.writes))
	}
}

// A plan whose every step is already there changes nothing, so a re-run asks no
// question and proceeds; one step that moves keeps the question.
func TestAPlanWithNothingToChangeIsNotAsked(t *testing.T) {
	policy := []map[string]any{{
		"apiVersion": "admissionregistration.k8s.io/v1",
		"kind":       "ValidatingAdmissionPolicy",
		"metadata":   map[string]any{"name": "s5n-grant"},
	}}
	cases := []struct {
		name  string
		steps []Step
		asks  int
	}{
		{
			name: "every step is already there",
			steps: []Step{
				{Kind: StepRelease, Release: Release{Name: EnvoyGatewayRelease, Version: pins.EnvoyGateway}, InstalledVersion: pins.EnvoyGateway},
				{Kind: StepManifests, Already: true, What: "admission policies", Documents: policy},
			},
			asks: 0,
		},
		{
			name: "a release to install",
			steps: []Step{
				{Kind: StepManifests, Already: true, What: "admission policies", Documents: policy},
				{Kind: StepRelease, Release: Release{Name: EnvoyGatewayRelease, Version: pins.EnvoyGateway}},
			},
			asks: 1,
		},
		{
			name: "objects that are not there",
			steps: []Step{
				{Kind: StepManifests, What: "admission policies", Documents: policy},
			},
			asks: 1,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			if _, err := f.d.ApplyPlan(context.Background(), Plan{Steps: tc.steps}); err != nil {
				t.Fatalf("ApplyPlan: %v", err)
			}
			if f.confirm.asked != tc.asks {
				t.Fatalf("asked %d questions, want %d:\n%s", f.confirm.asked, tc.asks, f.log)
			}
		})
	}
}

// TestACallerThatShowsThePlanIsNotAsked: a migration asks once for the whole
// run, and shows the platform plan inside that question. This package then both
// stays quiet about the plan and takes no answer of its own -- the contrast is
// the same fixture with CallerShowsPlan off, which is every other caller and
// asks its own question with the plan above it.
func TestACallerThatShowsThePlanIsNotAsked(t *testing.T) {
	for _, tc := range []struct {
		name    string
		caller  bool
		asks    int
		printed bool
	}{
		{name: "the caller shows the plan", caller: true, asks: 0, printed: false},
		{name: "this package shows the plan", caller: false, asks: 1, printed: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture()
			f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}
			f.d.CallerConfirms = tc.caller
			if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
				t.Fatalf("Apply: %v", err)
			}
			if f.confirm.asked != tc.asks {
				t.Errorf("asked %d questions, want %d", f.confirm.asked, tc.asks)
			}
			if got := strings.Contains(f.log.String(), "· admission policies\nplan:"); got != tc.printed {
				t.Errorf("the plan is printed = %t, want %t:\n%s", got, tc.printed, f.log)
			}
		})
	}
}

// TestThePlanIsTheCallers: the items the caller shows are the plan's own, so a
// confirm cannot drift from what this package would have printed.
func TestThePlanIsTheCallers(t *testing.T) {
	plan, err := BuildPlan(pins, allInstall, "eg", "")
	if err != nil {
		t.Fatal(err)
	}
	f := newFixture()
	PrintPlan(f.d.Say, plan)
	printed := strings.Join(strings.Split(f.log.String(), "\n"), "\n")
	items := planItems(plan)
	if len(items) == 0 {
		t.Fatal("the plan has no items")
	}
	for _, it := range items {
		if !strings.Contains(printed, it.Text) {
			t.Errorf("the plan's item %q is not in what the printer wrote:\n%s", it.Text, printed)
		}
	}
}

// MetalLB is installed for its L2 announcement only: box writes an
// IPAddressPool and an L2Advertisement and never a BGP peer. The chart's
// frr-k8s backend (on by default since 0.15) is BGP's, so it is switched off
// rather than installed and waited on for nothing; so is the speakers'
// memberlist, whose one listener here has no peer to coordinate with.
func TestMetalLBIsInstalledWithoutItsBGPBackendOrMemberlist(t *testing.T) {
	var got *Release
	for _, s := range metalLBSteps(pins, "") {
		if s.Kind == StepRelease && s.Release.Name == MetalLBRelease {
			r := s.Release
			got = &r
		}
	}
	if got == nil {
		t.Fatal("no MetalLB release step")
	}
	frr, _ := got.Values["frrk8s"].(map[string]any)
	if enabled, ok := frr["enabled"].(bool); !ok || enabled {
		t.Fatalf("MetalLB values = %v, want frrk8s.enabled false", got.Values)
	}
	speaker, _ := got.Values["speaker"].(map[string]any)
	memberlist, _ := speaker["memberlist"].(map[string]any)
	if enabled, ok := memberlist["enabled"].(bool); !ok || enabled {
		t.Fatalf("MetalLB values = %v, want speaker.memberlist.enabled false", got.Values)
	}
}

// An install, an upgrade and a release already at its pin each say what this run
// does to the component while it runs: a Helm install and its rollout wait are
// minutes of a fresh host's run, and a row that only appears at the end reads as a
// hang.
func TestAComponentSaysWhatThisRunDoesToIt(t *testing.T) {
	cases := []struct {
		name string
		step Step
		want string
	}{
		{"a first install", Step{Kind: StepRelease, Release: Release{Version: "1.21.3"}}, "installing cert-manager"},
		{"a release behind its pin", Step{Kind: StepRelease, Release: Release{Version: "1.21.4"}, InstalledVersion: "1.21.3"}, "upgrading cert-manager"},
		{"a release at its pin", Step{Kind: StepRelease, Release: Release{Version: "1.21.3"}, InstalledVersion: "1.21.3"}, "verifying cert-manager"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			op := componentOp(groupCertManager, c.step)
			if op.Name != "cert-manager" {
				t.Errorf("the row is named %q, want cert-manager", op.Name)
			}
			if op.Label != c.want || op.Plain != c.want || op.StartLine() != c.want {
				t.Errorf("live line = %q, transcript line = %q, want both %q", op.Label, op.Plain, c.want)
			}
		})
	}
}

// A step in no component is its own row, and its live line is the plan's word for
// it, so the screen never says less than the plan did.
func TestALooseStepSaysItsPlanLine(t *testing.T) {
	s := Step{Kind: StepManifests, What: "admission policy", Plan: "admission policies"}
	op := componentOp("", s)
	if op.Name != "admission policies" || op.StartLine() != "admission policies" {
		t.Fatalf("op = %+v, want the plan's line", op)
	}
}

// A Gateway whose proxy rollout box verified while the controller still reports
// NoResources names that source in the detail line rather than claiming the controller
// said Programmed.
func TestTheProxyFallbackIsNamedInTheGatewayDetail(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{
		Address: "192.0.2.10", Status: "False", Reason: gatewayNoResources,
		Message: "Envoy replicas unavailable", ProxyReady: true,
	}}
	answer, err := f.d.gatewayAddress(context.Background(), bootstrap.ModeAuto)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Programmed() || !answer.Ready() {
		t.Fatalf("answer = %+v, want controller still False and ready through the proxy", answer)
	}
	want := "the Gateway already has an address: 192.0.2.10; MetalLB and its address pool are not installed (Envoy proxy rollout complete; controller status still NoResources)"
	if !strings.Contains(f.log.String(), want) {
		t.Fatalf("detail does not name the proxy fallback:\n%s", f.log.String())
	}
}

// A Gateway still without an address once MetalLB is installed says what box waited
// for and that it has nothing left to install: the refusal is the fact and its
// consequence, not a paragraph.
func TestAReachableCheckWithNoAddressSaysNothingIsLeft(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Reason: gatewayAddressNotAssigned}}
	_, err := f.d.reachable(context.Background())
	want := "Gateway " + GatewayNamespace + "/" + GatewayName + " still has no address after another 1m0s (" + gatewayAddressNotAssigned + "): its Service got no LoadBalancer address and box has nothing left to install"
	if err == nil || err.Error() != want {
		t.Fatalf("error = %v, want %q", err, want)
	}
}

// A run over a platform box already has the admission policies: the plan says box
// re-asserts what is there, rather than that this run installs the tenancy contract
// for the first time.
func TestThePlanSaysWhichObjectsAreAlreadyThere(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "192.0.2.10"}}
	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	if out := f.log.String(); !strings.Contains(out, "plan: + admission policies") {
		t.Fatalf("a fresh cluster's plan does not install the policies:\n%s", out)
	}
	// What the first run applied is there now, as a cluster would have it.
	for _, docs := range f.cl.writes {
		for _, doc := range docs {
			kind, namespace, name := objectMeta(doc)
			f.cl.objects[kind+"/"+namespace+"/"+name] = doc
		}
	}
	f.log.Reset()
	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	out := f.log.String()
	if !strings.Contains(out, "plan: = admission policies") {
		t.Fatalf("a box that has the policies does not read them as already there:\n%s", out)
	}
	if strings.Contains(out, "plan: + admission policies") {
		t.Fatalf("the plan says it installs policies that are there:\n%s", out)
	}
}

// stepRecorder keeps every step a run starts: a live-only line writes nothing to
// the transcript, so this is the seam that sees it.
type stepRecorder struct {
	say.Reporter
	started []string
}

func (r *stepRecorder) Start(op say.Op) say.Handle {
	r.started = append(r.started, op.StartLine())
	return r.Reporter.Start(op)
}

// The plan is the first thing the platform prints, and the releases it reads are a
// Helm round trip each: the screen says what it is reading, and the transcript keeps
// the plan's own lines.
func TestThePlatformSaysWhatItIsReading(t *testing.T) {
	f := newFixture()
	rec := &stepRecorder{Reporter: f.d.Say}
	f.d.Say = rec

	if _, err := f.d.PlanFor(context.Background(), allInstall); err != nil {
		t.Fatal(err)
	}
	if len(rec.started) == 0 {
		t.Fatal("the plan started no step")
	}
	if got := rec.started[0]; !strings.Contains(got, "checking platform releases") {
		t.Fatalf("the first step is %q, want the read the plan makes", got)
	}
	if got := strings.TrimSpace(f.log.String()); got != "" {
		t.Fatalf("the read wrote a transcript line: %q", got)
	}
}
