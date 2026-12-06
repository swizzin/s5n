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

// Deluge is the web UI's JSON API (2.2.0): one POST to <base>/json per method, and a
// session cookie from auth.login that every later call carries
// (deluge/ui/web/auth.py:122-130,241-251 at 2.2.0). The route keeps /deluge, which the
// chart's init container writes as web.conf's base.
//
// The password is the release Secret's: unlike qBittorrent's WebUI, Deluge's login is
// not skipped for a caller it already trusts unless a subnet is listed, and an Arr's
// client signs in with it, so the Job proves it the same way.
type Deluge struct {
	client   *Client
	urlBase  string
	password string
	cookie   string
}

// NewDeluge builds a client for the web UI at baseURL, whose JSON API is mounted under
// urlBase ("/deluge/").
func NewDeluge(baseURL, urlBase, password string) *Deluge {
	return &Deluge{
		client:   NewClient(baseURL, nil),
		urlBase:  "/" + strings.Trim(strings.TrimSpace(urlBase), "/") + "/",
		password: password,
	}
}

// methodKey is the method name every call carries, and idKey its reply's id.
const (
	methodKey = "method"
	paramsKey = "params"
	idKey     = "id"
)

// delugeResponse is the JSON-RPC envelope, and result is whatever the method returns.
type delugeResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

func (d *Deluge) call(ctx context.Context, method string, params any, out any) error {
	payload, err := json.Marshal(map[string]any{methodKey: method, paramsKey: params, idKey: 1})
	if err != nil {
		return fmt.Errorf("encode deluge %s: %w", method, err)
	}
	req, err := d.client.request(ctx, http.MethodPost, d.urlBase+"json", "application/json", payload)
	if err != nil {
		return err
	}
	if d.cookie != "" {
		req.Header.Set("Cookie", d.cookie)
	}
	resp, err := d.client.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("deluge %s: %w", method, err)
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	_ = resp.Body.Close()
	if readErr != nil {
		return fmt.Errorf("deluge %s: read response: %w", method, readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &HTTPError{Method: http.MethodPost, URL: req.URL.String(), Status: resp.StatusCode, Body: string(data)}
	}
	var envelope delugeResponse
	if err := json.Unmarshal(bytes.TrimSpace(data), &envelope); err != nil {
		return fmt.Errorf("deluge %s: decode response: %w", method, err)
	}
	if envelope.Error != nil {
		return fmt.Errorf("deluge %s: %s (code %d)", method, envelope.Error.Message, envelope.Error.Code)
	}
	if out != nil {
		if err := json.Unmarshal(envelope.Result, out); err != nil {
			return fmt.Errorf("deluge %s: decode result: %w", method, err)
		}
	}
	return nil
}

// login proves the password and keeps the session cookie.
func (d *Deluge) login(ctx context.Context) error {
	payload, err := json.Marshal(map[string]any{methodKey: "auth.login", paramsKey: []any{d.password}, idKey: 1})
	if err != nil {
		return err
	}
	req, err := d.client.request(ctx, http.MethodPost, d.urlBase+"json", "application/json", payload)
	if err != nil {
		return err
	}
	resp, err := d.client.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("deluge auth.login: %w", err)
	}
	data, readErr := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	_ = resp.Body.Close()
	if readErr != nil {
		return fmt.Errorf("deluge auth.login: read response: %w", readErr)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &HTTPError{Method: http.MethodPost, URL: req.URL.String(), Status: resp.StatusCode, Body: string(data)}
	}
	var envelope delugeResponse
	if err := json.Unmarshal(bytes.TrimSpace(data), &envelope); err != nil {
		return fmt.Errorf("deluge auth.login: decode response: %w", err)
	}
	var ok bool
	if err := json.Unmarshal(envelope.Result, &ok); err != nil {
		return fmt.Errorf("deluge auth.login: decode result: %w", err)
	}
	if !ok {
		return fmt.Errorf("deluge auth.login: the release Secret's password was refused")
	}
	for _, c := range resp.Cookies() {
		if c.Name == "_session_id" {
			d.cookie = c.Name + "=" + c.Value
			break
		}
	}
	if d.cookie == "" {
		return fmt.Errorf("deluge auth.login: answered no session cookie")
	}
	return nil
}

// Version is the daemon's own version, through the web UI's proxy to it: the receipt's
// evidence that the app serving is the one the chart pinned, and that the password works.
func (d *Deluge) Version(ctx context.Context) (string, error) {
	if d.cookie == "" {
		if err := d.login(ctx); err != nil {
			return "", err
		}
	}
	var version string
	if err := d.call(ctx, "daemon.get_version", []any{}, &version); err != nil {
		return "", err
	}
	return version, nil
}

// WaitReady blocks until the web UI's index answers or timeout passes. It needs no
// session: the index answers 200 once the server is up (apps/deluge/README.md).
func (d *Deluge) WaitReady(ctx context.Context, timeout time.Duration) error {
	return Retry(ctx, timeout, func(ctx context.Context) error {
		req, err := d.client.request(ctx, http.MethodGet, d.urlBase, "", nil)
		if err != nil {
			return err
		}
		resp, err := d.client.HTTP.Do(req)
		if err != nil {
			return fmt.Errorf("deluge web: %w", err)
		}
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<20))
		_ = resp.Body.Close()
		if resp.StatusCode < 200 || resp.StatusCode > 299 {
			return &HTTPError{Method: http.MethodGet, URL: req.URL.String(), Status: resp.StatusCode}
		}
		return nil
	})
}
