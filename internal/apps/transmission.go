package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// Transmission is the second torrent client's RPC API (4.1.4): one POST to
// <rpc-url>/rpc per call. The route keeps /transmission, which the chart's init
// container writes as rpc-url, so the URL here is the pod root plus that prefix.
//
// The daemon refuses the first call with 409 and a session id that every later call
// must carry (libtransmission/rpc-server.cc:430-470 at 4.1.4). There is no login: the
// chart seals rpc-authentication-required false and the NetworkPolicy admits only the
// Gateway and the release's own apps.
type Transmission struct {
	client  *Client
	urlBase string
	session string
}

// NewTransmission builds a client for the daemon at baseURL, whose RPC is mounted
// under urlBase ("/transmission/").
func NewTransmission(baseURL, urlBase string) *Transmission {
	return &Transmission{
		client:  NewClient(baseURL, nil),
		urlBase: "/" + strings.Trim(strings.TrimSpace(urlBase), "/") + "/",
	}
}

// transmissionSuccess is the result a call that worked answers with; anything else
// is the daemon refusing the call in its own words.
const transmissionSuccess = "success"

// transmissionResponse is the envelope every RPC call answers with; Arguments is
// whatever the method returns.
type transmissionResponse struct {
	Result    string          `json:"result"`
	Arguments json.RawMessage `json:"arguments"`
}

func (t *Transmission) rpc(ctx context.Context, method string, args, out any) error {
	payload, err := json.Marshal(map[string]any{"method": method, "arguments": args})
	if err != nil {
		return fmt.Errorf("encode transmission %s: %w", method, err)
	}
	// One retry: the 409 hands out the session id the retry carries.
	for attempt := 0; ; attempt++ {
		req, err := t.client.request(ctx, http.MethodPost, t.urlBase+"rpc", "application/json", payload)
		if err != nil {
			return err
		}
		if t.session != "" {
			req.Header.Set("X-Transmission-Session-Id", t.session)
		}
		resp, err := t.client.HTTP.Do(req)
		if err != nil {
			return fmt.Errorf("transmission %s: %w", method, err)
		}
		data, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
		_ = resp.Body.Close()
		if readErr != nil {
			return fmt.Errorf("transmission %s: read response: %w", method, readErr)
		}
		if resp.StatusCode == http.StatusConflict {
			session := resp.Header.Get("X-Transmission-Session-Id")
			if session == "" || attempt > 0 {
				return fmt.Errorf("transmission %s: refused with no usable session id", method)
			}
			t.session = session
			continue
		}
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return &HTTPError{Method: http.MethodPost, URL: req.URL.String(), Status: resp.StatusCode, Body: string(data)}
		}
		var envelope transmissionResponse
		if err := json.Unmarshal(bytes.TrimSpace(data), &envelope); err != nil {
			return fmt.Errorf("transmission %s: decode response: %w", method, err)
		}
		if envelope.Result != transmissionSuccess {
			return fmt.Errorf("transmission %s: %s", method, envelope.Result)
		}
		if out != nil && len(envelope.Arguments) > 0 {
			if err := json.Unmarshal(envelope.Arguments, out); err != nil {
				return fmt.Errorf("transmission %s: decode arguments: %w", method, err)
			}
		}
		return nil
	}
}

// Version is the daemon's own version, the receipt's evidence that the app serving
// is the one the chart pinned.
func (t *Transmission) Version(ctx context.Context) (string, error) {
	var session struct {
		Version string `json:"version"`
	}
	if err := t.rpc(ctx, "session-get", map[string]any{}, &session); err != nil {
		return "", err
	}
	return session.Version, nil
}

// WaitReady blocks until the daemon answers or timeout passes.
func (t *Transmission) WaitReady(ctx context.Context, timeout time.Duration) error {
	return Retry(ctx, timeout, func(ctx context.Context) error {
		_, err := t.Version(ctx)
		return err
	})
}
