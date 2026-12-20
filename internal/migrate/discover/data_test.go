package discover

import (
	"reflect"
	"strconv"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
)

func categories() map[string]string {
	return map[string]string{
		"sonarr": "tv", "sonarr-4k": "tv-4k",
		"radarr": "movies", "radarr-4k": "movies-4k",
	}
}

// arrInstall is the shape a real seedbox has: the library named after what each
// instance collects, the 4K ones in a subdirectory of their own, and the
// downloads named after the same instances because that is where their torrents
// already are.
func arrInstall(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	arr := func(name string, port int, hostConfig string) {
		f.app(t, appSpec{
			name: name, image: "lscr.io/linuxserver/" + strings.Split(name, "-")[0] + ":1", port: port,
			mounts: []mount{
				{volume: "config", path: "/config", host: hostConfig},
				{volume: "library", path: "/library", host: "/srv/library/library"},
				// A second library mount on another filesystem, which is
				// where a root folder outside the library is read from.
				{volume: "other", path: "/other", host: "/srv/other"},
			},
		})
		f.file(t, hostConfig+"/config.xml", "<Config><Port>"+strconv.Itoa(port)+"</Port></Config>\n")
	}
	arr("sonarr", 8989, "/srv/apps/sonarr")
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDBWith(t, []string{"/library/TV"}, []clientRow{
		{implementation: "QBittorrent", enabled: true, category: "TV"},
	}))
	arr("sonarr-4k", 8990, "/srv/apps/sonarr-4k")
	f.bytes(t, "/srv/apps/sonarr-4k/sonarr.db", arrDBWith(t, []string{"/library/4K/TV"}, []clientRow{
		{implementation: "QBittorrent", enabled: true, category: "4K/TV"},
	}))
	arr("radarr", 7878, "/srv/apps/radarr")
	f.bytes(t, "/srv/apps/radarr/radarr.db", arrDBWith(t, []string{"/library/Movies"}, []clientRow{
		{implementation: "QBittorrent", enabled: true, category: "Movies"},
	}))
	arr("radarr-4k", 7879, "/srv/apps/radarr-4k")
	f.bytes(t, "/srv/apps/radarr-4k/radarr.db", arrDBWith(t, []string{"/library/4K/Movies"}, []clientRow{
		{implementation: "QBittorrent", enabled: true, category: "4K/Movies"},
	}))
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf", "[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	f.app(t, appSpec{
		name: "plex", image: "linuxserver/plex:1.41.5", port: 32400,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/plex"},
			{volume: "media", path: "/media", host: "/srv/library/library"},
		},
		emptyDirs: []mount{{volume: "transcode", path: "/transcode"}},
	})
	return f
}

func (f *fixture) withCategories() *fixture {
	f.categories = categories()
	return f
}

// A source can run Transmission instead of qBittorrent: the data root comes from its
// download directory, and its own paths move through the plan like the other client's.
func TestDiscoverFindsTheDataRootFromTransmission(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "sonarr", image: "ghcr.io/home-operations/sonarr:5.0.0", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "library", path: "/library", host: "/srv/library/library"},
		},
	})
	f.file(t, "/srv/apps/sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDBWith(t, []string{"/library/TV"}, []clientRow{
		{implementation: "QBittorrent", enabled: true, category: "TV"},
	}))
	f.app(t, appSpec{
		name: "transmission", image: "ghcr.io/home-operations/transmission:4.1.4", port: 9091,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/transmission"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/transmission/settings.json", `{"download-dir":"/downloads","peer-port":51413,"rpc-port":9091}`)

	p, _ := f.discover(t)
	roundTrip(t, p)
	if want := (&plan.Data{Root: "/srv/library", Downloads: "Downloads", Media: "library"}); !reflect.DeepEqual(p.PrimaryData(), want) {
		t.Fatalf("data = %#v, want %#v", p.Data, want)
	}
	if got := p.Apps["transmission"].Ports; !reflect.DeepEqual(got, []int{9091}) {
		t.Fatalf("transmission ports = %v, want its rpc-port 9091", got)
	}
	if got, ok := p.Rewrite("transmission", "/downloads/Film"); !ok || got != "/data/downloads/Film" {
		t.Fatalf("transmission /downloads/Film rewrites to %q (%v), want /data/downloads/Film", got, ok)
	}
}

// libraryInstall is one Arr over the library mount: what names the data root's
// media directory, and what the downloads sit beside.
func libraryInstall(t *testing.T) *fixture {
	t.Helper()
	f := newFixture(t)
	f.app(t, appSpec{
		name: "sonarr", image: "ghcr.io/home-operations/sonarr:5.0.0", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sonarr"},
			{volume: "library", path: "/library", host: "/srv/library/library"},
		},
	})
	f.file(t, "/srv/apps/sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDBWith(t, []string{"/library/TV"}, nil))
	return f
}

// downloadsMount is one client's own mounts: its config, and the downloads tree
// the source gave it.
func (f *fixture) downloadsMount(t *testing.T, app, image string, port int) *fixture {
	t.Helper()
	f.app(t, appSpec{
		name: app, image: image, port: port,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/" + app},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	return f
}

// The data root is anchored on every download client the catalog has: Deluge
// names it the way qBittorrent does, from its daemon's own settings.
func TestDiscoverFindsTheDataRootFromDeluge(t *testing.T) {
	f := libraryInstall(t).downloadsMount(t, "deluge", "ghcr.io/home-operations/deluge:2.2.0", 8112)
	f.file(t, "/srv/apps/deluge/core.conf",
		"{\"format\": 1, \"file\": 1}\n{\"download_location\": \"/downloads\", \"move_completed\": false}\n")

	p, _ := f.discover(t)
	roundTrip(t, p)
	want := &plan.Data{Root: "/srv/library", Downloads: "Downloads", Media: "library"}
	if !reflect.DeepEqual(p.PrimaryData(), want) {
		t.Fatalf("data = %#v, want %#v", p.Data, want)
	}
}

// A Deluge that moves completed torrents puts them somewhere else, and that is
// where the Arrs import from: the moved location is the one that names the tree.
func TestDiscoverReadsDelugesMovedDownloads(t *testing.T) {
	f := libraryInstall(t).downloadsMount(t, "deluge", "ghcr.io/home-operations/deluge:2.2.0", 8112)
	f.file(t, "/srv/apps/deluge/core.conf",
		"{\"format\": 1, \"file\": 1}\n{\"download_location\": \"/downloads/incomplete\", \"move_completed\": true, \"move_completed_path\": \"/downloads\"}\n")

	p, _ := f.discover(t)
	want := &plan.Data{Root: "/srv/library", Downloads: "Downloads", Media: "library"}
	if !reflect.DeepEqual(p.PrimaryData(), want) {
		t.Fatalf("data = %#v, want %#v", p.Data, want)
	}
}

// SABnzbd's complete_dir is a directory inside the tree the source mounted, so
// the mount is the downloads tree: everything under /downloads moves as one.
func TestDiscoverFindsTheDataRootFromSABnzbd(t *testing.T) {
	f := libraryInstall(t).downloadsMount(t, "sabnzbd", "ghcr.io/home-operations/sabnzbd:5.1.3", 8080)
	f.file(t, "/srv/apps/sabnzbd/sabnzbd.ini",
		"[misc]\ncomplete_dir = /downloads/complete\ndownload_dir = /downloads/incomplete\n")

	p, _ := f.discover(t)
	want := &plan.Data{Root: "/srv/library", Downloads: "Downloads", Media: "library"}
	if !reflect.DeepEqual(p.PrimaryData(), want) {
		t.Fatalf("data = %#v, want %#v", p.Data, want)
	}
	if got, ok := p.Rewrite("sabnzbd", "/downloads/complete/TV"); !ok || got != "/data/downloads/complete/TV" {
		t.Fatalf("sabnzbd's completed directory rewrites to %q (%v), want /data/downloads/complete/TV", got, ok)
	}
}

// NZBGet writes its completed directory as a variable over MainDir, which is the
// tree it was mounted with; the downloads tree is that mount.
func TestDiscoverFindsTheDataRootFromNZBGet(t *testing.T) {
	f := libraryInstall(t).downloadsMount(t, "nzbget", "ghcr.io/home-operations/nzbget:26.3.0", 6789)
	f.file(t, "/srv/apps/nzbget/nzbget.conf",
		"MainDir=/downloads\nDestDir=${MainDir}/complete\nInterDir=${MainDir}/incomplete\n")

	p, _ := f.discover(t)
	want := &plan.Data{Root: "/srv/library", Downloads: "Downloads", Media: "library"}
	if !reflect.DeepEqual(p.PrimaryData(), want) {
		t.Fatalf("data = %#v, want %#v", p.Data, want)
	}
}

// A usenet client that mounts the data root itself completes into a directory
// under it: the mount is the root, not the downloads tree, and the save path names
// the tree.
func TestDiscoverFindsTheDataRootWithAUsenetClientOverTheRoot(t *testing.T) {
	f := libraryInstall(t)
	f.app(t, appSpec{
		name: "sabnzbd", image: "ghcr.io/home-operations/sabnzbd:5.1.3", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/sabnzbd"},
			{volume: "data", path: "/data", host: "/srv/library"},
		},
	})
	f.file(t, "/srv/apps/sabnzbd/sabnzbd.ini",
		"[misc]\ncomplete_dir = /data/Downloads\ndownload_dir = /data/Downloads/incomplete\n")

	p, _ := f.discover(t)
	want := &plan.Data{Root: "/srv/library", Downloads: "Downloads", Media: "library"}
	if !reflect.DeepEqual(p.PrimaryData(), want) {
		t.Fatalf("data = %#v, want %#v", p.Data, want)
	}
}

// A client's own answer wins over --data-path, and the read says the flag was not
// the one used: the flag is for a source that has no client to ask.
func TestDiscoverNotesADataPathTheClientOverrides(t *testing.T) {
	f := newFixture(t).downloadsMount(t, "qbittorrent", "ghcr.io/home-operations/qbittorrent:5.3.0", 8080)
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n")
	f.dataPath = "/srv/elsewhere"

	p, rep := f.discover(t)
	if p.PrimaryData() == nil || p.PrimaryData().Root != "/srv/library" {
		t.Fatalf("data = %#v, want the root the client's save path names", p.Data)
	}
	if !mentions(rep.Notes, "--data-path") {
		t.Errorf("the notes do not say --data-path was not used: %#v", rep.Notes)
	}
}

// A source with no download client at all: the person names the root, and the
// library the Arrs keep under it is what box adopts.
func TestDiscoverTakesTheDataRootThePersonNames(t *testing.T) {
	f := libraryInstall(t)
	f.dataPath = "/srv/library"

	p, _ := f.discover(t)
	roundTrip(t, p)
	want := &plan.Data{Root: "/srv/library", Media: "library"}
	if !reflect.DeepEqual(p.PrimaryData(), want) {
		t.Fatalf("data = %#v, want %#v", p.Data, want)
	}
	if got, ok := p.Rewrite("sonarr", "/library/TV"); !ok || got != "/data/media/TV" {
		t.Fatalf("sonarr's root folder rewrites to %q (%v), want /data/media/TV", got, ok)
	}
}

// Guided, the question offers the parent the source's library mounts share, so
// an empty answer takes the directory discovery can see.
func TestDiscoverAsksForTheDataRootAndOffersTheLibrarysParent(t *testing.T) {
	f := libraryInstall(t)
	f.app(t, appSpec{
		name: "jellyfin", image: "ghcr.io/home-operations/jellyfin:10.11.0", port: 8096,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/jellyfin"},
			{volume: "media", path: "/media", host: "/srv/library/library"},
		},
	})
	var asked string
	f.askDataRoot = func(fallback string) (string, error) {
		asked = fallback
		return fallback, nil
	}

	p, _ := f.discover(t)
	if asked != "/srv/library" {
		t.Fatalf("the question offered %q, want /srv/library, the parent the library mounts share", asked)
	}
	if p.PrimaryData() == nil || p.PrimaryData().Root != "/srv/library" || p.PrimaryData().Media != "library" {
		t.Fatalf("data = %#v, want the root the answer named", p.Data)
	}
}

// A root nothing the source runs mounts is not this source's data: the answer is
// the only thing naming one, so it is checked against the tree discovery read.
func TestDiscoverRefusesADataRootTheSourceDoesNotMount(t *testing.T) {
	f := libraryInstall(t)
	f.dataPath = "/srv/elsewhere"
	err := f.discoverErr(t)
	if !strings.Contains(err.Error(), "/srv/elsewhere") {
		t.Fatalf("the refusal does not name the root: %v", err)
	}
}

// A source that mounts no library adopts its downloads alone: the box's library
// grows from nothing, and the plan names no media directory.
func TestDiscoverAdoptsDownloadsWithNoLibrary(t *testing.T) {
	f := newFixture(t).downloadsMount(t, "qbittorrent", "ghcr.io/home-operations/qbittorrent:5.3.0", 8080)
	f.file(t, "/srv/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n")

	p, rep := f.discover(t)
	roundTrip(t, p)
	want := &plan.Data{Root: "/srv/library", Downloads: "Downloads"}
	if !reflect.DeepEqual(p.PrimaryData(), want) {
		t.Fatalf("data = %#v, want %#v", p.Data, want)
	}
	if !mentions(rep.Notes, "no library") {
		t.Errorf("the notes do not say the source mounts no library: %#v", rep.Notes)
	}
}

// A source with no download client that mounts both trees names the one the
// contract calls downloads as the downloads, and the other is the library.
func TestDiscoverReadsTwoTreesWithNoClient(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "filebrowser", image: "ghcr.io/home-operations/filebrowser:2.31.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/filebrowser"},
			{volume: "library", path: "/library", host: "/srv/library/library"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
	})
	f.file(t, "/srv/apps/filebrowser/config.yaml", "root: /library\n")
	f.dataPath = "/srv/library"

	p, _ := f.discover(t)
	roundTrip(t, p)
	want := &plan.Data{Root: "/srv/library", Downloads: "Downloads", Media: "library"}
	if !reflect.DeepEqual(p.PrimaryData(), want) {
		t.Fatalf("data = %#v, want %#v", p.Data, want)
	}
}

// A source whose app mounts the data root itself, as a plain Docker install does:
// no directory sits beside the downloads, so the root's own children name them,
// and each app's config directory under it is not data.
func TestDiscoverReadsTheDataRootsOwnChildren(t *testing.T) {
	f := newFixture(t)
	f.app(t, appSpec{
		name: "plex", image: "linuxserver/plex:1.41.5", port: 32400,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/library/plex"},
			{volume: "data", path: "/data", host: "/srv/library"},
		},
	})
	f.file(t, "/srv/library/plex/Preferences.xml", "<Preferences/>")
	f.file(t, "/srv/library/Downloads/example.mkv", "a download")
	f.file(t, "/srv/library/library/Movies/example.mkv", "a film")
	f.dataPath = "/srv/library"

	p, _ := f.discover(t)
	roundTrip(t, p)
	want := &plan.Data{Root: "/srv/library", Downloads: "Downloads", Media: "library"}
	if !reflect.DeepEqual(p.PrimaryData(), want) {
		t.Fatalf("data = %#v, want %#v", p.Data, want)
	}
	// The root's mount maps to the box's two directories, so what Plex stored is
	// rewritten with no gap.
	if got, ok := p.Rewrite("plex", "/data/library/Movies/example.mkv"); !ok || got != "/data/media/Movies/example.mkv" {
		t.Errorf("plex: /data/library/Movies/example.mkv rewrites to %q (%v)", got, ok)
	}
	if got, ok := p.Rewrite("plex", "/data/Downloads/example.mkv"); !ok || got != "/data/downloads/example.mkv" {
		t.Errorf("plex: /data/Downloads rewrites to %q (%v)", got, ok)
	}
}

func TestDiscoverMapsTheLibraryOntoBoxCategories(t *testing.T) {
	f := arrInstall(t).withCategories()
	p, _ := f.discover(t)
	roundTrip(t, p)

	want := []plan.MediaFolder{
		{From: "4K/Movies", To: "movies-4k"},
		{From: "4K/TV", To: "tv-4k"},
		{From: "Movies", To: "movies"},
		{From: "TV", To: "tv"},
	}
	if len(p.PrimaryData().Folders) != len(want) {
		t.Fatalf("data.folders = %#v, want %#v", p.PrimaryData().Folders, want)
	}
	for i := range want {
		if p.PrimaryData().Folders[i] != want[i] {
			t.Fatalf("data.folders = %#v, want %#v", p.PrimaryData().Folders, want)
		}
	}
	for name, category := range categories() {
		if got := p.Apps[name].Category; got != category {
			t.Errorf("%s: category %q, want %q", name, got, category)
		}
	}
	// Each Arr's own view of its library is the box's directory, and the
	// library's root still maps to /data/media for anything else under it.
	for name, pair := range map[string][2]string{
		"radarr":    {"/library/Movies", "/data/media/movies"},
		"radarr-4k": {"/library/4K/Movies", "/data/media/movies-4k"},
		"sonarr":    {"/library/TV", "/data/media/tv"},
		"sonarr-4k": {"/library/4K/TV", "/data/media/tv-4k"},
	} {
		if got, ok := p.Rewrite(name, pair[0]); !ok || got != pair[1] {
			t.Errorf("%s: %s rewrites to %q (%v), want %q", name, pair[0], got, ok, pair[1])
		}
		if got, ok := p.Rewrite(name, "/library/Other/Show"); !ok || got != "/data/media/Other/Show" {
			t.Errorf("%s: a directory beside the mapped one rewrites to %q (%v)", name, got, ok)
		}
	}
	// Plex sees the library at /media and its sections under it, so it gets
	// the same mapping through its own mount.
	if got, ok := p.Rewrite("plex", "/media/Movies"); !ok || got != "/data/media/movies" {
		t.Errorf("plex: /media/Movies rewrites to %q (%v), want /data/media/movies", got, ok)
	}
	// The download tree keeps its names: nothing under it is renamed.
	if got, ok := p.Rewrite("qbittorrent", "/downloads/Movies"); !ok || got != "/data/downloads/Movies" {
		t.Errorf("qbittorrent: /downloads/Movies rewrites to %q (%v), want /data/downloads/Movies", got, ok)
	}
}

func TestDiscoverRecordsTheDownloadCategory(t *testing.T) {
	f := arrInstall(t).withCategories()
	p, _ := f.discover(t)
	for name, want := range map[string]string{
		"sonarr": "TV", "sonarr-4k": "4K/TV", "radarr": "Movies", "radarr-4k": "4K/Movies",
	} {
		if got := p.Apps[name].DownloadCategory; got != want {
			t.Errorf("%s: downloadCategory %q, want %q", name, got, want)
		}
	}
	// qBittorrent and Plex keep no download category: the first downloads, it
	// does not collect.
	for _, name := range []string{"qbittorrent", "plex"} {
		if got := p.Apps[name].DownloadCategory; got != "" {
			t.Errorf("%s: downloadCategory %q, want none", name, got)
		}
	}
}

func TestDiscoverIgnoresAClientItDoesNotDial(t *testing.T) {
	f := arrInstall(t).withCategories()
	f.bytes(t, "/srv/apps/sonarr/sonarr.db", arrDBWith(t, []string{"/library/TV"}, []clientRow{
		{implementation: "QBittorrent", enabled: false, category: "Old"},
		{implementation: "Transmission", enabled: true, category: "Torrents"},
		{implementation: "QBittorrent", enabled: true, category: "TV"},
	}))
	p, _ := f.discover(t)
	if got := p.Apps["sonarr"].DownloadCategory; got != "TV" {
		t.Errorf("downloadCategory %q, want TV: the enabled qBittorrent client is the one that downloads", got)
	}
}

func TestDiscoverChoosesBetweenTwoRootFoldersWithAReason(t *testing.T) {
	f := arrInstall(t).withCategories()
	f.bytes(t, "/srv/apps/radarr/radarr.db", arrDBWith(t, []string{"/library/Movies", "/library/Old"}, []clientRow{
		{implementation: "QBittorrent", enabled: true, category: "Movies"},
	}))
	p, rep := f.discover(t)
	var got []plan.MediaFolder
	for _, folder := range p.PrimaryData().Folders {
		if folder.To == "movies" {
			got = append(got, folder)
		}
	}
	if len(got) != 1 || got[0].From != "Movies" || !got[0].Default {
		t.Fatalf("the two root folders settled as %#v, want one default entry for Movies", got)
	}
	for _, want := range []string{"Movies", "Old"} {
		if !strings.Contains(got[0].Why, want) {
			t.Errorf("the default's reason does not name %s: %q", want, got[0].Why)
		}
	}
	if !mentions(rep.Notes, "two root folders") {
		t.Errorf("the notes do not say an Arr keeps two root folders: %#v", rep.Notes)
	}
}

func TestDiscoverLeavesARootFolderOutsideTheLibrary(t *testing.T) {
	f := newFixture(t)
	f.categories = categories()
	f.app(t, appSpec{
		name: "sonarr", image: "lscr.io/linuxserver/sonarr:4.0.14", port: 8989,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/sonarr"},
			{volume: "library", path: "/library", host: "/tank/library/library"},
		},
	})
	f.file(t, "/tank/apps/sonarr/config.xml", "<Config><Port>8989</Port></Config>\n")
	f.bytes(t, "/tank/apps/sonarr/sonarr.db", arrDBWith(t, []string{"/library/TV"}, []clientRow{
		{implementation: "QBittorrent", enabled: true, category: "TV"},
	}))
	f.app(t, appSpec{
		name: "radarr", image: "lscr.io/linuxserver/radarr:5.20.1", port: 7878,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/radarr"},
			{volume: "library", path: "/library", host: "/tank/library/library"},
			{volume: "other", path: "/other", host: "/tank/other"},
		},
	})
	f.file(t, "/tank/apps/radarr/config.xml", "<Config><Port>7878</Port></Config>\n")
	f.bytes(t, "/tank/apps/radarr/radarr.db", arrDBWith(t, []string{"/other/Movies"}, []clientRow{
		{implementation: "QBittorrent", enabled: true, category: "Movies"},
	}))
	f.app(t, appSpec{
		name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/tank/apps/qbittorrent"},
			{volume: "downloads", path: "/downloads", host: "/tank/library/Downloads"},
		},
	})
	f.file(t, "/tank/apps/qbittorrent/qBittorrent/qBittorrent.conf",
		"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
	p, rep := f.discover(t)
	for _, folder := range p.PrimaryData().Folders {
		if folder.To == "movies" {
			t.Fatalf("a root folder outside the library was mapped: %#v", folder)
		}
	}
	if !mentions(rep.Notes, "/other/Movies") {
		t.Errorf("the notes do not name the root folder left alone: %#v", rep.Notes)
	}
}

func TestDiscoverMapsABoxNamedLibraryToItself(t *testing.T) {
	f := arrInstall(t).withCategories()
	f.bytes(t, "/srv/apps/radarr/radarr.db", arrDBWith(t, []string{"/library/movies"}, []clientRow{
		{implementation: "QBittorrent", enabled: true, category: "Movies"},
	}))
	p, _ := f.discover(t)
	var got *plan.MediaFolder
	for i := range p.PrimaryData().Folders {
		if p.PrimaryData().Folders[i].To == "movies" {
			got = &p.PrimaryData().Folders[i]
		}
	}
	if got == nil || got.From != "movies" {
		t.Fatalf("a box-named library mapped as %#v, want movies -> movies", got)
	}
	if renames := p.PrimaryData().MediaRenames(); len(renames) != 3 {
		t.Errorf("MediaRenames() = %v, want the three the source named otherwise", renames)
	}
}

func TestDiscoverWithoutChartCategoriesKeepsTheLibrary(t *testing.T) {
	f := arrInstall(t)
	p, rep := f.discover(t)
	if len(p.PrimaryData().Folders) != 0 {
		t.Fatalf("a read with no categories mapped %#v", p.PrimaryData().Folders)
	}
	if !mentions(rep.Notes, "no chart categories") {
		t.Errorf("the notes do not say the read had no categories: %#v", rep.Notes)
	}
}

func mentions(notes []string, want string) bool {
	for _, n := range notes {
		if strings.Contains(n, want) {
			return true
		}
	}
	return false
}

// clientRow is one row of an Arr's DownloadClients table, as the database
type clientRow struct {
	implementation string
	enabled        bool
	category       string
}

// A Seerr's settings say which server it signs in to; the plan carries it, so the
// instance box runs it as is that server's and not the default one. A server box
// does not run is a note, and an unset one says nothing.
func TestDiscoverRecordsTheServerASeerrRequestsFrom(t *testing.T) {
	for _, c := range []struct {
		name, settings, want, note string
	}{
		{name: "jellyfin", settings: `{"main":{"mediaServerType":2}}`, want: "jellyfin"},
		{name: "plex", settings: `{"main":{"mediaServerType":1}}`, want: "plex"},
		{name: "never set up", settings: `{"main":{"mediaServerType":4}}`},
		{name: "older than the key", settings: `{"main":{"apiKey":"x"}}`},
		{name: "emby", settings: `{"main":{"mediaServerType":3}}`, note: "Emby"},
	} {
		t.Run(c.name, func(t *testing.T) {
			f := sourceInstall(t)
			f.app(t, appSpec{
				name: "jellyseerr", image: "fallenbagel/jellyseerr:2.7.3", port: 5055,
				mounts: []mount{{volume: "config", path: "/app/config", host: "/srv/apps/jellyseerr"}},
			})
			f.file(t, "/srv/apps/jellyseerr/settings.json", c.settings)
			p, rep := f.discover(t)
			if got := p.Apps["seerr"].MediaServer; got != c.want {
				t.Errorf("mediaServer %q, want %q", got, c.want)
			}
			notes := strings.Join(rep.Notes, "\n")
			if c.note != "" && !strings.Contains(notes, c.note) {
				t.Errorf("no note names %s:\n%s", c.note, notes)
			}
			if got := roundTrip(t, p).Apps["seerr"].MediaServer; got != c.want {
				t.Errorf("the plan file reads back mediaServer %q, want %q", got, c.want)
			}
		})
	}
	// Settings Seerr cannot have written stop discovery: the config it carries is
	// that file, and a guess at its server is a Seerr nobody can sign in to.
	f := sourceInstall(t)
	f.app(t, appSpec{
		name: "jellyseerr", image: "fallenbagel/jellyseerr:2.7.3", port: 5055,
		mounts: []mount{{volume: "config", path: "/app/config", host: "/srv/apps/jellyseerr"}},
	})
	f.file(t, "/srv/apps/jellyseerr/settings.json", `{"main":`)
	if err := f.discoverErr(t); err == nil || !strings.Contains(err.Error(), "settings.json") {
		t.Fatalf("broken settings: %v, want a refusal naming settings.json", err)
	}
}
