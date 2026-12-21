// Package hostconf is root's config file for the host: /etc/s5n/box.yaml, beside
// the cluster record, which decides whether this box updates itself and where it
// posts notices. box writes the file once and afterwards only the one line `box
// configure` asks about (SetNoticeURL); it reads strictly, naming file, line and key,
// so a typo is a message rather than a silently ignored setting. Stdlib only, as
// bootstrap, init, update and status may not grow a YAML dependency.
package hostconf

import (
	"errors"
	"fmt"
	"io/fs"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/hostroot"
)

// FileName is root's config, beside the cluster record.
const FileName = hostroot.ConfigName

// MinInterval is the shortest interval the file accepts: anything shorter is a
// busy loop against the registry, and the timer's own jitter is ten minutes.
const MinInterval = 15 * time.Minute

// Config is what root's file says. The zero value is not the default; Defaults
// is, and Load starts there and overrides what the file sets.
type Config struct {
	// Timer says box checks for newer releases by itself. Off means no update
	// checks and no health notices.
	Timer bool
	// Interval is how often the timer checks for a newer release.
	Interval time.Duration
	// HoldBox says take no new box, the same as --hold-box on every run.
	HoldBox bool
	// PlaybackHold bounds how long an update waits for someone playing an app;
	// zero disables playback holds.
	PlaybackHold time.Duration
	// NoticeURL is where box posts a JSON notice, or empty for none. It can carry
	// a token, hence the 0600 file and Redact.
	NoticeURL string
	// Guard says the host's guard table is on, and GuardSet says the file
	// answered: an absent key is a question bootstrap asks once.
	Guard    bool
	GuardSet bool
}

// Defaults is a fresh host: the timer on, hourly, no hold, a day's playback
// hold, no notices, and no answer about the guard.
func Defaults() Config {
	return Config{Timer: true, Interval: time.Hour, HoldBox: false, PlaybackHold: 24 * time.Hour, NoticeURL: ""}
}

// Path is root's config for a box whose cluster record is at recordPath: the
// same directory, the same rule as update.FilePath.
func Path(recordPath string) string {
	return filepath.Join(filepath.Dir(recordPath), FileName)
}

// Template is the file bootstrap writes on a host that has none, byte for byte.
// Its comments are the documentation: box never rewrites them.
func Template() []byte {
	return []byte(`# box's settings for this host. box never rewrites this file; edit it by hand.
update:
  timer: on        # off: no update checks and no health notices
  interval: 1h     # how often the timer checks for a newer release; 15m at least
  hold-box: false  # true: take no new box, the same as --hold-box on every run
  playback-hold: 24h  # hold an update while someone is playing; off or 0s disables
notices:
  url: ""          # box POSTs a JSON notice here after updates and on health changes
`)
}

// Ensure writes the default file when path is missing, and never touches one that
// is there: the comments and the answers in it are root's. It reports whether it
// wrote; a stat that fails is an error, because "there is none" and "the disk did
// not answer" lead to opposite decisions about writing.
func Ensure(path string) (bool, error) {
	_, err := os.Stat(path)
	switch {
	case err == nil:
		return false, nil
	case errors.Is(err, fs.ErrNotExist):
		if err := Write(path, Template()); err != nil {
			return false, err
		}
		return true, nil
	default:
		return false, err
	}
}

// Write replaces path with data atomically, mode 0600: the notice URL can carry
// a token, so the file is root's alone.
func Write(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:forbidigo // box's own file: /etc/s5n is root's 0755, or root's --record
		return err
	}
	if err := atomicfile.Write(path, data, 0o600); err != nil {
		return fmt.Errorf("%s: %w", path, err)
	}
	return nil
}

// Load reads root's config; a missing file is the defaults, not an error, because
// a box upgraded by hand may not have one. exists says whether there was a file.
func Load(path string) (cfg Config, exists bool, err error) {
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Defaults(), false, nil
	}
	if err != nil {
		return Config{}, false, err
	}
	cfg, err = parse(path, data)
	if err != nil {
		return Config{}, true, err
	}
	return cfg, true, nil
}

// section is one of the file's two top-level keys.
type section string

const (
	sectionUpdate  section = "update"
	sectionNotices section = "notices"
	sectionGuard   section = "guard"
)

// parse reads the four keys strictly: two levels, update and notices, and their
// leaves. A key outside them, a leaf at the top level, an indented line before a
// section, a repeated key and a bad value are all errors naming file, line and
// key.
func parse(path string, data []byte) (Config, error) {
	cfg := Defaults()
	var current section
	seen := map[string]bool{}
	for i, raw := range strings.Split(string(data), "\n") {
		n := i + 1
		line := strings.TrimRight(raw, "\r")
		trimmed := strings.TrimSpace(stripComment(line))
		if trimmed == "" {
			continue
		}
		indented := line != strings.TrimLeft(line, " \t")
		key, value, ok := splitKV(trimmed)
		if !ok {
			return Config{}, fmt.Errorf("%s:%d: malformed line %q", path, n, trimmed)
		}
		if !indented {
			switch section(key) {
			case sectionUpdate, sectionNotices, sectionGuard:
				if strings.TrimSpace(value) != "" {
					return Config{}, fmt.Errorf("%s:%d: %s takes no value", path, n, key)
				}
				current = section(key)
			default:
				return Config{}, fmt.Errorf("%s:%d: unknown key %q", path, n, key)
			}
			continue
		}
		if current == "" {
			return Config{}, fmt.Errorf("%s:%d: unexpected indented line %q", path, n, trimmed)
		}
		name := string(current) + "." + key
		if seen[name] {
			return Config{}, fmt.Errorf("%s:%d: %s is set twice", path, n, name)
		}
		seen[name] = true
		v := unquote(value)
		var err error
		switch current {
		case sectionUpdate:
			switch key {
			case "timer":
				cfg.Timer, err = parseOnOff(v)
			case "interval":
				cfg.Interval, err = parseInterval(v)
			case "hold-box":
				cfg.HoldBox, err = parseOnOff(v)
			case "playback-hold":
				cfg.PlaybackHold, err = parsePlaybackHold(v)
			default:
				return Config{}, fmt.Errorf("%s:%d: unknown key %q", path, n, name)
			}
		case sectionNotices:
			switch key {
			case "url":
				cfg.NoticeURL, err = parseURL(v)
			default:
				return Config{}, fmt.Errorf("%s:%d: unknown key %q", path, n, name)
			}
		case sectionGuard:
			switch key {
			case "host":
				cfg.Guard, err = parseOnOff(v)
				cfg.GuardSet = true
			default:
				return Config{}, fmt.Errorf("%s:%d: unknown key %q", path, n, name)
			}
		}
		if err != nil {
			return Config{}, fmt.Errorf("%s:%d: %s %q %w", path, n, name, v, err)
		}
	}
	return cfg, nil
}

// parseOnOff accepts on/off and, for a shell script, true/false.
func parseOnOff(v string) (bool, error) {
	switch strings.ToLower(strings.TrimSpace(v)) {
	case "on", "true":
		return true, nil
	case "off", "false":
		return false, nil
	default:
		return false, errors.New("is not on or off")
	}
}

// parseInterval takes a Go duration of at least MinInterval, or the timer would
// hammer the registry.
func parseInterval(v string) (time.Duration, error) {
	d, err := time.ParseDuration(strings.TrimSpace(v))
	if err != nil {
		return 0, errors.New("is not a duration such as 1h or 30m")
	}
	if d < MinInterval {
		return 0, fmt.Errorf("is shorter than %s", MinInterval)
	}
	return d, nil
}

// parsePlaybackHold takes a Go duration, off or 0 as disabling the hold; a
// negative value is refused because a deadline before the start would hold
// nothing and read as a typo.
func parsePlaybackHold(v string) (time.Duration, error) {
	raw := strings.TrimSpace(v)
	if strings.EqualFold(raw, "off") {
		return 0, nil
	}
	d, err := time.ParseDuration(raw)
	if err != nil {
		return 0, errors.New("is not a duration such as 24h, or off")
	}
	if d < 0 {
		return 0, errors.New("is negative; use a positive duration, 0s or off")
	}
	return d, nil
}

// parseURL is an empty string (no notices) or an absolute http(s) address.
func parseURL(v string) (string, error) {
	raw := strings.TrimSpace(v)
	if raw == "" {
		return "", nil
	}
	if err := ValidURL(raw); err != nil {
		return "", err
	}
	return raw, nil
}

// ValidURL is the rule the notice address follows, exported for `box configure`: empty
// means no notices, anything else an absolute http(s) address.
func ValidURL(raw string) error {
	u, err := url.Parse(strings.TrimSpace(raw))
	if err != nil || u.Host == "" || (u.Scheme != "http" && u.Scheme != "https") {
		return errors.New("is not an http or https URL")
	}
	return nil
}

// splitKV splits on the first colon only, so a URL keeps its own.
func splitKV(line string) (key, value string, ok bool) {
	i := strings.Index(line, ":")
	if i < 0 {
		return "", "", false
	}
	return strings.TrimSpace(line[:i]), strings.TrimSpace(line[i+1:]), true
}

// unquote strips one layer of matching single or double quotes.
func unquote(s string) string {
	if len(s) >= 2 {
		if (s[0] == '"' && s[len(s)-1] == '"') || (s[0] == '\'' && s[len(s)-1] == '\'') {
			return s[1 : len(s)-1]
		}
	}
	return s
}

// stripComment removes a trailing comment, a `#` starting a line or following
// whitespace, outside quotes: a `#` inside a quoted value is the value's, which
// keeps a URL's fragment from cutting its line in half.
func stripComment(line string) string {
	var quote byte
	for i := 0; i < len(line); i++ {
		c := line[i]
		switch {
		case quote != 0:
			if c == quote {
				quote = 0
			}
		case c == '"' || c == '\'':
			quote = c
		case c == '#' && (i == 0 || line[i-1] == ' ' || line[i-1] == '\t'):
			return line[:i]
		}
	}
	return line
}

// SetNoticeURL rewrites the one `notices.url` line of data and keeps every other
// byte: comments, key order and the three other keys survive `box configure`'s answer.
// A file with no url line is an error -- init writes into root's file, it does not
// make one up.
func SetNoticeURL(src []byte, raw string) ([]byte, error) {
	lines := strings.Split(string(src), "\n")
	current := ""
	written := false
	for i, line := range lines {
		stripped := strings.TrimRight(line, "\r")
		cr := line[len(stripped):]
		body := stripComment(stripped)
		trimmed := strings.TrimSpace(body)
		if trimmed == "" {
			continue
		}
		indented := line != strings.TrimLeft(line, " \t")
		key, _, ok := splitKV(trimmed)
		if !ok {
			continue
		}
		if !indented {
			current = key
			continue
		}
		if current != string(sectionNotices) || key != "url" {
			continue
		}
		indent := stripped[:len(stripped)-len(strings.TrimLeft(stripped, " \t"))]
		out := indent + "url: " + strconv.Quote(strings.TrimSpace(raw))
		// The template's comment is the operator's, not box's to delete.
		if comment := strings.TrimSpace(stripped[len(body):]); comment != "" {
			out += "  " + comment
		}
		lines[i] = out + cr
		written = true
	}
	if !written {
		return nil, fmt.Errorf("%s: no %s.url line to write: box configure sets the notice address only in the file bootstrap wrote", FileName, sectionNotices)
	}
	return []byte(strings.Join(lines, "\n")), nil
}

// Redact is a notice address as box may print it: scheme and host, never path or
// query, either being able to carry the token. Anything that is not an absolute
// URL redacts to nothing rather than to itself.
func Redact(raw string) string {
	if strings.TrimSpace(raw) == "" {
		return ""
	}
	u, err := url.Parse(raw)
	if err != nil || u.Scheme == "" || u.Host == "" {
		return ""
	}
	return u.Scheme + "://" + u.Host
}

// SetGuard writes the one `guard.host` line: replaced where the file has one,
// appended as its own section where it does not, and every other byte kept. A
// file with no guard section yet is a box that has never answered the question,
// so appending is what makes the first answer stick.
func SetGuard(src []byte, on bool) ([]byte, error) {
	lines := strings.Split(string(src), "\n")
	current := ""
	for i, line := range lines {
		stripped := strings.TrimRight(line, "\r")
		cr := line[len(stripped):]
		body := stripComment(stripped)
		trimmed := strings.TrimSpace(body)
		if trimmed == "" {
			continue
		}
		indented := line != strings.TrimLeft(line, " \t")
		key, _, ok := splitKV(trimmed)
		if !ok {
			continue
		}
		if !indented {
			current = key
			continue
		}
		if current != string(sectionGuard) || key != "host" {
			continue
		}
		indent := stripped[:len(stripped)-len(strings.TrimLeft(stripped, " \t"))]
		out := indent + "host: " + onOff(on)
		if comment := strings.TrimSpace(stripped[len(body):]); comment != "" {
			out += "  " + comment
		}
		lines[i] = out + cr
		return []byte(strings.Join(lines, "\n")), nil
	}
	out := strings.TrimRight(string(src), "\n")
	if out != "" {
		out += "\n"
	}
	out += string(sectionGuard) + ":\n  host: " + onOff(on) + "\n"
	return []byte(out), nil
}

func onOff(on bool) string {
	if on {
		return "on"
	}
	return "off"
}

// SetGuardOn writes `guard.host: on` under one comment line naming the release
// that turned it on and the way back: an update turns the guard on without
// anyone answering, so the file has to carry who did and how to undo it. A file
// that already answers, `on` or `off`, is refused: only a file with no answer is
// an update's to write, and root's answer is never changed.
func SetGuardOn(src []byte, release string) ([]byte, error) {
	cfg, err := parse(FileName, src)
	if err != nil {
		return nil, err
	}
	if cfg.GuardSet {
		return nil, fmt.Errorf("%s: guard.host is already set: an update leaves root's answer alone", FileName)
	}
	by := "box"
	if release != "" {
		by = "box " + release
	}
	block := []string{
		"  # " + by + " turned this on: set host: off and run `sudo box bootstrap` to turn it off",
		"  host: on",
	}
	lines := strings.Split(string(src), "\n")
	for i, line := range lines {
		stripped := strings.TrimRight(line, "\r")
		if stripped == "" || line != strings.TrimLeft(line, " \t") {
			continue
		}
		key, _, ok := splitKV(strings.TrimSpace(stripComment(stripped)))
		if !ok || section(key) != sectionGuard {
			continue
		}
		out := append([]string{}, lines[:i+1]...)
		out = append(out, block...)
		out = append(out, lines[i+1:]...)
		return []byte(strings.Join(out, "\n")), nil
	}
	out := strings.TrimRight(string(src), "\n")
	if out != "" {
		out += "\n"
	}
	out += string(sectionGuard) + ":\n" + strings.Join(block, "\n") + "\n"
	return []byte(out), nil
}
