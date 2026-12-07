package hostguard

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/atomicfile"
)

// StatePath is where box records a host whose kernel cannot filter packets. State,
// not configuration, under the same /var/lib/s5n as the login's and k0s's own.
const StatePath = "/var/lib/s5n/guard-state"

// StateHeader is the line the state file starts with.
const StateHeader = "# box's host guard: this host's kernel cannot filter packets.\n" +
	"# box removes this file when a run writes the table.\n"

// CannotFilter is a host that cannot filter packets, and when box found out.
type CannotFilter struct {
	At time.Time
}

// ReadCannotFilter reads the record; ok is false when there is none. A file that
// is there but does not parse is still ok: the fact is the file, and the error
// says what a later run could not read.
func ReadCannotFilter(path string) (CannotFilter, bool, error) {
	raw, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return CannotFilter{}, false, nil
	}
	if err != nil {
		return CannotFilter{}, false, err
	}
	at, err := parseCannotFilter(path, raw)
	if err != nil {
		return CannotFilter{}, true, err
	}
	return CannotFilter{At: at}, true, nil
}

// parseCannotFilter is one record: comment lines and one found line, the way box
// writes it. A line box did not write is an error, never a time nobody checked.
func parseCannotFilter(path string, raw []byte) (time.Time, error) {
	var at time.Time
	var err error
	seen := false
	for i, line := range strings.Split(string(raw), "\n") {
		n := i + 1
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		value, ok := strings.CutPrefix(line, "found:")
		if !ok {
			return time.Time{}, fmt.Errorf("%s:%d: %q is not a line box wrote", path, n, line)
		}
		if seen {
			return time.Time{}, fmt.Errorf("%s:%d: found is set twice", path, n)
		}
		seen = true
		at, err = time.Parse(time.RFC3339, strings.TrimSpace(value))
		if err != nil {
			return time.Time{}, fmt.Errorf("%s:%d: %w", path, n, err)
		}
	}
	if !seen {
		return time.Time{}, fmt.Errorf("%s: no found line: box writes one", path)
	}
	return at, nil
}

// WriteCannotFilter records that this host cannot filter packets. Root's own
// 0700 tree, the file 0600: it is a fact about the host, not a setting.
func WriteCannotFilter(path string, at time.Time) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil { //nolint:forbidigo // box's state tree: /var/lib/s5n is root's 0700
		return err
	}
	body := StateHeader + "found: " + at.UTC().Format(time.RFC3339) + "\n"
	return atomicfile.Write(path, []byte(body), 0o600)
}

// ClearCannotFilter removes the record: the table was written, so this host can
// filter. Absent is not an error.
func ClearCannotFilter(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) { //nolint:forbidigo // box's state tree: /var/lib/s5n is root's 0700
		return err
	}
	return nil
}
