package platform

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/fake"
	"k8s.io/client-go/rest"

	"github.com/swizzin/s5n/internal/kube"
)

// gatewayObject builds the part of a Gateway object the probe reads: status
// addresses and conditions.
func gatewayObject(addresses []string, conditions ...map[string]any) *unstructured.Unstructured {
	status := map[string]any{}
	if len(addresses) > 0 {
		list := make([]any, 0, len(addresses))
		for _, a := range addresses {
			list = append(list, map[string]any{"type": "IPAddress", "value": a})
		}
		status["addresses"] = list
	}
	if len(conditions) > 0 {
		list := make([]any, 0, len(conditions))
		for _, c := range conditions {
			list = append(list, c)
		}
		status["conditions"] = list
	}
	obj := &unstructured.Unstructured{Object: map[string]any{}}
	if len(status) > 0 {
		obj.Object["status"] = status
	}
	return obj
}

// fakeReader is the Gateway read Address polls.
type fakeReader struct {
	answers []GatewayAnswer
	err     error
	calls   int
}

func (f *fakeReader) read(context.Context) (GatewayAnswer, error) {
	f.calls++
	if f.err != nil {
		return GatewayAnswer{}, f.err
	}
	if len(f.answers) == 0 {
		return GatewayAnswer{}, nil
	}
	answer := f.answers[0]
	if len(f.answers) > 1 {
		f.answers = f.answers[1:]
	}
	return answer, nil
}

// An address and Programmed=True is the answer that skips MetalLB.
func TestAnswerOfReportsTheAddress(t *testing.T) {
	answer := answerOf(gatewayObject(
		[]string{"10.0.0.50"},
		map[string]any{"type": "Programmed", "status": "True", "reason": "Programmed", "message": "Address assigned"},
	))
	if answer.Address != "10.0.0.50" {
		t.Fatalf("address = %q, want 10.0.0.50", answer.Address)
	}
	if !answer.Programmed() {
		t.Fatal("Programmed() = false for a Programmed=True Gateway")
	}
}

// AddressNotAssigned is the Gateway saying "my Service has no address": the
// one reason MetalLB exists to fix. The answer carries it; deciding is the
// deadline's job, not the read's.
func TestAnswerOfAddressNotAssigned(t *testing.T) {
	answer := answerOf(gatewayObject(nil,
		map[string]any{"type": "Programmed", "status": "False", "reason": gatewayAddressNotAssigned, "message": "No addresses have been assigned to the Gateway"},
	))
	if answer.Address != "" {
		t.Fatalf("address = %q, want none", answer.Address)
	}
	if answer.Reason != gatewayAddressNotAssigned || answer.Programmed() {
		t.Fatalf("answer = %+v", answer)
	}
}

// A failure reason is reported as it is, with the message: the Decision is
// what stops on it, and it can only do that with the words the Gateway used.
func TestAnswerOfAnotherFailureReason(t *testing.T) {
	answer := answerOf(gatewayObject([]string{"172.18.255.239"},
		map[string]any{"type": "Programmed", "status": "False", "reason": "NoResources", "message": "Envoy replicas unavailable"},
	))
	if answer.Reason != "NoResources" || answer.Message != "Envoy replicas unavailable" {
		t.Fatalf("answer = %+v", answer)
	}
	if answer.Address != "172.18.255.239" {
		t.Fatalf("address = %q, want the one the Gateway has", answer.Address)
	}
	if answer.Programmed() {
		t.Fatal("Programmed() = true for Programmed=False")
	}
}

// A Gateway that has not been reconciled yet has no conditions at all; that is
// "no address yet", not a failure.
func TestAnswerOfUnreconciled(t *testing.T) {
	answer := answerOf(gatewayObject(nil))
	if answer.Address != "" || answer.Reason != "" || answer.Programmed() {
		t.Fatalf("answer = %+v, want an empty one", answer)
	}
}

func TestAddressReturnsImmediatelyWhenTheGatewayHasOne(t *testing.T) {
	g := &Gateway{
		reader:     &fakeReader{answers: []GatewayAnswer{{Address: "10.0.0.50", Status: "True"}}},
		Poll:       time.Millisecond,
		proxyCheck: func(context.Context) (bool, error) { return true, nil },
	}
	answer, err := g.Address(context.Background(), 50*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Address != "10.0.0.50" || !answer.Ready() {
		t.Fatalf("answer = %+v, want the address ready", answer)
	}
}

// The reasons are transient while Envoy's data plane rolls out: an address
// with NoResources is not an answer, and the probe keeps polling until the
// Gateway is Programmed -- which is the case the pre-installed-MetalLB e2e hit.
func TestAddressKeepsPollingThroughNoResources(t *testing.T) {
	reader := &fakeReader{answers: []GatewayAnswer{
		{Address: "172.18.255.239", Status: "False", Reason: "NoResources", Message: "Envoy replicas unavailable"},
		{Address: "172.18.255.239", Status: "False", Reason: "NoResources", Message: "Envoy replicas unavailable"},
		{Address: "172.18.255.239", Status: "True", Reason: "Programmed"},
	}}
	checks := 0
	g := &Gateway{
		reader: reader,
		Poll:   time.Millisecond,
		proxyCheck: func(context.Context) (bool, error) {
			checks++
			return checks >= 3, nil
		},
	}
	answer, err := g.Address(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Address != "172.18.255.239" || !answer.Programmed() || !answer.Ready() {
		t.Fatalf("answer = %+v, want the address Programmed and ready", answer)
	}
	if reader.calls != 3 {
		t.Fatalf("reads = %d, want three: two NoResources then Programmed", reader.calls)
	}
}

// No address within the bound is an empty answer that keeps the Gateway's own
// reason, and it stops reading rather than hanging.
func TestAddressTimesOutWithTheGatewaysReason(t *testing.T) {
	reader := &fakeReader{answers: []GatewayAnswer{{Reason: gatewayAddressNotAssigned}}}
	g := &Gateway{reader: reader, Poll: time.Millisecond}
	start := time.Now()
	answer, err := g.Address(context.Background(), 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(start); elapsed > time.Second {
		t.Fatalf("the bound was not respected: %s", elapsed)
	}
	if answer.Address != "" || answer.Reason != gatewayAddressNotAssigned {
		t.Fatalf("answer = %+v", answer)
	}
	if reader.calls < 2 {
		t.Fatalf("reads = %d, want it to keep asking until the bound", reader.calls)
	}
}

func TestAddressReturnsTheReadError(t *testing.T) {
	g := &Gateway{reader: &fakeReader{err: errors.New("AddressNotUsable")}, Poll: time.Millisecond}
	if _, err := g.Address(context.Background(), 20*time.Millisecond); err == nil {
		t.Fatal("a failed read was read as an answer")
	}
}

func TestAddressStopsOnACancelledContext(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	g := &Gateway{reader: &fakeReader{}, Poll: time.Millisecond}
	if _, err := g.Address(ctx, time.Minute); !errors.Is(err, context.Canceled) {
		t.Fatalf("want context.Canceled, got %v", err)
	}
}

type stalledGatewayReader struct{}

func (stalledGatewayReader) read(ctx context.Context) (GatewayAnswer, error) {
	<-ctx.Done()
	return GatewayAnswer{}, ctx.Err()
}

type oneReadThenStalledReader struct{ calls int }

func (r *oneReadThenStalledReader) read(ctx context.Context) (GatewayAnswer, error) {
	r.calls++
	if r.calls == 1 {
		return GatewayAnswer{
			Address: "10.0.0.50", Status: "False", Reason: gatewayNoResources, Message: "Envoy replicas unavailable",
		}, nil
	}
	<-ctx.Done()
	return GatewayAnswer{}, ctx.Err()
}

// A stalled first status read must keep its deadline error: swallowing it leaves an
// unread Gateway looking like "not reconciled yet".
func TestAddressKeepsTheReadErrorWhenTheFirstReadStalls(t *testing.T) {
	g := &Gateway{reader: stalledGatewayReader{}, Poll: time.Millisecond}
	_, err := g.Address(context.Background(), 20*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Address with a stalled first read = %v, want the read's deadline error", err)
	}
}

// Once a read has succeeded, a later stalled read only ends the wait with the last
// answer.
func TestAddressKeepsTheLastAnswerWhenOnlyALaterReadStalls(t *testing.T) {
	g := &Gateway{
		reader: &oneReadThenStalledReader{},
		Poll:   time.Millisecond,
		diagnose: func(context.Context) string {
			return "proxy diagnosis"
		},
	}
	answer, err := g.Address(context.Background(), 25*time.Millisecond)
	if err != nil {
		t.Fatalf("Address = %v, want the last read answer after the deadline", err)
	}
	if answer.Address != "10.0.0.50" || answer.Reason != gatewayNoResources {
		t.Fatalf("answer = %+v, want the first read's answer", answer)
	}
	if answer.ProxyState != "proxy diagnosis" {
		t.Fatalf("proxy state = %q, want the timeout diagnosis", answer.ProxyState)
	}
}

// The Envoy Gateway ownership lookup is part of Address's bound: a stalled cluster
// read must stop at the timeout or parent cancellation.
func TestAddressOwnershipLookupIsBoundedByTimeout(t *testing.T) {
	g := &Gateway{
		envoyOwned: func(ctx context.Context) (bool, error) {
			<-ctx.Done()
			return false, ctx.Err()
		},
	}
	start := time.Now()
	_, err := g.Address(context.Background(), 20*time.Millisecond)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("Address with a stalled ownership lookup = %v, want the deadline error", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("Address took %s with a 20ms timeout", elapsed)
	}
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(15*time.Millisecond, cancel)
	start = time.Now()
	_, err = g.Address(ctx, time.Second)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("Address with a cancelled ownership lookup = %v, want context.Canceled", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("Address took %s after the parent was cancelled", elapsed)
	}
}

// The real ownership read cancels its Kubernetes request with the context it is given.
func TestEnvoyGatewayOwnedByBoxHonoursContext(t *testing.T) {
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
	k := &Kubernetes{cs: cs}
	ctx, cancel := context.WithTimeout(context.Background(), 25*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := k.envoyGatewayOwnedByBox(ctx); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("envoyGatewayOwnedByBox = %v, want the deadline error", err)
	}
	if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
		t.Fatalf("envoyGatewayOwnedByBox took %s with a 25ms context", elapsed)
	}
}

// The deployed Helm release secret carries box's managed-by label only when box
// installed Envoy Gateway; an unowned release is class-installed.
func TestEnvoyGatewayOwnedByBoxReadsTheDeployedReleaseLabel(t *testing.T) {
	secret := func(labels map[string]string) *corev1.Secret {
		return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{
			Name: "sh.helm.release.v1.envoy-gateway.v1", Namespace: EnvoyGatewayNamespace, Labels: labels,
		}}
	}
	helmLabels := map[string]string{
		"owner": "helm", "status": "deployed", "name": EnvoyGatewayRelease, kube.ManagedByLabel: kube.ManagedBy,
	}
	if owned, err := (&Kubernetes{cs: fake.NewSimpleClientset(secret(helmLabels))}).envoyGatewayOwnedByBox(context.Background()); err != nil || !owned {
		t.Fatalf("envoyGatewayOwnedByBox(box-owned release) = %t, %v; want true", owned, err)
	}
	delete(helmLabels, kube.ManagedByLabel)
	if owned, err := (&Kubernetes{cs: fake.NewSimpleClientset(secret(helmLabels))}).envoyGatewayOwnedByBox(context.Background()); err != nil || owned {
		t.Fatalf("envoyGatewayOwnedByBox(class-installed release) = %t, %v; want false", owned, err)
	}
	if owned, err := (&Kubernetes{cs: fake.NewSimpleClientset()}).envoyGatewayOwnedByBox(context.Background()); err != nil || owned {
		t.Fatalf("envoyGatewayOwnedByBox(no release) = %t, %v; want false", owned, err)
	}
}

// An ownership read error fails Address; it must not guess class-installed and let a
// box-installed Gateway mid-rollout pass on Programmed alone.
func TestAddressOwnershipReadErrorDoesNotBypassTheProxyGate(t *testing.T) {
	diagnosed := false
	g := &Gateway{
		reader: &fakeReader{answers: []GatewayAnswer{{
			Address: "10.0.0.50", Status: "True", Reason: "Programmed", Message: "Address assigned",
		}}},
		Poll: time.Millisecond,
		envoyOwned: func(context.Context) (bool, error) {
			return false, errors.New("release secret read refused")
		},
		diagnose: func(context.Context) string {
			diagnosed = true
			return "proxy rollout incomplete"
		},
	}
	answer, err := g.Address(context.Background(), 30*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "release secret read refused") {
		t.Fatalf("Address with an ownership read error = %v, want the error", err)
	}
	if answer.Ready() || answer.ClassInstalled {
		t.Fatalf("answer = %+v, want neither ready nor class-installed after an ownership read error", answer)
	}
	if diagnosed {
		t.Fatal("proxy diagnosis ran after an ownership read error")
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

// Any HTTP status is an answer: an empty Envoy answers 404, and that proves
// the address reaches the data plane. The request goes to port 80 of the
// Gateway's own address.
func TestReachableAcceptsAnyHTTPStatus(t *testing.T) {
	var got string
	g := &Gateway{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = r.URL.String()
		return &http.Response{StatusCode: http.StatusNotFound, Body: io.NopCloser(strings.NewReader("no route")), Header: http.Header{}}, nil
	})}}
	code, err := g.Reachable(context.Background(), "10.0.0.50", 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if code != http.StatusNotFound {
		t.Fatalf("code = %d, want 404", code)
	}
	if got != "http://10.0.0.50:80/" {
		t.Fatalf("requested %q, want http://10.0.0.50:80/", got)
	}
}

// A refused connection is not: the address does not reach anything.
// TestReachableAnswersAfterARefusal: a Gateway whose proxy is still binding
// port 80 refuses the first request and answers the next. The answer wins; the
// earlier refusal is reported only when nothing ever answered.
func TestReachableAnswersAfterARefusal(t *testing.T) {
	attempts := 0
	g := &Gateway{Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		if attempts == 1 {
			return nil, errors.New("dial tcp 10.0.0.50:80: connect: connection refused")
		}
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
	})}}
	code, err := g.Reachable(context.Background(), "10.0.0.50", 5*time.Second)
	if err != nil {
		t.Fatalf("answered on attempt %d, but Reachable failed: %v", attempts, err)
	}
	if code != http.StatusOK || attempts != 2 {
		t.Fatalf("code = %d after %d attempts, want 200 after 2", code, attempts)
	}
}

func TestReachableFailsWhenNothingConnects(t *testing.T) {
	attempts := 0
	g := &Gateway{Client: &http.Client{Transport: roundTripFunc(func(*http.Request) (*http.Response, error) {
		attempts++
		return nil, errors.New("dial tcp 10.0.0.50:80: connect: connection refused")
	})}}
	code, err := g.Reachable(context.Background(), "10.0.0.50", 20*time.Millisecond)
	if err == nil {
		t.Fatalf("a refused connection was accepted (code %d)", code)
	}
	if !strings.Contains(err.Error(), "connection refused") {
		t.Fatalf("err = %v", err)
	}
	if attempts < 1 {
		t.Fatal("no attempt was made")
	}
}

// The address may be a hostname (a cloud provider's ELB reports one), so the
// URL must not assume an IP.
func TestReachableAcceptsAHostname(t *testing.T) {
	var got string
	g := &Gateway{Client: &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
		got = r.URL.String()
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("")), Header: http.Header{}}, nil
	})}}
	if _, err := g.Reachable(context.Background(), "lb.example.com", 20*time.Millisecond); err != nil {
		t.Fatal(err)
	}
	if got != "http://lb.example.com:80/" {
		t.Fatalf("requested %q", got)
	}
}

// Envoy Gateway can leave Programmed=False/NoResources after its Deployment has
// recovered; box verifies the rollout itself but keeps the controller's answer as read.
func TestGatewayTrustsReadyProxyReplicasWhenStatusLags(t *testing.T) {
	reader := &fakeReader{answers: []GatewayAnswer{{
		Address: "172.18.255.239",
		Status:  "False",
		Reason:  gatewayNoResources,
		Message: "Envoy replicas unavailable",
	}}}
	g := &Gateway{
		reader:     reader,
		Poll:       time.Millisecond,
		proxyCheck: func(context.Context) (bool, error) { return true, nil },
	}
	answer, err := g.Address(context.Background(), time.Second)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Programmed() {
		t.Fatal("the controller's Status was rewritten to Programmed=True")
	}
	if !answer.Ready() {
		t.Fatalf("answer = %+v, want Ready via the proxy rollout", answer)
	}
	if answer.Address != "172.18.255.239" || answer.Status != "False" || answer.Reason != gatewayNoResources || answer.Message != "Envoy replicas unavailable" {
		t.Fatalf("the controller's condition was changed: %+v", answer)
	}
	if got, want := answer.ReadySource(), "Envoy proxy rollout complete; controller status still NoResources"; got != want {
		t.Fatalf("ReadySource() = %q, want %q", got, want)
	}
}

// The controller's Programmed=True test passes with an old ReplicaSet still
// available, so box must wait for the proxy rollout to complete even when the
// controller says Programmed.
func TestProgrammedGatewayIsNotReadyDuringAProxyRollout(t *testing.T) {
	labels := proxyLabels()
	one := int32(1)
	mid := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "envoy-current", Namespace: EnvoyGatewayNamespace, Labels: labels, Generation: 3,
		},
		Spec: appsv1.DeploymentSpec{Replicas: &one},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 3, UpdatedReplicas: 0, Replicas: 1, AvailableReplicas: 1,
		},
	}
	g := &Gateway{
		reader: &fakeReader{answers: []GatewayAnswer{{
			Address: "10.0.0.50", Status: "True", Reason: "Programmed", Message: "Address assigned",
		}}},
		Poll: 5 * time.Millisecond,
		k:    &Kubernetes{cs: fake.NewSimpleClientset(mid)},
		envoyOwned: func(context.Context) (bool, error) {
			return true, nil
		},
		diagnose: func(context.Context) string {
			return "proxy rollout incomplete"
		},
	}
	answer, err := g.Address(context.Background(), 25*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if !answer.Programmed() || answer.Status != "True" || answer.Reason != "Programmed" || answer.Message != "Address assigned" {
		t.Fatalf("controller condition was changed: %+v", answer)
	}
	if answer.Ready() || answer.ProxyReady {
		t.Fatalf("box accepted a Gateway mid-rollout: %+v", answer)
	}
	if !strings.Contains(answer.ProxyState, "proxy rollout incomplete") {
		t.Fatalf("proxy state = %q, want the rollout diagnosis", answer.ProxyState)
	}
}

// A Deployment is rolled out only once the controller has observed the current spec and
// every desired replica is updated, present and available; an old ReplicaSet's pods or a
// surge during a rollout must not pass.
func TestProxyRolloutRequiresTheWholeNewSpec(t *testing.T) {
	one, zero := int32(1), int32(0)
	for _, tc := range []struct {
		name       string
		deployment appsv1.Deployment
		want       bool
	}{
		{
			name: "complete rollout",
			deployment: appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 2},
				Spec:       appsv1.DeploymentSpec{Replicas: &one},
				Status:     appsv1.DeploymentStatus{ObservedGeneration: 2, UpdatedReplicas: 1, Replicas: 1, AvailableReplicas: 1},
			},
			want: true,
		},
		{
			name: "nil spec replicas defaults to one",
			deployment: appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 2},
				Status:     appsv1.DeploymentStatus{ObservedGeneration: 2, UpdatedReplicas: 1, Replicas: 1, AvailableReplicas: 1},
			},
			want: true,
		},
		{
			name: "old ReplicaSet still available",
			deployment: appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 2},
				Spec:       appsv1.DeploymentSpec{Replicas: &one},
				Status:     appsv1.DeploymentStatus{ObservedGeneration: 2, UpdatedReplicas: 0, Replicas: 1, AvailableReplicas: 1},
			},
		},
		{
			name: "surge during rollout",
			deployment: appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 2},
				Spec:       appsv1.DeploymentSpec{Replicas: &one},
				Status:     appsv1.DeploymentStatus{ObservedGeneration: 2, UpdatedReplicas: 1, Replicas: 2, AvailableReplicas: 2},
			},
		},
		{
			name: "status has not observed the new spec",
			deployment: appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 2},
				Spec:       appsv1.DeploymentSpec{Replicas: &one},
				Status:     appsv1.DeploymentStatus{ObservedGeneration: 1, UpdatedReplicas: 1, Replicas: 1, AvailableReplicas: 1},
			},
		},
		{
			name: "scaled to zero",
			deployment: appsv1.Deployment{
				ObjectMeta: metav1.ObjectMeta{Generation: 1},
				Spec:       appsv1.DeploymentSpec{Replicas: &zero},
				Status:     appsv1.DeploymentStatus{ObservedGeneration: 1},
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := proxyRolledOut(&tc.deployment); got != tc.want {
				t.Fatalf("proxyRolledOut = %t, want %t", got, tc.want)
			}
		})
	}
}

// The fallback does not hide a really unavailable proxy: the wait still times out
// with the Gateway's own reason and the proxy pods' state.
func TestGatewayReportsProxyStateWhenTheProxyIsNotReady(t *testing.T) {
	reader := &fakeReader{answers: []GatewayAnswer{{
		Address: "10.244.0.10",
		Status:  "False",
		Reason:  gatewayNoResources,
		Message: "Envoy replicas unavailable",
	}}}
	g := &Gateway{
		reader:     reader,
		Poll:       time.Millisecond,
		proxyCheck: func(context.Context) (bool, error) { return false, nil },
		diagnose: func(context.Context) string {
			return "envoy proxy pod envoy-x Running (envoy ready=false restarts=0): Startup probe failed"
		},
	}
	answer, err := g.Address(context.Background(), 15*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Programmed() {
		t.Fatal("Programmed() = true with no available proxy")
	}
	if !strings.Contains(answer.ProxyState, "envoy ready=false") {
		t.Fatalf("proxy state = %q, want the envoy container's state", answer.ProxyState)
	}
	if err := gatewayFailure(answer, time.Minute); !strings.Contains(err.Error(), answer.ProxyState) {
		t.Fatalf("refusal = %v, want the proxy state in it", err)
	}
}

// proxyLabels are the labels Envoy Gateway puts on this Gateway's proxy workloads.
func proxyLabels() map[string]string {
	return map[string]string{
		"app.kubernetes.io/name":                         "envoy",
		"gateway.envoyproxy.io/owning-gateway-name":      GatewayName,
		"gateway.envoyproxy.io/owning-gateway-namespace": GatewayNamespace,
	}
}

// A class-installed Envoy Gateway has an operator-chosen proxy layout: mergeGateways
// labels only the class, GatewayNamespace deploy type keeps the proxy in the Gateway's
// namespace, and remote infrastructure has no local workload. Box must use the
// controller's Programmed condition there, not its box-installed proxy rollout gate.
func TestClassInstalledGatewayReadinessDoesNotGateOnBoxProxyLayout(t *testing.T) {
	one := int32(1)
	complete := func(name, namespace string, labels map[string]string) *appsv1.Deployment {
		return &appsv1.Deployment{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: namespace, Labels: labels, Generation: 1,
			},
			Spec: appsv1.DeploymentSpec{Replicas: &one},
			Status: appsv1.DeploymentStatus{
				ObservedGeneration: 1, UpdatedReplicas: 1, Replicas: 1, AvailableReplicas: 1,
			},
		}
	}
	mergeLabels := map[string]string{
		"app.kubernetes.io/name":                    "envoy",
		"gateway.envoyproxy.io/owning-gatewayclass": "eg",
	}
	for _, tc := range []struct {
		name    string
		objects []runtime.Object
	}{
		{"mergeGateways owning-gatewayclass only", []runtime.Object{complete("envoy-eg", EnvoyGatewayNamespace, mergeLabels)}},
		{"GatewayNamespace deploy type", []runtime.Object{complete("envoy-s5n", GatewayNamespace, proxyLabels())}},
		{"remote infrastructure has no local workload", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			proxyChecked, diagnosed := false, false
			g := &Gateway{
				reader: &fakeReader{answers: []GatewayAnswer{{
					Address: "10.0.0.50", Status: "True", Reason: "Programmed", Message: "Address assigned",
				}}},
				Poll: time.Millisecond,
				k:    &Kubernetes{cs: fake.NewSimpleClientset(tc.objects...)},
				envoyOwned: func(context.Context) (bool, error) {
					return false, nil
				},
				proxyCheck: func(context.Context) (bool, error) {
					proxyChecked = true
					return false, nil
				},
				diagnose: func(context.Context) string {
					diagnosed = true
					return "false proxy diagnosis"
				},
			}
			answer, err := g.Address(context.Background(), 100*time.Millisecond)
			if err != nil {
				t.Fatal(err)
			}
			if !answer.Programmed() || !answer.ClassInstalled || !answer.Ready() {
				t.Fatalf("answer = %+v, want the controller's Programmed readiness", answer)
			}
			if answer.ProxyReady || answer.ProxyState != "" {
				t.Fatalf("answer = %+v, want no proxy rollout gate or diagnosis", answer)
			}
			if got := answer.ReadySource(); got != "" {
				t.Fatalf("ReadySource() = %q, want none for a class-installed Gateway", got)
			}
			if proxyChecked || diagnosed {
				t.Fatalf("proxy check/diagnosis ran for a class-installed Gateway (proxyCheck=%t diagnose=%t)", proxyChecked, diagnosed)
			}
		})
	}
}

// A class-installed Gateway that times out keeps the controller's reason and does not
// run the box-installed proxy diagnosis against a layout box does not own.
func TestClassInstalledGatewayTimeoutSkipsTheBoxProxyDiagnosis(t *testing.T) {
	diagnosed := false
	g := &Gateway{
		reader: &fakeReader{answers: []GatewayAnswer{{
			Address: "10.0.0.50", Status: "False", Reason: gatewayNoResources, Message: "Envoy replicas unavailable",
		}}},
		Poll: time.Millisecond,
		envoyOwned: func(context.Context) (bool, error) {
			return false, nil
		},
		diagnose: func(context.Context) string {
			diagnosed = true
			return "false proxy diagnosis"
		},
	}
	answer, err := g.Address(context.Background(), 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Ready() || !answer.ClassInstalled || answer.Programmed() {
		t.Fatalf("answer = %+v, want the controller's NoResources refusal", answer)
	}
	if answer.ProxyState != "" || diagnosed {
		t.Fatalf("proxy diagnosis ran for a class-installed Gateway: state=%q diagnosed=%t", answer.ProxyState, diagnosed)
	}
}

// Diagnostics run after the wait deadline; a stalled API or log stream must not hold
// Address, and so box bootstrap, open after its timeout.
func TestGatewayDiagnosisIsBoundedByTheWaitTimeout(t *testing.T) {
	reader := &fakeReader{answers: []GatewayAnswer{{
		Address: "10.0.0.50",
		Status:  "False",
		Reason:  gatewayNoResources,
		Message: "Envoy replicas unavailable",
	}}}
	g := &Gateway{
		reader:     reader,
		Poll:       time.Millisecond,
		proxyCheck: func(context.Context) (bool, error) { return false, nil },
		diagnose: func(ctx context.Context) string {
			<-ctx.Done()
			return "diagnosis cut short"
		},
	}
	type result struct {
		answer GatewayAnswer
		err    error
	}
	done := make(chan result, 1)
	go func() {
		answer, err := g.Address(context.Background(), 20*time.Millisecond)
		done <- result{answer, err}
	}()
	select {
	case got := <-done:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.answer.ProxyState != "diagnosis cut short" {
			t.Fatalf("proxy state = %q, want the bounded diagnosis", got.answer.ProxyState)
		}
	case <-time.After(300 * time.Millisecond):
		t.Fatal("Address did not return: diagnosis ignored the wait deadline")
	}
}

// A terminating Deployment from a previous rollout must not satisfy the proxy
// fallback while the current proxy has no available replica.
func TestProxyFallbackIgnoresATerminatingDeployment(t *testing.T) {
	labels := proxyLabels()
	one := int32(1)
	now := metav1.Now()
	old := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "envoy-old", Namespace: EnvoyGatewayNamespace, Labels: labels,
			Generation: 1, DeletionTimestamp: &now,
		},
		Spec: appsv1.DeploymentSpec{Replicas: &one},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1, UpdatedReplicas: 1, Replicas: 1, AvailableReplicas: 1,
		},
	}
	current := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "envoy-current", Namespace: EnvoyGatewayNamespace, Labels: labels,
			Generation: 2,
		},
		Spec: appsv1.DeploymentSpec{Replicas: &one},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 2, UpdatedReplicas: 0, Replicas: 1, AvailableReplicas: 0,
		},
	}
	g := &Gateway{
		reader: &fakeReader{answers: []GatewayAnswer{{
			Address: "10.0.0.50", Status: "False", Reason: gatewayNoResources, Message: "Envoy replicas unavailable",
		}}},
		Poll: 5 * time.Millisecond,
		k:    &Kubernetes{cs: fake.NewSimpleClientset(old, current)},
	}
	answer, err := g.Address(context.Background(), 25*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Ready() || answer.ProxyReady || answer.Programmed() {
		t.Fatalf("Gateway accepted a terminating Deployment as ready: %+v", answer)
	}
	if answer.Reason != gatewayNoResources || answer.Status != "False" {
		t.Fatalf("controller condition changed: %+v", answer)
	}
}

// An old complete Deployment must not satisfy the fallback while the current proxy
// DaemonSet is still unready.
func TestProxyFallbackRequiresEveryNonTerminatingProxyWorkloadComplete(t *testing.T) {
	labels := proxyLabels()
	one := int32(1)
	old := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "envoy-old", Namespace: EnvoyGatewayNamespace, Labels: labels, Generation: 1,
		},
		Spec: appsv1.DeploymentSpec{Replicas: &one},
		Status: appsv1.DeploymentStatus{
			ObservedGeneration: 1, UpdatedReplicas: 1, Replicas: 1, AvailableReplicas: 1,
		},
	}
	current := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "envoy-current", Namespace: EnvoyGatewayNamespace, Labels: labels, Generation: 1,
		},
		Status: appsv1.DaemonSetStatus{
			ObservedGeneration: 1, DesiredNumberScheduled: 1, UpdatedNumberScheduled: 0,
			NumberAvailable: 0, NumberUnavailable: 1,
		},
	}
	g := &Gateway{
		reader: &fakeReader{answers: []GatewayAnswer{{
			Address: "10.0.0.50", Status: "False", Reason: gatewayNoResources, Message: "Envoy replicas unavailable",
		}}},
		Poll: 5 * time.Millisecond,
		k:    &Kubernetes{cs: fake.NewSimpleClientset(old, current)},
	}
	answer, err := g.Address(context.Background(), 20*time.Millisecond)
	if err != nil {
		t.Fatal(err)
	}
	if answer.Ready() || answer.ProxyReady {
		t.Fatalf("Gateway accepted an old Deployment while the current DaemonSet is unready: %+v", answer)
	}
}

// A stalled proxy-workload read is cancelled at the wait bound instead of holding
// Address open.
func TestGatewayAddressIsBoundedWhenTheProxyReadStalls(t *testing.T) {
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
	g := &Gateway{
		reader: &fakeReader{answers: []GatewayAnswer{{
			Address: "10.0.0.50", Status: "False", Reason: gatewayNoResources, Message: "Envoy replicas unavailable",
		}}},
		Poll: 5 * time.Millisecond,
		k:    &Kubernetes{cs: cs},
	}
	type result struct {
		answer GatewayAnswer
		err    error
	}
	done := make(chan result, 1)
	start := time.Now()
	go func() {
		answer, err := g.Address(context.Background(), 40*time.Millisecond)
		done <- result{answer, err}
	}()
	select {
	case got := <-done:
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Fatalf("Address took %s with a 40ms timeout", elapsed)
		}
		if got.err != nil {
			t.Fatal(got.err)
		}
		if got.answer.Ready() || got.answer.ProxyReady {
			t.Fatalf("stalled proxy read accepted the Gateway: %+v", got.answer)
		}
	case <-time.After(500 * time.Millisecond):
		t.Fatal("Address blocked past its timeout on a stalled proxy read")
	}
}

// Envoy Gateway supports a DaemonSet proxy provider as well as a Deployment; a
// complete DaemonSet rollout satisfies the fallback.
func TestProxyAvailableAcceptsARolledOutDaemonSet(t *testing.T) {
	ds := &appsv1.DaemonSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "envoy-ds", Namespace: EnvoyGatewayNamespace, Labels: proxyLabels(), Generation: 1,
		},
		Status: appsv1.DaemonSetStatus{
			ObservedGeneration: 1, DesiredNumberScheduled: 2, UpdatedNumberScheduled: 2,
			NumberAvailable: 2, NumberUnavailable: 0,
		},
	}
	g := &Gateway{k: &Kubernetes{cs: fake.NewSimpleClientset(ds)}}
	ready, err := g.proxyAvailable(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !ready {
		t.Fatal("proxyAvailable = false for a fully rolled out DaemonSet")
	}
	ds.Status.NumberAvailable = 1
	ds.Status.NumberUnavailable = 1
	g.k.cs = fake.NewSimpleClientset(ds)
	if ready, err := g.proxyAvailable(context.Background()); err != nil || ready {
		t.Fatalf("proxyAvailable = %t, %v for a partial DaemonSet rollout, want false", ready, err)
	}
}

// When no proxy pod exists, the diagnosis still finds the proxy ReplicaSet's warning
// and ignores unrelated workloads' warnings in the same namespace.
func TestProxyDiagnosisFindsTheProxyWorkloadWarning(t *testing.T) {
	deployment := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{
			Name: "s5n-gateway-s5n", Namespace: EnvoyGatewayNamespace, Labels: proxyLabels(), Generation: 1,
		},
	}
	rs := &appsv1.ReplicaSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "s5n-gateway-s5n-abc", Namespace: EnvoyGatewayNamespace, Labels: proxyLabels(),
		},
	}
	proxyEvent := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: "rs-fail", Namespace: EnvoyGatewayNamespace},
		Type:       corev1.EventTypeWarning,
		Message:    `Error creating: pods "envoy-" is forbidden: exceeded quota`,
		InvolvedObject: corev1.ObjectReference{
			Kind: "ReplicaSet", Name: "s5n-gateway-s5n-abc", Namespace: EnvoyGatewayNamespace,
		},
		LastTimestamp: metav1.NewTime(time.Now().Add(-time.Minute)),
	}
	unrelated := &corev1.Event{
		ObjectMeta: metav1.ObjectMeta{Name: "other-fail", Namespace: EnvoyGatewayNamespace},
		Type:       corev1.EventTypeWarning,
		Message:    "controller deployment warning",
		InvolvedObject: corev1.ObjectReference{
			Kind: "Deployment", Name: "envoy-gateway", Namespace: EnvoyGatewayNamespace,
		},
		LastTimestamp: metav1.NewTime(time.Now()),
	}
	g := &Gateway{k: &Kubernetes{cs: fake.NewSimpleClientset(deployment, rs, proxyEvent, unrelated)}}
	got := g.proxyDiagnosis(context.Background())
	if !strings.Contains(got, "exceeded quota") {
		t.Fatalf("diagnosis = %q, want the proxy ReplicaSet's warning", got)
	}
	if strings.Contains(got, "controller deployment warning") {
		t.Fatalf("diagnosis = %q, includes an unrelated deployment warning", got)
	}
}
