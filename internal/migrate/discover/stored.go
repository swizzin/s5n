package discover

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/bencode"
	"github.com/swizzin/s5n/internal/migrate/carry"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rtorrent"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
	"github.com/swizzin/s5n/internal/nzbconf"
	"github.com/swizzin/s5n/internal/qbtconf"
	"github.com/swizzin/s5n/internal/sabconf"
)

const (
	rtorrentRC            = "rtorrent.rc"
	keySessionDefaultPath = `Session\DefaultSavePath`
	appPlex               = "plex"
	appSyncthing          = "syncthing"
	appJackett            = "jackett"
	appCalibreWeb         = "calibre-web"
	bitTorrentSection     = "BitTorrent"
	keySavePathJSON       = "save_path"
	keyDownloadPathJSON   = "download_path"
	keyDownloadDirSetting = "download_dir"
	keyDirectorySetting   = "directory"
	rtorrentDotRC         = ".rtorrent.rc"
)

// storedPath is one path an app stored, as the app saw it and on the host.
type storedPath struct {
	app       string
	container string
	host      string
}

// storedPaths is every data path any app or client in the plan stored, translated
// through the app's own mounts and config mount excluded.
func (d *discovery) storedPaths(ctx context.Context, placed []placed) ([]storedPath, error) {
	var out []storedPath
	for _, p := range placed {
		if p.host == "" {
			continue
		}
		out = append(out, storedPath{app: p.instance, container: p.container, host: path.Clean(p.host)})
	}
	for _, in := range d.instances {
		paths, err := d.appStoredPaths(ctx, in)
		if err != nil {
			return nil, err
		}
		paths = append(append([]string(nil), in.storedPaths...), paths...)
		for _, stored := range paths {
			stored = strings.TrimSpace(stored)
			if stored == "" {
				continue
			}
			if expanded, ok := plan.ExpandHome(in.home, stored); ok {
				stored = expanded
			} else {
				continue
			}
			if !path.IsAbs(stored) {
				continue
			}
			stored = path.Clean(stored)
			if in.onConfig(stored) {
				continue
			}
			if in.kind == plan.Swizzin && in.ownsPath(stored) {
				in.storesOwnPaths = true
				continue
			}
			host, ok := in.hostDirOf(stored)
			if !ok || host == "" {
				continue
			}
			out = append(out, storedPath{app: in.name, container: stored, host: path.Clean(host)})
		}
	}
	sort.SliceStable(out, func(i, j int) bool {
		switch {
		case out[i].app != out[j].app:
			return out[i].app < out[j].app
		case out[i].container != out[j].container:
			return out[i].container < out[j].container
		}
		return out[i].host < out[j].host
	})
	return out, nil
}

// appStoredPaths reads the paths one app stored in its own files.
func (d *discovery) appStoredPaths(ctx context.Context, in *instance) ([]string, error) {
	switch in.app {
	case qbittorrentApp:
		return d.qbitStoredPaths(ctx, in)
	case transmissionApp:
		return d.transmissionStoredPaths(in)
	case delugeApp:
		return d.delugeStoredPaths(in)
	case rtorrentApp:
		return d.rtorrentStoredPaths(in)
	case sabnzbdApp:
		return d.sabnzbdStoredPaths(in)
	case nzbgetApp:
		return d.nzbgetStoredPaths(in)
	case appPlex:
		return d.plexStoredPaths(ctx, in)
	case appSyncthing:
		return d.syncthingStoredPaths(in)
	case appJellyfin:
		return d.jellyfinStoredPaths(ctx, in)
	case appEmby:
		return d.embyStoredPaths(ctx, in)
	case navidromeApp:
		if in.musicFolder != "" {
			return []string{in.musicFolder}, nil
		}
	case appJackett:
		return d.jackettStoredPaths(in)
	case appCalibreWeb:
		return d.calibreWebStoredPaths(ctx, in)
	}
	return nil, nil
}

// jackettStoredPaths reads BlackholeDir from Jackett's ServerConfig.json, the
// one directory the operator stored outside the config tree.
func (d *discovery) jackettStoredPaths(in *instance) ([]string, error) {
	raw, ok, err := d.configFile(in, "Jackett/ServerConfig.json")
	if err != nil || !ok {
		return nil, err
	}
	var cfg struct {
		BlackholeDir string `json:"BlackholeDir"`
	}
	if json.Unmarshal(raw, &cfg) != nil {
		return nil, nil
	}
	if strings.TrimSpace(cfg.BlackholeDir) == "" {
		return nil, nil
	}
	return []string{strings.TrimSpace(cfg.BlackholeDir)}, nil
}

// calibreWebStoredPaths reads the library columns Calibre-Web stores in its
// app.db settings row.
func (d *discovery) calibreWebStoredPaths(ctx context.Context, in *instance) ([]string, error) {
	return d.sqliteStoredPaths(ctx, in, "app.db", func(ctx context.Context, db *sql.DB) ([]string, error) {
		cols, err := sqlitedb.Columns(ctx, db, "settings")
		if err != nil {
			return nil, err
		}
		var wanted []string
		for _, c := range []string{"config_calibre_dir", "config_calibre_split_dir"} {
			if cols[c] {
				wanted = append(wanted, c)
			}
		}
		if len(wanted) == 0 {
			return nil, nil
		}
		rows, err := db.QueryContext(ctx, "SELECT "+strings.Join(wanted, ", ")+" FROM settings LIMIT 1")
		if err != nil {
			return nil, err
		}
		defer rows.Close()
		if !rows.Next() {
			return nil, rows.Err()
		}
		values := make([]sql.NullString, len(wanted))
		dest := make([]any, len(wanted))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		if err := rows.Err(); err != nil {
			return nil, err
		}
		var out []string
		for _, v := range values {
			if v.Valid && strings.TrimSpace(v.String) != "" {
				out = append(out, strings.TrimSpace(v.String))
			}
		}
		return out, nil
	})
}

// configFile reads one file of an app's config through its handle.
func (d *discovery) configFile(in *instance, name string) ([]byte, bool, error) {
	return d.appConfig(in).file(name)
}

// configHas reports whether a file exists in an app's config directory.
func (d *discovery) configHas(in *instance, name string) bool {
	tree, err := in.config.Open(d.opt.Config)
	if err != nil {
		return false
	}
	defer tree.Close()
	parent := path.Dir(name)
	if parent == "." {
		parent = "."
	}
	entries, err := tree.ReadDir(parent)
	if err != nil {
		return false
	}
	base := path.Base(name)
	for _, e := range entries {
		if e.Name() == base && !e.IsDir() {
			return true
		}
	}
	return false
}

// qbitStoredPaths reads qBittorrent's config paths, categories, watched folders,
// RSS rules and every torrent in both resume stores.
func (d *discovery) qbitStoredPaths(ctx context.Context, in *instance) ([]string, error) {
	var out []string
	readers := []func(*instance) ([]string, error){
		d.qbitConfStoredPaths,
		d.qbitJSONStoredPaths,
		func(in *instance) ([]string, error) { return d.qbitFastresumePaths(in), nil },
	}
	for _, read := range readers {
		paths, err := read(in)
		if err != nil {
			return nil, err
		}
		out = append(out, paths...)
	}
	paths, err := d.qbitResumeDB(ctx, in)
	if err != nil {
		return nil, err
	}
	return append(out, paths...), nil
}

func (d *discovery) qbitConfStoredPaths(in *instance) ([]string, error) {
	raw, ok, err := d.configFile(in, "qBittorrent/qBittorrent.conf")
	if err != nil || !ok {
		return nil, err
	}
	doc := qbtconf.Parse(raw)
	var out []string
	for _, key := range []struct{ section, key string }{
		{bitTorrentSection, keySessionDefaultPath},
		{bitTorrentSection, `Session\TempPath`},
		{preferencesSection, keySessionDefaultPath},
		{preferencesSection, `Downloads\SavePath`},
		{preferencesSection, `Downloads\TempPath`},
		{preferencesSection, `Downloads\FinishedTorrentExportDir`},
		{preferencesSection, `Downloads\FinishedTorrentExportDirectory`},
		{preferencesSection, `Downloads\TorrentExportDirectory`},
		{preferencesSection, `Downloads\ScanDirsLastPath`},
	} {
		if v, ok := doc.Get(key.section, key.key); ok {
			if p := strings.TrimSpace(qbtconf.Unquote(v)); p != "" {
				out = append(out, p)
			}
		}
	}
	return out, nil
}

func (d *discovery) qbitJSONStoredPaths(in *instance) ([]string, error) {
	var out []string
	raw, ok, err := d.configFile(in, "qBittorrent/categories.json")
	if err != nil {
		return nil, err
	}
	if ok {
		out = append(out, jsonObjectPaths(raw, []string{keySavePathJSON, keyDownloadPathJSON, "savePath", "downloadPath"})...)
	}
	raw, ok, err = d.configFile(in, "qBittorrent/watched_folders.json")
	if err != nil {
		return nil, err
	}
	if ok {
		var watched map[string]map[string]any
		if json.Unmarshal(raw, &watched) == nil {
			for folder, opts := range watched {
				if path.IsAbs(folder) {
					out = append(out, folder)
				}
				collectJSONStrings(opts["add_torrent_params"], []string{keySavePathJSON, keyDownloadPathJSON}, &out)
			}
		}
	}
	raw, ok, err = d.configFile(in, "qBittorrent/rss/download_rules.json")
	if err != nil {
		return nil, err
	}
	if ok {
		var rules map[string]map[string]any
		if json.Unmarshal(raw, &rules) == nil {
			for _, rule := range rules {
				collectJSONStrings(rule, []string{"savePath", keySavePathJSON, keyDownloadPathJSON}, &out)
			}
		}
	}
	return out, nil
}

func jsonObjectPaths(raw []byte, keys []string) []string {
	var top map[string]map[string]any
	if json.Unmarshal(raw, &top) != nil {
		return nil
	}
	var out []string
	for _, opts := range top {
		collectJSONStrings(opts, keys, &out)
	}
	return out
}

func (d *discovery) qbitFastresumePaths(in *instance) []string {
	return d.bencodeFilesIn(in, "qBittorrent/BT_backup", ".fastresume")
}

// bencodeFilesIn reads the stored paths out of every matching resume file in
// one config directory.
func (d *discovery) bencodeFilesIn(in *instance, dir, suffix string) []string {
	tree, err := in.config.Open(d.opt.Config)
	if err != nil {
		return nil
	}
	defer tree.Close()
	entries, err := tree.ReadDir(dir)
	if err != nil {
		return nil
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || (suffix != "" && !strings.HasSuffix(e.Name(), suffix)) {
			continue
		}
		raw, err := tree.ReadFile(dir + "/" + e.Name())
		if err != nil {
			continue
		}
		if paths, err := bencodeStoredPaths(raw); err == nil {
			out = append(out, paths...)
		}
	}
	return out
}

func (d *discovery) qbitResumeDB(ctx context.Context, in *instance) ([]string, error) {
	const name = "qBittorrent/torrents.db"
	if !d.configHas(in, name) {
		return nil, nil
	}
	tmp, err := os.MkdirTemp(d.opt.TempDir, "discover-") //nolint:forbidigo // a 0700 directory under a random name: mkdir is atomic, nothing can be planted
	if err != nil {
		return nil, fmt.Errorf("copy %s's database: %w", in.name, err)
	}
	defer os.RemoveAll(tmp) //nolint:forbidigo // the 0700 directory this run made under a random name
	copyPath := filepath.Join(tmp, "torrents.db")
	if err := copyDatabase(d.appConfig(in), name, copyPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) || err.Error() == nothingToCopy {
			return nil, nil
		}
		return nil, fmt.Errorf("%s's %s: %w", in.name, name, err)
	}
	db, err := sqlitedb.OpenReadOnly(ctx, copyPath)
	if err != nil {
		return nil, fmt.Errorf("%s's database: %w", in.name, err)
	}
	defer db.Close()
	if ok, err := sqlitedb.HasTable(ctx, db, "torrents"); err != nil || !ok {
		return nil, err
	}
	rows, err := db.QueryContext(ctx, "SELECT target_save_path, download_path, libtorrent_resume_data FROM torrents")
	if err != nil {
		return nil, fmt.Errorf("%s's torrents: %w", in.name, err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var save, download sql.NullString
		var blob []byte
		if err := rows.Scan(&save, &download, &blob); err != nil {
			return nil, fmt.Errorf("%s's torrents: %w", in.name, err)
		}
		if save.Valid && save.String != "" {
			out = append(out, save.String)
		}
		if download.Valid && download.String != "" {
			out = append(out, download.String)
		}
		if len(blob) > 0 {
			if paths, err := bencodeStoredPaths(blob); err == nil {
				out = append(out, paths...)
			}
		}
	}
	return out, rows.Err()
}

// bencodeStoredPaths reads the path keys libtorrent and qBittorrent store in a
// resume record.
func bencodeStoredPaths(raw []byte) ([]string, error) {
	v, err := bencode.Decode(raw)
	if err != nil {
		return nil, err
	}
	var out []string
	collectBencodePaths(&v, map[string]bool{
		"save_path": true, "qBt-savePath": true, "qBt-downloadPath": true, "part_file_dir": true,
		"destination": true, "incomplete_dir": true, "incomplete-dir": true,
		keyDirectorySetting: true, "directory_base": true, "tied_to_file": true, "path": true,
	}, &out)
	if mapped := v.Lookup("mapped_files"); mapped != nil && mapped.Kind == bencode.List {
		for i := range mapped.List {
			if e := &mapped.List[i]; e.Kind == bencode.String && path.IsAbs(string(e.Bytes)) {
				out = append(out, string(e.Bytes))
			}
		}
	}
	return out, nil
}

func collectBencodePaths(v *bencode.Value, keys map[string]bool, out *[]string) {
	switch v.Kind {
	case bencode.Dict:
		for i := range v.Dict {
			val := &v.Dict[i].Value
			if keys[string(v.Dict[i].Key)] && val.Kind == bencode.String && path.IsAbs(string(val.Bytes)) {
				*out = append(*out, string(val.Bytes))
			}
			collectBencodePaths(val, keys, out)
		}
	case bencode.List:
		for i := range v.List {
			collectBencodePaths(&v.List[i], keys, out)
		}
	}
}

func (d *discovery) transmissionStoredPaths(in *instance) ([]string, error) {
	var out []string
	settings, err := d.transmissionSettingsPaths(in)
	if err != nil {
		return nil, err
	}
	out = append(out, settings...)
	out = append(out, d.transmissionResumePaths(in)...)
	return out, nil
}

func (d *discovery) transmissionSettingsPaths(in *instance) ([]string, error) {
	raw, ok, err := d.configFile(in, "settings.json")
	if err != nil || !ok {
		return nil, err
	}
	var fields map[string]json.RawMessage
	if json.Unmarshal(raw, &fields) != nil {
		return nil, nil
	}
	var out []string
	for _, key := range []string{"download-dir", keyDownloadDirSetting, "incomplete-dir", "incomplete_dir", "watch-dir", "watch_dir"} {
		var s string
		if raw, ok := fields[key]; ok && json.Unmarshal(raw, &s) == nil && s != "" {
			out = append(out, s)
		}
	}
	return out, nil
}

func (d *discovery) transmissionResumePaths(in *instance) []string {
	return d.bencodeFilesIn(in, "resume", ".resume")
}

func parseDelugeConf(raw []byte) map[string]json.RawMessage {
	dec := json.NewDecoder(bytes.NewReader(raw))
	var header json.RawMessage
	var fields map[string]json.RawMessage
	if dec.Decode(&header) == nil && dec.Decode(&fields) == nil {
		return fields
	}
	return nil
}

func (d *discovery) delugeStoredPaths(in *instance) ([]string, error) {
	var out []string
	if raw, ok, err := d.configFile(in, "core.conf"); err != nil {
		return nil, err
	} else if ok {
		fields := parseDelugeConf(raw)
		for _, key := range []string{"download_location", "torrentfiles_location", "move_completed_path", "autoadd_location", "download_location_paths_list", "move_completed_paths_list"} {
			raw, ok := fields[key]
			if !ok {
				continue
			}
			var s string
			if json.Unmarshal(raw, &s) == nil && s != "" {
				out = append(out, s)
			}
			var list []string
			if json.Unmarshal(raw, &list) == nil {
				out = append(out, list...)
			}
		}
	}
	if raw, ok, err := d.configFile(in, "autoadd.conf"); err != nil {
		return nil, err
	} else if ok {
		// The auto-add file is a concatenated JSON object whose values are watch
		// folders, each a mapping of path settings.
		if i := bytes.IndexByte(raw, '\n'); i >= 0 {
			var top map[string]any
			if json.Unmarshal(raw[i+1:], &top) == nil {
				collectJSONStrings(top, []string{"path", "abspath", "download_location", "move_completed_path"}, &out)
			}
		}
	}
	if raw, ok, err := d.configFile(in, "state/torrents.fastresume"); err != nil {
		return nil, err
	} else if ok {
		if paths, derr := bencodeStoredPaths(raw); derr == nil {
			out = append(out, paths...)
		}
	}
	return out, nil
}

func collectJSONStrings(v any, keys []string, out *[]string) {
	switch x := v.(type) {
	case map[string]any:
		for k, val := range x {
			s, isStr := val.(string)
			if isStr {
				for _, want := range keys {
					if k == want && path.IsAbs(s) {
						*out = append(*out, s)
					}
				}
			}
			collectJSONStrings(val, keys, out)
		}
	case []any:
		for _, item := range x {
			collectJSONStrings(item, keys, out)
		}
	}
}

func (d *discovery) rtorrentStoredPaths(in *instance) ([]string, error) {
	out, err := d.rtorrentRCPaths(in)
	if err != nil {
		return nil, err
	}
	return append(out, d.rtorrentSessionPaths(in)...), nil
}

func (d *discovery) rtorrentRCPaths(in *instance) ([]string, error) {
	for _, name := range []string{rtorrentRC, rtorrentDotRC} {
		raw, ok, err := d.configFile(in, name)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		var out []string
		for _, line := range strings.Split(string(raw), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch strings.TrimSpace(key) {
			case "directory.default.set", keyDirectorySetting, "directory_base":
				if value = strings.TrimSpace(value); path.IsAbs(value) {
					out = append(out, value)
				}
			case "schedule", "schedule2":
				if dir, ok := rtorrentWatchDir(value); ok {
					out = append(out, dir)
				}
			}
		}
		return out, nil
	}
	return nil, nil
}

func rtorrentWatchDir(schedule string) (string, bool) {
	for _, command := range []string{"load.start", "load.normal", "load.verbose", "load.start_verbose", "load_start"} {
		_, value, ok := strings.Cut(schedule, command+"=")
		if !ok {
			continue
		}
		pattern, _, _ := strings.Cut(strings.Trim(strings.TrimSpace(value), `"'`), ",")
		if glob := strings.IndexAny(pattern, "*?["); glob >= 0 {
			pattern = pattern[:glob+1]
			if dir := path.Dir(pattern); path.IsAbs(dir) && dir != "/" {
				return dir, true
			}
		}
	}
	return "", false
}

func (d *discovery) rtorrentSessionPaths(in *instance) []string {
	dirs := []string{"sessions", ".sessions"}
	if rel := d.rtorrentSessionRel(in); rel != "" && rel != "sessions" && rel != ".sessions" {
		dirs = append(dirs, rel)
	}
	sessionDirs := d.rtorrentSessionDirPaths(in)
	var out []string
	for _, dir := range dirs {
		for _, p := range d.bencodeFilesIn(in, dir, "") {
			if !pathUnderAny(path.Clean(p), sessionDirs) {
				out = append(out, p)
			}
		}
	}
	return out
}

// rtorrentSessionDirPaths are the source paths of the session directory itself:
// a magnet placeholder stores its directory there, and that is config mapped to
// /config/sessions, not a data tree to adopt or move.
func (d *discovery) rtorrentSessionDirPaths(in *instance) []string {
	if session := d.rtorrentSessionPath(in); session != "" {
		return []string{session}
	}
	var out []string
	if in.kube == nil {
		home := in.homeHost
		if home == "" {
			home = in.home
		}
		if home != "" {
			if d.configDirExists(in, "sessions") {
				out = append(out, path.Join(home, "sessions"))
			}
			if d.configDirExists(in, ".sessions") {
				out = append(out, path.Join(home, ".sessions"))
			}
		}
		return out
	}
	if in.configMount != "" {
		if d.configDirExists(in, "sessions") {
			out = append(out, path.Join(in.configMount, "sessions"))
		}
		if d.configDirExists(in, ".sessions") {
			out = append(out, path.Join(in.configMount, ".sessions"))
		}
	}
	return out
}

func pathUnderAny(p string, dirs []string) bool {
	for _, dir := range dirs {
		dir = path.Clean(dir)
		if p == dir || strings.HasPrefix(p, dir+"/") {
			return true
		}
	}
	return false
}

// rtorrentSessionPath is the session directory the source rc names, with ~
// expanded from the app's home; "" when the rc names none.
func (d *discovery) rtorrentSessionPath(in *instance) string {
	for _, name := range []string{rtorrentRC, rtorrentDotRC} {
		raw, ok, err := d.configFile(in, name)
		if err != nil || !ok {
			continue
		}
		session := rtorrent.SessionPath(raw)
		if session == "" {
			return ""
		}
		home := in.homeHost
		if home == "" {
			home = in.home
		}
		base := home
		if base == "" && in.kube != nil {
			base = in.configMount
		}
		if expanded, ok := plan.ExpandHome(base, session); ok {
			session = expanded
		}
		if !path.IsAbs(session) && base != "" {
			session = path.Join(base, session)
		}
		return path.Clean(session)
	}
	return ""
}

// rtorrentSessionRel is the source session directory inside the app's config
// root, as the swizzin reader maps it and the rewriter looks for it.
func (d *discovery) rtorrentSessionRel(in *instance) string {
	session := d.rtorrentSessionPath(in)
	if session == "" {
		return ""
	}
	home := in.homeHost
	if home == "" {
		home = in.home
	}
	if in.kube == nil {
		if home != "" {
			if rel, ok := trimDir(session, home); ok && rel != "" {
				return rel
			}
		}
		return path.Base(session)
	}
	if in.configMount != "" {
		if rel, ok := trimDir(session, in.configMount); ok && rel != "" {
			return rel
		}
	}
	if home != "" {
		if rel, ok := trimDir(session, home); ok && rel != "" {
			return rel
		}
	}
	return path.Base(session)
}

// configDirExists reports whether an app's config root has a directory named
// rel, through the same ConfigTree every config read uses.
func (d *discovery) configDirExists(in *instance, rel string) bool {
	tree, err := in.config.Open(d.opt.Config)
	if err != nil {
		return false
	}
	defer tree.Close()
	rel = path.Clean(rel)
	parent := path.Dir(rel)
	if parent == "." {
		parent = "."
	}
	entries, err := tree.ReadDir(parent)
	if err != nil {
		return false
	}
	base := path.Base(rel)
	for _, e := range entries {
		if e.Name() == base && e.IsDir() {
			return true
		}
	}
	return false
}

// rtorrentSessionRules maps the source's session directory onto the chart's
// /config/sessions so a magnet placeholder's stored directory is covered.
//
//nolint:gocognit // one pass over swizzin and Kubernetes session path shapes.
func (d *discovery) rtorrentSessionRules(in *instance) []plan.PathRule {
	if in.app != rtorrentApp {
		return nil
	}
	var froms []string
	if session := d.rtorrentSessionPath(in); session != "" {
		mapped := false
		if in.kube == nil {
			home := in.homeHost
			if home == "" {
				home = in.home
			}
			if home != "" {
				if rel, ok := trimDir(session, home); ok && rel != "" {
					mapped = true
				}
			}
		} else if in.configMount != "" {
			if rel, ok := trimDir(session, in.configMount); ok && rel != "" {
				mapped = true
			}
		}
		if mapped {
			froms = append(froms, session)
		}
	} else if in.kube == nil {
		home := in.homeHost
		if home == "" {
			home = in.home
		}
		if home != "" {
			if d.configDirExists(in, "sessions") {
				froms = append(froms, path.Join(home, "sessions"))
			}
			if d.configDirExists(in, ".sessions") {
				froms = append(froms, path.Join(home, ".sessions"))
			}
		}
	} else if in.configMount != "" {
		if d.configDirExists(in, "sessions") {
			froms = append(froms, path.Join(in.configMount, "sessions"))
		}
		if d.configDirExists(in, ".sessions") {
			froms = append(froms, path.Join(in.configMount, ".sessions"))
		}
	}
	var out []plan.PathRule
	for _, from := range froms {
		from = path.Clean(from)
		if from == "/config/sessions" {
			continue
		}
		out = append(out, plan.PathRule{From: from, To: "/config/sessions"})
	}
	return out
}

func (d *discovery) sabnzbdStoredPaths(in *instance) ([]string, error) {
	raw, ok, err := d.configFile(in, "sabnzbd.ini")
	if err != nil || !ok {
		return nil, err
	}
	f, err := sabconf.Parse(raw)
	if err != nil {
		return nil, nil
	}
	var out []string
	for _, key := range []string{"complete_dir", "download_dir", "script_dir", "nzb_backup_dir"} {
		if v, ok := f.Get("misc", key); ok && strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
	}
	for _, name := range f.Children("categories") {
		if v, ok := f.Get("categories,"+name, "dir"); ok && strings.TrimSpace(v) != "" {
			out = append(out, strings.TrimSpace(v))
		}
	}
	return out, nil
}

func (d *discovery) nzbgetStoredPaths(in *instance) ([]string, error) {
	raw, ok, err := d.configFile(in, "nzbget.conf")
	if err != nil || !ok {
		return nil, err
	}
	f, err := nzbconf.Parse(raw)
	if err != nil {
		return nil, nil
	}
	var out []string
	seen := map[string]bool{}
	for _, key := range []string{"DestDir", "InterDir", "UnpackPassFile"} {
		if v, ok := f.Get(key); ok && strings.TrimSpace(v) != "" {
			out = append(out, d.nzbgetHostPath(in, f, v))
		}
	}
	for _, key := range f.Keys() {
		index, ok := nzbconf.CategoryIndex(key)
		if !ok || !strings.EqualFold(key, nzbconf.CategoryKey(index, "DestDir")) {
			continue
		}
		if seen[strings.ToLower(key)] {
			continue
		}
		seen[strings.ToLower(key)] = true
		if v, ok := f.Get(key); ok && strings.TrimSpace(v) != "" {
			out = append(out, d.nzbgetHostPath(in, f, v))
		}
	}
	return out, nil
}

// https://github.com/nzbgetcom/nzbget/blob/main/linux/build-nzbget.sh ships MainDir=${AppDir}/downloads.
func (d *discovery) nzbgetHostPath(in *instance, f *nzbconf.File, value string) string {
	value = strings.TrimSpace(value)
	if in.kind != plan.Swizzin || d.inv.Layout == nil {
		return value
	}
	mainDir, _ := f.Get("MainDir")
	value = strings.ReplaceAll(value, "${MainDir}", strings.TrimSpace(mainDir))
	for _, e := range in.config.Entries {
		if e.To == "nzbget.conf" {
			value = strings.ReplaceAll(value, "${AppDir}", path.Dir(e.From))
		}
	}
	if rest, ok := strings.CutPrefix(value, "~/"); ok {
		value = path.Join(d.inv.Layout.Home, rest)
	}
	return value
}

func (d *discovery) plexStoredPaths(ctx context.Context, in *instance) ([]string, error) {
	var out []string
	home, found := "", false
	for _, candidate := range carry.PlexHomeDirs {
		if d.configHas(in, path.Join(candidate, carry.PlexPrefsName)) || d.configHas(in, path.Join(candidate, carry.PlexDBRel)) {
			home, found = candidate, true
			break
		}
	}
	if !found {
		return nil, nil
	}
	if raw, ok, err := d.configFile(in, path.Join(home, carry.PlexPrefsName)); err != nil {
		return nil, err
	} else if ok {
		attrs := plexPrefsPaths(raw)
		out = append(out, attrs...)
	}
	dbRel := path.Join(home, carry.PlexDBRel)
	if !d.configHas(in, dbRel) {
		return out, nil
	}
	tmp, err := os.MkdirTemp(d.opt.TempDir, "discover-") //nolint:forbidigo // a 0700 directory under a random name: mkdir is atomic, nothing can be planted
	if err != nil {
		return nil, fmt.Errorf("copy %s's database: %w", in.name, err)
	}
	defer os.RemoveAll(tmp) //nolint:forbidigo // the 0700 directory this run made under a random name
	copyPath := filepath.Join(tmp, "plex.db")
	if err := copyDatabase(d.appConfig(in), dbRel, copyPath); err != nil {
		if errors.Is(err, fs.ErrNotExist) || err.Error() == nothingToCopy {
			return out, nil
		}
		return nil, fmt.Errorf("%s's %s: %w", in.name, dbRel, err)
	}
	db, err := sqlitedb.OpenReadOnly(ctx, copyPath)
	if err != nil {
		return nil, fmt.Errorf("%s's database: %w", in.name, err)
	}
	defer db.Close()
	if ok, err := sqlitedb.HasTable(ctx, db, "section_locations"); err != nil || !ok {
		return out, err
	}
	rows, err := db.QueryContext(ctx, "SELECT root_path FROM section_locations WHERE root_path IS NOT NULL AND root_path <> ''")
	if err != nil {
		return out, fmt.Errorf("%s's sections: %w", in.name, err)
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return out, err
		}
		if p != "" {
			out = append(out, p)
		}
	}
	return out, rows.Err()
}

func plexPrefsPaths(raw []byte) []string {
	dec := xml.NewDecoder(bytes.NewReader(raw))
	var out []string
	for {
		tok, err := dec.Token()
		if err != nil {
			return out
		}
		start, ok := tok.(xml.StartElement)
		if !ok || start.Name.Local != "Preferences" {
			continue
		}
		for _, a := range start.Attr {
			plexPrefsAttr(a.Name.Local, a.Value, &out)
		}
		return out
	}
}

// plexPrefsAttr records one Preferences attribute that names a data directory;
// a file-valued path names its directory, which is the root box can mount.
func plexPrefsAttr(name, value string, out *[]string) {
	switch name {
	case "CinemaTrailersPrerollID":
		for _, item := range strings.FieldsFunc(value, func(r rune) bool { return r == ',' || r == ';' }) {
			item = strings.TrimSpace(item)
			if path.IsAbs(item) {
				*out = append(*out, item)
			}
		}
	case "TranscoderTempDirectory", "ButlerDatabaseBackupPath":
		if v := strings.TrimSpace(value); v != "" {
			*out = append(*out, v)
		}
	case "customCertificatePath", "iTunesLibraryXmlPath":
		if v := strings.TrimSpace(value); path.IsAbs(v) {
			*out = append(*out, path.Dir(v))
		}
	}
}

func (d *discovery) syncthingStoredPaths(in *instance) ([]string, error) {
	raw, err := d.syncthingFolders(in)
	if err != nil {
		return nil, err
	}
	var out []string
	for _, stored := range raw {
		full, ok := plan.ExpandHome(in.home, stored)
		if ok && path.IsAbs(full) {
			out = append(out, full)
		}
	}
	return out, nil
}
