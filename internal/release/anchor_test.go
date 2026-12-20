package release

import (
	"context"
	"errors"
	"strings"
	"testing"
)

// fakeAnchor records where the host-CA step landed relative to the release.
type fakeAnchor struct {
	// line is Plan's answer; "" means no work.
	line      string
	planErr   error
	ensureErr error
	// planLine, when set, answers Plan instead of line: a test can make the
	// answer change after the host step has written its Certificate.
	planLine func() string

	plans   []AnchorPlan
	ensured []AnchorPlan
	events  *[]string
	// namespaceReady is asked at Ensure: a first install creates the namespace.
	namespaceReady func() bool
	namespaceThere []bool
}

func (f *fakeAnchor) Plan(_ context.Context, plan AnchorPlan) (string, error) {
	f.plans = append(f.plans, plan)
	if f.planErr != nil {
		return "", f.planErr
	}
	if f.planLine != nil {
		return f.planLine(), nil
	}
	return f.line, nil
}

func (f *fakeAnchor) Ensure(_ context.Context, plan AnchorPlan) error {
	if f.namespaceReady != nil {
		f.namespaceThere = append(f.namespaceThere, f.namespaceReady())
	}
	if f.ensureErr != nil {
		return f.ensureErr
	}
	f.ensured = append(f.ensured, plan)
	if f.events != nil {
		*f.events = append(*f.events, "anchor")
	}
	return nil
}

func TestOIDCClientsAreWrittenAfterTheNamespace(t *testing.T) {
	f := newFakes(t)
	f.anchor = &fakeAnchor{
		line:           "write Secret testbox/s5n-oidc-sonarr",
		events:         &f.events,
		namespaceReady: func() bool { return f.store.nsExists },
	}

	res, err := f.apply(t)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if !res.NamespaceCreated {
		t.Fatal("the fixture was supposed to be a first install: the namespace was there")
	}
	if len(f.anchor.ensured) != 1 {
		t.Fatalf("anchor wrote %d times, want once", len(f.anchor.ensured))
	}
	plan := f.anchor.ensured[0]
	if len(plan.OIDC) != 1 || plan.OIDC[0] != "sonarr" {
		t.Fatalf("anchor plan OIDC = %v, want the app the catalog marks: its client Secret is written by the same step", plan.OIDC)
	}
	if len(f.anchor.namespaceThere) != 1 || !f.anchor.namespaceThere[0] {
		t.Fatalf("the anchor step ran before the namespace existed (%v): a client Secret cannot be written there", f.anchor.namespaceThere)
	}
	if a, b := eventIndex(f.events, "anchor"), eventIndex(f.events, "helm"); a < 0 || b < 0 || a > b {
		t.Fatalf("events = %v, want the clients and the anchor before the release", f.events)
	}
}

func TestApplyWritesTheAnchorBeforeTheRelease(t *testing.T) {
	f := newFakes(t)
	f.anchor = &fakeAnchor{line: "write the host CA ConfigMap testbox/s5n-host-ca", events: &f.events}

	res, err := f.apply(t)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if len(f.anchor.plans) != 1 || len(f.anchor.ensured) != 1 {
		t.Fatalf("anchor planned %v and wrote %v, want once each", f.anchor.plans, f.anchor.ensured)
	}
	plan := f.anchor.ensured[0]
	if plan.Domain != "box.example.com" || plan.Namespace != "testbox" {
		t.Fatalf("anchor plan = %+v, want the box's host and its namespace", plan)
	}
	if a, b := eventIndex(f.events, "anchor"), eventIndex(f.events, "helm"); a < 0 || b < 0 || a > b {
		t.Fatalf("events = %v, want the anchor before the release", f.events)
	}
	if !res.AnchorWrote {
		t.Fatalf("result does not say the anchor was written: %+v", res)
	}
	if !strings.Contains(f.out.String(), "write the host CA ConfigMap testbox/s5n-host-ca") {
		t.Fatalf("the plan did not show the anchor it would write:\n%s", f.out)
	}
}

func TestTheAnchorFollowsTheIssuerThisRunWrites(t *testing.T) {
	f := newFakes(t)
	f.anchor = &fakeAnchor{line: "write the host CA ConfigMap testbox/s5n-host-ca", events: &f.events}
	f.anchorIssuer = "selfsigned"

	if _, err := f.apply(t); err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if len(f.anchor.plans) != 1 {
		t.Fatalf("anchor planned %v, want once", f.anchor.plans)
	}
	if got := f.anchor.plans[0].Issuer; got != "selfsigned" {
		t.Fatalf("anchor plan issuer = %q, want the issuer this run writes", got)
	}
}

func TestAUserApplyDoesNoAnchorWork(t *testing.T) {
	f := newFakes(t)
	f.rel.values, f.rel.exists = deployedValues(t, f), true
	f.store.nsExists = true
	f.store.existing["testbox-s5n-data"] = true
	f.store.existing["testbox-s5n-config"] = true

	res, err := f.apply(t)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if res.AnchorWrote {
		t.Fatal("a run with no anchor step says it wrote the anchor")
	}
	if !strings.Contains(f.out.String(), "nothing to change") {
		t.Fatalf("a run with no work did not say so:\n%s", f.out)
	}
}

func TestTheAnchorAloneMakesNoReleaseRevision(t *testing.T) {
	f := newFakes(t)
	f.rel.values, f.rel.exists = deployedValues(t, f), true
	f.store.nsExists = true
	f.store.existing["testbox-s5n-data"] = true
	f.store.existing["testbox-s5n-config"] = true
	f.anchor = &fakeAnchor{line: "write the host CA ConfigMap testbox/s5n-host-ca", events: &f.events}

	res, err := f.apply(t)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if len(f.anchor.ensured) != 1 {
		t.Fatalf("the anchor wrote %v, want once", f.anchor.ensured)
	}
	if f.rel.upgrades != 0 {
		t.Fatalf("upgrades = %d, want none: only the anchor was missing", f.rel.upgrades)
	}
	if res.Applied {
		t.Fatal("result says the release was applied")
	}
	if !res.AnchorWrote {
		t.Fatal("result does not say the anchor was written")
	}
}

func TestNoAnchorWorkIsNotAStep(t *testing.T) {
	f := newFakes(t)
	f.rel.values, f.rel.exists = deployedValues(t, f), true
	f.store.nsExists = true
	f.store.existing["testbox-s5n-data"] = true
	f.store.existing["testbox-s5n-config"] = true
	f.anchor = &fakeAnchor{events: &f.events}

	res, err := f.apply(t)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if len(f.anchor.ensured) != 0 {
		t.Fatalf("the anchor wrote %v, want nothing", f.anchor.ensured)
	}
	if res.AnchorWrote {
		t.Fatal("result says the anchor was written")
	}
	if !strings.Contains(f.out.String(), "nothing to change") {
		t.Fatalf("a run with no work did not say so:\n%s", f.out)
	}
}

func TestAFailedAnchorLeavesTheReleaseAlone(t *testing.T) {
	f := newFakes(t)
	f.anchor = &fakeAnchor{
		line:      "write the host CA ConfigMap testbox/s5n-host-ca",
		ensureErr: errors.New("writing the host CA into testbox: the cluster refused it"),
		events:    &f.events,
	}

	_, err := f.apply(t)
	if err == nil || !strings.Contains(err.Error(), "the cluster refused it") {
		t.Fatalf("error = %v, want the step's own failure", err)
	}
	if f.rel.upgrades != 0 {
		t.Fatalf("upgrades = %d, want none", f.rel.upgrades)
	}
	if len(f.store.applied) != 0 {
		t.Fatalf("storage was written before the anchor stopped the run: %v", f.store.applied)
	}
}

func TestTheAnchorIsWrittenOnceTheNamespaceExists(t *testing.T) {
	f := newFakes(t)
	f.anchor = &fakeAnchor{
		line:           "write the host CA ConfigMap testbox/s5n-host-ca",
		events:         &f.events,
		namespaceReady: func() bool { return f.store.nsExists },
	}

	if _, err := f.apply(t); err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if len(f.anchor.namespaceThere) != 1 || !f.anchor.namespaceThere[0] {
		t.Fatalf("the anchor was written with no namespace: %v", f.anchor.namespaceThere)
	}
	if f.store.nsCreates != 1 {
		t.Fatalf("namespace creates = %d, want this run to have made one", f.store.nsCreates)
	}
	if ns, a, h := eventIndex(f.events, "namespace"), eventIndex(f.events, "anchor"), eventIndex(f.events, "helm"); ns < 0 || a < 0 || h < 0 || ns > a || a > h {
		t.Fatalf("events = %v, want the namespace, then the anchor, then the release", f.events)
	}
}

// init answers the issuer when it has one; otherwise the anchor follows the
// issuer the values force rather than the Certificate the host step replaces.
func TestAnchorIssuerFallsBackToTheForcedValue(t *testing.T) {
	values := map[string]any{"tls": map[string]any{"issuer": " selfsigned "}}
	if got := anchorIssuer("", values); got != "selfsigned" {
		t.Fatalf("anchorIssuer with no init answer = %q, want the forced issuer", got)
	}
	if got := anchorIssuer("letsencrypt", values); got != "letsencrypt" {
		t.Fatalf("anchorIssuer with init's answer = %q, want letsencrypt", got)
	}
	if got := anchorIssuer("", nil); got != "" {
		t.Fatalf("anchorIssuer with neither = %q, want empty", got)
	}
}

// A missing host Certificate leaves the anchor plan empty before the host step
// writes it; the anchor is planned again once the Certificate names its issuer.
func TestTheAnchorIsPlannedAgainAfterTheHostStepWrites(t *testing.T) {
	f := newFakes(t)
	f.anchor = &fakeAnchor{events: &f.events}
	f.anchor.planLine = func() string {
		if len(f.hosts.ensured) == 0 {
			return ""
		}
		return "write the host CA ConfigMap testbox/s5n-host-ca"
	}
	f.hosts = &fakeHosts{missing: []string{"box.example.com"}, events: &f.events}

	res, err := f.apply(t)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if len(f.anchor.plans) != 2 {
		t.Fatalf("anchor planned %d times, want once before and once after the host step", len(f.anchor.plans))
	}
	if len(f.anchor.ensured) != 1 {
		t.Fatalf("anchor wrote %d times, want once after the host step", len(f.anchor.ensured))
	}
	if !res.AnchorWrote {
		t.Fatal("result does not say the anchor was written")
	}
	if h, a := eventIndex(f.events, "hosts"), eventIndex(f.events, "anchor"); h < 0 || a < 0 || h > a {
		t.Fatalf("events = %v, want the anchor after the host step that made it necessary", f.events)
	}
}

// OutsideOnly repairs the host and the anchor on an already deployed release
// without opening Helm or storage, and without making a release revision.
func TestOutsideOnlyRunsHostAndAnchorWithoutTheRelease(t *testing.T) {
	f := newFakes(t)
	f.outsideOnly = true
	f.rel.values, f.rel.exists = deployedValues(t, f), true
	f.store.nsExists = true
	f.store.existing["testbox-s5n-data"] = true
	f.store.existing["testbox-s5n-config"] = true
	f.hosts = &fakeHosts{missing: []string{"box.example.com"}, events: &f.events}
	f.anchor = &fakeAnchor{line: "write the host CA ConfigMap testbox/s5n-host-ca", events: &f.events}

	res, err := f.apply(t)
	if err != nil {
		t.Fatalf("apply: %v\n%s", err, f.out)
	}
	if len(f.hosts.ensured) != 1 || len(f.anchor.ensured) != 1 {
		t.Fatalf("host/anchor wrote %d/%d times, want once each", len(f.hosts.ensured), len(f.anchor.ensured))
	}
	if h, a := eventIndex(f.events, "hosts"), eventIndex(f.events, "anchor"); h < 0 || a < 0 || h > a {
		t.Fatalf("events = %v, want the host served before the anchor", f.events)
	}
	if !res.AnchorWrote {
		t.Fatal("result does not say the anchor was written")
	}
	if f.storeOpens != 0 || f.openCalls != 0 || f.rel.upgrades != 0 {
		t.Fatalf("outside-only touched storage (%d opens), Helm (%d opens, %d upgrades)", f.storeOpens, f.openCalls, f.rel.upgrades)
	}
	if f.store.nsCreates != 0 || len(f.store.applied) != 0 {
		t.Fatalf("outside-only wrote storage: namespace creates=%d applied=%v", f.store.nsCreates, f.store.applied)
	}
	for _, event := range f.events {
		if event == "helm" {
			t.Fatalf("outside-only ran the release: %v", f.events)
		}
	}
}
