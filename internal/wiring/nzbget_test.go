package wiring

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/swizzin/s5n/internal/apps"
)

// TestWiringWiresNzbget: every Arr gets NZBGet beside qBittorrent (and SABnzbd,
// when it runs), with the instance's own category and no credential or prefix.
func TestWiringWiresNzbget(t *testing.T) {
	h := newHarness(t)
	srv := httptest.NewServer(h.stack.nzbgetHandler(false))
	t.Cleanup(srv.Close)
	// The 4K instance's category is the nested one: the Arr's own test compares the
	// name exactly, so the client carries the spelling the chart's init creates.
	h.config.Instances[1].DownloadCategory = "4K/Movies"
	h.config.Nzbget = &NzbgetConfig{URL: srv.URL}
	h.runner.Config = h.config

	res, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("run: %v\n%s", err, Summary(res))
	}
	for _, name := range []string{"nzbget/ready", "sonarr/nzbget", "radarr/nzbget"} {
		if step := stepByName(t, res, name); step.Result != "ok" {
			t.Errorf("%s = %+v, want ok", name, step)
		}
	}
	assertNzbgetClient(t, h.stack, "sonarr", "tv", "tvCategory")
	assertNzbgetClient(t, h.stack, "radarr", "4K/Movies", "movieCategory")

	// A second run adopts the recorded clients and writes nothing.
	again, err := h.runner.Run(context.Background())
	if err != nil {
		t.Fatalf("second run: %v\n%s", err, Summary(again))
	}
	for _, name := range []string{"sonarr/nzbget", "radarr/nzbget"} {
		step := stepByName(t, again, name)
		if step.Result != "ok" || step.Detail != "unchanged" {
			t.Errorf("second %s = %+v, want ok unchanged", name, step)
		}
	}
	if again.Writes.Created != 0 || again.Writes.Updated != 0 {
		t.Errorf("second run wrote: %+v", again.Writes)
	}
}

// assertNzbgetClient is the one client an Arr holds for the app: the release's
// Service, no prefix, no credential, and the category field that Arr's kind spells.
func assertNzbgetClient(t *testing.T, stack *fakeStack, instance, category, field string) {
	t.Helper()
	var found apps.Item
	for _, c := range stack.clients[instance] {
		if c.Str("implementation") == "Nzbget" {
			found = c
		}
	}
	if found == nil {
		t.Fatalf("%s has no NZBGet client: %v", instance, stack.clients[instance])
	}
	fields := map[string]any{}
	for _, f := range found.Fields() {
		fields[f.Str("name")] = f["value"]
	}
	if fields["host"] != "127.0.0.1" {
		t.Errorf("%s: host = %v, want the app's address", instance, fields["host"])
	}
	if fields["urlBase"] != "" {
		t.Errorf("%s: urlBase = %v, want none: the route strips the prefix", instance, fields["urlBase"])
	}
	if fields["username"] != "" || fields["password"] != "" {
		t.Errorf("%s: username/password = %v/%v, want none", instance, fields["username"], fields["password"])
	}
	if fields[field] != category {
		t.Errorf("%s: %s = %v, want %q", instance, field, fields[field], category)
	}
}

// TestWiringFailsWhenNzbgetAnswersAFault: the app answering with a fault is not a
// readiness, and the row fails rather than the Arrs getting a client it cannot test.
func TestWiringFailsWhenNzbgetAnswersAFault(t *testing.T) {
	h := newHarness(t)
	srv := httptest.NewServer(h.stack.nzbgetHandler(true))
	t.Cleanup(srv.Close)
	h.config.Nzbget = &NzbgetConfig{URL: srv.URL}
	h.config.TimeoutSeconds = 1
	h.runner.Config = h.config

	res, err := h.runner.Run(context.Background())
	if err == nil {
		t.Fatalf("a faulting NZBGet passed: %s", Summary(res))
	}
	step := stepByName(t, res, "nzbget/ready")
	if step.Result == "ok" {
		t.Fatalf("nzbget/ready = %+v, want a failure", step)
	}
}
