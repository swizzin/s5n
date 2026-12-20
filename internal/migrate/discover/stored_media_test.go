package discover

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

// dbCopy inserts rows into a copy of a package's fixture database and returns
// its bytes for the fixture's config tree.
func dbCopy(t *testing.T, fixture string, statements ...string) []byte {
	t.Helper()
	raw, err := os.ReadFile(fixture)
	if err != nil {
		t.Fatalf("read fixture: %v", err)
	}
	target := filepath.Join(t.TempDir(), "fixture.db")
	if err := os.WriteFile(target, raw, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitedb.OpenReadWrite(context.Background(), target)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, stmt := range statements {
		if _, err := db.ExecContext(context.Background(), stmt); err != nil {
			t.Fatalf("%s: %v", stmt, err)
		}
	}
	if _, err := db.ExecContext(context.Background(), "PRAGMA wal_checkpoint(TRUNCATE)"); err != nil {
		t.Fatalf("checkpoint the fixture copy: %v", err)
	}
	out, err := os.ReadFile(target)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func mediaServerFixture(t *testing.T, app, image string, port int, dbRel string, db []byte, device func(string) (uint64, error)) *fixture {
	t.Helper()
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	f.app(t, appSpec{
		name: app, image: image, port: port,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/" + app},
			{volume: "media", path: "/media2", host: "/mnt/disk2"},
		},
	})
	f.file(t, "/srv/apps/"+app+"/config/network.xml",
		"<NetworkConfiguration><InternalHttpPort>8096</InternalHttpPort></NetworkConfiguration>\n")
	f.bytes(t, "/srv/apps/"+app+"/"+dbRel, db)
	f.device = device
	return f
}

// Jellyfin's library paths in data/jellyfin.db are stored paths too: a library
// on another filesystem gets an extra root and its media path maps there.
func TestDiscoverJellyfinStoredPathsCreateExtraRoot(t *testing.T) {
	db := dbCopy(t, "../jellyfin/testdata/jellyfin-12.4.db",
		`INSERT INTO BaseItems (Id, Type, Name, Path, Data, IsFolder, IsInMixedFolder, IsLocked, IsMovie, IsRepeat, IsSeries, IsVirtualItem) VALUES ('00000000-0000-0000-0000-0000000000a1', 'MediaBrowser.Controller.Entities.Movies.Movie', 'A Film', '/media2/Films/A Film.mkv', NULL, 0, 0, 0, 0, 0, 0, 0)`,
		`INSERT INTO BaseItems (Id, Type, Name, Path, Data, IsFolder, IsInMixedFolder, IsLocked, IsMovie, IsRepeat, IsSeries, IsVirtualItem) VALUES ('00000000-0000-0000-0000-0000000000a2', 'MediaBrowser.Controller.Entities.CollectionFolder', 'Films', '/config/root/films', '{"PathInfos":[{"Path":"/media2/Films"}]}', 0, 0, 0, 0, 0, 0, 0)`)
	f := mediaServerFixture(t, "jellyfin", "ghcr.io/home-operations/jellyfin:10.11.0", 8096,
		"data/jellyfin.db", db, func(p string) (uint64, error) {
			if strings.HasPrefix(p, "/mnt/disk2") {
				return 2, nil
			}
			return 1, nil
		})
	p, _ := f.discover(t)
	if len(p.Data) != 2 || p.Data[1].Root != "/mnt/disk2/Films" {
		t.Fatalf("data = %#v, want /mnt/disk2/Films as an extra root", p.Data)
	}
	if got, ok := p.Rewrite("jellyfin", "/media2/Films/A Film.mkv"); !ok || got != "/data/films/A Film.mkv" {
		t.Errorf("jellyfin /media2/Films/A Film.mkv rewrites to %q (%v), want /data/films/A Film.mkv", got, ok)
	}
}

// Emby's MediaItems.Path and LibraryOptions PathInfos in data/library.db are
// stored paths too.
func TestDiscoverEmbyStoredPathsCreateExtraRoot(t *testing.T) {
	db := dbCopy(t, "../emby/testdata/emby-4.10.3.0.db",
		`INSERT INTO MediaItems (Id, type, Name, Path) VALUES (11, 5, 'A Film', '/media2/Films/A Film.mkv')`,
		`INSERT INTO MediaItems (Id, type, Name, Path) VALUES (3, 4, 'Films', NULL)`,
		`INSERT INTO ItemExtradata (ItemId, ExtradataTypeId, Value) VALUES (3, (SELECT ExtradataTypeId FROM ItemExtradataTypes WHERE Name = 'LibraryOptions'), '{"PathInfos":[{"Path":"/media2/Films"}],"EnableRealtimeMonitor":true}')`)
	f := mediaServerFixture(t, "emby", "ghcr.io/home-operations/emby:4.10.3.0", 8096,
		"data/library.db", db, func(p string) (uint64, error) {
			if strings.HasPrefix(p, "/mnt/disk2") {
				return 2, nil
			}
			return 1, nil
		})
	p, _ := f.discover(t)
	if len(p.Data) != 2 || p.Data[1].Root != "/mnt/disk2/Films" {
		t.Fatalf("data = %#v, want /mnt/disk2/Films as an extra root", p.Data)
	}
	if got, ok := p.Rewrite("emby", "/media2/Films/A Film.mkv"); !ok || got != "/data/films/A Film.mkv" {
		t.Errorf("emby /media2/Films/A Film.mkv rewrites to %q (%v), want /data/films/A Film.mkv", got, ok)
	}
}
