package hostconf

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
)

// The two units that make `box update` run by itself, and where systemd reads them.
const (
	// UnitDir is systemd's own directory for unit files.
	UnitDir = "/etc/systemd/system"
	// ServiceFile runs one update.
	ServiceFile = "box-update.service"
	// TimerFile wakes it.
	TimerFile = "box-update.timer"
	// GuardFile loads the host's guard table before the cluster starts: at boot
	// the API is not up, so the inputs come from the file beside the record.
	GuardFile = "box-host-guard.service"
)

// WakeInterval is how often the timer wakes box, not the check interval: box
// decides from root's config whether a wake has anything to do, so the interval
// is an edit in box.yaml and never in systemd.
const WakeInterval = 15

// Units is where the timer's two files go and how they are turned on. It is an
// interface so bootstrap's tests assert on what it wrote without touching systemd.
type Units interface {
	// Install writes both update unit files and reports whether either changed.
	Install(service, timer []byte) (bool, error)
	// Enable makes systemd read the files and start the timer. It is not called
	// when nothing changed: reloading untouched units only looks like work.
	Enable(ctx context.Context) error
	// InstallGuard writes the boot unit that loads the guard, reporting whether
	// it changed.
	InstallGuard(unit []byte) (bool, error)
	// EnableGuard makes systemd enable the guard at boot.
	EnableGuard(ctx context.Context) error
	// RemoveGuard deletes the unit and, where box runs systemctl, disables and
	// stops it: its ExecStop is what unloads the table.
	RemoveGuard(ctx context.Context) (bool, error)
	ReadUpdatePaths() (grant, values string, ok bool, err error)
	SetUpdatePaths(ctx context.Context, grant, values string) (bool, error)
}

// UnitFiles renders the two units for one box: the binary, and the three paths
// this bootstrap or init run used, so the timer updates the seedbox just
// installed. The service is a oneshot that runs as root (systemd's default) with
// no timeout: an update can wait out an app's thirty-minute startup budget, and
// systemd's ninety-second default would kill it in the middle of a migration.
func UnitFiles(boxPath, record, grant, values string) (service, timer []byte) {
	var s strings.Builder
	s.WriteString("[Unit]\n")
	s.WriteString("Description=s5n: check for a newer release\n")
	s.WriteString("Wants=network-online.target\n")
	s.WriteString("After=network-online.target\n\n")
	s.WriteString("[Service]\n")
	s.WriteString("Type=oneshot\n")
	s.WriteString("# An update can wait out an app's thirty-minute startup budget.\n")
	s.WriteString("TimeoutStartSec=0\n")
	s.WriteString("ExecStart=")
	for _, arg := range []string{
		boxPath, "update", "--timer",
		"--record", record, "--grant", grant, "--values", values,
	} {
		s.WriteString(execArg(arg))
		s.WriteString(" ")
	}
	s.WriteString("\n")

	var t strings.Builder
	t.WriteString("[Unit]\n")
	fmt.Fprintf(&t, "Description=s5n: wake box every %d minutes to check for a newer release\n", WakeInterval)
	t.WriteString("\n[Timer]\n")
	t.WriteString("OnBootSec=10min\n")
	fmt.Fprintf(&t, "OnUnitActiveSec=%dmin\n", WakeInterval)
	t.WriteString("RandomizedDelaySec=10min\n")
	t.WriteString("\n[Install]\n")
	t.WriteString("WantedBy=timers.target\n")

	return []byte(s.String()), []byte(t.String())
}

// execArg is one ExecStart argument: systemd splits the line on whitespace and
// understands double quotes, so a path with a space has to be quoted or box would
// start as two commands.
func execArg(arg string) string {
	if arg != "" && !strings.ContainsAny(arg, " \t\n\"'\\") {
		return arg
	}
	return strconv.Quote(arg)
}

// DirUnits writes the units into a directory. EnableWith is the difference
// between the two kinds: systemctl for real systemd, nil for --unit-dir, whose
// files are for another host.
type DirUnits struct {
	Dir string
	// EnableWith is what turns the timer on. Nil writes the files and stops
	// there.
	EnableWith func(ctx context.Context) error
	// GuardWith is what enables the guard at boot. Nil is a directory for
	// another host, where nothing runs.
	GuardWith  func(ctx context.Context) error
	ReloadWith func(ctx context.Context) error
}

// Install writes each file whose bytes are not already there, mode 0644: systemd
// reads a unit file, not root alone. A file that is the same keeps its mtime.
func (d DirUnits) Install(service, timer []byte) (bool, error) {
	changed := false
	for _, f := range []struct {
		name string
		data []byte
	}{
		{ServiceFile, service},
		{TimerFile, timer},
	} {
		wrote, err := writeIfChanged(filepath.Join(d.Dir, f.name), f.data)
		if err != nil {
			return changed, err
		}
		changed = changed || wrote
	}
	return changed, nil
}

// Enable asks systemd to read the files and to start the timer now.
func (d DirUnits) Enable(ctx context.Context) error {
	if d.EnableWith == nil {
		return nil
	}
	return d.EnableWith(ctx)
}

// Systemd is the units where systemd reads them, with the two commands that turn
// them on.
func Systemd() DirUnits {
	return DirUnits{Dir: UnitDir, EnableWith: systemctlEnable, GuardWith: systemctlEnableGuard, ReloadWith: systemdReload}
}

// InstallGuard writes the boot unit, mode 0644 like the timer's.
func (d DirUnits) InstallGuard(unit []byte) (bool, error) {
	return writeIfChanged(filepath.Join(d.Dir, GuardFile), unit)
}

// EnableGuard asks systemd to read the file and enable it at boot.
func (d DirUnits) EnableGuard(ctx context.Context) error {
	if d.GuardWith == nil {
		return nil
	}
	return d.GuardWith(ctx)
}

// RemoveGuard deletes box's unit and, where systemd is this host's, disables and
// stops it. A file that is not there is not a change.
func (d DirUnits) RemoveGuard(ctx context.Context) (bool, error) {
	path := filepath.Join(d.Dir, GuardFile)
	removed := false
	if err := os.Remove(path); err == nil { //nolint:forbidigo // the unit directory: /etc/systemd/system is root's 0755, or root's --unit-dir
		removed = true
	} else if !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if d.GuardWith == nil {
		return removed, nil
	}
	if out, err := exec.CommandContext(ctx, "systemctl", "disable", "--now", GuardFile).CombinedOutput(); err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return removed, fmt.Errorf("systemctl disable --now %s: %w", GuardFile, err)
		}
		return removed, fmt.Errorf("systemctl disable --now %s: %v: %s", GuardFile, err, msg)
	}
	return true, nil
}

// systemctlEnableGuard reloads systemd and enables the boot unit. It is not
// started here: this run has just written the table the unit would write.
func systemctlEnableGuard(ctx context.Context) error {
	if err := systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	return systemctl(ctx, "enable", GuardFile)
}

// systemctlEnable is `systemctl daemon-reload` then `enable --now
// box-update.timer`: the first makes systemd read the files, the second starts the
// timer now and at every boot.
func systemctlEnable(ctx context.Context) error {
	if err := systemctl(ctx, "daemon-reload"); err != nil {
		return err
	}
	return systemctl(ctx, "enable", "--now", TimerFile)
}

// systemctl runs one systemctl command and quotes what it said when it fails.
func systemctl(ctx context.Context, args ...string) error {
	cmd := exec.CommandContext(ctx, "systemctl", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		msg := strings.TrimSpace(string(out))
		if msg == "" {
			return fmt.Errorf("systemctl %s: %w", strings.Join(args, " "), err)
		}
		return fmt.Errorf("systemctl %s: %v: %s", strings.Join(args, " "), err, msg)
	}
	return nil
}

// GuardUnit renders the boot unit for one box: the guard's table loaded before
// the cluster starts, and unloaded when the unit stops. systemd ordering is the
// part that matters -- Before=network-pre.target is what puts the table up
// before k0s, proven on a reboot rather than assumed.
func GuardUnit(boxPath, record string) []byte {
	var b strings.Builder
	b.WriteString("[Unit]\n")
	b.WriteString("Description=s5n: keep host processes out of the pod network\n")
	b.WriteString("DefaultDependencies=no\n")
	b.WriteString("After=local-fs.target\n")
	b.WriteString("Before=network-pre.target\n")
	b.WriteString("Wants=network-pre.target\n\n")
	b.WriteString("[Service]\n")
	b.WriteString("Type=oneshot\n")
	b.WriteString("RemainAfterExit=yes\n")
	b.WriteString("ExecStart=")
	for _, arg := range []string{boxPath, "host-guard", "load", "--record", record} {
		b.WriteString(execArg(arg))
		b.WriteString(" ")
	}
	b.WriteString("\nExecStop=")
	for _, arg := range []string{boxPath, "host-guard", "unload", "--record", record} {
		b.WriteString(execArg(arg))
		b.WriteString(" ")
	}
	b.WriteString("\n\n[Install]\n")
	b.WriteString("WantedBy=multi-user.target\n")
	return []byte(b.String())
}

func (d DirUnits) ReadUpdatePaths() (grant, values string, ok bool, err error) {
	return ReadUpdateUnit(d.Dir)
}

func (d DirUnits) SetUpdatePaths(ctx context.Context, grant, values string) (bool, error) {
	path := filepath.Join(d.Dir, ServiceFile)
	if _, err := os.Stat(path); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	changed, err := SetUpdateUnit(d.Dir, grant, values)
	if err != nil || d.ReloadWith == nil {
		return changed, err
	}
	if err := d.ReloadWith(ctx); err != nil {
		return changed, err
	}
	return changed, nil
}

func systemdReload(ctx context.Context) error {
	return systemctl(ctx, "daemon-reload")
}

func ReadUpdateUnit(dir string) (grant, values string, ok bool, err error) {
	path := filepath.Join(dir, ServiceFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return "", "", false, nil
		}
		return "", "", false, err
	}
	tokens, err := execStartTokens(string(data), path)
	if err != nil {
		return "", "", false, err
	}
	grant, _, _, err = replaceOrReadExecArg(tokens, "--grant", "")
	if err != nil {
		return "", "", false, fmt.Errorf("%s: %w", path, err)
	}
	values, _, _, err = replaceOrReadExecArg(tokens, "--values", "")
	if err != nil {
		return "", "", false, fmt.Errorf("%s: %w", path, err)
	}
	return grant, values, true, nil
}

func SetUpdateUnit(dir, grant, values string) (bool, error) {
	path := filepath.Join(dir, ServiceFile)
	data, err := os.ReadFile(path)
	if err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return false, nil
		}
		return false, err
	}
	text := string(data)
	tokens, err := execStartTokens(text, path)
	if err != nil {
		return false, err
	}
	type edit struct {
		start, end int
		text       string
	}
	var edits []edit
	for _, pair := range []struct{ name, value string }{
		{"--grant", grant},
		{"--values", values},
	} {
		old, found, span, err := replaceOrReadExecArg(tokens, pair.name, pair.value)
		if err != nil {
			return false, fmt.Errorf("%s: %w", path, err)
		}
		if found && old != pair.value {
			edits = append(edits, edit(span))
		}
	}
	if len(edits) == 0 {
		return false, nil
	}
	if len(edits) == 2 && edits[0].start > edits[1].start {
		edits[0], edits[1] = edits[1], edits[0]
	}
	out := text
	for i := len(edits) - 1; i >= 0; i-- {
		e := edits[i]
		out = out[:e.start] + e.text + out[e.end:]
	}
	if err := atomicfile.Write(path, []byte(out), 0o644); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	return true, nil
}

type execToken struct {
	start, end int
	raw, value string
}

func execStartTokens(text, path string) ([]execToken, error) {
	start := -1
	search := 0
	for {
		i := strings.Index(text[search:], "ExecStart=")
		if i < 0 {
			break
		}
		pos := search + i
		if pos == 0 || text[pos-1] == '\n' {
			start = pos + len("ExecStart=")
			break
		}
		search = pos + 1
	}
	if start < 0 {
		return nil, fmt.Errorf("%s: ExecStart is missing", path)
	}
	end := strings.IndexByte(text[start:], '\n')
	if end < 0 {
		end = len(text)
	} else {
		end += start
	}
	return splitExecArgs(text[start:end], start, path)
}

//nolint:gocognit // the quoted and unquoted forms of ExecStart arguments
func splitExecArgs(s string, base int, path string) ([]execToken, error) {
	var out []execToken
	for i := 0; i < len(s); {
		for i < len(s) && (s[i] == ' ' || s[i] == '\t' || s[i] == '\r') {
			i++
		}
		if i >= len(s) {
			break
		}
		start := i
		var value string
		if s[i] == '"' {
			i++
			escaped := false
			for i < len(s) {
				if escaped {
					escaped = false
					i++
					continue
				}
				if s[i] == '\\' {
					escaped = true
					i++
					continue
				}
				if s[i] == '"' {
					i++
					break
				}
				i++
			}
			if i > len(s) || s[i-1] != '"' {
				return nil, fmt.Errorf("%s: ExecStart has an unclosed quote", path)
			}
			raw := s[start:i]
			unquoted, err := strconv.Unquote(raw)
			if err != nil {
				return nil, fmt.Errorf("%s: ExecStart has a bad quoted argument: %w", path, err)
			}
			value = unquoted
		} else {
			for i < len(s) && s[i] != ' ' && s[i] != '\t' && s[i] != '\r' {
				i++
			}
			raw := s[start:i]
			value = raw
		}
		out = append(out, execToken{start: base + start, end: base + i, raw: s[start:i], value: value})
	}
	return out, nil
}

type execSpan struct {
	start, end int
	text       string
}

func replaceOrReadExecArg(tokens []execToken, name, replacement string) (string, bool, execSpan, error) {
	for i, t := range tokens {
		if t.value == name {
			if i+1 >= len(tokens) {
				return "", true, execSpan{}, fmt.Errorf("ExecStart has no value after %s", name)
			}
			next := tokens[i+1]
			if replacement == "" {
				return next.value, true, execSpan{}, nil
			}
			return next.value, true, execSpan{next.start, next.end, execArg(replacement)}, nil
		}
		if strings.HasPrefix(t.value, name+"=") {
			old := strings.TrimPrefix(t.value, name+"=")
			if replacement == "" {
				return old, true, execSpan{}, nil
			}
			return old, true, execSpan{t.start, t.end, name + "=" + execArg(replacement)}, nil
		}
	}
	return "", false, execSpan{}, nil
}

// Install renders the timer's units and puts them where units says; changed
// decides whether systemd is asked to reload.
func Install(ctx context.Context, units Units, boxPath, record, grant, values string) (changed bool, err error) {
	service, timer := UnitFiles(boxPath, record, grant, values)
	changed, err = units.Install(service, timer)
	if err != nil {
		return false, err
	}
	if !changed {
		return false, nil
	}
	return true, units.Enable(ctx)
}

// writeIfChanged writes data unless the file already holds exactly those bytes,
// reporting whether it wrote. A file that cannot be read is rewritten rather than
// refused: the unit is box's, and its content is the answer.
func writeIfChanged(path string, data []byte) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && string(old) == string(data) {
		return false, nil
	} else if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return false, err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil { //nolint:forbidigo // the unit directory: /etc/systemd/system is root's 0755, or root's --unit-dir
		return false, err
	}
	if err := atomicfile.Write(path, data, 0o644); err != nil {
		return false, fmt.Errorf("%s: %w", path, err)
	}
	return true, nil
}
