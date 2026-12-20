package discover

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/bencode"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

// A stored path that does not exist yet (a watch folder or a category the app
// would create) shares the filesystem of its nearest existing ancestor; it is
// not a filesystem of its own.
func TestDeviceOfAMissingPathUsesItsAncestor(t *testing.T) {
	dir := t.TempDir()
	d := &discovery{}
	want, err := d.device(dir)
	if err != nil {
		t.Fatalf("device of an existing directory: %v", err)
	}
	got, err := d.device(filepath.Join(dir, "missing", "deeper"))
	if err != nil {
		t.Fatalf("device of a missing path: %v", err)
	}
	if got != want {
		t.Fatalf("device of a missing path = %d, want %d (its existing ancestor's filesystem)", got, want)
	}
}

func fastresume(t *testing.T, savePath string) []byte {
	t.Helper()
	v := bencode.Value{Kind: bencode.Dict, Dict: []bencode.Field{
		{Key: []byte("save_path"), Value: bencode.Value{Kind: bencode.String, Bytes: []byte(savePath)}},
	}}
	raw, err := bencode.Encode(v)
	if err != nil {
		t.Fatalf("encode fastresume: %v", err)
	}
	return raw
}

func qbitWithTorrent(t *testing.T, root, secondMount string, secondHost string, savePath string) *fixture {
	t.Helper()
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: root + "/Downloads"},
			{volume: "second", path: secondMount, host: secondHost},
		},
	})
	f.file(t, "/tank/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	f.bytes(t, "/tank/apps/qbittorrent/qBittorrent/BT_backup/abc.fastresume", fastresume(t, savePath))
	return f
}

// A torrent saved on a second host-backed mount outside the anchored root is
// adopted as an extra root, and its path maps under /data/<mount>.
func TestDiscoverAdoptsATorrentSavedOutsideTheDataRoot(t *testing.T) {
	f := qbitWithTorrent(t, "/tank/library", "/second", "/mnt/disk2", "/second")
	f.device = func(p string) (uint64, error) {
		if strings.HasPrefix(p, "/mnt/disk2") {
			return 2, nil
		}
		return 1, nil
	}
	p, _ := f.discover(t)
	if len(p.Data) != 2 {
		t.Fatalf("data = %#v, want the primary root and the second mount", p.Data)
	}
	primary := p.PrimaryData()
	if primary.Root != "/tank/library" || primary.Downloads != "Downloads" {
		t.Fatalf("primary = %#v, want the anchored root unchanged", primary)
	}
	extra := p.Data[1]
	if extra.Root != "/mnt/disk2" || extra.Mount != "disk2" {
		t.Fatalf("extra = %#v, want /mnt/disk2 mounted as disk2", extra)
	}
	if got, ok := p.Rewrite("qbittorrent", "/second/TV.Show"); !ok || got != "/data/disk2/TV.Show" {
		t.Fatalf("torrent path rewrites to %q (%v), want /data/disk2/TV.Show", got, ok)
	}
}

// On one filesystem the anchored root widens to the deepest common directory,
// and downloads and media stay siblings under it as nested relative paths.
func TestDiscoverWidensTheDataRootOnOneFilesystem(t *testing.T) {
	f := qbitWithTorrent(t, "/tank/library", "/other", "/tank/other/torrents", "/other")
	f.app(t, appSpec{
		name: "sonarr", image: "ghcr.io/home-operations/sonarr:5.0.0", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/sonarr"},
			{volume: "library", path: "/library", host: "/tank/library/library"},
		},
	})
	f.categories = categories()
	f.file(t, "/tank/apps/sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.bytes(t, "/tank/apps/sonarr/sonarr.db", arrDBWith(t, []string{"/library/TV"}, []clientRow{
		{implementation: "QBittorrent", enabled: true, category: "TV"},
	}))
	p, _ := f.discover(t)
	if len(p.Data) != 1 {
		t.Fatalf("data = %#v, want one widened root", p.Data)
	}
	d := p.PrimaryData()
	if d.Root != "/tank" {
		t.Fatalf("root = %q, want /tank", d.Root)
	}
	if d.Downloads != "library/Downloads" || d.Media != "library/library" {
		t.Fatalf("downloads = %q, media = %q, want nested paths under /tank", d.Downloads, d.Media)
	}
	for _, want := range []string{"the data root is /tank, not /tank/library", "qbittorrent stored /other"} {
		if !strings.Contains(d.Why, want) {
			t.Errorf("why = %q, want %q", d.Why, want)
		}
	}
	wantRenames := [][2]string{{"library/Downloads", "downloads"}, {"library/library", "media"}}
	gotRenames := d.Renames()
	if len(gotRenames) != len(wantRenames) || gotRenames[0] != wantRenames[0] || gotRenames[1] != wantRenames[1] {
		t.Fatalf("Renames() = %v, want %v", gotRenames, wantRenames)
	}
	if got, ok := p.Rewrite("qbittorrent", "/downloads/TV.Show"); !ok || got != "/data/downloads/TV.Show" {
		t.Fatalf("qbittorrent path rewrites to %q (%v)", got, ok)
	}
	if got, ok := p.Rewrite("sonarr", "/library/TV"); !ok || got != "/data/media/tv" {
		t.Fatalf("sonarr path rewrites to %q (%v), want /data/media/tv", got, ok)
	}
}

// A widened root that would be / or /home is refused with the mv that fixes it.
func TestDiscoverRefusesASystemDirectoryRoot(t *testing.T) {
	for _, tc := range []struct {
		name, root, host, want string
	}{
		{"root is /", "/tank/library", "/etc/example", "root is /"},
		{"root is /home", "/home/alice/data", "/home/bob/stuff", "/home is a system directory"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := qbitWithTorrent(t, tc.root, "/other", tc.host, "/other")
			err := f.discoverErr(t)
			msg := err.Error()
			for _, want := range []string{tc.want, "mv", "discover again"} {
				if !strings.Contains(msg, want) {
					t.Errorf("error = %q, want %q", msg, want)
				}
			}
		})
	}
}

// The mount name derives from the root's base name, lowercased and reduced to
// the grant's characters, with a suffix when two roots clash.
func TestDiscoverDerivesMountNames(t *testing.T) {
	f := qbitWithTorrent(t, "/tank/library", "/second", "/mnt/Movies!", "/second")
	f.device = func(p string) (uint64, error) {
		if strings.HasPrefix(p, "/mnt/") {
			return 2, nil
		}
		return 1, nil
	}
	p, _ := f.discover(t)
	if len(p.Data) != 2 || p.Data[1].Mount != "movies" {
		t.Fatalf("data = %#v, want mount movies", p.Data)
	}
}

func TestCommonDir(t *testing.T) {
	tests := []struct {
		paths []string
		want  string
	}{
		{[]string{"/tank/library", "/tank/other"}, "/tank"},
		{[]string{"/tank/library", "/tank/library/Downloads"}, "/tank/library"},
		{[]string{"/tank/a", "/mnt/b"}, "/"},
		{[]string{"/a"}, "/a"},
	}
	for _, tt := range tests {
		if got := commonDir(tt.paths); got != tt.want {
			t.Errorf("commonDir(%v) = %q, want %q", tt.paths, got, tt.want)
		}
	}
}

// A qBittorrent category's own save path is a stored path too.
func TestDiscoverReadsACategorySavePath(t *testing.T) {
	f := qbitWithTorrent(t, "/tank/library", "/second", "/mnt/disk2", "/second")
	f.file(t, "/tank/apps/qbittorrent/qBittorrent/categories.json",
		`{"Movies": {"save_path": "/second/Movies"}}`)
	f.device = func(p string) (uint64, error) {
		if strings.HasPrefix(p, "/mnt/disk2") {
			return 2, nil
		}
		return 1, nil
	}
	p, _ := f.discover(t)
	if len(p.Data) != 2 || p.Data[1].Root != "/mnt/disk2" || p.Data[1].Mount != "disk2" {
		t.Fatalf("data = %#v, want /mnt/disk2 as disk2", p.Data)
	}
	if got, ok := p.Rewrite("qbittorrent", "/second/Movies/Film"); !ok || got != "/data/disk2/Movies/Film" {
		t.Fatalf("category path rewrites to %q (%v), want /data/disk2/Movies/Film", got, ok)
	}
}

// Plex's library sections are stored paths that move a root onto /data/<mount>.
func TestDiscoverReadsPlexSections(t *testing.T) {
	f := qbitWithTorrent(t, "/tank/library", "/second", "/mnt/disk2", "/second")
	f.app(t, appSpec{
		name: "plex", image: "linuxserver/plex:1.41.5", port: 32400,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/plex"},
			{volume: "second", path: "/second", host: "/mnt/disk2"},
		},
	})
	home := "Library/Application Support/Plex Media Server"
	f.file(t, "/tank/apps/plex/"+home+"/Preferences.xml", "<Preferences/>")
	tmp := filepath.Join(t.TempDir(), "plex.db")
	if err := os.WriteFile(tmp, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	db, err := sqlitedb.OpenReadWrite(context.Background(), tmp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`CREATE TABLE section_locations (id INTEGER PRIMARY KEY, root_path TEXT)`); err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(`INSERT INTO section_locations (root_path) VALUES ('/second/Movies')`); err != nil {
		t.Fatal(err)
	}
	db.Close()
	raw, err := os.ReadFile(tmp)
	if err != nil {
		t.Fatal(err)
	}
	f.bytes(t, "/tank/apps/plex/"+home+"/Plug-in Support/Databases/com.plexapp.plugins.library.db", raw)
	f.device = func(p string) (uint64, error) {
		if strings.HasPrefix(p, "/mnt/disk2") {
			return 2, nil
		}
		return 1, nil
	}
	p, _ := f.discover(t)
	if got, ok := p.Rewrite("plex", "/second/Movies/Film.mkv"); !ok || got != "/data/disk2/Movies/Film.mkv" {
		t.Fatalf("plex section path rewrites to %q (%v), want /data/disk2/Movies/Film.mkv", got, ok)
	}
}
