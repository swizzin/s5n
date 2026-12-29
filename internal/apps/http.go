// Package apps holds the HTTP clients for the apps s5n wires together: small and
// schema-driven, so a version bump changes field lists without changing this
// package.
package apps

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/runlog"
)

// Doer is the subset of *http.Client the clients need, so tests can inject a
// server.
type Doer interface {
	Do(*http.Request) (*http.Response, error)
}

// Client is a base URL plus static headers. Every app client embeds one.
type Client struct {
	BaseURL string
	HTTP    Doer
	Header  http.Header
}

// NewClient builds a client with a sane timeout: wiring is a local, short
// conversation.
func NewClient(baseURL string, h Doer) *Client {
	if h == nil {
		h = &http.Client{Timeout: 60 * time.Second}
	}
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), HTTP: h, Header: http.Header{}}
}

// HTTPError is a non-2xx response, kept so callers can classify it (409 on create
// is "already there", 404 on lookup is "absent").
type HTTPError struct {
	Method string
	URL    string
	Status int
	Body   string
}

func (e *HTTPError) Error() string {
	body := appMessage(e.Body)
	if body == "" {
		body = strings.Join(strings.Fields(e.Body), " ")
	}
	if len(body) > 300 {
		body = body[:300] + "…"
	}
	status := fmt.Sprintf("%d %s", e.Status, http.StatusText(e.Status))
	if body == "" {
		return fmt.Sprintf("%s %s: %s", e.Method, e.URL, status)
	}
	return fmt.Sprintf("%s %s: %s: %s", e.Method, e.URL, status, body)
}

// appMessage is the app's own words from a JSON error body, or "" for a body in
// no shape it knows:
//
//	{"message": "..."}                          Seerr, Node apps
//	{"error": "..."}                            Go and Python apps
//	{"title": "...", "errors": {"F": ["..."]}}  ASP.NET problem details (Arrs)
//	[{"propertyName": "F", "errorMessage": "..."}]  Arr validation failures
func appMessage(body string) string {
	body = strings.TrimSpace(body)
	if body == "" || (body[0] != '{' && body[0] != '[') {
		return ""
	}
	var list []struct {
		PropertyName string `json:"propertyName"`
		ErrorMessage string `json:"errorMessage"`
	}
	if json.Unmarshal([]byte(body), &list) == nil {
		var parts []string
		for _, v := range list {
			switch {
			case v.ErrorMessage == "":
			case v.PropertyName == "":
				parts = append(parts, v.ErrorMessage)
			default:
				parts = append(parts, v.PropertyName+": "+v.ErrorMessage)
			}
		}
		return strings.Join(parts, "; ")
	}
	var obj struct {
		Message string          `json:"message"`
		Error   json.RawMessage `json:"error"`
		Title   string          `json:"title"`
		Errors  json.RawMessage `json:"errors"`
	}
	if json.Unmarshal([]byte(body), &obj) != nil {
		return ""
	}
	if m := strings.TrimSpace(obj.Message); m != "" {
		return m
	}
	var errText string
	if json.Unmarshal(obj.Error, &errText) == nil && strings.TrimSpace(errText) != "" {
		return strings.TrimSpace(errText)
	}
	if obj.Title == "" {
		return ""
	}
	var fields map[string][]string
	if json.Unmarshal(obj.Errors, &fields) != nil || len(fields) == 0 {
		return obj.Title
	}
	names := make([]string, 0, len(fields))
	for name := range fields {
		names = append(names, name)
	}
	sort.Strings(names)
	parts := []string{obj.Title}
	for _, name := range names {
		parts = append(parts, name+": "+strings.Join(fields[name], ", "))
	}
	return strings.Join(parts, "; ")
}

// IsNotFound reports whether err is a 404 from this package.
func IsNotFound(err error) bool { return statusIs(err, http.StatusNotFound) }

// IsForbidden reports whether err is a 403: the app refusing the credential. An app
// that counts failures (PBH blacklists an address after ten) must not be retried.
func IsForbidden(err error) bool { return statusIs(err, http.StatusForbidden) }

// IsUnauthorized reports whether err is a 401: the credential names no account. It is
// narrower than "refused" -- an app refusing for another reason answers 403
// (Jellyfin's session rules), and that is not a wrong password.
func IsUnauthorized(err error) bool { return statusIs(err, http.StatusUnauthorized) }

func statusIs(err error, status int) bool {
	var he *HTTPError
	return errors.As(err, &he) && he.Status == status
}

// Get decodes a JSON response into out.
func (c *Client) Get(ctx context.Context, path string, out any) error {
	return c.send(ctx, http.MethodGet, path, "", nil, out, nil)
}

// Post sends a JSON body and decodes the response into out.
func (c *Client) Post(ctx context.Context, path string, body, out any) error {
	return c.sendJSON(ctx, http.MethodPost, path, body, out, nil)
}

// Patch sends a JSON body and decodes the response. Maintainerr's settings row is
// merged rather than replaced, which is why the Job sends only its own fields.
func (c *Client) Patch(ctx context.Context, path string, body, out any) error {
	return c.sendJSON(ctx, http.MethodPatch, path, body, out, nil)
}

// Put sends a JSON body and decodes the response into out.
func (c *Client) Put(ctx context.Context, path string, body, out any) error {
	return c.sendJSON(ctx, http.MethodPut, path, body, out, nil)
}

// Delete sends one request with no body and decodes any response into out.
func (c *Client) Delete(ctx context.Context, path string, out any) error {
	return c.send(ctx, http.MethodDelete, path, "", nil, out, nil)
}

// PostForm sends a form body and returns the raw response text, which is what
// qBittorrent's auth endpoint answers with.
func (c *Client) PostForm(ctx context.Context, path string, form url.Values, out any) (string, error) {
	var text string
	err := c.send(ctx, http.MethodPost, path, "application/x-www-form-urlencoded",
		[]byte(form.Encode()), out, &text)
	return text, err
}

var secretParam = regexp.MustCompile(`((?:apikey|[?&;]p)=)[^&\s"'<]+`)

func redact(text string) string {
	return secretParam.ReplaceAllString(text, "${1}"+runlog.Redacted)
}

func redactError(err error) error {
	var uerr *url.Error
	if !errors.As(err, &uerr) {
		return err
	}
	uerr.URL = redact(uerr.URL)
	if inner := uerr.Err.Error(); redact(inner) != inner {
		uerr.Err = errors.New(redact(inner))
	}
	return err
}

func (c *Client) sendJSON(ctx context.Context, method, path string, body, out any, text *string) error {
	var payload []byte
	if body != nil {
		var err error
		if payload, err = json.Marshal(body); err != nil {
			return fmt.Errorf("encode %s %s: %w", method, path, err)
		}
	}
	return c.send(ctx, method, path, "application/json", payload, out, text)
}

func (c *Client) send(ctx context.Context, method, path, contentType string, payload []byte, out any, text *string) error {
	req, err := c.request(ctx, method, path, contentType, payload)
	if err != nil {
		return redactError(err)
	}
	addr := redact(req.URL.String())
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s %s: %w", method, addr, redactError(err))
	}
	defer func() { _ = resp.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 16<<20))
	if err != nil {
		return fmt.Errorf("%s %s: read response: %w", method, addr, err)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return &HTTPError{Method: method, URL: addr, Status: resp.StatusCode, Body: redact(string(data))}
	}
	if text != nil {
		*text = string(data)
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("%s %s: decode response: %w", method, addr, err)
		}
	}
	return nil
}

// AnyStatus reports success for any response at all. It is the right readiness probe
// for apps that answer "forbidden" until a session exists: the socket, listener and
// routing are what is waited for.
func (c *Client) AnyStatus(ctx context.Context, path string) error {
	req, err := c.request(ctx, http.MethodGet, path, "", nil)
	if err != nil {
		return err
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return err
	}
	_ = resp.Body.Close()
	return nil
}

func (c *Client) request(ctx context.Context, method, path, contentType string, payload []byte) (*http.Request, error) {
	var body io.Reader
	if payload != nil {
		body = bytes.NewReader(payload)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.BaseURL+path, body)
	if err != nil {
		return nil, err
	}
	for k, values := range c.Header {
		for _, v := range values {
			req.Header.Add(k, v)
		}
	}
	if contentType != "" {
		req.Header.Set("Content-Type", contentType)
	}
	// JSON is the default, but Plex content-negotiates /identity: asking for JSON
	// gets a JSON document, and the XML parser would read an empty body.
	if req.Header.Get("Accept") == "" {
		req.Header.Set("Accept", "application/json")
	}
	return req, nil
}

// GetText fetches a plain-text endpoint (qBittorrent's version and auth endpoints
// answer with text).
func (c *Client) GetText(ctx context.Context, path string) (string, error) {
	var s string
	err := c.send(ctx, http.MethodGet, path, "", nil, nil, &s)
	return s, err
}

// Retry calls fn until it succeeds or timeout passes: how the Job waits for an app
// to start without holding the Helm hook open per pod.
func Retry(ctx context.Context, timeout time.Duration, fn func(context.Context) error) error {
	deadline := time.Now().Add(timeout)
	delay := 500 * time.Millisecond
	var last error
	for {
		last = fn(ctx)
		if last == nil {
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("after %s: %w", timeout, last)
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("%w (last error: %v)", ctx.Err(), last)
		case <-time.After(delay):
		}
		if delay < 5*time.Second {
			delay *= 2
		}
	}
}

// IsTimeout reports whether err is a request that ran out of time: it tells "the
// app is holding the response" from "the app refused".
func IsTimeout(err error) bool {
	var ne net.Error
	if errors.As(err, &ne) && ne.Timeout() {
		return true
	}
	return errors.Is(err, context.DeadlineExceeded)
}
