package main

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

// loginServer is a login's discovery endpoint: it answers status to the first failures
// requests, then the document, naming its own address unless issuer names another.
func loginServer(t *testing.T, issuer func() string, failures int32, status int) (*httptest.Server, *int32) {
	t.Helper()
	var requests int32
	var srv *httptest.Server
	srv = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != oidcDiscoveryPath {
			http.NotFound(w, r)
			return
		}
		if atomic.AddInt32(&requests, 1) <= failures {
			w.WriteHeader(status)
			return
		}
		name := srv.URL
		if issuer != nil {
			name = issuer()
		}
		_ = json.NewEncoder(w).Encode(map[string]string{"issuer": name})
	}))
	t.Cleanup(srv.Close)
	return srv, &requests
}

// waitLoginFile is one wait's message file in a directory of its own.
func waitLoginFile(t *testing.T) string {
	t.Helper()
	return filepath.Join(t.TempDir(), "termination-log")
}

// mustNotExist: a login that answered leaves no message for the pod.
func mustNotExist(t *testing.T, path string) {
	t.Helper()
	if _, err := os.Stat(path); err == nil {
		t.Fatalf("%s was written, and a login that answered leaves no message", path)
	}
}

// TestWaitLoginAnswersAtOnce: the login is there, so nothing waits and nothing is left for
// the pod: a boot with no fault is not slowed down.
func TestWaitLoginAnswersAtOnce(t *testing.T) {
	message := waitLoginFile(t)
	srv, requests := loginServer(t, nil, 0, http.StatusServiceUnavailable)
	var out, errOut bytes.Buffer
	started := time.Now()
	err := waitLogin([]string{"--issuer=" + srv.URL, "--for=5s", "--message-file=" + message},
		&out, &errOut, srv.Client(), time.Millisecond)
	if err != nil {
		t.Fatalf("waitLogin: %v", err)
	}
	if took := time.Since(started); took > time.Second {
		t.Fatalf("an answered login took %s: the first ask must decide", took)
	}
	if got := atomic.LoadInt32(requests); got != 1 {
		t.Fatalf("the login was asked %d times, want one", got)
	}
	if want := "the login at " + srv.URL + " answers"; !strings.Contains(out.String(), want) {
		t.Fatalf("the success line is not %q: %q", want, out.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("a wait that succeeded wrote to stderr: %q", errOut.String())
	}
	mustNotExist(t, message)
}

// TestWaitLoginRetries: the Gateway is up before the login answers through it, which is the
// reboot this exists for: a status that is not 200 is asked again, not fatal.
func TestWaitLoginRetries(t *testing.T) {
	srv, requests := loginServer(t, nil, 2, http.StatusServiceUnavailable)
	message := waitLoginFile(t)
	var out, errOut bytes.Buffer
	err := waitLogin([]string{"--issuer=" + srv.URL, "--for=5s", "--message-file=" + message},
		&out, &errOut, srv.Client(), time.Millisecond)
	if err != nil {
		t.Fatalf("waitLogin: %v", err)
	}
	if got := atomic.LoadInt32(requests); got != 3 {
		t.Fatalf("the login was asked %d times, want three: two failures, then the answer", got)
	}
	if !strings.Contains(out.String(), "answers") {
		t.Fatalf("the wait did not report the login answering: %q", out.String())
	}
	mustNotExist(t, message)
}

// TestWaitLoginGivesUpWithTheReason: the login never answers, so the app starts anyway and
// the pod carries one line naming the status the wait last met.
func TestWaitLoginGivesUpWithTheReason(t *testing.T) {
	srv, _ := loginServer(t, nil, 1<<30, http.StatusServiceUnavailable)
	message := waitLoginFile(t)
	var out, errOut bytes.Buffer
	err := waitLogin([]string{"--issuer=" + srv.URL, "--for=20ms", "--message-file=" + message},
		&out, &errOut, srv.Client(), 5*time.Millisecond)
	if err != nil {
		t.Fatalf("a wait that ran out returned %v, and the app must start anyway", err)
	}
	written, err := os.ReadFile(message)
	if err != nil {
		t.Fatalf("read the message file: %v", err)
	}
	want := "the login at " + srv.URL + " did not answer in 20ms: status 503"
	line := strings.TrimSpace(string(written))
	if line != want {
		t.Fatalf("the message is %q, want %q", line, want)
	}
	if out.String() != line+"\n" {
		t.Fatalf("stdout is %q, want the same one line", out.String())
	}
	if errOut.Len() != 0 {
		t.Fatalf("a normal timeout wrote to stderr: %q", errOut.String())
	}
}

// TestWaitLoginNamesBothIssuers: a document for someone else is go-oidc's other refusal,
// and the line has to say which address answered.
func TestWaitLoginNamesBothIssuers(t *testing.T) {
	const other = "https://other.example.com/auth"
	srv, _ := loginServer(t, func() string { return other }, 0, http.StatusServiceUnavailable)
	message := waitLoginFile(t)
	var out, errOut bytes.Buffer
	if err := waitLogin([]string{"--issuer=" + srv.URL, "--for=10ms", "--message-file=" + message},
		&out, &errOut, srv.Client(), 5*time.Millisecond); err != nil {
		t.Fatalf("waitLogin: %v", err)
	}
	written, err := os.ReadFile(message)
	if err != nil {
		t.Fatalf("read the message file: %v", err)
	}
	for _, want := range []string{srv.URL, other} {
		if !strings.Contains(string(written), want) {
			t.Fatalf("the message %q does not name %s", written, want)
		}
	}
}

// TestWaitLoginReportsACertificateError: a box whose root is not in the pod's pool is the
// one refusal a person can fix, so the line names it rather than a bare timeout.
func TestWaitLoginReportsACertificateError(t *testing.T) {
	srv, _ := loginServer(t, nil, 0, http.StatusOK)
	message := waitLoginFile(t)
	var out, errOut bytes.Buffer
	// A client that does not trust the server's certificate, as an empty pool would not.
	untrusting := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{Proxy: nil}}
	if err := waitLogin([]string{"--issuer=" + srv.URL, "--for=10ms", "--message-file=" + message},
		&out, &errOut, untrusting, 5*time.Millisecond); err != nil {
		t.Fatalf("waitLogin: %v", err)
	}
	written, err := os.ReadFile(message)
	if err != nil {
		t.Fatalf("read the message file: %v", err)
	}
	if !strings.Contains(string(written), "certificate") {
		t.Fatalf("the message does not name the certificate error: %q", written)
	}
}

// TestWaitLoginWithoutAnIssuer: a wait with nothing to ask is a mistyped install, not a
// login that is late.
func TestWaitLoginWithoutAnIssuer(t *testing.T) {
	var out, errOut bytes.Buffer
	err := waitLogin(nil, &out, &errOut, &http.Client{}, time.Millisecond)
	if err == nil {
		t.Fatal("a wait with no --issuer returned nil")
	}
	if !strings.Contains(err.Error(), "--issuer") {
		t.Fatalf("the refusal does not name the flag: %v", err)
	}
}

// TestWaitLoginMessageIsOneShortLine: the message is the kubelet's and box's one line, so a
// long reason is cut rather than made into a paragraph.
func TestWaitLoginMessageIsOneShortLine(t *testing.T) {
	line := loginMessage("https://box.example.com/auth", 3*time.Minute,
		`the discovery document names "`+strings.Repeat("x", 400)+`"`)
	if len(line) > loginMessageMax {
		t.Fatalf("the message is %d bytes, want at most %d", len(line), loginMessageMax)
	}
	if strings.Contains(line, "\n") {
		t.Fatalf("the message is more than one line: %q", line)
	}
	for _, want := range []string{"https://box.example.com/auth", "3m0s"} {
		if !strings.Contains(line, want) {
			t.Fatalf("the message names neither the address nor the wait: %q", line)
		}
	}
}
