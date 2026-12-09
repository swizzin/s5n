package kube

import (
	"context"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"
)

// slowReviewer is a cluster that takes real time per question and counts how many
// it is answering at once.
type slowReviewer struct {
	mu       sync.Mutex
	inFlight int
	max      int
	asked    []Access
}

func (s *slowReviewer) Allowed(_ context.Context, a Access) (bool, error) {
	s.mu.Lock()
	s.inFlight++
	if s.inFlight > s.max {
		s.max = s.inFlight
	}
	s.asked = append(s.asked, a)
	s.mu.Unlock()
	time.Sleep(20 * time.Millisecond)
	s.mu.Lock()
	s.inFlight--
	s.mu.Unlock()
	return a.Resource != "clusterroles", nil
}

func (s *slowReviewer) peak() (int, []Access) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.max, append([]Access(nil), s.asked...)
}

// Denied is a read: one question at a time spends a slow API's latency once per
// object, and a user waiting for a prompt pays it all. The denials must still come
// back in the order asked, because that order is the refusal's sentence.
func TestDeniedAsksConcurrentlyAndKeepsTheOrder(t *testing.T) {
	access := platformSizedAccess()
	for i := range access {
		access[i].What = access[i].Resource
	}
	r := &slowReviewer{}
	start := time.Now()
	denied, err := Denied(context.Background(), r, access)
	took := time.Since(start)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"create clusterroles", "patch clusterroles"}
	if strings.Join(denied, ", ") != strings.Join(want, ", ") {
		t.Fatalf("denials = %q, want %q", strings.Join(denied, ", "), strings.Join(want, ", "))
	}
	// 56 questions at 20ms each are 1.1s one at a time; asked together they are a
	// few rounds of that.
	if took > 500*time.Millisecond {
		t.Fatalf("Denied asked 56 questions in %s: they are not going out together", took)
	}
	if peak, _ := r.peak(); peak < 2 {
		t.Fatalf("the review was asked %d question at a time, want several", peak)
	}
}

// An error is the first question's, in the order asked, whatever order the answers
// arrive in: a refusal that depends on scheduling is not a refusal a test can pin.
func TestDeniedReportsTheFirstErrorInOrder(t *testing.T) {
	r := &errorReviewer{fail: "gatewayclasses"}
	_, err := Denied(context.Background(), r, []Access{
		{Verb: VerbCreate, Resource: "namespaces"},
		{Verb: VerbCreate, Group: "gateway.networking.k8s.io", Resource: "gatewayclasses"},
		{Verb: VerbCreate, Group: "metallb.io", Resource: "ipaddresspools"},
	})
	if err == nil || !strings.Contains(err.Error(), "gatewayclasses") {
		t.Fatalf("err = %v, want the first failing question", err)
	}
}

type errorReviewer struct{ fail string }

func (e *errorReviewer) Allowed(_ context.Context, a Access) (bool, error) {
	if a.Resource == e.fail {
		return false, fmt.Errorf("asking about %s: connection refused", a.Resource)
	}
	return true, nil
}
