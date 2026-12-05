package discover

import (
	"context"
	"os"
	"path/filepath"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

// navidromeFixtureDB writes a database with the one table discovery reads, as
// 0.65.0 creates it (db/migrations/20240511220020_add_library_table.go), and
// returns its bytes for the fixture host.
func navidromeFixtureDB(t *testing.T, statements ...string) []byte {
	t.Helper()
	path := filepath.Join(t.TempDir(), "navidrome.db")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitedb.OpenReadWrite(context.Background(), path)
	if err != nil {
		t.Fatalf("create the fixture database: %v", err)
	}
	defer db.Close()
	for _, stmt := range statements {
		if _, err := db.ExecContext(context.Background(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return data
}

// navidromeSource is the smallest install whose data root discovery can find, with
// a Navidrome beside it. The music mount is the whole media directory, so the
// mount's own rule would take the library to /data/media, where the films are.
func navidromeSource(t *testing.T, navidrome appSpec, db []byte) *fixture {
	t.Helper()
	f := newFixture(t)
	f.app(t, appSpec{
		name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "library", path: "/library", host: "/srv/library"},
		},
	})
	f.file(t, "/srv/apps/sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDB(t, "/library/media/TV"))
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n")
	navidrome.mounts = []mount{
		{volume: "config", path: "/config", host: "/srv/apps/navidrome"},
		{volume: "music", path: "/media", host: "/srv/library/media"},
	}
	f.app(t, navidrome)
	f.bytes(t, "/srv/apps/navidrome/navidrome.db", db)
	f.service(t, "sonarr", "media", "sonarr")
	f.service(t, "qbittorrent", "media", "qbittorrent")
	f.service(t, "navidrome", "media", "navidrome")
	return f
}

func navidromeSpec() appSpec {
	return appSpec{name: "navidrome", image: "ghcr.io/navidrome/navidrome:0.65.0", port: 4533}
}

func TestNavidromesLibraryMapsOntoTheMusicFolder(t *testing.T) {
	db := navidromeFixtureDB(t,
		`CREATE TABLE library (id integer primary key autoincrement, name text not null unique, path text not null unique, remote_path text null default '')`,
		`INSERT INTO library (id, name, path) VALUES (1, 'Music Library', '/media/music')`,
	)
	p, _ := navidromeSource(t, navidromeSpec(), db).discover(t)
	app, ok := p.Apps["navidrome"]
	if !ok {
		t.Fatalf("the plan has no navidrome: %v", p.Apps)
	}
	var found bool
	for _, r := range app.Paths {
		if r.From == "/media/music" && r.To == navidromeMusicDir {
			found = true
		}
	}
	if !found {
		t.Fatalf("navidrome's paths %v do not map /media/music onto %s", app.Paths, navidromeMusicDir)
	}
	// The row that says where the library is: the mount's own rule would answer
	// /data/media, and the scanner would then walk the films too.
	if got, ok := p.Rewrite("navidrome", "/media/music/Artist/Album/01 Track.flac"); !ok || got != "/data/media/music/Artist/Album/01 Track.flac" {
		t.Errorf("a track rewrites to %q (%v), want the chart's music folder", got, ok)
	}
	if got, ok := p.Rewrite("navidrome", "/media/music"); !ok || got != navidromeMusicDir {
		t.Errorf("the library root rewrites to %q (%v), want %s", got, ok, navidromeMusicDir)
	}
}

func TestNavidromeFallsBackToItsEnvironmentForTheMusicFolder(t *testing.T) {
	// A database from before the library table, from an app told where its music
	// is: the environment is the only statement left.
	db := navidromeFixtureDB(t, `CREATE TABLE property (id varchar primary key, value varchar)`)
	spec := navidromeSpec()
	spec.env = map[string]string{"ND_MUSICFOLDER": "/media/music"}
	p, _ := navidromeSource(t, spec, db).discover(t)
	if got, ok := p.Rewrite("navidrome", "/media/music/Artist/Album/01 Track.flac"); !ok || got != "/data/media/music/Artist/Album/01 Track.flac" {
		t.Errorf("a track rewrites to %q (%v), want the environment's folder mapped", got, ok)
	}
}

func TestNavidromeRulesForAnAlreadyMigratedSource(t *testing.T) {
	d := &discovery{}
	rules := d.navidromeRules(&instance{app: "navidrome", musicFolder: navidromeMusicDir})
	if len(rules) != 1 || rules[0].From != navidromeMusicDir || rules[0].To != navidromeMusicDir {
		t.Fatalf("rules for a source already at box's folder = %v, want the identity", rules)
	}
	if got := d.navidromeRules(&instance{app: "navidrome"}); got != nil {
		t.Fatalf("rules with no music folder = %v, want none", got)
	}
}
