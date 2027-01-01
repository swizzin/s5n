package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"

	"github.com/swizzin/s5n/internal/kube"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/portforward"
	"k8s.io/client-go/transport/spdy"
)

// playbackHTTPDoer sends playback probes from the host. A probe with its own
// Authorization header cannot cross the Kubernetes API server's service proxy,
// which consumes Authorization for cluster auth; that probe is forwarded over a
// Kubernetes port-forward to the app pod, keeping its headers untouched. Every
// other probe (Emby's X-Emby-*, Plex's X-Plex-Token) goes through the service
// proxy.
type playbackHTTPDoer struct {
	base      *url.URL
	transport http.RoundTripper
	cfg       *rest.Config
	namespace string
	tunnel    playbackTunnel
	// forwardAll sends every request through a port-forward. A NetworkPolicy never sees one
	// (https://kubernetes.io/docs/reference/kubectl/generated/kubectl_port-forward/).
	forwardAll bool
	err        error

	mu      sync.Mutex
	tunnels []*probeTunnel
}

// probeTunnel is one open port-forward reused by the probe requests sharing a
// context, so a sign-in and its sessions read pay the SPDY setup once.
type probeTunnel struct {
	ctx       context.Context
	namespace string
	host      string
	port      int
	local     int
	stop      func()
	once      sync.Once
}

// playbackTunnel opens a local listener forwarded to pod:port, returning the
// local port and a stop function.
type playbackTunnel func(ctx context.Context, cfg *rest.Config, base *url.URL, namespace, pod string, port int) (int, func(), error)

// playbackProxyDoer builds the probe transport from box's kubeconfig, or a Doer
// whose calls fail with why: a probe failure fails open with a warning.
func playbackProxyDoer(kubeconfig, namespace string) *playbackHTTPDoer {
	d := &playbackHTTPDoer{namespace: namespace, tunnel: openPlaybackPortForward}
	cfg, err := kube.Config(kubeconfig)
	if err != nil {
		d.err = fmt.Errorf("playback proxy: %w", err)
		return d
	}
	base, err := url.Parse(cfg.Host)
	if err != nil || base.Scheme == "" || base.Host == "" {
		d.err = fmt.Errorf("playback proxy: kubeconfig server %q is not an address", cfg.Host)
		return d
	}
	transport, err := rest.TransportFor(cfg)
	if err != nil {
		d.err = fmt.Errorf("playback proxy: %w", err)
		return d
	}
	d.base = base
	d.cfg = cfg
	d.transport = transport
	return d
}

// Do routes one app request: an Authorization-bearing probe through a pod
// port-forward, everything else through the API server's Service proxy.
func (d *playbackHTTPDoer) Do(req *http.Request) (*http.Response, error) {
	if d.err != nil {
		return nil, d.err
	}
	if d.transport == nil || d.base == nil {
		return nil, fmt.Errorf("playback proxy: no Kubernetes client")
	}
	if d.forwardAll || req.Header.Get("Authorization") != "" {
		return d.forward(req)
	}
	target := req.URL.Host
	if target == "" {
		return nil, fmt.Errorf("playback proxy: %s names no app Service", req.URL.Path)
	}
	u := *req.URL
	u.Scheme = d.base.Scheme
	u.Host = d.base.Host
	u.Path = strings.TrimRight(d.base.Path, "/") + "/api/v1/namespaces/" + url.PathEscape(d.namespace) +
		"/services/http:" + target + "/proxy" + req.URL.Path
	u.RawPath = ""
	out := req.Clone(req.Context())
	out.URL = &u
	out.Host = d.base.Host
	resp, err := d.transport.RoundTrip(out)
	if err != nil {
		// Keep the API server's host and proxy path out of a warnable error.
		msg := err.Error()
		if proxyURL := out.URL.String(); proxyURL != "" {
			msg = strings.ReplaceAll(msg, proxyURL, req.URL.String())
		}
		return nil, fmt.Errorf("service proxy: %s", msg)
	}
	// The API server answers its own failures with a Status object whose message
	// can echo the request path, namespace and user. Turn it into a short reason
	// without passing the body on; an app's own error status is left for Probe.
	if resp.StatusCode >= 400 && strings.Contains(strings.ToLower(resp.Header.Get("Content-Type")), "json") {
		orig := resp.Body
		data, readErr := io.ReadAll(io.LimitReader(orig, 64<<10))
		if readErr != nil {
			orig.Close()
			return nil, fmt.Errorf("service proxy response: status %d", resp.StatusCode)
		}
		var status struct {
			Kind   string `json:"kind"`
			Status string `json:"status"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(data, &status) == nil && status.Kind == "Status" && status.Status == "Failure" {
			orig.Close()
			reason := strings.TrimSpace(status.Reason)
			text := fmt.Sprintf("kubernetes API service proxy refused the request: %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
			if reason != "" && !strings.EqualFold(reason, http.StatusText(resp.StatusCode)) {
				text += " (" + reason + ")"
			}
			return nil, fmt.Errorf("%s", text)
		}
		resp.Body = replayReadCloser{Reader: io.MultiReader(bytes.NewReader(data), orig), Closer: orig}
	}
	return resp, nil
}

// forward sends a probe carrying its own Authorization header through a
// port-forward to the app's pod, so the API server never sees or strips it.
func (d *playbackHTTPDoer) forward(req *http.Request) (*http.Response, error) {
	if d.tunnel == nil {
		return nil, fmt.Errorf("playback proxy: no port-forward transport")
	}
	host, portText, err := net.SplitHostPort(req.URL.Host)
	if err != nil || host == "" || portText == "" {
		return nil, fmt.Errorf("playback proxy: %s names no pod port", req.URL.Host)
	}
	port, err := strconv.Atoi(portText)
	if err != nil || port < 1 || port > 65535 {
		return nil, fmt.Errorf("playback proxy: %s names no pod port", req.URL.Host)
	}
	entry := d.tunnelFor(req.Context(), host, port)
	if entry == nil {
		localPort, stop, err := d.tunnel(req.Context(), d.cfg, d.base, d.namespace, host+"-0", port)
		if err != nil {
			return nil, err
		}
		if stop == nil {
			stop = func() {}
		}
		entry = &probeTunnel{ctx: req.Context(), namespace: d.namespace, host: host, port: port, local: localPort, stop: stop}
		d.mu.Lock()
		d.tunnels = append(d.tunnels, entry)
		d.mu.Unlock()
		if entry.ctx.Done() != nil {
			go func() {
				<-entry.ctx.Done()
				d.dropTunnel(entry)
			}()
		}
	}
	localPort := entry.local
	u := *req.URL
	u.Scheme = "http"
	u.Host = net.JoinHostPort("127.0.0.1", strconv.Itoa(localPort))
	out := req.Clone(req.Context())
	out.URL = &u
	out.Host = req.URL.Host
	// One short request over the tunnel, with keep-alives off so the tunnel can
	// close as soon as the response body is read.
	client := &http.Client{Transport: &http.Transport{Proxy: nil, DisableKeepAlives: true}}
	resp, err := client.Do(out)
	if err != nil {
		d.dropTunnel(entry)
		msg := strings.ReplaceAll(err.Error(), u.String(), req.URL.String())
		return nil, fmt.Errorf("playback port-forward: %s", msg)
	}
	return resp, nil
}

// tunnelFor returns a live tunnel already open for this context and target, or
// nil when one must be opened.
func (d *playbackHTTPDoer) tunnelFor(ctx context.Context, host string, port int) *probeTunnel {
	d.mu.Lock()
	defer d.mu.Unlock()
	for i := len(d.tunnels) - 1; i >= 0; i-- {
		t := d.tunnels[i]
		if t.ctx == ctx && t.namespace == d.namespace && t.host == host && t.port == port {
			return t
		}
	}
	return nil
}

// dropTunnel stops and forgets one tunnel, once.
func (d *playbackHTTPDoer) dropTunnel(entry *probeTunnel) {
	if entry == nil {
		return
	}
	d.mu.Lock()
	for i, t := range d.tunnels {
		if t == entry {
			d.tunnels = append(d.tunnels[:i], d.tunnels[i+1:]...)
			break
		}
	}
	d.mu.Unlock()
	entry.once.Do(entry.stop)
}

// replayReadCloser restores a peeked response body for the app client.
type replayReadCloser struct {
	io.Reader
	io.Closer
}

// openPlaybackPortForward opens a Kubernetes port-forward to pod:port on
// localhost and returns the local listener's port.
func openPlaybackPortForward(ctx context.Context, cfg *rest.Config, base *url.URL, namespace, pod string, port int) (int, func(), error) {
	u := *base
	u.Path = strings.TrimRight(base.Path, "/") + "/api/v1/namespaces/" + url.PathEscape(namespace) +
		"/pods/" + url.PathEscape(pod) + "/portforward"
	u.RawPath = ""
	u.RawQuery = ""
	roundTripper, upgrader, err := spdy.RoundTripperFor(cfg)
	if err != nil {
		return 0, nil, fmt.Errorf("playback port-forward: Kubernetes API client unavailable")
	}
	dialer := spdy.NewDialer(upgrader, &http.Client{Transport: roundTripper}, http.MethodPost, &u)
	tunnelCtx, cancel := context.WithCancel(ctx)
	ready := make(chan struct{})
	pf, err := portforward.NewOnAddressesWithContext(tunnelCtx, dialer, []string{"127.0.0.1"}, []string{"0:" + strconv.Itoa(port)}, ready, io.Discard, io.Discard)
	if err != nil {
		cancel()
		return 0, nil, fmt.Errorf("playback port-forward: cannot start tunnel")
	}
	errCh := make(chan error, 1)
	go func() { errCh <- pf.ForwardPorts() }()
	select {
	case <-ready:
	case err := <-errCh:
		cancel()
		return 0, nil, portForwardFailure(err)
	case <-tunnelCtx.Done():
		cancel()
		return 0, nil, fmt.Errorf("playback port-forward timed out")
	}
	ports, err := pf.GetPorts()
	if err != nil || len(ports) == 0 {
		cancel()
		return 0, nil, fmt.Errorf("playback port-forward: no local listener")
	}
	var once sync.Once
	stop := func() { once.Do(cancel) }
	return int(ports[0].Local), stop, nil
}

// portForwardFailure turns a Kubernetes API upgrade error into a short reason
// with no response body, namespace, user or path.
func portForwardFailure(err error) error {
	if err == nil {
		return fmt.Errorf("playback port-forward failed")
	}
	msg := strings.ToLower(err.Error())
	switch {
	case strings.Contains(msg, "forbidden"):
		return fmt.Errorf("kubernetes API refused port-forward (403 Forbidden)")
	case strings.Contains(msg, "unauthorized"):
		return fmt.Errorf("kubernetes API refused port-forward (401 Unauthorized)")
	case strings.Contains(msg, "not found") || strings.Contains(msg, "notfound"):
		return fmt.Errorf("kubernetes API port-forward target not found")
	case strings.Contains(msg, "timeout") || strings.Contains(msg, "deadline") || strings.Contains(msg, "context canceled"):
		return fmt.Errorf("playback port-forward timed out")
	case strings.Contains(msg, "connection refused") || strings.Contains(msg, "no such host") || strings.Contains(msg, "tls"):
		return fmt.Errorf("kubernetes API unreachable for port-forward")
	default:
		return fmt.Errorf("kubernetes API port-forward failed")
	}
}
