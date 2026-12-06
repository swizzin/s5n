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

// connectTimeout bounds the attempts to connect a web UI whose daemon was not listening
// yet: the daemon writes its TLS keys on its first start.
const connectTimeout = 30 * time.Second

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

// LibtorrentVersion is the libtorrent line the daemon imports, through the web UI's proxy
// to it: the receipt's evidence that the app serving is the one the chart pinned, and that
// the password and the daemon connection both work. daemon.info is not a method the web
// API admits -- only a registered object's exports are (rpcserver.py:434-452 at 2.2.0) --
// and core.get_libtorrent_version is one (core.py:1272).
func (d *Deluge) LibtorrentVersion(ctx context.Context) (string, error) {
	if d.cookie == "" {
		if err := d.login(ctx); err != nil {
			return "", err
		}
	}
	if err := d.connect(ctx); err != nil {
		return "", err
	}
	var version string
	if err := d.call(ctx, "core.get_libtorrent_version", []any{}, &version); err != nil {
		return "", err
	}
	return version, nil
}

// connect makes the web UI hold a daemon connection. It connects at start only when
// web.conf names a host, and a pod whose daemon was not listening yet stays disconnected
// until someone presses Connect (deluge/ui/web/json_api.py:404-436 at 2.2.0); an Arr's own
// client connects on demand the same way (Sonarr's DelugeProxy.cs:214-245).
func (d *Deluge) connect(ctx context.Context) error {
	var connected bool
	if err := d.call(ctx, "web.connected", []any{}, &connected); err != nil {
		return err
	}
	if connected {
		return nil
	}
	var hosts [][]any
	if err := d.call(ctx, "web.get_hosts", []any{}, &hosts); err != nil {
		return err
	}
	for _, host := range hosts {
		if len(host) < 2 {
			continue
		}
		addr, _ := host[1].(string)
		if addr != "127.0.0.1" && addr != "localhost" {
			continue
		}
		id, _ := host[0].(string)
		if id == "" {
			continue
		}
		// The daemon generates its TLS keys on its first start, so the web UI that began
		// before it may need a few tries before the socket answers.
		return Retry(ctx, connectTimeout, func(ctx context.Context) error {
			if err := d.call(ctx, "web.connect", []any{id}, nil); err != nil {
				return err
			}
			if err := d.call(ctx, "web.connected", []any{}, &connected); err != nil {
				return err
			}
			if !connected {
				return fmt.Errorf("the web UI did not connect to the daemon at 127.0.0.1:58846")
			}
			return nil
		})
	}
	return fmt.Errorf("the web UI holds no daemon connection and its host list has no localhost entry")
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
