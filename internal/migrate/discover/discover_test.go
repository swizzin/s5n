package discover

import (
	"context"
	"fmt"
	"reflect"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"github.com/swizzin/s5n/internal/migrate/plan"
)

func sourceInstall(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.app(t, appSpec{
		name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.file(t, "/srv/apps/sonarr/config.xml", `<?xml version="1.0" encoding="utf-8"?>
<Config>
  <BindAddress>*</BindAddress>
  <Port>8989</Port>
  <SslPort>9898</SslPort>
  <EnableSsl>False</EnableSsl>
  <UrlBase></UrlBase>
</Config>
`)
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDB(t, "/library/media/TV"))

	f.app(t, appSpec{
		name: "sonarr4k", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8990,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr4k"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.file(t, "/srv/apps/sonarr4k/config.xml", "<Config><Port>8990</Port></Config>\n")
	f.bytes(t, "/srv/apps/sonarr4k/sonarr.db", arrDB(t, "/library/media/TV-4K"))

	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
			// A watched folder outside the data root: worth migrating only as
			// a fact the operator has to hear about.
			{volume: "watch", path: "/watch", host: "/srv/incoming"},
		},
	})
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", `[BitTorrent]
Session\DefaultSavePath=/downloads
Session\TempPath=/downloads/incomplete

[WebUI]
Port=8080
`)
	f.app(t, appSpec{
		name: "plex", image: "linuxserver/plex:1.41.5", port: 32400,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/plex"},
			{volume: "media", path: "/media", host: "/srv/library/media"},
		},
		emptyDirs: []mount{{volume: "transcode", path: "/transcode"}},
	})
	f.app(t, appSpec{name: "gluetun", image: "ghcr.io/qdm12/gluetun:v3.39.1", port: 8888})
	f.service(t, "sonarr", "media", "sonarr")
	f.service(t, "qbittorrent", "media", "qbittorrent")
	f.service(t, "plex", "media", "plex")
	return f
}

func TestDiscoverTwoArrs(t *testing.T) {
	f := sourceInstall(t)
	p, rep := f.discover(t)

	want := &plan.Plan{
		Version: plan.Version,
		// The one reader that exists names itself, and says when it read.
		Source: &plan.Source{
			Taken: readAt.Format(time.RFC3339),
			Kinds: []string{plan.Kubernetes},
		},
		Data: []plan.Data{{
			Root: "/srv/library",
			// The source calls it Downloads; apply renames it to the
			// contract's downloads, which is why the rules below say
			// /data/downloads already.
			Downloads: "Downloads",
			Media:     "media",
		}},
		Apps: map[string]plan.App{
			"sonarr": {
				Kind: plan.Kubernetes, Image: "lscr.io/linuxserver/sonarr:4.0.14",
				Source: "sonarr", Config: "/srv/apps/sonarr", Namespace: "media", Ports: []int{8989},
				Paths: []plan.PathRule{
					{From: "/config", To: "/config"},
					{From: "/library/Downloads", To: "/data/downloads"},
					{From: "/library/media", To: "/data/media"},
					{From: "/library", To: "/data"},
				},
			},
			"sonarr-4k": {
				Kind: plan.Kubernetes, Image: "lscr.io/linuxserver/sonarr:4.0.14",
				Source: "sonarr4k", Config: "/srv/apps/sonarr4k", Namespace: "media", Ports: []int{8990},
				Paths: []plan.PathRule{
					{From: "/config", To: "/config"},
					{From: "/library/Downloads", To: "/data/downloads"},
					{From: "/library/media", To: "/data/media"},
					{From: "/library", To: "/data"},
				},
			},
			"qbittorrent": {
				Kind: plan.Kubernetes, Image: "ghcr.io/home-operations/qbittorrent:5.3.0",
				Source: "qbittorrent", Config: "/srv/apps/qbittorrent", Namespace: "media", Ports: []int{8080},
				Paths: []plan.PathRule{
					{From: "/config", To: "/config"},
					{From: "/downloads", To: "/data/downloads"},
				},
			},
			"plex": {
				Kind: plan.Kubernetes, Image: "linuxserver/plex:1.41.5",
				Source: "plex", Config: "/srv/apps/plex", Namespace: "media", Ports: []int{32400},
				Paths: []plan.PathRule{
					{From: "/config", To: "/config"},
					{From: "/media", To: "/data/media"},
					// The source's emptyDir is scratch, and the release
					// mounts the same /transcode.
					{From: "/transcode", To: "/transcode"},
				},
			},
		},
		Hosts: []plan.HostRule{
			{Service: "plex.media", App: "plex", Port: 80},
			{Service: "qbittorrent.media", App: "qbittorrent", Port: 80},
			{Service: "sonarr.media", App: "sonarr", Port: 80},
		},
		Outside: []string{"media/gluetun"},
	}
	if !reflect.DeepEqual(p, want) {
		t.Fatalf("plan:\ngot  %#v\nwant %#v", p, want)
	}
	// What apply reads is the file, not the value.
	roundTrip(t, p)

	if len(rep.Skipped) != 1 || rep.Skipped[0].Workload != "media/gluetun" {
		t.Fatalf("skipped: %#v", rep.Skipped)
	}
	if !strings.Contains(rep.Skipped[0].Why, "gluetun") {
		t.Fatalf("the skip does not name the image it did not recognise: %q", rep.Skipped[0].Why)
	}
	if len(rep.Ignored) != 1 {
		t.Fatalf("ignored: %#v", rep.Ignored)
	}
	if got := rep.Ignored[0]; got.App != "qbittorrent" || got.Mount != "/watch" || got.Host != "/srv/incoming" {
		t.Fatalf("ignored mount: %#v", got)
	}
	if !strings.Contains(rep.Ignored[0].Why, "/srv/library") {
		t.Fatalf("the ignored mount does not name the data root: %q", rep.Ignored[0].Why)
	}
	if got := notesWithoutDefaults(t, rep); len(got) != 0 {
		t.Fatalf("notes nothing should need: %#v", got)
	}
	if len(rep.Raw) == 0 {
		t.Fatal("no manifests were recorded for the plan directory")
	}
	if _, ok := rep.Raw["StatefulSet/media/sonarr"]; !ok {
		t.Fatalf("the source's manifests are not keyed as read: %#v", keys(rep.Raw))
	}
}

func TestDiscoverRefusesTwoLibraries(t *testing.T) {
	f := sourceInstall(t)
	// The same Sonarr, with its library in a directory of its own beside the
	// one the other Arr's root folder names.
	f.app(t, appSpec{
		name: "radarr", image: "lscr.io/linuxserver/radarr:5.20.1", port: 7878,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/radarr"},
			{volume: "library", path: "/library", host: "/srv/library/films"},
		},
	})
	f.file(t, "/srv/apps/radarr/config.xml", "<Config><Port>7878</Port></Config>\n")
	f.bytes(t, "/srv/apps/radarr/radarr.db", arrDB(t, "/library/movies"))

	err := f.discoverErr(t)
	msg := err.Error()
	if !strings.Contains(msg, "moved by hand") {
		t.Fatalf("the refusal does not say the data has to move: %v", err)
	}
	for _, want := range []string{"/srv/library", "media", "films"} {
		if !strings.Contains(msg, want) {
			t.Fatalf("the refusal does not name %s: %v", want, err)
		}
	}
}

func TestDiscoverLeavesALibraryOnAnotherFilesystem(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "radarr", image: "lscr.io/linuxserver/radarr:5.20.1", port: 7878,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/radarr"},
			{volume: "library", path: "/library", host: "/srv/media"},
		},
	})
	f.file(t, "/srv/apps/radarr/config.xml", "<Config><Port>7878</Port></Config>\n")
	f.bytes(t, "/srv/apps/radarr/radarr.db", arrDB(t, "/library/movies"))

	f.device = func(p string) (uint64, error) {
		if strings.HasPrefix(p, "/srv/media") {
			return 2, nil
		}
		return 1, nil
	}
	p, rep := f.discover(t)
	if p.PrimaryData().Media != "media" {
		t.Fatalf("the library is %q, want the directory the other Arrs' root folders name", p.PrimaryData().Media)
	}
	if len(p.PrimaryData().Folders) != 0 {
		t.Fatalf("a library on another filesystem was mapped: %#v", p.PrimaryData().Folders)
	}
	if len(p.Data) != 2 || p.Data[1].Root != "/srv/media/movies" || p.Data[1].Mount != "movies" {
		t.Fatalf("data = %#v, want /srv/media/movies as the movies mount", p.Data)
	}
	if got, ok := p.Rewrite("radarr", "/library/movies"); !ok || got != "/data/movies" {
		t.Fatalf("radarr: /library/movies rewrites to %q (%v), want /data/movies", got, ok)
	}
	if !mentions(rep.Notes, "/srv/apps/radarr") && !mentions(rep.Notes, "/library/movies") {
		t.Fatalf("the notes do not name the root folder left alone: %#v", rep.Notes)
	}
}

func TestDiscoverRefusesOneInstanceTwice(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "sonarr-4k", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8991,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr-4k"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	err := f.discoverErr(t)
	for _, want := range []string{"media/sonarr4k", "media/sonarr-4k", "sonarr-4k"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not name %s: %v", want, err)
		}
	}
}

func TestDiscoverOutside(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "plex2", image: "linuxserver/plex:1.41.5", port: 32401,
		mounts: []mount{{volume: "config", path: "/config", host: "/srv/apps/plex2"}},
	})
	p, rep := f.discover(t)
	if !reflect.DeepEqual(p.Outside, []string{"media/gluetun", "media/plex2"}) {
		t.Fatalf("outside: %#v", p.Outside)
	}
	var why string
	for _, s := range rep.Skipped {
		if s.Workload == "media/plex2" {
			why = s.Why
		}
	}
	if !strings.Contains(why, "takes no second instance") {
		t.Fatalf("the skip does not say why: %q", why)
	}
	roundTrip(t, p)
}

func TestDiscoverConfigMountPerApp(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "overseerr", image: "sctx/overseerr:1.33.2", port: 5055,
		mounts: []mount{
			{volume: "config", path: "/app/config", host: "/srv/apps/overseerr"},
			{volume: "media", path: "/media", host: "/srv/library/media"},
		},
	})
	f.file(t, "/srv/apps/overseerr/settings.json", `{"main":{"apiKey":"x"}}`)
	f.app(t, appSpec{
		name: "peerbanhelper", image: "ghcr.io/ghostchu/peerbanhelper:v7.3.0", port: 9898,
		mounts: []mount{
			{volume: "data", path: "/app/data", host: "/srv/apps/pbh"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/pbh/config/config.yml", "server:\n  http: 9898\n")

	p, _ := f.discover(t)
	seerr, ok := p.Apps["seerr"]
	if !ok {
		t.Fatalf("the source's Overseerr is not box's seerr: %#v", keys(p.Apps))
	}
	if seerr.Source != "overseerr" || seerr.Config != "/srv/apps/overseerr" || seerr.Ports[0] != 5055 {
		t.Fatalf("seerr: %#v", seerr)
	}
	if !reflect.DeepEqual(seerr.Paths, []plan.PathRule{
		{From: "/app/config", To: "/config"},
		{From: "/media", To: "/data/media"},
	}) {
		t.Fatalf("seerr paths: %#v", seerr.Paths)
	}
	pbh := p.Apps["pbh"]
	if pbh.Source != "peerbanhelper" || pbh.Config != "/srv/apps/pbh" || pbh.Ports[0] != 9898 {
		t.Fatalf("pbh: %#v", pbh)
	}
	if !reflect.DeepEqual(pbh.Paths, []plan.PathRule{
		{From: "/app/data", To: "/config"},
		{From: "/downloads", To: "/data/downloads"},
	}) {
		t.Fatalf("pbh paths: %#v", pbh.Paths)
	}
	roundTrip(t, p)
}

func TestDiscoverRefusesConfigWithoutHostDirectory(t *testing.T) {
	f := newFixture(t)
	f.object(t, "sonarr", `apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: sonarr
  namespace: media
spec:
  template:
    metadata:
      labels:
        app.kubernetes.io/name: sonarr
    spec:
      containers:
        - name: sonarr
          image: lscr.io/linuxserver/sonarr:4.0.14
          volumeMounts:
            - name: config
              mountPath: /config
      volumes:
        - name: config
          persistentVolumeClaim:
            claimName: sonarr-config
`)
	err := f.discoverErr(t)
	for _, want := range []string{"media/sonarr", "sonarr-config", "host directory"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not name %s: %v", want, err)
		}
	}
}

func TestDiscoverReportsADataClaimItCannotReach(t *testing.T) {
	f := newFixture(t)
	f.object(t, "qbittorrent", `apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: qbittorrent
  namespace: media
spec:
  template:
    metadata:
      labels:
        app.kubernetes.io/name: qbittorrent
    spec:
      containers:
        - name: qbittorrent
          image: ghcr.io/home-operations/qbittorrent:5.3.0
          ports:
            - containerPort: 8080
          volumeMounts:
            - name: config
              mountPath: /config
            - name: downloads
              mountPath: /downloads
            - name: shares
              mountPath: /share
      volumes:
        - name: config
          hostPath: {path: /srv/apps/qbittorrent}
        - name: downloads
          hostPath: {path: /srv/library/Downloads}
        - name: shares
          persistentVolumeClaim:
            claimName: qbittorrent-shares
`)
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n")
	f.app(t, appSpec{
		name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDB(t, "/library/media/TV"))
	// The shares volume is a claim a provisioner filled: it exists, it is
	// mounted, and no host directory holds it.
	f.object(t, "shares", `apiVersion: v1
kind: PersistentVolumeClaim
metadata:
  name: qbittorrent-shares
  namespace: media
spec:
  volumeName: qbittorrent-shares
`)
	f.object(t, "shares-volume", `apiVersion: v1
kind: PersistentVolume
metadata:
  name: qbittorrent-shares
spec:
  capacity:
    storage: 1Ti
  accessModes: [ReadWriteOnce]
  csi:
    driver: example.com/csi
    volumeHandle: shares
`)
	_, rep := f.discover(t)
	var found bool
	for _, ig := range rep.Ignored {
		if ig.App == "qbittorrent" && ig.Mount == "/share" && strings.Contains(ig.Why, "not a host directory") {
			found = true
		}
	}
	if !found {
		t.Fatalf("the claim nothing backs is not reported: %#v", rep.Ignored)
	}
}

func TestDiscoverPorts(t *testing.T) {
	tests := []struct {
		name  string
		app   string
		files map[string]string
		env   map[string]string
		want  int
		ok    bool
	}{
		{name: "an Arr's config.xml", app: "sonarr", files: map[string]string{"config.xml": "<Config><Port>8989</Port></Config>"}, want: 8989, ok: true},
		{name: "an Arr's environment wins over its file", app: "sonarr", files: map[string]string{"config.xml": "<Config><Port>8989</Port></Config>"}, env: map[string]string{"SONARR__SERVER__PORT": "8990"}, want: 8990, ok: true},
		{name: "qBittorrent's WebUI port", app: "qbittorrent", files: map[string]string{"qBittorrent/qBittorrent.conf": "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n"}, want: 8080, ok: true},
		{name: "qBittorrent's port from the environment", app: "qbittorrent", files: map[string]string{"qBittorrent/qBittorrent.conf": "[BitTorrent]\n"}, env: map[string]string{"QBT_WEBUI_PORT": "8090"}, want: 8090, ok: true},
		{name: "Tautulli's config.ini", app: "tautulli", files: map[string]string{"config.ini": "[General]\nhttp_port = 8181\n"}, want: 8181, ok: true},
		{name: "a Tautulli config in the newer spelling", app: "tautulli", files: map[string]string{"config.ini": "[General]\nHTTP_PORT = 8182\n"}, want: 8182, ok: true},
		{name: "qui's config.toml", app: "qui", files: map[string]string{"config.toml": "host = \"0.0.0.0\"\nport = 7476\n"}, want: 7476, ok: true},
		{name: "autobrr's config.toml", app: "autobrr", files: map[string]string{"config.toml": "host = \"0.0.0.0\"\nport = 7474\n"}, want: 7474, ok: true},
		{name: "Flood's port from the environment", app: "flood", env: map[string]string{"FLOOD_OPTION_PORT": "3001"}, want: 3001, ok: true},
		{name: "Flood's port from the env file an install wrote", app: "flood", files: map[string]string{"env": "FLOOD_PORT=3300\n"}, want: 3300, ok: true},
		{name: "Flood's own default port", app: "flood", want: 3000, ok: true},
		{name: "PeerBanHelper's config.yml", app: "pbh", files: map[string]string{"config/config.yml": "server:\n  http: 9898\n  address: 0.0.0.0\n"}, want: 9898, ok: true},
		{name: "Seerr's PORT", app: "seerr", env: map[string]string{"PORT": "5056"}, want: 5056, ok: true},
		{name: "Seerr's default", app: "seerr", want: 5055, ok: true},
		{name: "Plex's fixed port", app: "plex", want: 32400, ok: true},
		{name: "Maintainerr's UI_PORT", app: "maintainerr", env: map[string]string{"UI_PORT": "6247"}, want: 6247, ok: true},
		{name: "SABnzbd's sabnzbd.ini", app: "sabnzbd", files: map[string]string{"sabnzbd.ini": "__version__ = 19\n[misc]\nhost = 0.0.0.0\nport = 8080\n[categories]\n"}, want: 8080, ok: true},
		{name: "SABnzbd's port from the environment", app: "sabnzbd", files: map[string]string{"sabnzbd.ini": "[misc]\nport = 8080\n"}, env: map[string]string{"SABNZBD__PORT": "8090"}, want: 8090, ok: true},
		{name: "NZBGet's flat nzbget.conf", app: "nzbget", files: map[string]string{"nzbget.conf": "MainDir=/downloads\nControlPort=6790\n"}, want: 6790, ok: true},
		{name: "NZBGet's port from the environment", app: "nzbget", files: map[string]string{"nzbget.conf": "ControlPort=6789\n"}, env: map[string]string{"NZBGET__PORT": "6791"}, want: 6791, ok: true},
		{name: "an NZBGet whose config has never been written", app: "nzbget", want: 0, ok: false},
		{name: "Emby's HttpServerPortNumber", app: "emby", files: map[string]string{"config/system.xml": "<ServerConfiguration><HttpServerPortNumber>8097</HttpServerPortNumber></ServerConfiguration>"}, want: 8097, ok: true}, {name: "Emby's default port", app: "emby", files: map[string]string{"config/system.xml": "<ServerConfiguration></ServerConfiguration>"}, want: 8096, ok: true},
		{name: "an Emby whose config has never been written", app: "emby", want: 0, ok: false},
		{name: "FileBrowser Quantum's http.port", app: "filebrowser", files: map[string]string{"config.yaml": "http:\n  port: 8081\n  baseURL: /files\n"}, want: 8081, ok: true},
		{name: "FileBrowser Quantum's image default", app: "filebrowser", files: map[string]string{"config.yaml": "auth:\n  methods:\n    noauth: true\n"}, want: 80, ok: true},
		{name: "Navidrome's ND_PORT", app: "navidrome", env: map[string]string{"ND_PORT": "4534"}, want: 4534, ok: true},
		{name: "Navidrome's navidrome.toml", app: "navidrome", files: map[string]string{"navidrome.toml": "Port = 4535\nMusicFolder = \"/music\"\n"}, want: 4535, ok: true},
		{name: "Navidrome's own default", app: "navidrome", want: 4533, ok: true},
		{name: "Syncthing's gui/address", app: "syncthing", files: map[string]string{"config.xml": syncthingConfig("0.0.0.0:8384", "/library/Sync")}, want: 8384, ok: true},
		{name: "Syncthing's STGUIADDRESS wins over its file", app: "syncthing", files: map[string]string{"config.xml": syncthingConfig("127.0.0.1:8384", "/library/Sync")}, env: map[string]string{"STGUIADDRESS": "0.0.0.0:8484"}, want: 8484, ok: true},
		{name: "Syncthing's STGUIADDRESS as a URL", app: "syncthing", files: map[string]string{"config.xml": syncthingConfig("127.0.0.1:8384", "/library/Sync")}, env: map[string]string{"STGUIADDRESS": "https://0.0.0.0:8485"}, want: 8485, ok: true},
		{name: "Syncthing's STGUIADDRESS as a unix socket overrides the file", app: "syncthing", files: map[string]string{"config.xml": syncthingConfig("127.0.0.1:8384", "/library/Sync")}, env: map[string]string{"STGUIADDRESS": "unix:///run/syncthing.sock"}, want: 0, ok: false},
		{name: "Syncthing's unix socket has no port", app: "syncthing", files: map[string]string{"config.xml": syncthingConfig("unix:///run/syncthing.sock", "/library/Sync")}, want: 0, ok: false},
		{name: "Syncthing's config has never been written", app: "syncthing", want: 0, ok: false},
		{name: "Netronome's [server] port", app: "netronome", files: map[string]string{"config.toml": "[database]\ntype = \"sqlite\"\n\n[server]\nhost = \"0.0.0.0\"\nport = 7575\n"}, want: 7575, ok: true},
		{name: "Netronome's port from the environment wins over its file", app: "netronome", files: map[string]string{"config.toml": "[server]\nport = 7575\n"}, env: map[string]string{"NETRONOME__PORT": "7676"}, want: 7676, ok: true},
		{name: "Netronome's agent port is not the server's", app: "netronome", files: map[string]string{"config.toml": "[agent]\nport = 8200\n"}, want: 0, ok: false},
		{name: "Netronome's table header with a comment", app: "netronome", files: map[string]string{"config.toml": "[server] # the listener\nport = 7575\n"}, want: 7575, ok: true},
		{name: "Netronome's config has never been written", app: "netronome", want: 0, ok: false},
		{name: "Jackett's Port in its settings file", app: "jackett", files: map[string]string{"Jackett/ServerConfig.json": `{"Port": 8081, "APIKey": "abc"}`}, want: 8081, ok: true},
		{name: "NZBHydra2's main.port", app: "nzbhydra2", files: map[string]string{"nzbhydra.yml": "main:\n    port: 8081\n    apiKey: \"{OBF}abc\"\n"}, want: 8081, ok: true},
		{name: "NZBHydra2's own default port", app: "nzbhydra2", files: map[string]string{"nzbhydra.yml": "main:\n    configVersion: 28\n"}, want: 5076, ok: true},
		{name: "NZBHydra2's settings file has never been written", app: "nzbhydra2", want: 0, ok: false},
		{name: "Jackett's own default port", app: "jackett", files: map[string]string{"Jackett/ServerConfig.json": `{"APIKey": "abc"}`}, want: 9117, ok: true},
		{name: "Jackett's settings file has never been written", app: "jackett", want: 0, ok: false},
		{name: "Calibre-Web's settings.config_port", app: "calibre-web", files: map[string]string{"app.db": string(calibreWebDB(t, 8084))}, want: 8084, ok: true},
		{name: "Calibre-Web's image default", app: "calibre-web", want: 8083, ok: true},
		{name: "an app whose config has never been written", app: "sonarr", want: 0, ok: false},
		{name: "an app with no port setting", app: "gluetun", want: 0, ok: false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, ok, err := listenPort(tt.app, mapFiles(tt.files), tt.env)
			if err != nil {
				t.Fatalf("listenPort: %v", err)
			}
			if ok != tt.ok || got != tt.want {
				t.Fatalf("listenPort = %d, %v; want %d, %v", got, ok, tt.want, tt.ok)
			}
		})
	}
}

// syncthingConfig is a config.xml shaped the way Syncthing writes one: its GUI
// address, the two listen addresses, and one folder.
func syncthingConfig(address, folder string) string {
	return `<configuration version="52">
    <device id="W7ZM46M-VRCOU3D-K7ZMJQH-CK4HQI6-ZK2ETCJ-B45HKOP-WOOPDDU-VID5QQ6" name="peer" compression="metadata">
        <address>dynamic</address>
    </device>
    <gui enabled="true" tls="false">
        <address>` + address + `</address>
        <apikey>Yv4SLxTrijLrfe7buAiK5egSDPmk9hJ6</apikey>
    </gui>
    <options>
        <listenAddress>tcp://0.0.0.0:22000</listenAddress>
        <listenAddress>quic://0.0.0.0:22000</listenAddress>
        <localAnnounceEnabled>true</localAnnounceEnabled>
        <natEnabled>true</natEnabled>
        <startBrowser>true</startBrowser>
    </options>
    <folder id="sync" label="Sync" path="` + folder + `" type="sendreceive">
        <device id="W7ZM46M-VRCOU3D-K7ZMJQH-CK4HQI6-ZK2ETCJ-B45HKOP-WOOPDDU-VID5QQ6"></device>
    </folder>
</configuration>
`
}

// The official image declares its volume at /var/syncthing and keeps its home one
// level down it, so the source mounted at /var/syncthing is the config's volume.
func TestDiscoverSyncthingUnderTheOfficialImagesHome(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "syncthing", image: "docker.io/syncthing/syncthing:2.1.7", port: 8384,
		mounts: []mount{
			{volume: "config", path: "/var/syncthing", host: "/srv/apps/syncthing"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.file(t, "/srv/apps/syncthing/config/config.xml", syncthingConfig("0.0.0.0:8384", "/var/syncthing/config/Sync"))
	f.file(t, "/srv/apps/syncthing/config/cert.pem", "the source's certificate")
	f.file(t, "/srv/apps/syncthing/config/key.pem", "the source's key")

	p, _ := f.discover(t)
	app, ok := p.Apps["syncthing"]
	if !ok {
		t.Fatalf("the source's Syncthing is not in the plan: %#v", p.Apps)
	}
	if app.Config != "/srv/apps/syncthing/config" {
		t.Errorf("config = %q, want the home under the volume (/srv/apps/syncthing/config)", app.Config)
	}
	if !reflect.DeepEqual(app.Ports, []int{8384}) {
		t.Errorf("ports = %v, want the GUI port from config.xml", app.Ports)
	}
	want := plan.PathRule{From: "/var/syncthing/config", To: "/config"}
	if !reflect.DeepEqual(app.Paths[:1], []plan.PathRule{want}) {
		t.Errorf("the first path rule is %#v, want the home onto /config: %#v", app.Paths[:1], want)
	}
	// The volume the config is in is not a data mount: a rule for it would map a
	// path the app never stored.
	for _, r := range app.Paths {
		if r.From == "/var/syncthing" {
			t.Errorf("the config's own volume became a data rule: %#v", r)
		}
	}
	roundTrip(t, p)
}

// linuxserver's image keeps config.xml at /config, as the chart does: a source
// that mounted the config volume there is read where it is.
func TestDiscoverSyncthingAtTheChartsConfigPath(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "syncthing", image: "lscr.io/linuxserver/syncthing:2.1.7", port: 8384,
		mounts: []mount{{volume: "config", path: "/config", host: "/srv/apps/syncthing"}},
	})
	f.file(t, "/srv/apps/syncthing/config.xml", syncthingConfig("0.0.0.0:8384", "/config/Sync"))
	f.file(t, "/srv/apps/syncthing/cert.pem", "the source's certificate")
	f.file(t, "/srv/apps/syncthing/key.pem", "the source's key")

	p, _ := f.discover(t)
	app, ok := p.Apps["syncthing"]
	if !ok {
		t.Fatalf("the source's Syncthing is not in the plan: %#v", p.Apps)
	}
	if app.Config != "/srv/apps/syncthing" {
		t.Errorf("config = %q, want the mounted directory", app.Config)
	}
	if want := []plan.PathRule{{From: "/config", To: "/config"}}; !reflect.DeepEqual(app.Paths, want) {
		t.Errorf("paths = %#v, want %#v", app.Paths, want)
	}
}

// The same image run with the volume itself as its home wrote config.xml at the
// mount's root: discovery reads it there and maps the volume onto /config.
func TestDiscoverSyncthingWithItsVolumeAsItsHome(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "syncthing", image: "docker.io/syncthing/syncthing:2.1.7", port: 8384,
		mounts: []mount{
			{volume: "config", path: "/var/syncthing", host: "/srv/apps/syncthing"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.file(t, "/srv/apps/syncthing/config.xml", syncthingConfig("0.0.0.0:8384", "/var/syncthing/Sync"))
	f.file(t, "/srv/apps/syncthing/cert.pem", "the source's certificate")
	f.file(t, "/srv/apps/syncthing/key.pem", "the source's key")

	p, _ := f.discover(t)
	app, ok := p.Apps["syncthing"]
	if !ok {
		t.Fatalf("the source's Syncthing is not in the plan: %#v", p.Apps)
	}
	if app.Config != "/srv/apps/syncthing" {
		t.Errorf("config = %q, want the volume's own directory", app.Config)
	}
	if want := (plan.PathRule{From: "/var/syncthing", To: "/config"}); !reflect.DeepEqual(app.Paths[:1], []plan.PathRule{want}) {
		t.Errorf("the first path rule is %#v, want %#v", app.Paths[:1], want)
	}
}

// A source with no Arr names its library from the mounts, and the volume above
// Syncthing's config is not one of them.
func TestDiscoverSyncthingOnlySourceNamesTheLibraryMount(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n")
	f.app(t, appSpec{
		name: "syncthing", image: "docker.io/syncthing/syncthing:2.1.7", port: 8384,
		mounts: []mount{
			{volume: "config", path: "/var/syncthing", host: "/srv/library/syncthing"},
			{volume: "library", path: "/library", host: "/srv/library/media"},
		},
	})
	f.file(t, "/srv/library/syncthing/config/config.xml", syncthingConfig("0.0.0.0:8384", "/library/Sync"))
	f.file(t, "/srv/library/syncthing/config/cert.pem", "the source's certificate")
	f.file(t, "/srv/library/syncthing/config/key.pem", "the source's key")

	p, _ := f.discover(t)
	if p.PrimaryData() == nil || p.PrimaryData().Media != "media" {
		t.Fatalf("the media directory = %#v, want the media mount beside the downloads", p.Data)
	}
}

// syncthingConfigFolders is a config.xml with one folder per path, so a source
// that keeps its folders beside its config reads the way the official image's does.
func syncthingConfigFolders(address string, folders map[string]string) string {
	var b strings.Builder
	b.WriteString(`<configuration version="52">
    <gui enabled="true" tls="false">
        <address>` + address + `</address>
        <apikey>Yv4SLxTrijLrfe7buAiK5egSDPmk9hJ6</apikey>
    </gui>
`)
	for id, folder := range folders {
		b.WriteString(`    <folder id="` + id + `" label="` + id + `" path="` + folder + `" type="sendreceive">
    </folder>
`)
	}
	b.WriteString("</configuration>\n")
	return b.String()
}

// The official image's source keeps every folder in its home, beside the config
// directory the snapshot carries: each directory a folder uses becomes the
// chart's sync directory, and one no folder uses stays where it is.
func TestDiscoverSyncthingFoldersInItsHomeBecomeData(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "syncthing", image: "docker.io/syncthing/syncthing:2.1.7", port: 8384,
		mounts: []mount{
			{volume: "config", path: "/var/syncthing", host: "/srv/apps/syncthing"},
		},
	})
	f.file(t, "/srv/apps/syncthing/config/config.xml", syncthingConfigFolders("0.0.0.0:8384", map[string]string{
		"tilde": "~/home-tilde",
		"abs":   "/var/syncthing/home-abs",
		"deep":  "~/Switch Games/TV",
		"inbox": "/var/syncthing/config/Sync",
	}))
	f.file(t, "/srv/apps/syncthing/config/cert.pem", "the source's certificate")
	f.file(t, "/srv/apps/syncthing/config/key.pem", "the source's key")
	f.file(t, "/srv/apps/syncthing/home-tilde/a.mkv", "a folder the source kept in its home")
	f.file(t, "/srv/apps/syncthing/home-abs/b.mkv", "the same, stored by its absolute path")
	f.file(t, "/srv/apps/syncthing/left-alone/c.mkv", "a directory no folder uses")

	p, rep := f.discover(t)
	app, ok := p.Apps["syncthing"]
	if !ok {
		t.Fatalf("the source's Syncthing is not in the plan: %#v", p.Apps)
	}
	// The config the snapshot carries is the config directory alone: the home's
	// other directories are the folders, and they do not travel in it.
	if app.Config != "/srv/apps/syncthing/config" {
		t.Errorf("config = %q, want the config directory under the home", app.Config)
	}
	if app.Home != "/var/syncthing" || app.HomeHost != "/srv/apps/syncthing" {
		t.Errorf("home = %q on %q, want /var/syncthing on /srv/apps/syncthing", app.Home, app.HomeHost)
	}
	want := [][2]string{
		{"/var/syncthing/config", "/config"},
		{"/var/syncthing/Switch Games", "/data/sync/Switch Games"},
		{"/var/syncthing/home-abs", "/data/sync/home-abs"},
		{"/var/syncthing/home-tilde", "/data/sync/home-tilde"},
	}
	var got [][2]string
	for _, r := range app.Paths {
		got = append(got, [2]string{r.From, r.To})
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("paths = %#v, want %#v", got, want)
	}
	for _, r := range app.Paths {
		if strings.HasPrefix(r.To, syncthingDir+"/") && r.Why == "" {
			t.Errorf("the rule onto %s has no reason: %#v", r.To, r)
		}
	}
	for _, r := range app.Paths {
		if r.From == "/var/syncthing" {
			t.Errorf("the home itself became a rule, which would carry the config with the folders: %#v", r)
		}
	}
	var listed bool
	for _, note := range rep.Notes {
		if strings.Contains(note, "/srv/apps/syncthing/left-alone") {
			listed = true
		}
		if strings.Contains(note, "home-tilde") || strings.Contains(note, "home-abs") {
			t.Errorf("a directory a folder uses was reported as left: %s", note)
		}
	}
	if !listed {
		t.Errorf("the directory no folder uses is not in the report: %v", rep.Notes)
	}
	roundTrip(t, p)
}

// linuxserver's image keeps its home at /config, which is the config directory:
// a folder it stores there is inside the config the snapshot carries, so there is
// no directory beside it to rename.
func TestDiscoverSyncthingAtTheChartHomeHasNoSiblingFolders(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "syncthing", image: "lscr.io/linuxserver/syncthing:2.1.7", port: 8384,
		mounts: []mount{{volume: "config", path: "/config", host: "/srv/apps/syncthing"}},
	})
	f.file(t, "/srv/apps/syncthing/config.xml", syncthingConfigFolders("0.0.0.0:8384", map[string]string{
		"sync": "~/Sync",
	}))
	f.file(t, "/srv/apps/syncthing/cert.pem", "the source's certificate")
	f.file(t, "/srv/apps/syncthing/key.pem", "the source's key")

	p, _ := f.discover(t)
	app, ok := p.Apps["syncthing"]
	if !ok {
		t.Fatalf("the source's Syncthing is not in the plan: %#v", p.Apps)
	}
	if app.Home != "/config" || app.HomeHost != "/srv/apps/syncthing" {
		t.Errorf("home = %q on %q, want /config on /srv/apps/syncthing", app.Home, app.HomeHost)
	}
	if want := []plan.PathRule{{From: "/config", To: "/config"}}; !reflect.DeepEqual(app.Paths, want) {
		t.Errorf("paths = %#v, want %#v", app.Paths, want)
	}
}

// An image box does not know names its home in the container's environment, and a
// source that names none leaves a ~ folder for the rewriter to refuse.
func TestDiscoverSyncthingHomeFromAnUnknownImagesEnvironment(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "syncthing", image: "example.com/someone/syncthing:1.2.3", port: 8384,
		mounts: []mount{{volume: "config", path: "/config", host: "/srv/apps/syncthing"}},
		env:    map[string]string{"HOME": "/home/syncthing"},
	})
	f.file(t, "/srv/apps/syncthing/config.xml", syncthingConfigFolders("0.0.0.0:8384", map[string]string{
		"sync": "~/Sync",
	}))
	f.file(t, "/srv/apps/syncthing/cert.pem", "the source's certificate")
	f.file(t, "/srv/apps/syncthing/key.pem", "the source's key")
	f.file(t, "/srv/apps/syncthing/Sync/a.mkv", "a folder under the home the environment names")

	p, _ := f.discover(t)
	app := p.Apps["syncthing"]
	if app.Home != "/home/syncthing" {
		t.Errorf("home = %q, want the container's HOME", app.Home)
	}
	// The home is not a host directory here, so nothing of it can be renamed and
	// no rule claims it.
	for _, r := range app.Paths {
		if r.From == "/home/syncthing" || r.From == "/home/syncthing/Sync" {
			t.Errorf("a folder in a home that is not on this host became a rule: %#v", r)
		}
	}
}

// Netronome's image keeps its config under the volume its Dockerfile declares,
// HOME and both XDG roots being /data (distrib/docker/Dockerfile:88-92 at
// v0.17.0), so an unmodified compose source has it one level down.
func TestDiscoverNetronomeUnderTheImagesDataRoot(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "netronome", image: "ghcr.io/autobrr/netronome:v0.17.0", port: 7575,
		mounts: []mount{{volume: "data", path: "/data", host: "/srv/apps/netronome"}},
	})
	f.file(t, "/srv/apps/netronome/.config/netronome/config.toml", `check_for_updates = true

[database]
type = "sqlite"
path = "netronome.db"

[server]
host = "0.0.0.0"
port = 7575
`)
	f.bytes(t, "/srv/apps/netronome/.config/netronome/netronome.db", nil)

	p, _ := f.discover(t)
	app, ok := p.Apps["netronome"]
	if !ok {
		t.Fatalf("the source's Netronome is not in the plan: %#v", p.Apps)
	}
	if app.Config != "/srv/apps/netronome/.config/netronome" {
		t.Errorf("config = %q, want the app's directory under the image's /data", app.Config)
	}
	if !reflect.DeepEqual(app.Ports, []int{7575}) {
		t.Errorf("ports = %v, want the port from config.toml", app.Ports)
	}
	// The volume is the app's own root, not a library: a rule for /data would
	// map a path Netronome never stored, and the database's own directory is the
	// config.
	want := plan.PathRule{From: "/data/.config/netronome", To: "/config"}
	if !reflect.DeepEqual(app.Paths, []plan.PathRule{want}) {
		t.Errorf("paths = %#v, want %#v", app.Paths, want)
	}
	roundTrip(t, p)
}

// The chart's own mount is where a source that ran box had it.
func TestDiscoverNetronomeAtTheChartsConfigPath(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "netronome", image: "ghcr.io/autobrr/netronome:v0.17.0", port: 7575,
		mounts: []mount{{volume: "config", path: "/config", host: "/srv/apps/netronome"}},
	})
	f.file(t, "/srv/apps/netronome/config.toml", "[server]\nport = 7575\n")
	f.bytes(t, "/srv/apps/netronome/netronome.db", nil)

	p, _ := f.discover(t)
	app, ok := p.Apps["netronome"]
	if !ok {
		t.Fatalf("the source's Netronome is not in the plan: %#v", p.Apps)
	}
	if app.Config != "/srv/apps/netronome" {
		t.Errorf("config = %q, want the mounted directory", app.Config)
	}
	if want := []plan.PathRule{{From: "/config", To: "/config"}}; !reflect.DeepEqual(app.Paths, want) {
		t.Errorf("paths = %#v, want %#v", app.Paths, want)
	}
}

func TestDiscoverPortFromThePod(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "tautulli", image: "linuxserver/tautulli:2.14.6", port: 8181,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/tautulli"},
			{volume: "media", path: "/media", host: "/srv/library/media"},
		},
	})
	p, rep := f.discover(t)
	if !reflect.DeepEqual(p.Apps["tautulli"].Ports, []int{8181}) {
		t.Fatalf("tautulli ports: %#v", p.Apps["tautulli"].Ports)
	}
	if got := notesWithoutDefaults(t, rep); len(got) != 1 || !strings.Contains(got[0], "pod's own") {
		t.Fatalf("the fallback is not reported: %#v", got)
	}
}

func TestDiscoverPortFromThePodAndItsService(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "tautulli", image: "linuxserver/tautulli:2.14.6", port: 5006,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/tautulli"},
			{volume: "media", path: "/media", host: "/srv/library/media"},
		},
	})
	f.servicePorts(t, "tautulli-web", "media", "tautulli", servicePort{port: 9898, target: "9898"})
	p, rep := f.discover(t)
	if want := []int{5006, 9898}; !reflect.DeepEqual(p.Apps["tautulli"].Ports, want) {
		t.Fatalf("tautulli ports = %#v, want %#v", p.Apps["tautulli"].Ports, want)
	}
	var note string
	for _, n := range rep.Notes {
		if strings.Contains(n, "tautulli keeps no port") {
			note = n
		}
	}
	if note == "" {
		t.Fatalf("the fallback is not reported: %#v", rep.Notes)
	}
	for _, want := range []string{"pod's own (5006)", "tautulli-web.media 9898->9898"} {
		if !strings.Contains(note, want) {
			t.Errorf("the note does not say %q: %q", want, note)
		}
	}
}

func TestDiscoverSidecarContainer(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n")
	f.object(t, "plex", `apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: plex
  namespace: media
spec:
  template:
    metadata:
      labels:
        app.kubernetes.io/name: plex
    spec:
      containers:
        - name: plex
          image: linuxserver/plex:1.41.5
          ports:
            - name: http
              containerPort: 32400
          volumeMounts:
            - name: config
              mountPath: /config
            - name: media
              mountPath: /media
        - name: plex-exporter
          image: docker.io/example/plex-exporter:1.2.3
          ports:
            - containerPort: 9000
      volumes:
        - name: config
          hostPath: {path: /srv/apps/plex}
        - name: media
          hostPath: {path: /srv/library/media}
`)
	p, rep := f.discover(t)
	if _, ok := p.Apps["plex"]; !ok {
		t.Fatalf("the app's own container was not migrated: %#v", keys(p.Apps))
	}
	if want := []string{"media/plex/plex-exporter"}; !reflect.DeepEqual(p.Outside, want) {
		t.Fatalf("outside = %#v, want %#v", p.Outside, want)
	}
	if len(rep.Skipped) != 1 || rep.Skipped[0].Workload != "media/plex/plex-exporter" {
		t.Fatalf("Skipped = %#v", rep.Skipped)
	}
	if !strings.Contains(rep.Skipped[0].Why, "docker.io/example/plex-exporter:1.2.3") {
		t.Fatalf("the skip does not name the image it dropped: %q", rep.Skipped[0].Why)
	}
	roundTrip(t, p)
}

func TestDiscoverNoArrNamesItsLibrary(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n")
	f.app(t, appSpec{
		name: "plex", image: "linuxserver/plex:1.41.5", port: 32400,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/plex"},
			{volume: "media", path: "/media", host: "/srv/library/media"},
		},
	})
	p, rep := f.discover(t)
	if !reflect.DeepEqual(p.PrimaryData(), &plan.Data{Root: "/srv/library", Downloads: "Downloads", Media: "media"}) {
		t.Fatalf("data: %#v", p.Data)
	}
	var noted bool
	for _, n := range rep.Notes {
		if strings.Contains(n, "/srv/library/media") {
			noted = true
		}
	}
	if !noted {
		t.Fatalf("the library taken from a mount is not reported: %#v", rep.Notes)
	}
	roundTrip(t, p)
}

func TestDiscoverRenamesTheContractDirs(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/data/downloads"},
		},
	})
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n")
	f.app(t, appSpec{
		name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "data", path: "/data", host: "/srv/data"},
		},
	})
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDB(t, "/data/media/tv"))

	p, _ := f.discover(t)
	if !reflect.DeepEqual(p.PrimaryData(), &plan.Data{Root: "/srv/data", Downloads: "downloads", Media: "media"}) {
		t.Fatalf("data: %#v", p.Data)
	}
	if got := p.PrimaryData().Renames(); len(got) != 0 {
		t.Fatalf("a layout already named as the contract wants would be renamed: %#v", got)
	}
	// A mount of the root itself gives the app one rule per contract
	// directory, not one for the root.
	want := []plan.PathRule{
		{From: "/config", To: "/config"},
		{From: "/data/downloads", To: "/data/downloads"},
		{From: "/data/media", To: "/data/media"},
	}
	if !reflect.DeepEqual(p.Apps["sonarr"].Paths, want) {
		t.Fatalf("sonarr paths:\n got %#v\nwant %#v", p.Apps["sonarr"].Paths, want)
	}
	roundTrip(t, p)
}

func TestDiscoverRefusesASourceWithNoTorrentClient(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDB(t, "/library/media/TV"))
	err := f.discoverErr(t)
	if !strings.Contains(err.Error(), "qBittorrent") {
		t.Fatalf("the refusal does not name what is missing: %v", err)
	}
}

func TestInstanceName(t *testing.T) {
	tests := []struct {
		app, workload string
		want          string
		ok            bool
	}{
		{app: "sonarr", workload: "sonarr", want: "sonarr", ok: true},
		{app: "sonarr", workload: "sonarr4k", want: "sonarr-4k", ok: true},
		{app: "sonarr", workload: "sonarr-4k", want: "sonarr-4k", ok: true},
		{app: "sonarr", workload: "Sonarr4K", want: "sonarr-4k", ok: true},
		{app: "radarr", workload: "sonarr4k", ok: false},
		{app: "plex", workload: "plex", want: "plex", ok: true},
		{app: "plex", workload: "plex2", ok: false},
		// An app under the name its upstream used to publish is the app.
		{app: "seerr", workload: "overseerr", want: "seerr", ok: true},
		{app: "pbh", workload: "peerbanhelper", want: "pbh", ok: true},
		{app: "pbh", workload: "peerbanhelper2", ok: false},
	}
	for _, tt := range tests {
		got, ok := instanceName(tt.app, catalogApps[tt.app], tt.workload)
		if ok != tt.ok || got != tt.want {
			t.Errorf("instanceName(%q, %q) = %q, %v; want %q, %v", tt.app, tt.workload, got, ok, tt.want, tt.ok)
		}
	}
}

func TestImageApp(t *testing.T) {
	tests := map[string]string{
		"lscr.io/linuxserver/sonarr:4.0.14":          "sonarr",
		"ghcr.io/seerr-team/seerr@sha256:0000":       "seerr",
		"docker.io/sctx/overseerr:1.33":              "seerr",
		"fallenbagel/jellyseerr:latest":              "seerr",
		"ghcr.io/ghostchu/peerbanhelper:v7.3.0":      "pbh",
		"ghcr.io/home-operations/qbittorrent:5.3.0":  "qbittorrent",
		"ghcr.io/qdm12/gluetun:v3.39.1":              "",
		"registry.example.com:5000/media/radarr:5.2": "radarr",
	}
	for image, want := range tests {
		got, ok := imageApp(image)
		if want == "" {
			if ok {
				t.Errorf("imageApp(%q) = %q, true; want no app", image, got)
			}
			continue
		}
		if !ok || got != want {
			t.Errorf("imageApp(%q) = %q, %v; want %q", image, got, ok, want)
		}
	}
}

// mapFS is a filesystem of literal files, rooted where the test says.
func mapFS(files map[string]string) fstest.MapFS {
	out := make(fstest.MapFS, len(files))
	for name, content := range files {
		out[name] = &fstest.MapFile{Data: []byte(content)}
	}
	return out
}

// keys is a map's keys, sorted, for a failure message that reads.
func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestDiscoverSideServiceReachesNoApp(t *testing.T) {
	f := sourceInstall(t)
	// Plex's metrics sidecar, and qBittorrent's torrent port: both Services
	// select the app's pod and forward past every port the app itself serves.
	f.servicePorts(t, "plex-exporter", "media", "plex", servicePort{port: 9000, target: "9000"})
	f.servicePorts(t, "qbittorrent-node", "media", "qbittorrent", servicePort{port: 31111, target: "31111"})
	// A target port naming a container port that does not exist reaches
	// nothing either.
	f.servicePorts(t, "plex-metrics", "media", "plex", servicePort{port: 9100, target: "metrics"})
	// A Service with no ports at all reaches nothing: an ExternalName-style
	// Service beside the apps, or one an operator added by hand.
	f.servicePorts(t, "plex-headless", "media", "plex")

	p, rep := f.discover(t)
	// The apps' own Services are untouched by the fix, and no side Service
	// earned a rule.
	want := []plan.HostRule{
		{Service: "plex.media", App: "plex", Port: 80},
		{Service: "qbittorrent.media", App: "qbittorrent", Port: 80},
		{Service: "sonarr.media", App: "sonarr", Port: 80},
	}
	if !reflect.DeepEqual(p.Hosts, want) {
		t.Fatalf("hosts:\n got %#v\nwant %#v", p.Hosts, want)
	}
	for _, name := range []string{"plex-exporter", "qbittorrent-node", "plex-metrics", "plex-headless"} {
		var noted bool
		for _, n := range rep.Notes {
			if strings.Contains(n, name+".media") {
				noted = true
			}
		}
		if !noted {
			t.Fatalf("the Service %s that reaches no app is not reported: %#v", name, rep.Notes)
		}
	}
	// The note names the ports the Service has, so the operator sees why the
	// address was left for them to classify.
	for _, want := range []string{"9000->9000", "31111->31111", "9100->metrics", "declares no ports"} {
		var noted bool
		for _, n := range rep.Notes {
			if strings.Contains(n, want) {
				noted = true
			}
		}
		if !noted {
			t.Fatalf("no note says %q: %#v", want, rep.Notes)
		}
	}
}

func TestDiscoverServiceRuleCarriesTheServicePort(t *testing.T) {
	f := sourceInstall(t)
	f.servicePorts(t, "qbittorrent-web", "media", "qbittorrent", servicePort{port: 80, target: "8080"})
	p, _ := f.discover(t)
	var found bool
	for _, h := range p.Hosts {
		if h.Service != "qbittorrent-web.media" {
			continue
		}
		found = true
		if h.App != "qbittorrent" || h.Port != 80 {
			t.Fatalf("the rule does not carry the Service's port: %#v", h)
		}
	}
	if !found {
		t.Fatalf("a Service reaching the app got no rule: %#v", p.Hosts)
	}
}

func TestDiscoverServiceWithSeveralPortsReachesOne(t *testing.T) {
	f := sourceInstall(t)
	f.servicePorts(t, "plex-all", "media", "plex",
		servicePort{port: 80, target: "32400"},
		servicePort{port: 9000, target: "9000"},
	)
	p, _ := f.discover(t)
	want := []plan.HostRule{{Service: "plex-all.media", App: "plex", Port: 80}}
	var got []plan.HostRule
	for _, h := range p.Hosts {
		if h.Service == "plex-all.media" {
			got = append(got, h)
		}
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("rules for the Service:\n got %#v\nwant %#v", got, want)
	}
}

func TestDiscoverNamespaces(t *testing.T) {
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "radarr", namespace: "films", image: "lscr.io/linuxserver/radarr:5.20.1", port: 7878,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/radarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.file(t, "/srv/apps/radarr/config.xml", "<Config><Port>7878</Port></Config>\n")
	f.bytes(t, "/srv/apps/radarr/radarr.db", arrDB(t, "/library/media/Movies"))
	f.service(t, "radarr", "films", "radarr")

	p, rep, err := Discover(context.Background(), NewDirectory(f.manifests), Options{
		Namespaces: []string{"media"},
		Config:     f.host(),
		TempDir:    t.TempDir(),
	})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if _, ok := p.Apps["radarr"]; ok {
		t.Fatalf("an app outside the chosen namespaces was migrated: %#v", keys(p.Apps))
	}
	if len(p.Outside) != 1 || p.Outside[0] != "media/gluetun" {
		t.Fatalf("outside: %#v", p.Outside)
	}
	for _, h := range p.Hosts {
		if strings.HasPrefix(h.Service, "radarr.") {
			t.Fatalf("a Service outside the chosen namespaces became a rule: %#v", h)
		}
	}
	if len(rep.Skipped) != 1 {
		t.Fatalf("a workload outside the chosen namespaces was reported: %#v", rep.Skipped)
	}
}

func TestDiscoverServiceThatSelectsTwoApps(t *testing.T) {
	f := newFixture(t)
	shared := map[string]string{"app": "media"}
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n")
	f.app(t, appSpec{
		name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989, podLabels: shared,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDB(t, "/library/media/TV"))
	f.app(t, appSpec{
		name: "radarr", image: "lscr.io/linuxserver/radarr:5.20.1", port: 7878, podLabels: shared,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/radarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.bytes(t, "/srv/apps/radarr/radarr.db", arrDB(t, "/library/media/Movies"))
	f.object(t, "media", `apiVersion: v1
kind: Service
metadata:
  name: media
  namespace: media
spec:
  selector:
    app: media
  ports:
    - port: 80
`)
	p, rep := f.discover(t)
	if len(p.Hosts) != 0 {
		t.Fatalf("an ambiguous Service became a rule: %#v", p.Hosts)
	}
	var noted bool
	for _, n := range rep.Notes {
		if strings.Contains(n, "selects both radarr and sonarr") {
			noted = true
		}
	}
	if !noted {
		t.Fatalf("the ambiguity is not reported: %#v", rep.Notes)
	}
}

func TestContractPath(t *testing.T) {
	data := &plan.Data{Root: "/srv/library", Downloads: "Downloads", Media: "media"}
	tests := map[string]string{
		"Downloads":          "/data/downloads",
		"Downloads/tv":       "/data/downloads/tv",
		"Downloads/tv/a.mkv": "/data/downloads/tv/a.mkv",
		"media":              "/data/media",
		"media/4K/Movies":    "/data/media/4K/Movies",
		"backups":            "/data/backups",
	}
	for rel, want := range tests {
		if got := contractPath(rel, data); got != want {
			t.Errorf("contractPath(%q) = %q; want %q", rel, got, want)
		}
	}
	// A mount of the root itself is the whole data directory under another
	// name.
	want := []plan.PathRule{
		{From: "/library/Downloads", To: "/data/downloads"},
		{From: "/library/media", To: "/data/media"},
		{From: "/library", To: "/data"},
	}
	if got := mountRules("/library", "", data); !reflect.DeepEqual(got, want) {
		t.Fatalf("mountRules of the root:\n got %#v\nwant %#v", got, want)
	}
	if got := mountRules("/downloads", "Downloads", data); !reflect.DeepEqual(got, []plan.PathRule{{From: "/downloads", To: "/data/downloads"}}) {
		t.Fatalf("mountRules of the downloads: %#v", got)
	}
}

func TestDiscoverRefusesOneWorkloadTwoApps(t *testing.T) {
	f := newFixture(t)
	f.object(t, "arrs", `apiVersion: apps/v1
kind: StatefulSet
metadata:
  name: arrs
  namespace: media
spec:
  template:
    metadata:
      labels:
        app.kubernetes.io/name: arrs
    spec:
      containers:
        - name: sonarr
          image: lscr.io/linuxserver/sonarr:4.0.14
          volumeMounts:
            - name: sonarr
              mountPath: /sonarr
        - name: radarr
          image: lscr.io/linuxserver/radarr:5.20.1
          volumeMounts:
            - name: radarr
              mountPath: /radarr
      volumes:
        - name: sonarr
          hostPath: {path: /srv/apps/sonarr}
        - name: radarr
          hostPath: {path: /srv/apps/radarr}
`)
	err := f.discoverErr(t)
	for _, want := range []string{"media/arrs", "sonarr", "radarr", "two catalog apps"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("the refusal does not say %s: %v", want, err)
		}
	}
}

func TestDiscoverNeedsTheHost(t *testing.T) {
	f := sourceInstall(t)
	_, _, err := Discover(context.Background(), NewDirectory(f.manifests), Options{TempDir: t.TempDir()})
	if err == nil || !strings.Contains(err.Error(), "config filesystem") {
		t.Fatalf("Discover with no config filesystem: %v", err)
	}
	if _, _, err := Discover(context.Background(), nil, Options{Config: f.host()}); err == nil {
		t.Fatal("Discover with no source was accepted")
	}
}

func TestDiscoverRecordsTheRead(t *testing.T) {
	f := sourceInstall(t)
	at := time.Date(2026, time.December, 1, 8, 30, 0, 0, time.UTC)
	p, _, err := Discover(context.Background(), NewDirectory(f.manifests), Options{
		Config:  f.host(),
		TempDir: t.TempDir(),
		Now:     func() time.Time { return at },
	})
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	s := p.Source
	if s == nil {
		t.Fatal("the plan does not say where it was read from")
	}
	if want := at.Format(time.RFC3339); s.Taken != want {
		t.Errorf("source.taken = %q, want the clock's %q", s.Taken, want)
	}
	if len(s.Kinds) != 1 || s.Kinds[0] != plan.Kubernetes {
		t.Errorf("source.kinds = %v, want the reader that answered", s.Kinds)
	}
	if s.Host != "" || s.Owner != nil {
		t.Errorf("source = %+v, want no host or owner: this reader cannot know them", s)
	}
	wantImages := map[string]string{
		"sonarr":      "lscr.io/linuxserver/sonarr:4.0.14",
		"sonarr-4k":   "lscr.io/linuxserver/sonarr:4.0.14",
		"qbittorrent": "ghcr.io/home-operations/qbittorrent:5.3.0",
		"plex":        "linuxserver/plex:1.41.5",
	}
	for name, image := range wantImages {
		app := p.Apps[name]
		if app.Kind != plan.Kubernetes {
			t.Errorf("apps.%s kind = %q, want %q", name, app.Kind, plan.Kubernetes)
		}
		if app.Image != image {
			t.Errorf("apps.%s image = %q, want the source's %q", name, app.Image, image)
		}
		if app.Variant != "" {
			t.Errorf("apps.%s variant = %q, want none: discovery maps no image yet", name, app.Variant)
		}
	}
	roundTrip(t, p)
}

func TestDiscoverReadsEveryOwnerlessKind(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n")
	f.app(t, appSpec{
		name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.file(t, "/srv/apps/sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDB(t, "/library/media/TV"))

	// One app of each kind nothing owns, each with the config its port comes
	// from.
	f.app(t, appSpec{
		kind: "DaemonSet", name: "prowlarr", image: "lscr.io/linuxserver/prowlarr:2.3.0", port: 9696,
		mounts: []mount{{volume: "config", path: "/config", host: "/srv/apps/prowlarr"}},
	})
	f.file(t, "/srv/apps/prowlarr/config.xml", "<Config><Port>9696</Port></Config>\n")
	f.app(t, appSpec{
		kind: "ReplicaSet", name: "tautulli", image: "lscr.io/linuxserver/tautulli:2.14.6", port: 8181,
		mounts: []mount{{volume: "config", path: "/config", host: "/srv/apps/tautulli"}},
	})
	f.file(t, "/srv/apps/tautulli/config.ini", "[General]\nhttp_port = 8181\n")
	f.app(t, appSpec{
		kind: "Pod", name: "autobrr", image: "ghcr.io/autobrr/autobrr:v1.60.0", port: 7474,
		mounts: []mount{{volume: "config", path: "/config", host: "/srv/apps/autobrr"}},
		podIP:  "10.244.0.21",
	})
	f.file(t, "/srv/apps/autobrr/config.toml", "port = 7474\n")

	// The same app's own objects, one owner above them each.
	f.app(t, appSpec{
		kind: "ReplicaSet", name: "sonarr-5d8f7c", owner: &ownerRef{kind: "Deployment", name: "sonarr"},
		image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989,
		mounts: []mount{{volume: "config", path: "/config", host: "/srv/apps/sonarr"}},
	})
	f.pod(t, "prowlarr-x2k9d", map[string]string{"app.kubernetes.io/name": "prowlarr"}, "10.244.0.22",
		&ownerRef{kind: "DaemonSet", name: "prowlarr"})

	// What a source hands over: the kind, the count and the selector that tell
	// the next reader which pods are a workload's own.
	src := NewDirectory(f.manifests)
	wls, err := src.Workloads(context.Background())
	if err != nil {
		t.Fatalf("Workloads: %v", err)
	}
	byName := make(map[string]Workload, len(wls))
	for _, wl := range wls {
		byName[wl.Name] = wl
	}
	for want, kind := range map[string]string{
		"sonarr": "StatefulSet", "qbittorrent": "StatefulSet",
		"prowlarr": "DaemonSet", "tautulli": "ReplicaSet", "autobrr": "Pod",
	} {
		wl, ok := byName[want]
		if !ok {
			t.Fatalf("%s was not read as a workload: %#v", want, keys(byName))
		}
		if wl.Kind != kind {
			t.Errorf("%s kind = %q, want %q", want, wl.Kind, kind)
		}
	}
	if wl := byName["autobrr"]; wl.Replicas != -1 {
		t.Errorf("a bare Pod asks for a count of %d, want -1: it is the pod", wl.Replicas)
	}
	if wl := byName["prowlarr"]; wl.Replicas != -1 {
		t.Errorf("a DaemonSet asks for a count of %d, want -1: it runs one pod per node", wl.Replicas)
	}
	if wl := byName["tautulli"]; wl.Replicas != 1 {
		t.Errorf("an ownerless ReplicaSet asks for %d replicas, want the one the API defaults", wl.Replicas)
	}
	if wl, ok := byName["tautulli"]; !ok || wl.Selector["app.kubernetes.io/name"] != "tautulli" {
		t.Errorf("tautulli's selector = %#v, want the labels its pods carry", wl.Selector)
	}
	// Nothing owned by something above it is a workload of its own.
	for _, name := range []string{"sonarr-5d8f7c", "prowlarr-x2k9d"} {
		if _, ok := byName[name]; ok {
			t.Fatalf("%s is owned by a workload discovery already reads, and it is read again as one", name)
		}
	}

	p, rep := f.discover(t)
	for _, name := range []string{"prowlarr", "tautulli", "autobrr"} {
		if _, ok := p.Apps[name]; !ok {
			t.Fatalf("%s is not in the plan: %#v", name, keys(p.Apps))
		}
	}
	// One sonarr, not one per ReplicaSet it once made.
	for name := range p.Apps {
		if strings.HasPrefix(name, "sonarr-") {
			t.Fatalf("%q is a template hash, not an instance: the ReplicaSet is the Deployment's", name)
		}
	}
	for _, s := range rep.Skipped {
		if strings.Contains(s.Workload, "5d8f7c") || strings.Contains(s.Workload, "x2k9d") {
			t.Fatalf("an owned object is reported as a workload: %#v", s)
		}
	}
	roundTrip(t, p)
}

func TestWorkloadOwns(t *testing.T) {
	templated := Workload{
		Namespace: "media", Kind: "DaemonSet",
		Selector: map[string]string{"app.kubernetes.io/name": "prowlarr"},
	}
	tests := []struct {
		name string
		wl   Workload
		pod  Pod
		want bool
	}{
		{"its own pod", templated, Pod{Namespace: "media", Labels: map[string]string{"app.kubernetes.io/name": "prowlarr"}}, true},
		{"another app's pod", templated, Pod{Namespace: "media", Labels: map[string]string{"app.kubernetes.io/name": "sonarr"}}, false},
		{"a pod of the same name elsewhere", templated, Pod{Namespace: "front", Labels: map[string]string{"app.kubernetes.io/name": "prowlarr"}}, false},
		{"a bare Pod is its pod", Workload{Namespace: "media", Name: "autobrr", Kind: "Pod"}, Pod{Namespace: "media", Name: "autobrr"}, true},
		{"a bare Pod's replacement", Workload{Namespace: "media", Name: "autobrr", Kind: "Pod"}, Pod{Namespace: "media", Name: "autobrr-2"}, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := tt.wl.Owns(tt.pod); got != tt.want {
				t.Fatalf("Owns = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestDiscoverResolvesAnIngressAddress(t *testing.T) {
	f := sourceInstall(t)
	f.ingress(t, "panel", "panel.example.com", "/qbittorrent", "qbittorrent")

	p, _ := f.discover(t)
	want := []plan.HostRule{
		{Host: "panel.example.com", App: "qbittorrent", Why: "rewrite to qbittorrent: panel.example.com/qbittorrent is its Ingress path"},
		{Service: "plex.media", App: "plex", Port: 80},
		{Service: "qbittorrent.media", App: "qbittorrent", Port: 80},
		{Service: "sonarr.media", App: "sonarr", Port: 80},
	}
	if !reflect.DeepEqual(p.Hosts, want) {
		t.Fatalf("hosts:\n got %#v\nwant %#v", p.Hosts, want)
	}
	// apply reads the file, and the address an app stored resolves through it.
	rp := roundTrip(t, p)
	if got := rp.Resolve("prowlarr", "panel.example.com", 443); got != (plan.Resolution{Verdict: plan.Rewrite, App: "qbittorrent"}) {
		t.Fatalf("a stored https://panel.example.com/qbittorrent resolves to %+v, want qbittorrent", got)
	}
}

func TestDiscoverIngressHostServingManyAppsByPath(t *testing.T) {
	f := sourceInstall(t)
	f.ingress(t, "panel", "panel.example.com", "/qbittorrent", "qbittorrent")
	f.ingress(t, "arrs", "panel.example.com", "/sonarr", "sonarr")

	p, _ := f.discover(t)
	want := []plan.HostRule{
		{Host: "panel.example.com", Path: "/qbittorrent", App: "qbittorrent", Why: "rewrite to qbittorrent: panel.example.com/qbittorrent is its Ingress path"},
		{Host: "panel.example.com", Path: "/sonarr", App: "sonarr", Why: "rewrite to sonarr: panel.example.com/sonarr is its Ingress path"},
		{Service: "plex.media", App: "plex", Port: 80},
		{Service: "qbittorrent.media", App: "qbittorrent", Port: 80},
		{Service: "sonarr.media", App: "sonarr", Port: 80},
	}
	if !reflect.DeepEqual(p.Hosts, want) {
		t.Fatalf("hosts:\n got %#v\nwant %#v", p.Hosts, want)
	}
	// apply reads the file, and every address on the host resolves through it.
	rp := roundTrip(t, p)
	tests := []struct {
		name, path string
		want       plan.Resolution
	}{
		{"qBittorrent's own path", "/qbittorrent", plan.Resolution{Verdict: plan.Rewrite, App: "qbittorrent"}},
		{"a request under its path", "/qbittorrent/api/v2/app/version", plan.Resolution{Verdict: plan.Rewrite, App: "qbittorrent"}},
		{"Sonarr's path", "/sonarr", plan.Resolution{Verdict: plan.Rewrite, App: "sonarr"}},
		{"a path that only starts like one", "/qbittorrentx", plan.Resolution{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := rp.ResolveURL("prowlarr", "panel.example.com", 443, tt.path); got != tt.want {
				t.Errorf("ResolveURL(%q) = %+v, want %+v", tt.path, got, tt.want)
			}
		})
	}
	if got := rp.Resolve("prowlarr", "panel.example.com", 443); got.Verdict != plan.Unclassified {
		t.Errorf("Resolve with no path = %+v; a host of paths has no answer without one", got)
	}
}

func TestDiscoverIngressDeepestPathWins(t *testing.T) {
	f := sourceInstall(t)
	f.ingress(t, "panel", "panel.example.com", "/", "qbittorrent")
	f.ingress(t, "arrs", "panel.example.com", "/sonarr", "sonarr")

	p, _ := f.discover(t)
	rp := roundTrip(t, p)
	tests := []struct {
		name, path, app string
	}{
		{"the host on its own is the root app", "/", "qbittorrent"},
		{"a path nobody routes is still the root app", "/unrouted", "qbittorrent"},
		{"the deeper path wins", "/sonarr/series/4", "sonarr"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := plan.Resolution{Verdict: plan.Rewrite, App: tt.app}
			if got := rp.ResolveURL("prowlarr", "panel.example.com", 443, tt.path); got != want {
				t.Errorf("ResolveURL(%q) = %+v, want %+v", tt.path, got, want)
			}
		})
	}
}

func TestDiscoverIngressPathClaimedTwice(t *testing.T) {
	f := sourceInstall(t)
	f.ingress(t, "panel", "panel.example.com", "/app", "qbittorrent")
	f.ingress(t, "arrs", "panel.example.com", "/app", "sonarr")

	p, rep := f.discover(t)
	for _, h := range p.Hosts {
		if h.Host == "panel.example.com" {
			t.Fatalf("a path two apps claim became a rule: %#v", h)
		}
	}
	want := "ingress host panel.example.com routes panel.example.com/app to qbittorrent and sonarr, so no rule maps it and apply will list every address that referred to it"
	var noted bool
	for _, n := range rep.Notes {
		if n == want {
			noted = true
		}
	}
	if !noted {
		t.Fatalf("the doubly routed path is not reported as %q: %#v", want, rep.Notes)
	}
}

func TestDiscoverIngressReachesNoApp(t *testing.T) {
	tests := []struct {
		name string
		// service is the Ingress backend: the Service name and the port it
		// names, which is the fixture's 80 unless the test adds its own.
		backend string
		port    int
		want    string
	}{
		{name: "a service the source does not have", backend: "gone", port: 80, want: "which the source does not have"},
		{name: "a port the service does not declare", backend: "plex", port: 8443, want: "which it does not declare"},
		{name: "a port that forwards to a sidecar", backend: "plex-exporter", port: 9000, want: "does not listen on"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := sourceInstall(t)
			f.servicePorts(t, "plex-exporter", "media", "plex", servicePort{port: 9000, target: "9000"})
			f.object(t, "ingress-panel", fmt.Sprintf(`apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: panel
  namespace: media
spec:
  rules:
    - host: panel.example.com
      http:
        paths:
          - path: /plex
            pathType: Prefix
            backend:
              service:
                name: %s
                port:
                  number: %d
`, tt.backend, tt.port))
			p, rep := f.discover(t)
			for _, h := range p.Hosts {
				if h.Host == "panel.example.com" {
					t.Fatalf("an Ingress that reaches no app became a rule: %#v", h)
				}
			}
			var noted bool
			for _, n := range rep.Notes {
				if strings.Contains(n, "panel.example.com/plex") && strings.Contains(n, tt.want) {
					noted = true
				}
			}
			if !noted {
				t.Fatalf("the unreachable Ingress is not reported with %q: %#v", tt.want, rep.Notes)
			}
		})
	}
}

func TestDiscoverIngressBackendPortByName(t *testing.T) {
	f := sourceInstall(t)
	f.object(t, "qbittorrent-web", `apiVersion: v1
kind: Service
metadata:
  name: qbittorrent-web
  namespace: media
spec:
  selector:
    app.kubernetes.io/name: qbittorrent
  ports:
    - name: web
      port: 8081
      targetPort: http
`)
	f.object(t, "ingress-panel", `apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: panel
  namespace: media
spec:
  rules:
    - host: panel.example.com
      http:
        paths:
          - path: /qbt
            pathType: Prefix
            backend:
              service:
                name: qbittorrent-web
                port:
                  name: web
`)
	p, _ := f.discover(t)
	var found bool
	for _, h := range p.Hosts {
		if h.Host == "panel.example.com" {
			found = true
			if h.App != "qbittorrent" {
				t.Fatalf("the rule maps %q, want qbittorrent", h.App)
			}
		}
	}
	if !found {
		t.Fatalf("an Ingress naming its backend port got no rule: %#v", p.Hosts)
	}
}

func TestDiscoverClusterIPRules(t *testing.T) {
	f := sourceInstall(t)
	f.object(t, "sonarr-address", `apiVersion: v1
kind: Service
metadata:
  name: sonarr-address
  namespace: media
spec:
  clusterIP: 10.96.0.14
  clusterIPs: [10.96.0.14]
  selector:
    app.kubernetes.io/name: sonarr
  ports:
    - port: 8989
      targetPort: 8989
`)
	p, _ := f.discover(t)
	want := plan.HostRule{
		Host: "10.96.0.14", Port: 8989, App: "sonarr",
		Why: "rewrite to sonarr: 10.96.0.14:8989 is sonarr-address.media's cluster address",
	}
	var found bool
	for _, h := range p.Hosts {
		if h.Host == "10.96.0.14" {
			found = true
			if !reflect.DeepEqual(h, want) {
				t.Fatalf("the cluster address rule:\n got %#v\nwant %#v", h, want)
			}
		}
	}
	if !found {
		t.Fatalf("a Service's cluster address got no rule: %#v", p.Hosts)
	}
	// A headless Service has no address of its own, so nothing names one.
	if strings.Contains(fmt.Sprint(p.Hosts), "None") {
		t.Fatalf("a headless Service became a rule: %#v", p.Hosts)
	}
	roundTrip(t, p)
}

func TestDiscoverPodIPIsAHint(t *testing.T) {
	f := sourceInstall(t)
	f.pod(t, "plex-0", map[string]string{"app.kubernetes.io/name": "plex"}, "10.244.0.56",
		&ownerRef{kind: "StatefulSet", name: "plex"})
	p, rep := f.discover(t)
	want := plan.HostRule{
		Host: "10.244.0.56", Port: 32400, App: "plex", Default: true,
		Why: "rewrite to plex: 10.244.0.56:32400 was its pod's address, which does not survive the move and may be another pod's by now",
	}
	var found bool
	for _, h := range p.Hosts {
		if h.Host == "10.244.0.56" {
			found = true
			if !reflect.DeepEqual(h, want) {
				t.Fatalf("the pod address rule:\n got %#v\nwant %#v", h, want)
			}
		}
	}
	if !found {
		t.Fatalf("a pod's address got no hint rule: %#v", p.Hosts)
	}
	if got := notesWithoutDefaults(t, rep); len(got) != 0 {
		t.Fatalf("a pod's address should need no note: %#v", got)
	}
	// The rule is a default with a reason, or the plan refuses it.
	roundTrip(t, p)
}

func TestDiscoverPodOwnedByTwoApps(t *testing.T) {
	f := newFixture(t)
	shared := map[string]string{"app": "media"}
	for _, spec := range []appSpec{
		{name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080, mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		}},
	} {
		f.app(t, spec)
	}
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n")
	for _, spec := range []appSpec{
		{name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989, podLabels: shared, mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		}},
		{name: "radarr", image: "lscr.io/linuxserver/radarr:5.20.1", port: 7878, podLabels: shared, mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/radarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		}},
	} {
		f.app(t, spec)
	}
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDB(t, "/library/media/TV"))
	f.bytes(t, "/srv/apps/radarr/radarr.db", arrDB(t, "/library/media/Movies"))
	f.pod(t, "arrs-0", shared, "10.244.0.60", &ownerRef{kind: "StatefulSet", name: "sonarr"})

	p, rep := f.discover(t)
	for _, h := range p.Hosts {
		if h.Host == "10.244.0.60" {
			t.Fatalf("a pod two apps select became a rule: %#v", h)
		}
	}
	var noted bool
	for _, n := range rep.Notes {
		if strings.Contains(n, "media/arrs-0") && strings.Contains(n, "radarr and sonarr") {
			noted = true
		}
	}
	if !noted {
		t.Fatalf("the ambiguous pod is not reported: %#v", rep.Notes)
	}
}

// dataSource is the smallest source discovery can plan: qBittorrent naming the
func dataSource(t *testing.T, mut func(name string, spec *appSpec)) *fixture {
	t.Helper()
	f := newFixture(t)
	qbt := appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	}
	arr := appSpec{
		name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	}
	if mut != nil {
		mut(qbt.name, &qbt)
		mut(arr.name, &arr)
	}
	f.app(t, qbt)
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	f.app(t, arr)
	f.file(t, "/srv/apps/sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDB(t, "/library/media/TV"))
	return f
}

func TestDiscoverDomainFromIngress(t *testing.T) {
	f := sourceInstall(t)
	f.ingress(t, "panel", "panel.example.com", "/qbittorrent", "qbittorrent")
	f.ingress(t, "arrs", "sonarr.example.com", "/", "sonarr")
	p, _ := f.discover(t)
	if p.Domain != "example.com" {
		t.Fatalf("domain = %q, want the Ingress hosts' common domain example.com", p.Domain)
	}
	roundTrip(t, p)
}

func TestDiscoverDomainNeedsADomain(t *testing.T) {
	f := sourceInstall(t)
	f.ingress(t, "panel", "panel.example.com", "/qbittorrent", "qbittorrent")
	p, _ := f.discover(t)
	if p.Domain != "panel.example.com" {
		t.Fatalf("domain = %q, want the one host the source serves", p.Domain)
	}
	roundTrip(t, p)

	// The same one host, with no domain in it: an internal name is not a name
	// a certificate can be issued for, so the plan names none and says so.
	f = sourceInstall(t)
	f.ingress(t, "panel", "media", "/qbittorrent", "qbittorrent")
	p, rep := f.discover(t)
	if p.Domain != "" {
		t.Fatalf("domain = %q, want none from a name that is not a domain", p.Domain)
	}
	var noted bool
	for _, n := range rep.Notes {
		if strings.Contains(n, "media, which is not a DNS name box can serve") {
			noted = true
		}
	}
	if !noted {
		t.Fatalf("the missing domain default is not reported: %#v", rep.Notes)
	}
}

func TestDiscoverDomainNoSharedName(t *testing.T) {
	f := sourceInstall(t)
	f.ingress(t, "panel", "panel.example.com", "/qbittorrent", "qbittorrent")
	f.ingress(t, "arrs", "sonarr.example.net", "/", "sonarr")
	p, rep := f.discover(t)
	if p.Domain != "" {
		t.Fatalf("domain = %q, want none from hosts that share only a TLD", p.Domain)
	}
	var noted bool
	for _, n := range rep.Notes {
		if strings.Contains(n, "sonarr.example.net, which share no domain") {
			noted = true
		}
	}
	if !noted {
		t.Fatalf("the missing domain default is not reported: %#v", rep.Notes)
	}
}

func TestDomainFrom(t *testing.T) {
	tests := []struct {
		name  string
		hosts []string
		want  string
	}{
		{"one app host per app", []string{"panel.example.com", "sonarr.example.com"}, "example.com"},
		{"a host and the apex", []string{"example.com", "panel.example.com"}, "example.com"},
		{"nothing shared but the top level", []string{"a.example.com", "b.example.net"}, ""},
		{"one host is the domain", []string{"panel.example.com"}, "panel.example.com"},
		{"one apex is the domain", []string{"example.com"}, "example.com"},
		{"a wildcard names its domain", []string{"*.example.com"}, "example.com"},
		{"a wildcard beside a host", []string{"*.example.com", "panel.example.com"}, "example.com"},
		{"no host at all", nil, ""},
		{"the same host twice is one name", []string{"panel.example.com", "panel.example.com"}, "panel.example.com"},
		{"a trailing dot and case", []string{"Panel.Example.COM.", "sonarr.example.com"}, "example.com"},
		{"one name that is not a domain", []string{"media"}, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := domainFrom(tt.hosts); got != tt.want {
				t.Fatalf("domainFrom(%v) = %q, want %q", tt.hosts, got, tt.want)
			}
		})
	}
}

func TestDiscoverSourceHostAndOwner(t *testing.T) {
	image := func(name string, spec *appSpec) {
		spec.env = map[string]string{"PUID": "1000", "PGID": "1001"}
	}
	f := dataSource(t, image)
	f.node(t, "media-host")
	p, _ := f.discover(t)
	if p.Source == nil {
		t.Fatal("no source block")
	}
	if p.Source.Host != "media-host" {
		t.Errorf("source.host = %q, want the single node's name", p.Source.Host)
	}
	if p.Source.Owner == nil || *p.Source.Owner != (plan.Owner{UID: 1000, GID: 1001}) {
		t.Errorf("source.owner = %#v, want 1000:1001", p.Source.Owner)
	}
	roundTrip(t, p)
}

func TestDiscoverOwnerFromSecurityContext(t *testing.T) {
	f := dataSource(t, func(name string, spec *appSpec) {
		spec.user = &podUser{uid: 1002, gid: 1003}
		spec.env = map[string]string{"PUID": "0", "PGID": "0"}
	})
	f.node(t, "media-host")
	p, _ := f.discover(t)
	if p.Source.Owner == nil || *p.Source.Owner != (plan.Owner{UID: 1002, GID: 1003}) {
		t.Fatalf("source.owner = %#v, want the securityContext's 1002:1003", p.Source.Owner)
	}
}

func TestDiscoverOwnerNeedsEveryAppToAgree(t *testing.T) {
	tests := []struct {
		name string
		mut  func(name string, spec *appSpec)
		want string
	}{
		{
			name: "two apps, two accounts",
			mut: func(name string, spec *appSpec) {
				if name == "qbittorrent" {
					spec.env = map[string]string{"PUID": "1000", "PGID": "1001"}
					return
				}
				spec.env = map[string]string{"PUID": "2000", "PGID": "2001"}
			},
			want: "qbittorrent as 1000:1001, sonarr as 2000:2001",
		},
		{
			name: "one app says nothing",
			mut: func(name string, spec *appSpec) {
				if name == "qbittorrent" {
					spec.env = map[string]string{"PUID": "1000", "PGID": "1001"}
				}
			},
			want: "sonarr's pod names no uid:gid",
		},
		{
			name: "root, which box does not run",
			mut: func(name string, spec *appSpec) {
				spec.env = map[string]string{"PUID": "0", "PGID": "0"}
			},
			want: "runs as root",
		},
		{
			name: "root's group, which box does not run as",
			mut: func(name string, spec *appSpec) {
				spec.env = map[string]string{"PUID": "1000", "PGID": "0"}
			},
			want: "runs with gid 0 (root)",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			f := dataSource(t, tt.mut)
			p, rep := f.discover(t)
			if p.Source.Owner != nil {
				t.Fatalf("source.owner = %#v, want none", p.Source.Owner)
			}
			var noted bool
			for _, n := range rep.Notes {
				if strings.Contains(n, tt.want) {
					noted = true
				}
			}
			if !noted {
				t.Fatalf("no note says %q: %#v", tt.want, rep.Notes)
			}
		})
	}
}

func TestDiscoverSourceHostNeedsOneNode(t *testing.T) {
	f := dataSource(t, nil)
	f.node(t, "node-a")
	f.node(t, "node-b")
	p, rep := f.discover(t)
	if p.Source.Host != "" {
		t.Fatalf("source.host = %q, want none on a two-node source", p.Source.Host)
	}
	var noted bool
	for _, n := range rep.Notes {
		if strings.Contains(n, "runs on 2 nodes (node-a, node-b)") {
			noted = true
		}
	}
	if !noted {
		t.Fatalf("the missing source host is not reported: %#v", rep.Notes)
	}
}

func TestDiscoverMapsOnlyBlessedImageVariants(t *testing.T) {
	lt21 := qbittorrentImage(t, "lt2.1")
	f := dataSource(t, func(name string, spec *appSpec) {
		switch name {
		case "qbittorrent":
			// One of the project's own builds: six of the chart's variants are
			// this one repository, and the tag says which.
			spec.image = chartRef(lt21)
		case "sonarr":
			// The chart's only sonarr variant, one tag older than its pin.
			spec.image = "ghcr.io/home-operations/sonarr:4.0.14"
		}
	})
	f.variants = chartVariants(t)
	p, rep := f.discover(t)
	if got := p.Apps["qbittorrent"].Variant; got != "lt2.1" {
		t.Errorf("qbittorrent variant = %q, want the build it ran, lt2.1", got)
	}
	if got := p.Apps["sonarr"].Variant; got != "default" {
		t.Errorf("sonarr variant = %q, want the chart's only one", got)
	}
	if got := notesWithoutDefaults(t, rep); len(got) != 0 {
		t.Fatalf("a blessed image needs no note: %#v", got)
	}
	roundTrip(t, p)

	// The linuxserver image is none of the chart's: the plan carries no variant
	// and the note says what to set and what box would accept.
	other := dataSource(t, func(name string, spec *appSpec) {
		if name == "sonarr" {
			spec.image = "lscr.io/linuxserver/sonarr:4.0.14"
		}
	})
	other.variants = chartVariants(t)
	p, rep = other.discover(t)
	if got := p.Apps["sonarr"].Variant; got != "" {
		t.Fatalf("an unblessed image mapped to %q, want no variant", got)
	}
	var note string
	for _, n := range rep.Notes {
		if strings.Contains(n, "apps.sonarr.image.variant") {
			note = n
		}
	}
	if !strings.Contains(note, "lscr.io/linuxserver/sonarr:4.0.14") || !strings.Contains(note, "default (ghcr.io/home-operations/sonarr:") {
		t.Fatalf("the note does not name the image and the blessed list: %q", note)
	}
}

func TestDiscoverRefusesToGuessAVariant(t *testing.T) {
	f := dataSource(t, func(name string, spec *appSpec) {
		if name == "qbittorrent" {
			spec.image = "ghcr.io/swizzin/qbittorrent:9.9.9-nothing"
		}
	})
	f.variants = chartVariants(t)
	p, rep := f.discover(t)
	if got := p.Apps["qbittorrent"].Variant; got != "" {
		t.Fatalf("an image none of the variants pins mapped to %q", got)
	}
	// The note says what is true: the variants do have tags, and none of them
	// is the one the source ran.
	var note string
	for _, n := range rep.Notes {
		if strings.Contains(n, "apps.qbittorrent.image.variant") {
			note = n
		}
	}
	if !strings.Contains(note, "no blessed variant for that repository has its tag or digest") {
		t.Fatalf("the unmatched image is not reported as unmatched: %q", note)
	}
	if strings.Contains(note, "no tag or digest to tell them apart") {
		t.Errorf("the note still says the variants have no tags, and they do: %q", note)
	}
	for _, image := range chartVariantsOf(t, "qbittorrent") {
		if !strings.Contains(note, image.Tag) {
			t.Errorf("the note does not name the tag %s it compared: %q", image.Tag, note)
		}
	}
}

func TestDiscoverMapsAPatchReleaseTagOntoItsVariant(t *testing.T) {
	tests := []struct {
		variant string
		image   string
		want    string
	}{
		{variant: "lt1.2", want: "lt1.2"},
		{variant: "lt1.2-10g", want: "lt1.2-10g"},
		{variant: "lt2.1", want: "lt2.1"},
		{variant: "lt2.1-10g", want: "lt2.1-10g"},
		// A build the chart does not carry, in the same spelling: the
		// libtorrent line folds, the profile does not, so nothing maps.
		{image: "ghcr.io/swizzin/qbittorrent:5.3.1-lt1.2.20-20g", want: ""},
	}
	for _, tt := range tests {
		image := tt.image
		if tt.variant != "" {
			image = libtorrentPatchTag(t, qbittorrentImage(t, tt.variant).Tag)
		}
		f := dataSource(t, func(name string, spec *appSpec) {
			if name == "qbittorrent" {
				spec.image = image
			}
		})
		f.variants = chartVariants(t)
		p, rep := f.discover(t)
		if got := p.Apps["qbittorrent"].Variant; got != tt.want {
			t.Errorf("%s mapped to variant %q, want %q", image, got, tt.want)
			continue
		}
		if tt.want != "" {
			for _, n := range rep.Notes {
				if strings.Contains(n, "apps.qbittorrent.image.variant") {
					t.Errorf("%s is a blessed variant, and the note says it is not: %q", image, n)
				}
			}
			continue
		}
		var note string
		for _, n := range rep.Notes {
			if strings.Contains(n, "apps.qbittorrent.image.variant") {
				note = n
			}
		}
		if !strings.Contains(note, "no blessed variant for that repository has its tag or digest") ||
			!strings.Contains(note, qbittorrentImage(t, "lt1.2-10g").Tag) {
			t.Errorf("%s has no variant, and the note does not say so and name the tags compared: %q", image, note)
		}
	}
}

func libtorrentPatchTag(t *testing.T, tag string) string {
	t.Helper()
	i := strings.Index(tag, "-lt")
	if i < 0 {
		t.Fatalf("%q names no libtorrent line", tag)
	}
	rest := tag[i+3:]
	end := 0
	for end < len(rest) && (rest[end] == '.' || (rest[end] >= '0' && rest[end] <= '9')) {
		end++
	}
	if parts := strings.Split(rest[:end], "."); len(parts) != 2 {
		t.Fatalf("%q does not name a libtorrent line of major.minor", tag)
	}
	return "ghcr.io/swizzin/qbittorrent:" + tag[:i+3] + rest[:end] + ".20" + rest[end:]
}

func TestDiscoverMapsTheVariantATagNames(t *testing.T) {
	lt21 := qbittorrentImage(t, "lt2.1")
	tests := []struct {
		why   string
		image string
		want  string
		note  string
	}{
		{
			why:   "an older qBittorrent of a build the chart ships",
			image: olderQbittorrent(t, "lt2.1", "4.6.0"),
			want:  "lt2.1",
			note:  "the chart's qBittorrent version runs",
		},
		{
			why:   "a retired build the chart no longer ships",
			image: "ghcr.io/swizzin/qbittorrent:5.3.1-lt2.1-10g-znver3",
			want:  "",
		},
		{
			why:   "a build profile the chart does not ship",
			image: "ghcr.io/swizzin/qbittorrent:5.3.0-lt1.2-20g",
			want:  "",
		},
		{
			why:   "a build name with no qBittorrent version in front",
			image: "ghcr.io/swizzin/qbittorrent:lt1.2",
			want:  "",
		},
		{
			why:   "a digest the chart blesses, which wins over the tag's name",
			image: lt21.Repository + ":5.3.0-lt1.2@" + lt21.Digest,
			want:  "lt2.1",
		},
	}
	for _, tt := range tests {
		f := dataSource(t, func(name string, spec *appSpec) {
			if name == "qbittorrent" {
				spec.image = tt.image
			}
		})
		f.variants = chartVariants(t)
		p, rep := f.discover(t)
		if got := p.Apps["qbittorrent"].Variant; got != tt.want {
			t.Errorf("%s: %s mapped to variant %q, want %q", tt.why, tt.image, got, tt.want)
			continue
		}
		if tt.note != "" {
			var noted bool
			for _, n := range rep.Notes {
				if strings.Contains(n, tt.note) {
					noted = true
				}
			}
			if !noted {
				t.Errorf("%s: %s: no note says %q: %#v", tt.why, tt.image, tt.note, rep.Notes)
			}
		}
		if tt.want != "" {
			for _, n := range rep.Notes {
				if strings.Contains(n, "apps.qbittorrent.image.variant") {
					t.Errorf("%s: %s is a blessed variant, and the note says it is not: %q", tt.why, tt.image, n)
				}
			}
		}
	}
}

func olderQbittorrent(t *testing.T, variant, version string) string {
	t.Helper()
	image := qbittorrentImage(t, variant)
	i := strings.IndexByte(image.Tag, '-')
	if i < 0 {
		t.Fatalf("the chart's %s tag %q names no build", variant, image.Tag)
	}
	return image.Repository + ":" + version + image.Tag[i:]
}

func TestLibtorrentVariantNamesABuild(t *testing.T) {
	tests := []struct{ tag, want string }{
		{"5.3.1-lt1.2", "lt1.2"},
		{"5.3.1-lt1.2-10g", "lt1.2-10g"},
		{"5.3.0-lt1.2.20-10g", "lt1.2-10g"},
		{"5.3.0-lt1.2.20", "lt1.2"},
		{"5.3.0-lt2.1.2", "lt2.1"},
		{"5.3.1-lt1.2-10g-znver3", "lt1.2-10g-znver3"},
		{"5.3.0-lt1.2-10g-znver3-mimalloc", "lt1.2-10g-znver3-mimalloc"},
		{"5.3.0-lt2.1-10g-znver3-mimalloc", "lt2.1-10g-znver3-mimalloc"},
		{"5.3.1", ""},
		{"5.3.1-", ""},
		{"lt1.2", ""},
		{"latest", ""},
		{"", ""},
	}
	for _, tt := range tests {
		if got := libtorrentVariant(tt.tag); got != tt.want {
			t.Errorf("libtorrentVariant(%q) = %q, want %q", tt.tag, got, tt.want)
		}
	}
}

func TestLibtorrentLineFoldsAPatchRelease(t *testing.T) {
	tests := []struct {
		name, want string
		ok         bool
	}{
		{"lt1.2.20-10g", "lt1.2-10g", true},
		{"lt1.2.20", "lt1.2", true},
		{"lt2.1.2", "lt2.1", true},
		{"lt1.2", "", false},
		{"lt1.2-10g", "", false},
		{"lt1.2.x", "", false},
		{"lt1.2.20.30-10g", "", false},
		{"1.2.20", "", false},
		{"", "", false},
	}
	for _, tt := range tests {
		got, ok := libtorrentLine(tt.name)
		if ok != tt.ok || got != tt.want {
			t.Errorf("libtorrentLine(%q) = %q, %v; want %q, %v", tt.name, got, ok, tt.want, tt.ok)
		}
	}
}

func TestSplitImageRef(t *testing.T) {
	tests := []struct {
		image, repo, tag, digest string
	}{
		{"ghcr.io/swizzin/qbittorrent:5.3.0-lt2.1", "ghcr.io/swizzin/qbittorrent", "5.3.0-lt2.1", ""},
		{"ghcr.io/swizzin/qbittorrent@sha256:abc", "ghcr.io/swizzin/qbittorrent", "", "sha256:abc"},
		{"ghcr.io/swizzin/qbittorrent:5.3.0@sha256:abc", "ghcr.io/swizzin/qbittorrent", "5.3.0", "sha256:abc"},
		{"registry.example.com:5000/sonarr", "registry.example.com:5000/sonarr", "", ""},
		{"registry.example.com:5000/sonarr:4.0", "registry.example.com:5000/sonarr", "4.0", ""},
	}
	for _, tt := range tests {
		repo, tag, digest := splitImageRef(tt.image)
		if repo != tt.repo || tag != tt.tag || digest != tt.digest {
			t.Errorf("splitImageRef(%q) = %q, %q, %q; want %q, %q, %q",
				tt.image, repo, tag, digest, tt.repo, tt.tag, tt.digest)
		}
	}
}

func TestDiscoverPlanForASourceWithEveryDefault(t *testing.T) {
	f := newFixture(t)
	account := map[string]string{"PUID": "1000", "PGID": "1000"}
	f.app(t, appSpec{
		kind: "DaemonSet", name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080, env: account,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	f.app(t, appSpec{
		name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989, env: account,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.file(t, "/srv/apps/sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDB(t, "/library/media/TV"))
	f.app(t, appSpec{
		kind: "Pod", name: "prowlarr", image: "lscr.io/linuxserver/prowlarr:2.3.0", port: 9696, env: account, podIP: "10.244.0.21",
		mounts: []mount{{volume: "config", path: "/config", host: "/srv/apps/prowlarr"}},
	})
	f.file(t, "/srv/apps/prowlarr/config.xml", "<Config><Port>9696</Port></Config>\n")
	f.app(t, appSpec{
		name: "plex", image: "linuxserver/plex:1.41.5", port: 32400, env: account,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/plex"},
			{volume: "media", path: "/media", host: "/srv/library/media"},
		},
		emptyDirs: []mount{{volume: "transcode", path: "/transcode"}},
	})
	// Plex's pod, which is where a stored pod address comes from.
	f.pod(t, "plex-0", map[string]string{"app.kubernetes.io/name": "plex"}, "10.244.0.56",
		&ownerRef{kind: "StatefulSet", name: "plex"})
	f.service(t, "qbittorrent", "media", "qbittorrent")
	f.service(t, "sonarr", "media", "sonarr")
	f.ingress(t, "panel", "panel.example.com", "/qbittorrent", "qbittorrent")
	f.ingress(t, "arrs", "sonarr.example.com", "/", "sonarr")
	f.node(t, "media-host")
	f.variants = chartVariants(t)

	p, rep := f.discover(t)

	if p.Domain != "example.com" {
		t.Errorf("domain = %q, want example.com", p.Domain)
	}
	if p.Source.Host != "media-host" || p.Source.Owner == nil || *p.Source.Owner != (plan.Owner{UID: 1000, GID: 1000}) {
		t.Errorf("source = %+v, want media-host and 1000:1000", p.Source)
	}
	if got := p.Apps["sonarr"].Variant; got != "" {
		t.Errorf("sonarr variant = %q, want none: its image is not one of the chart's", got)
	}
	wantRules := map[string]plan.HostRule{
		"panel.example.com": {Host: "panel.example.com", App: "qbittorrent", Why: "rewrite to qbittorrent: panel.example.com/qbittorrent is its Ingress path"},
		"10.244.0.56": {Host: "10.244.0.56", Port: 32400, App: "plex", Default: true,
			Why: "rewrite to plex: 10.244.0.56:32400 was its pod's address, which does not survive the move and may be another pod's by now"},
	}
	for _, rule := range p.Hosts {
		want, ok := wantRules[rule.Host]
		if !ok {
			continue
		}
		if !reflect.DeepEqual(rule, want) {
			t.Errorf("rule for %s:\\n got %#v\\nwant %#v", rule.Host, rule, want)
		}
		delete(wantRules, rule.Host)
	}
	if len(wantRules) != 0 {
		t.Fatalf("the plan is missing rules for %v", wantRules)
	}
	var noted bool
	for _, n := range rep.Notes {
		if strings.Contains(n, "apps.sonarr.image.variant") {
			noted = true
		}
	}
	if !noted {
		t.Fatalf("the unblessed image is not reported: %#v", rep.Notes)
	}
	roundTrip(t, p)
	t.Logf("plan.yaml:\n%s", planYAML(t, p))
}
