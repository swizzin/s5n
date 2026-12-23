// Package deluge rewrites what a migrated Deluge stored about paths: the daemon's
// download and torrent-file directories, the watch folder its AutoAdd plugin kept, the
// web UI's absolute certificate paths, each torrent's save path in libtorrent's resume
// data, and the place each torrent has in the queue, which is a pickle. A torrent that
// kept the source's paths finds none of its files and rechecks from zero, with the
// copies right there. The settings that are the image's own -- where its plugins are
// scanned from and the GeoIP database it would read -- are given the chart image's
// values instead, so a source on another image does not leave them naming a directory
// this one does not have.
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
	"github.com/swizzin/s5n/internal/delconf"
	"github.com/swizzin/s5n/internal/migrate/bencode"
	"github.com/swizzin/s5n/internal/migrate/pickle"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

func init() { rewrite.Register("deluge", rewriter{}) }

// The app's state, relative to its config directory: the daemon's and the web UI's
// settings, the torrent manager's own state, and libtorrent's resume data.
const (
	coreRel     = "core.conf"
	webRel      = "web.conf"
	hostsRel    = "hostlist.conf"
	oldHostsRel = "hostlist.conf.1.2"
	stateRel    = "state/torrents.state"
	resumeRel   = "state/torrents.fastresume"
)

// corePaths are the daemon's path settings: where a torrent is saved, where a .torrent
// copy is kept, where a finished one moves to, and autoadd_location, the watch folder a
// 1.x AutoAdd plugin kept and a 2.x daemon still writes back
// (deluge/core/preferencesmanager.py:46,51,97 at 2.2.0).
var corePaths = []string{"download_location", "torrentfiles_location", "move_completed_path", "autoadd_location"}

// coreHistory are the two lists of directories the UI remembers as recently used: a
// rule that covers one is rewritten, and one no rule covers is left as it is, because
// it records where a torrent was once saved and nothing reads it.
var coreHistory = []string{"download_location_paths_list", "move_completed_paths_list"}

// coreImage are the image's own install paths, with the value the chart's image holds: the
// plugin scan directory, /config/plugins under HOME=/config (preferencesmanager.py:56 at
// 2.2.0), and the GeoIP database a distribution packages and this image does not ship
// (apps/deluge/Dockerfile at 2.2.0 installs tini and libstdc++ only).
var coreImage = []imagePath{
	{"plugins_location", "/config/plugins"},
	{"geoip_db_location", "/usr/share/GeoIP/GeoIP.dat"},
}

// autoaddRel is the AutoAdd plugin's own state: the watch folders it checks
// (deluge_autoadd/core.py:37,84 at 2.2.0), in the same two-object form as every other
// Deluge config file.
const autoaddRel = "autoadd.conf"

// autoaddPaths are the keys of one watch folder that hold a directory: the folder as
// the person typed it and as it resolved, and the two places a torrent it loads is
// saved. A watch folder that stayed the source's is one nothing drops a .torrent in.
var autoaddPaths = []string{"path", "abspath", "download_location", "move_completed_path"}

// imagePath is one setting that is the image's own, with the value it holds there.
type imagePath struct{ key, image string }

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
	files  map[string]outFile
	remove []string
}

func analyse(in rewrite.Input) (*analysis, error) {
	a := &analysis{in: in, changes: make(map[changeKey]int), files: map[string]outFile{}}
	if err := a.configFile(coreRel, corePaths, coreImage, coreHistory); err != nil {
		return nil, err
	}
	if err := a.configFile(webRel, webPaths, nil, nil); err != nil {
		return nil, err
	}
	if err := a.hostsFile(); err != nil {
		return nil, err
	}
	if err := a.autoaddFile(); err != nil {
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

// hostsFile drops the old server's own daemon from the web UI's list. Deluge 1.3 kept the list
// in hostlist.conf.1.2, and 2.x replaces hostlist.conf with that file at its first start:
// https://github.com/deluge-torrent/deluge/blob/deluge-2.2.0/deluge/ui/hostlist.py#L64
func (a *analysis) hostsFile() error {
	name := oldHostsRel
	list, err := a.readHosts(name)
	if err != nil {
		return err
	}
	if list == nil {
		name = hostsRel
		if list, err = a.readHosts(name); err != nil || list == nil {
			return err
		}
	}
	kept := make([][]any, 0, len(list.hosts))
	for _, h := range list.hosts {
		// One entry is [id, host, port, user, password]:
		// https://github.com/deluge-torrent/deluge/blob/deluge-2.2.0/deluge/ui/hostlist.py#L29
		if len(h) > 1 && h[0] != delconf.HostID {
			if host, ok := h[1].(string); ok && rewrite.Loopback(host) {
				continue
			}
		}
		kept = append(kept, h)
	}
	if name == hostsRel && len(kept) == len(list.hosts) {
		return nil
	}
	encoded, err := json.Marshal(kept)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	list.fields["hosts"] = encoded
	settings, err := json.Marshal(list.fields)
	if err != nil {
		return fmt.Errorf("%s: %w", name, err)
	}
	header := list.header
	if name == oldHostsRel {
		// https://github.com/deluge-torrent/deluge/blob/deluge-2.2.0/deluge/ui/hostlist.py#L106
		header = `{"file":3,"format":1}`
		a.remove = append(a.remove, oldHostsRel)
	}
	a.files[hostsRel] = outFile{data: append(append([]byte(header), '\n'), settings...), mode: list.mode}
	if n := len(list.hosts) - len(kept); n > 0 {
		a.changes[changeKey{file: name, where: "hosts", what: "dropped"}] += n
	}
	return nil
}

type hostList struct {
	fields map[string]json.RawMessage
	header string
	hosts  [][]any
	mode   fs.FileMode
}

// readHosts is nil for a file that is absent or empty, which delconf.SealHostlist fills (#547).
func (a *analysis) readHosts(name string) (*hostList, error) {
	path := filepath.Join(a.in.Dir, name)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", name, err)
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, nil
	}
	fields, header, err := parseConfig(raw)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", name, err)
	}
	list := &hostList{fields: fields, header: header, mode: info.Mode().Perm()}
	if len(fields["hosts"]) > 0 {
		if err := json.Unmarshal(fields["hosts"], &list.hosts); err != nil {
			return nil, fmt.Errorf("%s: hosts is not a list of host lists: %w", name, err)
		}
	}
	return list, nil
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
	for _, name := range a.remove {
		//nolint:forbidigo // a name in the staged copy this run made
		if err := os.Remove(filepath.Join(a.in.Dir, name)); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", name, err)
		}
	}
	return nil
}

// configFile decides one of the two-object settings files: the path strings, the image's
// own settings and the directories a list remembers. The file is written only when one of
// them changed.
func (a *analysis) configFile(name string, keys []string, image []imagePath, history []string) error {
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
	changed := a.pathKeys(name, keys, fields)
	if a.imageOwned(name, image, fields) {
		changed = true
	}
	if a.history(name, history, fields) {
		changed = true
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

// pathKeys moves every path setting through the app's table; one no rule covers is a gap.
// A key holding anything but a string is not a path and is left alone.
func (a *analysis) pathKeys(name string, keys []string, fields map[string]json.RawMessage) bool {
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
	return changed
}

// imageOwned gives the settings that are the image's own the image's values: a source on
// another image keeps its plugins and its GeoIP database elsewhere, and the box runs this
// one.
func (a *analysis) imageOwned(name string, image []imagePath, fields map[string]json.RawMessage) bool {
	changed := false
	for _, p := range image {
		stored, ok := stringValue(fields[p.key])
		if !ok || stored == p.image {
			// A key the file lacks is answered by the daemon's default, which is the
			// image's value already.
			continue
		}
		fields[p.key] = marshal(p.image)
		changed = true
		a.change(name, p.key, 1)
		a.notes = append(a.notes, fmt.Sprintf("%s: set for the chart's image: %s → %s", p.key, stored, p.image))
	}
	return changed
}

// history moves the directories a list remembers when a rule covers them, and leaves the
// rest: the list is what happened, not what the app reads.
func (a *analysis) history(name string, lists []string, fields map[string]json.RawMessage) bool {
	changed := false
	for _, key := range lists {
		var list []string
		if err := json.Unmarshal(fields[key], &list); err != nil || len(list) == 0 {
			continue
		}
		moved := false
		for i, stored := range list {
			out, covered := a.in.Plan.Rewrite(a.in.App, stored)
			if !covered || out == stored {
				continue
			}
			list[i] = out
			moved = true
		}
		if !moved {
			continue
		}
		encoded, err := json.Marshal(list)
		if err != nil {
			continue
		}
		fields[key] = encoded
		changed = true
		a.change(name, key, 1)
	}
	return changed
}

// autoaddFile rewrites the watch folders the AutoAdd plugin keeps: each is a directory a
// person drops a .torrent in, so it moves with the tree it lives in like any other path.
// A plugin the source never used has no file, and one it used is rewritten whole.
func (a *analysis) autoaddFile() error {
	path := filepath.Join(a.in.Dir, autoaddRel)
	info, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", autoaddRel, err)
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("read %s: %w", autoaddRel, err)
	}
	fields, header, err := parseConfig(raw)
	if err != nil {
		return fmt.Errorf("%s: %w", autoaddRel, err)
	}
	held, ok := fields["watchdirs"]
	if !ok {
		return nil
	}
	var watchdirs map[string]map[string]json.RawMessage
	if err := json.Unmarshal(held, &watchdirs); err != nil {
		return fmt.Errorf("%s: watchdirs is not a map of watch folders: %w", autoaddRel, err)
	}
	changed := false
	for id, watch := range watchdirs {
		for _, key := range autoaddPaths {
			stored, ok := stringValue(watch[key])
			if !ok || stored == "" {
				continue
			}
			out, covered := a.in.Plan.Rewrite(a.in.App, stored)
			if !covered {
				a.uncover = append(a.uncover, plan.Uncovered{App: a.in.App, File: autoaddRel, Key: "watchdirs." + id + "." + key, Path: stored})
				continue
			}
			if out == stored {
				continue
			}
			watch[key] = marshal(out)
			changed = true
			a.change(autoaddRel, "watchdirs."+id+"."+key, 1)
		}
	}
	if !changed {
		return nil
	}
	encoded, err := json.Marshal(watchdirs)
	if err != nil {
		return fmt.Errorf("%s: %w", autoaddRel, err)
	}
	fields["watchdirs"] = encoded
	settings, err := json.Marshal(fields)
	if err != nil {
		return fmt.Errorf("%s: %w", autoaddRel, err)
	}
	a.files[autoaddRel] = outFile{data: append(append([]byte(header), '\n'), settings...), mode: info.Mode().Perm()}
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
