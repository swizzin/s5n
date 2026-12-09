package bootstrap

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/fetch"
)

// kubeconfigFixtureToken is a token kubeconfig for the read-only prober, served over
// TLS in the auth tests: clientcmd sends no credentials to a plain http server.
func kubeconfigFixtureToken(t *testing.T, server string) []byte {
	t.Helper()
	return []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- cluster:
    insecure-skip-tls-verify: true
    server: %s
  name: my-cluster
contexts:
- context:
    cluster: my-cluster
    user: my-user
  name: my-context
current-context: my-context
users:
- name: my-user
  user:
    token: abc123
`, server))
}

// kubeconfigWithUser writes the same shape with the user block a test needs; TLS
// verification is skipped so an httptest server needs no CA.
func kubeconfigWithUser(server, userBody string) []byte {
	return []byte(fmt.Sprintf(`apiVersion: v1
kind: Config
clusters:
- cluster:
    insecure-skip-tls-verify: true
    server: %s
  name: my-cluster
contexts:
- context:
    cluster: my-cluster
    user: my-user
  name: my-context
current-context: my-context
users:
- name: my-user
  user:
%s
`, server, userBody))
}

func TestIsLoopback(t *testing.T) {
	cases := []struct {
		host string
		want bool
	}{
		{"127.0.0.1", true},
		{"::1", true},
		{"localhost", true},
		{"localhost.localdomain", true},
		{"[::1]", true},
		{"10.0.0.5", false},
		{"192.168.1.10", false},
		{"203.0.113.1", false},
		{"example.com", false},
		{"8.8.8.8", false},
	}
	for _, tc := range cases {
		if got := isLoopback(tc.host); got != tc.want {
			t.Errorf("isLoopback(%q) = %v, want %v", tc.host, got, tc.want)
		}
	}
}

func TestHTTPProberLocalOnlySkipsRemote(t *testing.T) {
	p, err := NewHTTPProber(kubeconfigFixtureToken(t, "https://203.0.113.1:6443"), true)
	if err != nil {
		t.Fatalf("NewHTTPProber: %v", err)
	}
	_, err = p.Version(context.Background())
	if !errors.Is(err, ErrRemoteCluster) {
		t.Fatalf("Version err = %v, want ErrRemoteCluster", err)
	}
	if err := p.CanAdmin(context.Background()); !errors.Is(err, ErrRemoteCluster) {
		t.Fatalf("CanAdmin err = %v, want ErrRemoteCluster", err)
	}
}

func TestHTTPProberSendsBearerToken(t *testing.T) {
	const token = "abc123"
	want := "Bearer " + token
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != want {
			if got != "" {
				t.Errorf("Authorization = %q, want %q", got, want)
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"gitVersion":"v1.37.2+k0s.1"}`))
	})
	mux.HandleFunc("/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != want {
			if got != "" {
				t.Errorf("SSAR Authorization = %q, want %q", got, want)
			}
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
	})
	srv := httptest.NewTLSServer(mux)
	defer srv.Close()

	// The same server answers 401 without the header: the failure being fixed.
	raw := &http.Client{Transport: &http.Transport{TLSClientConfig: &tls.Config{InsecureSkipVerify: true}}}
	resp, err := raw.Get(srv.URL + "/version")
	if err != nil {
		t.Fatalf("unauthenticated GET: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("request without the header = %d, want 401", resp.StatusCode)
	}

	p, err := NewHTTPProber(kubeconfigFixtureToken(t, srv.URL), false)
	if err != nil {
		t.Fatalf("NewHTTPProber: %v", err)
	}
	ctx := context.Background()
	if _, err := p.Version(ctx); err != nil {
		t.Fatalf("Version with a token kubeconfig: %v", err)
	}
	if err := p.CanAdmin(ctx); err != nil {
		t.Fatalf("CanAdmin with a token kubeconfig: %v", err)
	}
}

func TestHTTPProberSendsClientCertAndToken(t *testing.T) {
	const token = "abc123"
	certPEM, keyPEM := selfSignedCert(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer "+token {
			t.Errorf("Authorization = %q, want %q", got, "Bearer "+token)
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.TLS == nil || len(r.TLS.PeerCertificates) == 0 {
			t.Error("the request carried no client certificate")
			http.Error(w, "no client certificate", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"gitVersion":"v1.37.2+k0s.1"}`))
	})
	srv := httptest.NewUnstartedServer(mux)
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAnyClientCert}
	srv.StartTLS()
	defer srv.Close()

	body := fmt.Sprintf("    client-certificate-data: %s\n    client-key-data: %s\n    token: %s\n",
		base64.StdEncoding.EncodeToString(certPEM),
		base64.StdEncoding.EncodeToString(keyPEM),
		token)
	p, err := NewHTTPProber(kubeconfigWithUser(srv.URL, body), false)
	if err != nil {
		t.Fatalf("NewHTTPProber: %v", err)
	}
	if _, err := p.Version(context.Background()); err != nil {
		t.Fatalf("Version with a client certificate and a token: %v", err)
	}
}

func TestHTTPProberReadsTokenFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("file-token\n"), 0o600); err != nil {
		t.Fatalf("write token file: %v", err)
	}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer file-token" {
			t.Errorf("Authorization = %q, want %q", got, "Bearer file-token")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"gitVersion":"v1.37.2+k0s.1"}`))
	}))
	defer srv.Close()

	p, err := NewHTTPProber(kubeconfigWithUser(srv.URL, "    tokenFile: "+path+"\n"), false)
	if err != nil {
		t.Fatalf("NewHTTPProber: %v", err)
	}
	if _, err := p.Version(context.Background()); err != nil {
		t.Fatalf("Version with a tokenFile kubeconfig: %v", err)
	}
}

// writeExecCredScript writes a stand-in exec plugin: it records that it ran, then
// prints a v1beta1 ExecCredential with a fixed token. Only client-go may run it.
func writeExecCredScript(t *testing.T, marker string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "cred.sh")
	script := fmt.Sprintf(`#!/bin/sh
: > %q
printf '%%s\n' '{"apiVersion":"client.authentication.k8s.io/v1beta1","kind":"ExecCredential","status":{"token":"exec-token"}}'
`, marker)
	if err := os.WriteFile(path, []byte(script), 0o755); err != nil {
		t.Fatalf("write exec credential script: %v", err)
	}
	return path
}

func execKubeconfigWithUser(server, script string) []byte {
	return kubeconfigWithUser(server, "    exec:\n      apiVersion: client.authentication.k8s.io/v1beta1\n      command: "+script+"\n      interactiveMode: Never\n")
}

func TestHTTPProberRunsExecCredentialPluginForLocalServer(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	script := writeExecCredScript(t, marker)
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.Header.Get("Authorization"); got != "Bearer exec-token" {
			t.Errorf("Authorization = %q, want %q", got, "Bearer exec-token")
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		_, _ = w.Write([]byte(`{"gitVersion":"v1.37.2+k0s.1"}`))
	}))
	defer srv.Close()

	p, err := NewHTTPProber(execKubeconfigWithUser(srv.URL, script), true)
	if err != nil {
		t.Fatalf("NewHTTPProber with an exec credential plugin: %v", err)
	}
	if _, err := p.Version(context.Background()); err != nil {
		t.Fatalf("Version with an exec credential plugin: %v", err)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("the exec credential plugin did not run: %v", err)
	}
}

func TestHTTPProberLocalOnlyNeverRunsExecPluginForRemote(t *testing.T) {
	marker := filepath.Join(t.TempDir(), "ran")
	script := writeExecCredScript(t, marker)
	p, err := NewHTTPProber(execKubeconfigWithUser("https://10.0.0.1:6443", script), true)
	if err != nil {
		t.Fatalf("NewHTTPProber: %v", err)
	}
	if _, err := p.Version(context.Background()); !errors.Is(err, ErrRemoteCluster) {
		t.Fatalf("Version = %v, want ErrRemoteCluster", err)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("the exec credential plugin ran for a remote host (marker stat: %v)", err)
	}
}

func TestHTTPProberCheckLocal(t *testing.T) {
	local := []string{
		"https://[::1]:6443",
		"https://[::1]",
		"https://127.0.0.1:6443",
		"https://localhost:6443",
	}
	for _, server := range local {
		p := &HTTPProber{baseURL: server, localOnly: true}
		if err := p.checkLocal(); err != nil {
			t.Errorf("checkLocal(%q) = %v, want local", server, err)
		}
	}

	// A kubeadm admin.conf names the node's own address; the list is injected, so this
	// does not depend on the machine.
	onMachine := fakeAddrs("192.0.2.10", "2001:db8::5")
	for _, server := range []string{
		"https://192.0.2.10:6443",
		"https://[2001:db8::5]:6443",
	} {
		p := &HTTPProber{baseURL: server, localOnly: true, localAddrs: onMachine}
		if err := p.checkLocal(); err != nil {
			t.Errorf("checkLocal(%q) = %v, want local (an address on this machine)", server, err)
		}
	}

	remote := []string{
		"https://10.0.0.1:6443",
		"https://example.com:6443",
		"https://[2001:db8::1]:6443",
		"https://192.0.2.11:6443",
		"https://[2001:db8::6]:6443",
	}
	for _, server := range remote {
		p := &HTTPProber{baseURL: server, localOnly: true, localAddrs: onMachine}
		if err := p.checkLocal(); !errors.Is(err, ErrRemoteCluster) {
			t.Errorf("checkLocal(%q) = %v, want ErrRemoteCluster", server, err)
		}
	}

	// A hostname is never local: proving it would take a DNS lookup, which this guard
	// must not make.
	p := &HTTPProber{baseURL: "https://node.example.com:6443", localOnly: true, localAddrs: onMachine}
	if err := p.checkLocal(); !errors.Is(err, ErrRemoteCluster) {
		t.Errorf("checkLocal(a hostname) = %v, want ErrRemoteCluster", err)
	}

	// An unreadable address list proves nothing, so it refuses.
	failing := func() ([]net.IP, error) { return nil, errors.New("no interfaces") }
	p = &HTTPProber{baseURL: "https://192.0.2.10:6443", localOnly: true, localAddrs: failing}
	if err := p.checkLocal(); !errors.Is(err, ErrRemoteCluster) {
		t.Errorf("checkLocal with an unreadable address list = %v, want ErrRemoteCluster", err)
	}
}

// fakeAddrs is the injected lookup: these are the machine's addresses.
func fakeAddrs(ips ...string) func() ([]net.IP, error) {
	return func() ([]net.IP, error) {
		out := make([]net.IP, 0, len(ips))
		for _, s := range ips {
			out = append(out, net.ParseIP(s))
		}
		return out, nil
	}
}

// The tests above inject the list, so prove the real lookup finds this host's
// loopback: a broken interfaceAddrs would pass every fake case and make a local
// cluster look remote.
func TestInterfaceAddrsIncludesLoopback(t *testing.T) {
	addrs, err := interfaceAddrs()
	if err != nil {
		t.Fatalf("interfaceAddrs: %v", err)
	}
	for _, a := range addrs {
		if a.IsLoopback() {
			return
		}
	}
	t.Fatalf("interfaceAddrs = %v, want this host's loopback address", addrs)
}

// dialTo delivers every connection to srv, whatever host is named, so a test proves
// what the guard decided: a call let through reaches the counting server.
func dialTo(srv *httptest.Server) *http.Client {
	return &http.Client{Transport: &http.Transport{
		DialContext: func(ctx context.Context, network, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, network, srv.Listener.Addr().String())
		},
	}}
}

// The local kubeadm case end to end: the kubeconfig names 192.0.2.10, an address
// this fake host holds, and the request goes through.
func TestHTTPProberLocalOnlyAcceptsAnAddressOnThisMachine(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"gitVersion":"v1.37.2+kubeadm.1"}`))
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse test server URL: %v", err)
	}
	server := "http://192.0.2.10:" + u.Port()
	p, err := NewHTTPProber(kubeconfigFixtureToken(t, server), true)
	if err != nil {
		t.Fatalf("NewHTTPProber: %v", err)
	}
	hp := p.(*HTTPProber)
	hp.localAddrs = fakeAddrs("192.0.2.10")
	hp.client = dialTo(srv)
	if _, err := p.Version(context.Background()); err != nil {
		t.Fatalf("Version against an address on this machine: %v", err)
	}
	if got := requests.Load(); got != 1 {
		t.Fatalf("requests = %d, want 1", got)
	}
}

// A refused hostname reaches no server at all: zero requests, though the client
// would have delivered them.
func TestHTTPProberLocalOnlyRefusesBeforeAnyRequest(t *testing.T) {
	var requests atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = w.Write([]byte(`{"gitVersion":"v1.37.2+kubeadm.1"}`))
	}))
	defer srv.Close()
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatalf("parse test server URL: %v", err)
	}
	server := "http://node.example.com:" + u.Port()
	p, err := NewHTTPProber(kubeconfigFixtureToken(t, server), true)
	if err != nil {
		t.Fatalf("NewHTTPProber: %v", err)
	}
	hp := p.(*HTTPProber)
	hp.localAddrs = fakeAddrs("192.0.2.10")
	hp.client = dialTo(srv)

	ctx := context.Background()
	if _, err := p.Version(ctx); !errors.Is(err, ErrRemoteCluster) {
		t.Fatalf("Version = %v, want ErrRemoteCluster", err)
	}
	if err := p.CanAdmin(ctx); !errors.Is(err, ErrRemoteCluster) {
		t.Fatalf("CanAdmin = %v, want ErrRemoteCluster", err)
	}
	if _, err := p.Describe(ctx); !errors.Is(err, ErrRemoteCluster) {
		t.Fatalf("Describe = %v, want ErrRemoteCluster", err)
	}
	if _, err := p.Platform(ctx); !errors.Is(err, ErrRemoteCluster) {
		t.Fatalf("Platform = %v, want ErrRemoteCluster", err)
	}
	if got := requests.Load(); got != 0 {
		t.Fatalf("requests = %d, want 0: a refused server was contacted", got)
	}
}

// soonAfterRestart is the answer a k0s restart leaves behind for a moment: the
// apiserver serves, /readyz passes, and a LIST of a resource whose watch cache is
// still filling is refused with 429 (pkg/storage/cacher/cacher.go:768 at v0.37.2).
const soonAfterRestart = `{"kind":"Status","apiVersion":"v1","status":"Failure","message":"storage is (re)initializing","reason":"TooManyRequests","details":{"retryAfterSeconds":1},"code":429}`

// A LIST refused because a watch cache is warming is answered by asking again: the
// platform gate runs a moment after the hop's readiness wait returns, and /readyz does
// not carry the caches' own readiness.
func TestHTTPProberRetriesAWatchCacheThatIsStillWarming(t *testing.T) {
	var calls atomic.Int64
	var waits []time.Duration
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/apis/gateway.networking.k8s.io/v1/gatewayclasses" {
			http.NotFound(w, r)
			return
		}
		if calls.Add(1) == 1 {
			w.Header().Set("Retry-After", "1")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = io.WriteString(w, soonAfterRestart)
			return
		}
		_, _ = io.WriteString(w, `{"items":[]}`)
	}))
	defer srv.Close()
	prober := newTestProber(t, srv.URL)
	prober.Retry = fetch.Policy{Sleep: func(_ context.Context, d time.Duration) error {
		waits = append(waits, d)
		return nil
	}}

	if _, err := prober.gatewayClasses(context.Background()); err != nil {
		t.Fatalf("a warming watch cache must be waited out: %v", err)
	}
	if got := calls.Load(); got != 2 {
		t.Errorf("requests = %d, want 2: the 429 was not asked again", got)
	}
	if len(waits) != 1 || waits[0] != time.Second {
		t.Errorf("waits = %v, want one of the server's 1s Retry-After", waits)
	}
}

// The bound is what makes the retry safe: a 429 that outlasts it fails the run with the
// API's own sentence, which is what a person acts on.
func TestHTTPProberGivesUpOnA429WithTheAPIsOwnMessage(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		w.Header().Set("Retry-After", "1")
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = io.WriteString(w, soonAfterRestart)
	}))
	defer srv.Close()
	prober := newTestProber(t, srv.URL)
	prober.Retry = instant()

	_, err := prober.Version(context.Background())
	if err == nil {
		t.Fatal("a 429 that never clears must fail the probe")
	}
	msg := err.Error()
	if !strings.Contains(msg, "kubernetes API: 429:") || !strings.Contains(msg, "storage is (re)initializing") {
		t.Errorf("error = %q, want the API's own 429 and message", msg)
	}
	if strings.Contains(msg, "fetching") {
		t.Errorf("error = %q, want the prober's sentence, not the downloader's", msg)
	}
	if got := calls.Load(); got != int64(fetch.DefaultAttempts) {
		t.Errorf("requests = %d, want %d: the retry is bounded", got, fetch.DefaultAttempts)
	}
}

// An answer no retry can fix is the answer on the first try: a refused identity or a
// missing path is not a server that is restarting.
func TestHTTPProberDoesNotRetryARefusalItCannotFix(t *testing.T) {
	var calls atomic.Int64
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		http.Error(w, "forbidden", http.StatusForbidden)
	}))
	defer srv.Close()
	prober := newTestProber(t, srv.URL)
	prober.Retry = instant()

	if _, err := prober.Version(context.Background()); err == nil {
		t.Fatal("a 403 must fail the probe")
	}
	if got := calls.Load(); got != 1 {
		t.Errorf("requests = %d, want 1: a 403 was asked again", got)
	}
}

// newTestProber builds the HTTP prober over a plain httptest server, which needs no TLS
// because clientcmd sends a token to any server it is given.
func newTestProber(t *testing.T, server string) *HTTPProber {
	t.Helper()
	p, err := NewHTTPProber(kubeconfigFixtureToken(t, server), false)
	if err != nil {
		t.Fatalf("NewHTTPProber: %v", err)
	}
	prober, ok := p.(*HTTPProber)
	if !ok {
		t.Fatalf("NewHTTPProber returned %T, want *HTTPProber", p)
	}
	return prober
}

func TestHTTPProberAgainstLoopbackServer(t *testing.T) {
	mux := http.NewServeMux()
	mux.HandleFunc("/version", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"gitVersion":"v1.37.2+k0s.1"}`))
	})
	mux.HandleFunc("/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"status":{"allowed":true}}`))
	})
	mux.HandleFunc("/api/v1/nodes", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = w.Write([]byte(`{"items":[{"metadata":{"labels":{"kubernetes.io/hostname":"n1"}}},{"metadata":{"labels":{"kubernetes.io/hostname":"n2"}}}]}`))
	})
	mux.HandleFunc("/api/v1/namespaces/kube-system/configmaps/kubeadm-config", func(w http.ResponseWriter, _ *http.Request) {
		http.NotFound(w, nil)
	})
	srv := httptest.NewServer(mux)
	defer srv.Close()

	p, err := NewHTTPProber(kubeconfigFixtureToken(t, srv.URL), true)
	if err != nil {
		t.Fatalf("NewHTTPProber: %v", err)
	}
	ctx := context.Background()

	v, err := p.Version(ctx)
	if err != nil {
		t.Fatalf("Version: %v", err)
	}
	if v.GitVersion != "v1.37.2+k0s.1" {
		t.Errorf("gitVersion = %q", v.GitVersion)
	}
	if err := p.CanAdmin(ctx); err != nil {
		t.Errorf("CanAdmin: %v", err)
	}
	cl, err := p.Describe(ctx)
	if err != nil {
		t.Fatalf("Describe: %v", err)
	}
	if cl.Nodes != 2 {
		t.Errorf("nodes = %d, want 2", cl.Nodes)
	}
	if cl.HasKubeadmConfig {
		t.Errorf("kubeadm-config should be absent")
	}
	if !reflect.DeepEqual(cl.NodeLabels, map[string]string{"kubernetes.io/hostname": "n1"}) {
		t.Errorf("node labels = %v", cl.NodeLabels)
	}
}

// selfSignedCert is a throwaway ECDSA certificate for the client-certificate test.
func selfSignedCert(t *testing.T) (certPEM, keyPEM []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatalf("generate key: %v", err)
	}
	tmpl := x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: "test"},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, &tmpl, &tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatalf("create certificate: %v", err)
	}
	certPEM = pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	kb, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatalf("marshal key: %v", err)
	}
	keyPEM = pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kb})
	return certPEM, keyPEM
}

// Contexts without a current-context get what is missing, not clientcmd's "no
// configuration has been provided": box never picks a context.
func TestNewHTTPProberNoCurrentContext(t *testing.T) {
	kc := []byte(`apiVersion: v1
kind: Config
clusters:
- name: c
  cluster:
    server: https://127.0.0.1:6443
contexts:
- name: only
  context:
    cluster: c
    user: u
users:
- name: u
  user:
    token: t
`)
	_, err := NewHTTPProber(kc, false)
	if err == nil || !strings.Contains(err.Error(), "no current-context") {
		t.Fatalf("err = %v, want a no-current-context refusal", err)
	}
}
