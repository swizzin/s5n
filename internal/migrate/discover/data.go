package discover

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
	"github.com/swizzin/s5n/internal/qbtconf"
)

// findData decides where the source kept downloads and library, the one fact the
// path table is built from. Downloads come from a torrent client's save path, the
// library from the Arrs' root folders, and both must be directories directly under
// one root: otherwise a download and its import cannot share an inode, the one
// thing this migration keeps. The library's directories map onto box's
// categories.
func (d *discovery) findData(ctx context.Context) (*plan.Data, error) {
	client := d.byApp("qbittorrent")
	name := "qBittorrent"
	if client == nil {
		client = d.byApp("transmission")
		name = "Transmission"
	}
	if client == nil {
		client = d.byApp("rtorrent")
		name = "rTorrent"
	}
	if client == nil {
		return nil, errors.New("the source runs no qBittorrent, Transmission or rTorrent: discovery finds the data root from a torrent client's save path, and a plan with no data adopts nothing")
	}
	savePath, fallback, err := d.clientSavePath(client)
	if err != nil {
		return nil, err
	}
	downloadsHost, ok := client.wl.hostDirOf(client.container, savePath)
	if !ok {
		return nil, fmt.Errorf("%s saves under %s, which no host-backed mount of %s covers: discovery cannot tell which host directory the downloads are in",
			name, savePath, workloadID(client.wl))
	}
	if fallback {
		d.note("%s's config names no save path, so its downloads are the mount it keeps at %s: %s", name, savePath, downloadsHost)
	}
	root := path.Dir(downloadsHost)
	if root == "/" || root == "." {
		return nil, fmt.Errorf("%s downloads into %s, which has no parent directory to be the data root", name, downloadsHost)
	}

	placed, err := d.rootFolderPaths(ctx)
	if err != nil {
		return nil, err
	}
	mediaHosts, err := d.mediaDirs(root, downloadsHost, placed)
	if err != nil {
		return nil, err
	}
	media, err := mediaName(root, mediaHosts)
	if err != nil {
		return nil, err
	}
	data := &plan.Data{Root: root, Downloads: path.Base(downloadsHost), Media: media}
	data.Folders = d.mediaFolders(root, media, placed)
	if data.Downloads == data.Media {
		return nil, movedByHand(root, downloadsHost, mediaHosts,
			fmt.Sprintf("the downloads and the library are both under %s", path.Join(root, media)))
	}
	return data, nil
}

// placed is one root folder as the app saw it and as it is on this host.
type placed struct {
	// instance is the box instance whose database named it.
	instance string
	// container is the directory inside the app's pod.
	container string
	// host is the directory behind the app's library mount.
	host string
}

// rootFolderPaths is every library root folder as the app saw it and on this host;
// both the library directory and the categories come from it.
func (d *discovery) rootFolderPaths(ctx context.Context) ([]placed, error) {
	var out []placed
	for _, in := range d.instances {
		if !in.info.library {
			continue
		}
		folders, category, err := d.readLibrary(ctx, in)
		if err != nil {
			return nil, err
		}
		in.downloadCategory = category
		for _, folder := range folders {
			host, ok := in.wl.hostDirOf(in.container, folder)
			if !ok {
				return nil, fmt.Errorf("%s root folder %s is not under a host-backed mount of %s: discovery cannot tell where the library is",
					in.name, folder, workloadID(in.wl))
			}
			out = append(out, placed{instance: in.name, container: folder, host: host})
		}
	}
	return out, nil
}

// mediaFolders maps each instance's library directory onto its box category.
//
// One root folder under the library per instance is the normal case. Two is a
// decision rather than a guess: the first in name order is taken, marked as a
// default with the reason, and a guided run shows it. A root folder somewhere
// else is not this library at all -- it is left where it is, and the Arr keeps
// it beside the category box adds.
func (d *discovery) mediaFolders(root, media string, placed []placed) []plan.MediaFolder {
	library := path.Join(root, media)
	byInstance := map[string][]string{}
	for _, p := range placed {
		rel, ok := trimDir(p.host, library)
		if !ok || rel == "" {
			d.note("%s keeps its root folder %s outside %s, so it is not renamed: box adds /data/media/%s beside it",
				p.instance, p.container, library, d.categoryOf(p.instance))
			continue
		}
		byInstance[p.instance] = append(byInstance[p.instance], rel)
	}
	if len(d.opt.Categories) == 0 {
		d.note("box was given no chart categories, so every library directory keeps the name the source gave it")
		return nil
	}
	var out []plan.MediaFolder
	taken := map[string]bool{}
	for _, in := range d.instances {
		rels := byInstance[in.name]
		if len(rels) == 0 {
			continue
		}
		sort.Strings(rels)
		category := d.categoryOf(in.name)
		if category == "" {
			d.note("box's values name no category for %s, so %s keeps the name the source gave it", in.name, rels[0])
			continue
		}
		folder := plan.MediaFolder{From: rels[0], To: category}
		if len(rels) > 1 {
			folder.Default = true
			folder.Why = fmt.Sprintf("rewrite to %s: %s keeps two or more root folders under %s (%s), and the first is the one that becomes its category",
				category, in.name, library, strings.Join(rels, ", "))
			d.note("%s keeps two root folders under %s (%s), so only %s becomes %s and the rest keep their names",
				in.name, library, strings.Join(rels, ", "), rels[0], category)
		}
		if taken[folder.From] {
			// Two instances keeping one directory is one directory: it can
			// only become one category, and the second Arr keeps it as it is.
			d.note("%s keeps the same root folder as another instance (%s), so %s is not renamed again",
				in.name, path.Join(library, folder.From), folder.From)
			continue
		}
		taken[folder.From] = true
		out = append(out, folder)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].From < out[j].From })
	return out
}

// categoryOf is the directory box's values give one instance, empty when the
// chart named none.
func (d *discovery) categoryOf(instance string) string {
	return d.opt.Categories[instance]
}

// mediaName is the one directory under the data root the Arrs' root folders live
func mediaName(root string, hosts []string) (string, error) {
	var name string
	var problems []string
	for _, hostPath := range hosts {
		rel, ok := trimDir(hostPath, root)
		if !ok || rel == "" {
			problems = append(problems, fmt.Sprintf("%s is not under it", hostPath))
			continue
		}
		segment, _, _ := strings.Cut(rel, "/")
		switch {
		case name == "":
			name = segment
		case segment != name:
			problems = append(problems, fmt.Sprintf("one root folder is under %s and another under %s", name, segment))
		}
	}
	if len(problems) > 0 {
		sort.Strings(problems)
		return "", movedByHand(root, "", hosts, strings.Join(problems, " and "))
	}
	if name == "" {
		return "", fmt.Errorf("no Arr root folder names the library and no mount sits beside the downloads under %s", root)
	}
	return name, nil
}

// movedByHand is the one refusal a data layout box cannot adopt gets: the
// A rename keeps every hardlink, so it is the only way the data moves; a move
// between filesystems copies, and the copy an Arr imports would stop sharing an
// never by moving").
func movedByHand(root, downloadsHost string, mediaHosts []string, problem string) error {
	where := ""
	if downloadsHost != "" {
		where = fmt.Sprintf(", and the downloads are %s", downloadsHost)
	}
	if len(mediaHosts) > 0 {
		where += fmt.Sprintf(", and the library is %s", strings.Join(mediaHosts, " and "))
	}
	return fmt.Errorf("the data has to be moved by hand first: box adopts %s as the data root and needs the downloads and the library as two directories directly under it%s, but %s",
		root, where, problem)
}

// byApp is the instance of a catalog app, when the source runs it.
func (d *discovery) byApp(app string) *instance {
	for _, in := range d.instances {
		if in.app == app {
			return in
		}
	}
	return nil
}

// clientSavePath is where one torrent client stored its downloads, as the app saw it.
func (d *discovery) clientSavePath(in *instance) (string, bool, error) {
	switch in.app {
	case "transmission":
		return d.transmissionSavePath(in)
	case "rtorrent":
		return d.rtorrentSavePath(in)
	}
	return d.qbtSavePath(in)
}

// transmissionSavePath is download-dir in settings.json (or its snake_case spelling),
// and the mount the chart names when the source never wrote one.
func (d *discovery) transmissionSavePath(in *instance) (string, bool, error) {
	data, ok, err := appConfig{d: d, dir: in.configDir}.file("settings.json")
	if err != nil {
		return "", false, fmt.Errorf("read Transmission's settings: %w", err)
	}
	if ok {
		var fields map[string]json.RawMessage
		if json.Unmarshal(data, &fields) == nil {
			for _, key := range []string{"download-dir", "download_dir"} {
				var dir string
				if raw, ok := fields[key]; ok && json.Unmarshal(raw, &dir) == nil && strings.TrimSpace(dir) != "" {
					return dir, false, nil
				}
			}
		}
	}
	if _, ok := in.container.mountAt("/downloads"); ok {
		return "/downloads", true, nil
	}
	return "", false, fmt.Errorf("transmission's settings name no download directory and %s mounts nothing at /downloads: discovery cannot tell where the downloads are", workloadID(in.wl))
}

// rtorrentSavePath is directory.default.set in the rc the source kept (or its older
// spelling), and the mount the chart names when the source never wrote one.
func (d *discovery) rtorrentSavePath(in *instance) (string, bool, error) {
	for _, name := range []string{"rtorrent.rc", ".rtorrent.rc"} {
		data, ok, err := appConfig{d: d, dir: in.configDir}.file(name)
		if err != nil {
			return "", false, fmt.Errorf("read rTorrent's rc: %w", err)
		}
		if !ok {
			continue
		}
		for _, line := range strings.Split(string(data), "\n") {
			line = strings.TrimSpace(line)
			if strings.HasPrefix(line, "#") {
				continue
			}
			key, value, ok := strings.Cut(line, "=")
			if !ok {
				continue
			}
			switch strings.TrimSpace(key) {
			case "directory.default.set", "directory":
				if dir := strings.TrimSpace(value); dir != "" {
					return dir, false, nil
				}
			}
		}
		break
	}
	if _, ok := in.container.mountAt("/downloads"); ok {
		return "/downloads", true, nil
	}
	return "", false, fmt.Errorf("rTorrent's rc names no download directory and %s mounts nothing at /downloads: discovery cannot tell where the downloads are", workloadID(in.wl))
}

// qbtSavePath is the directory qBittorrent saved into, as qBittorrent saw it,
// and whether it came from the mount rather than from the app's config.
func (d *discovery) qbtSavePath(qbit *instance) (string, bool, error) {
	data, ok, err := appConfig{d: d, dir: qbit.configDir}.file("qBittorrent/qBittorrent.conf")
	if err != nil {
		return "", false, fmt.Errorf("read qBittorrent's config: %w", err)
	}
	if ok {
		doc := qbtconf.Parse(data)
		for _, key := range []struct{ section, key string }{
			// Session/DefaultSavePath, escaped as QSettings writes it.
			{"BitTorrent", `Session\DefaultSavePath`},
			// The chart's init container seeds that section, and an install
			{preferencesSection, `Session\DefaultSavePath`},
			// Pre-4.2, folded forward on first start.
			{preferencesSection, `Downloads\SavePath`},
		} {
			// The value as the app reads it: QSettings quotes a path holding
			// a space or list syntax, and the quotes are not part of the path.
			if v, ok := doc.Get(key.section, key.key); ok {
				if p := strings.TrimSpace(qbtconf.Unquote(v)); p != "" {
					return p, false, nil
				}
			}
		}
	}
	// Never started, or no save path set: the mount the chart names is the only
	// thing left to go on, and taking it is reported rather than assumed.
	if _, ok := qbit.container.mountAt("/downloads"); ok {
		return "/downloads", true, nil
	}
	return "", false, fmt.Errorf("qBittorrent's config names no save path and %s mounts nothing at /downloads: discovery cannot tell where the downloads are", workloadID(qbit.wl))
}

// mediaDirs is the host directories the Arrs keep their root folders in, as far
// as they are under the data root. Without an Arr to ask (a source whose Arrs
// are elsewhere), the only other thing that can say is the mounts themselves:
// one directory beside the downloads, under the same root, and nothing else.
// That is reported, because it is a shape rather than a setting.
//
// A root folder outside the root is not part of this library: box adopts the
// data where it is, and a library on another filesystem cannot share an inode
// with the download it came from. It is left where it is, and the mapping says
// so once.
func (d *discovery) mediaDirs(root, downloadsHost string, placed []placed) ([]string, error) {
	var out []string
	for _, p := range placed {
		if rel, ok := trimDir(p.host, root); ok && rel != "" {
			out = append(out, p.host)
		}
	}
	if len(out) > 0 {
		return out, nil
	}
	siblings := make(map[string]string)
	for _, in := range d.instances {
		for _, m := range in.container.Mounts {
			vol, ok := in.wl.Volumes[m.Volume]
			if !ok || vol.HostPath == "" || path.Clean(m.Path) == in.configMount ||
				(m.Volume == in.configVolume && covers(m.Path, in.configMount)) {
				continue
			}
			if path.Dir(vol.HostPath) != root || vol.HostPath == downloadsHost {
				continue
			}
			siblings[path.Base(vol.HostPath)] = vol.HostPath
		}
	}
	if len(siblings) == 1 {
		for _, host := range siblings {
			d.note("no Arr root folder names the library, so it is taken as %s, the one directory beside the downloads under %s", host, root)
			return []string{host}, nil
		}
	}
	names := make([]string, 0, len(siblings))
	for name := range siblings {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		if len(placed) > 0 {
			return nil, fmt.Errorf("every Arr root folder is outside %s (%s), so discovery cannot tell which directory under it is the library",
				root, strings.Join(placedHosts(placed), ", "))
		}
		return nil, fmt.Errorf("no Arr is in the source to name its root folders, and no mount sits beside %s under %s", downloadsHost, root)
	}
	return nil, fmt.Errorf("no Arr is in the source to name its root folders, and the directories beside %s under %s are %s, so discovery cannot tell which one is the library",
		downloadsHost, root, strings.Join(names, ", "))
}

// placedHosts is every root folder's host directory, for a refusal that names
func placedHosts(placed []placed) []string {
	out := make([]string, len(placed))
	for i, p := range placed {
		out[i] = p.host
	}
	return out
}

// readLibrary reads an Arr's root folders and the category its download client
// uses, out of its database. The database is copied first: discovery changes
// nothing in the source, and a read of a live SQLite file can leave a -shm or a
// checkpoint behind. The copy is checked with SQLite's own integrity check,
// because a copy taken between two of the app's writes is torn and its rows
// would be a wrong answer rather than a stale one.
func (d *discovery) readLibrary(ctx context.Context, in *instance) ([]string, string, error) {
	dbName := in.app + ".db"
	tmp, err := os.MkdirTemp(d.opt.TempDir, "discover-") //nolint:forbidigo // a 0700 directory under a random name: mkdir is atomic, nothing can be planted
	if err != nil {
		return nil, "", fmt.Errorf("copy %s's database: %w", in.name, err)
	}
	defer os.RemoveAll(tmp) //nolint:forbidigo // the 0700 directory this run made under a random name
	copyPath := filepath.Join(tmp, dbName)
	if err := copyDatabase(appConfig{d: d, dir: in.configDir}, dbName, copyPath); err != nil {
		var out *linkOutside
		if errors.As(err, &out) {
			return nil, "", fmt.Errorf("%s's %s was not read: %s leads outside %s, and discovery reads the root folders from it", in.name, dbName, path.Join(in.configDir, out.file), in.configDir)
		}
		return nil, "", fmt.Errorf("%s keeps no %s under %s: discovery reads its root folders from it (%w)", in.name, dbName, in.configDir, err)
	}
	db, err := sqlitedb.OpenReadOnly(ctx, copyPath)
	if err != nil {
		return nil, "", fmt.Errorf("%s's database: %w", in.name, err)
	}
	defer db.Close()
	problems, err := sqlitedb.IntegrityCheck(ctx, db)
	if err != nil {
		return nil, "", fmt.Errorf("check %s's database copy: %w", in.name, err)
	}
	if len(problems) > 0 {
		return nil, "", fmt.Errorf("the copy of %s's database is torn (%s): stop the app and run discovery again", in.name, strings.Join(problems, "; "))
	}
	folders, err := queryRootFolders(ctx, db)
	if err != nil {
		return nil, "", fmt.Errorf("%s's %s: %w", in.name, dbName, err)
	}
	if len(folders) == 0 {
		return nil, "", fmt.Errorf("%s has no root folder: a plan needs the directory its library lives in, so add one in the app and run discovery again", in.name)
	}
	category, err := queryDownloadCategory(ctx, db, in.app)
	if err != nil {
		return nil, "", fmt.Errorf("%s's %s: %w", in.name, dbName, err)
	}
	return folders, category, nil
}

// queryRootFolders reads the one table discovery needs: the Arr's root folders,
func queryRootFolders(ctx context.Context, db *sql.DB) ([]string, error) {
	rows, err := db.QueryContext(ctx, `SELECT "Path" FROM "RootFolders" ORDER BY "Path"`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var folder string
		if err := rows.Scan(&folder); err != nil {
			return nil, err
		}
		if folder != "" {
			out = append(out, folder)
		}
	}
	return out, rows.Err()
}

// queryDownloadCategory reads the category the Arr's own download client
// downloads into: the one enabled qBittorrent client's category, because that
// is the directory the app's torrents are in and a migrated box never moves
func queryDownloadCategory(ctx context.Context, db *sql.DB, app string) (string, error) {
	found, err := hasTable(ctx, db, "DownloadClients")
	if err != nil || !found {
		return "", err
	}
	rows, err := db.QueryContext(ctx, `SELECT "Id", "Enable", "Implementation", "Settings" FROM "DownloadClients" ORDER BY "Id"`)
	if err != nil {
		return "", err
	}
	defer rows.Close()
	category := ""
	seen := 0
	for rows.Next() {
		var id int64
		var enable sql.NullInt64
		var implementation, settings sql.NullString
		if err := rows.Scan(&id, &enable, &implementation, &settings); err != nil {
			return "", err
		}
		if !strings.EqualFold(implementation.String, "QBittorrent") {
			continue
		}
		if enable.Valid && enable.Int64 == 0 {
			continue
		}
		seen++
		if seen > 1 {
			// Two enabled clients are two directories, and box wires one:
			// the first the app has is the one it was set up with.
			continue
		}
		category = settingsCategory(settings.String, app)
	}
	return category, rows.Err()
}

// settingsCategory is the category one client's settings name, read out of the
func settingsCategory(settings, app string) string {
	if strings.TrimSpace(settings) == "" {
		return ""
	}
	var f map[string]any
	if err := json.Unmarshal([]byte(settings), &f); err != nil {
		return ""
	}
	key := "tvCategory"
	if app == "radarr" {
		key = "movieCategory"
	}
	if app == "lidarr" {
		// A Lidarr client has one category and it is the one its downloads are
		// in (QBittorrentSettings.MusicCategory at v3.1.2.4902).
		key = "musicCategory"
	}
	for k, v := range f {
		if !strings.EqualFold(k, key) {
			continue
		}
		s, _ := v.(string)
		return strings.TrimSpace(s)
	}
	return ""
}

// hasTable reports whether a database has a table of that name. A schema is the
// app's, not this package's: a synthetic one, and an app before it wrote its
func hasTable(ctx context.Context, db *sql.DB, name string) (bool, error) {
	rows, err := db.QueryContext(ctx, `SELECT 1 FROM sqlite_master WHERE type = 'table' AND name = ?`, name)
	if err != nil {
		return false, err
	}
	defer rows.Close()
	return rows.Next(), rows.Err()
}

// copyDatabase copies a SQLite database and the two companion files a WAL-mode
// database needs, through the handle on the app's config directory. The WAL holds
// the copying the database alone would read an older state than the app has.
func copyDatabase(conf appConfig, name, dest string) error {
	tree, err := conf.d.opt.Config.Open(conf.dir)
	if err != nil {
		return err
	}
	defer tree.Close()
	found := false
	for _, suffix := range []string{"", "-wal", "-shm"} {
		err := copyOne(tree, name+suffix, dest+suffix)
		if err != nil {
			if errors.Is(err, fs.ErrNotExist) && suffix != "" {
				// A database with no journal beside it is one the app is not
				// writing, and copying it alone is the whole of it.
				continue
			}
			return err
		}
		found = true
	}
	if !found {
		return errors.New("nothing to copy")
	}
	return nil
}

// copyOne copies one file of the database into dest, and leaves nothing behind when
// it could not be read.
func copyOne(tree ConfigReader, name, dest string) error {
	out, err := os.OpenFile(dest, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o600) //nolint:forbidigo // dest sits inside the 0700 directory this run made under a random name
	if err != nil {
		return err
	}
	err = tree.ReadTo(name, out)
	if cerr := out.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		os.Remove(dest) //nolint:forbidigo // the file this run just made, inside the same 0700 directory
	}
	return err
}
