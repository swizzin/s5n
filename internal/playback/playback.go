// Package playback probes a running app for active playback from the catalog's
// `playback:` declaration alone: one optional sign-in, one GET, and JSON reads by
// dotted path. It knows no app by name, so a new video app is a catalog entry.
package playback

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/apps"
	"github.com/swizzin/s5n/internal/catalog"
)

// ErrUnprobeable reports that a probe cannot run for lack of a credential or a
// value, as opposed to an app answering badly; the caller fails open either way.
var ErrUnprobeable = errors.New("unprobeable")

// SecretReader reads one key of the release Secret; release.SecretKeys satisfies it.
type SecretReader interface {
	Get(ctx context.Context, key string) (string, error)
}

// Options is one probe: which app and instance to ask, its catalog declaration,
// the effective values (its port and login) and the release Secret.
type Options struct {
	// App is the catalog app name, whose apps.<app>.port the probe reads.
	App string
	// Instance is the pod's instance name; empty means App's own name.
	Instance string
	// Decl is the app's `playback:` declaration.
	Decl catalog.Playback
	// Values is the effective values the app runs with.
	Values map[string]any
	// Secrets is the release Secret; a missing or empty key is ErrUnprobeable.
	Secrets SecretReader
	// HTTP sends the requests; nil uses apps.NewClient's default client.
	HTTP apps.Doer
}

// Result is what one probe saw: whether anyone is playing, how many entries count
// as playing, and the watcher names the declaration exposes.
type Result struct {
	// Playing reports whether any entry matched the playing rule.
	Playing bool
	// Streams is the number of entries that matched the playing rule.
	Streams int
	// Users lists the distinct non-empty watcher names, in the order seen.
	Users []string
}

// Probe asks one app whether anyone is playing, reading the port, login and
// credentials the declaration names. Errors never carry a credential; a missing
// or empty Secret key wraps ErrUnprobeable.
func Probe(ctx context.Context, opts Options) (Result, error) {
	port, err := appPort(opts.Values, opts.App)
	if err != nil {
		return Result{}, err
	}
	instance := opts.Instance
	if instance == "" {
		instance = opts.App
	}
	baseURL := "http://" + net.JoinHostPort(instance, strconv.Itoa(port))
	client := apps.NewClient(baseURL, probeDoer(opts.HTTP))
	token, err := authenticate(ctx, client, opts)
	if err != nil {
		return Result{}, err
	}
	if log := opts.Decl.Auth.Login; log != nil && log.Header != opts.Decl.Auth.Header {
		client.Header.Del(log.Header)
	}
	client.Header.Set(opts.Decl.Auth.Header, headerValue(opts.Decl.Auth, token))
	var raw json.RawMessage
	if err := client.Get(ctx, opts.Decl.Path, &raw); err != nil {
		return Result{}, fmt.Errorf("GET %s: %w", opts.Decl.Path, err)
	}
	if len(strings.TrimSpace(string(raw))) == 0 {
		return Result{}, fmt.Errorf("GET %s returned an empty body", opts.Decl.Path)
	}
	var doc any
	if err := json.Unmarshal(raw, &doc); err != nil {
		return Result{}, fmt.Errorf("GET %s: decode JSON: %w", opts.Decl.Path, err)
	}
	return readResult(doc, opts.Decl.Read)
}

// authenticate returns the token for the probe: a static Secret value, or the
// AccessToken from the declaration's login request.
func authenticate(ctx context.Context, client *apps.Client, opts Options) (string, error) {
	a := opts.Decl.Auth
	log := a.Login
	if log == nil {
		return readSecret(ctx, opts.Secrets, a.SecretKey)
	}
	password, err := readSecret(ctx, opts.Secrets, log.PasswordKey)
	if err != nil {
		return "", err
	}
	user := log.User
	if user == "login" {
		raw, ok := valueAt(opts.Values, "login")
		name, isString := raw.(string)
		if !ok || !isString || strings.TrimSpace(name) == "" {
			return "", fmt.Errorf("%w: login in the effective values is empty", ErrUnprobeable)
		}
		user = name
	}
	client.Header.Set(log.Header, log.Client)
	var out struct {
		AccessToken string `json:"AccessToken"`
	}
	body := map[string]string{"Username": user, "Pw": password}
	if err := client.Post(ctx, log.Path, body, &out); err != nil {
		return "", fmt.Errorf("sign in as %s: %w", user, err)
	}
	if strings.TrimSpace(out.AccessToken) == "" {
		return "", fmt.Errorf("sign in as %s returned no AccessToken", user)
	}
	return out.AccessToken, nil
}

// headerValue fills the declaration's format with the token and, for a login, the
// client schema. An empty format is {token}.
func headerValue(a catalog.PlaybackAuth, token string) string {
	format := a.Format
	if format == "" {
		format = "{token}"
	}
	value := strings.ReplaceAll(format, "{token}", token)
	if a.Login != nil {
		value = strings.ReplaceAll(value, "{client}", a.Login.Client)
	}
	return value
}

func readSecret(ctx context.Context, secrets SecretReader, key string) (string, error) {
	if secrets == nil {
		return "", fmt.Errorf("%w: no Secret reader for %s", ErrUnprobeable, key)
	}
	value, err := secrets.Get(ctx, key)
	if err != nil {
		return "", fmt.Errorf("%w: read Secret key %s: %w", ErrUnprobeable, key, err)
	}
	if strings.TrimSpace(value) == "" {
		return "", fmt.Errorf("%w: Secret key %s is empty", ErrUnprobeable, key)
	}
	return value, nil
}

// probeDoer never follows a redirect: a probe's token header and login password
// body stay with the app Service, and a 3xx comes back as an HTTPError, which
// the caller fails open on. A custom Doer already owns its redirect policy.
func probeDoer(h apps.Doer) apps.Doer {
	refuse := func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	if h == nil {
		return &http.Client{Timeout: 60 * time.Second, CheckRedirect: refuse}
	}
	if c, ok := h.(*http.Client); ok {
		clone := *c
		clone.CheckRedirect = refuse
		return &clone
	}
	return h
}

// appPort reads apps.<app>.port from effective values; YAML gives an int, JSON a
// float64, and both are a port.
func appPort(values map[string]any, app string) (int, error) {
	path := "apps." + app + ".port"
	raw, ok := valueAt(values, path)
	if !ok {
		return 0, fmt.Errorf("%w: %s is missing from the effective values", ErrUnprobeable, path)
	}
	var port int
	switch v := raw.(type) {
	case int:
		port = v
	case int64:
		port = int(v)
	case float64:
		if v != math.Trunc(v) || v < 1 || v > 65535 {
			return 0, fmt.Errorf("%w: %s is %v, not a port", ErrUnprobeable, path, v)
		}
		port = int(v)
	case json.Number:
		n, err := v.Int64()
		if err != nil || n < 1 || n > 65535 {
			return 0, fmt.Errorf("%w: %s is %q, not a port", ErrUnprobeable, path, v)
		}
		port = int(n)
	default:
		return 0, fmt.Errorf("%w: %s is %s, not a port", ErrUnprobeable, path, jsonKind(raw))
	}
	if port < 1 || port > 65535 {
		return 0, fmt.Errorf("%w: %s is %d, not a port", ErrUnprobeable, path, port)
	}
	return port, nil
}

// valueAt reads a dotted path in effective values. It stays local until the
// shared dotted-values helper (#465) is exported on this base.
func valueAt(values map[string]any, path string) (any, bool) {
	var cur any = values
	for _, key := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return nil, false
		}
		if cur, ok = m[key]; !ok {
			return nil, false
		}
	}
	return cur, true
}

func readResult(doc any, r catalog.PlaybackRead) (Result, error) {
	items, found, err := lookup(doc, r.Items)
	if err != nil {
		return Result{}, fmt.Errorf("items %q: %w", r.Items, err)
	}
	if !found {
		return Result{}, nil
	}
	if items == nil {
		if r.Items == "" {
			return Result{}, fmt.Errorf("items %q: got null, not an array", r.Items)
		}
		return Result{}, nil
	}
	list, ok := items.([]any)
	if !ok {
		return Result{}, fmt.Errorf("items %q: got %s, not an array", r.Items, jsonKind(items))
	}
	var out Result
	seen := map[string]bool{}
	for i, item := range list {
		if item == nil {
			continue
		}
		entry, ok := item.(map[string]any)
		if !ok {
			return Result{}, fmt.Errorf("items %q[%d]: got %s, not an object", r.Items, i, jsonKind(item))
		}
		playing, err := entryPlaying(entry, r.Playing)
		if err != nil {
			return Result{}, fmt.Errorf("items %q[%d]: %w", r.Items, i, err)
		}
		if !playing {
			continue
		}
		out.Streams++
		if r.User != "" {
			name, err := entryUser(entry, r.User)
			if err != nil {
				return Result{}, fmt.Errorf("items %q[%d]: %w", r.Items, i, err)
			}
			if name != "" && !seen[name] {
				seen[name] = true
				out.Users = append(out.Users, name)
			}
		}
	}
	out.Playing = out.Streams > 0
	return out, nil
}

func entryPlaying(entry map[string]any, rule catalog.PlaybackPlaying) (bool, error) {
	value, found, err := lookup(entry, rule.Field)
	if err != nil {
		return false, fmt.Errorf("playing field %q: %w", rule.Field, err)
	}
	if !found || value == nil {
		return false, nil
	}
	if len(rule.In) > 0 {
		s, ok := value.(string)
		if !ok {
			return false, fmt.Errorf("playing field %q: got %s, not a string", rule.Field, jsonKind(value))
		}
		for _, want := range rule.In {
			if s == want {
				return true, nil
			}
		}
		return false, nil
	}
	if rule.Present {
		return true, nil
	}
	return false, nil
}

func entryUser(entry map[string]any, path string) (string, error) {
	value, found, err := lookup(entry, path)
	if err != nil {
		return "", fmt.Errorf("user field %q: %w", path, err)
	}
	if !found || value == nil {
		return "", nil
	}
	name, ok := value.(string)
	if !ok {
		return "", fmt.Errorf("user field %q: got %s, not a string", path, jsonKind(value))
	}
	return name, nil
}

// lookup walks a dotted path in a decoded JSON document. found is false for a
// missing key; a nil value found is null. Walking through a non-object is an error.
func lookup(doc any, path string) (any, bool, error) {
	if path == "" {
		return doc, true, nil
	}
	parts := strings.Split(path, ".")
	cur := doc
	for i, key := range parts {
		m, ok := cur.(map[string]any)
		if !ok {
			where := strings.Join(parts[:i], ".")
			if where == "" {
				where = "document"
			}
			return nil, false, fmt.Errorf("%s: got %s where an object was expected", where, jsonKind(cur))
		}
		cur, ok = m[key]
		if !ok {
			return nil, false, nil
		}
	}
	return cur, true, nil
}

func jsonKind(v any) string {
	switch v.(type) {
	case nil:
		return "null"
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case float64, int, int64, json.Number:
		return "a number"
	case []any:
		return "an array"
	case map[string]any:
		return "an object"
	}
	return fmt.Sprintf("%T", v)
}
