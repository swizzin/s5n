package main

// The Deluge init container: it writes the settings both of the image's processes read
// before either starts, so the web UI comes up connected to its own daemon and behind the
// box's login, and seeds a tuning preset once.

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/swizzin/s5n/internal/atomicfile"
	"github.com/swizzin/s5n/internal/delconf"
	"github.com/swizzin/s5n/internal/qbtconf"
	"github.com/swizzin/s5n/internal/wiring"
)

// delugeBypassEnv is the comma-separated subnet list the chart renders into the Deluge
// init container: the same list qBittorrent's login skip takes.
const delugeBypassEnv = "S5N_DELUGE_AUTH_BYPASS"

// runDelugeConfig seals Deluge's four config files before the daemon and the web UI
// read them, and seeds session-settings.json where the config holds none. Re-running it
// is a no-op.
func runDelugeConfig(args []string) error {
	fs := flag.NewFlagSet("deluge-config", flag.ExitOnError)
	dir := fs.String("config-dir", "/config", "Deluge's config directory, the one -c names")
	base := fs.String("base", "/deluge", "the prefix the web UI is served under, e.g. /deluge")
	port := fs.Int("port", 8112, "the port deluge-web listens on")
	peerPort := fs.Int("peer-port", 0, "the port peers reach this box on, from the grant")
	downloadDir := fs.String("download-dir", "/data/downloads", "where a torrent is left for an Arr to import")
	torrentFilesDir := fs.String("torrentfiles-dir", "/config/torrentfiles", "where a .torrent copy is kept")
	webPasswordFile := fs.String("web-password-file", "", "file holding the JSON API's password")
	daemonPasswordFile := fs.String("daemon-password-file", "", "file holding the daemon's localclient password")
	thinClient := fs.Bool("thin-client", false, "expose the daemon's RPC port and its account to a desktop client")
	thinUser := fs.String("thin-user", "", "the account the thin client signs in as, named after the box login (passed even with the switch off, so a line it left goes)")
	thinPasswordFile := fs.String("thin-password-file", "", "file holding that account's password")
	autobrr := fs.Bool("autobrr", false, "write autobrr's daemon account, which its Deluge downloader signs in as")
	autobrrPasswordFile := fs.String("autobrr-password-file", "", "file holding autobrr's daemon password")
	preset := fs.String("preset", "", "tuning preset to seed once where session-settings.json is empty ("+strings.Join(delconf.Presets(), ", ")+"; empty: seed nothing)")
	libtorrent := fs.String("libtorrent", delconf.Libtorrent21, "the image's libtorrent line, 1.2 or 2.1, which a preset's spelling depends on")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if *peerPort <= 0 {
		return fmt.Errorf("--peer-port is required")
	}
	if *webPasswordFile == "" || *daemonPasswordFile == "" {
		return fmt.Errorf("--web-password-file and --daemon-password-file are required")
	}
	webPassword, err := wiring.ReadSecret(*webPasswordFile)
	if err != nil {
		return err
	}
	daemonPassword, err := wiring.ReadSecret(*daemonPasswordFile)
	if err != nil {
		return err
	}
	// The web UI's login skip is qBittorrent's effective list: the chart's derived subnets
	// when box wrote them, and the private ranges a plain install keeps when it did not.
	bypass, err := qbtconf.LoginBypass(delugeBypassFromEnv())
	if err != nil {
		return err
	}
	s := delconf.Settings{
		Base:            *base,
		HostID:          delconf.HostID,
		DaemonPassword:  daemonPassword,
		WebPassword:     webPassword,
		BypassSubnets:   bypass,
		WebPort:         *port,
		ThinClient:      *thinClient,
		PeerPort:        *peerPort,
		DownloadDir:     *downloadDir,
		TorrentFilesDir: *torrentFilesDir,
	}
	if *thinClient {
		if *thinUser == "" || *thinPasswordFile == "" {
			return fmt.Errorf("--thin-user and --thin-password-file are required with --thin-client")
		}
		s.ThinUser = *thinUser
		if s.ThinPassword, err = wiring.ReadSecret(*thinPasswordFile); err != nil {
			return err
		}
	} else if *thinUser != "" {
		// The account is named after the box login even when the switch is off, so a
		// release that had it and turned it off removes it.
		s.ThinUser = *thinUser
	}
	// autobrr's account is the constant name the wiring dials; only the switch is a flag.
	s.AutobrrUser = delconf.AutobrrUser
	if *autobrr {
		if *autobrrPasswordFile == "" {
			return fmt.Errorf("--autobrr-password-file is required with --autobrr")
		}
		s.Autobrr = true
		if s.AutobrrPassword, err = wiring.ReadSecret(*autobrrPasswordFile); err != nil {
			return err
		}
	}

	writes, err := sealDelugeFiles(*dir, s, *preset, *libtorrent)
	if err != nil {
		return err
	}
	if len(writes) == 0 {
		fmt.Printf("deluge-config: %s already holds the chart's settings\n", *dir)
		return nil
	}
	if err := os.MkdirAll(*dir, 0o750); err != nil { //nolint:forbidigo // cmd/s5n runs in the pod as puid: --config-dir is the app's own tree
		return fmt.Errorf("create %s: %w", *dir, err)
	}
	for _, w := range writes {
		if err := atomicfile.Write(filepath.Join(*dir, w.name), w.data, 0o600); err != nil {
			return err
		}
	}
	fmt.Printf("deluge-config: sealed %s in %s (base %s, peer port %d, downloads under %s)\n",
		strings.Join(names(writes), ", "), *dir, *base, *peerPort, *downloadDir)
	return nil
}

// sealDelugeFiles reads and seals every file in memory before the first write: a file
// this run cannot read is refused instead of replaced. The preset is seeded only into a
// file with no settings at all, because once one exists it is the person's.
func sealDelugeFiles(dir string, s delconf.Settings, preset, libtorrent string) ([]delugeWrite, error) {
	files := []struct {
		name string
		seal func([]byte) ([]byte, bool, error)
	}{
		{"auth", func(raw []byte) ([]byte, bool, error) { return delconf.SealAuth(raw, s) }},
		{"hostlist.conf", func(raw []byte) ([]byte, bool, error) { return delconf.SealHostlist(raw, s) }},
		{"web.conf", func(raw []byte) ([]byte, bool, error) { return delconf.SealWeb(raw, s) }},
		{"core.conf", func(raw []byte) ([]byte, bool, error) { return delconf.SealCore(raw, s) }},
	}
	if preset != "" {
		files = append(files, struct {
			name string
			seal func([]byte) ([]byte, bool, error)
		}{"session-settings.json", func(raw []byte) ([]byte, bool, error) {
			return delconf.SeedPreset(raw, preset, libtorrent)
		}})
	}
	var writes []delugeWrite
	for _, f := range files {
		path := filepath.Join(dir, f.name)
		existing, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			return nil, fmt.Errorf("read %s: %w", path, err)
		}
		out, changed, err := f.seal(existing)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", path, err)
		}
		if changed {
			writes = append(writes, delugeWrite{f.name, out})
		}
	}
	return writes, nil
}

// delugeWrite is one file this run replaces.
type delugeWrite struct {
	name string
	data []byte
}

func names(writes []delugeWrite) []string {
	out := make([]string, len(writes))
	for i, w := range writes {
		out[i] = w.name
	}
	return out
}

// delugeBypassFromEnv splits the chart's list, dropping the blanks a joined list may
// leave. Validation is the app's: a malformed entry is logged and ignored.
func delugeBypassFromEnv() []string {
	raw := strings.TrimSpace(os.Getenv(delugeBypassEnv))
	if raw == "" {
		return nil
	}
	list := []string{}
	for _, part := range strings.Split(raw, ",") {
		if part = strings.TrimSpace(part); part != "" {
			list = append(list, part)
		}
	}
	return list
}
