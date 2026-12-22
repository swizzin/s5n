package swizzin

import (
	"context"
	"errors"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/migrate/discover"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
	"github.com/swizzin/s5n/internal/seedpath"
)

const (
	canaryMaster = "CANARY-MASTER-PASSWORD-3f6a"
	canaryAlice  = "CANARY-ALICE-PASSWORD-9c2d"
	canaryHTTP   = "CANARY-HTPASSWD-HASH-77e1"
)

// fixture is a swizzin-shaped host tree under a temporary root.
type fixture struct {
	t    *testing.T
	root string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	f := &fixture{t: t, root: t.TempDir()}
	f.mkdir("/install")
	f.mkdir("/etc")
	f.mkdir("/home/alice")
	f.mkdir("/home/carol")
	f.mkdir("/root")
	f.mkdir("/etc/htpasswd.d")
	f.mkdir("/var/lib/swizzin/db")
	f.mkdir("/etc/systemd/system")
	f.mkdir("/etc/nginx/apps")
	f.mkdir("/etc/nginx/conf.d")
	f.write("/etc/passwd", strings.Join([]string{
		"root:x:0:0:root:/root:/bin/bash",
		"alice:x:1000:1000:Alice:/home/alice:/bin/bash",
		"carol:x:1001:1001:Carol:/home/carol:/bin/bash",
		"plex:x:109:109:Plex:/var/lib/plexmediaserver:/usr/sbin/nologin",
		"",
	}, "\n"))
	// Credential canaries: the reader must never open or carry them.
	f.write("/root/.master.info", "admin:"+canaryMaster+"\n")
	f.write("/root/alice.info", "alice:"+canaryAlice+"\n")
	f.write("/etc/htpasswd", "alice:"+canaryHTTP+"\n")
	f.write("/etc/htpasswd.d/htpasswd.alice", "alice:"+canaryHTTP+"\n")
	f.lock("nginx")
	f.unit("nginx.service", "User=root\nExecStart=/usr/sbin/nginx\n")
	f.unitState("nginx.service", "active")
	return f
}

func (f *fixture) path(logical string) string {
	return filepath.Join(f.root, filepath.FromSlash(strings.TrimPrefix(logical, "/")))
}

func (f *fixture) mkdir(logical string) {
	f.t.Helper()
	if err := os.MkdirAll(f.path(logical), 0o755); err != nil {
		f.t.Fatalf("mkdir %s: %v", logical, err)
	}
}

func (f *fixture) write(logical, content string) {
	f.t.Helper()
	p := f.path(logical)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatalf("mkdir for %s: %v", logical, err)
	}
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		f.t.Fatalf("write %s: %v", logical, err)
	}
}

func (f *fixture) lock(name string) {
	f.t.Helper()
	f.write("/install/."+name+".lock", "")
}

func (f *fixture) unit(name, body string) {
	f.t.Helper()
	f.write("/etc/systemd/system/"+name, body)
}

func (f *fixture) unitState(name, state string) {
	f.t.Helper()
	p := f.path("/var/lib/swizzin/unit-state")
	prev, _ := os.ReadFile(p)
	if err := os.WriteFile(p, append(prev, []byte(name+" "+state+"\n")...), 0o644); err != nil {
		f.t.Fatal(err)
	}
}

//nolint:unparam // the fixture names the same sonarr owner in every test.
func (f *fixture) owner(app, owner string) {
	f.t.Helper()
	f.write("/var/lib/swizzin/db/"+app+"/owner", owner+"\n")
}

func (f *fixture) sqlite(logical string, stmts ...string) {
	f.t.Helper()
	p := f.path(logical)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		f.t.Fatal(err)
	}
	if _, err := os.Stat(p); errors.Is(err, os.ErrNotExist) {
		if err := os.WriteFile(p, nil, 0o644); err != nil {
			f.t.Fatal(err)
		}
	}
	db, err := sqlitedb.OpenReadWrite(context.Background(), p)
	if err != nil {
		f.t.Fatalf("sqlite %s: %v", logical, err)
	}
	defer db.Close()
	for _, stmt := range stmts {
		if _, err := db.Exec(stmt); err != nil {
			f.t.Fatalf("sqlite %s: %s: %v", logical, stmt, err)
		}
	}
}

// singleUserFixture is the representative swizzin box: qBittorrent + a second
// download client (Transmission), Sonarr with a library folder in the home,
// installed nginx, non-catalog locks and unit states.
func singleUserFixture(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.lock("qbittorrent")
	f.lock("transmission")
	f.lock("sonarr")
	for _, lock := range []string{"airsonic", "quassel", "wireguard", "filebrowser"} {
		f.lock(lock)
	}
	f.write("/home/alice/.config/qBittorrent/qBittorrent.conf",
		"[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/alice/torrents/qbittorrent/\n")
	f.mkdir("/home/alice/torrents/qbittorrent")
	f.write("/home/alice/torrents/qbittorrent/a.mkv", "data")
	f.write("/home/alice/.config/transmission-daemon/settings.json",
		`{"rpc-port":9091,"download-dir":"/home/alice/transmission/downloads","incomplete-dir":"/home/alice/transmission/incomplete","watch-dir":"/home/alice/transmission/watch","rpc-url":"/transmission/"}`+"\n")
	f.mkdir("/home/alice/transmission/downloads")
	f.mkdir("/home/alice/transmission/incomplete")
	f.mkdir("/home/alice/transmission/watch")
	f.write("/home/alice/.config/Sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.mkdir("/home/alice/Media/TV")
	f.write("/home/alice/Media/TV/show.mkv", "data")
	f.sqlite("/home/alice/.config/Sonarr/sonarr.db",
		`CREATE TABLE "RootFolders" ("Id" INTEGER PRIMARY KEY, "Path" TEXT NOT NULL)`,
		`INSERT INTO "RootFolders" ("Path") VALUES ('/home/alice/Media/TV')`)
	f.owner("sonarr", "alice")
	f.unit("qbittorrent@alice.service", "[Service]\nUser=%i\nExecStart=/usr/bin/qbittorrent-nox\n")
	f.unit("transmission@alice.service", "[Service]\nUser=%i\nExecStart=/usr/bin/transmission-daemon\n")
	f.unit("sonarr.service", "[Service]\nUser=alice\nExecStart=/usr/bin/sonarr -data=/home/alice/.config/Sonarr\n")
	f.unitState("qbittorrent@alice.service", "inactive")
	f.unitState("transmission@alice.service", "inactive")
	f.unitState("sonarr.service", "inactive")
	f.write("/etc/nginx/apps/qbittorrent.conf", "location /qbittorrent {\n  proxy_pass http://127.0.0.1:8081;\n}\n")
	f.write("/etc/nginx/apps/transmission.conf", "location /transmission {\n  proxy_pass http://127.0.0.1:9091;\n}\n")
	f.write("/etc/nginx/apps/sonarr.conf", "location /sonarr {\n  proxy_pass http://127.0.0.1:8989;\n}\n")
	f.write("/etc/nginx/conf.d/alice.qbittorrent.conf", "upstream alice.qbittorrent {\n  server 127.0.0.1:8081;\n}\nlocation /qbittorrent {\n  proxy_pass http://alice.qbittorrent;\n}\n")
	f.write("/etc/nginx/conf.d/alice.transmission.conf", "upstream alice.transmission {\n  server 127.0.0.1:9091;\n}\n")
	return f
}

func fixtureMounts() []seedpath.Mount {
	return []seedpath.Mount{
		{Major: 8, Minor: 1, Point: "/", FSType: "ext4"},
		{Major: 8, Minor: 2, Point: "/home", FSType: "ext4"},
	}
}

func fixtureDevice(overrides map[string]uint64) func(string) (uint64, error) {
	return func(p string) (uint64, error) {
		for prefix, dev := range overrides {
			if p == prefix || strings.HasPrefix(p, prefix+"/") {
				return dev, nil
			}
		}
		return 100, nil
	}
}

func fixtureRootDir(root string) func(string) string {
	return func(p string) string {
		p = path.Clean(p)
		for {
			if info, err := os.Stat(filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(p, "/")))); err == nil && info.IsDir() {
				return p
			}
			parent := path.Dir(p)
			if parent == p {
				return p
			}
			p = parent
		}
	}
}

func readFixture(t *testing.T, f *fixture, reader *Reader, overrides map[string]uint64) (discover.Result, error) {
	t.Helper()
	opts := discover.Options{
		Config:     discover.HostConfig{Root: f.root},
		Categories: map[string]string{"sonarr": "tv", "radarr": "movies", "lidarr": "music"},
		TempDir:    t.TempDir(),
		MachineID:  "machine-id-fixture",
		Now:        func() time.Time { return time.Date(2026, 12, 20, 12, 0, 0, 0, time.UTC) },
		Device:     fixtureDevice(overrides),
		RootDir:    fixtureRootDir(f.root),
	}
	return discover.Read(context.Background(), reader, opts)
}

func assertNoCanary(t *testing.T, text string) {
	t.Helper()
	for _, sentinel := range []string{canaryMaster, canaryAlice, canaryHTTP} {
		if strings.Contains(text, sentinel) {
			t.Fatalf("canary sentinel %s leaked into output:\n%s", sentinel, text)
		}
	}
}

//nolint:gocognit // one golden test walks the plan, inventory, rules, canaries and round trip.
func TestSingleUserFixtureGoldenPlan(t *testing.T) {
	f := singleUserFixture(t)
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	res, err := readFixture(t, f, reader, nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	p := res.Plan
	if p.Version != plan.Version {
		t.Fatalf("version = %d, want %d", p.Version, plan.Version)
	}
	if p.Source == nil || len(p.Source.Kinds) != 1 || p.Source.Kinds[0] != plan.Swizzin {
		t.Fatalf("source = %+v, want kind swizzin", p.Source)
	}
	if p.Source.Owner == nil || p.Source.Owner.UID != 1000 || p.Source.Owner.GID != 1000 {
		t.Fatalf("source owner = %+v, want 1000:1000", p.Source.Owner)
	}
	for _, name := range []string{"qbittorrent", "sonarr", "transmission"} {
		app, ok := p.Apps[name]
		if !ok {
			t.Fatalf("plan app %s missing: %v", name, sortedAppNames(p))
		}
		if app.Kind != plan.Swizzin || app.Source != name {
			t.Errorf("%s kind/source = %q/%q, want swizzin/%s", name, app.Kind, app.Source, name)
		}
	}
	if got := p.Apps["qbittorrent"]; len(got.Ports) != 1 || got.Ports[0] != 8081 {
		t.Errorf("qbittorrent ports = %v, want [8081]", got.Ports)
	}
	if got := p.Apps["transmission"]; len(got.Ports) != 1 || got.Ports[0] != 9091 {
		t.Errorf("transmission ports = %v, want [9091]", got.Ports)
	}
	if got := p.Apps["sonarr"]; len(got.Ports) != 1 || got.Ports[0] != 8989 {
		t.Errorf("sonarr ports = %v, want [8989]", got.Ports)
	}
	// Inventory ConfigTrees and routes.
	inv := res.Inventory
	qbit, ok := inv.App("qbittorrent")
	if !ok {
		t.Fatalf("inventory apps = %+v", inv.Apps)
	}
	if qbit.Owner.Name != "alice" || !qbit.Owner.Known || qbit.Owner.UID != 1000 || qbit.Owner.GID != 1000 {
		t.Errorf("qbittorrent owner = %+v", qbit.Owner)
	}
	if got := qbit.Config.Entries; len(got) != 1 || got[0] != (discover.ConfigEntry{From: "/home/alice/.config/qBittorrent/qBittorrent.conf", To: "qBittorrent/qBittorrent.conf"}) {
		t.Errorf("qbittorrent ConfigTree = %+v", got)
	}
	if len(qbit.Routes) != 1 || qbit.Routes[0].Path != "/qbittorrent" || qbit.Routes[0].Port != 8081 {
		t.Errorf("qbittorrent routes = %+v", qbit.Routes)
	}
	sn, _ := inv.App("sonarr")
	if got := sn.Config.Entries; len(got) != 1 || got[0] != (discover.ConfigEntry{From: "/home/alice/.config/Sonarr", To: ".", Dir: true}) {
		t.Errorf("sonarr ConfigTree = %+v", got)
	}
	var sawQbitEndpoint bool
	for _, ep := range inv.Endpoints {
		if ep.App == "qbittorrent" && ep.Path == "/qbittorrent" && ep.Port == 8081 && ep.Public {
			sawQbitEndpoint = true
		}
	}
	if !sawQbitEndpoint {
		t.Errorf("inventory endpoints = %+v, want qbittorrent's public /qbittorrent endpoint", inv.Endpoints)
	}
	// Data roots and home moves.
	if len(p.Data) != 1 {
		t.Fatalf("data = %+v, want one primary root", p.Data)
	}
	d := p.Data[0]
	if d.Root != "/home/s5n/alice/data" || d.Downloads != "downloads" || d.Media != "media" {
		t.Errorf("primary data = %+v", d)
	}
	if len(d.Folders) != 1 || d.Folders[0].From != "TV" || d.Folders[0].To != "tv" {
		t.Errorf("media folders = %+v, want TV->tv", d.Folders)
	}
	wantMoves := []plan.HomeMove{
		{From: "/home/alice/Media", To: "/home/s5n/alice/data/media"},
		{From: "/home/alice/torrents", To: "/home/s5n/alice/data/downloads/torrents"},
		{From: "/home/alice/transmission", To: "/home/s5n/alice/data/downloads/transmission"},
	}
	if len(p.HomeMoves) != len(wantMoves) {
		t.Fatalf("homeMoves = %+v, want %+v", p.HomeMoves, wantMoves)
	}
	for i := range wantMoves {
		if p.HomeMoves[i] != wantMoves[i] {
			t.Errorf("homeMoves[%d] = %+v, want %+v", i, p.HomeMoves[i], wantMoves[i])
		}
	}
	// Path rules: moves, media folder rename and config identity, per app.
	for _, name := range []string{"qbittorrent", "sonarr", "transmission"} {
		rules := map[string]string{}
		for _, r := range p.Apps[name].Paths {
			rules[r.From] = r.To
		}
		for from, want := range map[string]string{
			"/config":                  "/config",
			"/home/alice/Media":        "/data/media",
			"/home/alice/Media/TV":     "/data/media/tv",
			"/home/alice/torrents":     "/data/downloads/torrents",
			"/home/alice/transmission": "/data/downloads/transmission",
		} {
			if got, ok := rules[from]; !ok || got != want {
				t.Errorf("%s path rule %s = %q (present %v), want %q", name, from, got, ok, want)
			}
		}
	}
	// Outside list: non-catalog swizzin apps are reported, never mapped.
	outside := map[string]bool{}
	for _, o := range p.Outside {
		outside[o] = true
	}
	for _, want := range []string{"swizzin/airsonic", "swizzin/quassel", "swizzin/wireguard", "swizzin/filebrowser"} {
		if !outside[want] {
			t.Errorf("Outside = %v, want %s", p.Outside, want)
		}
	}
	for _, name := range []string{"airsonic", "quassel", "wireguard", "filebrowser"} {
		if _, ok := p.Apps[name]; ok {
			t.Errorf("non-catalog swizzin app %s was mapped into the plan", name)
		}
	}
	// Report notes carry the layout and the ~/data absence.
	notes := strings.Join(res.Report.Notes, "\n")
	for _, want := range []string{"the seedbox tree is /home/s5n/alice", "~/data (/home/alice/data) is absent"} {
		if !strings.Contains(notes, want) {
			t.Errorf("notes do not contain %q:\n%s", want, notes)
		}
	}
	// The plan round-trips through YAML with homeMoves validation.
	raw, err := yaml.Marshal(p)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), "homeMoves") != true || !strings.Contains(string(raw), "from: /home/alice/Media") {
		t.Fatalf("plan YAML missing homeMoves:\n%s", raw)
	}
	back, err := plan.Parse(raw)
	if err != nil {
		t.Fatalf("plan.Parse: %v\n%s", err, raw)
	}
	if len(back.HomeMoves) != len(wantMoves) {
		t.Errorf("round-tripped homeMoves = %+v", back.HomeMoves)
	}
	// Canary files: never opened, never in plan/raw/report.
	for _, opened := range reader.Opened() {
		if opened == "/root" || strings.HasPrefix(opened, "/root/") || opened == "/etc/htpasswd" || strings.HasPrefix(opened, "/etc/htpasswd") {
			t.Errorf("reader opened a credential path: %s", opened)
		}
	}
	assertNoCanary(t, string(raw))
	assertNoCanary(t, notes)
	type rawEntry struct {
		Path string
		Body string
	}
	var rawList []rawEntry
	for k, v := range res.Report.Raw {
		rawList = append(rawList, rawEntry{k, string(v)})
		assertNoCanary(t, string(v))
	}
	sort.Slice(rawList, func(i, j int) bool { return rawList[i].Path < rawList[j].Path })
	var paths []string
	for _, e := range rawList {
		paths = append(paths, e.Path)
	}
	joined := strings.Join(paths, "\n")
	for _, want := range []string{"install/locks", "nginx/apps/qbittorrent.conf", "nginx/conf.d/alice.qbittorrent.conf", "swizdb/sonarr/owner", "systemd/units", "unit-state"} {
		if !strings.Contains(joined, want) {
			t.Errorf("Raw paths = %v, want %s", paths, want)
		}
	}
}

func sortedAppNames(p *plan.Plan) []string {
	var names []string
	for n := range p.Apps {
		names = append(names, n)
	}
	sort.Strings(names)
	return names
}

func TestQbittorrentV5WebUISectionPort(t *testing.T) {
	f := singleUserFixture(t)
	f.write("/home/alice/.config/qBittorrent/qBittorrent.conf",
		"[WebUI]\nPort=8082\n[BitTorrent]\nSession\\DefaultSavePath=/home/alice/torrents/qbittorrent\n")
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	res, err := readFixture(t, f, reader, nil)
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	if got := res.Plan.Apps["qbittorrent"].Ports; len(got) != 1 || got[0] != 8082 {
		t.Fatalf("qbittorrent ports = %v, want [8082] from [WebUI] Port", got)
	}
}

func TestMultiUserRefusalExactLine(t *testing.T) {
	f := newFixture(t)
	f.lock("qbittorrent")
	f.lock("sonarr")
	f.mkdir("/home/bob/.config/qBittorrent")
	f.write("/home/bob/.config/qBittorrent/qBittorrent.conf",
		"[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/bob/torrents/qbittorrent\n")
	f.mkdir("/home/bob/torrents/qbittorrent")
	f.unit("qbittorrent@bob.service", "[Service]\nUser=%i\n")
	f.write("/etc/nginx/apps/qbittorrent.conf", "location /qbittorrent {\n  proxy_pass http://127.0.0.1:8081;\n}\n")
	f.write("/etc/nginx/apps/sonarr.conf", "location /sonarr {\n  proxy_pass http://127.0.0.1:8989;\n}\n")
	f.write("/home/alice/.config/Sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.sqlite("/home/alice/.config/Sonarr/sonarr.db",
		`CREATE TABLE "RootFolders" ("Id" INTEGER PRIMARY KEY, "Path" TEXT NOT NULL)`,
		`INSERT INTO "RootFolders" ("Path") VALUES ('/home/alice/Media/TV')`)
	f.owner("sonarr", "alice")
	// Add bob to passwd after the base fixture wrote it.
	data, _ := os.ReadFile(f.path("/etc/passwd"))
	f.write("/etc/passwd", string(data)+"bob:x:1002:1002:Bob:/home/bob:/bin/bash\n")
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	_, err := readFixture(t, f, reader, nil)
	if err == nil {
		t.Fatal("discover.Read accepted a multi-user box")
	}
	want := "this box has 2 swizzin users: box migrates a single-user box today; multi-user migration comes with `box adduser` (users: alice, bob)"
	if err.Error() != want {
		t.Fatalf("multi-user refusal =\n%q\nwant\n%q", err.Error(), want)
	}
	assertNoCanary(t, err.Error())
	// The reader never opened a credential file either.
	for _, opened := range reader.Opened() {
		if strings.HasPrefix(opened, "/root/") || strings.HasPrefix(opened, "/etc/htpasswd") {
			t.Errorf("reader opened a credential path on the multi-user refusal: %s", opened)
		}
	}
}

func TestRefusalMatrix(t *testing.T) {
	cases := []struct {
		name  string
		setup func(*fixture)
		want  []string
	}{
		{
			"legacy bazarr config.ini",
			func(f *fixture) {
				f.lock("bazarr")
				f.write("/opt/bazarr/data/config/config.ini", "[general]\n")
			},
			[]string{"/opt/bazarr/data/config/config.ini", "config/config.yaml", "db/bazarr.db"},
		},
		{
			"split jellyfin without matching db",
			func(f *fixture) {
				f.lock("jellyfin")
				f.mkdir("/etc/jellyfin")
				f.mkdir("/var/lib/jellyfin")
			},
			[]string{"/etc/jellyfin", "/var/lib/jellyfin", "data/jellyfin.db"},
		},
		{
			"split emby without matching db",
			func(f *fixture) {
				f.lock("emby")
				f.mkdir("/var/lib/emby")
			},
			[]string{"/var/lib/emby/data/library.db"},
		},
		{
			"catalog lock with missing config",
			func(f *fixture) {
				f.lock("sonarr")
				f.owner("sonarr", "alice")
			},
			[]string{"sonarr", "/home/alice/.config/Sonarr"},
		},
		{
			"several owner candidates use the multi-user line",
			func(f *fixture) {
				f.lock("sonarr")
				f.owner("sonarr", "alice")
				f.write("/home/alice/.config/Sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
				f.write("/home/bob/.config/Sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
				f.unit("sonarr.service", "[Service]\nUser=carol\n")
				data, _ := os.ReadFile(f.path("/etc/passwd"))
				f.write("/etc/passwd", string(data)+"bob:x:1002:1002:Bob:/home/bob:/bin/bash\n")
			},
			[]string{"this box has 3 swizzin users", "(users: alice, bob, carol)"},
		},
		{
			"per-user unit names a user not in passwd",
			func(f *fixture) {
				f.lock("qbittorrent")
				f.unit("qbittorrent@ghost.service", "[Service]\nUser=%i\n")
			},
			[]string{"qbittorrent", "ghost", "/etc/passwd"},
		},
		{
			"port conflict",
			func(f *fixture) {
				f.lock("qbittorrent")
				f.lock("transmission")
				f.write("/home/alice/.config/qBittorrent/qBittorrent.conf", "[Preferences]\nWebUI\\Port=9000\nDownloads\\SavePath=/home/alice/torrents/qbittorrent\n")
				f.write("/home/alice/.config/transmission-daemon/settings.json", `{"rpc-port":9000,"download-dir":"/home/alice/transmission/downloads"}`+"\n")
			},
			[]string{"claim port 9000", "qbittorrent", "transmission"},
		},
		{
			"port cannot be read",
			func(f *fixture) {
				f.lock("qbittorrent")
				f.write("/home/alice/.config/qBittorrent/qBittorrent.conf", "[Preferences]\nDownloads\\SavePath=/home/alice/torrents/qbittorrent\n")
			},
			[]string{"qbittorrent", "port cannot be read"},
		},
		{
			"seerr is not shipped by swizzin",
			func(f *fixture) {
				f.lock("seerr")
			},
			[]string{"seerr", "swizzin does not ship"},
		},
		{
			"stored path under another login home is multi-user",
			func(f *fixture) {
				f.lock("qbittorrent")
				f.write("/home/alice/.config/qBittorrent/qBittorrent.conf", "[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/carol/torrents/qbittorrent\n")
			},
			[]string{"this box has 2 swizzin users", "(users: alice, carol)"},
		},
		{
			"home move target exists",
			func(f *fixture) {
				f.lock("qbittorrent")
				f.write("/home/alice/.config/qBittorrent/qBittorrent.conf", "[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/alice/torrents/qbittorrent\n")
				f.mkdir("/home/alice/torrents/qbittorrent")
				f.mkdir("/home/s5n/alice/data/downloads")
			},
			[]string{"home move target", "already exists", "/home/s5n/alice/data/downloads"},
		},
		{
			"home move different filesystem",
			func(f *fixture) {
				f.lock("qbittorrent")
				f.write("/home/alice/.config/qBittorrent/qBittorrent.conf", "[Preferences]\nWebUI\\Port=8081\nDownloads\\SavePath=/home/alice/torrents/qbittorrent\n")
				f.mkdir("/home/alice/torrents/qbittorrent")
			},
			[]string{"different filesystems", "/home/alice/torrents"},
		},
		{
			"no swizzin app found",
			func(f *fixture) {
				f.lock("airsonic")
			},
			[]string{"no swizzin app found", "airsonic"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t)
			tc.setup(f)
			reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
			var err error
			if tc.name == "home move different filesystem" {
				_, err = readFixture(t, f, reader, map[string]uint64{"/home/alice/torrents": 999})
			} else {
				_, err = readFixture(t, f, reader, nil)
			}
			if err == nil {
				t.Fatal("discover.Read accepted the fixture, want a refusal")
			}
			for _, want := range tc.want {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("error = %v, want %q", err, want)
				}
			}
			assertNoCanary(t, err.Error())
			for _, opened := range reader.Opened() {
				if strings.HasPrefix(opened, "/root/") || strings.HasPrefix(opened, "/etc/htpasswd") {
					t.Errorf("reader opened a credential path: %s", opened)
				}
			}
		})
	}
}

func TestOutsideHomeDataBecomesAnExtraRoot(t *testing.T) {
	f := singleUserFixture(t)
	f.sqlite("/home/alice/.config/Sonarr/sonarr.db",
		`DELETE FROM "RootFolders"`,
		`INSERT INTO "RootFolders" ("Path") VALUES ('/mnt/library')`)
	f.mkdir("/mnt/library/movies")
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	// Outside-home library is on another filesystem from the home data root.
	res, err := readFixture(t, f, reader, map[string]uint64{"/mnt/library": 200})
	if err != nil {
		t.Fatalf("discover.Read: %v", err)
	}
	p := res.Plan
	if len(p.Data) != 2 {
		t.Fatalf("data = %+v, want primary + library extra root", p.Data)
	}
	if p.Data[1].Root != "/mnt/library" || p.Data[1].Mount != "library" {
		t.Errorf("extra root = %+v, want /mnt/library at library", p.Data[1])
	}
	for _, m := range p.HomeMoves {
		if strings.HasPrefix(m.From, "/mnt/") {
			t.Errorf("homeMoves = %+v, must not move outside-home data", p.HomeMoves)
		}
	}
	var saw bool
	for _, r := range p.Apps["sonarr"].Paths {
		if r.From == "/mnt/library" && r.To == "/data/library" {
			saw = true
		}
	}
	if !saw {
		t.Errorf("sonarr paths = %+v, want /mnt/library -> /data/library", p.Apps["sonarr"].Paths)
	}
	notes := strings.Join(res.Report.Notes, "\n")
	if !strings.Contains(notes, "served at /data/library") {
		t.Errorf("notes missing extra root line:\n%s", notes)
	}
}

func TestActivityAndStopRecipe(t *testing.T) {
	f := singleUserFixture(t)
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	inv, err := reader.Observe(context.Background())
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	if inv.Activity.State != discover.ActivityRunning {
		t.Fatalf("Activity.State = %q, want running (nginx active)", inv.Activity.State)
	}
	cmds := strings.Join(inv.Activity.Stop.Commands, "\n")
	if !strings.Contains(cmds, "sudo systemctl stop nginx") {
		t.Errorf("stop commands = %v, want nginx first", inv.Activity.Stop.Commands)
	}
	if !strings.Contains(cmds, "qbittorrent@alice.service") || !strings.Contains(cmds, "sonarr.service") {
		t.Errorf("stop commands = %v, want installed app units", inv.Activity.Stop.Commands)
	}
	// All units inactive: stopped proof.
	f2 := singleUserFixture(t)
	for _, u := range []string{"nginx.service", "qbittorrent@alice.service", "transmission@alice.service", "sonarr.service"} {
		f2.unitState(u, "inactive")
	}
	// Rewrite the state file cleanly: later lines win in the file parser.
	f2.write("/var/lib/swizzin/unit-state", "nginx.service inactive\nqbittorrent@alice.service inactive\ntransmission@alice.service inactive\nsonarr.service inactive\n")
	inv2, err := NewWith(Options{Root: f2.root, Mounts: fixtureMounts()}).Observe(context.Background())
	if err != nil {
		t.Fatalf("Observe stopped: %v", err)
	}
	if inv2.Activity.State != discover.ActivityStopped {
		t.Fatalf("Activity.State = %q, want stopped", inv2.Activity.State)
	}
}

func TestRawAndNoCredentialOpens(t *testing.T) {
	f := singleUserFixture(t)
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	inv, err := reader.Observe(context.Background())
	if err != nil {
		t.Fatalf("Observe: %v", err)
	}
	raw, err := reader.Raw(context.Background())
	if err != nil {
		t.Fatalf("Raw: %v", err)
	}
	for k, v := range raw {
		assertNoCanary(t, string(v))
		if strings.HasPrefix(k, "root/") || strings.HasPrefix(k, "etc/htpasswd") {
			t.Errorf("Raw carries credential path %s", k)
		}
	}
	if len(inv.Apps) == 0 {
		t.Fatal("inventory has no apps")
	}
	for _, opened := range reader.Opened() {
		if strings.HasPrefix(opened, "/root/") || strings.HasPrefix(opened, "/etc/htpasswd") {
			t.Errorf("reader opened credential path %s", opened)
		}
	}
	if !Detect(f.root) {
		t.Error("Detect(fixture root) = false, want true")
	}
}

func TestNoInstalledAppsRefused(t *testing.T) {
	f := newFixture(t)
	os.Remove(f.path("/install/.nginx.lock"))
	reader := NewWith(Options{Root: f.root, Mounts: fixtureMounts()})
	_, err := reader.Observe(context.Background())
	if err == nil || !strings.Contains(err.Error(), "no swizzin app found") {
		t.Fatalf("Observe = %v, want no-app refusal", err)
	}
	var _ = errors.New
}
