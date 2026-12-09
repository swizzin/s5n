// Command s5n is the one binary the chart ships: the wiring Job and the init
// containers that seed an app's own settings before it starts.
package main

import (
	"context"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/apps"
	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/bazconf"
	"github.com/swizzin/s5n/internal/jackconf"
	"github.com/swizzin/s5n/internal/jellyconf"
	"github.com/swizzin/s5n/internal/jfaconf"
	"github.com/swizzin/s5n/internal/netconf"
	"github.com/swizzin/s5n/internal/nzbconf"
	"github.com/swizzin/s5n/internal/nzhconf"
	"github.com/swizzin/s5n/internal/qbtconf"
	"github.com/swizzin/s5n/internal/rtconf"
	"github.com/swizzin/s5n/internal/sabconf"
	"github.com/swizzin/s5n/internal/stconf"
	"github.com/swizzin/s5n/internal/trconf"
	"github.com/swizzin/s5n/internal/ttlconf"
	"github.com/swizzin/s5n/internal/wiring"
)

// version is stamped at build time.
var version = "dev"

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "wiring":
		err = runWiring(os.Args[2:])
	case "qbt-config":
		err = runQbtConfig(os.Args[2:])
	case "tautulli-config":
		err = runTautulliConfig(os.Args[2:])
	case "bazarr-config":
		err = runBazarrConfig(os.Args[2:])
	case "sabnzbd-config":
		err = runSabnzbdConfig(os.Args[2:])
	case "nzbget-config":
		err = runNzbgetConfig(os.Args[2:])
	case "jellyfin-config":
		err = runJellyfinConfig(os.Args[2:])
	case "jfa-config":
		err = runJfaConfig(os.Args[2:])
	case "syncthing-config":
		err = runSyncthingConfig(os.Args[2:])
	case "netronome-config":
		err = runNetronomeConfig(os.Args[2:])
	case "jackett-config":
		err = runJackettConfig(os.Args[2:])
	case "nzbhydra2-config":
		err = runNzbhydra2Config(os.Args[2:])
	case "transmission-config":
		err = runTransmissionConfig(os.Args[2:])
	case "rtorrent-config":
		err = runRtorrentConfig(os.Args[2:])
	case "deluge-config":
		err = runDelugeConfig(os.Args[2:])
	case "wait-login":
		err = runWaitLogin(os.Args[2:])
	case "rpc-filter":
		err = runRPCFilter(os.Args[2:])
	case "probe":
		err = runProbe(os.Args[2:])
	case "version":
		fmt.Println(version)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintf(os.Stderr, "s5n: %v\n", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintf(os.Stderr, `usage: s5n <command> [flags]

commands:
  wiring           connect qBittorrent, the Arrs, Prowlarr, Plex and Tautulli, and prove /data
  qbt-config       seed the qBittorrent WebUI username and password into qBittorrent.conf
  tautulli-config  seed Tautulli's api_key into config.ini
  bazarr-config    seed Bazarr's api key and URL base into config/config.yaml
  sabnzbd-config   seed SABnzbd's URL base, download paths and API key into sabnzbd.ini
  nzbget-config    seed NZBGet's download paths, login and authorized addresses into nzbget.conf
  jellyfin-config  set the interfaces Jellyfin binds and the proxies it trusts in config/network.xml
  jfa-config       make the Jellyfin account jfa-go signs in as, and seed its config.ini
  syncthing-config write the listen addresses, GUI address and folder default into config.xml
  netronome-config write the listen address, URL base, database path and login whitelist into config.toml
  jackett-config   write the port, URL base, listen bind, update switch and empty dashboard password into ServerConfig.json
  nzbhydra2-config write the port, URL base, own login and update check into nzbhydra.yml
  transmission-config write the RPC prefix, peer port and download paths into settings.json
  rpc-filter       forward rTorrent's XML-RPC requests, allowing only the methods a profile's clients send
  rtorrent-config  seed the person's rc, the tuning preset and ruTorrent's config.local.php
  deluge-config    write the web prefix and login, the daemon's account and the download paths into Deluge's config
  wait-login       wait until the box's login answers its discovery document before an app starts
  probe            dial an address and report whether it opened, or listen on a port, for box's network proofs
  version          print the build version
`)
	os.Exit(2)
}

// runWiring is the Helm post-install/post-upgrade hook.
func runWiring(args []string) error {
	fs := flag.NewFlagSet("wiring", flag.ExitOnError)
	configPath := fs.String("config", "/etc/s5n/wiring/wiring.json", "rendered wiring config")
	noPublish := fs.Bool("no-publish", false, "do not write the result ConfigMap")
	if err := fs.Parse(args); err != nil {
		return err
	}
	cfg, err := wiring.Load(*configPath)
	if err != nil {
		return err
	}
	runner := &wiring.Runner{Config: *cfg, Log: os.Stdout}
	if !*noPublish {
		if cfg.ConfigMap == "" {
			return fmt.Errorf("configMap is empty: the release name is missing from %s", *configPath)
		}
		pub, err := wiring.InCluster()
		if err != nil {
			return err
		}
		runner.Publish = func(ctx context.Context, data map[string]string) error {
			return pub.Upsert(ctx, cfg.ConfigMap, data)
		}
		runner.LoadOwned = func(ctx context.Context) ([]byte, error) {
			v, ok, err := pub.Get(ctx, cfg.ConfigMap, "owned.json")
			if err != nil {
				return nil, err
			}
			if !ok {
				return nil, nil
			}
			return []byte(v), nil
		}
	}
	ctx, cancel := cfg.Context(context.Background())
	defer cancel()
	res, err := runner.Run(ctx)
	fmt.Print(wiring.Summary(res))
	return err
}

// runQbtConfig is the qBittorrent init container: it seals the WebUI credential
// into the config file before the app starts, and seeds a tuning preset and a variant's
// disk queue where the file has none. Re-running it is a no-op.
func runQbtConfig(args []string) error {
	fs := flag.NewFlagSet("qbt-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/qBittorrent/qBittorrent.conf", "path to qBittorrent.conf")
	username := fs.String("username", "admin", "WebUI username")
	passwordFile := fs.String("password-file", "", "file holding the WebUI password")
	port := fs.Int("port", 8080, "WebUI port qBittorrent listens on")
	diskQueueSize := fs.Int64("disk-queue-size", 0, "bytes of disk write queue to seed when the file has none (0: seed nothing)")
	preset := fs.String("preset", "", "tuning preset to seed once where the file has none ("+strings.Join(qbtconf.Presets(), ", ")+"; empty: seed nothing)")
	libtorrent := fs.String("libtorrent", "", "the build's libtorrent line, 1.2 or 2.1, which a preset's disk queue depends on (default: 2.1)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *passwordFile == "" {
		return fmt.Errorf("--password-file is required")
	}
	password, err := wiring.ReadSecret(*passwordFile)
	if err != nil {
		return err
	}

	existing, err := os.ReadFile(*conf)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", *conf, err)
	}
	out, sealed, err := qbtconf.Seal(existing, *username, password, *port, loginBypassFromEnv())
	if err != nil {
		return err
	}
	out, presetSeeded, err := qbtconf.SeedPreset(out, *preset, *libtorrent)
	if err != nil {
		return err
	}
	out, seeded := qbtconf.Seed(out, *diskQueueSize)
	if !sealed && !presetSeeded && !seeded {
		fmt.Printf("qbt-config: %s already holds the configured WebUI credential\n", *conf)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(*conf), 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --config is the app's own file
		return fmt.Errorf("create %s: %w", filepath.Dir(*conf), err)
	}
	if err := atomicfile.Write(*conf, out, 0o600); err != nil {
		return err
	}
	var parts []string
	if sealed {
		parts = append(parts, "the WebUI credential")
	}
	if presetSeeded {
		parts = append(parts, "the "+*preset+" preset")
	}
	if seeded {
		parts = append(parts, fmt.Sprintf("Session\\DiskQueueSize=%d", *diskQueueSize))
	}
	fmt.Printf("qbt-config: seeded %s into %s\n", strings.Join(parts, " and "), *conf)
	return nil
}

// loginBypassEnv is the comma-separated subnet list the chart renders into the
// qBittorrent init container; absent keeps internal/qbtconf's default.
const loginBypassEnv = "S5N_QBT_AUTH_BYPASS"

// loginBypassFromEnv splits the chart's list, dropping the blanks a joined list
// may leave. Validation is qbtconf's, so a bad entry stops the init container
// rather than reaching the file.
func loginBypassFromEnv() []string {
	raw := strings.TrimSpace(os.Getenv(loginBypassEnv))
	if raw == "" {
		return nil
	}
	var list []string
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			list = append(list, part)
		}
	}
	return list
}

// runTautulliConfig seals config.ini before the first start: seeding the API key
// is how the wiring Job authenticates, since it cannot read one back. The URL
// root and login are re-sealed every start (internal/ttlconf).
func runTautulliConfig(args []string) error {
	fs := flag.NewFlagSet("tautulli-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/config.ini", "path to Tautulli's config.ini")
	apiKeyFile := fs.String("api-key-file", "", "file holding the api_key to seed")
	httpRoot := fs.String("http-root", "/tautulli", "the URL prefix the app is served under, e.g. /tautulli")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *apiKeyFile == "" {
		return fmt.Errorf("--api-key-file is required")
	}
	apiKey, err := wiring.ReadSecret(*apiKeyFile)
	if err != nil {
		return err
	}

	existing, err := os.ReadFile(*conf)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", *conf, err)
	}
	out, changed := ttlconf.Seal(existing, apiKey, *httpRoot)
	if !changed {
		fmt.Printf("tautulli-config: %s already holds the sealed settings\n", *conf)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(*conf), 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --config is the app's own file
		return fmt.Errorf("create %s: %w", filepath.Dir(*conf), err)
	}
	if err := atomicfile.Write(*conf, out, 0o600); err != nil {
		return err
	}
	fmt.Printf("tautulli-config: sealed %s (api_key, http_root %s, its own login off)\n", *conf, *httpRoot)
	return nil
}

// runJellyfinConfig writes network.xml before Jellyfin reads its bind list and
// trusted proxies once (internal/jellyconf). The bind list is always empty (every
// interface), so an app outside its pod stays reachable.
func runJellyfinConfig(args []string) error {
	fs := flag.NewFlagSet("jellyfin-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/config/network.xml", "path to Jellyfin's config/network.xml")
	var proxies stringList
	fs.Var(&proxies, "known-proxy", "an address or subnet whose X-Forwarded-For Jellyfin honours (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	existing, err := os.ReadFile(*conf)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", *conf, err)
	}
	out, changed, err := jellyconf.Ensure(existing, proxies)
	if err != nil {
		return fmt.Errorf("%s: %w", *conf, err)
	}
	if !changed {
		fmt.Printf("jellyfin-config: %s already binds every interface and trusts %s\n", *conf, trustList(proxies))
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(*conf), 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --config is the app's own file
		return fmt.Errorf("create %s: %w", filepath.Dir(*conf), err)
	}
	if err := atomicfile.Write(*conf, out, 0o600); err != nil {
		return err
	}
	fmt.Printf("jellyfin-config: %s binds every interface and trusts %s\n", *conf, trustList(proxies))
	return nil
}

// runJfaConfig is the jfa-go init container: it makes the Jellyfin administrator
// jfa-go creates users with, then writes the config.ini that names it. The account
// comes first because the app exits when its Jellyfin sign-in is refused, and the
// account is the wiring Job's, which runs only after this pod is ready
// (internal/jfaconf).
func runJfaConfig(args []string) error {
	fs := flag.NewFlagSet("jfa-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/config.ini", "path to jfa-go's config.ini")
	port := fs.Int("port", 8056, "the port the app listens on")
	urlBase := fs.String("url-base", "/jfa-go", "the URL prefix the app is served under")
	publicURL := fs.String("public-url", "", "the URL a person opens, which invite links are built from")
	jellyfinURL := fs.String("jellyfin-url", "", "Jellyfin's in-cluster address")
	jellyfinPublicURL := fs.String("jellyfin-public-url", "", "Jellyfin's address in a browser")
	user := fs.String("jellyfin-user", "s5n", "the Jellyfin administrator jfa-go signs in as")
	passwordFile := fs.String("jellyfin-password-file", "", "file holding that administrator's password")
	person := fs.String("person-user", "", "Jellyfin's first account, an administrator the box's wizard made")
	personFile := fs.String("person-password-file", "", "file holding that account's password")
	timeout := fs.Duration("timeout", 10*time.Minute, "how long to wait for Jellyfin and its administrator")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *jellyfinURL == "" || *passwordFile == "" || *personFile == "" || *person == "" {
		return fmt.Errorf("--jellyfin-url, --jellyfin-password-file, --person-user and --person-password-file are required")
	}
	password, err := wiring.ReadSecret(*passwordFile)
	if err != nil {
		return err
	}
	personPassword, err := wiring.ReadSecret(*personFile)
	if err != nil {
		return err
	}
	settings := jfaconf.Settings{
		URLBase:          *urlBase,
		Port:             *port,
		PublicURL:        *publicURL,
		JellyfinServer:   *jellyfinURL,
		JellyfinPublic:   *jellyfinPublicURL,
		JellyfinUser:     *user,
		JellyfinPassword: password,
	}
	if err := settings.Validate(); err != nil {
		return err
	}
	jf := apps.NewJellyfin(*jellyfinURL)
	account := jfaconf.Account{User: *user, Password: password, PersonUser: *person, PersonPassword: personPassword}
	deadline := time.Now().Add(*timeout)
	for {
		change, err := jfaconf.EnsureAccount(context.Background(), jf, account)
		if err == nil {
			fmt.Printf("jfa-config: Jellyfin account %q %s\n", *user, change)
			break
		}
		if time.Now().After(deadline) {
			return err
		}
		fmt.Printf("jfa-config: waiting for Jellyfin: %v\n", err)
		time.Sleep(5 * time.Second)
	}
	existing, err := os.ReadFile(*conf)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", *conf, err)
	}
	out, changes := jfaconf.Seal(existing, settings)
	if len(changes) == 0 {
		fmt.Printf("jfa-config: %s already holds the chart's settings\n", *conf)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(*conf), 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --conf is the app's own file
		return fmt.Errorf("create %s: %w", filepath.Dir(*conf), err)
	}
	if err := atomicfile.Write(*conf, out, 0o600); err != nil {
		return err
	}
	fmt.Printf("jfa-config: %s serves at %s on %d and signs in to %s\n", *conf, *urlBase, *port, *jellyfinURL)
	return nil
}

// runSyncthingConfig is the Syncthing init container. Syncthing has no flag or
// environment variable for the addresses it listens on, its announce and NAT switches or
// where its GUI binds: they are config.xml elements, so this writes them before the app
// reads the file (internal/stconf). It also makes the directory a folder the person adds
// starts in: the wiring Job's data step walks Arr instances, and this app has none.
func runSyncthingConfig(args []string) error {
	fs := flag.NewFlagSet("syncthing-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/config.xml", "path to Syncthing's config.xml")
	guiPort := fs.Int("gui-port", 0, "the port the GUI listens on")
	syncPort := fs.Int("sync-port", 0, "the port peers reach this box on, TCP and QUIC together")
	folder := fs.String("folder", "/data/sync", "where a folder the person adds starts, created when missing")
	if err := fs.Parse(args); err != nil {
		return err
	}
	existing, err := os.ReadFile(*conf)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", *conf, err)
	}
	out, changed, err := stconf.Ensure(existing, stconf.Settings{
		GUIPort:  *guiPort,
		SyncPort: *syncPort,
		Folder:   *folder,
	})
	if err != nil {
		return fmt.Errorf("%s: %w", *conf, err)
	}
	if changed {
		if err := os.MkdirAll(filepath.Dir(*conf), 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --conf is the app's own file
			return fmt.Errorf("create %s: %w", filepath.Dir(*conf), err)
		}
		if err := atomicfile.Write(*conf, out, 0o600); err != nil {
			return err
		}
		fmt.Printf("syncthing-config: %s listens on %d for TCP and QUIC, GUI on %d\n", *conf, *syncPort, *guiPort)
	} else {
		fmt.Printf("syncthing-config: %s already holds the settings\n", *conf)
	}
	if err := os.MkdirAll(*folder, 0o775); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --folder is under the data claim that user owns
		return fmt.Errorf("create %s: %w", *folder, err)
	}
	return nil
}

// runTransmissionConfig seals the RPC prefix, the granted peer port and the download
// directory into settings.json before the daemon reads it. Its own login is off because
// the NetworkPolicy admits only the Gateway, whose login is already in front.
func runTransmissionConfig(args []string) error {
	fs := flag.NewFlagSet("transmission-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/settings.json", "path to Transmission's settings.json")
	port := fs.Int("port", 9091, "the port the RPC server and web client listen on")
	rpcURL := fs.String("rpc-url", "/transmission/", "the prefix the RPC server mounts under, e.g. /transmission/")
	peerPort := fs.Int("peer-port", 0, "the port peers reach this box on, from the grant")
	downloadDir := fs.String("download-dir", "/data/downloads", "where finished torrents wait for an Arr to import")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *peerPort <= 0 {
		return fmt.Errorf("--peer-port is required")
	}
	existing, err := os.ReadFile(*conf)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", *conf, err)
	}
	out, changed, err := trconf.Seal(existing, trconf.Settings{
		RPCURL:      *rpcURL,
		RPCPort:     *port,
		PeerPort:    *peerPort,
		DownloadDir: *downloadDir,
	})
	if err != nil {
		return fmt.Errorf("%s: %w", *conf, err)
	}
	if !changed {
		fmt.Printf("transmission-config: %s already holds the sealed settings\n", *conf)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(*conf), 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --conf is the app's own file
		return fmt.Errorf("create %s: %w", filepath.Dir(*conf), err)
	}
	if err := atomicfile.Write(*conf, out, 0o600); err != nil {
		return err
	}
	fmt.Printf("transmission-config: sealed %s (rpc-url %s, peer port %d, downloads under %s)\n", *conf, *rpcURL, *peerPort, *downloadDir)
	return nil
}

// runRtorrentConfig seeds rTorrent's rc files and writes ruTorrent's config.local.php.
// It runs after the tree init container, which is what puts conf/plugins.ini in place.
func runRtorrentConfig(args []string) error {
	fs := flag.NewFlagSet("rtorrent-config", flag.ExitOnError)
	configDir := fs.String("config-dir", "/config", "rTorrent's config directory")
	srv := fs.String("srv", "/srv/rutorrent", "the shared ruTorrent tree the web tier serves")
	login := fs.String("login", "", "the box login, which ruTorrent reads as REMOTE_USER")
	preset := fs.String("preset", "", "tuning preset to seed once into rtorrent.preset.rc ("+strings.Join(rtconf.Presets(), ", ")+"; empty: seed nothing)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *preset != "" {
		if err := rtconf.ValidatePreset(*preset); err != nil {
			return err
		}
	}
	if err := rtorrentDirs(*configDir); err != nil {
		return err
	}
	if err := rtorrentSeed(*configDir, *srv, *preset); err != nil {
		return err
	}
	if err := rtorrentPlugins(*configDir, *srv, *login); err != nil {
		return err
	}
	fmt.Printf("rtorrent-config: %s seeded; ruTorrent's config.local.php written\n", *configDir)
	return nil
}

// rtorrentDirs makes the profile, temp and per-user directories config.local.php names:
// ruTorrent creates only what a request asks for, and the first start has no request.
func rtorrentDirs(configDir string) error {
	for _, dir := range []string{
		filepath.Join(configDir, "sessions"),
		filepath.Join(configDir, "rutorrent", "share"),
		filepath.Join(configDir, "rutorrent", "tmp"),
		filepath.Join(configDir, "rutorrent", "users"),
	} {
		if err := os.MkdirAll(dir, 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --config-dir is the app's own tree
			return fmt.Errorf("create %s: %w", dir, err)
		}
	}
	return nil
}

// rtorrentSeed writes the person's rc (only when it is absent), the preset's rc (only
// when that is absent and a preset was chosen), and the chart-owned config.local.php.
func rtorrentSeed(configDir, srv, preset string) error {
	rc := filepath.Join(configDir, "rtorrent.rc")
	existing, err := os.ReadFile(rc)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", rc, err)
	}
	if out, seeded := rtconf.SeedRC(existing); seeded {
		if err := atomicfile.Write(rc, out, 0o600); err != nil {
			return err
		}
	}
	presetPath := filepath.Join(configDir, "rtorrent.preset.rc")
	if _, err := os.Stat(presetPath); err != nil {
		if !os.IsNotExist(err) {
			return fmt.Errorf("read %s: %w", presetPath, err)
		}
		if preset != "" {
			data, err := rtconf.PresetRC(preset)
			if err != nil {
				return err
			}
			if err := atomicfile.Write(presetPath, data, 0o600); err != nil {
				return err
			}
		}
	}
	php := filepath.Join(srv, "conf", "config.local.php")
	return atomicfile.Write(php, []byte(rtconf.LocalPHP), 0o640)
}

// rtorrentPlugins seeds a user's plugins.ini from the image's defaults. ruTorrent reads
// conf/users/<user>/plugins.ini once REMOTE_USER is set
// (php/utility/fileutil.php:63-77,120-129 at v5.3.28), and conf/users is the image's
// symlink to /config/rutorrent/users.
func rtorrentPlugins(configDir, srv, login string) error {
	if login == "" {
		return nil
	}
	userDir := filepath.Join(configDir, "rutorrent", "users", login)
	if err := os.MkdirAll(userDir, 0o750); err != nil { //nolint:forbidigo // the pod's own config tree
		return fmt.Errorf("create %s: %w", userDir, err)
	}
	dest := filepath.Join(userDir, "plugins.ini")
	if _, err := os.Stat(dest); err == nil {
		return nil
	} else if !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", dest, err)
	}
	defaults, err := os.ReadFile(filepath.Join(srv, "conf", "plugins.ini"))
	if err != nil {
		return fmt.Errorf("read the image's plugins.ini: %w", err)
	}
	return atomicfile.Write(dest, defaults, 0o640)
}

// runNetronomeConfig writes Netronome's whole configuration before the app starts:
// the chart owns the file, and the app reads it once (internal/netconf).
func runNetronomeConfig(args []string) error {
	fs := flag.NewFlagSet("netronome-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/config.toml", "path to Netronome's config.toml")
	port := fs.Int("port", 0, "the port the app listens on")
	baseURL := fs.String("base-url", "", "the URL prefix the app is served under")
	database := fs.String("database", "", "the database file on the config claim")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *port == 0 || *database == "" {
		return fmt.Errorf("--port and --database are required")
	}
	existing, err := os.ReadFile(*conf)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", *conf, err)
	}
	out, changed := netconf.Write(existing, netconf.Config{Port: *port, BaseURL: *baseURL, Database: *database})
	if !changed {
		fmt.Printf("netronome-config: %s already holds the chart's settings\n", *conf)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(*conf), 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --conf is the app's own file
		return fmt.Errorf("create %s: %w", filepath.Dir(*conf), err)
	}
	if err := atomicfile.Write(*conf, out, 0o644); err != nil {
		return err
	}
	fmt.Printf("netronome-config: wrote %s (port %d, base URL %s)\n", *conf, *port, *baseURL)
	return nil
}

// runJackettConfig writes the settings the chart owns into ServerConfig.json before
// the app reads them (internal/jackconf). Every other key in the file is the
// operator's and is left exactly as it is.
func runJackettConfig(args []string) error {
	fs := flag.NewFlagSet("jackett-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/"+jackconf.ServerConfig, "path to Jackett's ServerConfig.json")
	port := fs.Int("port", 0, "the port the app listens on")
	basePath := fs.String("base-path", "", "the URL prefix the app is served under, e.g. /jackett")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *port == 0 {
		return fmt.Errorf("--port is required")
	}
	existing, err := os.ReadFile(*conf)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", *conf, err)
	}
	out, changed, err := jackconf.Ensure(existing, jackconf.Settings{Port: *port, BasePath: *basePath})
	if err != nil {
		return fmt.Errorf("%s: %w", *conf, err)
	}
	if !changed {
		fmt.Printf("jackett-config: %s already holds the chart's settings\n", *conf)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(*conf), 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --conf is the app's own file
		return fmt.Errorf("create %s: %w", filepath.Dir(*conf), err)
	}
	if err := atomicfile.Write(*conf, out, 0o600); err != nil {
		return err
	}
	fmt.Printf("jackett-config: wrote %s (port %d, base path %q, no dashboard password)\n", *conf, *port, *basePath)
	return nil
}

// runNzbhydra2Config writes the settings the chart owns into nzbhydra.yml before
// the app reads them (internal/nzhconf). Every other key in the file is the
// operator's and is left exactly as it is.
func runNzbhydra2Config(args []string) error {
	fs := flag.NewFlagSet("nzbhydra2-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/"+nzhconf.Config, "path to NZBHydra2's nzbhydra.yml")
	port := fs.Int("port", 0, "the port the app listens on")
	basePath := fs.String("base-path", "", "the URL prefix the app is served under, e.g. /nzbhydra2")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *port == 0 {
		return fmt.Errorf("--port is required")
	}
	existing, err := os.ReadFile(*conf)
	if err != nil {
		return fmt.Errorf("read %s: %w (the image writes its base config there on a first start; the chart's defaults step fills it before this one)", *conf, err)
	}
	info, err := os.Stat(*conf)
	if err != nil {
		return fmt.Errorf("stat %s: %w", *conf, err)
	}
	out, changes, err := nzhconf.Ensure(existing, nzhconf.Settings{Port: *port, URLBase: *basePath})
	if err != nil {
		return fmt.Errorf("%s: %w", *conf, err)
	}
	if len(changes) == 0 {
		fmt.Printf("nzbhydra2-config: %s already holds the chart's settings\n", *conf)
		return nil
	}
	if err := atomicfile.Write(*conf, out, info.Mode()); err != nil {
		return err
	}
	fmt.Printf("nzbhydra2-config: wrote %s (port %d, URL base %q, own login off, update check off)\n", *conf, *port, *basePath)
	return nil
}

// trustList renders the proxy list the file now holds: the app reads an empty
// element as "honour no X-Forwarded-For at all", which is worth saying out loud.
func trustList(proxies stringList) string {
	if len(proxies) == 0 {
		return "no proxy (X-Forwarded-For ignored)"
	}
	return strings.Join(proxies, ", ")
}

// stringList is a flag that may be given more than once, in order.
type stringList []string

func (s *stringList) String() string { return strings.Join(*s, ",") }

func (s *stringList) Set(v string) error {
	if strings.TrimSpace(v) == "" {
		return fmt.Errorf("an empty value")
	}
	*s = append(*s, v)
	return nil
}

// runBazarrConfig seals the API key and URL prefix into config.yaml before Bazarr
// reads them; neither can be set through the API. Bazarr rewrites the file from
// memory, which holds these keys, so they survive.
func runBazarrConfig(args []string) error {
	fs := flag.NewFlagSet("bazarr-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/config/config.yaml", "path to Bazarr's config/config.yaml")
	apiKeyFile := fs.String("api-key-file", "", "file holding the API key to seed")
	baseURL := fs.String("base-url", "/bazarr", "the URL prefix the app is served under, e.g. /bazarr")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *apiKeyFile == "" {
		return fmt.Errorf("--api-key-file is required")
	}
	apiKey, err := wiring.ReadSecret(*apiKeyFile)
	if err != nil {
		return err
	}

	existing, err := os.ReadFile(*conf)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", *conf, err)
	}
	out, changed, err := bazconf.Seal(existing, apiKey, *baseURL)
	if err != nil {
		return fmt.Errorf("%s: %w", *conf, err)
	}
	if !changed {
		fmt.Printf("bazarr-config: %s already holds the sealed settings\n", *conf)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(*conf), 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --config is the app's own file
		return fmt.Errorf("create %s: %w", filepath.Dir(*conf), err)
	}
	if err := atomicfile.Write(*conf, out, 0o600); err != nil {
		return err
	}
	fmt.Printf("bazarr-config: sealed %s (auth.apikey, general.base_url %s)\n", *conf, *baseURL)
	return nil
}

// runSabnzbdConfig seals the URL prefix, download paths, API key and XFF switch
// into sabnzbd.ini before the app reads them: the prefix mounts the API, and the
// XFF switch decides whether a Gateway request is answered at all.
func runSabnzbdConfig(args []string) error {
	fs := flag.NewFlagSet("sabnzbd-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/sabnzbd.ini", "path to SABnzbd's sabnzbd.ini")
	apiKeyFile := fs.String("api-key-file", "", "file holding the API key to seed")
	urlBase := fs.String("url-base", "/sabnzbd", "the URL prefix the app is served under, e.g. /sabnzbd")
	completeDir := fs.String("complete-dir", "/data/downloads", "where finished downloads wait for an Arr to import")
	downloadDir := fs.String("download-dir", "/data/downloads/incomplete", "where a download is unpacked while it runs")
	verifyXFF := fs.Bool("verify-xff", false, "take the client address from X-Forwarded-For (off: trust the Gateway in front of this pod)")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *apiKeyFile == "" {
		return fmt.Errorf("--api-key-file is required")
	}
	apiKey, err := wiring.ReadSecret(*apiKeyFile)
	if err != nil {
		return err
	}

	existing, err := os.ReadFile(*conf)
	if err != nil && !os.IsNotExist(err) {
		return fmt.Errorf("read %s: %w", *conf, err)
	}
	out, changed, err := sabconf.Seal(existing, sabconf.Settings{
		URLBase:     *urlBase,
		CompleteDir: *completeDir,
		DownloadDir: *downloadDir,
		APIKey:      apiKey,
		VerifyXFF:   *verifyXFF,
	})
	if err != nil {
		return fmt.Errorf("%s: %w", *conf, err)
	}
	if !changed {
		fmt.Printf("sabnzbd-config: %s already holds the sealed settings\n", *conf)
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(*conf), 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --config is the app's own file
		return fmt.Errorf("create %s: %w", filepath.Dir(*conf), err)
	}
	if err := atomicfile.Write(*conf, out, 0o600); err != nil {
		return err
	}
	fmt.Printf("sabnzbd-config: sealed %s (url_base %s, downloads under %s)\n", *conf, *urlBase, *completeDir)
	return nil
}

// runNzbgetConfig seals the download paths, the control login and the authorized
// addresses into nzbget.conf, and leaves each Arr's category in a directory of its
// own: the image's template puts the downloads under /config, where no import can be
// a hardlink, and its login on.
func runNzbgetConfig(args []string) error {
	fs := flag.NewFlagSet("nzbget-config", flag.ExitOnError)
	conf := fs.String("conf", "/config/nzbget.conf", "path to NZBGet's nzbget.conf")
	authorizedIP := fs.String("authorized-ip", "", "comma-separated addresses or masks NZBGet lets in without a password")
	mainDir := fs.String("main-dir", "/config", "where NZBGet keeps its queue, incoming nzbs, scripts and log")
	destDir := fs.String("dest-dir", "/data/downloads", "where a finished download waits for an Arr to import")
	interDir := fs.String("inter-dir", "/data/downloads/incomplete", "where a download is unpacked while it runs")
	var categories stringList
	fs.Var(&categories, "category", "an Arr's category, left in a directory of that name under --dest-dir (repeatable)")
	if err := fs.Parse(args); err != nil {
		return err
	}

	existing, err := os.ReadFile(*conf)
	if os.IsNotExist(err) {
		return fmt.Errorf("%s: %w (the pod's defaults step writes it from the image's template first)", *conf, err)
	}
	if err != nil {
		return fmt.Errorf("read %s: %w", *conf, err)
	}
	var authorized []string
	for _, part := range strings.Split(*authorizedIP, ",") {
		if part = strings.TrimSpace(part); part != "" {
			authorized = append(authorized, part)
		}
	}
	out, changed, err := nzbconf.Seal(existing, nzbconf.Settings{
		AuthorizedIP: authorized,
		MainDir:      *mainDir,
		DestDir:      *destDir,
		InterDir:     *interDir,
		Categories:   categories,
	})
	if err != nil {
		return fmt.Errorf("%s: %w", *conf, err)
	}
	if !changed {
		fmt.Printf("nzbget-config: %s already holds the sealed settings\n", *conf)
		return nil
	}
	if err := atomicfile.Write(*conf, out, 0o600); err != nil {
		return err
	}
	fmt.Printf("nzbget-config: sealed %s (downloads under %s, %d categories)\n", *conf, *destDir, len(categories))
	return nil
}
