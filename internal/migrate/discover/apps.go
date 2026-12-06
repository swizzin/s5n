package discover

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"encoding/xml"
	"fmt"
	"net"
	"net/url"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/swizzin/s5n/internal/jackconf"
	"github.com/swizzin/s5n/internal/migrate/carry"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
	"github.com/swizzin/s5n/internal/nzbconf"
	"github.com/swizzin/s5n/internal/nzhconf"
	"github.com/swizzin/s5n/internal/qbtconf"
)

// configPath is where box mounts an app's config claim
// (charts/s5n/templates/workloads.yaml); Seerr is the exception.
const configPath = "/config"

// imageDataRoot is where the images that keep their state in a /data workdir put
// it: Navidrome's ND_DATAFOLDER and Netronome's HOME and XDG roots, until a source
// moves them (both Dockerfiles declare and use /data).
const imageDataRoot = "/data"

// preferencesSection is [Preferences]: QSettings writes a key A/B as section [A]
// and key B\C, and an upgraded conf still carries the old spelling.
const preferencesSection = "Preferences"

// appInfo is what discovery needs of a catalog entry. It mirrors
// charts/s5n/catalog.yaml and workloads.yaml because discovery runs before any
// chart is installed; TestTableMatchesTheChart keeps them in step.
type appInfo struct {
	// instances says the app takes more than one instance (the Arrs do).
	instances bool
	// library says the app keeps root folders in its database.
	library bool
	// config is where a source may mount the config: the chart's path, then the
	// upstream image's.
	config []string
	// home is where an image keeps its own files under a config mount, for one
	// whose home is below the volume it declares.
	home map[string]string
	// port reads the port the app listened on from its own config.
	port portReader
	// scratch is the chart's emptyDir paths, the same on the box whatever the
	// source mounted; a stored path there maps onto itself.
	scratch []string
	// configSuffix is how an app that keeps its config under a person's home is found:
	// the tail of the directory a source mounted, whatever the user's name.
	configSuffix string
	// aliases are the image names the same app answers to after a rename.
	aliases []string
}

// catalogApps is every app box can install, by the catalog's name.
var catalogApps = map[string]appInfo{
	"qbittorrent": {config: []string{configPath}, port: qbittorrentPort},
	// Transmission keeps settings.json and its resume store side by side in /config.
	"transmission": {config: []string{configPath}, port: transmissionPort},
	// rTorrent keeps its rc, sessions and the ruTorrent profile under /config.
	"rtorrent": {config: []string{configPath}, port: rtorrentPort},
	"sonarr":   {instances: true, library: true, config: []string{configPath}, port: arrPort},
	"radarr":   {instances: true, library: true, config: []string{configPath}, port: arrPort},
	// Deluge's image runs both processes with -c /config (apps/deluge/README.md, "Running
	// it"), and a source that kept it in a user's own directory names that directory as
	// the mount's tail (internal/migrate/deluge).
	"deluge": {config: []string{configPath}, configSuffix: "/.config/deluge", port: delugeWebPort},
	// Lidarr is the third Arr (PathExtensions.cs at v3.1.2.4902).
	"lidarr": {instances: true, library: true, config: []string{configPath}, port: arrPort},
	// Bazarr takes instances but is not an Arr: no library, no root folders, and
	// its port is `general.port` in YAML.
	"bazarr": {instances: true, config: []string{configPath}, port: bazarrPort},
	// SABnzbd is not an Arr: no library, port in [misc] sabnzbd.ini.
	"sabnzbd": {config: []string{configPath}, port: sabnzbdPort},
	// NZBGet is not an Arr: no library, port in NZBGET__PORT or the flat nzbget.conf.
	"nzbget":   {config: []string{configPath}, port: nzbgetPort},
	"prowlarr": {config: []string{configPath}, port: arrPort},
	// Jackett keeps its state under XDG_CONFIG_HOME, so its settings file is one level
	// down the chart's /config (RuntimeSettings.DataFolder at v0.25.97).
	"jackett": {config: []string{configPath}, port: jackettPort},
	// NZBHydra2's whole configuration is nzbhydra.yml at the data folder its image
	// starts with (--datafolder /config).
	"nzbhydra2": {config: []string{configPath}, port: nzbhydra2Port},
	// Plex's config is mostly its library (Metadata, Media: artwork and previews
	"plex":     {config: []string{configPath}, port: plexPort, scratch: []string{"/transcode"}},
	"tautulli": {config: []string{configPath}, port: tautulliPort},
	// Jellyfin's /config is the image's JELLYFIN_DATA_DIR; /cache is scratch, mapped
	// onto itself like Plex's /transcode.
	"jellyfin": {config: []string{configPath}, port: jellyfinPort, scratch: []string{"/cache"}},
	// Emby's program data is /config too (-programdata /config, apps/emby/entrypoint.sh:19 at
	// 7af34cc1), with its settings under config/ and its databases under data/.
	"emby": {config: []string{configPath}, port: embyPort},
	// Seerr's images default CONFIG_DIRECTORY to /app/config; the chart mounts its
	// claim there, though its own deployments use /config. It takes instances because a
	// box runs one per media server: a source with seerr and seerr-jellyfin is two.
	"seerr": {instances: true, config: []string{"/app/config", configPath}, port: seerrPort, aliases: []string{"overseerr", "jellyseerr"}},
	"qui":   {config: []string{configPath}, port: tomlConfigPort},
	// autobrr runs `--config /config` with HOME there.
	"autobrr": {config: []string{configPath}, port: tomlConfigPort},
	// Flood's rundir is its whole state (FLOOD_OPTION_RUNDIR); an image run without it keeps
	// it under its home (~/.local/share/flood, config.ts:21-26 at v4.16.4).
	"flood": {config: []string{configPath, "/home/download/.local/share/flood"}, port: floodPort},
	// PBH's -Dpbh.datadir is the config claim; the image defaults under $HOME.
	"pbh": {config: []string{configPath, "/app/data"}, port: peerBanHelperPort, aliases: []string{"peerbanhelper"}},
	// Maintainerr's DATA_DIR is the config claim; the image defaults to /opt/data.
	"maintainerr": {config: []string{configPath, "/opt/data"}, port: maintainerrPort},
	// FileBrowser keeps one SQLite database beside its config.yaml; a source keeps
	// both at /config, the image's default being under its home.
	"filebrowser": {config: []string{configPath, "/home/filebrowser/data"}, port: filebrowserPort},
	// Navidrome's data folder holds its database and navidrome.toml: ND_DATAFOLDER is
	// /config in the chart, and the image's own /data (Dockerfile:205-209 at v0.65.0).
	// Its music is a separate mount, read off the library row.
	navidromeApp: {config: []string{configPath, imageDataRoot}, port: navidromePort},
	// Netronome keeps config.toml and the database it names at the chart's /config, and
	// a source on the image's own root has them under .config/netronome (HOME and both
	// XDG roots are /data; Dockerfile:88-92 at v0.17.0).
	"netronome": {config: []string{configPath, imageDataRoot}, home: map[string]string{imageDataRoot: ".config/netronome"}, port: netronomePort},
	// The official image declares /var/syncthing as its volume and keeps its home
	// one level down it: STHOMEDIR=/var/syncthing/config (Dockerfile:42,55 at
	// v1.27.12 and at v2.1.7), so its config is read from the home under the mount.
	// linuxserver's image is /config, as the chart is.
	"syncthing": {
		config: []string{configPath, officialSyncthingHome + "/config", officialSyncthingHome},
		home:   map[string]string{officialSyncthingHome: "config"},
		port:   syncthingPort,
	},
	// Calibre-Web keeps its settings and users in app.db at the config root; the
	// library is the directory its settings name, which the rewriter maps.
	"calibre-web": {config: []string{configPath}, port: calibreWebPort},
	// jfa-go keeps config.ini and the badger store its invites, users and profiles
	// live in at the root of its data directory, which the chart mounts at /config.
	"jfa-go": {config: []string{configPath}, port: jfaGoPort},
}

// appAliases maps a renamed image repository onto the catalog's app. imageApp reads
func imageApp(image string) (string, bool) {
	ref := image
	if i := strings.IndexByte(ref, '@'); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndexByte(ref, '/'); i >= 0 {
		ref = ref[i+1:]
	}
	if i := strings.LastIndexByte(ref, ':'); i >= 0 {
		ref = ref[:i]
	}
	name := strings.ToLower(ref)
	if _, ok := catalogApps[name]; ok {
		return name, true
	}
	for app, info := range catalogApps {
		for _, alias := range info.aliases {
			if alias == name {
				return app, true
			}
		}
	}
	return name, false
}

// Carry is what a snapshot takes out of one app's config directory.
type Carry struct {
	// Full says the app's whole data travels, less Skip.
	Full bool
	// Sub is the directory the app's own data is in, when that is not the whole
	// config directory.
	Sub string
	// Files is the state carried when Full is false, relative to Sub.
	Files []CarryFile
	// Skip is what is not carried, relative to Sub: the caches of a full carry,
	// or the artwork of a minimal one.
	Skip []string
	// Required are files relative to Sub a snapshot must hold, for a carry that
	// is a tree less Skip.
	Required []string
	// Rebuild finishes "carried its state instead, so ..." when a full carry did
	// not fit.
	Rebuild string
	// Note is the one line the report and the confirm say.
	Note string
	// Summary is the app's row on the confirm, in a few words.
	Summary string
}

// CarryFile is one file of a Carry, relative to Sub.
type CarryFile struct {
	Path string
	// Required says a snapshot without this file is refused.
	Required bool
}

// SnapshotCarry is what a snapshot carries for an app when that is a choice; ok is
// false for every app whose config is its state.
func SnapshotCarry(instance string, full bool) (Carry, bool) {
	app, found := instanceApp(instance)
	if !found {
		return Carry{}, false
	}
	scope, ok := carry.For(app, full)
	if !ok {
		return Carry{}, false
	}
	c := Carry{Full: scope.Full, Sub: scope.Sub, Skip: scope.Skip, Required: scope.Required, Rebuild: scope.Rebuild, Note: scope.Note, Summary: scope.Summary}
	c.Files = make([]CarryFile, len(scope.Files))
	for i, f := range scope.Files {
		c.Files[i] = CarryFile{Path: f.Path, Required: f.Required}
	}
	return c, true
}

// SnapshotSize is a full carry's bytes for the app whose config is more than its
// state; ok is false for every app whose config is its state.
func SnapshotSize(instance, dir string) (int64, bool, error) {
	app, found := instanceApp(instance)
	if !found {
		return 0, false, nil
	}
	if _, ok := carry.For(app, true); !ok {
		return 0, false, nil
	}
	size, err := carry.Size(app, dir)
	return size, true, err
}

// SnapshotHome is where an instance keeps its own data under its config
// directory, with the source's layout found.
func SnapshotHome(instance, dir string) (string, error) {
	app, found := instanceApp(instance)
	if !found {
		return "", fmt.Errorf("%s is not an app box migrates", instance)
	}
	return carry.Home(app, dir)
}

// instanceApp is an instance's catalog app: sonarr-4k is sonarr's.
func instanceApp(instance string) (string, bool) {
	if _, found := catalogApps[instance]; found {
		return instance, true
	}
	for app, cand := range catalogApps {
		if !cand.instances {
			continue
		}
		if rest, ok := strings.CutPrefix(instance, app+"-"); ok && rest != "" {
			return app, true
		}
	}
	return "", false
}

// instanceName is box's name for a workload: sonarr4k and sonarr-4k are both
func instanceName(app string, info appInfo, workload string) (string, bool) {
	name := strings.ToLower(workload)
	for _, known := range append([]string{app}, info.aliases...) {
		if name == known {
			return app, true
		}
		if !info.instances {
			continue
		}
		rest, ok := strings.CutPrefix(name, known)
		if !ok {
			continue
		}
		rest = strings.TrimPrefix(rest, "-")
		if rest == "" {
			return app, true
		}
		return app + "-" + rest, true
	}
	return "", false
}

// configMount is where an app's config is in its container and on the host.
type configMount struct {
	// dir is the container directory the app's own files are in: the mount, or the
	// home under it for an image that declares a volume above its home.
	dir string
	// host is the host directory behind dir.
	host string
	// mount is the volumeMount dir came from, and volume the volume behind it.
	mount  Mount
	volume Volume
}

// findConfigMount is the config's container directory and its volume.
func (in *instance) findConfigMount() (configMount, bool) {
	for _, dir := range in.info.config {
		m, ok := in.container.mountAt(dir)
		if !ok {
			if in.info.configSuffix == "" {
				continue
			}
			m, ok = in.container.mountEndingWith(in.info.configSuffix)
			if !ok {
				continue
			}
			dir = m.Path
		}
		vol := in.wl.Volumes[m.Volume]
		cm := configMount{dir: path.Clean(dir), host: vol.HostPath, mount: m, volume: vol}
		if sub := in.info.home[path.Clean(dir)]; sub != "" {
			cm.dir = path.Join(cm.dir, sub)
			cm.host = filepath.Join(cm.host, sub)
		}
		return cm, true
	}
	return configMount{}, false
}

// configAt reports whether an app's own config file is in dir: an image whose home
// is under its volume may have been run with the volume itself as its home.
func (d *discovery) configAt(app, dir string) bool {
	reader, err := d.opt.Config.Open(dir)
	if err != nil {
		return false
	}
	defer reader.Close()
	// config.xml is every app's with a home below its volume except Netronome's.
	name := "config.xml"
	if app == "netronome" {
		name = "config.toml"
	}
	_, err = reader.ReadFile(name)
	return err == nil
}

// readApp settles one app's config directory and the port it listened on.
func (d *discovery) readApp(ctx context.Context, in *instance) error {
	cm, ok := in.findConfigMount()
	if !ok {
		return fmt.Errorf("workload %s mounts no config directory: %s keeps its config at %s",
			workloadID(in.wl), in.app, strings.Join(in.info.config, " or "))
	}
	if cm.volume.HostPath == "" {
		return fmt.Errorf("workload %s mounts its config at %s from %s, which is not a host directory: discovery reads the config off the host, so the volume has to be a hostPath or a claim bound to one",
			workloadID(in.wl), cm.dir, cm.volume)
	}
	if sub := in.info.home[path.Clean(cm.mount.Path)]; sub != "" && !d.configAt(in.app, cm.host) {
		// The app's config is not in the home under the volume: an image run with
		// the volume itself as its home wrote it at the mount's root.
		cm.dir, cm.host = path.Clean(cm.mount.Path), cm.volume.HostPath
	}
	in.configMount, in.configDir, in.configVolume = cm.dir, cm.host, cm.mount.Volume
	if in.app == "syncthing" {
		// Its folders live in its home, and ~ is relative to it, so both sides of
		// the home are what a folder path is settled against.
		in.home = syncthingHome(in)
		if in.home != "" {
			in.homeHost, _ = in.wl.hostDirOf(in.container, in.home)
		}
	}
	if in.app == "seerr" {
		if err := d.readSeerrServer(in); err != nil {
			return fmt.Errorf("workload %s: %w", workloadID(in.wl), err)
		}
	}
	if in.app == navidromeApp {
		folder, ok, err := d.navidromeMusicFolder(ctx, in)
		if err != nil {
			return fmt.Errorf("workload %s: %w", workloadID(in.wl), err)
		}
		if ok {
			in.musicFolder = folder
		} else if fromEnv := strings.TrimSpace(in.container.Env["ND_MUSICFOLDER"]); fromEnv != "" {
			in.musicFolder = fromEnv
		} else {
			d.note("%s did not record a music folder, so the plan maps the directory its music is mounted from", in.name)
		}
	}

	port, ok, err := listenPort(in.app, appConfig{d: d, dir: in.configDir}, in.container.Env)
	if err != nil {
		return fmt.Errorf("workload %s: %w", workloadID(in.wl), err)
	}
	if !ok {
		// The pod's declaration can be stale (5006 declared while the app served
		// 9898), so a Service selecting only this app is evidence of its port.
		pod := dedupe(in.container.Ports)
		fromServices, services := d.selectingTargets(in)
		ports := dedupe(append(append([]int(nil), pod...), fromServices...))
		if len(ports) == 0 {
			return fmt.Errorf("workload %s: neither %s, the container, nor a Service that selects only it says which port it listens on, and a localhost address another app stored can only be resolved by its port",
				workloadID(in.wl), in.app)
		}
		in.ports = ports
		switch {
		case len(services) == 0:
			d.note("%s keeps no port in its config, so its ports are the pod's own (%s)", in.name, joinInts(pod))
		case len(pod) == 0:
			d.note("%s keeps no port in its config, so its ports are the target ports of the Services that select only it (%s)",
				in.name, strings.Join(services, ", "))
		default:
			d.note("%s keeps no port in its config, so its ports are the pod's own (%s) and the target ports of the Services that select only it (%s)",
				in.name, joinInts(pod), strings.Join(services, ", "))
		}
		return nil
	}
	in.ports = []int{port}
	return nil
}

// selectingTargets is the container ports of Services that select only this app,
// with each Service's description. A Service selecting two apps is a guess about
// which serves the port, so it does not count.
func (d *discovery) selectingTargets(in *instance) (ports []int, from []string) {
	for _, svc := range d.svcs {
		if svc.Namespace != in.wl.Namespace || !d.selectsOnly(svc, in) {
			continue
		}
		for _, sp := range svc.Ports {
			target, ok := sp.target(in.wl)
			if !ok || target < 1 {
				continue
			}
			ports = append(ports, target)
			from = append(from, fmt.Sprintf("%s.%s %s", svc.Name, svc.Namespace, sp))
		}
	}
	sort.Strings(from)
	return ports, from
}

// selectsOnly reports whether a Service's selector matches this app's pod and no
// other instance's.
func (d *discovery) selectsOnly(svc Service, in *instance) bool {
	if !selects(svc.Selector, in.wl.Labels) {
		return false
	}
	for _, other := range d.instances {
		if other != in && selects(svc.Selector, other.wl.Labels) {
			return false
		}
	}
	return true
}

// portReader reads the port from the app's own config; ok is false when it says
// nothing, and the caller takes the pod's ports.
type portReader func(app string, conf appConfig, env map[string]string) (int, bool, error)

// listenPort reads the port an app listened on from its own config. An app whose
func listenPort(app string, conf appConfig, env map[string]string) (int, bool, error) {
	info, ok := catalogApps[app]
	if !ok || info.port == nil {
		return 0, false, nil
	}
	return info.port(app, conf, env)
}

// arrPort is <PREFIX>__SERVER__PORT first -- the environment wins over
func arrPort(app string, conf appConfig, env map[string]string) (int, bool, error) {
	if p, ok := envPort(env, strings.ToUpper(app)+"__SERVER__PORT"); ok {
		return p, true, nil
	}
	data, ok, err := conf.file("config.xml")
	if err != nil || !ok {
		return 0, false, err
	}
	return xmlPort(data, "Port")
}

// bazarrPort is BAZARR__PORT, then general.port in config.yaml (config.py:519 at
func bazarrPort(_ string, conf appConfig, env map[string]string) (int, bool, error) {
	if p, ok := envPort(env, "BAZARR__PORT"); ok {
		return p, true, nil
	}
	data, ok, err := conf.file("config/config.yaml")
	if err != nil || !ok {
		return 0, false, err
	}
	return yamlBlockPort(data, "general", "port")
}

// sabnzbdPort is SABNZBD__PORT, then the first `port` (section [misc]) in
func sabnzbdPort(_ string, conf appConfig, env map[string]string) (int, bool, error) {
	if p, ok := envPort(env, "SABNZBD__PORT"); ok {
		return p, true, nil
	}
	data, ok, err := conf.file("sabnzbd.ini")
	if err != nil || !ok {
		return 0, false, err
	}
	return iniPort(data, "port")
}

// jackettPort is Port in Jackett/ServerConfig.json, under the data folder the image
// names with XDG_CONFIG_HOME=/config; a file without the key reads as the app's own
// default, 9117 (ServerConfig's constructor at v0.25.97).
func jackettPort(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	data, ok, err := conf.file("Jackett/ServerConfig.json")
	if err != nil || !ok {
		return 0, false, err
	}
	if p, ok := jackconf.Port(data); ok {
		return p, true, nil
	}
	return 9117, true, nil
}

// nzbhydra2Port is main.port in nzbhydra.yml, the data folder the image starts
// with (--datafolder /config, apps/nzbhydra2/entrypoint.sh:22-23 at 9.4.0); a file
// without the key reads as the app's own default, 5076 (baseConfig.yml:325).
func nzbhydra2Port(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	data, ok, err := conf.file("nzbhydra.yml")
	if err != nil || !ok {
		return 0, false, err
	}
	if p, ok := nzhconf.Port(data); ok {
		return p, true, nil
	}
	return 5076, true, nil
}

// nzbgetPort is NZBGET__PORT, which the image's entrypoint passes to --server as
// -o ControlPort, then ControlPort in the flat nzbget.conf
// (apps/nzbget/entrypoint.sh:28-33 at 26.3.0).
func nzbgetPort(_ string, conf appConfig, env map[string]string) (int, bool, error) {
	if p, ok := envPort(env, "NZBGET__PORT"); ok {
		return p, true, nil
	}
	data, ok, err := conf.file("nzbget.conf")
	if err != nil || !ok {
		return 0, false, err
	}
	f, err := nzbconf.Parse(data)
	if err != nil {
		return 0, false, err
	}
	v, ok := f.Get("ControlPort")
	if !ok {
		return 0, false, nil
	}
	p, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil {
		return 0, false, fmt.Errorf("ControlPort: %w", err)
	}
	return p, true, nil
}

// filebrowserPort is http.port in config.yaml, default 80: it has no port
// environment variable, so the file is the only place a source's port can be.
func filebrowserPort(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	data, ok, err := conf.file("config.yaml")
	if err != nil || !ok {
		return 0, false, err
	}
	port, ok, err := yamlBlockPort(data, "http", "port")
	if err != nil {
		return 0, false, err
	}
	if !ok {
		return 80, true, nil
	}
	return port, true, nil
}

// syncthingPort is STGUIADDRESS, which overrides the file and may carry a scheme,
// then gui/address in config.xml (lib/config/guiconfiguration.go:49-66 at v2.1.7:
// an override with a slash is parsed and its host taken).
func syncthingPort(_ string, conf appConfig, env map[string]string) (int, bool, error) {
	if addr, ok := env["STGUIADDRESS"]; ok {
		// The override wins even when it names no TCP port: the file's address is
		// not the one the app listens on then.
		p, ok := addressPort(addr)
		return p, ok, nil
	}
	data, ok, err := conf.file("config.xml")
	if err != nil || !ok {
		return 0, false, err
	}
	addr, ok, err := guiAddress(data)
	if err != nil || !ok {
		return 0, false, err
	}
	p, ok := addressPort(addr)
	return p, ok, nil
}

// calibreWebPort is settings.config_port in app.db, which is where the app keeps the
// port it listens on (cps/config_sql.py:77 at 0.6.27); CALIBRE_PORT is only its image's
// default. The database is copied out first, as an Arr's is: reading a live SQLite file
// can write beside it.
func calibreWebPort(name string, conf appConfig, env map[string]string) (int, bool, error) {
	tmp, err := os.MkdirTemp(conf.d.opt.TempDir, "discover-") //nolint:forbidigo // a 0700 directory under a random name: mkdir is atomic, nothing can be planted
	if err != nil {
		return 0, false, fmt.Errorf("copy %s's app.db: %w", name, err)
	}
	defer os.RemoveAll(tmp) //nolint:forbidigo // the 0700 directory this run made under a random name
	path := filepath.Join(tmp, "app.db")
	if err := copyDatabase(conf, "app.db", path); err != nil {
		// No database to read: the image's own default, or the one its environment names.
		if p, ok := envPort(env, "CALIBRE_PORT"); ok {
			return p, true, nil
		}
		return 8083, true, nil
	}
	db, err := sqlitedb.OpenReadOnly(context.Background(), path)
	if err != nil {
		return 0, false, fmt.Errorf("%s's app.db: %w", name, err)
	}
	defer db.Close()
	var port sql.NullInt64
	if err := db.QueryRowContext(context.Background(), "SELECT config_port FROM settings LIMIT 1").Scan(&port); err != nil {
		return 0, false, fmt.Errorf("%s's app.db: %w", name, err)
	}
	if !port.Valid || port.Int64 < 1 || port.Int64 > 65535 {
		return 8083, true, nil
	}
	return int(port.Int64), true, nil
}

// guiAddress is the text of the first <address> after the GUI's element: the
// devices above it keep their own addresses.
func guiAddress(data []byte) (string, bool, error) {
	s := string(data)
	gui := strings.Index(s, "<gui")
	if gui < 0 {
		return "", false, nil
	}
	rest := s[gui:]
	i := strings.Index(rest, "<address>")
	if i < 0 {
		return "", false, nil
	}
	rest = rest[i+len("<address>"):]
	j := strings.Index(rest, "</address>")
	if j < 0 {
		return "", false, fmt.Errorf("<address> is not closed")
	}
	return strings.TrimSpace(rest[:j]), true, nil
}

// addressPort is the port in a GUI address: host:port, or a URL's host, since
// STGUIADDRESS may be https://host:port. A unix socket has none.
func addressPort(addr string) (int, bool) {
	addr = strings.TrimSpace(addr)
	if strings.Contains(addr, "/") {
		u, err := url.Parse(addr)
		if err != nil || strings.HasPrefix(u.Scheme, "unix") {
			return 0, false
		}
		addr = u.Host
	}
	_, port, err := net.SplitHostPort(addr)
	if err != nil {
		return 0, false
	}
	p, err := strconv.Atoi(port)
	if err != nil || p < 1 || p > 65535 {
		return 0, false
	}
	return p, true
}

// qbittorrentPort is WebUI/Port; an upgraded conf may still carry the pre-4.x
func qbittorrentPort(_ string, conf appConfig, env map[string]string) (int, bool, error) {
	if p, ok := envPort(env, "QBT_WEBUI_PORT"); ok {
		return p, true, nil
	}
	data, ok, err := conf.file("qBittorrent/qBittorrent.conf")
	if err != nil || !ok {
		return 0, false, err
	}
	doc := qbtconf.Parse(data)
	for _, key := range []struct{ section, key string }{
		{"WebUI", "Port"},
		{preferencesSection, `WebUI\Port`},
	} {
		if v, ok := doc.Get(key.section, key.key); ok {
			if p, err := strconv.Atoi(strings.TrimSpace(v)); err == nil {
				return p, true, nil
			}
		}
	}
	return 0, false, nil
}

// delugeWebPort is `port` in web.conf: the port the web UI listens on, which is the one
// a browser and an Arr's Deluge client dial (deluge/ui/web/server.py:50 at 2.2.0).
func delugeWebPort(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	data, ok, err := conf.file("web.conf")
	if err != nil || !ok {
		return 0, false, err
	}
	// The file is two concatenated JSON objects: the version header, then the settings.
	dec := json.NewDecoder(bytes.NewReader(data))
	var header json.RawMessage
	if err := dec.Decode(&header); err != nil {
		return 0, false, fmt.Errorf("parse web.conf: %w", err)
	}
	var fields map[string]json.RawMessage
	if err := dec.Decode(&fields); err != nil {
		return 0, false, fmt.Errorf("parse web.conf: %w", err)
	}
	var port int
	if err := json.Unmarshal(fields["port"], &port); err == nil && port > 0 && port <= 65535 {
		return port, true, nil
	}
	return 0, false, nil
}

// transmissionPort is rpc-port (or the snake_case spelling 4.1.4 also reads): the one
// port its RPC server and web client share.
func transmissionPort(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	data, ok, err := conf.file("settings.json")
	if err != nil || !ok {
		return 0, false, err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return 0, false, fmt.Errorf("parse settings.json: %w", err)
	}
	for _, key := range []string{"rpc-port", "rpc_port"} {
		raw, ok := fields[key]
		if !ok {
			continue
		}
		var port int
		if err := json.Unmarshal(raw, &port); err == nil && port > 0 && port <= 65535 {
			return port, true, nil
		}
	}
	return 0, false, nil
}

// rtorrentPort is the peer port the source's rc announces. The canonical 0.16 name is
// network.listen.port.range (src/command_network.cc:319-324 at v0.16.29); the older
// spellings are what a pre-0.16 or swizzin rc holds, and a rewrite translates them.
func rtorrentPort(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	for _, name := range []string{"rtorrent.rc", ".rtorrent.rc"} {
		data, ok, err := conf.file(name)
		if err != nil {
			return 0, false, err
		}
		if !ok {
			continue
		}
		if port := rtorrentRCPort(data); port > 0 {
			return port, true, nil
		}
		return 0, false, nil
	}
	return 0, false, nil
}

// rtorrentRCPort reads the first number of the range the rc sets.
func rtorrentRCPort(data []byte) int {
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
		case "network.listen.port.range.set", "network.port_range.set", "port_range.set":
			first, _, _ := strings.Cut(strings.TrimSpace(value), "-")
			if p, err := strconv.Atoi(strings.TrimSpace(first)); err == nil && p > 0 && p <= 65535 {
				return p
			}
		}
	}
	return 0
}

// tautulliPort is matched without case: Tautulli and PlexPy wrote it differently.
func tautulliPort(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	data, ok, err := conf.file("config.ini")
	if err != nil || !ok {
		return 0, false, err
	}
	return iniPort(data, "http_port")
}

// tomlConfigPort is qui's and autobrr's top-level port in config.toml.
func tomlConfigPort(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	data, ok, err := conf.file("config.toml")
	if err != nil || !ok {
		return 0, false, err
	}
	return tomlPort(data, "port")
}

// netronomePort is NETRONOME__PORT, then `port` in the [server] table of
// config.toml (internal/config/config.go:73-77, :419-427 at v0.17.0: the
// environment wins over the file).
func netronomePort(_ string, conf appConfig, env map[string]string) (int, bool, error) {
	if p, ok := envPort(env, "NETRONOME__PORT"); ok {
		return p, true, nil
	}
	data, ok, err := conf.file("config.toml")
	if err != nil || !ok {
		return 0, false, err
	}
	return tomlBlockPort(data, "server", "port")
}

// floodPort is FLOOD_OPTION_PORT -- the chart's own spelling -- then the FLOOD_PORT an
// env file beside the rundir sets (swizzin's install writes one), then Flood's default 3000
// (config.ts:34 at v4.16.4).
func floodPort(_ string, conf appConfig, env map[string]string) (int, bool, error) {
	if p, ok := envPort(env, "FLOOD_OPTION_PORT"); ok {
		return p, true, nil
	}
	if p, ok := envPort(env, "FLOOD_PORT"); ok {
		return p, true, nil
	}
	data, ok, err := conf.file("env")
	if err != nil {
		return 0, false, err
	}
	if ok {
		if p, found := envFilePort(data, "FLOOD_PORT"); found {
			return p, true, nil
		}
	}
	return 3000, true, nil
}

// envFilePort is one NAME=VALUE line of an env file, unquoted as a shell allows.
func envFilePort(data []byte, name string) (int, bool) {
	for _, line := range strings.Split(string(data), "\n") {
		value, ok := strings.CutPrefix(strings.TrimSpace(line), name+"=")
		if !ok {
			continue
		}
		p, err := strconv.Atoi(strings.Trim(strings.TrimSpace(value), `"'`))
		if err != nil || p < 1 || p > 65535 {
			return 0, false
		}
		return p, true
	}
	return 0, false
}

// peerBanHelperPort is `server.http` in config.yml, not `port`: the template names
func peerBanHelperPort(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	data, ok, err := conf.file("config/config.yml")
	if err != nil || !ok {
		return 0, false, err
	}
	return yamlBlockPort(data, "server", "http")
}

// jellyfinPort is NetworkConfiguration.InternalHttpPort in config/network.xml, or
// 8096, its default (MediaBrowser.Common/Net/NetworkConfiguration.cs at v12.4).
func jellyfinPort(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	data, ok, err := conf.file("config/network.xml")
	if err != nil || !ok {
		return 0, false, err
	}
	var network struct {
		InternalHttpPort int `xml:"InternalHttpPort"`
	}
	if err := xml.Unmarshal(data, &network); err != nil {
		return 0, false, nil
	}
	if network.InternalHttpPort > 0 {
		return network.InternalHttpPort, true, nil
	}
	return 8096, true, nil
}

// embyPort is ServerConfiguration.HttpServerPortNumber in config/system.xml: the
// port 4.10.3.0 writes the value it listens on to, and reads again at start.
func embyPort(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	data, ok, err := conf.file("config/system.xml")
	if err != nil || !ok {
		return 0, false, err
	}
	var server struct {
		HttpPort int `xml:"HttpServerPortNumber"`
	}
	if err := xml.Unmarshal(data, &server); err != nil {
		return 0, false, nil
	}
	if server.HttpPort > 0 {
		return server.HttpPort, true, nil
	}
	return 8096, true, nil
}

// The servers a Seerr's settings.main.mediaServerType names (server/constants/server.ts):
// 4, or no key at all in a Seerr older than it, is one nobody set up.
const (
	seerrPlex     = 1
	seerrJellyfin = 2
	seerrEmby     = 3
)

// readSeerrServer reads which media server a Seerr signs in to. The config the
// snapshot carries is that sign-in, so the instance box runs it as must be that
// server's; a missing file is a Seerr nobody set up, and box's default serves it.
func (d *discovery) readSeerrServer(in *instance) error {
	raw, ok, err := appConfig{d: d, dir: in.configDir}.file("settings.json")
	if err != nil {
		return fmt.Errorf("read %s's settings.json: %w", in.name, err)
	}
	if !ok {
		return nil
	}
	var settings struct {
		Main struct {
			MediaServerType int `json:"mediaServerType"`
		} `json:"main"`
	}
	if err := json.Unmarshal(raw, &settings); err != nil {
		return fmt.Errorf("%s's settings.json under %s is not JSON Seerr wrote (%v): it is the config box carries, so stop the app and run discovery again", in.name, in.configDir, err)
	}
	switch settings.Main.MediaServerType {
	case seerrPlex:
		in.mediaServer = "plex"
	case seerrJellyfin:
		in.mediaServer = "jellyfin"
	case seerrEmby:
		d.note("%s was set up against Emby, and box sets a Seerr up against Plex or Jellyfin: it runs against the release's default server, and its setup is left for you to finish on its own page or to reset", in.name)
	}
	return nil
}

// seerrPort is PORT, or its default.
func seerrPort(_ string, _ appConfig, env map[string]string) (int, bool, error) {
	if p, ok := envPort(env, "PORT"); ok {
		return p, true, nil
	}
	return 5055, true, nil
}

// plexPort is 32400; the image has no setting to read.
func plexPort(_ string, _ appConfig, _ map[string]string) (int, bool, error) {
	return 32400, true, nil
}

// maintainerrPort is UI_PORT, or its default.
func maintainerrPort(_ string, _ appConfig, env map[string]string) (int, bool, error) {
	if p, ok := envPort(env, "UI_PORT"); ok {
		return p, true, nil
	}
	return 6246, true, nil
}

// navidromePort is ND_PORT, then Port in navidrome.toml, then 4533: the server's
// own default (conf/configuration.go:991 at v0.65.0: viper.SetDefault("port", 4533)).
func navidromePort(_ string, conf appConfig, env map[string]string) (int, bool, error) {
	if p, ok := envPort(env, "ND_PORT"); ok {
		return p, true, nil
	}
	data, ok, err := conf.file("navidrome.toml")
	if err != nil || !ok {
		return 4533, true, nil
	}
	p, ok, err := tomlPort(data, "port")
	if err != nil || !ok {
		return 4533, true, nil
	}
	return p, true, nil
}

// jfaGoPort is ui.port in config.ini, then the app's own default 8056
// (config/config-base.yaml:194-198 at v0.6.0).
func jfaGoPort(_ string, conf appConfig, _ map[string]string) (int, bool, error) {
	data, ok, err := conf.file("config.ini")
	if err != nil || !ok {
		return 8056, true, nil
	}
	p, ok, err := iniPort(data, "port")
	if err != nil || !ok {
		return 8056, true, nil
	}
	return p, true, nil
}

// envPort reads one integer environment variable.
func envPort(env map[string]string, name string) (int, bool) {
	v, ok := env[name]
	if !ok {
		return 0, false
	}
	p, err := strconv.Atoi(strings.TrimSpace(v))
	if err != nil || p < 1 || p > 65535 {
		return 0, false
	}
	return p, true
}

// xmlPort reads an element's integer text; deliberately not a decoder, since a
// namespace or comment must not change what it means.
func xmlPort(data []byte, element string) (int, bool, error) {
	open, closing := "<"+element+">", "</"+element+">"
	s := string(data)
	i := strings.Index(s, open)
	if i < 0 {
		return 0, false, nil
	}
	rest := s[i+len(open):]
	j := strings.Index(rest, closing)
	if j < 0 {
		return 0, false, fmt.Errorf("%s is not closed", open)
	}
	p, err := strconv.Atoi(strings.TrimSpace(rest[:j]))
	if err != nil {
		return 0, false, fmt.Errorf("%s: %w", open, err)
	}
	return p, true, nil
}

// iniPort reads a key in any section and any case: upgraded installs keep the
func iniPort(data []byte, key string) (int, bool, error) {
	for _, line := range lines(data) {
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), key) {
			continue
		}
		p, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, false, fmt.Errorf("%s: %w", key, err)
		}
		return p, true, nil
	}
	return 0, false, nil
}

// tomlPort reads a top-level integer; a full parser is a dependency box does not
func tomlPort(data []byte, key string) (int, bool, error) {
	for _, line := range lines(data) {
		if strings.HasPrefix(line, "[") {
			// A later table's keys are not top-level.
			return 0, false, nil
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), key) {
			continue
		}
		p, err := strconv.Atoi(strings.Trim(strings.TrimSpace(v), `"'`))
		if err != nil {
			return 0, false, fmt.Errorf("%s: %w", key, err)
		}
		return p, true, nil
	}
	return 0, false, nil
}

// tomlBlockPort reads an integer from one table of a TOML file: a later table's
// key is a different setting, and a commented value is not one.
func tomlBlockPort(data []byte, block, key string) (int, bool, error) {
	inBlock := false
	for _, line := range lines(data) {
		if strings.HasPrefix(line, "[") {
			if inBlock {
				return 0, false, nil
			}
			// A comment after the name is still TOML, and the keys below it belong
			// to the table the name spells.
			end := strings.IndexByte(line, ']')
			if end < 0 {
				return 0, false, nil
			}
			inBlock = strings.TrimSpace(line[1:end]) == block
			continue
		}
		if !inBlock {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), key) {
			continue
		}
		if i := strings.IndexByte(v, '#'); i >= 0 {
			v = v[:i]
		}
		p, err := strconv.Atoi(strings.Trim(strings.TrimSpace(v), `"'`))
		if err != nil {
			return 0, false, fmt.Errorf("%s.%s: %w", block, key, err)
		}
		return p, true, nil
	}
	return 0, false, nil
}

// yamlBlockPort reads an integer from PeerBanHelper's `server:` block; a block
func yamlBlockPort(data []byte, block, key string) (int, bool, error) {
	inBlock := false
	for _, raw := range strings.Split(string(data), "\n") {
		line := strings.TrimRight(raw, " \t\r")
		if strings.TrimSpace(line) == "" || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		if !inBlock {
			if strings.HasPrefix(line, block+":") {
				inBlock = true
			}
			continue
		}
		if !strings.HasPrefix(line, " ") && !strings.HasPrefix(line, "\t") {
			// The block ended without the key.
			return 0, false, nil
		}
		k, v, ok := strings.Cut(strings.TrimSpace(line), ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(k), key) {
			continue
		}
		p, err := strconv.Atoi(strings.TrimSpace(v))
		if err != nil {
			return 0, false, fmt.Errorf("%s.%s: %w", block, key, err)
		}
		return p, true, nil
	}
	return 0, false, nil
}

// lines is a file's non-empty, trimmed lines.
func lines(data []byte) []string {
	raw := strings.Split(strings.ReplaceAll(string(data), "\r\n", "\n"), "\n")
	out := make([]string, 0, len(raw))
	for _, line := range raw {
		if trimmed := strings.TrimSpace(line); trimmed != "" {
			out = append(out, trimmed)
		}
	}
	return out
}

// dedupe is the ports of a pod, once each, in order.
func dedupe(ports []int) []int {
	seen := make(map[int]bool, len(ports))
	out := make([]int, 0, len(ports))
	for _, p := range ports {
		if seen[p] {
			continue
		}
		seen[p] = true
		out = append(out, p)
	}
	sort.Ints(out)
	return out
}

// joinInts renders ports the way a note says them.
func joinInts(ports []int) string {
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = strconv.Itoa(p)
	}
	return strings.Join(parts, ", ")
}

// mountEndingWith is the mount whose directory ends with suffix: an app that keeps its
// config under a person's home, mounted at whatever that home is called.
func (c Container) mountEndingWith(suffix string) (Mount, bool) {
	for _, m := range c.Mounts {
		if strings.HasSuffix(path.Clean(m.Path), suffix) {
			return m, true
		}
	}
	return Mount{}, false
}
