package swizzin

import (
	"context"
	"os"
	"path"
	"path/filepath"
	"strings"
	"testing"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/migrate/bencode"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/seedpath"
)

func appendPasswd(t *testing.T, f *fixture, line string) {
	t.Helper()
	raw, err := os.ReadFile(f.path("/etc/passwd"))
	if err != nil {
		t.Fatal(err)
	}
	f.write("/etc/passwd", string(raw)+line+"\n")
}

// A symlinked nginx config must not read a credential file or a file outside
// the source root: the reader refuses the source.
func TestReaderRefusesSymlinkedConfigOutsideWhitelist(t *testing.T) {
	t.Run("htpasswd", func(t *testing.T) {
		f := singleUserFixture(t)
		p := f.path("/etc/nginx/apps/qbittorrent.conf")
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("../../../etc/htpasswd", p); err != nil {
			t.Fatal(err)
		}
		reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
		_, err := reader.Observe(context.Background())
		if err == nil || !strings.Contains(err.Error(), "htpasswd") {
			t.Fatalf("Observe = %v, want the htpasswd refusal", err)
		}
		if _, err := reader.Raw(context.Background()); err == nil {
			t.Fatal("Raw returned evidence after a refused Observe")
		}
		assertNoCanary(t, err.Error())
	})
	t.Run("outside root", func(t *testing.T) {
		f := singleUserFixture(t)
		outside := filepath.Join(t.TempDir(), "outside-secret")
		if err := os.WriteFile(outside, []byte("CANARY-OUTSIDE-ROOT-4b7e\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		p := f.path("/etc/nginx/apps/qbittorrent.conf")
		if err := os.Remove(p); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink(outside, p); err != nil {
			t.Fatal(err)
		}
		reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
		if _, err := reader.Observe(context.Background()); err == nil || !strings.Contains(err.Error(), "resolves outside the source root") {
			t.Fatalf("Observe = %v, want the outside-root refusal", err)
		}
		if _, err := reader.Raw(context.Background()); err == nil {
			t.Fatal("Raw returned evidence after a refused Observe")
		}
	})
}

func TestNginxPicksTheProxiedAppLocation(t *testing.T) {
	f := singleUserFixture(t)
	f.write("/etc/nginx/apps/qbittorrent.conf", `location /qbt {
    return 301 /qbittorrent/;
}

location /qbittorrent/ {
    proxy_pass              http://$remote_user.qbittorrent;
    auth_basic "What's the password?";
    auth_basic_user_file /etc/htpasswd;
}
`)
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	res, err := readFixture(t, f, reader, nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	app, ok := res.Inventory.App("qbittorrent")
	if !ok {
		t.Fatal("qbittorrent missing from inventory")
	}
	if len(app.Routes) == 0 || app.Routes[0].Path != "/qbittorrent" {
		t.Errorf("qbittorrent routes = %+v, want the proxied /qbittorrent location", app.Routes)
	}
	for _, tc := range []struct{ name, body, want string }{
		{"tautulli", "location /plexpy {\n  return 301 /tautulli/;\n}\n\nlocation /tautulli {\n  proxy_pass http://127.0.0.1:8181/tautulli;\n}\n", "/tautulli"},
		{"flood", "location /flood/api {\n  proxy_pass http://$remote_user.flood;\n}\n\nlocation /flood {\n  return 302 $scheme://$host/flood/;\n}\n\nlocation /flood/ {\n  alias /usr/lib/node_modules/flood/dist/assets/;\n}\n", "/flood"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseNginx(tc.body).location; got != tc.want {
				t.Errorf("parseNginx(%s).location = %q, want %q", tc.name, got, tc.want)
			}
		})
	}
}

func TestCalibreWebLibraryPathFromSwizdb(t *testing.T) {
	f := newFixture(t)
	f.lock("calibreweb")
	f.write("/var/lib/swizzin/db/calibre/library_user", "alice\n")
	f.write("/var/lib/swizzin/db/calibre/library_path", "/home/alice/Calibre Library\n")
	f.mkdir("/home/alice/Calibre Library")
	f.write("/home/alice/Calibre Library/metadata.db", "data")
	f.write("/opt/calibreweb/.key", "test-key")
	f.sqlite("/opt/calibreweb/app.db", `CREATE TABLE settings (config_port INTEGER)`, `INSERT INTO settings (config_port) VALUES (8083)`)
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	res, err := readFixture(t, f, reader, nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	var moved bool
	for _, m := range res.Plan.HomeMoves {
		if m.From == "/home/alice/Calibre Library" {
			moved = true
		}
	}
	if !moved {
		t.Errorf("homeMoves = %+v, want the calibre-web library from swizdb", res.Plan.HomeMoves)
	}
}

func TestMultiUserPerUserAppsUseExactLine(t *testing.T) {
	f := newFixture(t)
	f.lock("qbittorrent")
	for _, u := range []string{"alice", "bob"} {
		f.mkdir("/home/" + u + "/.config/qBittorrent")
		f.write("/home/"+u+"/.config/qBittorrent/qBittorrent.conf",
			"[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/"+u+"/torrents/qbittorrent\n")
		f.unit("qbittorrent@"+u+".service", "[Service]\nUser=%i\n")
	}
	appendPasswd(t, f, "bob:x:1002:1002:Bob:/home/bob:/bin/bash")
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	_, err := readFixture(t, f, reader, nil)
	if err == nil {
		t.Fatal("discover accepted a two-user per-user-app box")
	}
	want := "this box has 2 swizzin users: box migrates a single-user box today; multi-user migration comes with `box adduser` (users: alice, bob)"
	if err.Error() != want {
		t.Fatalf("multi-user refusal = %q, want %q", err.Error(), want)
	}
}

func TestNginxURLBasesForSupportedApps(t *testing.T) {
	cases := []struct {
		name string
		set  func(*fixture)
		want string
	}{
		{
			name: "qbittorrent",
			set: func(f *fixture) {
				f.lock("qbittorrent")
				f.write("/home/alice/.config/qBittorrent/qBittorrent.conf", "[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/alice/torrents/qbittorrent\n")
				f.mkdir("/home/alice/torrents/qbittorrent")
				f.unit("qbittorrent@alice.service", "[Service]\nUser=%i\n")
				f.write("/etc/nginx/apps/qbittorrent.conf", "location /qbt {\n    return 301 /qbittorrent/;\n}\n\nlocation /qbittorrent/ {\n    proxy_pass http://$remote_user.qbittorrent;\n}\n")
				f.write("/etc/nginx/conf.d/alice.qbittorrent.conf", "upstream alice.qbittorrent {\n  server 127.0.0.1:8081;\n}\n")
			},
			want: "/qbittorrent",
		},
		{
			name: "flood",
			set: func(f *fixture) {
				f.lock("flood")
				f.write("/home/alice/.config/flood/env", "FLOOD_PORT=3350\n")
				f.unit("flood@alice.service", "[Service]\nUser=%i\n")
				f.write("/etc/nginx/apps/flood.conf", "location /flood/api {\n  proxy_pass http://$remote_user.flood;\n}\n\nlocation /flood {\n  return 302 $scheme://$host/flood/;\n}\n\nlocation /flood/ {\n  alias /usr/lib/node_modules/flood/dist/assets/;\n}\n")
				f.write("/etc/nginx/conf.d/alice.flood.conf", "upstream alice.flood {\n  server 127.0.0.1:3350;\n}\n")
			},
			want: "/flood",
		},
		{
			name: "tautulli",
			set: func(f *fixture) {
				f.lock("tautulli")
				f.owner("tautulli", "alice")
				f.write("/opt/tautulli/config.ini", "http_port = 8181\n")
				f.unit("tautulli.service", "[Service]\nUser=tautulli\n")
				f.write("/etc/nginx/apps/tautulli.conf", "location /plexpy {\n  return 301 /tautulli/;\n}\n\nlocation /tautulli {\n  proxy_pass http://127.0.0.1:8181/tautulli;\n}\n")
			},
			want: "/tautulli",
		},
		{
			name: "rtorrent",
			set: func(f *fixture) {
				f.lock("rtorrent")
				f.write("/home/alice/.rtorrent.rc", "network.port_range.set = 50100-50100\n")
				f.mkdir("/home/alice/.sessions")
				f.unit("rtorrent@alice.service", "[Service]\nUser=%i\n")
				f.write("/etc/nginx/apps/rutorrent.conf", "location /rutorrent {\n  auth_basic \"What's the password?\";\n}\n")
			},
			want: "/rutorrent",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.set(f)
			reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
			res, err := readFixture(t, f, reader, nil)
			if err != nil {
				t.Fatalf("discover.Read: %v", err)
			}
			invApp, ok := res.Inventory.App(tc.name)
			if !ok || len(invApp.Routes) == 0 {
				t.Fatalf("inventory has no route for %s: %+v", tc.name, res.Inventory.Apps)
			}
			if invApp.Routes[0].Path != tc.want {
				t.Fatalf("%s URL base = %q, want %q", tc.name, invApp.Routes[0].Path, tc.want)
			}
		})
	}
}

func TestStopProofIncludesDelugedAndEmbyServer(t *testing.T) {
	for _, tc := range []struct {
		name  string
		unit  string
		setup func(*fixture)
	}{
		{
			name: "deluge",
			unit: "deluged@alice.service",
			setup: func(f *fixture) {
				f.lock("deluge")
				f.write("/home/alice/.config/deluge/core.conf", "{}\n")
				f.write("/home/alice/.config/deluge/web.conf", "{}\n{\"port\": 8112}\n")
				f.unit("deluged@.service", "[Service]\nUser=%i\n")
				f.unit("deluge-web@.service", "[Service]\nUser=%i\n")
				f.mkdir("/etc/systemd/system/multi-user.target.wants")
				f.write("/etc/systemd/system/multi-user.target.wants/deluged@alice.service", "")
				f.write("/etc/systemd/system/multi-user.target.wants/deluge-web@alice.service", "")
			},
		},
		{
			name: "emby",
			unit: "emby-server.service",
			setup: func(f *fixture) {
				f.lock("emby")
				f.owner("emby", "alice")
				f.mkdir("/var/lib/emby/config")
				f.mkdir("/var/lib/emby/data")
				f.write("/var/lib/emby/data/library.db", "x")
				f.unit("emby-server.service", "[Service]\nUser=emby\n")
				f.mkdir("/etc/systemd/system/multi-user.target.wants")
				f.write("/etc/systemd/system/multi-user.target.wants/emby-server.service", "")
			},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			f.write("/var/lib/swizzin/unit-state", "nginx.service inactive\n"+tc.unit+" active\n")
			reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
			inv, err := reader.Observe(context.Background())
			if err != nil {
				t.Fatalf("Observe: %v", err)
			}
			if inv.Activity.State != "running" {
				t.Fatalf("Activity.State = %q, want running while %s is active; stop = %v", inv.Activity.State, tc.unit, inv.Activity.Stop.Commands)
			}
			if !strings.Contains(strings.Join(inv.Activity.Stop.Commands, " "), tc.unit) {
				t.Fatalf("stop recipe %v omits active unit %s", inv.Activity.Stop.Commands, tc.unit)
			}
			for _, cmd := range inv.Activity.Stop.Commands {
				if strings.Contains(cmd, "@.") {
					t.Fatalf("stop recipe %v includes a template unit: %s", inv.Activity.Stop.Commands, cmd)
				}
			}
		})
	}
}

func TestSystemOwnedAppsUseTheBoxOwner(t *testing.T) {
	cases := []struct {
		name string
		set  func(*fixture)
	}{
		{"tautulli", func(f *fixture) {
			f.lock("tautulli")
			f.write("/opt/tautulli/config.ini", "http_port = 8181\n")
			f.unit("tautulli.service", "[Service]\nUser=tautulli\n")
		}},
		{"plex", func(f *fixture) {
			f.lock("plex")
			f.mkdir("/var/lib/plexmediaserver/Library/Application Support/Plex Media Server")
			f.unit("plexmediaserver.service", "[Service]\nUser=plex\n")
		}},
		{"jfago", func(f *fixture) {
			f.lock("jfago")
			f.write("/opt/jfago/config/config.ini", "[ui]\nport = 8056\n")
			f.unit("jfago.service", "[Service]\nUser=jfago\n")
		}},
		{"bazarr", func(f *fixture) {
			f.lock("bazarr")
			f.write("/opt/bazarr/data/config/config.yaml", "general:\n  port: 6767\n")
			f.write("/opt/bazarr/data/db/bazarr.db", "x")
			f.unit("bazarr.service", "[Service]\nUser=alice\n")
		}},
		{"jellyfin", func(f *fixture) {
			f.lock("jellyfin")
			f.mkdir("/etc/jellyfin")
			f.mkdir("/var/lib/jellyfin/data")
			f.write("/var/lib/jellyfin/data/jellyfin.db", "x")
			f.unit("jellyfin.service", "[Service]\nUser=jellyfin\n")
		}},
		{"emby", func(f *fixture) {
			f.lock("emby")
			f.mkdir("/var/lib/emby/config")
			f.mkdir("/var/lib/emby/data")
			f.write("/var/lib/emby/data/library.db", "x")
			f.unit("emby-server.service", "[Service]\nUser=emby\n")
		}},
	}
	catalog := map[string]string{"jfago": "jfa-go"}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.lock("qbittorrent")
			f.write("/home/alice/.config/qBittorrent/qBittorrent.conf",
				"[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/alice/torrents/qbittorrent\n")
			f.mkdir("/home/alice/torrents/qbittorrent")
			f.unit("qbittorrent@alice.service", "[Service]\nUser=%i\n")
			tc.set(f)
			reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
			res, err := readFixture(t, f, reader, nil)
			if err != nil {
				t.Fatalf("discover.Read refused single-user box with %s: %v", tc.name, err)
			}
			key := tc.name
			if v, ok := catalog[tc.name]; ok {
				key = v
			}
			if app, ok := res.Plan.Apps[key]; !ok || app.Source != tc.name {
				t.Fatalf("%s not planned: %v", tc.name, res.Plan.Apps)
			}
			invApp, _ := res.Inventory.App(key)
			if !invApp.Owner.Known || invApp.Owner.Name != "alice" {
				t.Fatalf("%s owner = %+v, want alice", tc.name, invApp.Owner)
			}
		})
	}
}

func TestMissingStoredPathsAreRead(t *testing.T) {
	t.Run("calibreweb app.db", func(t *testing.T) {
		f := newFixture(t)
		f.lock("calibreweb")
		f.write("/var/lib/swizzin/db/calibre/library_user", "alice\n")
		f.write("/opt/calibreweb/.key", "key")
		f.sqlite("/opt/calibreweb/app.db",
			`CREATE TABLE settings (id INTEGER PRIMARY KEY, config_port INTEGER, config_calibre_dir TEXT)`,
			`INSERT INTO settings (id, config_port, config_calibre_dir) VALUES (1, 8083, '/home/alice/Calibre Library')`)
		f.mkdir("/home/alice/Calibre Library")
		f.unit("calibreweb.service", "[Service]\nUser=calibreweb\n")
		reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
		res, err := readFixture(t, f, reader, nil)
		if err != nil {
			t.Fatalf("discover.Read: %v", err)
		}
		var moved bool
		for _, m := range res.Plan.HomeMoves {
			if m.From == "/home/alice/Calibre Library" {
				moved = true
			}
		}
		if !moved {
			t.Fatalf("calibre-web library is not a home move: %+v", res.Plan.HomeMoves)
		}
	})
	t.Run("sabnzbd tilde paths", func(t *testing.T) {
		f := newFixture(t)
		f.lock("sabnzbd")
		f.write("/home/alice/.config/sabnzbd/sabnzbd.ini",
			"[misc]\nport = 65080\ndownload_dir = ~/Downloads/incomplete\ncomplete_dir = ~/Downloads/complete\n")
		f.mkdir("/home/alice/Downloads/complete")
		f.mkdir("/home/alice/Downloads/incomplete")
		f.unit("sabnzbd.service", "[Service]\nUser=alice\n")
		reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
		res, err := readFixture(t, f, reader, nil)
		if err != nil {
			t.Fatalf("discover.Read: %v", err)
		}
		found := false
		for _, m := range res.Plan.HomeMoves {
			if m.From == "/home/alice/Downloads" {
				found = true
			}
		}
		if !found {
			t.Fatalf("sabnzbd's ~/Downloads is not a home move: %+v", res.Plan.HomeMoves)
		}
	})
	t.Run("jackett blackhole", func(t *testing.T) {
		f := newFixture(t)
		f.lock("jackett")
		f.write("/home/alice/.config/Jackett/ServerConfig.json",
			`{"Port":9117,"BasePathOverride":"/jackett","BlackholeDir":"/home/alice/watch"}`+"\n")
		f.mkdir("/home/alice/watch")
		f.unit("jackett@alice.service", "[Service]\nUser=%i\n")
		reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
		res, err := readFixture(t, f, reader, nil)
		if err != nil {
			t.Fatalf("discover.Read: %v", err)
		}
		found := false
		for _, m := range res.Plan.HomeMoves {
			if m.From == "/home/alice/watch" {
				found = true
			}
		}
		if !found {
			t.Fatalf("jackett BlackholeDir is not a home move: %+v", res.Plan.HomeMoves)
		}
	})
}

func TestStoredPathHomeOwnership(t *testing.T) {
	t.Run("second user data outside home", func(t *testing.T) {
		f := newFixture(t)
		f.lock("qbittorrent")
		f.write("/home/alice/.config/qBittorrent/qBittorrent.conf",
			"[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/srv/bob/torrents/qbittorrent\n")
		f.mkdir("/srv/bob/torrents/qbittorrent")
		f.unit("qbittorrent@alice.service", "[Service]\nUser=%i\n")
		appendPasswd(t, f, "bob:x:1002:1002:Bob:/srv/bob:/bin/bash")
		reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
		_, err := readFixture(t, f, reader, nil)
		if err == nil || !strings.Contains(err.Error(), "swizzin users") || !strings.Contains(err.Error(), "bob") {
			t.Fatalf("refusal = %v, want the multi-user line naming alice and bob", err)
		}
	})
	t.Run("passwd home data uses multi-user line", func(t *testing.T) {
		f := newFixture(t)
		f.lock("qbittorrent")
		f.write("/home/alice/.config/qBittorrent/qBittorrent.conf",
			"[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/bob/torrents/qbittorrent\n")
		f.mkdir("/home/bob/torrents/qbittorrent")
		appendPasswd(t, f, "bob:x:1002:1002:Bob:/home/bob:/bin/bash")
		f.unit("qbittorrent@alice.service", "[Service]\nUser=%i\n")
		reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
		_, err := readFixture(t, f, reader, nil)
		want := "this box has 2 swizzin users: box migrates a single-user box today; multi-user migration comes with `box adduser` (users: alice, bob)"
		if err == nil || err.Error() != want {
			t.Fatalf("refusal = %v, want exact %q", err, want)
		}
	})
	t.Run("non-passwd home directory is outside data", func(t *testing.T) {
		f := newFixture(t)
		f.lock("sonarr")
		f.owner("sonarr", "alice")
		f.write("/home/alice/.config/Sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
		f.sqlite("/home/alice/.config/Sonarr/sonarr.db",
			`CREATE TABLE "RootFolders" ("Id" INTEGER PRIMARY KEY, "Path" TEXT NOT NULL)`,
			`INSERT INTO "RootFolders" ("Path") VALUES ('/home/media/library')`)
		f.mkdir("/home/media/library")
		reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
		if _, err := readFixture(t, f, reader, nil); err != nil {
			t.Fatalf("single-user box falsely refused data under /home/media: %v", err)
		}
	})
}

func TestJellyfinRootDefaultIsMapped(t *testing.T) {
	f := newFixture(t)
	f.lock("jellyfin")
	f.owner("jellyfin", "alice")
	f.write("/etc/jellyfin/network.xml", `<NetworkConfiguration><HttpServerPortNumber>8096</HttpServerPortNumber></NetworkConfiguration>`)
	f.sqlite("/var/lib/jellyfin/data/jellyfin.db", `CREATE TABLE "BaseItems" ("Id" TEXT, "Path" TEXT, "Data" TEXT)`)
	f.write("/var/lib/jellyfin/root/default/Movies/options.xml", "<LibraryOptions/>\n")
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	res, err := readFixture(t, f, reader, nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	app, ok := res.Inventory.App("jellyfin")
	if !ok {
		t.Fatal("inventory has no jellyfin")
	}
	found := false
	for _, e := range app.Config.Entries {
		if e.From == "/var/lib/jellyfin/root" || strings.HasPrefix(e.From, "/var/lib/jellyfin/root/") {
			found = true
		}
	}
	if !found {
		t.Fatalf("jellyfin ConfigTree omits /var/lib/jellyfin/root: %+v", app.Config.Entries)
	}
}

func TestMultipleMediaFoldersEmitAValidPlan(t *testing.T) {
	f := singleUserFixture(t)
	f.lock("radarr")
	f.owner("radarr", "alice")
	f.write("/home/alice/.config/Radarr/config.xml", "<Config><Port>7878</Port></Config>\n")
	f.mkdir("/home/alice/Films")
	f.write("/home/alice/Films/movie.mkv", "data")
	f.sqlite("/home/alice/.config/Radarr/radarr.db",
		`CREATE TABLE "RootFolders" ("Id" INTEGER PRIMARY KEY, "Path" TEXT NOT NULL)`,
		`INSERT INTO "RootFolders" ("Path") VALUES ('/home/alice/Films')`)
	f.unit("radarr.service", "[Service]\nUser=alice\nExecStart=/usr/bin/radarr\n")
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	res, err := readFixture(t, f, reader, nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	raw, err := yaml.Marshal(res.Plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Parse(raw); err != nil {
		t.Fatalf("discover emitted a plan plan.Parse refuses: %v\n%s", err, raw)
	}
	if got, ok := res.Plan.Rewrite("sonarr", "/home/alice/Media/TV/show.mkv"); !ok || got != "/data/media/tv/show.mkv" {
		t.Errorf("sonarr rewrite = %q (%v), want /data/media/tv/show.mkv", got, ok)
	}
	if got, ok := res.Plan.Rewrite("radarr", "/home/alice/Films/movie.mkv"); !ok || got != "/data/media/movies/movie.mkv" {
		t.Errorf("radarr rewrite = %q (%v), want /data/media/movies/movie.mkv", got, ok)
	}
}

func TestSymlinkHomeTreeIsRefused(t *testing.T) {
	f := newFixture(t)
	f.lock("sonarr")
	f.owner("sonarr", "alice")
	f.write("/home/alice/.config/Sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.sqlite("/home/alice/.config/Sonarr/sonarr.db",
		`CREATE TABLE "RootFolders" ("Id" INTEGER PRIMARY KEY, "Path" TEXT NOT NULL)`,
		`INSERT INTO "RootFolders" ("Path") VALUES ('/home/alice/Media/TV')`)
	f.unit("sonarr.service", "[Service]\nUser=alice\nExecStart=/usr/bin/sonarr\n")
	f.mkdir("/mnt/media/TV")
	f.write("/mnt/media/TV/show.mkv", "data")
	if err := os.Symlink(f.path("/mnt/media"), f.path("/home/alice/Media")); err != nil {
		t.Fatal(err)
	}
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	_, err := readFixture(t, f, reader, nil)
	if err == nil || !strings.Contains(err.Error(), "is a link to") {
		t.Fatalf("discover.Read = %v, want the symlink home-move refusal", err)
	}
}

func TestExtraRootSameBasenameMountIsDeterministic(t *testing.T) {
	seen := map[string]bool{}
	for i := 0; i < 12; i++ {
		f := singleUserFixture(t)
		f.write("/home/alice/.config/qBittorrent/qBittorrent.conf",
			"[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/alice/torrents/qbittorrent/\nDownloads\\TempPath=/mnt/a/library\nDownloads\\FinishedTorrentExportDir=/mnt/b/library\n")
		f.mkdir("/mnt/a/library")
		f.mkdir("/mnt/b/library")
		reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
		res, err := readFixture(t, f, reader, map[string]uint64{"/mnt/a/library": 200, "/mnt/b/library": 300})
		if err != nil {
			t.Fatalf("discover.Read: %v", err)
		}
		var aMount, bMount string
		for _, d := range res.Plan.Data {
			switch d.Root {
			case "/mnt/a/library":
				aMount = d.Mount
			case "/mnt/b/library":
				bMount = d.Mount
			}
		}
		seen[aMount+"/"+bMount] = true
	}
	if len(seen) != 1 || !seen["library/library-2"] {
		t.Fatalf("mount names are nondeterministic: %v", seen)
	}
}

func TestExtraRootMarkerIsCheckedUnderTheSourceRoot(t *testing.T) {
	f := singleUserFixture(t)
	f.sqlite("/home/alice/.config/Sonarr/sonarr.db",
		`DELETE FROM "RootFolders"`,
		`INSERT INTO "RootFolders" ("Path") VALUES ('/mnt/library')`)
	f.mkdir("/mnt/library")
	f.mkdir("/mnt/library/.ssh")
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	_, err := readFixture(t, f, reader, map[string]uint64{"/mnt/library": 200})
	if err == nil || !strings.Contains(err.Error(), ".ssh") {
		t.Fatalf("discover.Read = %v, want the fixture .ssh marker refusal", err)
	}
}

func TestSrvFallbackRefusalNamesNoMissingFlags(t *testing.T) {
	f := singleUserFixture(t)
	appendPasswd(t, f, "srvuser:x:1003:1003:Srv:/srv:/bin/bash")
	mounts := []seedpath.Mount{{Major: 8, Minor: 1, Point: "/", FSType: "ext4"}}
	reader := NewWith(Options{Root: f.root, Mounts: mounts})
	_, err := readFixture(t, f, reader, nil)
	if err == nil || !strings.Contains(err.Error(), "/srv is the login home of srvuser") {
		t.Fatalf("discover.Read = %v, want the /srv refusal", err)
	}
	if strings.Contains(err.Error(), "--config-path") || strings.Contains(err.Error(), "--data-path") {
		t.Fatalf("refusal names flags migrate discover does not have or ignores: %v", err)
	}
}

func TestStoredPathUnderChosenDataRootIsRewritten(t *testing.T) {
	f := newFixture(t)
	f.lock("qbittorrent")
	f.write("/home/alice/.config/qBittorrent/qBittorrent.conf",
		"[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/s5n/alice/data/downloads/already\n")
	f.mkdir("/home/s5n/alice/data/downloads/already")
	f.write("/etc/nginx/apps/qbittorrent.conf", "location /qbittorrent {\n  proxy_pass http://127.0.0.1:8081;\n}\n")
	f.unit("qbittorrent@alice.service", "[Service]\nUser=%i\n")
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	res, err := readFixture(t, f, reader, nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	stored := "/home/s5n/alice/data/downloads/already"
	if got, ok := res.Plan.Rewrite("qbittorrent", stored); !ok || got != "/data/downloads/already" {
		t.Fatalf("Rewrite(%s) = %q (%v), want /data/downloads/already; rules %+v", stored, got, ok, res.Plan.Apps["qbittorrent"].Paths)
	}
	raw, err := yaml.Marshal(res.Plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Parse(raw); err != nil {
		t.Fatalf("plan.Parse: %v\n%s", err, raw)
	}
}

func TestRtorrentSessionPathRoundTripsWithHomeMove(t *testing.T) {
	f := newFixture(t)
	f.lock("rtorrent")
	f.write("/home/alice/.rtorrent.rc", "session.path.set = /home/alice/.session\nnetwork.port_range.set = 50100-50100\ndirectory.default.set = /home/alice/torrents/rtorrent\n")
	f.mkdir("/home/alice/.session")
	f.mkdir("/home/alice/torrents/rtorrent")
	f.unit("rtorrent@alice.service", "[Service]\nUser=%i\n")
	f.write("/etc/nginx/apps/rutorrent.conf", "location /rutorrent {\n  auth_basic \"What's the password?\";\n}\n")
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	res, err := readFixture(t, f, reader, nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	raw, err := yaml.Marshal(res.Plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Parse(raw); err != nil {
		t.Fatalf("discovered plan does not round-trip: %v\n%s", err, raw)
	}
	if got, ok := res.Plan.Rewrite("rtorrent", "/home/alice/.session"); !ok || got != "/config/sessions" {
		t.Fatalf("Rewrite(/home/alice/.session) = %q (%v), want /config/sessions", got, ok)
	}
}

func TestRtorrentRelativeSessionPathInConfigTree(t *testing.T) {
	f := newFixture(t)
	f.lock("rtorrent")
	f.write("/home/alice/.rtorrent.rc", "session.path.set = ./session\nnetwork.port_range.set = 50100-50100\n")
	f.mkdir("/home/alice/session")
	f.unit("rtorrent@alice.service", "[Service]\nUser=%i\n")
	f.write("/etc/nginx/apps/rutorrent.conf", "location /rutorrent {\n  auth_basic \"What's the password?\";\n}\n")
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	res, err := readFixture(t, f, reader, nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	app, ok := res.Inventory.App("rtorrent")
	if !ok {
		t.Fatalf("inventory has no rtorrent")
	}
	found := false
	for _, e := range app.Config.Entries {
		if e.From == "/home/alice/session" && e.To == "session" && e.Dir {
			found = true
		}
	}
	if !found {
		t.Fatalf("rtorrent ConfigTree omits the relative session directory: %+v", app.Config.Entries)
	}
	if got, ok := res.Plan.Rewrite("rtorrent", "/home/alice/session"); !ok || got != "/config/sessions" {
		t.Fatalf("Rewrite(/home/alice/session) = %q (%v), want /config/sessions", got, ok)
	}
}

//nolint:gocognit // one test walks both custom session path shapes end to end.
func TestRtorrentCustomSessionMagnetPlaceholderIsConfigNotData(t *testing.T) {
	for _, tc := range []struct{ name, dir string }{
		{"dot session dir", "/home/alice/.session"},
		{"plain session dir", "/home/alice/session"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			f.lock("rtorrent")
			f.write("/home/alice/.rtorrent.rc", "session.path.set = "+tc.dir+"\nnetwork.port_range.set = 50100-50100\n")
			f.mkdir(tc.dir)
			rel := strings.TrimPrefix(tc.dir, "/home/alice/")
			v := bencode.Value{Kind: bencode.Dict, Dict: []bencode.Field{
				{Key: []byte("info"), Value: bencode.Value{Kind: bencode.Dict, Dict: []bencode.Field{
					{Key: []byte("name"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte("Show")}},
				}}},
				{Key: []byte("rtorrent"), Value: bencode.Value{Kind: bencode.Dict, Dict: []bencode.Field{
					{Key: []byte("directory"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte(tc.dir)}},
					{Key: []byte("state"), Value: bencode.Value{Kind: bencode.Int, Int: 1}},
				}}},
			}}
			raw, err := bencode.Encode(v)
			if err != nil {
				t.Fatal(err)
			}
			f.write(path.Join(tc.dir, "abc.torrent.rtorrent"), string(raw))
			f.write(path.Join(tc.dir, "abc.meta"), "magnet metadata\n")
			f.unit("rtorrent@alice.service", "[Service]\nUser=%i\n")
			f.write("/etc/nginx/apps/rutorrent.conf", "location /rutorrent {\n  auth_basic \"What's the password?\";\n}\n")
			reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
			res, err := readFixture(t, f, reader, nil)
			if err != nil {
				t.Fatalf("discover.Read refused the custom-session magnet fixture: %v", err)
			}
			for _, m := range res.Plan.HomeMoves {
				if m.From == tc.dir || strings.HasPrefix(m.From, tc.dir+"/") {
					t.Fatalf("the session directory became a home move: %+v", res.Plan.HomeMoves)
				}
			}
			if got, ok := res.Plan.Rewrite("rtorrent", tc.dir); !ok || got != "/config/sessions" {
				t.Fatalf("Rewrite(%s) = %q (%v), want /config/sessions", tc.dir, got, ok)
			}
			app, _ := res.Inventory.App("rtorrent")
			found := false
			for _, e := range app.Config.Entries {
				if e.From == tc.dir && e.To == rel && e.Dir {
					found = true
				}
			}
			if !found {
				t.Fatalf("ConfigTree omits %s -> %s: %+v", tc.dir, rel, app.Config.Entries)
			}
			rawPlan, err := yaml.Marshal(res.Plan)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := plan.Parse(rawPlan); err != nil {
				t.Fatalf("discovered plan does not round-trip: %v\n%s", err, rawPlan)
			}
		})
	}
}

func TestRtorrentSessionPathOutsideHomeIsRefused(t *testing.T) {
	for _, bad := range []string{"/etc", "/home/alice/../../etc"} {
		t.Run(bad, func(t *testing.T) {
			f := newFixture(t)
			f.lock("rtorrent")
			f.write("/home/alice/.rtorrent.rc", "session.path.set = "+bad+"\nnetwork.port_range.set = 50100-50100\n")
			f.unit("rtorrent@alice.service", "[Service]\nUser=%i\n")
			f.write("/etc/nginx/apps/rutorrent.conf", "location /rutorrent {\n  auth_basic \"What's the password?\";\n}\n")
			reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
			_, err := readFixture(t, f, reader, nil)
			if err == nil || !strings.Contains(err.Error(), "outside /home/alice") {
				t.Fatalf("discover.Read = %v, want the outside-home refusal", err)
			}
		})
	}
}

func TestRtorrentCustomSessionPathIsInConfigTreeAndPlan(t *testing.T) {
	f := newFixture(t)
	f.lock("rtorrent")
	f.write("/home/alice/.rtorrent.rc", "session.path.set = /home/alice/.session\nnetwork.port_range.set = 50100-50100\n")
	f.mkdir("/home/alice/.session")
	f.unit("rtorrent@alice.service", "[Service]\nUser=%i\n")
	f.write("/etc/nginx/apps/rutorrent.conf", "location /rutorrent {\n  auth_basic \"What's the password?\";\n}\n")
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	res, err := readFixture(t, f, reader, nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	app, ok := res.Inventory.App("rtorrent")
	if !ok {
		t.Fatalf("inventory has no rtorrent: %+v", res.Inventory.Apps)
	}
	foundEntry := false
	for _, e := range app.Config.Entries {
		if e.From == "/home/alice/.session" && e.To == ".session" && e.Dir {
			foundEntry = true
		}
	}
	if !foundEntry {
		t.Fatalf("rtorrent ConfigTree omits the rc session directory: %+v", app.Config.Entries)
	}
	planApp, ok := res.Plan.Apps["rtorrent"]
	if !ok {
		t.Fatalf("plan has no rtorrent app: %v", sortedAppNames(res.Plan))
	}
	foundRule := false
	for _, r := range planApp.Paths {
		if r.From == "/home/alice/.session" && r.To == "/config/sessions" {
			foundRule = true
		}
	}
	if !foundRule {
		t.Fatalf("rtorrent path rules omit /home/alice/.session -> /config/sessions: %+v", planApp.Paths)
	}
	if got, ok := res.Plan.Rewrite("rtorrent", "/home/alice/.session"); !ok || got != "/config/sessions" {
		t.Fatalf("Rewrite(/home/alice/.session) = %q (%v), want /config/sessions", got, ok)
	}
}

// https://github.com/swizzin/swizzin/blob/master/scripts/install/rtorrent.sh, _rconf and _makedirs.
const swizzinRtorrentRC = `# -- START HERE --
directory.default.set = /home/alice/torrents/rtorrent
encoding.add = UTF-8
encryption = allow_incoming,try_outgoing,enable_retry
execute.nothrow = chmod,777,/home/alice/.config/rpc.socket
execute.nothrow = chmod,777,/home/alice/.sessions
network.port_random.set = yes
network.port_range.set = 50100-51600
network.scgi.open_local = /var/run/alice/.rtorrent.sock
schedule2 = chmod_scgi_socket, 0, 0, "execute2=chmod,\"g+w,o=\",/var/run/alice/.rtorrent.sock"
network.tos.set = throughput
pieces.hash.on_completion.set = no
schedule = watch_directory,5,5,load.start=/home/alice/rwatch/*.torrent
session.path.set = /home/alice/.sessions/
schedule2 = session_save, 1200, 3600, ((session.save))
method.set_key = event.download.inserted, 2_save_session, ((d.save_full_session))
execute = {sh,-c,/usr/bin/php /srv/rutorrent/php/initplugins.php alice &}
# -- END HERE --
`

func TestStockSwizzinRtorrentMakesAPlan(t *testing.T) {
	f := newFixture(t)
	f.lock("rtorrent")
	f.write("/home/alice/.rtorrent.rc", swizzinRtorrentRC)
	f.mkdir("/home/alice/torrents/rtorrent")
	f.mkdir("/home/alice/.sessions")
	f.mkdir("/home/alice/rwatch")
	f.unit("rtorrent@alice.service", "[Service]\nUser=%i\n")
	f.write("/etc/nginx/apps/rutorrent.conf", "location /rutorrent {\n  auth_basic \"What's the password?\";\n}\n")
	res, err := readFixture(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	raw, err := yaml.Marshal(res.Plan)
	if err != nil {
		t.Fatal(err)
	}
	p, err := plan.Parse(raw)
	if err != nil {
		t.Fatalf("the plan does not read back: %v\n%s", err, raw)
	}
	for from, to := range map[string]string{
		"/home/alice/rwatch/*.torrent":  "/data/downloads/rwatch/*.torrent",
		"/home/alice/torrents/rtorrent": "/data/downloads/torrents/rtorrent",
		"/home/alice/.sessions":         "/config/sessions",
	} {
		if got, ok := p.Rewrite("rtorrent", from); !ok || got != to {
			t.Errorf("Rewrite(%s) = %q (%v), want %s", from, got, ok, to)
		}
	}
}

// https://github.com/nzbgetcom/nzbget/blob/main/linux/build-nzbget.sh sets these three paths, and
// https://github.com/swizzin/swizzin/blob/master/scripts/install/nzbget.sh unpacks them into ~/nzbget.
func TestStockSwizzinNZBGetMovesOnlyItsDownloads(t *testing.T) {
	f := newFixture(t)
	f.lock("nzbget")
	f.write("/home/alice/nzbget/nzbget.conf", "MainDir=${AppDir}/downloads\nDestDir=${MainDir}/completed\nInterDir=${MainDir}/intermediate\nScriptDir=${AppDir}/scripts\nControlPort=6789\n")
	f.write("/home/alice/nzbget/nzbget", "the program")
	f.write("/home/alice/nzbget/scripts/EMail.py", "a script")
	f.write("/home/alice/nzbget/downloads/completed/show.mkv", "a file")
	f.mkdir("/home/alice/nzbget/downloads/intermediate")
	f.unit("nzbget@alice.service", "[Service]\nUser=%i\n")
	res, err := readFixture(t, f, NewWith(Options{Root: f.root, Mounts: fixtureMounts()}), nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	moved := map[string]bool{}
	for _, m := range res.Plan.HomeMoves {
		moved[m.From] = true
	}
	if !moved["/home/alice/nzbget/downloads"] || moved["/home/alice/nzbget"] {
		t.Errorf("moves = %+v, want the downloads folder and not the app around it", res.Plan.HomeMoves)
	}
	raw, err := yaml.Marshal(res.Plan)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := plan.Parse(raw); err != nil {
		t.Fatalf("the plan does not read back: %v\n%s", err, raw)
	}
	for _, app := range res.Inventory.Apps {
		if app.Name != "nzbget" {
			continue
		}
		for _, e := range app.Config.Entries {
			if e.Dir && e.From != "/home/alice/nzbget/scripts" {
				t.Errorf("the snapshot copies %s, downloads and all", e.From)
			}
		}
	}
}
