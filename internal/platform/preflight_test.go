package platform

import (
	"context"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/kube"
)

// verbCluster refuses one SSAR verb while allowing the rest. It is what the
// platform fake cannot express, and the whole point of the checks below: box
// writes by server-side apply, which the API server authorizes as create on a
// new object and patch on an existing one, so "create is allowed" is not an
// answer to "may box apply this".
type verbCluster struct {
	*fakeCluster
	denyVerb string
	// mu is Denied's concurrency: the access questions go out together.
	mu    sync.Mutex
	verbs []string
}

func (c *verbCluster) Allowed(ctx context.Context, a Access) (bool, error) {
	c.mu.Lock()
	c.verbs = append(c.verbs, a.Verb)
	c.mu.Unlock()
	if a.Verb == c.denyVerb {
		return false, nil
	}
	return c.fakeCluster.Allowed(ctx, a)
}

// asked is the verbs this cluster was asked about, in whatever order they went out.
func (c *verbCluster) asked() []string {
	c.mu.Lock()
	defer c.mu.Unlock()
	return append([]string(nil), c.verbs...)
}

// TestApplyRefusesAnIdentityThatCannotPatch is the reviewer's finding, end to
// end: an identity that may create every object but patch none of them used to
// pass the preflight, and the second run of `box bootstrap` then failed inside
// the first write. It has to be refused before the confirm and before any
// write, with the verb it is missing named.
func TestApplyRefusesAnIdentityThatCannotPatch(t *testing.T) {
	f := newFixture()
	cl := &verbCluster{fakeCluster: f.cl, denyVerb: kube.VerbPatch}
	f.d.Open = func() (Cluster, error) {
		f.opened++
		return cl, nil
	}

	_, err := f.d.Apply(context.Background(), allInstall)
	if err == nil {
		t.Fatal("an identity that cannot patch was allowed to apply")
	}
	if !strings.Contains(err.Error(), "cannot patch") {
		t.Fatalf("refusal does not name the missing verb: %v", err)
	}
	if !strings.Contains(err.Error(), "gateways") {
		t.Fatalf("refusal does not name an object box would apply: %v", err)
	}
	if f.confirm.asked != 0 {
		t.Fatal("box asked before it knew it could do the work")
	}
	if len(f.rel.installed) != 0 || len(f.cl.writes) != 0 {
		t.Fatalf("a refused preflight wrote: %d releases, %d applies", len(f.rel.installed), len(f.cl.writes))
	}
	if got := f.tr.String(); got != "" {
		t.Fatalf("a refused preflight did more than ask: %s", got)
	}
	// Both halves of an apply went out: an identity that may create but not patch
	// is the one this must refuse. They are asked together, so only the set pins.
	asked := cl.asked()
	var create, patch bool
	for _, verb := range asked {
		create = create || verb == kube.VerbCreate
		patch = patch || verb == kube.VerbPatch
	}
	if !create || !patch {
		t.Fatalf("SSAR verbs = %v, want create and patch", asked)
	}
}

// TestPreflightAccessAsksWhatApplyNeeds keeps the list itself honest: every
// write is an apply, because every object in the plan is written with server-side
// apply, and the only other check is the Gateway probe's Secret list. A write asked
// as "create" would be the same bug again, one object at a time.
func TestPreflightAccessAsksWhatApplyNeeds(t *testing.T) {
	plan, err := BuildPlan(pins, allInstall, "eg", "")
	if err != nil {
		t.Fatal(err)
	}
	access := preflightAccess(plan)
	if len(access) == 0 {
		t.Fatal("the platform plans writes but asks for no permissions")
	}
	for _, a := range access {
		if a.Verb != kube.VerbApply && a.Verb != kube.VerbList {
			t.Errorf("%s asks for %q; box applies it or lists it, so the review must ask create and patch or list", a.What, a.Verb)
		}
		if a.What == "" {
			t.Errorf("%s has no operator-facing name", a.Resource)
		}
	}
}

// The Gateway probe lists the Envoy Gateway release Secrets even when box uses a
// class-installed Envoy Gateway and plans no release in envoy-gateway-system.
func TestPreflightChecksTheGatewaySecretRead(t *testing.T) {
	for _, tc := range []struct {
		name  string
		comps []bootstrap.ComponentResult
	}{
		{"managed", allInstall},
		{"class-installed", components(map[bootstrap.PlatformComponent]string{
			bootstrap.ComponentGatewayAPI:   "use",
			bootstrap.ComponentLoadBalancer: "use",
			bootstrap.ComponentGateway:      "use",
			bootstrap.ComponentCertManager:  "verify",
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			plan, err := BuildPlan(pins, tc.comps, "nginx", "")
			if err != nil {
				t.Fatal(err)
			}
			found := false
			for _, a := range preflightAccess(plan) {
				if a.Verb == kube.VerbList && a.Resource == "secrets" && a.Namespace == EnvoyGatewayNamespace {
					found = true
					if a.What == "" {
						t.Fatal("the Secret list has no operator-facing name")
					}
				}
			}
			if !found {
				t.Fatalf("preflight does not check list secrets in %s: %+v", EnvoyGatewayNamespace, preflightAccess(plan))
			}
		})
	}
}

// A class-installed Gateway's plan reaches the probe's Secret list, so an identity
// that cannot list it is refused before the confirm and before any write.
func TestApplyRefusesAnIdentityThatCannotListGatewaySecrets(t *testing.T) {
	f := newFixture()
	comps := components(map[bootstrap.PlatformComponent]string{
		bootstrap.ComponentGatewayAPI:   "use",
		bootstrap.ComponentLoadBalancer: "use",
		bootstrap.ComponentGateway:      "use",
		bootstrap.ComponentCertManager:  "verify",
	})
	cl := &denySecretListCluster{fakeCluster: f.cl}
	f.d.Open = func() (Cluster, error) {
		f.opened++
		return cl, nil
	}
	_, err := f.d.Apply(context.Background(), comps)
	if err == nil || !strings.Contains(err.Error(), "cannot list Envoy Gateway release Secrets in "+EnvoyGatewayNamespace) {
		t.Fatalf("want a refusal naming list secrets in %s, got %v", EnvoyGatewayNamespace, err)
	}
	if f.confirm.asked != 0 {
		t.Fatal("box asked before it knew it could list the Gateway's release Secrets")
	}
	if len(f.rel.installed) != 0 || len(f.cl.writes) != 0 {
		t.Fatalf("a refused preflight wrote: %d releases, %d applies", len(f.rel.installed), len(f.cl.writes))
	}
}

// denySecretListCluster refuses list on Secrets in envoy-gateway-system only.
type denySecretListCluster struct {
	*fakeCluster
}

func (c *denySecretListCluster) Allowed(ctx context.Context, a Access) (bool, error) {
	if a.Verb == kube.VerbList && a.Resource == "secrets" && a.Namespace == EnvoyGatewayNamespace {
		return false, nil
	}
	return c.fakeCluster.Allowed(ctx, a)
}

// TestCertificateAccessAsksWhatApplyNeeds is the per-host TLS write: on every
// run after the first, the Certificate, the HTTPRoute and this host's Gateway
// listeners already exist, so the write the API server authorizes is a patch.
func TestCertificateAccessAsksWhatApplyNeeds(t *testing.T) {
	access := certificateAccess()
	if len(access) == 0 {
		t.Fatal("the TLS flow writes but asks for no permissions")
	}
	for _, a := range access {
		if a.Verb != kube.VerbApply {
			t.Errorf("%s asks for %q; box applies it, so the review must ask for create and patch", a.What, a.Verb)
		}
	}
}

// verbCertCluster refuses one SSAR verb, so the TLS flow's gate can be tested
// against an identity that can create but not patch.
type verbCertCluster struct {
	*fakeCertCluster
	denyVerb string
}

func (c *verbCertCluster) Allowed(ctx context.Context, a Access) (bool, error) {
	if a.Verb == c.denyVerb {
		return false, nil
	}
	return c.fakeCertCluster.Allowed(ctx, a)
}

// TestCertificateApplyRefusesAnIdentityThatCannotPatch: the per-host write is
// the one that failed first in the field, because it patches the platform's
// existing Gateway.
func TestCertificateApplyRefusesAnIdentityThatCannotPatch(t *testing.T) {
	cl := &verbCertCluster{fakeCertCluster: &fakeCertCluster{ready: true, serves: true}, denyVerb: kube.VerbPatch}
	d := &CertificateDecision{
		Host:   "box.example.test",
		Issuer: LetsEncryptIssuer,
		Open:   func() (CertificateCluster, error) { return cl, nil },
	}
	if _, err := d.Apply(context.Background()); err == nil || !strings.Contains(err.Error(), "cannot patch") {
		t.Fatalf("want a refusal naming the missing verb, got %v", err)
	}
	if len(cl.writes) != 0 {
		t.Fatalf("a refused preflight wrote %d documents", len(cl.writes))
	}
}

// slowCluster answers every access question after a delay: the shape of a real API
// asked 56 questions on a fresh kubeconfig.
type slowCluster struct {
	*fakeCluster
	delay time.Duration
}

func (c *slowCluster) Allowed(ctx context.Context, a Access) (bool, error) {
	time.Sleep(c.delay)
	return c.fakeCluster.Allowed(ctx, a)
}

// The access check is the last read before the first write and runs right after the
// person's "yes": it must be one line that says what the run is doing, however long
// the API takes.
func TestApplyShowsTheAccessCheckWhileItRuns(t *testing.T) {
	f := newFixture()
	f.probe.answers = []GatewayAnswer{{Address: "10.0.0.50"}}
	f.d.Open = func() (Cluster, error) {
		f.opened++
		return &slowCluster{fakeCluster: f.cl, delay: time.Millisecond}, nil
	}
	if _, err := f.d.Apply(context.Background(), allInstall); err != nil {
		t.Fatalf("Apply = %v", err)
	}
	out := f.log.String()
	start := strings.Index(out, "checking cluster access")
	if start < 0 {
		t.Fatalf("nothing says what the run is doing while it checks access:\n%s", out)
	}
	if done := strings.Index(out, "✓ access"); done < start {
		t.Fatalf("the access check has no finish row after its start line:\n%s", out)
	}
}
