package platform

import (
	"context"
	"errors"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	discoveryv1 "k8s.io/api/discovery/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/swizzin/s5n/internal/bootstrap"
)

// capturedStatus is the status Envoy Gateway 1.9.3 wrote, captured into testdata: the
// point is the document a real controller writes.
func capturedStatus(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile("testdata/securitypolicy-accepted.yaml")
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := utilyaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	status, _ := doc["status"].(map[string]any)
	if status == nil {
		t.Fatalf("fixture carries no status: %v", doc)
	}
	return status
}

func gatewayTarget() PolicyTarget {
	return PolicyTarget{
		Group:     "gateway.networking.k8s.io",
		Kind:      "Gateway",
		Name:      GatewayName,
		Namespace: GatewayNamespace,
	}
}

// Acceptance lives under status.ancestors; status.conditions is not set at all.
func TestPolicyAcceptedReadsTheCapturedStatus(t *testing.T) {
	status := capturedStatus(t)
	ok, why := PolicyAccepted(status, gatewayTarget())
	if !ok || why != "" {
		t.Fatalf("PolicyAccepted(captured) = %v, %q, want accepted", ok, why)
	}
	if _, set := status["conditions"]; set {
		t.Fatal("the fixture has top-level conditions: it is not the captured shape any more")
	}
}

// Top-level conditions alone are not an accepted policy: EG never writes one, and
// reading it would pass the wait on a document that means nothing.
func TestPolicyAcceptedRefusesATopLevelCondition(t *testing.T) {
	status := map[string]any{"conditions": []any{map[string]any{
		"type": "Accepted", "status": "True", "reason": "Accepted",
	}}}
	if ok, _ := PolicyAccepted(status, gatewayTarget()); ok {
		t.Fatal("a policy with only status.conditions was read as accepted")
	}
	if ok, _ := PolicyAccepted(nil, gatewayTarget()); ok {
		t.Fatal("an empty status was read as accepted")
	}
}

// Transient then accepted on the real shape: False with a reason while the policy is
// untranslated, then True.
func TestPolicyAcceptedTransientThenAccepted(t *testing.T) {
	transient := capturedStatus(t)
	condition := ancestorCondition(t, transient)
	condition["status"] = "False"
	condition["reason"] = "Waiting for controller"
	condition["message"] = "The SecurityPolicy has not been picked up yet"

	ok, why := PolicyAccepted(transient, gatewayTarget())
	if ok {
		t.Fatal("a transient status was read as accepted")
	}
	if !strings.Contains(why, "Waiting for controller") || !strings.Contains(why, "has not been picked up yet") {
		t.Fatalf("reason = %q, want Envoy Gateway's reason and message", why)
	}
	if ok, _ := PolicyAccepted(capturedStatus(t), gatewayTarget()); !ok {
		t.Fatal("the captured Accepted status was not read as accepted")
	}
}

// The ancestorRef is the match, so the same policy is not accepted for another
// target: a listener-scoped policy is never satisfied by the Gateway's own
// ancestor entry, and another controller's entry never counts.
func TestPolicyAcceptedMatchesTheAncestorRef(t *testing.T) {
	listener := gatewayTarget()
	listener.SectionName = "http-box-example-test"
	if ok, _ := PolicyAccepted(capturedStatus(t), listener); ok {
		t.Fatal("the Gateway's ancestor entry was read as accepting a listener-scoped policy")
	}

	other := gatewayTarget()
	other.Name = "other"
	if ok, _ := PolicyAccepted(capturedStatus(t), other); ok {
		t.Fatal("another Gateway's ancestor entry was read as accepting this policy")
	}

	foreign := capturedStatus(t)
	foreignAncestor := ancestor(t, foreign)
	foreignAncestor["controllerName"] = "example.com/other-controller"
	if ok, _ := PolicyAccepted(foreign, gatewayTarget()); ok {
		t.Fatal("a foreign controller's ancestor entry was read as Envoy Gateway accepting the policy")
	}

	// The same, with a sectionName on both sides: a listener policy is
	// accepted by the entry for its own listener.
	listenerStatus := capturedStatus(t)
	ref, _ := ancestor(t, listenerStatus)["ancestorRef"].(map[string]any)
	ref["sectionName"] = "http-box-example-test"
	if ok, _ := PolicyAccepted(listenerStatus, listener); !ok {
		t.Fatal("a listener-scoped ancestor entry did not accept the listener's policy")
	}
}

// An ancestor entry with no Accepted condition yet is still transient, not a
// refusal: the controller has written the entry but not the verdict.
func TestPolicyAcceptedWithoutAConditionIsTransient(t *testing.T) {
	status := capturedStatus(t)
	ancestor(t, status)["conditions"] = []any{}
	if ok, why := PolicyAccepted(status, gatewayTarget()); ok || why == "" {
		t.Fatalf("PolicyAccepted = %v, %q, want a transient not-yet answer", ok, why)
	}
}

func ancestor(t *testing.T, status map[string]any) map[string]any {
	t.Helper()
	ancestors, _ := status["ancestors"].([]any)
	if len(ancestors) == 0 {
		t.Fatalf("no ancestors in %v", status)
	}
	a, _ := ancestors[0].(map[string]any)
	return a
}

func ancestorCondition(t *testing.T, status map[string]any) map[string]any {
	t.Helper()
	conditions, _ := ancestor(t, status)["conditions"].([]any)
	if len(conditions) == 0 {
		t.Fatalf("no conditions in %v", status)
	}
	c, _ := conditions[0].(map[string]any)
	return c
}

// The controller name the decoder trusts is the one box installs Envoy Gateway
// as: a policy accepted by anything else is a policy in front of a Gateway box
// does not serve.
func TestPolicyAcceptedUsesTheEnvoyGatewayControllerName(t *testing.T) {
	status := capturedStatus(t)
	if got, _ := ancestor(t, status)["controllerName"].(string); got != bootstrap.EnvoyGatewayController {
		t.Fatalf("fixture controller %q, want %q", got, bootstrap.EnvoyGatewayController)
	}
}

// capturedCertificateStatus is the status cert-manager wrote for one
// Certificate, read from a cluster into testdata rather than built here: the
// question the wait asks is about the document a real controller writes, and a
// stub written from the same guess as the reader passes both ways.
func capturedCertificateStatus(t *testing.T, file string) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", file))
	if err != nil {
		t.Fatal(err)
	}
	var doc map[string]any
	if err := utilyaml.Unmarshal(raw, &doc); err != nil {
		t.Fatalf("fixture: %v", err)
	}
	status, _ := doc["status"].(map[string]any)
	if status == nil {
		t.Fatalf("fixture carries no status: %v", doc)
	}
	return status
}

// A certificate the controller issued for the generation the object is at:
// the answer every re-run of init or apply gets for a host that already moved.
func TestCertificateStatusReadsTheCapturedReady(t *testing.T) {
	status := capturedCertificateStatus(t, "certificate-ready.yaml")
	if ready, why := CertificateStatus(status, 2); !ready || why != "" {
		t.Fatalf("CertificateStatus(captured, 2) = %v, %q, want ready", ready, why)
	}
}

// The same document, one generation later: this run's apply moved the issuer,
// so the Ready=True still describes the certificate the move replaces. Reading
// it as the answer is how a move is reported done before cert-manager has
// issued anything -- and the next run then sits out the whole timeout on it.
func TestCertificateStatusIgnoresAReadyFromAnEarlierGeneration(t *testing.T) {
	status := capturedCertificateStatus(t, "certificate-ready.yaml")
	ready, why := CertificateStatus(status, 3)
	if ready {
		t.Fatal("a Ready condition written for generation 2 was read as generation 3: the re-issue would be reported done, and the next run would wait the timeout out on it")
	}
	if !strings.Contains(why, "generation 3") {
		t.Fatalf("reason %q does not name the generation that has to be issued", why)
	}
}

// The in-flight re-issue, on the captured shape: Ready=False with the reason
// the operator is given at the deadline, Issuing=True beside it.
func TestCertificateStatusReadsTheReissueReason(t *testing.T) {
	status := capturedCertificateStatus(t, "certificate-reissuing.yaml")
	ready, why := CertificateStatus(status, 2)
	if ready {
		t.Fatal("a Certificate whose Secret was issued by another issuer was read as ready")
	}
	if !strings.HasPrefix(why, "IncorrectIssuer: Issuing certificate as Secret was previously issued by") {
		t.Fatalf("reason %q is not cert-manager's IncorrectIssuer sentence", why)
	}
}

// cert-manager has stamped observedGeneration on every condition since long
// before the pinned release, so a condition without one is not a document box
// meets. Reading it as stale would wait the full timeout on every run against
// a controller that does not write the field.
func TestCertificateStatusWithoutObservedGeneration(t *testing.T) {
	status := map[string]any{"conditions": []any{map[string]any{
		"type": "Ready", "status": "True", "reason": "Ready", "message": "Certificate is up to date and has not expired",
	}}}
	if ready, why := CertificateStatus(status, 7); !ready || why != "" {
		t.Fatalf("CertificateStatus(no observedGeneration, 7) = %v, %q, want ready", ready, why)
	}
}

// No Ready condition is not an answer: a Certificate being written for the
// first time, or one whose only condition is Issuing, is still being issued.
func TestCertificateStatusWithoutAReadyCondition(t *testing.T) {
	if ready, why := CertificateStatus(nil, 1); ready || why == "" {
		t.Fatalf("CertificateStatus(nil, 1) = %v, %q: no status was read as ready", ready, why)
	}
	only := map[string]any{"conditions": []any{map[string]any{"type": "Issuing", "status": "True", "reason": "IncorrectIssuer"}}}
	if ready, why := CertificateStatus(only, 2); ready || why == "" {
		t.Fatalf("CertificateStatus(only Issuing, 2) = %v, %q: a certificate with no Ready condition was read as ready", ready, why)
	}
}

// The DNS wait is satisfied by a ready endpoint of the cluster DNS Service, and a
// cluster without that Service has no resolver to wait on.
func TestAwaitDNSWaitsForAReadyEndpoint(t *testing.T) {
	ctx := context.Background()
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: kubeDNSNamespace, Name: kubeDNSService}}
	slice := func(ready bool) *discoveryv1.EndpointSlice {
		return &discoveryv1.EndpointSlice{
			ObjectMeta: metav1.ObjectMeta{
				Namespace: kubeDNSNamespace,
				Name:      kubeDNSService + "-probe",
				Labels:    map[string]string{discoveryv1.LabelServiceName: kubeDNSService},
			},
			AddressType: discoveryv1.AddressTypeIPv4,
			Endpoints: []discoveryv1.Endpoint{{
				Addresses:  []string{"10.96.0.10"},
				Conditions: discoveryv1.EndpointConditions{Ready: &ready},
			}},
		}
	}
	notReady := false
	k := &Kubernetes{
		cs:      fake.NewSimpleClientset(service, slice(notReady)),
		Timeout: 20 * time.Millisecond,
		Poll:    5 * time.Millisecond,
	}
	err := k.Await(ctx, Wait{Kind: WaitDNS, Namespace: kubeDNSNamespace, Name: kubeDNSService})
	if !errors.Is(err, ErrNotReady) {
		t.Fatalf("Await without a ready endpoint = %v, want ErrNotReady", err)
	}
	k.cs = fake.NewSimpleClientset(service, slice(true))
	if err := k.Await(ctx, Wait{Kind: WaitDNS, Namespace: kubeDNSNamespace, Name: kubeDNSService}); err != nil {
		t.Fatalf("Await with a ready endpoint: %v", err)
	}
	k.cs = fake.NewSimpleClientset()
	if err := k.Await(ctx, Wait{Kind: WaitDNS, Namespace: kubeDNSNamespace, Name: kubeDNSService}); err != nil {
		t.Fatalf("Await without the kube-dns Service: %v", err)
	}
}

// A cluster DNS workload can exist before its Service is created; WaitDNS must wait
// for the Service instead of passing immediately.
func TestAwaitDNSWaitsWhileTheServiceIsNotCreatedYet(t *testing.T) {
	coredns := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "coredns", Namespace: kubeDNSNamespace}}
	k := &Kubernetes{
		cs:      fake.NewSimpleClientset(coredns),
		Timeout: 20 * time.Millisecond,
		Poll:    5 * time.Millisecond,
	}
	err := k.Await(context.Background(), Wait{Kind: WaitDNS, Namespace: kubeDNSNamespace, Name: kubeDNSService})
	if !errors.Is(err, ErrNotReady) {
		t.Fatalf("Await with CoreDNS deployed and its Service missing = %v, want ErrNotReady", err)
	}
}

// A stalled API request is cancelled by the wait's own deadline instead of holding
// Await past its bound.
func TestAwaitDNSIsBoundedWhenTheAPIStalls(t *testing.T) {
	cs, err := kubernetes.NewForConfig(&rest.Config{
		Host: "http://127.0.0.1",
		WrapTransport: func(http.RoundTripper) http.RoundTripper {
			return roundTripFunc(func(req *http.Request) (*http.Response, error) {
				<-req.Context().Done()
				return nil, req.Context().Err()
			})
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	k := &Kubernetes{cs: cs, Timeout: 30 * time.Millisecond, Poll: 5 * time.Millisecond}
	start := time.Now()
	err = k.Await(context.Background(), Wait{Kind: WaitDNS, Namespace: kubeDNSNamespace, Name: kubeDNSService})
	if !errors.Is(err, ErrNotReady) {
		t.Fatalf("Await with a stalled API = %v, want ErrNotReady", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("Await took %s with a 30ms timeout", elapsed)
	}
}

// The cluster DNS Service is named coredns on some clusters; the WaitDNS gate must
// wait on that Service too instead of treating the missing kube-dns name as no DNS.
func TestAwaitDNSRecognisesCorednsNamedService(t *testing.T) {
	ctx := context.Background()
	service := &corev1.Service{ObjectMeta: metav1.ObjectMeta{
		Namespace: kubeDNSNamespace,
		Name:      "coredns",
		Labels:    map[string]string{"k8s-app": "kube-dns"},
	}}
	ready := false
	slice := &discoveryv1.EndpointSlice{
		ObjectMeta: metav1.ObjectMeta{
			Namespace: kubeDNSNamespace,
			Name:      "coredns-probe",
			Labels:    map[string]string{discoveryv1.LabelServiceName: "coredns"},
		},
		AddressType: discoveryv1.AddressTypeIPv4,
		Endpoints: []discoveryv1.Endpoint{{
			Addresses:  []string{"10.96.0.10"},
			Conditions: discoveryv1.EndpointConditions{Ready: &ready},
		}},
	}
	k := &Kubernetes{
		cs:      fake.NewSimpleClientset(service, slice),
		Timeout: 20 * time.Millisecond,
		Poll:    5 * time.Millisecond,
	}
	err := k.Await(ctx, Wait{Kind: WaitDNS, Namespace: kubeDNSNamespace, Name: kubeDNSService})
	if !errors.Is(err, ErrNotReady) {
		t.Fatalf("Await with coredns unready = %v, want ErrNotReady", err)
	}
	ready = true
	k.cs = fake.NewSimpleClientset(service, slice)
	if err := k.Await(ctx, Wait{Kind: WaitDNS, Namespace: kubeDNSNamespace, Name: kubeDNSService}); err != nil {
		t.Fatalf("Await with a ready coredns endpoint: %v", err)
	}
}
