// Package rtorrent rewrites what a migrated rTorrent stored about paths: the person's
// rc, the session files beside it, and ruTorrent's per-user settings caches. A torrent
// that kept the source's paths finds none of its files and rechecks from zero, with the
// copies right there.
//
// A 0.16 session is three files per torrent: <hash>.torrent (the metainfo),
// <hash>.torrent.rtorrent (the rtorrent keys, where d.directory.set stores "directory",
// src/core/download.cc:145 at v0.16.29) and <hash>.torrent.libtorrent_resume, which the
// loader reads beside the metainfo (src/core/download_factory.cc:192-205;
// src/session/download_storer.cc:209-236 writes the three). The chart reads its own
// sessions/, so all three are written there, and only the keys this package names change.
package rtorrent

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/migrate/bencode"
	"github.com/swizzin/s5n/internal/migrate/phpser"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

func init() { rewrite.Register("rtorrent", rewriter{}) }

const (
	// rcRel is the file the chart's rc imports and its init container seeds.
	rcRel = "rtorrent.rc"
	// rcDotRel is where a person's own rTorrent kept it at home.
	rcDotRel = ".rtorrent.rc"
	// sessionsRel is the chart's session.path.
	sessionsRel = "sessions"
	// dotSessionsRel is a source's ~/.sessions layout.
	dotSessionsRel = ".sessions"
	// rutorrentRel is the app's profile root under /config.
	rutorrentRel = "rutorrent"
	// settingsRel is the per-user profile's settings directory
	// (php/utility/fileutil.php:63-87 at v5.3.28).
	settingsRel = "share/users/*/settings/*.dat"
)

// The canonical names whose old spellings the table below also holds, and the two
// commands dropLine and rewriteValue name.
const (
	cmdPortRange        = "network.listen.port.range"
	cmdPortRangeSet     = "network.listen.port.range.set"
	cmdPortRandom       = "network.listen.port.random"
	cmdPortRandomSet    = "network.listen.port.random.set"
	cmdSchedule         = "schedule"
	cmdSchedule2        = "schedule2"
	cmdDirectoryDefault = "directory.default.set"
	cmdDirectory        = "directory"
)

// The old command names a pre-0.16 rc uses and the canonical 0.16 name each became.
// The redirects exist only behind method.use_deprecated (-D), which 0.16.18+ aborts
// on (src/main.cc:330-443 at v0.16.29; apps/rtorrent/README.md, "0.16's RPC renames").
var renamed = map[string]string{
	"network.port_range":        cmdPortRange,
	"network.port_range.set":    cmdPortRangeSet,
	"network.port_random":       cmdPortRandom,
	"network.port_random.set":   cmdPortRandomSet,
	"port_range":                cmdPortRange,
	"port_range.set":            cmdPortRangeSet,
	"port_random":               cmdPortRandom,
	"port_random.set":           cmdPortRandomSet,
	"execute2":                  "execute",
	"schedule2":                 "schedule",
	"schedule_remove2":          "schedule.remove",
	"d.multicall2":              "d.multicall",
	"dht":                       "dht.mode.set",
	"session":                   "session.path.set",
	cmdDirectory:                cmdDirectoryDefault,
	"bind":                      "network.bind_address.set",
	"ip":                        "network.local_address.set",
	"max_peers":                 "throttle.max_peers.normal.set",
	"max_peers_seed":            "throttle.max_peers.seed.set",
	"min_peers":                 "throttle.min_peers.normal.set",
	"min_peers_seed":            "throttle.min_peers.seed.set",
	"max_uploads":               "throttle.max_uploads.set",
	"min_uploads":               "throttle.min_uploads.set",
	"max_downloads":             "throttle.max_downloads.set",
	"min_downloads":             "throttle.min_downloads.set",
	"connection_leech":          "protocol.connection.leech.set",
	"connection_seed":           "protocol.connection.seed.set",
	"network.http.max_open":     "network.http.max_total_connections",
	"network.http.max_open.set": "network.http.max_total_connections.set",
	"max_memory_usage":          "pieces.memory.max.set",
	"network.max_open_sockets":  "system.sockets.max_size.set",
	"network.open_sockets":      "system.sockets.size",
}

// boxOwned are the commands the chart's rc writes after the person's import, so a line
// the source had would be overridden: dropping it makes the report say what happened
// instead of leaving a dead setting behind.
var boxOwned = map[string]bool{
	"system.daemon.set":       true,
	"network.scgi.open_local": true,
	"network.scgi.open_port":  true,
	"scgi_local":              true,
	"scgi_port":               true,
	"session.path.set":        true,
	"session":                 true,
	"directory.default.set":   true,
	cmdDirectory:              true,
	cmdPortRange:              true,
	cmdPortRangeSet:           true,
	cmdPortRandom:             true,
	cmdPortRandomSet:          true,
	"network.port_range":      true,
	"network.port_range.set":  true,
	"network.port_random":     true,
	"network.port_random.set": true,
	"port_range":              true,
	"port_range.set":          true,
	"port_random":             true,
	"port_random.set":         true,
}

// rTorrent refuses to start on a command it doesn't have
// (https://github.com/rakshasa/rtorrent/blob/v0.16.30/src/command_local.cc).
var goneCommands = map[string]bool{
	"encoding.add":  true,
	"encoding_list": true,
}

// stateKeys are the rtorrent keys whose string is a stored path, so an unmatched one is
// a gap rather than some other text beginning with a slash.
var stateKeys = map[string]bool{
	cmdDirectory:     true,
	"directory_base": true,
	"tied_to_file":   true,
	"path":           true,
}

// PeerPort reads the first port of the range the source's rc announced, or says it
// named none. Only that port is kept: the chart's rc listens on one port
// (charts/s5n/templates/workloads.yaml:186), so the rest of a range has no line to
// survive on.
func PeerPort(dir string) (int, bool) {
	for _, name := range []string{rcRel, rcDotRel} {
		raw, err := os.ReadFile(filepath.Join(dir, name))
		if err != nil {
			continue
		}
		if port := PortRange(raw); port > 0 {
			return port, true
		}
		return 0, false
	}
	return 0, false
}

// SessionPath is the session directory the source's rc names with
// session.path.set or its older session spelling; "" when it names none. The
// last line wins, as rTorrent runs the rc top to bottom.
func SessionPath(data []byte) string {
	session := ""
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case "session.path.set", "session":
			v := strings.TrimSpace(value)
			quoted := false
			if len(v) >= 2 && ((v[0] == '"' && v[len(v)-1] == '"') || (v[0] == '\'' && v[len(v)-1] == '\'')) {
				quoted = true
				v = strings.TrimSpace(v[1 : len(v)-1])
			}
			if v == "" {
				session = ""
				continue
			}
			// An rc expression such as (cat, (cfg.session)) cannot be evaluated
			// here; leave the source to the existing name fallback. The last line
			// still wins, so an expression after a literal clears it.
			if !quoted && (strings.HasPrefix(v, "(") || strings.ContainsAny(v, " \t,")) {
				session = ""
				continue
			}
			session = v
		}
	}
	return session
}

// PortRange is the first number of the range an rc line sets, under the canonical 0.16
// name (src/command_network.cc:319-324 at v0.16.29) or the older spelling a pre-0.16 or
// swizzin rc holds; 0 when it names none.
func PortRange(data []byte) int {
	for _, line := range strings.Split(string(data), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		key, value, ok := strings.Cut(line, "=")
		if !ok {
			continue
		}
		switch strings.TrimSpace(key) {
		case cmdPortRangeSet, "network.port_range.set", "port_range.set":
			first, _, _ := strings.Cut(strings.TrimSpace(value), "-")
			if p, err := strconv.Atoi(strings.TrimSpace(first)); err == nil && p > 0 && p <= 65535 {
				return p
			}
		}
	}
	return 0
}

type rewriter struct{}

func (rewriter) Check(_ context.Context, in rewrite.Input) (rewrite.Report, error) {
	a, err := analyse(in)
	if err != nil {
		return rewrite.Report{}, err
	}
	return a.report(), nil
}

func (rewriter) Write(_ context.Context, in rewrite.Input) (rewrite.Report, error) {
	a, err := analyse(in)
	if err != nil {
		return rewrite.Report{}, err
	}
	if len(a.uncovered) > 0 {
		return rewrite.Report{}, &plan.UncoveredError{Paths: a.uncovered}
	}
	if err := a.apply(); err != nil {
		return rewrite.Report{}, err
	}
	return a.report(), nil
}

type changeKey struct{ file, where, what string }

type outFile struct {
	data []byte
	mode fs.FileMode
}

type analysis struct {
	in        rewrite.Input
	changes   map[changeKey]int
	uncovered []plan.Uncovered
	notes     []string
	rc        []byte
	rcMode    fs.FileMode
	// rcPath is the file the source spelled it as; the box always gets rtorrent.rc.
	rcPath   string
	sessions map[string]outFile
	settings map[string]outFile
	// sessionPath is the session.path.set (or older session) value the source
	// rc held; empty when the rc named none.
	sessionPath string
	// sourceSessionsRel is the staged source session directory to remove once
	// its files are in sessions/, empty when there is none or it is sessions/.
	sourceSessionsRel string
	// stopped is the torrents a rehearsal wrote stopped, by hash: a session's three
	// files are one torrent.
	stopped map[string]bool
}

func analyse(in rewrite.Input) (*analysis, error) {
	a := &analysis{in: in, changes: map[changeKey]int{}, sessions: map[string]outFile{}, settings: map[string]outFile{}, stopped: map[string]bool{}}
	if err := a.rcFile(); err != nil {
		return nil, err
	}
	if err := a.sessionFiles(); err != nil {
		return nil, err
	}
	if err := a.rutorrentFiles(); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *analysis) note(file, where, what string) {
	a.changes[changeKey{file, where, what}]++
}

func (a *analysis) gap(file, key, path string) {
	a.uncovered = append(a.uncovered, plan.Uncovered{App: a.in.App, File: file, Key: key, Path: path})
}

// rcFile finds the person's rc and rewrites it. The chart imports /config/rtorrent.rc,
// so a source's .rtorrent.rc is written under that name.
func (a *analysis) rcFile() error {
	for _, name := range []string{rcRel, rcDotRel} {
		p := filepath.Join(a.in.Dir, name)
		info, err := os.Stat(p)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		a.sessionPath = SessionPath(raw)
		out, changed := a.rewriteRC(string(raw))
		a.rcPath = name
		a.rcMode = info.Mode().Perm()
		if changed || name != rcRel {
			a.rc = []byte(out)
		}
		return nil
	}
	return fmt.Errorf("no %s or %s under %s; rTorrent writes the first on its start", rcRel, rcDotRel, a.in.Dir)
}

func (a *analysis) rewriteRC(body string) (string, bool) {
	lines := strings.SplitAfter(body, "\n")
	changed := false
	for i, line := range lines {
		trimmed := strings.TrimSpace(strings.TrimSuffix(line, "\n"))
		if trimmed == "" || strings.HasPrefix(trimmed, "#") {
			continue
		}
		key, value, ok := strings.Cut(trimmed, "=")
		if !ok {
			continue
		}
		key = strings.TrimSpace(key)
		value = strings.TrimSpace(value)
		if dropLine(key, value) {
			a.note(rcRel, key, "dropped")
			// Keep the line's newline so the file's shape survives.
			lines[i] = ""
			changed = true
			continue
		}
		lineChanged := false
		canonical, renamedKey := renamed[key]
		if renamedKey {
			a.note(rcRel, key, "command")
			key = canonical
			lineChanged = true
		}
		if lead, program, rest, ok := executeCommand(key, value); ok {
			if next, moved := a.rewriteProgram(key, lead, program, rest, value); moved {
				value = next
				lineChanged = true
			}
		}
		next, pathChanged := a.rewriteValue(rcRel, key, value)
		if pathChanged {
			value = next
			lineChanged = true
		}
		if !lineChanged {
			continue
		}
		changed = true
		indent := line[:len(line)-len(strings.TrimLeft(line, " \t"))]
		lines[i] = indent + key + " = " + value + "\n"
	}
	return strings.Join(lines, ""), changed
}

// dropLine is a source line the chart's rc overwrites anyway. The session mkdir and the
// socket chmod are box's own execute lines, and an old one names the source's paths.
func dropLine(key, value string) bool {
	if boxOwned[key] || goneCommands[key] {
		return true
	}
	if key == cmdSchedule || key == cmdSchedule2 {
		return strings.Contains(value, "chmod_scgi_socket") || strings.Contains(value, "execute2=chmod")
	}
	if key != "execute" && key != "execute.nothrow" && key != "execute2" {
		return false
	}
	// swizzin starts ruTorrent's plugin init from the rc; box seeds the per-user
	// plugins.ini and ruTorrent refreshes its plugins on the page, so the line would
	// only run a PHP path the image does not have.
	if strings.Contains(value, "initplugins.php") {
		return true
	}
	first, rest, _ := strings.Cut(value, ",")
	switch strings.TrimSpace(first) {
	case "chmod":
		return strings.Contains(rest, ".sock") || strings.Contains(rest, "rpc") || strings.Contains(rest, "scgi")
	case "mkdir":
		return strings.Contains(rest, "session")
	}
	return false
}

// imagePrograms are the programs an execute line runs that the image keeps under another
// spelling, by the name its binary starts with: Alpine's php carries its version
// (/usr/bin/php84, or a source's /usr/bin/php7.4), and the image links /usr/local/bin/php
// for the plugin scripts (apps/rtorrent/Dockerfile at 0.16.29).
var imagePrograms = []struct{ name, path string }{
	{"php", "/usr/local/bin/php"},
}

// executeCommand splits an execute line's value into the program it runs and the rest:
// rTorrent takes the first argument as the command, and a source may spell it in braces
// or quotes, which the line keeps (swizzin's own rc has `execute = {sh,-c,…}`).
func executeCommand(key, value string) (lead, program, rest string, ok bool) {
	if key != "execute" && key != "execute.nothrow" {
		return "", "", "", false
	}
	cut := strings.IndexAny(value, ", \t")
	if cut < 0 {
		cut = len(value)
	}
	first := strings.TrimLeft(value[:cut], `{"'`)
	return value[:cut-len(first)], first, value[cut:], first != ""
}

// imageProgram is the path the chart's image keeps one program at, and whether it has it
// at all: a program is named by its base name without the version a distribution adds
// (php84 is php, php7.4 is php).
func imageProgram(program string) (string, bool) {
	base := program
	if i := strings.LastIndex(base, "/"); i >= 0 {
		base = base[i+1:]
	}
	for _, p := range imagePrograms {
		if base == p.name || isVersionSuffix(strings.TrimPrefix(base, p.name)) {
			return p.path, true
		}
	}
	return "", false
}

// isVersionSuffix reports whether s is only the digits and dots a distribution puts after
// a program's name in its binary (php84, php7.4), and at least one of them.
func isVersionSuffix(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if (s[i] < '0' || s[i] > '9') && s[i] != '.' {
			return false
		}
	}
	return true
}

// isProgramDir reports whether a path is one a source's install keeps its programs in:
// an execute line running one is a hook this box has to place, not a data path it can
// move.
func isProgramDir(path string) bool {
	for _, dir := range []string{"/bin/", "/sbin/", "/usr/bin/", "/usr/sbin/", "/usr/local/bin/", "/usr/local/sbin/", "/opt/"} {
		if strings.HasPrefix(path, dir) {
			return true
		}
	}
	return false
}

// rewriteProgram rewrites the program an execute line runs to the path the chart's image
// has it at, and a program the image does not have is a gap naming the line: a spawn
// failure throws whatever the flag, execute.nothrow included (src/rpc/exec_file.cc:67,130
// at v0.16.29), so a line the box cannot place can stop the daemon at its rc's import.
func (a *analysis) rewriteProgram(key, lead, program, rest, value string) (string, bool) {
	if !strings.HasPrefix(program, "/") {
		// A bare command is looked up on the daemon's PATH, which is the image's.
		return value, false
	}
	if to, ok := imageProgram(program); ok {
		if to == program {
			return value, false
		}
		a.note(rcRel, "execute", "path")
		return lead + to + rest, true
	}
	if moved, covered := a.in.Plan.Rewrite(a.in.App, program); covered {
		if moved == program {
			return value, false
		}
		a.note(rcRel, "execute", "path")
		return lead + moved + rest, true
	}
	if isProgramDir(program) {
		// The key is the whole line and the path is the program it runs: the plan
		// then settles a real path, and its row still shows the line to go and look
		// at.
		a.gap(rcRel, strings.TrimSpace(key+" = "+value), program)
	}
	return value, false
}

// rewriteValue rewrites the absolute paths a value holds that the plan covers, and
// reports the ones on a path-bearing key that it does not.
func (a *analysis) rewriteValue(file, key, value string) (string, bool) {
	var b strings.Builder
	changed := false
	for i := 0; i < len(value); {
		if value[i] != '/' {
			b.WriteByte(value[i])
			i++
			continue
		}
		if i > 0 && !isPathStart(value[i-1]) {
			b.WriteByte(value[i])
			i++
			continue
		}
		end := i
		for end < len(value) && !isPathEnd(value[end]) {
			end++
		}
		stored := value[i:end]
		if to, ok := a.in.Plan.Rewrite(a.in.App, stored); ok {
			if to != stored {
				a.note(file, key, "path")
				changed = true
			}
			b.WriteString(to)
		} else {
			if stateKeys[key] || ((key == cmdSchedule || key == cmdSchedule2) && strings.Contains(value, "watch_directory")) {
				a.gap(file, key, stored)
			}
			b.WriteString(stored)
		}
		i = end
	}
	return b.String(), changed
}

func isPathStart(c byte) bool {
	return c == '=' || c == ',' || c == ' ' || c == '\t' || c == '"' || c == '\''
}
func isPathEnd(c byte) bool {
	return c == ',' || c == ' ' || c == '\t' || c == '\n' || c == '"' || c == '\'' || c == ';' || c == '{' || c == '}'
}

func (a *analysis) sessionFiles() error {
	dir, rel, err := a.sessionsDir()
	if err != nil {
		return err
	}
	if dir == "" {
		return nil
	}
	entries, err := os.ReadDir(dir)
	if err != nil {
		return fmt.Errorf("read %s: %w", rel, err)
	}
	for _, e := range entries {
		if !e.Type().IsRegular() || !isSessionFile(e.Name()) {
			continue
		}
		if err := a.sessionFile(dir, rel, e); err != nil {
			return err
		}
	}
	return nil
}

// sessionsDir settles the source's session directory: the one the rc names when
// it names one (a missing named directory is a refusal), else sessions/ or
// .sessions/ with the populated one preferred when both exist.
func (a *analysis) sessionsDir() (dir, rel string, err error) {
	if a.sessionPath != "" {
		dir, rel, err := a.stagedSessionDir(a.sessionPath)
		if err != nil {
			return "", "", err
		}
		if rel != sessionsRel {
			a.sourceSessionsRel = rel
		}
		return dir, rel, nil
	}
	type candidate struct {
		dir, rel  string
		populated bool
	}
	var found []candidate
	for _, name := range []string{sessionsRel, dotSessionsRel} {
		p := filepath.Join(a.in.Dir, name)
		if info, err := os.Stat(p); err == nil && info.IsDir() {
			found = append(found, candidate{dir: p, rel: name, populated: sessionDirPopulated(p)})
		}
	}
	switch len(found) {
	case 0:
		return "", "", nil
	case 1:
		if found[0].rel != sessionsRel {
			a.sourceSessionsRel = found[0].rel
		}
		return found[0].dir, found[0].rel, nil
	default:
		first, second := found[0], found[1]
		if first.populated && second.populated {
			return "", "", fmt.Errorf("both %s/ and %s/ have session files. Move one aside, then run this again", sessionsRel, dotSessionsRel)
		}
		chosen := first
		if !first.populated && second.populated {
			chosen = second
		}
		if chosen.rel != sessionsRel {
			a.sourceSessionsRel = chosen.rel
		}
		return chosen.dir, chosen.rel, nil
	}
}

// stagedSessionDir maps the session path the source rc named onto the staged
// config root. A named directory that is not there is a refusal, never a silent
// empty copy.
func (a *analysis) stagedSessionDir(raw string) (dir, rel string, err error) {
	sessionPath := a.expandSessionPath(raw)
	sessionPath = path.Clean(sessionPath)
	if !path.IsAbs(sessionPath) {
		rel = path.Clean(sessionPath)
		if rel == "." || rel == ".." || strings.HasPrefix(rel, "../") {
			return "", "", fmt.Errorf("session.path.set is %s, which is not a directory in the source's config", raw)
		}
		staged := filepath.Join(a.in.Dir, filepath.FromSlash(rel))
		if !isSessionDir(staged) {
			return "", "", missingSessionDir(raw, rel)
		}
		return staged, rel, nil
	}
	var candidates []string
	app := a.in.Plan.Apps[a.in.App]
	for _, home := range []string{app.HomeHost, app.Home} {
		if home == "" {
			continue
		}
		if rel, ok := sessionRelUnder(home, sessionPath); ok && rel != "." {
			candidates = append(candidates, rel)
		}
	}
	if rel, ok := sessionRelUnder("/config", sessionPath); ok && rel != "." {
		candidates = append(candidates, rel)
	}
	if len(candidates) == 0 {
		if base := path.Base(sessionPath); base != "." && base != "/" && base != ".." {
			candidates = append(candidates, base)
		}
	}
	seen := map[string]bool{}
	var looked []string
	for _, rel := range candidates {
		if seen[rel] {
			continue
		}
		seen[rel] = true
		looked = append(looked, rel)
		staged := filepath.Join(a.in.Dir, filepath.FromSlash(rel))
		if isSessionDir(staged) {
			return staged, rel, nil
		}
	}
	where := raw
	if len(looked) > 0 {
		where = looked[0]
	}
	return "", "", missingSessionDir(raw, where)
}

// expandSessionPath expands ~ and ~/ as rTorrent's expand_path does
// (src/globals.cc:14-32 at v0.16.29) from the source app's home in the plan,
// or from the image's /config home when an older plan names none.
func (a *analysis) expandSessionPath(raw string) string {
	if raw != "~" && !strings.HasPrefix(raw, "~/") {
		return raw
	}
	app := a.in.Plan.Apps[a.in.App]
	home := app.HomeHost
	if home == "" {
		home = app.Home
	}
	if home == "" {
		home = "/config"
	}
	if raw == "~" {
		return path.Clean(home)
	}
	return path.Join(home, strings.TrimPrefix(raw, "~/"))
}

func missingSessionDir(raw, rel string) error {
	return fmt.Errorf("session.path.set is %s, but %s is not in the source's config. Restore the session directory or remove the line from .rtorrent.rc", raw, rel)
}

func sessionRelUnder(root, p string) (string, bool) {
	root, p = path.Clean(root), path.Clean(p)
	if root == p {
		return ".", true
	}
	if root == "/" {
		return strings.TrimPrefix(p, "/"), true
	}
	if strings.HasPrefix(p, root+"/") {
		return strings.TrimPrefix(p, root+"/"), true
	}
	return "", false
}

func isSessionDir(p string) bool {
	info, err := os.Stat(p)
	return err == nil && info.IsDir()
}

func sessionDirPopulated(dir string) bool {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return false
	}
	for _, e := range entries {
		if e.Type().IsRegular() && isSessionFile(e.Name()) {
			return true
		}
	}
	return false
}

func isSessionFile(name string) bool {
	return strings.HasSuffix(name, ".torrent") ||
		strings.HasSuffix(name, ".torrent.rtorrent") ||
		strings.HasSuffix(name, ".libtorrent_resume") ||
		strings.HasSuffix(name, ".torrent.libtorrent_resume") ||
		strings.HasSuffix(name, ".meta")
}

// sessionHash is the torrent a session file belongs to: its hash, without the suffix
// the kind of file carries.
func sessionHash(name string) string {
	for _, suffix := range []string{".torrent.rtorrent", ".torrent.libtorrent_resume", ".libtorrent_resume", ".torrent", ".meta"} {
		if hash, ok := strings.CutSuffix(name, suffix); ok {
			return hash
		}
	}
	return name
}

// sessionFile rewrites one session file and marks a rehearsal's torrent stopped in
// every copy a torrent has. Every file is written into the chart's sessions/, rewritten
// or not: only what is written there reaches the box, and a torrent needs its metainfo
// and both resume files beside it.
func (a *analysis) sessionFile(dir, rel string, e fs.DirEntry) error {
	name := e.Name()
	info, err := e.Info()
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	raw, err := os.ReadFile(filepath.Join(dir, name))
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	if strings.HasSuffix(name, ".meta") {
		// A magnet placeholder's metadata file is the download's raw file, not a
		// bencode session document; carry its bytes and mode untouched.
		a.sessions[name] = outFile{data: raw, mode: info.Mode().Perm()}
		return nil
	}
	v, err := bencode.Decode(raw)
	if err != nil {
		return fmt.Errorf("%s/%s: %w", rel, name, err)
	}
	changed := a.walkBench(rel+"/"+name, &v)
	if a.in.Rehearsal && setStopped(&v) {
		changed = true
		a.stopped[sessionHash(name)] = true
	}
	if changed {
		data, err := bencode.Encode(v)
		if err != nil {
			return fmt.Errorf("%s/%s: %w", rel, name, err)
		}
		raw = data
	}
	a.sessions[name] = outFile{data: raw, mode: info.Mode().Perm()}
	return nil
}

// walkBench rewrites the stored paths in one session value. A path a plan does not cover
// under a path-bearing key is a gap: the torrent would look somewhere that is not there.
func (a *analysis) walkBench(file string, v *bencode.Value) bool {
	changed := false
	switch v.Kind {
	case bencode.Dict:
		for i := range v.Dict {
			key := string(v.Dict[i].Key)
			val := &v.Dict[i].Value
			if val.Kind == bencode.String && len(val.Bytes) > 0 && val.Bytes[0] == '/' {
				stored := string(val.Bytes)
				if to, ok := a.in.Plan.Rewrite(a.in.App, stored); ok {
					if to != stored {
						val.Bytes = []byte(to)
						a.note(file, key, "path")
						changed = true
					}
					continue
				}
				if stateKeys[key] {
					a.gap(file, key, stored)
				}
			}
			if a.walkBench(file, val) {
				changed = true
			}
		}
	case bencode.List:
		for i := range v.List {
			if a.walkBench(file, &v.List[i]) {
				changed = true
			}
		}
	}
	return changed
}

// setStopped writes d.state 0, "stopped" (src/command_download.cc:766-768 at v0.16.29).
func setStopped(v *bencode.Value) bool {
	rt := v.Lookup("rtorrent")
	if rt == nil || rt.Kind != bencode.Dict {
		return false
	}
	state := rt.Lookup("state")
	if state != nil && state.Kind == bencode.Int && state.Int == 0 {
		return false
	}
	for i := range rt.Dict {
		if string(rt.Dict[i].Key) == "state" {
			rt.Dict[i].Value = bencode.Value{Kind: bencode.Int, Int: 0}
			return true
		}
	}
	rt.Dict = append(rt.Dict, bencode.Field{Key: []byte("state"), Value: bencode.Value{Kind: bencode.Int, Int: 0}})
	return true
}

// rutorrentFiles rewrites the planned paths in ruTorrent's per-user settings. Each is a
// PHP serialize() document; one this package cannot walk refuses the migration.
func (a *analysis) rutorrentFiles() error {
	root := filepath.Join(a.in.Dir, rutorrentRel)
	matches, err := filepath.Glob(filepath.Join(root, settingsRel))
	if err != nil {
		return err
	}
	sort.Strings(matches)
	for _, p := range matches {
		info, err := os.Stat(p)
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return fmt.Errorf("read %s: %w", p, err)
		}
		rel, _ := filepath.Rel(a.in.Dir, p)
		out, changed, err := phpser.Walk(raw, func(s string) (string, bool) {
			if !strings.HasPrefix(s, "/") {
				return s, false
			}
			to, ok := a.in.Plan.Rewrite(a.in.App, s)
			if !ok {
				a.notes = append(a.notes, fmt.Sprintf("ruTorrent's %s names %s, which the new box doesn't have. Change it in ruTorrent afterwards", filepath.Base(rel), s))
				return s, false
			}
			if to != s {
				a.note(rel, "string", "path")
			}
			return to, to != s
		})
		if err != nil {
			return fmt.Errorf("%s: %w", rel, err)
		}
		if changed {
			a.settings[rel] = outFile{data: out, mode: info.Mode().Perm()}
		}
	}
	return nil
}

func (a *analysis) report() rewrite.Report {
	rep := rewrite.Report{App: a.in.App, Uncovered: a.uncovered, Stopped: len(a.stopped), Notes: a.notes}
	for k, n := range a.changes {
		rep.Changes = append(rep.Changes, rewrite.Change{File: k.file, Where: k.where, What: k.what, Count: n})
	}
	sort.Slice(rep.Changes, func(i, j int) bool {
		x, y := rep.Changes[i], rep.Changes[j]
		if x.File != y.File {
			return x.File < y.File
		}
		if x.Where != y.Where {
			return x.Where < y.Where
		}
		return x.What < y.What
	})
	sort.Slice(rep.Uncovered, func(i, j int) bool { return rep.Uncovered[i].String() < rep.Uncovered[j].String() })
	return rep
}

func (a *analysis) apply() error {
	if a.rc != nil {
		if err := atomicfile.Write(filepath.Join(a.in.Dir, rcRel), a.rc, a.rcMode); err != nil {
			return fmt.Errorf("write %s: %w", rcRel, err)
		}
	}
	if len(a.sessions) > 0 {
		// A source that kept its session in ~/.sessions has no sessions/ for the
		// chart's rc to read, and the chart makes that directory when the daemon
		// starts, after this. The copy this run writes makes it here.
		dir := filepath.Join(a.in.Dir, sessionsRel)
		if err := os.MkdirAll(dir, 0o755); err != nil { //nolint:forbidigo // box's own .box staging copy, not the seedbox's tree
			return fmt.Errorf("make %s: %w", sessionsRel, err)
		}
	}
	for name, f := range a.sessions {
		if err := atomicfile.Write(filepath.Join(a.in.Dir, sessionsRel, name), f.data, f.mode); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	// The chart reads sessions/, so the source's own session directory is a second
	// copy of what this run just wrote, and one the daemon never opens.
	if a.sourceSessionsRel != "" && a.sourceSessionsRel != sessionsRel {
		if err := os.RemoveAll(filepath.Join(a.in.Dir, filepath.FromSlash(a.sourceSessionsRel))); err != nil { //nolint:forbidigo // the staged copy this run writes, never the source
			return fmt.Errorf("remove %s: %w", a.sourceSessionsRel, err)
		}
	}
	for rel, f := range a.settings {
		if err := atomicfile.Write(filepath.Join(a.in.Dir, rel), f.data, f.mode); err != nil {
			return fmt.Errorf("write %s: %w", rel, err)
		}
	}
	return nil
}
