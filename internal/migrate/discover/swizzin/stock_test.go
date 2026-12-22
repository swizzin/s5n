package swizzin

import (
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/migrate/discover"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
	"github.com/swizzin/s5n/internal/safefs"
	"github.com/swizzin/s5n/internal/seedpath"
)

const stockHome = "/home/alice"

type stockApp struct {
	lock     string
	catalog  string
	build    func(f *fixture)
	stored   []string
	settings []string
}

func (f *fixture) enabled(name, instance, body string) {
	f.t.Helper()
	f.unit(name, body)
	link := name
	if instance != "" {
		link = strings.Replace(name, "@.", "@"+instance+".", 1)
	}
	f.mkdir("/etc/systemd/system/multi-user.target.wants")
	if err := os.Symlink("../"+name, f.path("/etc/systemd/system/multi-user.target.wants/"+link)); err != nil {
		f.t.Fatal(err)
	}
	f.unitState(link, "inactive")
}

func (f *fixture) dirs(rel ...string) {
	for _, d := range rel {
		f.mkdir(path.Join(stockHome, d))
		f.write(path.Join(stockHome, d, "file.bin"), "data")
	}
}

func (f *fixture) home(rel, body string) { f.write(path.Join(stockHome, rel), body) }

func (f *fixture) nginxApp(name, body string) { f.write("/etc/nginx/apps/"+name+".conf", body) }

func (f *fixture) upstream(app string, port int) {
	f.write("/etc/nginx/conf.d/alice."+app+".conf", fmt.Sprintf("upstream alice.%s {\n  server 127.0.0.1:%d;\n}\n", app, port))
}

func (f *fixture) proxy(name, location, target string) {
	f.nginxApp(name, "location "+location+" {\n  proxy_pass "+target+";\n}\n")
}

func (f *fixture) systemUser(name string, uid int, home string) {
	f.t.Helper()
	p := f.path("/etc/passwd")
	raw, err := os.ReadFile(p)
	if err != nil {
		f.t.Fatal(err)
	}
	if strings.Contains(string(raw), "\n"+name+":") {
		return
	}
	f.write("/etc/passwd", string(raw)+fmt.Sprintf("%s:x:%d:%d::%s:/usr/sbin/nologin\n", name, uid, uid, home))
}

func (f *fixture) swizdb(key, value string) { f.write("/var/lib/swizzin/db/"+key, value+"\n") }

func arrXML(port int, base, branch string) string {
	return fmt.Sprintf("<Config>\n<LogLevel>info</LogLevel>\n<UpdateMechanism>BuiltIn</UpdateMechanism>\n<BindAddress>127.0.0.1</BindAddress>\n<Port>%d</Port>\n<SslPort>9898</SslPort>\n<EnableSsl>False</EnableSsl>\n<LaunchBrowser>False</LaunchBrowser>\n<ApiKey>0123456789abcdef</ApiKey>\n<AuthenticationMethod>None</AuthenticationMethod>\n<UrlBase>%s</UrlBase>\n<Branch>%s</Branch>\n</Config>\n", port, base, branch)
}

var arrTables = []string{
	`CREATE TABLE Applications (Id INTEGER PRIMARY KEY, Name TEXT, SyncLevel INTEGER, Implementation TEXT, Settings TEXT)`,
	`CREATE TABLE Series (Id INTEGER PRIMARY KEY, Path TEXT)`,
	`CREATE TABLE Movies (Id INTEGER PRIMARY KEY, Path TEXT)`,
	`CREATE TABLE Collections (Id INTEGER PRIMARY KEY, RootFolderPath TEXT)`,
	`CREATE TABLE Artists (Id INTEGER PRIMARY KEY, Path TEXT)`,
	`CREATE TABLE Albums (Id INTEGER PRIMARY KEY, Title TEXT)`,
	`CREATE TABLE TrackFiles (Id INTEGER PRIMARY KEY, Path TEXT, AlbumId INTEGER)`,
	`CREATE TABLE ImportLists (Id INTEGER PRIMARY KEY, Name TEXT, EnableAutomaticAdd INTEGER, Implementation TEXT, Settings TEXT, RootFolderPath TEXT)`,
	`CREATE TABLE RemotePathMappings (Id INTEGER PRIMARY KEY, Host TEXT, RemotePath TEXT, LocalPath TEXT)`,
	`CREATE TABLE DownloadClients (Id INTEGER PRIMARY KEY, Name TEXT, Enable INTEGER, Implementation TEXT, Settings TEXT)`,
	`CREATE TABLE Notifications (Id INTEGER PRIMARY KEY, Name TEXT, Implementation TEXT, Settings TEXT)`,
	`CREATE TABLE Config (Id INTEGER PRIMARY KEY, Key TEXT, Value TEXT)`,
	`CREATE TABLE Commands (Id INTEGER PRIMARY KEY, Name TEXT, Status INTEGER, Body TEXT)`,
	`CREATE TABLE History (Id INTEGER PRIMARY KEY, SourceTitle TEXT, Data TEXT)`,
	`CREATE TABLE DownloadHistory (Id INTEGER PRIMARY KEY, SourceTitle TEXT, Data TEXT)`,
}

func (f *fixture) realDB(from, logical string, stmts ...string) {
	f.t.Helper()
	raw, err := os.ReadFile(from)
	if err != nil {
		f.t.Fatal(err)
	}
	f.write(logical, string(raw))
	f.sqlite(logical, stmts...)
}

func (f *fixture) arr(lock, app string, port int, branch, root string) {
	f.lock(lock)
	f.home(".config/"+app+"/config.xml", arrXML(port, lock, branch))
	f.sqlite(stockHome+"/.config/"+app+"/"+lock+".db",
		`CREATE TABLE "RootFolders" ("Id" INTEGER PRIMARY KEY, "Path" TEXT NOT NULL)`,
		`INSERT INTO "RootFolders" ("Path") VALUES ('`+stockHome+"/"+root+`')`)
	f.sqlite(stockHome+"/.config/"+app+"/"+lock+".db", arrTables...)
	table := map[string]string{"sonarr": "Series", "radarr": "Movies", "lidarr": "Artists"}[lock]
	f.sqlite(stockHome+"/.config/"+app+"/"+lock+".db", `INSERT INTO `+table+` (Path) VALUES ('`+stockHome+"/"+root+`/Title')`)
	f.dirs(root)
	f.enabled(lock+".service", "", "[Service]\nUser=alice\nGroup=alice\nType=simple\nExecStart=/opt/"+app+"/"+app+" -nobrowser -data="+stockHome+"/.config/"+app+"\n")
	f.proxy(lock, "/"+lock, fmt.Sprintf("http://127.0.0.1:%d", port))
}

func (f *fixture) template(app, exec string) {
	f.enabled(app+"@.service", "alice", "[Service]\nUser=%i\nExecStart="+exec+"\n")
}

var stockApps = []stockApp{
	{
		lock: "qbittorrent", catalog: "qbittorrent",
		// https://github.com/swizzin/swizzin/blob/1bb1321/sources/functions/qbittorrent qbittorrent_user_config, qbittorrent_service
		build: func(f *fixture) {
			f.lock("qbittorrent")
			f.home(".config/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DisableAutoTMMByDefault=false\n\n[Preferences]\nDownloads\\SavePath=/home/alice/torrents/qbittorrent/\nWebUI\\Address=127.0.0.1\nWebUI\\Port=10512\nWebUI\\Username=alice\n")
			f.home(".local/share/qBittorrent/BT_backup/.keep", "")
			f.dirs("torrents/qbittorrent")
			f.template("qbittorrent", "/usr/bin/qbittorrent-nox")
			f.proxy("qbittorrent", "/qbittorrent/", "http://$remote_user.qbittorrent")
			f.upstream("qbittorrent", 10512)
		},
		stored:   []string{"torrents/qbittorrent", ".local/share/qBittorrent/BT_backup"},
		settings: []string{".config/qBittorrent", ".local/share/qBittorrent"},
	},
	{
		lock: "transmission", catalog: "transmission",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/transmission.sh _mkdir_transmission, _mkconf_transmission
		build: func(f *fixture) {
			f.lock("transmission")
			f.home(".config/transmission-daemon/settings.json", `{"download-dir":"/home/alice/transmission/downloads","incomplete-dir":"/home/alice/transmission/incomplete","incomplete-dir-enabled":false,"rpc-bind-address":"127.0.0.1","rpc-port":9091,"rpc-url":"/transmission/","watch-dir":"/home/alice/transmission/watch","watch-dir-enabled":true}`+"\n")
			for _, d := range []string{"blocklists", "resume", "torrents"} {
				f.mkdir(stockHome + "/.config/transmission-daemon/" + d)
			}
			f.dirs("transmission/downloads", "transmission/watch")
			f.template("transmission", "/usr/bin/transmission-daemon -f --log-error")
			f.proxy("transmission", "/transmission/", "http://$remote_user.transmission")
			f.upstream("transmission", 9091)
		},
		stored:   []string{"transmission/downloads", "transmission/watch"},
		settings: []string{".config/transmission-daemon"},
	},
	{
		lock: "rtorrent", catalog: "rtorrent",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/rtorrent.sh _rconf; sources/functions/rutorrent rutorrent_user_config
		build: func(f *fixture) {
			f.lock("rtorrent")
			f.lock("rutorrent")
			f.home(".rtorrent.rc", "directory.default.set = /home/alice/torrents/rtorrent\nnetwork.port_range.set = 30000-30010\nnetwork.scgi.open_local = /var/run/alice/.rtorrent.sock\nschedule = watch_directory,5,5,load.start=/home/alice/rwatch/*.torrent\nsession.path.set = /home/alice/.sessions/\nexecute = {sh,-c,/usr/bin/php /srv/rutorrent/php/initplugins.php alice &}\n")
			f.mkdir(stockHome + "/.sessions")
			f.dirs("torrents/rtorrent", "rwatch")
			f.write("/srv/rutorrent/share/users/alice/settings/rtorrent.dat", `a:1:{s:3:"dir";s:29:"/home/alice/torrents/rtorrent";}`)
			f.write("/srv/rutorrent/conf/users/alice/config.php", "<?php\n$topDirectory = '/home/alice';\n$scgi_host = \"unix:///var/run/alice/.rtorrent.sock\";\n?>\n")
			f.template("rtorrent", "/usr/bin/screen -d -m -fa -S rtorrent /usr/bin/rtorrent")
			f.nginxApp("rutorrent", "location /rutorrent {\n  alias /srv/rutorrent;\n}\n")
		},
		stored:   []string{"torrents/rtorrent", "rwatch", ".sessions"},
		settings: []string{".rtorrent.rc", ".sessions"},
	},
	{
		lock: "deluge", catalog: "deluge",
		// https://github.com/swizzin/swizzin/blob/1bb1321/sources/functions/deluge _dconf, _dservice; scripts/nginx/deluge.sh
		build: func(f *fixture) {
			f.lock("deluge")
			f.home(".config/deluge/core.conf", "{\n\"file\": 1,\n\"format\": 1\n}{\n\"move_completed_path\": \"/home/alice/Downloads\",\n\"daemon_port\": 20100,\n\"torrentfiles_location\": \"/home/alice/dwatch\",\n\"download_location\": \"/home/alice/torrents/deluge\",\n\"move_completed\": false,\n\"autoadd_enable\": false,\n\"autoadd_location\": \"/home/alice/dwatch/\",\n\"plugins_location\": \"/home/alice/.config/deluge/plugins\"\n}\n")
			f.home(".config/deluge/web.conf", "{\n\"file\": 1,\n\"format\": 1\n}{\n\"port\": 10022,\n\"https\": false,\n\"base\": \"/\",\n\"interface\": \"127.0.0.1\"\n}\n")
			f.home(".config/deluge/auth", "localclient:x:10\n")
			f.mkdir(stockHome + "/.config/deluge/plugins")
			f.dirs("torrents/deluge", "dwatch")
			f.template("deluged", "/usr/bin/deluged -d")
			f.template("deluge-web", "/usr/bin/deluge-web")
			f.proxy("deluge", "/deluge/", "http://$remote_user.deluge")
			f.upstream("deluge", 10022)
		},
		stored:   []string{"torrents/deluge", "dwatch"},
		settings: []string{".config/deluge"},
	},
	{
		lock: "sabnzbd", catalog: "sabnzbd",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/sabnzbd.sh; scripts/nginx/sabnzbd.sh
		build: func(f *fixture) {
			f.lock("sabnzbd")
			f.home(".config/sabnzbd/sabnzbd.ini", "[misc]\nhost_whitelist = box.example, box\nhost = 127.0.0.1\nport = 65080\ndownload_dir = ~/Downloads/incomplete\ncomplete_dir = ~/Downloads/complete\nurl_base = \"/sabnzbd\"\nusername = \"alice\"\n")
			f.dirs("Downloads/complete", "Downloads/incomplete")
			f.enabled("sabnzbd.service", "", "[Service]\nUser=alice\nExecStart=/opt/.venv/sabnzbd/bin/python /opt/sabnzbd/SABnzbd.py --config-file /home/alice/.config/sabnzbd/sabnzbd.ini --logging 1\n")
			f.proxy("sabnzbd", "/sabnzbd", "http://127.0.0.1:65080/sabnzbd")
		},
		stored:   []string{"Downloads/complete", "Downloads/incomplete"},
		settings: []string{".config/sabnzbd"},
	},
	{
		lock: "nzbget", catalog: "nzbget",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/nzbget.sh _install; https://github.com/nzbgetcom/nzbget/blob/develop/linux/installer.sh
		build: func(f *fixture) {
			f.lock("nzbget")
			f.home("nzbget/nzbget.conf", "MainDir=${AppDir}/downloads\nDestDir=${MainDir}/completed\nInterDir=${MainDir}/intermediate\nNzbDir=${MainDir}/nzb\nQueueDir=${MainDir}/queue\nTempDir=${MainDir}/tmp\nScriptDir=${AppDir}/scripts\nWebDir=${AppDir}/webui\nLogFile=${MainDir}/nzbget.log\nControlIP=127.0.0.1\nControlPort=6543\nControlUsername=\nControlPassword=\nSecureControl=no\nSecurePort=6544\nSecureCert=/home/alice/.ssl/alice-self-signed.crt\nSecureKey=/home/alice/.ssl/alice-self-signed.key\n")
			f.home("nzbget/nzbget", "binary")
			f.mkdir(stockHome + "/nzbget/scripts")
			f.dirs("nzbget/downloads/completed", "nzbget/downloads/intermediate", "nzbget/downloads/queue")
			f.template("nzbget", `/bin/sh -c "/home/%i/nzbget/nzbget -D"`)
			f.proxy("nzbget", "/nzbget/", "http://$remote_user.nzbget")
			f.upstream("nzbget", 6543)
		},
		stored:   []string{"nzbget/downloads/completed", "nzbget/downloads/intermediate", "nzbget/downloads/queue"},
		settings: []string{"nzbget/nzbget.conf", "nzbget/scripts"},
	},
	{
		lock: "autobrr", catalog: "autobrr",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/autobrr.sh _add_users, _systemd
		build: func(f *fixture) {
			f.lock("autobrr")
			f.home(".config/autobrr/config.toml", "host = \"127.0.0.1\"\nport = 10123\nbaseUrl = \"/autobrr/\"\nlogPath = \"/home/alice/.config/autobrr/logs/autobrr.log\"\nsessionSecret = \"abc\"\n")
			f.home(".config/autobrr/autobrr.db", "")
			f.template("autobrr", "/usr/bin/autobrr --config=/home/%i/.config/autobrr/")
			f.proxy("autobrr", "/autobrr/", "http://$remote_user.autobrr")
			f.upstream("autobrr", 10123)
		},
		settings: []string{".config/autobrr"},
	},
	{
		lock: "qui", catalog: "qui",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/qui.sh _add_users, _systemd
		build: func(f *fixture) {
			f.lock("qui")
			f.home(".config/qui/config.toml", "host = \"127.0.0.1\"\nport = 10301\nbaseUrl = \"/qui/\"\nlevel = \"INFO\"\nsessionSecret = \"abc\"\n")
			f.home(".config/qui/qui.db", "")
			f.template("qui", "/usr/bin/qui serve --config-dir=/home/%i/.config/qui/")
			f.proxy("qui", "/qui/", "http://$remote_user.qui")
			f.upstream("qui", 10301)
		},
		settings: []string{".config/qui"},
	},
	{
		lock: "flood", catalog: "flood",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/flood.sh _flood_port, _systemd; scripts/nginx/flood.sh
		build: func(f *fixture) {
			f.lock("flood")
			f.home(".config/flood/env", "FLOOD_PORT=3311\n")
			f.template("flood", "/usr/bin/env flood -p ${FLOOD_PORT} -d /home/%I/.config/flood --allowedpath=/home/%I --host=127.0.0.1 --baseuri=/flood")
			f.proxy("flood", "/flood", "http://$remote_user.flood")
			f.upstream("flood", 3311)
		},
		settings: []string{".config/flood"},
	},
	{
		lock: "netronome", catalog: "netronome",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/netronome.sh _add_users, _systemd
		build: func(f *fixture) {
			f.lock("netronome")
			f.home(".config/netronome/config.toml", "[database]\ntype = \"sqlite\"\npath = \"netronome.db\"\n\n[server]\nhost = \"127.0.0.1\"\nport = 10077\nbase_url = \"/netronome\"\n")
			f.home(".config/netronome/netronome.db", "")
			f.template("netronome", "/usr/bin/netronome --config=/home/%i/.config/netronome/config.toml serve")
			f.proxy("netronome", "/netronome/", "http://$remote_user.netronome")
			f.upstream("netronome", 10077)
		},
		settings: []string{".config/netronome"},
	},
	{
		lock: "sonarr", catalog: "sonarr",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/sonarr.sh _install, _systemd; scripts/nginx/sonarr.sh
		build: func(f *fixture) {
			f.swizdb("sonarr/owner", "alice")
			f.arr("sonarr", "Sonarr", 8989, "main", "media/TV")
		},
		stored: []string{"media/TV"}, settings: []string{".config/Sonarr"},
	},
	{
		lock: "radarr", catalog: "radarr",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/radarr.sh _install_radarr; scripts/nginx/radarr.sh
		build:  func(f *fixture) { f.arr("radarr", "Radarr", 7878, "master", "media/Movies") },
		stored: []string{"media/Movies"}, settings: []string{".config/Radarr"},
	},
	{
		lock: "prowlarr", catalog: "prowlarr",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/prowlarr.sh _install_prowlarr, _systemd_prowlarr; scripts/nginx/prowlarr.sh
		build: func(f *fixture) {
			f.lock("prowlarr")
			f.swizdb("prowlarr/owner", "alice")
			f.home(".config/Prowlarr/config.xml", arrXML(9696, "prowlarr", "develop"))
			f.sqlite(stockHome+"/.config/Prowlarr/prowlarr.db", arrTables...)
			f.enabled("prowlarr.service", "", "[Service]\nUser=alice\nExecStart=/opt/Prowlarr/Prowlarr -nobrowser -data=/home/alice/.config/Prowlarr\n")
			f.proxy("prowlarr", "/prowlarr", "http://127.0.0.1:9696")
		},
		settings: []string{".config/Prowlarr"},
	},
	{
		lock: "lidarr", catalog: "lidarr",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/lidarr.sh install, config; scripts/nginx/lidarr.sh
		build: func(f *fixture) {
			f.swizdb("lidarr/owner", "alice")
			f.arr("lidarr", "Lidarr", 8686, "master", "media/Music")
			f.mkdir(stockHome + "/.tmp")
		},
		stored: []string{"media/Music"}, settings: []string{".config/Lidarr"},
	},
	{
		lock: "jackett", catalog: "jackett",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/jackett.sh; scripts/nginx/jackett.sh
		build: func(f *fixture) {
			f.lock("jackett")
			f.home("Jackett/jackett", "binary")
			f.home("Jackett/jackett_launcher.sh", "#!/bin/bash\n")
			f.home(".config/Jackett/ServerConfig.json", `{"Port": 9117,"AllowExternal": true,"APIKey": "abc","BasePathOverride": "/jackett","BlackholeDir": ""}`+"\n")
			f.mkdir(stockHome + "/.config/Jackett/Indexers")
			f.template("jackett", `/bin/sh -c "/home/%i/Jackett/jackett_launcher.sh"`)
			f.proxy("jackett", "/jackett/", "http://127.0.0.1:9117/jackett/")
		},
		settings: []string{".config/Jackett"},
	},
	{
		lock: "nzbhydra", catalog: "nzbhydra2",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/nzbhydra.sh; scripts/nginx/nzbhydra.sh
		build: func(f *fixture) {
			f.lock("nzbhydra")
			f.home(".config/nzbhydra2/nzbhydra.yml", "main:\n  host: \"127.0.0.1\"\n  port: 5076\n  urlBase: \"/nzbhydra\"\n")
			f.mkdir(stockHome + "/.config/nzbhydra2/database")
			f.enabled("nzbhydra.service", "", "[Service]\nUser=alice\nExecStart=/opt/nzbhydra2/nzbhydra2wrapperPy3.py --nobrowser --datafolder /home/alice/.config/nzbhydra2 --nopidfile\n")
			f.proxy("nzbhydra", "/nzbhydra", "http://127.0.0.1:5076/nzbhydra")
		},
		settings: []string{".config/nzbhydra2"},
	},
	{
		lock: "plex", catalog: "plex",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/plex.sh; sources/functions/plex getPref
		build: func(f *fixture) {
			f.lock("plex")
			base := "/var/lib/plexmediaserver/Library/Application Support/Plex Media Server"
			f.write(base+"/Preferences.xml", `<?xml version="1.0" encoding="utf-8"?>`+"\n"+`<Preferences MachineIdentifier="abc" AcceptedEULA="1"/>`+"\n")
			f.sqlite(base+"/Plug-in Support/Databases/com.plexapp.plugins.library.db",
				`CREATE TABLE section_locations (id INTEGER PRIMARY KEY, library_section_id INTEGER, root_path TEXT)`,
				`INSERT INTO section_locations (library_section_id, root_path) VALUES (1, '/home/alice/media/Movies')`)
			f.dirs("media/Movies")
			f.enabled("plexmediaserver.service", "", "[Service]\nUser=plex\nExecStart=/usr/lib/plexmediaserver/Plex\\ Media\\ Server\n")
		},
		stored: []string{"media/Movies"},
	},
	{
		lock: "tautulli", catalog: "tautulli",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/tautulli.sh; scripts/nginx/tautulli.sh
		build: func(f *fixture) {
			f.lock("tautulli")
			f.systemUser("tautulli", 998, "/nonexistent")
			f.write("/opt/tautulli/config.ini", "[General]\nhttp_host = 127.0.0.1\nhttp_port = 8181\nhttp_root = \"tautulli\"\n")
			f.write("/opt/tautulli/tautulli.db", "")
			f.write("/opt/tautulli/Tautulli.py", "")
			f.enabled("tautulli.service", "", "[Service]\nExecStart=/opt/.venv/tautulli/bin/python3 /opt/tautulli/Tautulli.py --quiet --daemon --nolaunch --config /opt/tautulli/config.ini --datadir /opt/tautulli\nUser=tautulli\nGroup=nogroup\n")
			f.proxy("tautulli", "/tautulli", "http://127.0.0.1:8181/tautulli")
		},
	},
	{
		lock: "navidrome", catalog: "navidrome",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/navidrome.sh _navidromeconfig; scripts/nginx/navidrome.sh
		build: func(f *fixture) {
			f.lock("navidrome")
			f.home(".config/navidrome/navidrome.toml", "MusicFolder = \"/home/alice/music\"\nPort = \"4533\"\nAddress = \"127.0.0.1\"\nBaseUrl = \"/navidrome\"\n")
			f.home(".config/navidrome/navidrome.db", "")
			f.dirs("music")
			f.enabled("navidrome.service", "", "[Service]\nUser=alice\nExecStart=/opt/navidrome/navidrome --configfile \"/home/alice/.config/navidrome/navidrome.toml\"\nWorkingDirectory=/home/alice/.config/navidrome/\n")
			f.proxy("navidrome", "/navidrome", "http://127.0.0.1:4533/navidrome")
		},
		stored: []string{"music"}, settings: []string{".config/navidrome"},
	},
	{
		lock: "syncthing", catalog: "syncthing",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/syncthing.sh; https://github.com/syncthing/syncthing/blob/main/lib/locations/locations.go unixConfigDir
		build: func(f *fixture) {
			f.lock("syncthing")
			f.home(".local/state/syncthing/config.xml", "<configuration version=\"51\">\n<folder id=\"default\" path=\"/home/alice/Sync\"></folder>\n<gui enabled=\"true\"><address>127.0.0.1:8384</address></gui>\n</configuration>\n")
			f.home(".local/state/syncthing/cert.pem", "cert")
			f.home(".local/state/syncthing/key.pem", "key")
			f.dirs("Sync")
			f.template("syncthing", "/usr/bin/syncthing -no-browser -no-restart -logflags=0")
			f.proxy("syncthing", "/syncthing/", "http://127.0.0.1:8384/")
		},
		stored:   []string{"Sync", ".local/state/syncthing"},
		settings: []string{".local/state/syncthing"},
	},
	{
		lock: "jfago", catalog: "jfa-go",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/jfago.sh; scripts/nginx/jfago.sh
		build: func(f *fixture) {
			f.lock("jfago")
			f.systemUser("jfago", 997, "/home/jfago")
			f.write("/opt/jfago/config/config.ini", "[ui]\nport = 8056\nurl_base = /jfa-go\n")
			f.enabled("jfago.service", "", "[Service]\nExecStart=/usr/bin/jfa-go -config /opt/jfago/config/config.ini -data /opt/jfago/config/\nUser=jfago\n")
			f.proxy("jfago", "^~ /jfa-go", "http://localhost:8056/jfa-go")
		},
	},
	{
		lock: "calibreweb", catalog: "calibre-web",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/calibreweb.sh _install_calibreweb, _systemd_calibreweb
		build: func(f *fixture) {
			f.lock("calibreweb")
			f.lock("calibre")
			f.systemUser("calibreweb", 996, "/opt/calibreweb")
			f.swizdb("calibre/library_user", "alice")
			f.swizdb("calibre/library_path", "/home/alice/Calibre Library")
			f.sqlite("/opt/calibreweb/app.db",
				`CREATE TABLE settings (id INTEGER PRIMARY KEY, config_calibre_dir TEXT, config_port INTEGER)`,
				`INSERT INTO settings (config_calibre_dir, config_port) VALUES ('/home/alice/Calibre Library', 8083)`)
			f.write("/opt/calibreweb/.key", "key")
			f.dirs("Calibre Library")
			f.enabled("calibreweb.service", "", "[Service]\nUser=calibreweb\nExecStart=/opt/.venv/calibreweb/bin/python3 /opt/calibreweb/cps.py -i 127.0.0.1\nWorkingDirectory=/opt/calibreweb\n")
			f.proxy("calibreweb", "/calibreweb", "http://127.0.0.1:8083")
		},
		stored: []string{"Calibre Library"},
	},
	{
		lock: "bazarr", catalog: "bazarr",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/bazarr.sh _config; https://github.com/morpheus65535/bazarr/blob/master/bazarr/app/config.py convert_ini_to_yaml
		build: func(f *fixture) {
			f.lock("bazarr")
			f.write("/opt/bazarr/data/config/config.yaml", "general:\n  ip: 0.0.0.0\n  base_url: /\n  port: 6767\n")
			f.write("/opt/bazarr/data/config/config.ini.old", "[general]\nip = 0.0.0.0\nbase_url = /\n")
			f.sqlite("/opt/bazarr/data/db/bazarr.db", `CREATE TABLE table_shows (path TEXT)`)
			f.enabled("bazarr.service", "", "[Service]\nWorkingDirectory=/opt/bazarr\nUser=alice\nExecStart=/opt/.venv/bazarr/bin/python3 /opt/bazarr/bazarr.py\n")
			f.proxy("bazarr", "/bazarr/", "http://127.0.0.1:6767/bazarr/")
		},
	},
	{
		lock: "jellyfin", catalog: "jellyfin",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/jellyfin.sh; scripts/nginx/jellyfin.sh
		build: func(f *fixture) {
			f.lock("jellyfin")
			f.systemUser("jellyfin", 995, "/var/lib/jellyfin")
			f.write("/etc/jellyfin/network.xml", "<NetworkConfiguration>\n<RequireHttps>true</RequireHttps>\n<CertificatePath>/home/alice/.ssl/alice-self-signed.pfx</CertificatePath>\n<BaseUrl>/jellyfin</BaseUrl>\n<HttpServerPortNumber>8096</HttpServerPortNumber>\n<HttpsPortNumber>8920</HttpsPortNumber>\n<EnableHttps>true</EnableHttps>\n</NetworkConfiguration>\n")
			f.home(".ssl/alice-self-signed.pfx", "pfx")
			f.realDB("../../jellyfin/testdata/jellyfin-12.4.db", "/var/lib/jellyfin/data/jellyfin.db",
				`UPDATE BaseItems SET Path = replace(Path, '/config', '/var/lib/jellyfin') WHERE Path LIKE '/config%'`)
			f.write("/var/lib/jellyfin/root/default/Movies/movies.mblink", "/home/alice/media/Movies")
			f.write("/var/lib/jellyfin/root/default/Movies/options.xml", "<LibraryOptions><PathInfos><MediaPathInfo><Path>/home/alice/media/Movies</Path></MediaPathInfo></PathInfos></LibraryOptions>\n")
			f.dirs("media/Movies")
			f.enabled("jellyfin.service", "", "[Service]\nUser=jellyfin\nExecStart=/usr/bin/jellyfin\n")
			f.proxy("jellyfin", "/jellyfin", "https://127.0.0.1:8920")
		},
		stored: []string{"media/Movies"},
	},
	{
		lock: "emby", catalog: "emby",
		// https://github.com/swizzin/swizzin/blob/1bb1321/scripts/install/emby.sh; scripts/nginx/emby.sh
		build: func(f *fixture) {
			f.lock("emby")
			f.systemUser("emby", 994, "/var/lib/emby")
			f.write("/var/lib/emby/config/system.xml", "<ServerConfiguration><HttpServerPortNumber>8096</HttpServerPortNumber></ServerConfiguration>\n")
			f.realDB("../../emby/testdata/emby-4.10.3.0.db", "/var/lib/emby/data/library.db")
			f.write("/var/lib/emby/root/default/Movies/movies.mblink", "/home/alice/media/Movies")
			f.write("/var/lib/emby/root/default/Movies/options.xml", "<LibraryOptions><PathInfos><MediaPathInfo><Path>/home/alice/media/Movies</Path></MediaPathInfo></PathInfos></LibraryOptions>\n")
			f.write("/etc/emby-server.conf", "EMBY_USER=alice\nEMBY_GROUP=alice\n")
			f.dirs("media/Movies")
			f.enabled("emby-server.service", "", "[Service]\nUser=emby\nExecStart=/opt/emby-server/bin/emby-server\n")
			f.proxy("emby", "/emby/", "http://127.0.0.1:8096/")
		},
		stored: []string{"media/Movies"},
	},
}

var settingsUnchecked = map[string]string{
	"plex":      "needs Plex's own image",
	"autobrr":   "stub database",
	"bazarr":    "stub database",
	"navidrome": "stub database",
	"nzbhydra2": "stub settings",
}

var rutorrentLeft string

func inert(rel, line string) bool {
	return rutorrentLeft != "" && strings.HasSuffix(rel, "autotools.dat") && strings.Contains(line, rutorrentLeft) ||
		rel == "rtorrent/.rtorrent.rc" ||
		rel == "nzbget/nzbget.conf" && (strings.HasPrefix(line, "SecureCert=") || strings.HasPrefix(line, "SecureKey="))
}

func checkSettings(t *testing.T, f *fixture, res discover.Result) {
	t.Helper()
	dir := t.TempDir()
	at, err := safefs.OpenAnchor(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer at.Close()
	in := rewrite.Input{Plan: res.Plan, Targets: map[string]rewrite.Endpoint{}, Runs: map[string][]string{}}
	for name, app := range res.Plan.Apps {
		in.Runs[name] = []string{name}
		if len(app.Ports) > 0 {
			in.Targets[name] = rewrite.Endpoint{Host: name, Port: app.Ports[0]}
		}
	}
	for _, app := range res.Inventory.Apps {
		if settingsUnchecked[app.Name] != "" || (app.Name == "jfa-go" && in.Runs["jellyfin"] == nil) {
			continue
		}
		checkAppSettings(t, f, at, in, app, dir)
	}
}

func checkAppSettings(t *testing.T, f *fixture, at *safefs.Anchor, in rewrite.Input, app discover.App, dir string) {
	t.Helper()
	if err := app.Config.Materialize(discover.HostConfig{Root: f.root}, at, app.Name); err != nil {
		t.Errorf("%s: copy its settings: %v", app.Name, err)
		return
	}
	rw, ok := rewrite.For(app.Name)
	if !ok {
		t.Errorf("%s: no rewriter", app.Name)
		return
	}
	in.App, in.Dir = app.Name, filepath.Join(dir, app.Name)
	rep, err := rw.Check(t.Context(), in)
	if err != nil {
		t.Errorf("%s: check: %v", app.Name, err)
		return
	}
	if rep.Blocked() {
		t.Errorf("%s: apply would refuse: uncovered %+v, unclassified %+v", app.Name, rep.Uncovered, rep.Unclassified)
		return
	}
	if _, err := rw.Write(t.Context(), in); err != nil {
		t.Errorf("%s: write: %v", app.Name, err)
		return
	}
	err = filepath.WalkDir(in.Dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || !d.Type().IsRegular() {
			return err
		}
		if strings.HasSuffix(p, ".db") {
			db, err := sqlitedb.OpenReadWrite(t.Context(), p)
			if err != nil {
				return err
			}
			_, err = db.Exec("VACUUM")
			db.Close()
			if err != nil {
				return fmt.Errorf("vacuum %s: %w", p, err)
			}
		}
		raw, err := os.ReadFile(p)
		if err != nil {
			return err
		}
		for _, line := range strings.Split(string(raw), "\n") {
			rel, _ := filepath.Rel(dir, p)
			if strings.Contains(line, stockHome) && !inert(rel, line) {
				t.Errorf("%s still names swizzin's home: %.300q", rel, line)
			}
		}
		return nil
	})
	if err != nil {
		t.Error(err)
	}
}

func under(p, dir string) bool { return p == dir || strings.HasPrefix(p, dir+"/") }

func checkCovered(t *testing.T, res discover.Result, app stockApp, covered []string) {
	t.Helper()
	if _, ok := res.Plan.Apps[app.catalog]; !ok {
		t.Errorf("%s: not in the plan", app.lock)
	}
	for _, rel := range app.stored {
		p := path.Join(stockHome, rel)
		ok := false
		for _, c := range covered {
			ok = ok || under(p, c)
		}
		if !ok {
			t.Errorf("%s: stored path %s has no move and no config mapping", app.lock, p)
		}
	}
	for _, rel := range app.settings {
		p := path.Join(stockHome, rel)
		for _, m := range res.Plan.HomeMoves {
			if under(p, m.From) {
				t.Errorf("%s: move %s -> %s takes settings %s", app.lock, m.From, m.To, p)
			}
		}
	}
}

func checkStock(t *testing.T, f *fixture, apps []stockApp) {
	t.Helper()
	res, err := readFixture(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	raw, err := yaml.Marshal(res.Plan)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if _, err := plan.Parse(raw); err != nil {
		t.Errorf("plan.Parse: %v", err)
	}
	var covered, named []string
	for _, m := range res.Plan.HomeMoves {
		covered = append(covered, m.From)
		if !m.Absent {
			named = append(named, m.From)
		}
	}
	for _, a := range res.Inventory.Apps {
		for _, e := range a.Config.Entries {
			covered = append(covered, e.From)
			named = append(named, e.From)
		}
	}
	for _, app := range apps {
		checkCovered(t, res, app, covered)
	}
	for _, p := range named {
		if _, err := os.Lstat(f.path(p)); err != nil {
			t.Errorf("plan names %s, which swizzin did not leave", p)
		}
	}
	for _, o := range res.Plan.Outside {
		if !strings.HasPrefix(o, "swizzin/") {
			t.Errorf("plan names %s outside swizzin", o)
		}
	}
	checkSettings(t, f, res)
	if t.Failed() || testing.Verbose() {
		t.Logf("moves %+v data %+v outside %v\nnotes:\n%s", res.Plan.HomeMoves, res.Plan.Data, res.Plan.Outside, strings.Join(res.Report.Notes, "\n"))
	}
}

func refusedWith(t *testing.T, f *fixture, r *Reader, devices map[string]uint64, want ...string) {
	t.Helper()
	_, err := readFixture(t, f, r, devices)
	if err == nil {
		t.Fatal("discover made a plan, want a refusal")
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("refusal lacks %q: %v", w, err)
		}
	}
}

func stockFixture(t *testing.T, apps ...stockApp) *fixture {
	t.Helper()
	f := newFixture(t)
	f.write("/etc/passwd", "root:x:0:0:root:/root:/bin/bash\nalice:x:1000:1000:Alice:/home/alice:/bin/bash\nplex:x:109:109:Plex:/var/lib/plexmediaserver:/usr/sbin/nologin\nftp:x:104:107:ftp daemon:/srv/ftp:/usr/sbin/nologin\n")
	f.mkdir("/srv/ftp")
	for _, a := range apps {
		a.build(f)
	}
	return f
}

func TestStockSwizzin(t *testing.T) {
	var together []stockApp
	for _, app := range stockApps {
		if app.lock != "emby" {
			together = append(together, app)
		}
		t.Run(app.lock, func(t *testing.T) {
			checkStock(t, stockFixture(t, app), []stockApp{app})
		})
	}
	t.Run("all", func(t *testing.T) {
		checkStock(t, stockFixture(t, together...), together)
	})
}

func TestStockSwizzinWithTheHomeOnTheRootDisk(t *testing.T) {
	apps := stockByLock("qbittorrent", "sonarr")
	f := stockFixture(t, apps...)
	mounts := []seedpath.Mount{{Major: 8, Minor: 1, Point: "/", FSType: "ext4"}}
	res, err := readFixture(t, f, NewWith(Options{Root: f.root, Mounts: mounts}), nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	if got := res.Plan.Data[0].Root; got != "/srv/s5n/alice/data" {
		t.Fatalf("data root = %s, want /srv/s5n/alice/data", got)
	}
}

func stockByLock(locks ...string) []stockApp {
	var out []stockApp
	for _, lock := range locks {
		for _, app := range stockApps {
			if app.lock == lock {
				out = append(out, app)
			}
		}
	}
	return out
}

func TestStockSwizzinCommonChanges(t *testing.T) {
	t.Run("second disk in the home", func(t *testing.T) {
		apps := stockByLock("qbittorrent", "sonarr")
		apps[0].stored = append(apps[0].stored, "disk2/qbittorrent")
		f := stockFixture(t, apps...)
		f.home(".config/qBittorrent/qBittorrent.conf", "[Preferences]\nDownloads\\SavePath=/home/alice/disk2/qbittorrent/\nWebUI\\Port=10512\n")
		f.dirs("disk2/qbittorrent")
		mounts := append(fixtureMounts(), seedpath.Mount{Major: 8, Minor: 3, Point: "/home/alice/disk2", FSType: "ext4"})
		refusedWith(t, f, NewWith(Options{Root: f.root, Mounts: mounts}), map[string]uint64{"/home/alice/disk2": 200},
			"/home/alice/disk2", "mount it outside the home")
	})
	t.Run("media is a symlink", func(t *testing.T) {
		apps := stockByLock("qbittorrent", "sonarr")
		f := stockFixture(t, apps...)
		if err := os.RemoveAll(f.path(stockHome + "/media")); err != nil {
			t.Fatal(err)
		}
		f.write("/mnt/storage/media/TV/show.mkv", "data")
		if err := os.Symlink("../../mnt/storage/media", f.path(stockHome+"/media")); err != nil {
			t.Fatal(err)
		}
		refusedWith(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil, "sonarr uses /home/alice/media/TV", "/home/alice/media is a link to ../../mnt/storage/media")
	})
	t.Run("sonarr root folder is the home", func(t *testing.T) {
		apps := stockByLock("qbittorrent", "sonarr")
		f := stockFixture(t, apps...)
		f.sqlite(stockHome+"/.config/Sonarr/sonarr.db", `UPDATE "RootFolders" SET "Path" = '/home/alice/'`)
		refusedWith(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil, "sonarr uses /home/alice itself")
	})
	t.Run("second torrent client", func(t *testing.T) {
		apps := stockByLock("qbittorrent", "deluge")
		checkStock(t, stockFixture(t, apps...), apps)
	})
}

func stockEntries(t *testing.T, f *fixture, app string) map[string]string {
	t.Helper()
	res, err := readFixture(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil)
	if err != nil {
		t.Fatal(err)
	}
	got, ok := res.Inventory.App(app)
	if !ok {
		t.Fatalf("no %s in %+v", app, res.Inventory.Apps)
	}
	if err := got.Config.Validate(); err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, e := range got.Config.Entries {
		out[e.To] = e.From
	}
	return out
}

func TestQbittorrentsTwoFoldersBecomeOne(t *testing.T) {
	f := stockFixture(t, stockByLock("qbittorrent")...)
	f.home(".config/qBittorrent/rss/feeds.json", "{}")
	f.home(".local/share/qBittorrent/rss/articles/a.json", "{}")
	got := stockEntries(t, f, "qbittorrent")
	for to, from := range map[string]string{
		"qBittorrent/qBittorrent.conf": ".config/qBittorrent/qBittorrent.conf",
		"qBittorrent/BT_backup":        ".local/share/qBittorrent/BT_backup",
		"qBittorrent/rss/feeds.json":   ".config/qBittorrent/rss/feeds.json",
		"qBittorrent/rss/articles":     ".local/share/qBittorrent/rss/articles",
	} {
		if got[to] != path.Join(stockHome, from) {
			t.Errorf("%s comes from %q, want ~/%s", to, got[to], from)
		}
	}
}

func TestRutorrentCarriesTheUsersSettingsOnly(t *testing.T) {
	f := stockFixture(t, stockByLock("rtorrent")...)
	f.write("/srv/rutorrent/share/users/alice/settings/theme.dat", "x")
	got := stockEntries(t, f, "rtorrent")
	if from := got["rutorrent/share/users/alice"]; from != "/srv/rutorrent/share/users/alice" {
		t.Errorf("ruTorrent's settings come from %q in %v", from, got)
	}
	for _, from := range got {
		if strings.HasPrefix(from, "/srv/rutorrent/conf") {
			t.Errorf("%s would point the box at swizzin's socket", from)
		}
	}
}

func TestALinkInsideTheLibraryIsRefused(t *testing.T) {
	f := stockFixture(t, stockByLock("qbittorrent", "sonarr")...)
	if err := os.RemoveAll(f.path(stockHome + "/media/TV")); err != nil {
		t.Fatal(err)
	}
	f.dirs("torrents/tvlib")
	if err := os.Symlink("../torrents/tvlib", f.path(stockHome+"/media/TV")); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil, "sonarr uses /home/alice/media/TV", "is a link to ../torrents/tvlib")
}

func TestQbittorrentsLinkedFolderIsRefusedInWords(t *testing.T) {
	for _, target := range []string{"/home/alice/bt", "../../../bt"} {
		f := stockFixture(t, stockByLock("qbittorrent")...)
		link := f.path(stockHome + "/.local/share/qBittorrent/BT_backup")
		if err := os.RemoveAll(link); err != nil {
			t.Fatal(err)
		}
		f.home("bt/a.fastresume", "x")
		if err := os.Symlink(target, link); err != nil {
			t.Fatal(err)
		}
		refusedWith(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil, "BT_backup is a link to "+target, "Replace it with the real")
	}
}

func TestALinkBelowALibraryIsRefused(t *testing.T) {
	f := stockFixture(t, stockByLock("jellyfin")...)
	f.write("/var/lib/jellyfin/root/default/Movies/options.xml", "<LibraryOptions><PathInfos><MediaPathInfo><Path>/home/alice/media</Path></MediaPathInfo><MediaPathInfo><Path>/home/alice/media/4k</Path></MediaPathInfo></PathInfos></LibraryOptions>")
	f.write("/mnt/big/4k/film.mkv", "x")
	if err := os.Symlink("/mnt/big/4k", f.path(stockHome+"/media/4k")); err != nil {
		t.Fatal(err)
	}
	refusedWith(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil, "/home/alice/media/4k is a link to /mnt/big/4k")
}

func TestAFolderInsideAnAppsOwnDirectoryIsNeverLeftBehind(t *testing.T) {
	f := stockFixture(t, stockByLock("jellyfin")...)
	f.write("/var/lib/jellyfin/media/Movies/film.mkv", "x")
	f.write("/var/lib/jellyfin/root/default/Movies/options.xml", "<LibraryOptions><PathInfos><MediaPathInfo><Path>/var/lib/jellyfin/media/Movies</Path></MediaPathInfo></PathInfos></LibraryOptions>")
	refusedWith(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil, "/var/lib/jellyfin/media/Movies")

	q := stockFixture(t, stockByLock("qbittorrent")...)
	q.home(".config/qBittorrent/qBittorrent.conf", "[Preferences]\nDownloads\\SavePath=/home/alice/.local/share/qBittorrent/downloads\nWebUI\\Port=10512\n")
	q.dirs(".local/share/qBittorrent/downloads")
	refusedWith(t, q, NewWith(Options{Root: q.root, Mounts: fixtureMounts()}), nil, "qbittorrent stored /home/alice/.local/share/qBittorrent/downloads")

	r := stockFixture(t, stockByLock("rtorrent")...)
	r.home(".rtorrent.rc", "directory.default.set = /home/alice/torrents/rtorrent\nsession.path.set = /home/alice/torrents/\n")
	r.dirs("torrents/rtorrent")
	if res, err := readFixture(t, r, NewWith(Options{Root: r.root, Mounts: fixtureMounts()}), nil); err == nil {
		moved := false
		for _, m := range res.Plan.HomeMoves {
			moved = moved || under("/home/alice/torrents/rtorrent", m.From)
		}
		if !moved {
			t.Errorf("rTorrent's downloads are left behind: %+v", res.Plan.HomeMoves)
		}
	}
}

func TestALinkThatMovesWithItsFolderIsFine(t *testing.T) {
	apps := stockByLock("jellyfin")
	f := stockFixture(t, apps...)
	f.write("/var/lib/jellyfin/root/default/Movies/options.xml", "<LibraryOptions><PathInfos><MediaPathInfo><Path>/home/alice/media/latest</Path></MediaPathInfo></PathInfos></LibraryOptions>")
	if err := os.Symlink("Movies", f.path(stockHome+"/media/latest")); err != nil {
		t.Fatal(err)
	}
	checkStock(t, f, apps)
}

func TestALibraryOnlyItsLinkNamesStillMoves(t *testing.T) {
	for _, lock := range []string{"jellyfin", "emby"} {
		apps := stockByLock(lock)
		f := stockFixture(t, apps...)
		f.write("/var/lib/"+lock+"/root/default/Extra/films.mblink", "/home/alice/films")
		f.dirs("films")
		apps[0].stored = append(append([]string(nil), apps[0].stored...), "films")
		checkStock(t, f, apps)
	}
}

func TestAnAmpersandInALibraryName(t *testing.T) {
	for _, lock := range []string{"jellyfin", "emby"} {
		apps := stockByLock(lock)
		f := stockFixture(t, apps...)
		f.write("/var/lib/"+lock+"/root/default/Both/options.xml", "<LibraryOptions><PathInfos><MediaPathInfo><Path>/home/alice/Movies &amp; TV</Path></MediaPathInfo></PathInfos></LibraryOptions>")
		f.dirs("Movies & TV")
		apps[0].stored = append(append([]string(nil), apps[0].stored...), "Movies & TV")
		checkStock(t, f, apps)
	}
}

func TestDownloadsInsideAHiddenSettingsFolderAreRefused(t *testing.T) {
	f := stockFixture(t, stockByLock("transmission")...)
	f.home(".config/transmission-daemon/settings.json", `{"download-dir":"/home/alice/.config/transmission-daemon/Downloads","rpc-port":9091,"rpc-url":"/transmission/"}`)
	f.dirs(".config/transmission-daemon/Downloads")
	refusedWith(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil, "transmission stored /home/alice/.config/transmission-daemon/Downloads")
}

func TestAHomeThatIsALinkIsNotTakenForALinkedFolder(t *testing.T) {
	f := stockFixture(t, stockByLock("transmission")...)
	if err := os.MkdirAll(f.path("/srv/homes"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(f.path(stockHome), f.path("/srv/homes/alice")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../srv/homes/alice", f.path(stockHome)); err != nil {
		t.Fatal(err)
	}
	if _, err := readFixture(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil); err != nil && strings.Contains(err.Error(), "is a link to") {
		t.Errorf("refused: %v", err)
	}
}

func TestSyncthingPrefersItsOlderFolder(t *testing.T) {
	f := stockFixture(t, stockByLock("syncthing")...)
	f.home(".config/syncthing/config.xml", "<configuration version=\"51\"></configuration>\n")
	if got := stockEntries(t, f, "syncthing"); got["."] != stockHome+"/.config/syncthing" {
		t.Errorf("syncthing's settings come from %v", got)
	}
}

func TestAnAppNobodyOwnsNamesTheUsers(t *testing.T) {
	f := stockFixture(t, stockByLock("plex")...)
	f.write("/etc/passwd", "root:x:0:0:root:/root:/bin/bash\nalice:x:1000:1000::/home/alice:/bin/bash\ncarol:x:1001:1001::/home/carol:/bin/bash\n")
	r := func() *Reader { return NewWith(Options{Root: f.root, Mounts: fixtureMounts()}) }
	refusedWith(t, f, r(), nil, "alice, carol", "swizdb set plex/owner")
	f.swizdb("plex/owner", "alice")
	if _, err := readFixture(t, f, r(), nil); err != nil {
		t.Fatalf("after naming the owner: %v", err)
	}
}

func TestALibraryFolderThatIsGoneIsNotRenamed(t *testing.T) {
	f := stockFixture(t, stockByLock("qbittorrent", "sonarr")...)
	f.sqlite(stockHome+"/.config/Sonarr/sonarr.db", `UPDATE "RootFolders" SET "Path" = '/home/alice/shows/TV Series/'`)
	res, err := readFixture(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil)
	if err != nil {
		t.Fatal(err)
	}
	if folders := res.Plan.Data[0].Folders; len(folders) != 0 {
		t.Errorf("the plan renames %+v, which isn't there", folders)
	}
}

func TestRutorrentsFoldersNeverStopTheMove(t *testing.T) {
	for _, dir := range []string{"/home/alice/completed", "/home/alice/", "/home/alice/.config/", "/home/alice/media/done", "/mnt/old/stuff"} {
		apps := stockByLock("rtorrent", "sonarr")
		f := stockFixture(t, apps...)
		f.write("/srv/rutorrent/share/users/alice/settings/autotools.dat",
			fmt.Sprintf(`O:10:"rAutoTools":2:{s:4:"hash";s:13:"autotools.dat";s:16:"path_to_finished";s:%d:"%s";}`, len(dir), dir))
		f.dirs("completed", "media/done")
		unchecked := rutorrentLeft
		rutorrentLeft = dir
		checkStock(t, f, apps)
		rutorrentLeft = unchecked
	}
}

func TestAnUnreadableLibraryFileIsANote(t *testing.T) {
	apps := stockByLock("jellyfin")
	f := stockFixture(t, apps...)
	f.write("/var/lib/jellyfin/root/default/Old/options.xml", "")
	f.mkdir("/var/lib/jellyfin/root/default/Empty")
	checkStock(t, f, apps)
}

func TestQbittorrentLinksThatLeadNowhereAreLeftOut(t *testing.T) {
	f := stockFixture(t, stockByLock("qbittorrent")...)
	for name, target := range map[string]string{"logs": "/dev/null", "GeoDB": "gone"} {
		if err := os.Symlink(target, f.path(path.Join(stockHome, ".local/share/qBittorrent", name))); err != nil {
			t.Fatal(err)
		}
	}
	got := stockEntries(t, f, "qbittorrent")
	if got["qBittorrent/logs"] != "" || got["qBittorrent/GeoDB"] != "" || got["qBittorrent/BT_backup"] == "" {
		t.Errorf("entries %v", got)
	}
}

func TestALibraryOnAMissingDiskSaysSo(t *testing.T) {
	f := stockFixture(t, stockByLock("jellyfin")...)
	f.write("/var/lib/jellyfin/root/default/Movies/options.xml", "<LibraryOptions><PathInfos><MediaPathInfo><Path>/mnt/gone/films</Path></MediaPathInfo></PathInfos></LibraryOptions>")
	refusedWith(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil, "jellyfin uses /mnt/gone/films, which doesn't exist")
}

func TestAnAppBoxDoesNotMoveKeepsItsService(t *testing.T) {
	f := stockFixture(t, stockByLock("qbittorrent")...)
	f.lock("vsftpd")
	f.lock("medusa")
	f.enabled("medusa.service", "", "[Service]\nUser=alice\nExecStart=/opt/medusa/start.py\n")
	f.enabled("vsftpd.service", "", "[Service]\nExecStart=/usr/sbin/vsftpd\n")
	r := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	if _, err := readFixture(t, f, r, nil); err != nil {
		t.Fatal(err)
	}
	state := string(r.raw["unit-state"])
	if strings.Contains(state, "vsftpd") || !strings.Contains(state, "qbittorrent@alice.service") || !strings.Contains(state, "medusa.service") {
		t.Errorf("box would turn off: %s", state)
	}
}

func TestJackettBringsTheDefinitionsAPersonAdded(t *testing.T) {
	f := stockFixture(t, stockByLock("jackett")...)
	f.home(".config/cardigann/definitions/mine.yml", "id: mine\n")
	if got := stockEntries(t, f, "jackett"); got["cardigann/definitions"] != path.Join(stockHome, ".config/cardigann/definitions") {
		t.Errorf("entries = %v, want the definitions", got)
	}
}
