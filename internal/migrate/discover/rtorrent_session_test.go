package discover

import (
	"context"
	"strings"
	"testing"
)

func rtorrentSource(t *testing.T, rc string, files map[string]string) Result {
	t.Helper()
	f := newFixture(t)
	f.app(t, appSpec{
		name: "rtorrent", image: "ghcr.io/swizzin/rtorrent:0.16.29", port: 5000,
		mounts: []mount{
			{volume: "config", path: "/config", host: "/srv/apps/rtorrent"},
			{volume: "downloads", path: "/downloads", host: "/srv/library/Downloads"},
		},
		env: map[string]string{"PUID": "1000", "PGID": "1000"},
	})
	f.file(t, "/srv/apps/rtorrent/rtorrent.rc", rc)
	for name, body := range files {
		f.file(t, "/srv/apps/rtorrent/"+name, body)
	}
	f.service(t, "rtorrent", "media", "rtorrent")
	res, err := Read(context.Background(), NewDirectory(f.manifests), Options{
		Config:   f.host(),
		TempDir:  t.TempDir(),
		Device:   func(string) (uint64, error) { return 0, nil },
		RootDir:  func(p string) string { return p },
		Variants: f.variants,
	})
	if err != nil {
		t.Fatalf("Read: %v", err)
	}
	return res
}

func TestRtorrentTildeSessionRuleUsesConfigHome(t *testing.T) {
	res := rtorrentSource(t,
		"network.port_range.set = 50000-50000\ndirectory.default.set = /downloads\nsession.path.set = ~/.sessions\n",
		map[string]string{
			".sessions/abc.torrent":          "d4:infod4:name4:Showee",
			".sessions/abc.torrent.rtorrent": "d4:infod4:name4:Showe8:rtorrentd9:directory10:/downloads5:statei1eee",
		})
	found := false
	for _, r := range res.Plan.Apps["rtorrent"].Paths {
		if r.From == "/config/.sessions" && r.To == "/config/sessions" {
			found = true
		}
		if strings.Contains(r.From, "~") {
			t.Errorf("plan path rule kept an unexpanded tilde: %+v", r)
		}
	}
	if !found {
		t.Fatalf("plan path rules omit /config/.sessions -> /config/sessions: %+v", res.Plan.Apps["rtorrent"].Paths)
	}
}

func TestRtorrentFallbackRuleOnlyForPresentSessionDir(t *testing.T) {
	res := rtorrentSource(t,
		"network.port_range.set = 50000-50000\ndirectory.default.set = /downloads\n",
		map[string]string{
			"sessions/abc.torrent":          "d4:infod4:name4:Showee",
			"sessions/abc.torrent.rtorrent": "d4:infod4:name4:Showe8:rtorrentd9:directory10:/downloads5:statei1eee",
		})
	for _, r := range res.Plan.Apps["rtorrent"].Paths {
		if r.From == "/config/.sessions" {
			t.Fatalf("plan gained an unused session rule for a missing directory: %+v", res.Plan.Apps["rtorrent"].Paths)
		}
	}
}
