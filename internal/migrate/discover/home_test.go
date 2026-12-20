package discover

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// A data root that is a user's home directory is refused: the layout that
// widens to it names what it holds and does not suggest moving the trees can
// be done without repointing each app's stored paths.
func TestDiscoverRefusesAHomeAsDataRoot(t *testing.T) {
	for _, marker := range []string{".ssh", ".kube", ".config/box"} {
		t.Run(marker, func(t *testing.T) {
			base := t.TempDir()
			if err := os.MkdirAll(filepath.Join(base, marker), 0o755); err != nil {
				t.Fatal(err)
			}
			configQbit := filepath.Join(base, ".config", "qbittorrent")
			configSonarr := filepath.Join(base, ".config", "sonarr")
			f := newFixture(t)
			f.categories = map[string]string{"sonarr": "tv"}
			f.app(t, appSpec{
				name: "qbittorrent", image: "ghcr.io/home-operations/qbittorrent:5.3.0", port: 8080,
				mounts: []mount{
					{volume: "config", path: "/config", host: configQbit},
					{volume: "downloads", path: "/downloads", host: filepath.Join(base, "torrents", "complete")},
				},
			})
			f.file(t, filepath.Join(configQbit, "qBittorrent", "qBittorrent.conf"),
				"[BitTorrent]\nSession\\DefaultSavePath=/downloads\n\n[WebUI]\nPort=8080\n")
			f.app(t, appSpec{
				name: "sonarr", image: "lscr.io/linuxserver/sonarr:5.0.0", port: 8989,
				mounts: []mount{
					{volume: "config", path: "/config", host: configSonarr},
					{volume: "library", path: "/library", host: filepath.Join(base, "Media")},
				},
			})
			f.file(t, filepath.Join(configSonarr, "config.xml"), "<Config><Port>8989</Port></Config>\n")
			f.bytes(t, filepath.Join(configSonarr, "sonarr.db"), arrDB(t, "/library/TV"))
			err := f.discoverErr(t)
			for _, want := range []string{base, marker, "repointing each app's paths to them", "swizzin reader does the move itself"} {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal = %v, want it to say %q", err, want)
				}
			}
		})
	}
}
