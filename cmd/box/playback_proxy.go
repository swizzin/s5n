package main

import (
	"fmt"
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
	base      *url.URL
	transport http.RoundTripper
	namespace string
	err       error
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
	return d.transport.RoundTrip(out)
}
