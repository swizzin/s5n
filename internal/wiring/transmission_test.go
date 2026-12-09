package wiring

import (
	"context"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/apps"
)

// TestWiringWiresTransmission: every Arr gets Transmission beside qBittorrent, with
// that instance's download directory and the last priority, so a grab keeps going to
// qBittorrent until the person changes it.
func TestWiringWiresTransmission(t *testing.T) {
	h := newHarness(t)
	srv := httptest.NewServer(h.stack.transmissionHandler(false))
	t.Cleanup(srv.Close)
	// A migrated box may keep a category with a subcategory level: Transmission's
	// category field cannot hold it, which is why the client carries the directory.
	h.config.Instances[1].DownloadCategory = "4K/Movies"
	h.config.Instances[1].SavePath = h.dir + "/data/downloads/4K/Movies"
	h.config.Transmission = &TransmissionConfig{URL: srv.URL, URLBase: "/transmission/"}
	h.runner.Config = h.config

	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	for _, name := range []string{"transmission/ready", "sonarr/transmission", "radarr/transmission"} {
		if step := stepByName(t, res, name); step.Result != "ok" {
			t.Errorf("%s = %+v, want ok", name, step)
		}
	}
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	port, _ := strconv.Atoi(u.Port())
	assertTransmissionClient(t, h.stack, "sonarr", port, h.config.Instances[0].SavePath, "tvDirectory")
	assertTransmissionClient(t, h.stack, "radarr", port, h.config.Instances[1].SavePath, "movieDirectory")
	if got := h.stack.clients["sonarr"][1].Int("priority"); got != 50 {
		t.Errorf("sonarr's Transmission priority = %d, want 50", got)
	}

	// A second run adopts the recorded clients and writes nothing.
	again, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(again))
	}
	for _, name := range []string{"sonarr/transmission", "radarr/transmission"} {
		if step := stepByName(t, again, name); step.Result != "ok" || step.Detail != "unchanged" {
			t.Errorf("second %s = %+v, want ok unchanged", name, step)
		}
	}
	if again.Writes.Created != 0 || again.Writes.Updated != 0 {
		t.Errorf("second run wrote: %+v", again.Writes)
	}

	// Switching Transmission off leaves the client the Arrs have, as NZBGet's does:
	// removing an app is the person's to do in the Arr's own UI.
	h.config.Transmission = nil
	h.runner.Config = h.config
	off, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run with Transmission off: %v\n%s", err, Summary(off))
	}
	assertTransmissionClient(t, h.stack, "sonarr", port, h.config.Instances[0].SavePath, "tvDirectory")
	for _, name := range []string{"transmission/ready", "sonarr/transmission"} {
		if hasStepName(off, name) {
			t.Fatalf("a release without Transmission still reports %s: %s", name, Summary(off))
		}
	}
}

// TestWiringLeavesTransmissionAloneWhenOff: nothing is added when the app is off.
func TestWiringLeavesTransmissionAloneWhenOff(t *testing.T) {
	h := newHarness(t)
	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	for _, name := range []string{"transmission/ready", "sonarr/transmission", "radarr/transmission"} {
		if hasStepName(res, name) {
			t.Fatalf("%s ran with Transmission off: %s", name, Summary(res))
		}
	}
	if len(h.stack.clients["sonarr"]) != 1 {
		t.Fatalf("sonarr has %d clients with Transmission off, want its qBittorrent", len(h.stack.clients["sonarr"]))
	}
}

// assertTransmissionClient is one client an Arr holds for the app: the release's
// Service under the route's prefix, no credential, no category (a label here), and a
// download directory per instance.
func assertTransmissionClient(t *testing.T, stack *fakeStack, instance string, port int, directory, directoryField string) {
	t.Helper()
	var found apps.Item
	for _, c := range stack.clients[instance] {
		if c.Str("implementation") == "Transmission" {
			found = c
		}
	}
	if found == nil {
		t.Fatalf("%s has no Transmission client: %v", instance, stack.clients[instance])
	}
	fields := map[string]any{}
	for _, f := range found.Fields() {
		fields[f.Str("name")] = f["value"]
	}
	if fields["host"] != "127.0.0.1" {
		t.Errorf("%s: host = %v, want the app's address", instance, fields["host"])
	}
	if got, _ := fields["port"].(float64); int(got) != port {
		t.Errorf("%s: port = %v, want %d", instance, fields["port"], port)
	}
	if fields["urlBase"] != "/transmission/" {
		t.Errorf("%s: urlBase = %v, want the route's prefix", instance, fields["urlBase"])
	}
	if fields["username"] != "" || fields["password"] != "" {
		t.Errorf("%s: username/password = %v/%v, want none: the daemon has no login", instance, fields["username"], fields["password"])
	}
	for name, value := range fields {
		if strings.HasSuffix(name, "Category") && value != "" {
			t.Errorf("%s: %s = %v, want none: Transmission's category is a label the Arrs restrict", instance, name, value)
		}
	}
	if fields[directoryField] != directory {
		t.Errorf("%s: %s = %v, want %s", instance, directoryField, fields[directoryField], directory)
	}
}

// hasStepName reports whether the receipt holds a step, for the assertions that it
// does not.
func hasStepName(res *Result, name string) bool {
	for _, s := range res.Steps {
		if s.Name == name {
			return true
		}
	}
	return false
}

// TestWiringWiresTransmissionIntoAutobrr: autobrr's download clients are its own
// objects, and one of them is the release's Transmission with the route's prefix,
// since autobrr appends /rpc to the host it is given.
func TestWiringWiresTransmissionIntoAutobrr(t *testing.T) {
	h := newHarness(t)
	f := h.withApps(t)
	srv := httptest.NewServer(h.stack.transmissionHandler(false))
	t.Cleanup(srv.Close)
	h.config.Transmission = &TransmissionConfig{URL: srv.URL, URLBase: "/transmission/"}
	h.runner.Config = h.config

	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	if step := stepByName(t, res, "autobrr/downloader/transmission"); step.Result != "ok" || step.Detail != "created" {
		t.Fatalf("autobrr/downloader/transmission = %+v, want created", step)
	}
	var row apps.Item
	for _, c := range f.autoRows {
		if c.Str("type") == "TRANSMISSION" {
			row = c
		}
	}
	if row == nil {
		t.Fatalf("autobrr has no Transmission downloader: %v", f.autoRows)
	}
	if got := row.Str("host"); got != srv.URL+"/transmission/" {
		t.Fatalf("autobrr's Transmission host = %q, want %q: it appends /rpc", got, srv.URL+"/transmission/")
	}
	if row.Str("username") != "" || row.Str("password") != "" {
		t.Fatalf("autobrr stored a credential the daemon has no login for: %v", row)
	}

	again, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(again))
	}
	if step := stepByName(t, again, "autobrr/downloader/transmission"); step.Detail != "unchanged" {
		t.Fatalf("second autobrr/downloader/transmission = %+v, want unchanged", step)
	}
}
