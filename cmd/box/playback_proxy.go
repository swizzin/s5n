package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/swizzin/s5n/internal/kube"
	"k8s.io/client-go/rest"
)

// playbackHTTPDoer sends one playback probe through the Kubernetes API server's
// Service proxy. box runs on the host, where a Service name does not resolve and
// the pod network is not routed; the API server can reach the app's Service, so
// the probe keeps its in-cluster URL http://<instance>:<port> and only the
// transport rewrites the request to
// <api-server>/api/v1/namespaces/<namespace>/services/http:<instance>:<port>/proxy<path>.
type playbackHTTPDoer struct {
	base       *url.URL
	transport  http.RoundTripper
	namespace  string
	headerAuth bool
	err        error
}

// playbackProxyDoer builds the probe transport from box's kubeconfig, or a Doer
// whose calls fail with why: a probe failure fails open with a warning.
func playbackProxyDoer(kubeconfig, namespace string) *playbackHTTPDoer {
	d := &playbackHTTPDoer{namespace: namespace}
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
	d.transport = transport
	// A kubeconfig that authenticates with an Authorization header cannot carry
	// an app's own Authorization header through the API server; kind and k0s
	// admin kubeconfigs use a client certificate, which leaves it free.
	hasCert := cfg.CertFile != "" || len(cfg.CertData) > 0 || cfg.KeyFile != "" || len(cfg.KeyData) > 0
	hasHeaderAuth := cfg.BearerToken != "" || cfg.BearerTokenFile != "" ||
		cfg.Username != "" || cfg.Password != "" ||
		cfg.ExecProvider != nil || cfg.AuthProvider != nil
	d.headerAuth = hasHeaderAuth && !hasCert
	return d
}

// Do rewrites one app request to the API server's Service proxy path, keeping
// the method, body, query and the app's own auth headers. The kubeconfig's own
// credentials ride the transport; a client certificate leaves Authorization to
// the app (Jellyfin's MediaBrowser header).
func (d *playbackHTTPDoer) Do(req *http.Request) (*http.Response, error) {
	if d.err != nil {
		return nil, d.err
	}
	if d.transport == nil || d.base == nil {
		return nil, fmt.Errorf("playback proxy: no Kubernetes client")
	}
	if d.headerAuth && req.Header.Get("Authorization") != "" {
		return nil, fmt.Errorf("playback proxy: kubeconfig authenticates with an Authorization header, so the probe cannot send the app's Authorization header through the API server")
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
			return nil, fmt.Errorf("kubernetes API service proxy response: status %d", resp.StatusCode)
		}
		var status struct {
			Kind   string `json:"kind"`
			Status string `json:"status"`
			Reason string `json:"reason"`
		}
		if json.Unmarshal(data, &status) == nil && status.Kind == "Status" && status.Status == "Failure" {
			orig.Close()
			reason := strings.TrimSpace(status.Reason)
			text := fmt.Sprintf("Kubernetes API service proxy refused the request: %d %s", resp.StatusCode, http.StatusText(resp.StatusCode))
			if reason != "" && !strings.EqualFold(reason, http.StatusText(resp.StatusCode)) {
				text += " (" + reason + ")"
			}
			return nil, fmt.Errorf("%s", text)
		}
		resp.Body = replayReadCloser{Reader: io.MultiReader(bytes.NewReader(data), orig), Closer: orig}
	}
	return resp, nil
}

// replayReadCloser restores a peeked response body for the app client.
type replayReadCloser struct {
	io.Reader
	io.Closer
}
