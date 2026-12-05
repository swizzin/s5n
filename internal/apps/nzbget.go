package apps

import (
	"context"
	"encoding/json"
	"fmt"
	"time"
)

// Nzbget is NZBGet's JSON-RPC API (daemon/remote/XmlRpc.cpp at v26.3): one POST
// to /jsonrpc with a method name, and the result under "result".
//
// It has no API key. The chart seals ControlUsername and ControlPassword empty, and
// the app asks for a login only when the password is set
// (daemon/remote/WebServer.cpp:254-258 at v26.3), so this client carries none.
type Nzbget struct {
	client *Client
}

// NewNzbget builds a client for the app's own address, with no prefix: the route
// strips /nzbget and the pod dials the root.
func NewNzbget(baseURL string) *Nzbget {
	return &Nzbget{client: NewClient(baseURL, nil)}
}

// nzbResponse is the JSON-RPC envelope: either "result" or "error".
type nzbResponse struct {
	Result json.RawMessage `json:"result"`
	Error  json.RawMessage `json:"error"`
}

// call sends one method. A fault is an error: the app answered, and the answer is
// not a result.
func (n *Nzbget) call(ctx context.Context, method string, out any) error {
	var resp nzbResponse
	body := map[string]any{"method": method, "params": []any{}, "id": 1}
	if err := n.client.Post(ctx, "/jsonrpc", body, &resp); err != nil {
		return err
	}
	if len(resp.Error) > 0 && string(resp.Error) != "null" {
		return fmt.Errorf("NZBGet answered %s with fault %s", method, resp.Error)
	}
	if out != nil {
		if err := json.Unmarshal(resp.Result, out); err != nil {
			return fmt.Errorf("decode %s result: %w", method, err)
		}
	}
	return nil
}

// Ping asks for the version, which reads nothing but the app's own build and
// answers without a login.
func (n *Nzbget) Ping(ctx context.Context) error {
	_, err := n.Version(ctx)
	return err
}

// Version returns the app version string.
func (n *Nzbget) Version(ctx context.Context) (string, error) {
	var version string
	if err := n.call(ctx, "version", &version); err != nil {
		return "", err
	}
	if version == "" {
		return "", fmt.Errorf("NZBGet answered version with no version")
	}
	return version, nil
}

// WaitReady blocks until the app answers or timeout passes.
func (n *Nzbget) WaitReady(ctx context.Context, timeout time.Duration) error {
	err := Retry(ctx, timeout, n.Ping)
	if err != nil && IsForbidden(err) {
		return fmt.Errorf("%w: NZBGet refused the request, so a control login is set where the chart leaves it empty", err)
	}
	return err
}
