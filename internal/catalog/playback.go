package catalog

import (
	"fmt"
	"strings"
)

// Playback declares how box asks one app whether anyone is watching: a relative
// GET path, how the request authenticates, and how to read the JSON answer. It
// is data only, so a new video app is a catalog entry and no box release.
type Playback struct {
	// Path is the request path on the app, such as /status/sessions.
	Path string `yaml:"path"`
	// Auth names the credential and the header that carries it.
	Auth PlaybackAuth `yaml:"auth"`
	// Read names the JSON array of sessions and the field that marks playback.
	Read PlaybackRead `yaml:"read"`
}

// PlaybackAuth says where the credential comes from: a release Secret key sent as
// a static token, or a login request whose token the probe presents.
type PlaybackAuth struct {
	// SecretKey is the release Secret key holding a static token.
	SecretKey string `yaml:"secretKey,omitempty"`
	// Login is the sign-in request that yields a session token.
	Login *PlaybackLogin `yaml:"login,omitempty"`
	// Header is the request header that carries the token.
	Header string `yaml:"header"`
	// Format is the header value with {token} and optionally {client}; empty means
	// {token}.
	Format string `yaml:"format,omitempty"`
}

// PlaybackLogin is the sign-in request that returns a session token.
type PlaybackLogin struct {
	// Path is the request path of the sign-in endpoint.
	Path string `yaml:"path"`
	// User is the account name, or "login" for the effective values' login.
	User string `yaml:"user"`
	// PasswordKey is the release Secret key holding the password.
	PasswordKey string `yaml:"passwordKey"`
	// Header is the header that carries the client schema on sign-in.
	Header string `yaml:"header"`
	// Client is the client schema value sent in Header.
	Client string `yaml:"client"`
}

// PlaybackRead says where the sessions are in the JSON answer and how an entry
// counts as playing.
type PlaybackRead struct {
	// Items is the dotted path to the JSON array, or empty for the root array.
	Items string `yaml:"items"`
	// Playing is the field and rule that mark an entry as playing.
	Playing PlaybackPlaying `yaml:"playing"`
	// User is the optional dotted path to the watcher's name.
	User string `yaml:"user,omitempty"`
}

// PlaybackPlaying says how one session entry reports playback: its field is
// non-null (Present) or holds one of In.
type PlaybackPlaying struct {
	// Field is the dotted path of the JSON field.
	Field string `yaml:"field"`
	// Present marks any non-null value of Field as playing.
	Present bool `yaml:"present,omitempty"`
	// In lists the string values of Field that count as playing.
	In []string `yaml:"in,omitempty"`
}

// validatePlayback checks an optional `playback` declaration: paths are relative
// literals, credentials are one shape or the other, and the read rule says how an
// entry counts as playing.
func validatePlayback(app *App) []string {
	if app.Playback == nil {
		return nil
	}
	p := app.Playback
	where := fmt.Sprintf("apps.%s.playback", app.Name)
	var problems []string
	problems = append(problems, validatePlaybackPath(p.Path, where+".path")...)
	problems = append(problems, validatePlaybackAuth(p.Auth, where+".auth")...)
	problems = append(problems, validatePlaybackRead(p.Read, where+".read")...)
	return problems
}

func validatePlaybackPath(path, where string) []string {
	switch {
	case path == "":
		return []string{fmt.Sprintf("%s: is empty; name the app's request path", where)}
	case !strings.HasPrefix(path, "/"):
		return []string{fmt.Sprintf("%s: %q does not start with /; it is a path on the app, never a URL", where, path)}
	case path == "/":
		return []string{fmt.Sprintf("%s: / is the app root; name the endpoint's path", where)}
	case strings.HasSuffix(path, "/"):
		return []string{fmt.Sprintf("%s: %q ends with /; name the endpoint's path without a trailing slash", where, path)}
	case strings.Contains(path, "//"):
		return []string{fmt.Sprintf("%s: %q has an empty path segment", where, path)}
	case !clientPath(path):
		return []string{fmt.Sprintf("%s: %q holds a character a path has no business having (letters, digits, . _ ~ - and / only; no scheme, host, query or whitespace)", where, path)}
	}
	return nil
}

func validatePlaybackAuth(a PlaybackAuth, where string) []string {
	var problems []string
	hasLogin := a.Login != nil
	switch {
	case a.SecretKey != "" && hasLogin:
		problems = append(problems, fmt.Sprintf("%s: names both secretKey and login; choose one", where))
	case a.SecretKey == "" && !hasLogin:
		problems = append(problems, fmt.Sprintf("%s: names no credential; set secretKey for a static token or login to sign in", where))
	}
	if a.SecretKey != "" && !validSecretKey(a.SecretKey) {
		problems = append(problems, fmt.Sprintf("%s.secretKey: %q is not a release Secret key (lowercase letters, digits and hyphens)", where, a.SecretKey))
	}
	if !validHeaderName(a.Header) {
		problems = append(problems, fmt.Sprintf("%s.header: %q is not an HTTP header name", where, a.Header))
	}
	if a.Format != "" {
		if strings.ContainsAny(a.Format, "\r\n") {
			problems = append(problems, fmt.Sprintf("%s.format: must be one line", where))
		} else {
			problems = append(problems, validatePlaybackFormat(a.Format, hasLogin, where+".format")...)
		}
	}
	if hasLogin {
		problems = append(problems, validatePlaybackLogin(*a.Login, where+".login")...)
	}
	return problems
}

func validatePlaybackLogin(l PlaybackLogin, where string) []string {
	var problems []string
	problems = append(problems, validatePlaybackPath(l.Path, where+".path")...)
	switch {
	case l.User == "":
		problems = append(problems, fmt.Sprintf("%s.user: is empty; name the account or write login for the effective values' login", where))
	case l.User != "login" && !validUser(l.User):
		problems = append(problems, fmt.Sprintf("%s.user: %q is not an account name (letters, digits, . _ @ - only)", where, l.User))
	}
	if !validSecretKey(l.PasswordKey) {
		problems = append(problems, fmt.Sprintf("%s.passwordKey: %q is not a release Secret key (lowercase letters, digits and hyphens)", where, l.PasswordKey))
	}
	if !validHeaderName(l.Header) {
		problems = append(problems, fmt.Sprintf("%s.header: %q is not an HTTP header name", where, l.Header))
	}
	switch {
	case strings.TrimSpace(l.Client) == "":
		problems = append(problems, fmt.Sprintf("%s.client: is empty; name the client schema header value", where))
	case strings.ContainsAny(l.Client, "\r\n") || hasControl(l.Client):
		problems = append(problems, fmt.Sprintf("%s.client: must be one line of header text", where))
	}
	return problems
}

func validatePlaybackRead(r PlaybackRead, where string) []string {
	var problems []string
	if r.Items != "" && !validJSONPath(r.Items) {
		problems = append(problems, fmt.Sprintf("%s.items: %q is not a dotted JSON path (leave it empty for the root array)", where, r.Items))
	}
	problems = append(problems, validatePlaybackPlaying(r.Playing, where+".playing")...)
	if r.User != "" && !validJSONPath(r.User) {
		problems = append(problems, fmt.Sprintf("%s.user: %q is not a dotted JSON path", where, r.User))
	}
	return problems
}

func validatePlaybackPlaying(p PlaybackPlaying, where string) []string {
	var problems []string
	if !validJSONPath(p.Field) {
		problems = append(problems, fmt.Sprintf("%s.field: %q is not a dotted JSON path", where, p.Field))
	}
	switch {
	case len(p.In) > 0 && p.Present:
		problems = append(problems, fmt.Sprintf("%s: names both in and present; choose one rule", where))
	case len(p.In) == 0 && !p.Present:
		problems = append(problems, fmt.Sprintf("%s: names no rule; set present: true or a non-empty in list", where))
	}
	seen := map[string]int{}
	for i, v := range p.In {
		at := fmt.Sprintf("%s.in[%d]", where, i)
		switch {
		case v == "":
			problems = append(problems, fmt.Sprintf("%s: is empty; name a playing value, or drop the entry", at))
			continue
		case strings.ContainsAny(v, "\r\n") || hasControl(v):
			problems = append(problems, fmt.Sprintf("%s: must be one line of text", at))
		}
		if j, dup := seen[v]; dup {
			problems = append(problems, fmt.Sprintf("%s: %q is listed twice (also in[%d])", at, v, j))
			continue
		}
		seen[v] = i
	}
	return problems
}

func validatePlaybackFormat(format string, hasLogin bool, where string) []string {
	var problems []string
	var b strings.Builder
	seenToken := false
	for rest := format; rest != ""; {
		i := strings.IndexByte(rest, '{')
		j := strings.IndexByte(rest, '}')
		if j >= 0 && (i < 0 || j < i) {
			problems = append(problems, fmt.Sprintf("%s: %q has a } with no matching {", where, format))
			return problems
		}
		if i < 0 {
			b.WriteString(rest)
			break
		}
		b.WriteString(rest[:i])
		end := strings.IndexByte(rest[i:], '}')
		if end < 0 {
			problems = append(problems, fmt.Sprintf("%s: %q has an unclosed {", where, format))
			return problems
		}
		name := rest[i+1 : i+end]
		switch name {
		case "token":
			seenToken = true
			b.WriteString("x")
		case "client":
			if !hasLogin {
				problems = append(problems, fmt.Sprintf("%s: %q names {client} without a login", where, format))
			}
			b.WriteString("x")
		default:
			problems = append(problems, fmt.Sprintf("%s: %q names unknown placeholder {%s}; only {token} and {client} exist", where, format, name))
		}
		rest = rest[i+end+1:]
	}
	if !seenToken {
		problems = append(problems, fmt.Sprintf("%s: %q names no {token}, so the credential would not be sent", where, format))
	}
	if hasControl(b.String()) {
		problems = append(problems, fmt.Sprintf("%s: must be one line of header text", where))
	}
	return problems
}

// validHeaderName reports whether s is an RFC 7230 field name.
func validHeaderName(s string) bool {
	if s == "" {
		return false
	}
	const tchar = "!#$%&'*+-.^_`|~"
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		if strings.IndexByte(tchar, c) < 0 {
			return false
		}
	}
	return true
}

// validSecretKey reports whether s is shaped like a release Secret key: a
// lowercase letter or digit, then lowercase letters, digits and hyphens.
func validSecretKey(s string) bool {
	if s == "" || len(s) > 253 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= '0' && c <= '9' || c == '-' {
			continue
		}
		return false
	}
	return true
}

// validUser reports whether s is a literal account name: letters, digits and the
// punctuation account names use, never whitespace.
func validUser(s string) bool {
	if s == "" || len(s) > 256 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' {
			continue
		}
		if strings.IndexByte("._@-", c) < 0 {
			return false
		}
	}
	return true
}

// validJSONPath reports whether s is one or more dotted JSON object keys.
func validJSONPath(s string) bool {
	if s == "" {
		return false
	}
	for _, seg := range strings.Split(s, ".") {
		if seg == "" {
			return false
		}
		for i := 0; i < len(seg); i++ {
			c := seg[i]
			if c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' {
				continue
			}
			return false
		}
	}
	return true
}

func hasControl(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < 0x20 || s[i] == 0x7f {
			return true
		}
	}
	return false
}
