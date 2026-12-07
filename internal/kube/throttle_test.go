package kube

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
)

// writeKubeconfigFor puts a kubeconfig naming one server on disk: a file read, and
// the only way Config gets a config whose transport is a test's.
func writeKubeconfigFor(t *testing.T, server string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "kubeconfig")
	data := fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: test
clusters:
- name: test
  cluster:
    server: %s
contexts:
- name: test
  context:
    cluster: test
    user: test
users:
- name: test
  user:
    token: not-a-real-token
`, server)
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// allowAll answers every SelfSubjectAccessReview at once, counting them.
func allowAll(t *testing.T) (*httptest.Server, func() int) {
	t.Helper()
	var mu sync.Mutex
	asked := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		mu.Lock()
		asked++
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		if _, err := io.WriteString(w, `{"apiVersion":"authorization.k8s.io/v1","kind":"SelfSubjectAccessReview","status":{"allowed":true}}`); err != nil {
			t.Errorf("answer a review: %v", err)
		}
	}))
	t.Cleanup(srv.Close)
	return srv, func() int {
		mu.Lock()
		defer mu.Unlock()
		return asked
	}
}

// platformSizedAccess is the number of questions internal/platform's preflight
// asks a fresh install: ten cluster-wide, then six objects in each of three
// release namespaces. This package cannot import it, so the shape is copied.
func platformSizedAccess() []Access {
	access := []Access{
		{Verb: VerbApply, Resource: "namespaces"},
		{Verb: VerbApply, Group: "apiextensions.k8s.io", Resource: "customresourcedefinitions"},
		{Verb: VerbApply, Group: "rbac.authorization.k8s.io", Resource: "clusterroles"},
		{Verb: VerbApply, Group: "rbac.authorization.k8s.io", Resource: "clusterrolebindings"},
		{Verb: VerbApply, Group: "admissionregistration.k8s.io", Resource: "validatingadmissionpolicies"},
		{Verb: VerbApply, Group: "gateway.networking.k8s.io", Resource: "gatewayclasses"},
		{Verb: VerbApply, Group: "gateway.networking.k8s.io", Resource: "gateways"},
		{Verb: VerbApply, Group: "metallb.io", Resource: "ipaddresspools"},
		{Verb: VerbApply, Group: "metallb.io", Resource: "l2advertisements"},
		{Verb: VerbApply, Group: "cert-manager.io", Resource: "clusterissuers"},
	}
	for _, ns := range []string{"envoy-gateway-system", "metallb-system", "cert-manager"} {
		for _, resource := range []string{"deployments", "daemonsets", "services", "secrets", "configmaps", "serviceaccounts"} {
			access = append(access, Access{Verb: VerbApply, Resource: resource, Namespace: ns})
		}
	}
	return access
}

// A preflight is box's whole read burst, and it happens on the one screen where the
// person just answered "yes": client-go's controller default of 5 QPS with a burst of
// 10 stretches the platform's 28 apply questions (56 reviews) into tens of seconds.
// The server here answers instantly, so what the test measures is box's own limiter.
func TestPreflightIsNotThrottledByClientGo(t *testing.T) {
	srv, asked := allowAll(t)
	cfg, err := Config(writeKubeconfigFor(t, srv.URL))
	if err != nil {
		t.Fatal(err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	start := time.Now()
	if err := Preflight(context.Background(), SSAR(cs), platformSizedAccess()); err != nil {
		t.Fatalf("Preflight = %v, want nil", err)
	}
	took := time.Since(start)
	if got := asked(); got != 56 {
		t.Fatalf("the review was asked %d times, want 56 (an apply is create and patch)", got)
	}
	if took > time.Second {
		t.Fatalf("the preflight took %s for 56 reviews of an instant server: box's own rate limit is the wait", took)
	}
}
