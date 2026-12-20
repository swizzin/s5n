package discover

import (
	"bytes"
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
	"github.com/swizzin/s5n/internal/nzbconf"
	"github.com/swizzin/s5n/internal/qbtconf"
	"github.com/swizzin/s5n/internal/sabconf"
)

// downloadsMount is where the chart mounts the data contract, and where a source
// that never wrote a path is assumed to download.
const downloadsMount = "/downloads"

// The download clients' catalog names, as charts/s5n/catalog.yaml spells them.
const (
	qbittorrentApp  = "qbittorrent"
	transmissionApp = "transmission"
	rtorrentApp     = "rtorrent"
	delugeApp       = "deluge"
	sabnzbdApp      = "sabnzbd"
	nzbgetApp       = "nzbget"
)

// downloadClients is the fixed order the data root is anchored on: the torrent
// clients first, then the usenet ones, each read from its own config. A source
// that runs two of them is read from the first here.
var downloadClients = []struct{ app, name string }{
	{qbittorrentApp, "qBittorrent"},
	{transmissionApp, "Transmission"},
	{rtorrentApp, "rTorrent"},
	{delugeApp, "Deluge"},
	{sabnzbdApp, "SABnzbd"},
	{nzbgetApp, "NZBGet"},
}

// usenetClients are the clients whose config names the directory finished
// downloads land in, which is a directory inside the tree the source mounted:
// SABnzbd's complete_dir and NZBGet's DestDir are /downloads/complete on the
// images' own configs, and /data/downloads on box's.
var usenetClients = map[string]bool{sabnzbdApp: true, nzbgetApp: true}

// downloadClientNames is downloadClients as a sentence names them.
var downloadClientNames = func() string {
	names := make([]string, len(downloadClients))
	for i, c := range downloadClients {
		names[i] = c.name
	}
	return strings.Join(names, ", ")
}()

// findData decides where the source kept downloads and library, the one fact the
// path table is built from. A download client names the downloads tree, the
// library comes from the Arrs' root folders or the mount beside it, and both are
// directories directly under one root: otherwise a download and its import
// cannot share an inode, the one thing this migration keeps. A source with no
// download client at all has the person name the root (findDataWithoutClient).
// The library's directories map onto box's categories.
func (d *discovery) findData(ctx context.Context) ([]plan.Data, error) {
	client, name := d.downloadClient()
	if client == nil {
		return d.findDataWithoutClient(ctx)
	}
	if given := strings.TrimSpace(d.opt.DataPath); given != "" {
		// The client's own answer wins, and the person is told theirs was not
		// the one used: the flag is for a source that has no client to ask.
		d.note("%s's save path names the data root, so --data-path (%s) is not used: it is for a source that runs no download client", name, given)
	}
	savePath, fallback, err := d.clientSavePath(client)
	if err != nil {
		return nil, err
	}
	placed, err := d.rootFolderPaths(ctx)
	if err != nil {
		return nil, err
	}
	downloadsHost, root, note, err := d.downloadsTree(client, name, savePath, placed)
	if err != nil {
		return nil, err
	}
	if note != "" {
		d.note("%s", note)
	}
	if fallback {
		d.note("%s's config names no save path, so its downloads are the mount it keeps at %s: %s", name, savePath, downloadsHost)
	}
	mediaHosts, mediaNote, err := d.mediaDirs(root, downloadsHost, placed)
	if err != nil {
		return nil, err
	}
	if mediaNote != "" {
		d.note("%s", mediaNote)
	}
	downloads := path.Base(downloadsHost)
	media, mediaErr, deferred := d.mediaUnderRoot(root, mediaHosts)
	if mediaErr != nil {
		return nil, mediaErr
	}
	if deferred {
		media = ""
	}
	data := &plan.Data{Root: root, Downloads: downloads, Media: media}
	if media != "" {
		data.Folders = d.mediaFolders(root, media, placed)
	}
	entries, err := d.expandData(ctx, data, placed)
	if err != nil {
		return nil, err
	}
	primary := &entries[0]
	if deferred {
		if primary.Media, primary.Folders, err = d.mediaOnRoot(primary, mediaHosts, placed); err != nil {
			return nil, err
		}
		media = primary.Media
	}
	if media != "" && primary.Downloads == primary.Media {
		return nil, movedByHand(primary.Root, downloadsHost, mediaHosts,
			fmt.Sprintf("the downloads and the library are both under %s", path.Join(primary.Root, primary.Media)))
	}
	return entries, nil
}

// downloadClient is the instance of the first client in downloadClients the
// source runs, and its name for a message.
func (d *discovery) downloadClient() (*instance, string) {
	for _, c := range downloadClients {
		if in := d.byApp(c.app); in != nil {
			return in, c.name
		}
	}
	return nil, ""
}

// downloadsTree is the host directory the source downloaded into and the root it
// sits under. A torrent client's save path is the tree it was given. A usenet
// client's completed directory is a directory inside that tree, so the mount it
// came from is tried first. The library decides between the two candidates: a
// root that does not hold it is not this source's. A source that mounts no library
// takes the first, which is the tree its client's kind names.
func (d *discovery) downloadsTree(in *instance, name, savePath string, placed []placed) (tree, root, note string, err error) {
	save, ok := in.wl.hostDirOf(in.container, savePath)
	if !ok {
		return "", "", "", fmt.Errorf("%s saves under %s, which no host-backed mount of %s covers: discovery cannot tell which host directory the downloads are in",
			name, savePath, workloadID(in.wl))
	}
	if in.onConfig(savePath) {
		return "", "", "", fmt.Errorf("%s saves under %s, inside its own config directory: the downloads have to be on a data mount, so move them out of the config claim first",
			name, savePath)
	}
	candidates := []string{save}
	if mountHost, ok := in.mountHost(savePath); ok && mountHost != path.Clean(save) {
		if usenetClients[in.app] {
			candidates = []string{mountHost, save}
		} else {
			candidates = append(candidates, mountHost)
		}
	}
	var first, firstNote string
	var firstErr error
	for _, c := range candidates {
		r := path.Dir(c)
		if r == "/" || r == "." || r == c {
			if firstErr == nil {
				firstErr = fmt.Errorf("%s downloads into %s, which has no parent directory to be the data root", name, c)
			}
			continue
		}
		hosts, n, err := d.mediaDirs(r, c, placed)
		if err != nil {
			if firstErr == nil {
				firstErr = err
			}
			continue
		}
		if first == "" {
			first, firstNote = c, n
		}
		if len(hosts) == 0 {
			continue
		}
		// A candidate whose own name is the library's is the root itself rather
		// than the downloads tree: the mount of /data a usenet client completed
		// into. The other candidate may still be the tree.
		if media, err := mediaName(r, hosts); err == nil && media != path.Base(c) {
			return c, r, n, nil
		}
	}
	if first == "" {
		if firstErr == nil {
			firstErr = fmt.Errorf("%s downloads into %s, which has no parent directory to be the data root", name, save)
		}
		return "", "", "", firstErr
	}
	return first, path.Dir(first), firstNote, nil
}

// findDataWithoutClient is a source that runs no download client: nothing in it
// names the downloads, so the person names the root. Discovery adopts what it
// finds under it, the library from the Arrs' root folders and the mounts and the
// downloads from the one mount that is not the library; either may be absent, and
// a source with neither adopts the root alone.
func (d *discovery) findDataWithoutClient(ctx context.Context) ([]plan.Data, error) {
	root, err := d.dataRoot()
	if err != nil {
		return nil, err
	}
	placed, err := d.rootFolderPaths(ctx)
	if err != nil {
		return nil, err
	}
	mediaHosts, note, err := d.mediaDirs(root, "", placed)
	if err != nil {
		return nil, err
	}
	if note != "" {
		d.note("%s", note)
	}
	media, mediaErr, deferred := d.mediaUnderRoot(root, mediaHosts)
	if mediaErr != nil {
		return nil, mediaErr
	}
	if deferred {
		media = ""
	}
	downloads, downloadsHost := d.downloadsUnder(root, media)
	data := &plan.Data{Root: root, Downloads: downloads, Media: media}
	if media != "" {
		data.Folders = d.mediaFolders(root, media, placed)
	}
	entries, err := d.expandData(ctx, data, placed)
	if err != nil {
		return nil, err
	}
	primary := &entries[0]
	if deferred {
		if primary.Media, primary.Folders, err = d.mediaOnRoot(primary, mediaHosts, placed); err != nil {
			return nil, err
		}
	}
	if downloads != "" && primary.Downloads == primary.Media {
		return nil, movedByHand(primary.Root, downloadsHost, mediaHosts,
			fmt.Sprintf("the downloads and the library are both under %s", path.Join(primary.Root, primary.Media)))
	}
	return entries, nil
}

// mediaUnderRoot names the library directory under root when every root folder
// is under it. A folder outside root waits for the widened root or an extra
// mount, so the caller names it after expandData instead.
func (d *discovery) mediaUnderRoot(root string, hosts []string) (media string, err error, deferred bool) {
	if len(hosts) == 0 {
		return "", nil, false
	}
	for _, h := range hosts {
		if _, ok := trimDir(h, root); !ok {
			return "", nil, true
		}
	}
	media, err = mediaName(root, hosts)
	return media, err, false
}

// mediaOnRoot names the library directory under the settled primary root, or
// leaves the primary with no media when the library is on an extra mount.
func (d *discovery) mediaOnRoot(primary *plan.Data, hosts []string, placed []placed) (string, []plan.MediaFolder, error) {
	for _, h := range hosts {
		if _, ok := trimDir(h, primary.Root); !ok {
			return "", nil, nil
		}
	}
	media, err := mediaName(primary.Root, hosts)
	if err != nil {
		return "", nil, err
	}
	return media, d.mediaFolders(primary.Root, media, placed), nil
}

// dataRoot is the root a source with no download client is adopted at: the one
// the person named, or the answer to the one question that names it.
func (d *discovery) dataRoot() (string, error) {
	root := strings.TrimSpace(d.opt.DataPath)
	if root == "" && d.opt.AskDataRoot != nil {
		answer, err := d.opt.AskDataRoot(d.dataRootCandidate())
		if err != nil {
			return "", err
		}
		root = strings.TrimSpace(answer)
	}
	if root == "" {
		return "", fmt.Errorf("the source runs no %s, so discovery cannot tell where its data is: name the directory its downloads and its library are under with --data-path <dir>", downloadClientNames)
	}
	root = path.Clean(root)
	if !path.IsAbs(root) || root == "/" {
		return "", fmt.Errorf("%s is not a data root: name one absolute directory, and not /", root)
	}
	if !d.mountsUnder(root) {
		return "", fmt.Errorf("nothing the source runs mounts a directory under %s, so it is not this source's data root: name the directory its apps keep the downloads and the library in", root)
	}
	return root, nil
}

// dataRootCandidate is what the question offers: the parent every host-backed
// mount of the source shares, which is where the downloads sit beside the
// library. Empty when they share none, so the person names the root outright.
func (d *discovery) dataRootCandidate() string {
	parent := ""
	for _, in := range d.instances {
		for _, m := range in.container.Mounts {
			if in.isConfigMount(m) {
				continue
			}
			vol, ok := in.wl.Volumes[m.Volume]
			if !ok || vol.HostPath == "" {
				continue
			}
			p := path.Dir(path.Clean(vol.HostPath))
			if parent == "" {
				parent = p
				continue
			}
			if p != parent {
				return ""
			}
		}
	}
	return parent
}

// mountsUnder says at least one app's host-backed mount is under root. The
// person's answer is the only thing naming a source with no client, so it is
// checked against the tree discovery did read.
func (d *discovery) mountsUnder(root string) bool {
	for _, in := range d.instances {
		for _, m := range in.container.Mounts {
			vol, ok := in.wl.Volumes[m.Volume]
			if !ok || vol.HostPath == "" {
				continue
			}
			if _, ok := trimDir(vol.HostPath, root); ok {
				return true
			}
		}
	}
	return false
}

// rootLibrary is the library a source that mounts the data root itself leaves
// there: the one directory under it that is not the downloads, with the line that
// says so. Nothing for a source that mounts no root, or one whose root holds more
// than that one directory, where discovery names no library rather than pick.
func (d *discovery) rootLibrary(root string) ([]string, string) {
	if !d.rootMounted(root) {
		return nil, ""
	}
	children, err := d.rootChildren(root)
	if err != nil {
		d.note("%v", err)
		return nil, ""
	}
	var rest []string
	for _, name := range children {
		if !strings.EqualFold(name, plan.DownloadsDir) {
			rest = append(rest, name)
		}
	}
	if len(rest) != 1 {
		return nil, ""
	}
	host := path.Join(root, rest[0])
	return []string{host}, fmt.Sprintf("the source mounts its data root itself, so the library is the one directory under it that is not the downloads: %s", host)
}

// downloadsUnder is the one directory directly under the root a mount names as
// the downloads, for a source whose client cannot say: a host mount that is not
// the library. Two of them are two directories, and box names neither. A source
// whose app mounts the root itself names both children: the one the contract
// calls downloads is the downloads.
func (d *discovery) downloadsUnder(root, media string) (string, string) {
	found, host := "", ""
	several := false
	for _, in := range d.instances {
		for _, m := range in.container.Mounts {
			if in.isConfigMount(m) {
				continue
			}
			vol, ok := in.wl.Volumes[m.Volume]
			if !ok || vol.HostPath == "" {
				continue
			}
			rel, ok := trimDir(vol.HostPath, root)
			if !ok || rel == "" || strings.Contains(rel, "/") || rel == media {
				continue
			}
			if found != "" && rel != found {
				several = true
				continue
			}
			found, host = rel, vol.HostPath
		}
	}
	if several {
		d.note("the source mounts more than one directory under %s that is not its library, so the plan names no downloads directory", root)
		return "", ""
	}
	if found != "" {
		return found, host
	}
	if name := d.rootChild(root, plan.DownloadsDir); name != "" {
		return name, path.Join(root, name)
	}
	return "", ""
}

// rootChildren is the directories directly under the data root, read through the
// handle discovery reads every config through: a source whose app mounts the root
// itself has no directory beside the downloads, so the root's own children are
// what its apps see. Each app's config directory is not data.
func (d *discovery) rootChildren(root string) ([]string, error) {
	if names, ok := d.children[root]; ok {
		return names, nil
	}
	tree, err := d.opt.Config.Open(root)
	if err != nil {
		return nil, fmt.Errorf("read the data root %s: %w", root, err)
	}
	defer tree.Close()
	entries, err := tree.ReadDir(".")
	if err != nil {
		return nil, fmt.Errorf("read the data root %s: %w", root, err)
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || d.isConfigDir(path.Join(root, e.Name())) {
			continue
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	d.children[root] = out
	return out, nil
}

// rootChild is the one directory under the root with a name, ignoring case, for
// the shape whose children are the only thing that names them.
func (d *discovery) rootChild(root, name string) string {
	children, err := d.rootChildren(root)
	if err != nil {
		return ""
	}
	for _, child := range children {
		if strings.EqualFold(child, name) {
			return child
		}
	}
	return ""
}

// isConfigDir says a host directory is an app's config claim, which is never data.
func (d *discovery) isConfigDir(host string) bool {
	for _, in := range d.instances {
		if in.configDir != "" && path.Clean(in.configDir) == path.Clean(host) {
			return true
		}
	}
	return false
}

// rootMounted says an app mounts the data root itself, which is how a plain
// Docker install mounts it: the root's children are then the only directories
// that name what the source kept there.
func (d *discovery) rootMounted(root string) bool {
	for _, in := range d.instances {
		for _, m := range in.container.Mounts {
			if in.isConfigMount(m) {
				continue
			}
			vol, ok := in.wl.Volumes[m.Volume]
			if ok && vol.HostPath != "" && path.Clean(vol.HostPath) == path.Clean(root) {
				return true
			}
		}
	}
	return false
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

// clientSavePath is where one download client kept its downloads, as the app saw it.
func (d *discovery) clientSavePath(in *instance) (string, bool, error) {
	switch in.app {
	case transmissionApp:
		return d.transmissionSavePath(in)
	case rtorrentApp:
		return d.rtorrentSavePath(in)
	case delugeApp:
		return d.delugeSavePath(in)
	case sabnzbdApp:
		return d.sabnzbdSavePath(in)
	case nzbgetApp:
		return d.nzbgetSavePath(in)
	}
	return d.qbtSavePath(in)
}

// delugeSavePath is the daemon's download location, or the directory it moves a
// completed torrent to: the Arrs import from the one that holds finished
// downloads (PreferencesManager's move_completed_path at 2.2.0).
func (d *discovery) delugeSavePath(in *instance) (string, bool, error) {
	data, ok, err := appConfig{d: d, dir: in.configDir}.file("core.conf")
	if err != nil {
		return "", false, fmt.Errorf("read Deluge's core.conf: %w", err)
	}
	if ok {
		// The file is two concatenated JSON objects: a version header, then the
		// daemon's settings (deluge/config.py:450-490 at 2.2.0).
		dec := json.NewDecoder(bytes.NewReader(data))
		var header json.RawMessage
		var fields map[string]any
		if dec.Decode(&header) == nil && dec.Decode(&fields) == nil {
			if moved, _ := fields["move_completed"].(bool); moved {
				if dir, ok := jsonPath(fields["move_completed_path"]); ok {
					return dir, false, nil
				}
			}
			if dir, ok := jsonPath(fields["download_location"]); ok {
				return dir, false, nil
			}
		}
	}
	if _, ok := in.container.mountAt(downloadsMount); ok {
		return downloadsMount, true, nil
	}
	return "", false, fmt.Errorf("%s names no download directory in its core.conf and mounts nothing at %s: discovery cannot tell where the downloads are", workloadID(in.wl), downloadsMount)
}

// sabnzbdSavePath is complete_dir in sabnzbd.ini [misc] (sabnzbd/cfg.py at
// 5.1.3), and the mount the chart names when the source never wrote one.
func (d *discovery) sabnzbdSavePath(in *instance) (string, bool, error) {
	data, ok, err := appConfig{d: d, dir: in.configDir}.file("sabnzbd.ini")
	if err != nil {
		return "", false, fmt.Errorf("read SABnzbd's sabnzbd.ini: %w", err)
	}
	if ok {
		var f *sabconf.File
		if f, err = sabconf.Parse(data); err == nil {
			if dir, ok := f.Get("misc", "complete_dir"); ok && strings.TrimSpace(dir) != "" {
				return strings.TrimSpace(dir), false, nil
			}
		}
	}
	if _, ok := in.container.mountAt(downloadsMount); ok {
		return downloadsMount, true, nil
	}
	return "", false, fmt.Errorf("%s names no complete_dir in its sabnzbd.ini and mounts nothing at %s: discovery cannot tell where the downloads are", workloadID(in.wl), downloadsMount)
}

// nzbgetSavePath is DestDir in the flat nzbget.conf, with ${MainDir} resolved the
// way the app resolves it (daemon/main/Options.cpp at v26.3): a value still naming
// a variable discovery does not know is no save path at all.
func (d *discovery) nzbgetSavePath(in *instance) (string, bool, error) {
	data, ok, err := appConfig{d: d, dir: in.configDir}.file("nzbget.conf")
	if err != nil {
		return "", false, fmt.Errorf("read NZBGet's nzbget.conf: %w", err)
	}
	if ok {
		var f *nzbconf.File
		if f, err = nzbconf.Parse(data); err == nil {
			if dir, ok := nzbGetPath(f, "DestDir"); ok {
				return dir, false, nil
			}
		}
	}
	if _, ok := in.container.mountAt(downloadsMount); ok {
		return downloadsMount, true, nil
	}
	return "", false, fmt.Errorf("%s names no DestDir in its nzbget.conf and mounts nothing at %s: discovery cannot tell where the downloads are", workloadID(in.wl), downloadsMount)
}

// nzbGetPath is one path option with ${MainDir} resolved, and nothing for a value
// naming a variable this cannot resolve or a relative one.
func nzbGetPath(f *nzbconf.File, key string) (string, bool) {
	value, ok := f.Get(key)
	if !ok {
		return "", false
	}
	if main, ok := f.Get("MainDir"); ok {
		value = strings.ReplaceAll(value, "${MainDir}", strings.TrimSpace(main))
	}
	value = strings.TrimSpace(value)
	if value == "" || strings.Contains(value, "${") || !path.IsAbs(value) {
		return "", false
	}
	return value, true
}

// jsonPath is a JSON string that is a path, trimmed.
func jsonPath(v any) (string, bool) {
	s, ok := v.(string)
	s = strings.TrimSpace(s)
	return s, ok && s != ""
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
	if _, ok := in.container.mountAt(downloadsMount); ok {
		return downloadsMount, true, nil
	}
	return "", false, fmt.Errorf("transmission's settings name no download directory and %s mounts nothing at %s: discovery cannot tell where the downloads are", workloadID(in.wl), downloadsMount)
}

// rtorrentSavePath is directory.default.set in the rc the source kept (or its older
// spelling), and the mount the chart names when the source never wrote one.
func (d *discovery) rtorrentSavePath(in *instance) (string, bool, error) {
	for _, name := range []string{rtorrentRC, ".rtorrent.rc"} {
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
	if _, ok := in.container.mountAt(downloadsMount); ok {
		return downloadsMount, true, nil
	}
	return "", false, fmt.Errorf("rTorrent's rc names no download directory and %s mounts nothing at %s: discovery cannot tell where the downloads are", workloadID(in.wl), downloadsMount)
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
			{"BitTorrent", keySessionDefaultPath},
			// The chart's init container seeds that section, and an install
			{preferencesSection, keySessionDefaultPath},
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
	if _, ok := qbit.container.mountAt(downloadsMount); ok {
		return downloadsMount, true, nil
	}
	return "", false, fmt.Errorf("qBittorrent's config names no save path and %s mounts nothing at %s: discovery cannot tell where the downloads are", workloadID(qbit.wl), downloadsMount)
}

// mediaDirs is the host directories the Arrs keep their root folders in, as far
// as they are under the data root, with the one line a note carries. Without an
// Arr to ask (a source whose Arrs are elsewhere), the only other thing that can
// say is the mounts themselves: one directory beside the downloads, under the
// same root, and nothing else. That is reported, because it is a shape rather than
// a setting. A source that mounts no library at all adopts none, and the plan says
// so.
//
// A root folder outside the root is not part of this library: box adopts the
// data where it is, and a library on another filesystem cannot share an inode
// with the download it came from. It is left where it is, and the mapping says
// so once.
func (d *discovery) mediaDirs(root, downloadsHost string, placed []placed) ([]string, string, error) {
	var out []string
	for _, p := range placed {
		if rel, ok := trimDir(p.host, root); ok && rel != "" {
			out = append(out, p.host)
		}
	}
	if len(out) > 0 {
		return out, "", nil
	}
	if len(placed) > 0 {
		// No root folder is under the anchored root: the root may widen to hold
		// it, or the library may be on an extra mount, so name it after
		// expandData instead.
		return placedHosts(placed), "", nil
	}
	hosts, note, err := d.siblingLibrary(root, downloadsHost)
	if err != nil {
		return nil, "", err
	}
	if len(hosts) > 0 {
		return hosts, note, nil
	}
	if hosts, note := d.rootLibrary(root); hosts != nil {
		return hosts, note, nil
	}
	return nil, fmt.Sprintf("no Arr root folder names the library and no mount holds one under %s, so the plan adopts no library", root), nil
}

// siblingLibrary is the library of a source that mounts no Arr root folder under
// the data root: the one directory beside the downloads, under the same root. The
// directory the contract calls downloads is the downloads and never a second
// library. Two directories left are two answers, and discovery names neither.
func (d *discovery) siblingLibrary(root, downloadsHost string) ([]string, string, error) {
	siblings := make(map[string]string)
	for _, in := range d.instances {
		for _, m := range in.container.Mounts {
			if in.isConfigMount(m) {
				continue
			}
			vol, ok := in.wl.Volumes[m.Volume]
			if !ok || vol.HostPath == "" {
				continue
			}
			if path.Dir(vol.HostPath) != root || vol.HostPath == downloadsHost {
				continue
			}
			siblings[path.Base(vol.HostPath)] = vol.HostPath
		}
	}
	for name := range siblings {
		if strings.EqualFold(name, plan.DownloadsDir) {
			delete(siblings, name)
		}
	}
	if len(siblings) == 1 {
		for _, host := range siblings {
			where := fmt.Sprintf("the one directory under the data root %s", root)
			if downloadsHost != "" {
				where = fmt.Sprintf("the one directory beside the downloads, under %s", root)
			}
			return []string{host}, fmt.Sprintf("no Arr root folder names the library, so it is taken as %s, %s", host, where), nil
		}
	}
	names := make([]string, 0, len(siblings))
	for name := range siblings {
		names = append(names, name)
	}
	sort.Strings(names)
	if len(names) == 0 {
		return nil, "", nil
	}
	where := "beside the downloads"
	if downloadsHost == "" {
		where = "under the data root"
	}
	return nil, "", fmt.Errorf("no Arr is in the source to name its root folders, and the directories %s (%s) are %s, so discovery cannot tell which one is the library",
		where, root, strings.Join(names, ", "))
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
	found, err := sqlitedb.HasTable(ctx, db, "DownloadClients")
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

// copyDatabase copies a SQLite database and the two companion files a WAL-mode
// database needs, through the handle on the app's config directory. The WAL holds
// the copying the database alone would read an older state than the app has.
const nothingToCopy = "nothing to copy"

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
		return errors.New(nothingToCopy)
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
