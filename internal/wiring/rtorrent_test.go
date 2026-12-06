package wiring

import (
	"context"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/swizzin/s5n/internal/apps"
)

// TestWiringWiresRtorrent: every Arr gets rTorrent beside qBittorrent and
// Transmission, with the instance's label and its own download directory, at a
// priority below qBittorrent's. The filter is the only address the Job dials.
func TestWiringWiresRtorrent(t *testing.T) {
	h := newHarness(t)
	srv := httptest.NewServer(h.stack.rtorrentHandler())
	t.Cleanup(srv.Close)
	h.config.Instances[1].DownloadCategory = "4K/Movies"
	h.config.Instances[1].SavePath = h.dir + "/data/downloads/4K/Movies"
	h.config.Rtorrent = &RtorrentConfig{URL: srv.URL}
	h.runner.Config = h.config

	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	for _, name := range []string{"rtorrent/ready", "sonarr/rtorrent", "radarr/rtorrent"} {
		if step := stepByName(t, res, name); step.Result != "ok" {
			t.Errorf("%s = %+v, want ok", name, step)
		}
	}
	for _, c := range h.stack.clients["sonarr"] {
		if c.Str("implementation") == "RTorrent" {
			if got := c.Int("priority"); got != 40 {
				t.Errorf("sonarr's rTorrent priority = %d, want 40, below qBittorrent's 1", got)
			}
		}
	}

	// A second run adopts the recorded clients and writes nothing.
	again, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(again))
	}
	for _, name := range []string{"sonarr/rtorrent", "radarr/rtorrent"} {
		if step := stepByName(t, again, name); step.Result != "ok" || step.Detail != "unchanged" {
			t.Errorf("second %s = %+v, want ok unchanged", name, step)
		}
	}
	if again.Writes.Created != 0 || again.Writes.Updated != 0 {
		t.Errorf("second run wrote: %+v", again.Writes)
	}

	// Switching it off leaves the client the Arrs have, as Transmission's does.
	h.config.Rtorrent = nil
	h.runner.Config = h.config
	off, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run with rTorrent off: %v\n%s", err, Summary(off))
	}
	assertRtorrentClient(t, h.stack, "sonarr", strconv.Itoa(portOf(t, srv.URL)), h.config.Instances[0].SavePath)
	for _, name := range []string{"rtorrent/ready", "sonarr/rtorrent"} {
		if hasStepName(off, name) {
			t.Fatalf("a release without rTorrent still reports %s: %s", name, Summary(off))
		}
	}
}

// TestWiringLeavesRtorrentAloneWhenOff: nothing is added when the app is off.
func TestWiringLeavesRtorrentAloneWhenOff(t *testing.T) {
	h := newHarness(t)
	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	for _, name := range []string{"rtorrent/ready", "sonarr/rtorrent", "radarr/rtorrent"} {
		if hasStepName(res, name) {
			t.Fatalf("%s ran with rTorrent off: %s", name, Summary(res))
		}
	}
}

// assertRtorrentClient is the one client the Arrs hold for the app: the filter's
// address, the Arr's own label and directory, and no credential.
func assertRtorrentClient(t *testing.T, stack *fakeStack, instance, port, directory string) {
	t.Helper()
	var found apps.Item
	for _, c := range stack.clients[instance] {
		if c.Str("implementation") == "RTorrent" {
			found = c
		}
	}
	if found == nil {
		t.Fatalf("%s has no rTorrent client: %v", instance, stack.clients[instance])
	}
	fields := map[string]any{}
	for _, f := range found.Fields() {
		fields[f.Str("name")] = f["value"]
	}
	if fields["host"] != "127.0.0.1" {
		t.Errorf("%s: host = %v, want the filter's address", instance, fields["host"])
	}
	if got, _ := fields["port"].(float64); strconv.Itoa(int(got)) != port {
		t.Errorf("%s: port = %v, want %s", instance, fields["port"], port)
	}
	if fields["urlBase"] != "RPC2" {
		t.Errorf("%s: urlBase = %v, want RPC2, the path the filter answers", instance, fields["urlBase"])
	}
	if fields["username"] != "" || fields["password"] != "" {
		t.Errorf("%s: username/password = %v/%v, want none", instance, fields["username"], fields["password"])
	}
	if got, _ := fields[directoryFieldFor(instance)].(string); got != directory {
		t.Errorf("%s: directory = %v, want %s", instance, got, directory)
	}
	if got, _ := fields[categoryFieldFor(instance)].(string); got == "" {
		t.Errorf("%s: the rTorrent client carries no label", instance)
	}
}

// directoryFieldFor is the Arr's own field name for the rTorrent directory, which the
// fake schema above names as the real app does.
func directoryFieldFor(instance string) string {
	if instance == "radarr" {
		return "movieDirectory"
	}
	return "tvDirectory"
}

func categoryFieldFor(instance string) string {
	if instance == "radarr" {
		return "movieCategory"
	}
	return "tvCategory"
}

// portOf is the port an httptest server listens on.
func portOf(t *testing.T, raw string) int {
	t.Helper()
	_, port := mustHostPort(t, raw)
	return port
}

// TestWiringWiresRtorrentIntoAutobrr: autobrr's rTorrent downloader is the whole
// XML-RPC URL, which its client posts verbatim.
func TestWiringWiresRtorrentIntoAutobrr(t *testing.T) {
	h := newHarness(t)
	f := h.withApps(t)
	srv := httptest.NewServer(h.stack.rtorrentHandler())
	t.Cleanup(srv.Close)
	h.config.Rtorrent = &RtorrentConfig{URL: srv.URL}
	h.runner.Config = h.config

	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	if step := stepByName(t, res, "autobrr/downloader/rtorrent"); step.Result != "ok" || step.Detail != "created" {
		t.Fatalf("autobrr/downloader/rtorrent = %+v, want created", step)
	}
	var row apps.Item
	for _, c := range f.autoRows {
		if c.Str("type") == "RTORRENT" {
			row = c
		}
	}
	if row == nil {
		t.Fatalf("autobrr has no rTorrent downloader: %v", f.autoRows)
	}
	if got := row.Str("host"); got != srv.URL+"/RPC2" {
		t.Fatalf("autobrr's rTorrent host = %q, want %q", got, srv.URL+"/RPC2")
	}
	if row.Str("username") != "" || row.Str("password") != "" {
		t.Fatalf("autobrr stored a credential: %v", row)
	}

	again, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(again))
	}
	if step := stepByName(t, again, "autobrr/downloader/rtorrent"); step.Detail != "unchanged" {
		t.Fatalf("second autobrr/downloader/rtorrent = %+v, want unchanged", step)
	}
}
