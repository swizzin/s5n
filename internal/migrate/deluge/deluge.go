// Package deluge rewrites what a migrated Deluge stored about paths: the daemon's
// download and torrent-file directories, the web UI's absolute certificate paths, each
// torrent's save path in libtorrent's resume data, and the place each torrent has in the
// queue, which is a pickle. A torrent that kept the source's paths finds none of its
// files and rechecks from zero, with the copies right there.
//
// The config files are two concatenated JSON objects each (deluge/config.py:450-490 at
// 2.2.0), and every key this package does not name comes back as the app stored it.
// A rehearsal marks every torrent paused instead, because the state's own `paused` is
// what the app reads when it loads one (torrentmanager.py:854).
package deluge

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

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/migrate/bencode"
	"github.com/swizzin/s5n/internal/migrate/pickle"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

func init() { rewrite.Register("deluge", rewriter{}) }

// The app's state, relative to its config directory: the daemon's and the web UI's
// settings, the torrent manager's own state, and libtorrent's resume data.
const (
	coreRel   = "core.conf"
	webRel    = "web.conf"
	stateRel  = "state/torrents.state"
	resumeRel = "state/torrents.fastresume"
)

// corePaths are the daemon's own path settings (deluge/core/preferencesmanager.py:43,55,97
// at 2.2.0).
var corePaths = []string{"download_location", "torrentfiles_location", "move_completed_path"}

// webPaths are the web UI's certificate settings, relative to the config directory by
// default (server.py:53-54): only an absolute one is a path this box would move.
var webPaths = []string{"pkey", "cert"}

// PeerPort reads the port the daemon announced to peers, or says it named none: a number
// invented here would be one its peers never learned.
func PeerPort(dir string) (int, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, coreRel))
	if err != nil {
		return 0, false
	}
	fields, _, err := parseConfig(raw)
	if err != nil {
		return 0, false
	}
	var ports []int
	if err := json.Unmarshal(fields["listen_ports"], &ports); err != nil || len(ports) == 0 {
		return 0, false
	}
	if ports[0] <= 0 || ports[0] > 65535 {
		return 0, false
	}
	return ports[0], true
}

// WebPort reads the port the web UI listened on.
func WebPort(dir string) (int, bool) {
	raw, err := os.ReadFile(filepath.Join(dir, webRel))
	if err != nil {
		return 0, false
	}
	fields, _, err := parseConfig(raw)
	if err != nil {
		return 0, false
	}
	var port int
	if err := json.Unmarshal(fields["port"], &port); err != nil || port <= 0 || port > 65535 {
		return 0, false
	}
	return port, true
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
	if len(a.uncover) > 0 {
		return rewrite.Report{}, &plan.UncoveredError{Paths: a.uncover}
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

type outFile struct {
	data []byte
	mode fs.FileMode
}

type analysis struct {
	in      rewrite.Input
	changes map[changeKey]int
	uncover []plan.Uncovered
	notes   []string
	stopped int
	// files are the files this run writes, by their path inside the config directory.
	files map[string]outFile
}

func analyse(in rewrite.Input) (*analysis, error) {
	a := &analysis{in: in, changes: make(map[changeKey]int), files: map[string]outFile{}}
	if err := a.configFile(coreRel, corePaths); err != nil {
		return nil, err
	}
	if err := a.configFile(webRel, webPaths); err != nil {
		return nil, err
	}
	if err := a.stateFile(); err != nil {
		return nil, err
	}
	if err := a.resumeFile(); err != nil {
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

func (a *analysis) apply() error {
	names := make([]string, 0, len(a.files))
	for name := range a.files {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		f := a.files[name]
		if err := atomicfile.Write(filepath.Join(a.in.Dir, name), f.data, f.mode); err != nil {
			return fmt.Errorf("write %s: %w", name, err)
		}
	}
	return nil
}

// configFile rewrites the path strings in one of the two JSON settings files. A key
// holding anything but a string is not a path and is left alone.
func (a *analysis) configFile(name string, keys []string) error {
	path := filepath.Join(a.in.Dir, name)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		a.note(name+" is not in the source's config", "the chart's init container writes it before the app starts")
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", name, err)
	}
	fields, header, err := parseConfig(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	changed := false
	for _, key := range keys {
		stored, ok := stringValue(fields[key])
		if !ok || stored == "" {
			continue
		}
		if name == webRel && !filepath.IsAbs(stored) {
			// A relative certificate path is inside the config directory, which is
			// the same on the box.
			continue
		}
		out, covered := a.in.Plan.Rewrite(a.in.App, stored)
		if !covered {
			a.uncover = append(a.uncover, plan.Uncovered{App: a.in.App, File: name, Key: key, Path: stored})
			continue
		}
		if out == stored {
			continue
		}
		fields[key] = marshal(out)
		changed = true
		a.change(name, key, 1)
	}
	if !changed {
		return nil
	}
	settings, err := json.Marshal(fields)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	a.files[name] = outFile{data: append(append([]byte(header), '\n'), settings...), mode: info.Mode().Perm()}
	return nil
}

// stateFile moves each torrent's save path in the torrent manager's pickle, and in a
// rehearsal stops every torrent: the state's `paused` is the attribute the app reads
// when it loads a torrent (torrentmanager.py:854 at 2.2.0).
func (a *analysis) stateFile() error {
	path := filepath.Join(a.in.Dir, stateRel)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		a.note("state/torrents.state is not in the source's config",
			"the daemon writes it, and without it the first start loads no torrent")
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", stateRel, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", stateRel, err)
	}
	out, err := pickle.Rewrite(raw, func(stored string) (string, bool) {
		next, covered := a.in.Plan.Rewrite(a.in.App, stored)
		if !covered {
			// Not every string is a path: a torrent's name, a tracker URL and a
			// plugin name all live here.
			return stored, false
		}
		if next == stored {
			return stored, false
		}
		a.change(stateRel, "save_path", 1)
		return next, true
	})
	if err != nil {
		return fmt.Errorf("%s: %w", stateRel, err)
	}
	changed := !bytes.Equal(out, raw)
	if a.in.Rehearsal {
		out, err = a.sealPaused(out)
		if err != nil {
			return fmt.Errorf("%s: %w", stateRel, err)
		}
		changed = changed || !bytes.Equal(out, raw)
	}
	if changed {
		a.files[stateRel] = outFile{data: out, mode: info.Mode().Perm()}
	}
	return nil
}

// sealPaused stops every torrent: the state is a dict of hashes to TorrentState objects,
// so the key appears once per torrent and every one is set.
func (a *analysis) sealPaused(raw []byte) ([]byte, error) {
	out, changed, err := pickle.SetBoolAfter(raw, "paused", true)
	if err != nil {
		return nil, err
	}
	a.stopped = changed
	if changed == 0 {
		a.note("no torrent in state/torrents.state was still running",
			"a rehearsal starts what the state says is stopped, and this one already was")
	}
	return out, nil
}

// resumeFile rewrites each torrent's save path in libtorrent's resume data, which the
// state file holds as one bencoded string per hash (torrentmanager.py's
// save_resume_data_file).
func (a *analysis) resumeFile() error {
	path := filepath.Join(a.in.Dir, resumeRel)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		a.note("state/torrents.fastresume is not in the source's config",
			"the first start checks every torrent from scratch")
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", resumeRel, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", resumeRel, err)
	}
	top, err := bencode.Decode(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", resumeRel, err)
	}
	if top.Kind != bencode.Dict {
		return fmt.Errorf("%s: is not a bencoded dictionary of torrents", resumeRel)
	}
	changed := false
	for i := range top.Dict {
		moved, err := a.rewriteResume(&top.Dict[i])
		if err != nil {
			return err
		}
		changed = changed || moved
	}
	if !changed {
		return nil
	}
	encoded, err := bencode.Encode(top)
	if err != nil {
		return fmt.Errorf("%s: %w", resumeRel, err)
	}
	a.files[resumeRel] = outFile{data: encoded, mode: info.Mode().Perm()}
	return nil
}

// rewriteResume moves one torrent's save path and, in a rehearsal, stops it: libtorrent
// writes the paused flag into the resume data and reads it back with the rest
// (write_resume_data.cpp:90 at v2.1.3).
func (a *analysis) rewriteResume(entry *bencode.Field) (bool, error) {
	torrent := &entry.Value
	if torrent.Kind != bencode.String {
		return false, fmt.Errorf("%s: the entry for %q is not the bencoded resume data this package expects", resumeRel, entry.Key)
	}
	resume, err := bencode.Decode(torrent.Bytes)
	if err != nil {
		return false, fmt.Errorf("%s: the entry for %q: %w", resumeRel, entry.Key, err)
	}
	moved := false
	if savePath := resume.Lookup("save_path"); savePath != nil && savePath.Kind == bencode.String && len(savePath.Bytes) > 0 {
		stored := string(savePath.Bytes)
		out, covered := a.in.Plan.Rewrite(a.in.App, stored)
		if !covered {
			a.uncover = append(a.uncover, plan.Uncovered{App: a.in.App, File: resumeRel, Key: "save_path", Path: stored})
			return false, nil
		}
		if out != stored {
			savePath.Bytes = []byte(out)
			moved = true
			a.change(resumeRel, "save_path", 1)
		}
	}
	if a.in.Rehearsal {
		stopped, err := setInt(&resume, "paused", 1)
		if err != nil {
			return false, fmt.Errorf("%s: the entry for %q: %w", resumeRel, entry.Key, err)
		}
		moved = moved || stopped
	}
	if !moved {
		return false, nil
	}
	encoded, err := bencode.Encode(resume)
	if err != nil {
		return false, fmt.Errorf("%s: the entry for %q: %w", resumeRel, entry.Key, err)
	}
	torrent.Bytes = encoded
	return true, nil
}

// setInt writes one integer, inserting the key in its sorted position when absent.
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

func (a *analysis) note(subject, why string) {
	a.notes = append(a.notes, subject+": "+why)
}

// parseConfig reads a Deluge config file: the version header, then the settings, and
// nothing after them (deluge/config.py:465-472 reads exactly two JSON objects). The
// header is returned as the file spelled it.
func parseConfig(raw []byte) (map[string]json.RawMessage, string, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var header json.RawMessage
	if err := dec.Decode(&header); err != nil {
		return nil, "", fmt.Errorf("the version header is not a JSON object: %w", err)
	}
	fields := map[string]json.RawMessage{}
	if err := dec.Decode(&fields); err != nil {
		return nil, "", fmt.Errorf("the settings are not a JSON object: %w", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, "", fmt.Errorf("holds more than the two JSON objects Deluge writes")
	}
	var version struct {
		Format int `json:"format"`
		File   int `json:"file"`
	}
	if err := json.Unmarshal(header, &version); err != nil || version.Format != 1 {
		return nil, "", fmt.Errorf("the version header is not Deluge's {\"format\": 1, \"file\": n}")
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	return fields, string(header), nil
}

func stringValue(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", false
	}
	var s string
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", false
	}
	return s, true
}

func marshal(s string) json.RawMessage {
	raw, err := json.Marshal(s)
	if err != nil {
		panic(err)
	}
	return raw
}
