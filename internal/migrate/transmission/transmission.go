// Package transmission rewrites what a migrated Transmission stored about paths: the
// download, incomplete and watch directories in settings.json, and each torrent's
// destination and incomplete directory in resume/. A torrent that kept the source's
// paths finds none of its files and rechecks from zero, with the copies right there.
// A watch directory that stayed the source's is a folder nothing reads, and a hook's
// script is one this box never receives, so the settings that are the image's own are
// given the chart image's values instead.
//
// The resume store is bencoded (docs/Transmission-Resume-Files.md at 4.1.4) and every
// key this package does not name comes back byte for byte: it is live state, not a
// settings file. A rehearsal marks each torrent paused instead, so nothing announces
// or fetches from behind the closed gate.
package transmission

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/migrate/bencode"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

func init() { rewrite.Register("transmission", rewriter{}) }

// The app's state, relative to its config directory: the session settings, and one
// bencoded resume file and one .torrent per torrent.
const (
	settingsRel = "settings.json"
	resumeRel   = "resume"
	torrentsRel = "torrents"
	resumeExt   = ".resume"
)

// The keys each file spells. settings.json is saved in the kebab-case form by default
// (libtransmission/api-compat.cc:1027 at 4.1.4) and read in either; resume files are
// tr_variant maps with the canonical snake_case key (resume.cc:1086,1090).
var (
	// settingsPaths hold a directory the person's data lived in, so each goes
	// through the plan's table: the downloads roots, and the watch directory a
	// .torrent is dropped in (docs/Editing-Configuration-Files.md at 4.1.4).
	settingsPaths = [][]string{
		{"download-dir", "download_dir"},
		{"incomplete-dir", "incomplete_dir"},
		{"watch-dir", "watch_dir"},
	}
	resumePathKeys = []string{"destination", "incomplete_dir", "incomplete-dir"}
)

// scriptHooks are the three hooks, by base name: each is <base>-enabled and
// <base>-filename, in either spelling.
var scriptHooks = []string{"script-torrent-added", "script-torrent-done", "script-torrent-done-seeding"}

// PeerPort reads the port the source announced to peers, or says it named none: a
// number invented here would be one its peers never learned.
func PeerPort(dir string) (int, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, settingsRel))
	if err != nil {
		return 0, false
	}
	fields, err := parseSettings(raw)
	if err != nil {
		return 0, false
	}
	for _, key := range []string{"peer-port", "peer_port"} {
		value, ok := fields[key]
		if !ok {
			continue
		}
		port, err := strconv.Atoi(strings.TrimSpace(string(value)))
		if err != nil || port <= 0 || port > 65535 {
			return 0, false
		}
		return port, true
	}
	return 0, false
}

type rewriter struct{}

func (rewriter) Check(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	a, err := analyse(in)
	if err != nil {
		return rewrite.Report{}, err
	}
	return a.report(), nil
}

func (rewriter) Write(ctx context.Context, in rewrite.Input) (rewrite.Report, error) {
	a, err := analyse(in)
	if err != nil {
		return rewrite.Report{}, err
	}
	if err := a.refuse(); err != nil {
		return rewrite.Report{}, err
	}
	if err := a.apply(); err != nil {
		return rewrite.Report{}, err
	}
	return a.report(), nil
}

type changeKey struct {
	file  string
	where string
	what  string
}

// outFile is one resume file this run writes, under the source's mode.
type outFile struct {
	data []byte
	mode fs.FileMode
}

type analysis struct {
	in      rewrite.Input
	changes map[changeKey]int
	uncover []plan.Uncovered
	notes   []string
	// settings is the sealed settings.json, nil when nothing changed.
	settings     []byte
	settingsMode fs.FileMode
	resume       map[string]outFile
	stopped      int
}

func analyse(in rewrite.Input) (*analysis, error) {
	a := &analysis{in: in, changes: make(map[changeKey]int), resume: make(map[string]outFile)}
	if err := a.settingsFile(); err != nil {
		return nil, err
	}
	if err := a.resumeFiles(); err != nil {
		return nil, err
	}
	return a, nil
}

func (a *analysis) change(file, where string, n int) {
	a.changes[changeKey{file: file, where: where, what: "path"}] += n
}

func (a *analysis) report() rewrite.Report {
	rep := rewrite.Report{App: a.in.App, Uncovered: a.uncover, Notes: a.notes, Stopped: a.stopped}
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

// refuse stops a write pass that found what its Check did not: every Check runs before
// any Write, so a new gap means the staged copy moved under the run.
func (a *analysis) refuse() error {
	if len(a.uncover) > 0 {
		return &plan.UncoveredError{Paths: a.uncover}
	}
	return nil
}

func (a *analysis) apply() error {
	if a.settings != nil {
		if err := atomicfile.Write(filepath.Join(a.in.Dir, settingsRel), a.settings, a.settingsMode); err != nil {
			return fmt.Errorf("write %s: %w", settingsRel, err)
		}
	}
	names := make([]string, 0, len(a.resume))
	for name := range a.resume {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		f := a.resume[name]
		if err := atomicfile.Write(filepath.Join(a.in.Dir, resumeRel, name), f.data, f.mode); err != nil {
			return fmt.Errorf("write %s/%s: %w", resumeRel, name, err)
		}
	}
	return nil
}

// settingsFile rewrites the directory settings the chart seeds into settings.json,
// and gives the image's own settings the image's values. A key the source did not
// store is not invented: the init container writes the box's download directory,
// and the watch and incomplete directories stay the operator's.
func (a *analysis) settingsFile() error {
	name := filepath.Join(a.in.Dir, settingsRel)
	info, err := os.Stat(name)
	if errors.Is(err, fs.ErrNotExist) {
		return fmt.Errorf("no %s under %s; the app writes one on first start", settingsRel, a.in.Dir)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", settingsRel, err)
	}
	raw, err := os.ReadFile(name)
	if err != nil {
		return fmt.Errorf("read %s: %w", settingsRel, err)
	}
	fields, err := parseSettings(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", settingsRel, err)
	}
	changed := false
	for _, keys := range settingsPaths {
		for _, spelling := range keys {
			raw, ok := fields[spelling]
			if !ok {
				continue
			}
			stored, ok := stringValue(raw)
			if !ok || stored == "" {
				continue
			}
			out, covered := a.in.Plan.Rewrite(a.in.App, stored)
			if !covered {
				a.uncover = append(a.uncover, plan.Uncovered{App: a.in.App, File: settingsRel, Key: spelling, Path: stored})
				continue
			}
			if out == stored {
				continue
			}
			encoded, merr := json.Marshal(out)
			if merr != nil {
				return merr
			}
			fields[spelling] = encoded
			changed = true
			a.change(settingsRel, spelling, 1)
		}
	}
	if a.imageOwned(fields) {
		changed = true
	}
	if !changed {
		return nil
	}
	out, err := json.Marshal(fields)
	if err != nil {
		return fmt.Errorf("%s: %w", settingsRel, err)
	}
	a.settings, a.settingsMode = out, info.Mode().Perm()
	return nil
}

// imageOwned gives the image's own settings the image's values: each hook's switch off
// with no script, and the daemon's pidfile empty (apps/transmission/defaults/
// settings.json.j2 and daemon/daemon.cc:401-408 at home-operations/containers@2026.11.1).
// A script a source ran is that image's, and a hook left on spawns a path that is not there.
func (a *analysis) imageOwned(fields map[string]json.RawMessage) bool {
	changed := false
	set := func(name string, want json.RawMessage) {
		if bytes.Equal(fields[name], want) {
			return
		}
		fields[name] = want
		changed = true
		a.change(settingsRel, name, 1)
	}
	for _, base := range scriptHooks {
		snake := strings.ReplaceAll(base, "-", "_")
		for _, name := range []string{base + "-enabled", snake + "_enabled"} {
			if _, ok := fields[name]; ok {
				set(name, json.RawMessage("false"))
			}
		}
		for _, name := range []string{base + "-filename", snake + "_filename"} {
			cur, ok := stringValue(fields[name])
			if !ok || cur == "" {
				continue
			}
			a.notes = append(a.notes, fmt.Sprintf("%s is the image's own, and the chart's image runs its hooks with no script: %s → empty, so the hook is off", name, cur))
			set(name, json.RawMessage(`""`))
		}
	}
	if cur, ok := stringValue(fields["pidfile"]); ok && cur != "" {
		a.notes = append(a.notes, fmt.Sprintf("pidfile is the image's own, and this box runs the app as its pod's one process: %s → empty", cur))
		set("pidfile", json.RawMessage(`""`))
	}
	return changed
}

// resumeFiles rewrites each torrent's destination and incomplete directory, and in a
// rehearsal marks it paused. Every file is rewritten in memory before the first write,
// so a gap leaves the tree as it found it.
func (a *analysis) resumeFiles() error {
	dir := filepath.Join(a.in.Dir, resumeRel)
	entries, err := os.ReadDir(dir)
	if errors.Is(err, fs.ErrNotExist) {
		a.notes = append(a.notes, fmt.Sprintf("the source kept no %s/ directory, so the first start checks every torrent from scratch", resumeRel))
		a.noteTorrentsWithoutResume()
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", resumeRel, err)
	}
	files := 0
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), resumeExt) {
			continue
		}
		files++
		info, err := e.Info()
		if err != nil {
			return fmt.Errorf("stat %s/%s: %w", resumeRel, e.Name(), err)
		}
		name := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(name)
		if err != nil {
			return fmt.Errorf("read %s/%s: %w", resumeRel, e.Name(), err)
		}
		out, changed, stopped, err := a.rewriteResume(filepath.Join(resumeRel, e.Name()), raw)
		if err != nil {
			return err
		}
		if stopped {
			a.stopped++
		}
		if changed {
			a.resume[e.Name()] = outFile{data: out, mode: info.Mode().Perm()}
		}
	}
	if files == 0 {
		a.notes = append(a.notes, fmt.Sprintf("%s/ holds no .resume file, so the first start checks every torrent from scratch", resumeRel))
	}
	a.noteTorrentsWithoutResume()
	return nil
}

// noteTorrentsWithoutResume names torrents whose metadata is there but whose resume
// file is not: they still recheck, and an operator expecting their paths to survive
// should know why they did not.
func (a *analysis) noteTorrentsWithoutResume() {
	entries, err := os.ReadDir(filepath.Join(a.in.Dir, torrentsRel))
	if err != nil {
		return
	}
	have := make(map[string]bool)
	if resume, err := os.ReadDir(filepath.Join(a.in.Dir, resumeRel)); err == nil {
		for _, e := range resume {
			have[strings.TrimSuffix(e.Name(), resumeExt)] = true
		}
	}
	var missing []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".torrent") {
			continue
		}
		if !have[strings.TrimSuffix(e.Name(), ".torrent")] {
			missing = append(missing, e.Name())
		}
	}
	if len(missing) > 0 {
		sort.Strings(missing)
		a.notes = append(a.notes, fmt.Sprintf("%d torrents in %s/ have no resume file (%s), so their first start checks them from scratch",
			len(missing), torrentsRel, strings.Join(missing, ", ")))
	}
}

func (a *analysis) rewriteResume(file string, raw []byte) ([]byte, bool, bool, error) {
	v, err := bencode.Decode(raw)
	if err != nil {
		return nil, false, false, fmt.Errorf("%s: %w", file, err)
	}
	if v.Kind != bencode.Dict {
		return nil, false, false, fmt.Errorf("%s: is not a bencoded dictionary", file)
	}
	changed := false
	for _, key := range resumePathKeys {
		f := v.Lookup(key)
		if f == nil || f.Kind != bencode.String {
			continue
		}
		stored := string(f.Bytes)
		if stored == "" {
			continue
		}
		out, covered := a.in.Plan.Rewrite(a.in.App, stored)
		if !covered {
			a.uncover = append(a.uncover, plan.Uncovered{App: a.in.App, File: file, Key: key, Path: stored})
			continue
		}
		if out == stored {
			continue
		}
		f.Bytes = []byte(out)
		changed = true
		a.change(file, key, 1)
	}
	stopped := false
	if a.in.Rehearsal {
		paused, err := setInt(&v, "paused", 1)
		if err != nil {
			return nil, false, false, fmt.Errorf("%s: %w", file, err)
		}
		changed = changed || paused
		stopped = paused
	}
	if !changed {
		return raw, false, false, nil
	}
	out, err := bencode.Encode(v)
	if err != nil {
		return nil, false, false, fmt.Errorf("%s: %w", file, err)
	}
	return out, true, stopped, nil
}

// setInt writes one integer, inserting the key in its sorted position when absent: a
// missing key is not a reason to leave a torrent running.
func setInt(v *bencode.Value, key string, want int64) (bool, error) {
	if f := v.Lookup(key); f != nil {
		if f.Kind != bencode.Int {
			return false, fmt.Errorf("%s is not an integer", key)
		}
		if f.Int == want {
			return false, nil
		}
		f.Int = want
		return true, nil
	}
	k := []byte(key)
	at := len(v.Dict)
	for i := range v.Dict {
		if bytes.Compare(v.Dict[i].Key, k) > 0 {
			at = i
			break
		}
	}
	v.Dict = append(v.Dict, bencode.Field{})
	copy(v.Dict[at+1:], v.Dict[at:])
	v.Dict[at] = bencode.Field{Key: k, Value: bencode.Value{Kind: bencode.Int, Int: want}}
	return true, nil
}

// parseSettings reads settings.json as an object of raw values, so a key this package
// does not own is written back exactly as the app had it.
func parseSettings(raw []byte) (map[string]json.RawMessage, error) {
	var fields map[string]json.RawMessage
	dec := json.NewDecoder(bytes.NewReader(raw))
	if err := dec.Decode(&fields); err != nil {
		return nil, fmt.Errorf("is not a JSON object: %w", err)
	}
	var extra json.RawMessage
	switch err := dec.Decode(&extra); {
	case errors.Is(err, io.EOF):
	case err == nil:
		return nil, fmt.Errorf("holds more than one JSON value")
	default:
		return nil, fmt.Errorf("is not one JSON object: %w", err)
	}
	return fields, nil
}

func stringValue(raw json.RawMessage) (string, bool) {
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}
