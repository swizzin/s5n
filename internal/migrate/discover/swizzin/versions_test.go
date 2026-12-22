package swizzin

import (
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/swizzin/s5n/internal/homeguard"
)

func dll(a, b, c, d uint32) string {
	data := []byte("MZ padding \xbd\x04\xef\xfe not a header \xbd\x04\xef\xfe\x00\x00\x01\x00")
	data = binary.LittleEndian.AppendUint32(data, a<<16|b)
	data = binary.LittleEndian.AppendUint32(data, c<<16|d)
	return string(data) + "tail"
}

func TestInstalledVersions(t *testing.T) {
	f := newFixture(t)
	f.write(dpkgStatus, "Package: qbittorrent-nox\nStatus: install ok installed\nVersion: 1:4.5.2-3+deb12u1\n\n"+
		"Package: jellyfin-server\nStatus: hold ok installed\nVersion: 12.4+deb12\n\n"+
		"Package: plexmediaserver\nStatus: install ok installed\nVersion: 1.43.6.11212-fa660d0cd\n\n"+
		"Package: rtorrent\nStatus: deinstall ok config-files\nVersion: 0.9.8-1\n\n"+
		"Package: deluge-common\nStatus: install ok installed\nVersion: 2.0.3-4\n")
	f.write("/opt/Prowlarr/Prowlarr.dll", dll(3, 3, 0, 5874))
	f.write("/opt/Radarr/Radarr.dll", "MZ no version here")
	f.write("/home/alice/Jackett/jackett.dll", dll(0, 25, 242, 0))
	f.write("/home/alice/nzbget/ChangeLog.md", "nzbget-v26.3\n  - Important\nnzbget-v26.2\n")
	f.write("/opt/nzbhydra2/changelog.md", "### v9.6.0 (2026-12-21)\n\n### v9.5.0 (2026-12-01)\n")
	f.write("/opt/bazarr/VERSION", "v1.6.3\n")
	f.write("/opt/sabnzbd/sabnzbd/version.py", "# __version__\n__version__ = \"5.2.0\"\n__baseline__ = \"21c\"\n")
	f.write("/opt/tautulli/plexpy/version.py", "MAJOR_VERSION = 2\nMINOR_VERSION = 19\nPATCH_VERSION = 2\nPLEXPY_RELEASE_VERSION = f\"v{__version__}\"\n")
	f.write("/opt/calibreweb/cps/constants.py", "NIGHTLY_VERSION = dict()\nSTABLE_VERSION =  '0.6.28'\n")
	f.write("/usr/lib/node_modules/flood/package.json", `{"name":"flood","version":"4.11.0"}`)
	f.write("/usr/bin/netronome", "not a Go program")
	f.mkdir("/usr/bin/qui")

	r := NewWith(Options{Root: f.root})
	packages := r.installedPackages()
	owner := homeguard.User{Name: "alice", Home: "/home/alice"}
	for lock, want := range map[string]string{
		"qbittorrent": "4.5.2", "jellyfin": "12.4", "plex": "1.43.6.11212", "deluge": "2.0.3",
		"rtorrent": "", "syncthing": "",
		"prowlarr": "3.3.0.5874", "radarr": "", "sonarr": "", "jackett": "0.25.242.0",
		"nzbget": "26.3", "nzbhydra": "9.6.0", "bazarr": "1.6.3", "sabnzbd": "5.2.0",
		"tautulli": "2.19.2", "calibreweb": "0.6.28", "flood": "4.11.0", "autobrr": "", "netronome": "", "qui": "",
	} {
		if got := r.installedVersion(lock, owner, packages); got != want {
			t.Errorf("%s = %q, want %q", lock, got, want)
		}
	}
}

func TestEverySwizzinAppHasAVersionSource(t *testing.T) {
	for lock := range specs {
		if lock == "autobrr" {
			continue
		}
		if s := versionSources[lock]; len(s.packages)+len(s.files) == 0 {
			t.Errorf("%s has no version source", lock)
		}
	}
}

func TestAGoProgramWithoutAReleaseHasNoVersion(t *testing.T) {
	exe, err := os.Open(filepath.Clean(os.Args[0]))
	if err != nil {
		t.Fatal(err)
	}
	defer exe.Close()
	if got := plainVersion(goVersion(exe)); got != "" {
		t.Errorf("a development build reads as %q", got)
	}
}
