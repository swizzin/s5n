package discover

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A mount at the anchored root (the old root after the root widens) is above
// the nested downloads and media directories; its stored paths still map onto
// the contract names.
func TestDiscoverWidenedRootMountAtOldRootMapsContractDirs(t *testing.T) {
	f := newFixture(t)
	f.categories = categories()
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/qbittorrent"},
			{volume: "data", path: "/data", host: "/tank/library"},
			{volume: "second", path: "/second", host: "/tank/other"},
		},
	})
	f.file(t, "/tank/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/data/Downloads\n\n[WebUI]\nPort=8080\n")
	f.bytes(t, "/tank/apps/qbittorrent/qBittorrent/BT_backup/abc.fastresume", fastresume(t, "/second/Movies"))
	f.app(t, appSpec{
		name: "sonarr", image: "ghcr.io/home-operations/sonarr:5.0.0", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/sonarr"},
			{volume: "data", path: "/data", host: "/tank/library"},
		},
	})
	f.file(t, "/tank/apps/sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.bytes(t, "/tank/apps/sonarr/sonarr.db", arrDBWith(t, []string{"/data/media/TV"}, []clientRow{
		{implementation: "QBittorrent", enabled: true, category: "TV"},
	}))

	p, _ := f.discover(t)
	d := p.PrimaryData()
	if d == nil || d.Root != "/tank" || d.Downloads != "library/Downloads" || d.Media != "library/media" {
		t.Fatalf("primary = %#v, want widened /tank with nested downloads/media", d)
	}
	if got, ok := p.Rewrite("qbittorrent", "/data/Downloads/Movies/Film.mkv"); !ok || got != "/data/downloads/Movies/Film.mkv" {
		t.Errorf("qbittorrent /data/Downloads/Movies/Film.mkv rewrites to %q (%v), want /data/downloads/Movies/Film.mkv", got, ok)
	}
	if got, ok := p.Rewrite("sonarr", "/data/media/TV/Show/ep.mkv"); !ok || got != "/data/media/tv/Show/ep.mkv" {
		t.Errorf("sonarr /data/media/TV/Show/ep.mkv rewrites to %q (%v), want /data/media/tv/Show/ep.mkv", got, ok)
	}
}

// A mount above the primary root still holds stored paths under the root; they
// are mapped, and the mount is not reported ignored.
func TestDiscoverAncestorMountAboveRootIsMapped(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/qbittorrent"},
			{volume: "pool", path: "/pool", host: "/tank"},
		},
	})
	f.file(t, "/tank/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/pool/library/Downloads\n\n[WebUI]\nPort=8080\n")
	p, rep := f.discover(t)
	if d := p.PrimaryData(); d.Root != "/tank/library" || d.Downloads != "Downloads" {
		t.Fatalf("primary = %#v, want /tank/library with Downloads", d)
	}
	if len(rep.Ignored) != 0 {
		t.Errorf("a mount holding stored paths was ignored: %#v", rep.Ignored)
	}
	if got, ok := p.Rewrite("qbittorrent", "/pool/library/Downloads/TV.Show"); !ok || got != "/data/downloads/TV.Show" {
		t.Errorf("/pool/library/Downloads/TV.Show rewrites to %q (%v), want /data/downloads/TV.Show", got, ok)
	}
}

func libraryOutsideAnchoredRoot(t *testing.T, libraryHost string, device func(string) (uint64, error)) *fixture {
	t.Helper()
	f := newFixture(t)
	f.app(t, appSpec{
		name: "sonarr", image: "ghcr.io/home-operations/sonarr:5.0.0", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/sonarr"},
			{volume: "library", path: "/library", host: libraryHost},
		},
	})
	f.file(t, "/tank/apps/sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.bytes(t, "/tank/apps/sonarr/sonarr.db", arrDB(t, "/library/TV"))
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/tank/library/Downloads"},
		},
	})
	f.file(t, "/tank/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	f.categories = map[string]string{"sonarr": "tv"}
	f.device = device
	return f
}

// The only library root folder is outside the anchored root on its filesystem:
// the root widens to hold it instead of refusing before widening.
func TestDiscoverLibraryOutsideRootOnSameFilesystemWidens(t *testing.T) {
	f := libraryOutsideAnchoredRoot(t, "/tank/movies", func(string) (uint64, error) { return 1, nil })
	p, _, err := f.tryDiscover(t)
	if err != nil {
		t.Fatalf("Discover refused a library the root can widen to hold: %v", err)
	}
	d := p.PrimaryData()
	if d.Root != "/tank" || d.Downloads != "library/Downloads" || d.Media != "movies" {
		t.Fatalf("primary = %#v, want /tank with library/Downloads and movies", d)
	}
	if got, ok := p.Rewrite("sonarr", "/library/TV"); !ok || got != "/data/media/tv" {
		t.Errorf("sonarr /library/TV rewrites to %q (%v), want /data/media/tv", got, ok)
	}
}

// The only library root folder is on another filesystem: it becomes an extra
// root and the primary root stays the downloads root with no media.
func TestDiscoverLibraryOnAnotherFilesystemBecomesExtraRoot(t *testing.T) {
	f := libraryOutsideAnchoredRoot(t, "/mnt/disk2/media", func(p string) (uint64, error) {
		if strings.HasPrefix(p, "/mnt/disk2") {
			return 2, nil
		}
		return 1, nil
	})
	p, _, err := f.tryDiscover(t)
	if err != nil {
		t.Fatalf("Discover refused a library on another filesystem: %v", err)
	}
	if len(p.Data) != 2 {
		t.Fatalf("data = %#v, want primary and extra root", p.Data)
	}
	primary := p.PrimaryData()
	if primary.Root != "/tank/library" || primary.Media != "" {
		t.Errorf("primary = %#v, want /tank/library with no media", primary)
	}
	extra := p.Data[1]
	if extra.Root != "/mnt/disk2/media/TV" || extra.Mount != "tv" {
		t.Errorf("extra = %#v, want /mnt/disk2/media/TV as tv", extra)
	}
	if got, ok := p.Rewrite("sonarr", "/library/TV"); !ok || got != "/data/tv" {
		t.Errorf("sonarr /library/TV rewrites to %q (%v), want /data/tv", got, ok)
	}
}

// Navidrome's music folder on another filesystem maps through the extra mount,
// not the chart's music folder that the special rule would name.
func TestDiscoverNavidromeMusicOnAnotherFilesystemUsesExtraMount(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/tank/library/Downloads"},
		},
	})
	f.file(t, "/tank/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	f.app(t, appSpec{
		name: "navidrome", image: "ghcr.io/navidrome/navidrome:0.65.0", port: 4533,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/navidrome"},
			{volume: "music", path: "/music", host: "/mnt/music"},
		},
	})
	f.bytes(t, "/tank/apps/navidrome/navidrome.db", navidromeFixtureDB(t,
		`CREATE TABLE library (id integer primary key autoincrement, name text not null unique, path text not null unique, remote_path text null default '')`,
		`INSERT INTO library (id, name, path) VALUES (1, 'Music Library', '/music')`,
	))
	f.device = func(p string) (uint64, error) {
		if strings.HasPrefix(p, "/mnt/music") {
			return 2, nil
		}
		return 1, nil
	}
	p, _ := f.discover(t)
	if len(p.Data) != 2 || p.Data[1].Root != "/mnt/music" || p.Data[1].Mount != "music" {
		t.Fatalf("data = %#v, want /mnt/music as the music mount", p.Data)
	}
	if got, ok := p.Rewrite("navidrome", "/music/Artist/Album/01.flac"); !ok || got != "/data/music/Artist/Album/01.flac" {
		t.Errorf("navidrome track rewrites to %q (%v), want /data/music/Artist/Album/01.flac", got, ok)
	}
}

// An extra filesystem mounted inside the widened primary root is refused before
// a plan is written whose own parser would reject overlapping roots.
func TestDiscoverRefusesNestedExtraRootInsideWidenedRoot(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/tank/library/Downloads"},
			{volume: "other", path: "/other", host: "/tank/other"},
			{volume: "second", path: "/second", host: "/tank/disk2"},
		},
	})
	f.file(t, "/tank/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	f.file(t, "/tank/apps/qbittorrent/qBittorrent/categories.json",
		`{"Movies":{"save_path":"/other/Movies"}}`)
	f.bytes(t, "/tank/apps/qbittorrent/qBittorrent/BT_backup/abc.fastresume", fastresume(t, "/second"))
	f.device = func(p string) (uint64, error) {
		if strings.HasPrefix(p, "/tank/disk2") {
			return 2, nil
		}
		return 1, nil
	}
	_, _, err := f.tryDiscover(t)
	if err == nil {
		t.Fatal("Discover accepted a nested extra root that a plan cannot hold")
	}
	for _, want := range []string{"/tank/disk2", "inside", "mv"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal = %v, want %q", err, want)
		}
	}
}

// A missing stored path on another filesystem takes an existing directory as its
// extra root, not the missing path itself.
func TestDiscoverMissingStoredPathExtraRootIsExistingDir(t *testing.T) {
	primary := t.TempDir()
	library := filepath.Join(primary, "library")
	if err := os.MkdirAll(filepath.Join(library, "Downloads"), 0o755); err != nil {
		t.Fatal(err)
	}
	otherBase, err := os.MkdirTemp("/dev/shm", "migrate-root-")
	if err != nil {
		t.Skipf("no /dev/shm: %v", err)
	}
	t.Cleanup(func() { os.RemoveAll(otherBase) })
	disk2 := filepath.Join(otherBase, "disk2")
	if err := os.Mkdir(disk2, 0o755); err != nil {
		t.Fatal(err)
	}
	d := &discovery{}
	if primaryDev, _ := d.device(library); primaryDev == mustDevice(t, d, disk2) {
		t.Skip("/dev/shm is the same filesystem as the temp dir here")
	}
	missing := filepath.Join(disk2, "watch")
	if _, err := os.Stat(missing); !os.IsNotExist(err) {
		t.Fatalf("test setup: %s exists", missing)
	}
	configDir := filepath.Join(primary, "apps", "qbittorrent")
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: configDir},
			{volume: "downloads", path: "/downloads", host: filepath.Join(library, "Downloads")},
			{volume: "second", path: "/second", host: disk2},
		},
	})
	f.file(t, filepath.Join(configDir, "qBittorrent", "qBittorrent.conf"),
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	f.file(t, filepath.Join(configDir, "qBittorrent", "categories.json"),
		`{"Watch":{"save_path":"/second/watch"}}`)
	f.device = d.device
	f.rootDir = existingDirRoot
	p, _, err := f.tryDiscover(t)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if len(p.Data) != 2 {
		t.Fatalf("data = %#v, want primary and extra root", p.Data)
	}
	extra := p.Data[1]
	info, err := os.Stat(extra.Root)
	if err != nil || !info.IsDir() {
		t.Errorf("extra root = %q is not an existing directory: %v", extra.Root, err)
	}
	if extra.Root != disk2 {
		t.Errorf("extra root = %q, want the nearest existing directory %q", extra.Root, disk2)
	}
	if got, ok := p.Rewrite("qbittorrent", "/second/watch/TV.Show"); !ok || !strings.HasSuffix(got, "/watch/TV.Show") {
		t.Errorf("/second/watch/TV.Show rewrites to %q (%v), want under the extra mount", got, ok)
	}
}

func mustDevice(t *testing.T, d *discovery, p string) uint64 {
	t.Helper()
	dev, err := d.device(p)
	if err != nil {
		t.Fatal(err)
	}
	return dev
}

// A single stored path that names a file (Plex's custom certificate) adopts the
// file's directory as the extra root, so the mount is a directory.
func TestDiscoverSingleStoredFileUsesItsParentRoot(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/tank/library/Downloads"},
		},
	})
	f.file(t, "/tank/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	f.app(t, appSpec{
		name: "plex", image: "linuxserver/plex:1.41.5", port: 32400,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/plex"},
			{volume: "certs", path: "/certs", host: "/mnt/disk2/certs"},
		},
	})
	f.file(t, "/tank/apps/plex/Library/Application Support/Plex Media Server/Preferences.xml",
		`<Preferences customCertificatePath="/certs/plex.p12"/>`)
	f.device = func(p string) (uint64, error) {
		if strings.HasPrefix(p, "/mnt/disk2") {
			return 2, nil
		}
		return 1, nil
	}
	p, _ := f.discover(t)
	if len(p.Data) != 2 {
		t.Fatalf("data = %#v, want primary and extra root", p.Data)
	}
	extra := p.Data[1]
	if extra.Root != "/mnt/disk2/certs" {
		t.Errorf("extra root = %q, want the file's parent directory", extra.Root)
	}
	if got, ok := p.Rewrite("plex", "/certs/plex.p12"); !ok || got != "/data/"+extra.Mount+"/plex.p12" {
		t.Errorf("plex /certs/plex.p12 rewrites to %q (%v), want /data/%s/plex.p12", got, ok, extra.Mount)
	}
}

// Two mount spellings that name one directory through a link are one tree:
// the root stays the real directory rather than widening to their lexical parent.
func TestDiscoverSymlinkSpellingKeepsRealRoot(t *testing.T) {
	base := t.TempDir()
	realDir := filepath.Join(base, "real", "library")
	for _, d := range []string{"Downloads", "Other"} {
		if err := os.MkdirAll(filepath.Join(realDir, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	link := filepath.Join(base, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}
	f := newFixture(t)
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: filepath.Join(base, "apps", "qbittorrent")},
			{volume: "downloads", path: "/downloads", host: filepath.Join(realDir, "Downloads")},
			{volume: "other", path: "/other", host: link},
		},
	})
	f.file(t, filepath.Join(base, "apps", "qbittorrent", "qBittorrent", "qBittorrent.conf"),
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	f.file(t, filepath.Join(base, "apps", "qbittorrent", "qBittorrent", "categories.json"),
		`{"Movies":{"save_path":"/other/Other"}}`)
	d := &discovery{}
	f.device = d.device
	p, _, err := f.tryDiscover(t)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	if got := p.PrimaryData().Root; got != realDir {
		t.Errorf("primary root = %q, want the real tree %q", got, realDir)
	}
	if got, ok := p.Rewrite("qbittorrent", "/other/Other/Movie"); !ok || got != "/data/Other/Movie" {
		t.Errorf("/other/Other/Movie rewrites to %q (%v), want /data/Other/Movie", got, ok)
	}
}
