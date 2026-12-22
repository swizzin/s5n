package update

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"reflect"
	"sort"
	"strings"
	"testing"
	"time"

	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"

	"github.com/swizzin/s5n/internal/apps"
	"github.com/swizzin/s5n/internal/playback"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/snapshot"
)

// playbackChartOpts changes the fixture chart's values or variants for one
// published release, so tests can build image-only and beyond-image moves.
type playbackChartOpts struct {
	tags           map[string]string
	digests        map[string]string
	appMarker      map[string]string
	appProbePath   map[string]string
	appMountPath   map[string]string
	appCPU         map[string]string
	podLabels      map[string]string
	podAnnotations map[string]string
	ports          map[string]int
	initImage      string
	template       string
	schema         string
	extraTop       string
	upgradeFrom    string
}

func (o playbackChartOpts) tag(app string) string {
	if v := o.tags[app]; v != "" {
		return v
	}
	return "1.0.0"
}

func (o playbackChartOpts) digest(app string) string {
	if v := o.digests[app]; v != "" {
		return v
	}
	return digestA
}

func buildPlaybackRelease(t *testing.T, version string, opts playbackChartOpts) release.Chart {
	t.Helper()
	ch, err := loader.LoadDir("testdata/playback-chart")
	if err != nil {
		t.Fatalf("load fixture chart: %v", err)
	}
	valuesYAML := buildPlaybackChartValues(opts) + opts.extraTop
	variantsYAML := buildPlaybackVariants(opts)
	if opts.schema != "" {
		ch.Schema = []byte(opts.schema)
	}
	for _, f := range ch.Raw {
		if f.Name == "values.yaml" {
			f.Data = []byte(valuesYAML)
		}
		if f.Name == "values.schema.json" && opts.schema != "" {
			f.Data = []byte(opts.schema)
		}
	}
	var catalog, variants []byte
	for _, f := range ch.Files {
		switch f.Name {
		case "variants.yaml":
			f.Data = []byte(variantsYAML)
			variants = f.Data
		case "catalog.yaml":
			catalog = f.Data
		}
	}
	if opts.template != "" {
		for _, f := range ch.Templates {
			if f.Name == "templates/statefulset.yaml" {
				f.Data = []byte(opts.template)
			}
		}
	}
	path, err := chartutil.Save(ch, t.TempDir())
	if err != nil {
		t.Fatalf("package playback chart: %v", err)
	}
	archive, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read playback chart archive: %v", err)
	}
	upgradeFrom := opts.upgradeFrom
	if upgradeFrom == "" {
		upgradeFrom = "0.4.0"
	}
	return release.Chart{
		Ref:        "playback",
		Name:       "playback",
		Version:    version,
		AppVersion: version,
		Annotations: map[string]string{
			release.MinBoxAnnotation:      "0.4.0",
			release.UpgradeFromAnnotation: upgradeFrom,
		},
		Values:   []byte(valuesYAML),
		Schema:   ch.Schema,
		Catalog:  catalog,
		Variants: variants,
		Digest:   chartDigest(version),
		Archive:  archive,
	}
}

func buildPlaybackChartValues(opts playbackChartOpts) string {
	var b strings.Builder
	fmt.Fprintf(&b, "login: alice\nmarker: same\ninitImage: %q\n", opts.initImage)
	writeYAMLMap(&b, "podLabels", opts.podLabels, 0)
	writeYAMLMap(&b, "podAnnotations", opts.podAnnotations, 0)
	b.WriteString(`storage:
  data:
    existingClaim: ""
    hostPath: /srv/s5n/data
    size: 1Ti
  config:
    existingClaim: ""
    hostPath: /srv/s5n/config
    size: 20Gi
apps:
`)
	for _, app := range []struct {
		name string
		port int
	}{{"plex", 32400}, {"jellyfin", 8096}, {"emby", 8096}, {"sonarr", 8989}} {
		enabled := "false"
		if app.name == "sonarr" {
			enabled = "false"
		}
		port := app.port
		if opts.ports[app.name] != 0 {
			port = opts.ports[app.name]
		}
		fmt.Fprintf(&b, "  %s:\n    enabled: %s\n    port: %d\n    image: {}\n", app.name, enabled, port)
		if v := opts.appMarker[app.name]; v != "" {
			fmt.Fprintf(&b, "    marker: %q\n", v)
		}
		if v := opts.appProbePath[app.name]; v != "" {
			fmt.Fprintf(&b, "    probePath: %q\n", v)
		}
		if v := opts.appMountPath[app.name]; v != "" {
			fmt.Fprintf(&b, "    mountPath: %q\n", v)
		}
		if v := opts.appCPU[app.name]; v != "" {
			fmt.Fprintf(&b, "    resources:\n      limits:\n        cpu: %q\n", v)
		}
	}
	return b.String()
}

func writeYAMLMap(b *strings.Builder, key string, values map[string]string, indent int) {
	pad := strings.Repeat(" ", indent)
	if len(values) == 0 {
		fmt.Fprintf(b, "%s%s: {}\n", pad, key)
		return
	}
	fmt.Fprintf(b, "%s%s:\n", pad, key)
	keys := make([]string, 0, len(values))
	for k := range values {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		fmt.Fprintf(b, "%s  %s: %q\n", pad, k, values[k])
	}
}

func buildPlaybackVariants(opts playbackChartOpts) string {
	var b strings.Builder
	for _, app := range []string{"plex", "jellyfin", "emby", "sonarr"} {
		fmt.Fprintf(&b, "%s:\n  default:\n    repository: registry.example.com/seedbox/%s\n    tag: %q\n    digest: %s\n",
			app, app, opts.tag(app), opts.digest(app))
	}
	return b.String()
}

// playbackSecrets is the release Secret in memory.
type playbackSecrets map[string]string

func (s playbackSecrets) Get(_ context.Context, key string) (string, error) {
	return s[key], nil
}

// playbackDoer answers probes from one test handler.
type playbackDoer struct {
	requests []string
	respond  func(*http.Request) (*http.Response, error)
}

func (d *playbackDoer) Do(r *http.Request) (*http.Response, error) {
	d.requests = append(d.requests, r.URL.Hostname()+r.URL.Path)
	if d.respond == nil {
		return nil, fmt.Errorf("unexpected probe to %s", r.URL.Hostname())
	}
	return d.respond(r)
}

func playbackResponse(status int, body string) (*http.Response, error) {
	return &http.Response{
		StatusCode: status,
		Status:     fmt.Sprintf("%d %s", status, http.StatusText(status)),
		Header:     http.Header{"Content-Type": {"application/json"}},
		Body:       io.NopCloser(strings.NewReader(body)),
	}, nil
}

func playbackJSON(body string) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) { return playbackResponse(200, body) }
}

// playbackHarness is one update with the playback fixture chart.
type playbackHarness struct {
	*harness
	doer    *playbackDoer
	secrets playbackSecrets
	charts  map[string]release.Chart
}

func newPlaybackHarness(t *testing.T, enabled []string, extraValues string) *playbackHarness {
	t.Helper()
	h := newHarness(t)
	dir := t.TempDir()
	grant := dir + "/grant.yaml"
	values := dir + "/values.yaml"
	grantYAML := `namespace: testbox
login: alice
global:
  puid: 1000
  pgid: 1000
storage:
  data:
    path: ` + dir + `/data
  config:
    path: ` + dir + `/config
gateway:
  host: box.example.com
  parentRef:
    name: s5n
    namespace: s5n-gateway
networkPolicy:
  enabled: true
allow:
  - all
`
	if err := os.WriteFile(grant, []byte(grantYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	var valuesYAML strings.Builder
	valuesYAML.WriteString("apps:\n")
	for _, app := range enabled {
		fmt.Fprintf(&valuesYAML, "  %s:\n    enabled: true\n", app)
	}
	valuesYAML.WriteString(extraValues)
	if err := os.WriteFile(values, []byte(valuesYAML.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	h.grant, h.values = grant, values
	h.charts = &fakeCharts{charts: map[string]release.Chart{}}
	h.u.Charts = h.charts
	h.u.PlaybackHold = time.Hour
	p := &playbackHarness{harness: h, doer: &playbackDoer{}, secrets: playbackSecrets{
		"plex-token":            "plex-secret-token",
		"jellyfin-box-password": "jellyfin-secret-token",
		"emby-user-password":    "emby-secret-token",
	}, charts: map[string]release.Chart{}}
	h.u.OpenSecret = func(string) (playback.SecretReader, error) { return p.secrets, nil }
	h.u.PlaybackHTTP = p.doer
	return p
}

func (p *playbackHarness) publish(t *testing.T, version string, opts playbackChartOpts) release.Chart {
	t.Helper()
	ch := buildPlaybackRelease(t, version, opts)
	p.charts[version] = ch
	p.harness.charts.charts[version] = ch
	upgradeFrom := opts.upgradeFrom
	if upgradeFrom == "" {
		upgradeFrom = "0.4.0"
	}
	p.harness.charts.releases = append(p.harness.charts.releases, release.Published{
		Version: version, MinBox: "0.4.0", UpgradeFrom: upgradeFrom,
	})
	return ch
}

func (p *playbackHarness) install(t *testing.T, version string) {
	t.Helper()
	ch, ok := p.charts[version]
	if !ok {
		t.Fatalf("no fixture chart %s", version)
	}
	sb, err := seedbox.Load(p.grant, p.values)
	if err != nil {
		t.Fatal(err)
	}
	deployed, err := sb.Effective(seedbox.Chart{Values: ch.Values, Schema: ch.Schema})
	if err != nil {
		t.Fatal(err)
	}
	// Helm stores the release config as JSON in a Secret, so numbers read back
	// as float64; model that round trip.
	raw, err := json.Marshal(deployed)
	if err != nil {
		t.Fatal(err)
	}
	var stored map[string]any
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	p.rel.state = release.ReleaseState{
		Exists: true, ChartVersion: version, Revision: 3, Status: "deployed", Chart: ch,
		Values: stored,
	}
}

func (p *playbackHarness) timer(t *testing.T) (Result, error) {
	t.Helper()
	return p.u.Run(context.Background(), Options{
		Apply: release.Options{GrantPath: p.grant, ValuesPath: p.values, ChartRepo: "example.invalid"},
		Timer: true,
	})
}

func (p *playbackHarness) manual(t *testing.T) (Result, error) {
	t.Helper()
	return p.u.Run(context.Background(), Options{
		Apply: release.Options{GrantPath: p.grant, ValuesPath: p.values, ChartRepo: "example.invalid"},
	})
}

func (p *playbackHarness) check(t *testing.T) (Result, error) {
	t.Helper()
	return p.u.Run(context.Background(), Options{
		Apply: release.Options{GrantPath: p.grant, ValuesPath: p.values, ChartRepo: "example.invalid"},
		Check: true,
	})
}

// holdsAt evaluates the first apply's Holds overlay on chart at these values.
func (p *playbackHarness) holdsAt(t *testing.T, call int, chart release.Chart) map[string]any {
	t.Helper()
	if call >= len(p.app.calls) {
		t.Fatalf("apply call %d missing; calls = %d", call, len(p.app.calls))
	}
	holds := p.app.calls[call].Holds
	if holds == nil {
		return nil
	}
	sb, err := seedbox.Load(p.grant, p.values)
	if err != nil {
		t.Fatal(err)
	}
	values, err := sb.Effective(seedbox.Chart{Values: chart.Values, Schema: chart.Schema})
	if err != nil {
		t.Fatal(err)
	}
	overlay, err := holds(context.Background(), sb, chart, values)
	if err != nil {
		t.Fatalf("Holds overlay: %v", err)
	}
	return overlay
}

func TestPlaybackHoldNobodyPlayingUpdatesNormally(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[]}}`)

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 2 || p.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the normal two applies to 0.5.0", p.app.calls)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"plex", "sonarr"}) {
		t.Fatalf("steps = %+v, want both apps moving", res.Steps)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want no hold when nobody is playing", p.state.state.Playback)
	}
	if p.app.calls[0].Holds != nil {
		t.Fatal("an unheld update carried a playback overlay")
	}
	if len(p.doer.requests) != 1 || !strings.Contains(p.doer.requests[0], "plex") {
		t.Fatalf("probes = %v, want only plex (sonarr has no playback declaration)", p.doer.requests)
	}
}

func TestPlaybackHoldImageOnlyKeepsPlayingAppWhileOthersMove(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	target := p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	seenToken := ""
	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		if r.URL.Hostname() != "plex" || r.URL.Path != "/status/sessions" {
			return nil, fmt.Errorf("unexpected probe %s%s", r.URL.Hostname(), r.URL.Path)
		}
		seenToken = r.Header.Get("X-Plex-Token")
		return playbackResponse(200, `{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"},"User":{"title":"alice"}}]}}`)
	}

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 2 || p.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the chart to advance to 0.5.0", p.app.calls)
	}
	if p.confirm.asks != 0 {
		t.Fatalf("--timer asked %d questions on a held update, want none", p.confirm.asks)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"sonarr"}) {
		t.Fatalf("Moving = %+v, want only sonarr: plex stays on its image", res.Steps)
	}
	if len(p.scales()) != 1 || p.scales()[0] != "sonarr=0" {
		t.Fatalf("scales = %v, want only sonarr stopped for its snapshot", p.scales())
	}
	if len(p.snaps.takes) != 1 || !reflect.DeepEqual(p.snaps.takes[0].apps, []string{"sonarr"}) {
		t.Fatalf("snapshots = %+v, want only sonarr", p.snaps.takes)
	}
	if seenToken != "plex-secret-token" {
		t.Fatalf("probe token header = %q, want the release Secret's plex-token", seenToken)
	}
	overlay := p.holdsAt(t, 0, target)
	wantOverlay := map[string]any{"apps": map[string]any{"plex": map[string]any{"image": map[string]any{
		"tag":    "1.0.0",
		"digest": digestA,
	}}}}
	if !reflect.DeepEqual(overlay, wantOverlay) {
		t.Fatalf("overlay = %#v, want %#v", overlay, wantOverlay)
	}
	if len(p.state.state.Playback) != 1 {
		t.Fatalf("Playback = %+v, want one image hold", p.state.state.Playback)
	}
	hold := p.state.state.Playback[0]
	if hold.App != "plex" || hold.Whole || hold.Reason != "image-only" || hold.Streams != 1 ||
		hold.Target != "0.5.0" || hold.Image.Tag != "1.0.0" || hold.Image.Digest != digestA ||
		!hold.FirstHeld.Equal(p.now) || !hold.Deadline.Equal(p.now.Add(time.Hour)) {
		t.Fatalf("hold = %+v, want image-only plex held a day from now", hold)
	}
	if !strings.Contains(p.out.String(), "plex") || !strings.Contains(p.out.String(), "1 stream (alice)") ||
		!strings.Contains(p.out.String(), "update held at 1.0.0 until") {
		t.Fatalf("held row missing:\n%s", p.out)
	}
	raw, err := json.Marshal(p.state.state)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "plex-secret-token") || strings.Contains(string(raw), "alice") {
		t.Fatalf("update.json leaked a secret or user: %s", raw)
	}
}

func TestPlaybackHoldRetrySameReleaseKeepsFirstHeldThenClears(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.install(t, "0.5.0")
	firstHeld := p.now.Add(-30 * time.Minute)
	p.state.state.Playback = []PlaybackHold{{
		App:       "plex",
		FirstHeld: firstHeld,
		Deadline:  firstHeld.Add(time.Hour),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Streams:   1,
		Reason:    "image-only",
	}}
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)

	// Still playing: keep holding and save a completed check, drawing nothing.
	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("retry update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 0 || len(p.scales()) != 0 || len(p.snaps.takes) != 0 {
		t.Fatalf("a held retry wrote: applies=%d scales=%v takes=%d", len(p.app.calls), p.scales(), len(p.snaps.takes))
	}
	if !res.Current {
		t.Fatalf("res = %+v, want current while the image hold stays", res)
	}
	if !p.state.state.LastCheck.Equal(p.now) {
		t.Fatalf("LastCheck = %v, want %v (a held timer check is completed)", p.state.state.LastCheck, p.now)
	}
	if len(p.state.state.Playback) != 1 || !p.state.state.Playback[0].FirstHeld.Equal(firstHeld) ||
		!p.state.state.Playback[0].Deadline.Equal(firstHeld.Add(time.Hour)) {
		t.Fatalf("Playback = %+v, want first-held preserved", p.state.state.Playback)
	}
	if !strings.Contains(p.out.String(), "is current") || !strings.Contains(p.out.String(), "update held at 1.0.0 until") {
		t.Fatalf("held retry output missing:\n%s", p.out)
	}

	// Nobody playing now: apply the same release's normal image and clear the hold.
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[]}}`)
	res, err = p.timer(t)
	if err != nil {
		t.Fatalf("clearing update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 2 || p.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the same-release image move", p.app.calls)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.5.0" || res.Steps[0].To != "0.5.0" ||
		!reflect.DeepEqual(res.Steps[0].Moving, []string{"plex"}) {
		t.Fatalf("steps = %+v, want one same-version plex move", res.Steps)
	}
	if p.app.calls[0].Holds != nil {
		t.Fatal("the clearing apply still carried a playback overlay")
	}
	change := res.Steps[0].Images["plex"]
	if change.Ran.Tag != "1.0.0" || change.Ran.Digest != digestA || change.MovedTo.Tag != "2.0.0" || change.MovedTo.Digest != digestB {
		t.Fatalf("image move = %+v, want 1.0.0@A -> 2.0.0@B", change)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want cleared", p.state.state.Playback)
	}
}

func TestPlaybackHoldSameReleaseDeadlineMovesAnyway(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.install(t, "0.5.0")
	firstHeld := p.now.Add(-2 * time.Hour)
	p.state.state.Playback = []PlaybackHold{{
		App:       "plex",
		FirstHeld: firstHeld,
		Deadline:  firstHeld.Add(time.Hour),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Streams:   1,
		Reason:    "image-only",
	}}
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 2 || p.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the deadline to move plex anyway", p.app.calls)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"plex"}) {
		t.Fatalf("steps = %+v, want plex moving", res.Steps)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want cleared after the deadline", p.state.state.Playback)
	}
	if !strings.Contains(p.out.String(), "the playback hold ended at") {
		t.Fatalf("deadline row missing:\n%s", p.out)
	}
}

func TestPlaybackHoldBeyondImageHoldsWholeReleaseUntilClear(t *testing.T) {
	p := newPlaybackHarness(t, []string{"jellyfin", "sonarr"}, "")
	p.u.PlaybackHold = 24 * time.Hour
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:      map[string]string{"jellyfin": "2.0.0", "sonarr": "2.0.0"},
		digests:   map[string]string{"jellyfin": digestB, "sonarr": digestB},
		appMarker: map[string]string{"jellyfin": "debug"},
	})
	p.doer.respond = playbackJSON(`[{"NowPlayingItem":{"Name":"Film"},"UserName":"bob"},{"NowPlayingItem":{"Name":"Show"},"UserName":"carol"}]`)

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 0 || len(p.scales()) != 0 || len(p.snaps.takes) != 0 {
		t.Fatalf("a whole-release hold wrote: applies=%d scales=%v takes=%d", len(p.app.calls), p.scales(), len(p.snaps.takes))
	}
	if len(p.state.state.Playback) != 1 {
		t.Fatalf("Playback = %+v, want one whole-chart hold", p.state.state.Playback)
	}
	hold := p.state.state.Playback[0]
	if hold.App != "jellyfin" || !hold.Whole || hold.Reason != "pod changes beyond its image" ||
		hold.Streams != 2 || hold.Target != "0.5.0" || !hold.FirstHeld.Equal(p.now) {
		t.Fatalf("hold = %+v, want whole jellyfin hold", hold)
	}
	if !strings.Contains(p.out.String(), "jellyfin") || !strings.Contains(p.out.String(), "2 streams (bob, carol)") ||
		!strings.Contains(p.out.String(), "pod changes beyond its image; update held until") {
		t.Fatalf("whole hold row missing:\n%s", p.out)
	}
	if !p.state.state.LastCheck.Equal(p.now) {
		t.Fatalf("LastCheck = %v, want %v", p.state.state.LastCheck, p.now)
	}

	// Still playing on the next timer check: keep holding, same first-held.
	p.now = p.now.Add(time.Hour)
	res, err = p.timer(t)
	if err != nil {
		t.Fatalf("retry: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 0 || len(p.state.state.Playback) != 1 || !p.state.state.Playback[0].FirstHeld.Equal(hold.FirstHeld) {
		t.Fatalf("retry applied %d and holds %+v, want still held", len(p.app.calls), p.state.state.Playback)
	}
	if !res.Current && len(res.Steps) == 0 {
		t.Fatalf("unexpected result %+v", res)
	}

	// Nobody playing: the whole release applies now and the hold clears.
	p.doer.respond = playbackJSON(`[]`)
	res, err = p.timer(t)
	if err != nil {
		t.Fatalf("clearing update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 2 || p.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the whole release applied", p.app.calls)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"jellyfin", "sonarr"}) {
		t.Fatalf("steps = %+v, want both apps moving", res.Steps)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want cleared", p.state.state.Playback)
	}
}

func TestPlaybackHoldBeyondImageDeadlineAppliesWholeRelease(t *testing.T) {
	p := newPlaybackHarness(t, []string{"jellyfin", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:      map[string]string{"jellyfin": "2.0.0", "sonarr": "2.0.0"},
		digests:   map[string]string{"jellyfin": digestB, "sonarr": digestB},
		appMarker: map[string]string{"jellyfin": "debug"},
	})
	firstHeld := p.now.Add(-2 * time.Hour)
	p.state.state.Playback = []PlaybackHold{{
		App:       "jellyfin",
		Whole:     true,
		FirstHeld: firstHeld,
		Deadline:  firstHeld.Add(time.Hour),
		Target:    "0.5.0",
		Streams:   1,
		Reason:    "pod changes beyond its image",
	}}
	p.doer.respond = playbackJSON(`[{"NowPlayingItem":{"Name":"Film"}}]`)

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 2 || p.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the deadline to apply the release anyway", p.app.calls)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want cleared after the deadline", p.state.state.Playback)
	}
	if !strings.Contains(p.out.String(), "the playback hold ended at") {
		t.Fatalf("deadline row missing:\n%s", p.out)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"jellyfin", "sonarr"}) {
		t.Fatalf("steps = %+v, want both apps moving", res.Steps)
	}
}

func TestPlaybackHoldWholeBeatsImageOnlyNoPartialMove(t *testing.T) {
	p := newPlaybackHarness(t, []string{"jellyfin", "plex"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:      map[string]string{"jellyfin": "2.0.0", "plex": "2.0.0"},
		digests:   map[string]string{"jellyfin": digestB, "plex": digestB},
		appMarker: map[string]string{"jellyfin": "debug"},
	})
	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		switch r.URL.Hostname() {
		case "jellyfin":
			return playbackResponse(200, `[{"NowPlayingItem":{"Name":"Film"}}]`)
		case "plex":
			return playbackResponse(200, `{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)
		}
		return nil, fmt.Errorf("unexpected probe %s", r.URL.Hostname())
	}

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 0 || len(p.scales()) != 0 || len(p.snaps.takes) != 0 {
		t.Fatalf("a whole-chart hold applied a partial move: applies=%d scales=%v", len(p.app.calls), p.scales())
	}
	if !res.Current && len(res.Steps) == 0 {
		t.Fatalf("unexpected result %+v", res)
	}
	var whole, image bool
	for _, h := range p.state.state.Playback {
		if h.Whole && h.App == "jellyfin" {
			whole = true
		}
		if !h.Whole && h.App == "plex" {
			image = true
		}
	}
	if !whole || !image {
		t.Fatalf("Playback = %+v, want the whole and image holds recorded", p.state.state.Playback)
	}
}

func TestPlaybackHoldPinnedAppIsWholeHoldNeverOverlaid(t *testing.T) {
	p := newPlaybackHarness(t, []string{"sonarr", "plex"}, "    image:\n      digest: "+digestC+"\n")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:      map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests:   map[string]string{"plex": digestB, "sonarr": digestB},
		appMarker: map[string]string{"plex": "debug"},
	})
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 0 {
		t.Fatalf("a pinned playing app was moved: applies=%+v", p.app.calls)
	}
	if len(p.state.state.Playback) != 1 || !p.state.state.Playback[0].Whole || p.state.state.Playback[0].App != "plex" {
		t.Fatalf("Playback = %+v, want a whole hold for pinned plex", p.state.state.Playback)
	}
	if len(res.Steps) != 1 || res.Steps[0].PlaybackOverlay != nil {
		t.Fatalf("steps = %+v, want no playback overlay on a pinned app", res.Steps)
	}
}

func TestPlaybackHoldProbeFailuresFailOpenWithWarning(t *testing.T) {
	if playbackProbeWait != 5*time.Second {
		t.Fatalf("playbackProbeWait = %v, want 5s", playbackProbeWait)
	}
	cases := []struct {
		name    string
		setup   func(*playbackHarness)
		wantOut string
	}{
		{
			name: "missing Secret key",
			setup: func(p *playbackHarness) {
				delete(p.secrets, "plex-token")
				p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)
			},
			wantOut: "plex-token",
		},
		{
			name: "HTTP 500",
			setup: func(p *playbackHarness) {
				p.doer.respond = func(*http.Request) (*http.Response, error) {
					return playbackResponse(500, `{"error":"boom"}`)
				}
			},
			wantOut: "500",
		},
		{
			name: "wrong JSON type",
			setup: func(p *playbackHarness) {
				p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":{"not":"an array"}}}`)
			},
			wantOut: "not an array",
		},
		{
			name: "timeout",
			setup: func(p *playbackHarness) {
				old := playbackProbeWait
				playbackProbeWait = 20 * time.Millisecond
				t.Cleanup(func() { playbackProbeWait = old })
				p.doer.respond = func(r *http.Request) (*http.Response, error) {
					<-r.Context().Done()
					return nil, r.Context().Err()
				}
			},
			wantOut: "deadline exceeded",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
			p.publish(t, "0.4.0", playbackChartOpts{})
			p.install(t, "0.4.0")
			p.publish(t, "0.5.0", playbackChartOpts{
				tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
				digests: map[string]string{"plex": digestB, "sonarr": digestB},
			})
			tc.setup(p)

			res, err := p.timer(t)
			if err != nil {
				t.Fatalf("update failed open: %v\n%s", err, p.out)
			}
			if len(p.app.calls) != 2 || p.app.calls[0].ChartVersion != "0.5.0" {
				t.Fatalf("applies = %+v, want the normal update to proceed", p.app.calls)
			}
			if p.state.state.Playback != nil {
				t.Fatalf("Playback = %+v, want none on a probe failure", p.state.state.Playback)
			}
			if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"plex", "sonarr"}) {
				t.Fatalf("steps = %+v, want plex to move normally", res.Steps)
			}
			out := p.out.String()
			if !strings.Contains(out, "cannot probe playback") || !strings.Contains(out, tc.wantOut) {
				t.Fatalf("warning missing %q:\n%s", tc.wantOut, out)
			}
			if strings.Contains(out, "plex-secret-token") || strings.Contains(out, "crowdsec") {
				t.Fatalf("warning leaked a credential:\n%s", out)
			}
		})
	}
}

func TestPlaybackHoldPausedCountsAsPlaying(t *testing.T) {
	p := newPlaybackHarness(t, []string{"jellyfin", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"jellyfin": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"jellyfin": digestB, "sonarr": digestB},
	})
	p.doer.respond = playbackJSON(`[{"NowPlayingItem":{"Name":"Film"},"PlayState":{"IsPaused":true},"UserName":"alice"}]`)

	_, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.state.state.Playback) != 1 || p.state.state.Playback[0].App != "jellyfin" ||
		p.state.state.Playback[0].Whole || p.state.state.Playback[0].Streams != 1 {
		t.Fatalf("Playback = %+v, want paused jellyfin held with 1 stream", p.state.state.Playback)
	}
	if len(p.app.calls) != 2 {
		t.Fatalf("applies = %d, want the chart to advance with jellyfin held", len(p.app.calls))
	}
}

func TestPlaybackHoldDisabledClearsStaleHoldsWithoutProbing(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.u.PlaybackHold = 0
	p.state.state.Playback = []PlaybackHold{{
		App:       "plex",
		FirstHeld: p.now.Add(-time.Hour),
		Deadline:  p.now.Add(time.Hour),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Reason:    "image-only",
	}}
	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		t.Fatalf("playback-hold off still probed %s", r.URL.Hostname())
		return nil, nil
	}

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.doer.requests) != 0 {
		t.Fatalf("probes = %v, want none when playback-hold is off", p.doer.requests)
	}
	if len(p.app.calls) != 2 || p.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the normal update", p.app.calls)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want stale holds cleared", p.state.state.Playback)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"plex", "sonarr"}) {
		t.Fatalf("steps = %+v, want both apps moving", res.Steps)
	}
	if p.app.calls[0].Holds != nil {
		t.Fatal("a disabled hold still overlaid values")
	}
}

func TestPlaybackHoldCheckWritesOnlyLastCheckAndReports(t *testing.T) {
	cases := []struct {
		name    string
		enabled []string
		target  playbackChartOpts
		body    string
		want    []string
	}{
		{
			name:    "image-only would hold",
			enabled: []string{"plex", "sonarr"},
			target: playbackChartOpts{
				tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
				digests: map[string]string{"plex": digestB, "sonarr": digestB},
			},
			body: `{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"},"User":{"title":"alice"}}]}}`,
			want: []string{"would hold", "plex", "1 stream (alice)", "update held at 1.0.0 until"},
		},
		{
			name:    "beyond-image reason",
			enabled: []string{"jellyfin", "sonarr"},
			target: playbackChartOpts{
				tags:      map[string]string{"jellyfin": "2.0.0", "sonarr": "2.0.0"},
				digests:   map[string]string{"jellyfin": digestB, "sonarr": digestB},
				appMarker: map[string]string{"jellyfin": "debug"},
			},
			body: `[{"NowPlayingItem":{"Name":"Film"}}]`,
			want: []string{"would hold", "jellyfin", "pod changes beyond its image; update held until"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPlaybackHarness(t, tc.enabled, "")
			p.publish(t, "0.4.0", playbackChartOpts{})
			p.install(t, "0.4.0")
			p.publish(t, "0.5.0", tc.target)
			p.doer.respond = playbackJSON(tc.body)

			res, err := p.check(t)
			if err != nil {
				t.Fatalf("update --check: %v\n%s", err, p.out)
			}
			if len(p.app.calls) != 0 || len(p.scales()) != 0 || len(p.snaps.takes) != 0 || p.confirm.asks != 0 {
				t.Fatalf("--check wrote/applied/asked: applies=%d asks=%d", len(p.app.calls), p.confirm.asks)
			}
			if p.state.saves != 1 || !p.state.state.LastCheck.Equal(p.now) {
				t.Fatalf("state saves=%d LastCheck=%v, want only the check time written", p.state.saves, p.state.state.LastCheck)
			}
			if p.state.state.Playback != nil {
				t.Fatalf("--check wrote Playback = %+v", p.state.state.Playback)
			}
			out := p.out.String()
			for _, want := range tc.want {
				if !strings.Contains(out, want) {
					t.Fatalf("--check output missing %q:\n%s", want, out)
				}
			}
			if !strings.Contains(out, "--check: nothing was written but the check time") {
				t.Fatalf("--check note missing:\n%s", out)
			}
			if len(res.Steps) != 1 {
				t.Fatalf("steps = %+v, want the planned step reported", res.Steps)
			}
		})
	}
}

func TestPlaybackHoldManualWaitRecordsFirstHeldAndExitsZero(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.confirm.answer = false
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"},"User":{"title":"alice"}}]}}`)

	res, err := p.manual(t)
	if err != nil {
		t.Fatalf("Wait returned an error: %v\n%s", err, p.out)
	}
	if p.confirm.asks != 1 {
		t.Fatalf("asks = %d, want one Wait/Update now question", p.confirm.asks)
	}
	q := p.confirm.questions[0]
	for _, want := range []string{"plex", "1 stream", "alice", "will wait"} {
		if !strings.Contains(q, want) {
			t.Fatalf("question %q missing %q", q, want)
		}
	}
	if len(p.app.calls) != 0 || len(p.scales()) != 0 || len(p.snaps.takes) != 0 {
		t.Fatalf("Wait applied something: applies=%d scales=%v", len(p.app.calls), p.scales())
	}
	if len(p.state.state.Playback) != 1 || p.state.state.Playback[0].FirstHeld.IsZero() {
		t.Fatalf("Playback = %+v, want first-held recorded", p.state.state.Playback)
	}
	if !strings.Contains(p.out.String(), "waiting.") || !strings.Contains(p.out.String(), "timer will try again") {
		t.Fatalf("Wait sentence missing:\n%s", p.out)
	}
	if !res.Current && len(res.Steps) == 0 {
		t.Fatalf("unexpected result %+v", res)
	}
}

func TestPlaybackHoldManualWaitPreservesExistingFirstHeldAndBeyondReason(t *testing.T) {
	p := newPlaybackHarness(t, []string{"jellyfin", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:      map[string]string{"jellyfin": "2.0.0", "sonarr": "2.0.0"},
		digests:   map[string]string{"jellyfin": digestB, "sonarr": digestB},
		appMarker: map[string]string{"jellyfin": "debug"},
	})
	firstHeld := p.now.Add(-30 * time.Minute)
	p.state.state.Playback = []PlaybackHold{{
		App:       "jellyfin",
		Whole:     true,
		FirstHeld: firstHeld,
		Deadline:  firstHeld.Add(time.Hour),
		Target:    "0.5.0",
		Reason:    "pod changes beyond its image",
	}}
	p.confirm.answer = false
	p.doer.respond = playbackJSON(`[{"NowPlayingItem":{"Name":"Film"},"UserName":"alice"}]`)

	_, err := p.manual(t)
	if err != nil {
		t.Fatalf("Wait: %v\n%s", err, p.out)
	}
	if p.confirm.asks != 1 {
		t.Fatalf("asks = %d, want one question", p.confirm.asks)
	}
	if !strings.Contains(p.confirm.questions[0], "pod changes beyond its image") {
		t.Fatalf("question = %q, want the beyond-image reason", p.confirm.questions[0])
	}
	if len(p.state.state.Playback) != 1 || !p.state.state.Playback[0].FirstHeld.Equal(firstHeld) ||
		!p.state.state.Playback[0].Deadline.Equal(firstHeld.Add(time.Hour)) {
		t.Fatalf("Playback = %+v, want first-held preserved", p.state.state.Playback)
	}
	if len(p.app.calls) != 0 {
		t.Fatalf("Wait applied %d times", len(p.app.calls))
	}
}

func TestPlaybackHoldManualUpdateNowAppliesAndClearsHold(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.state.state.Playback = []PlaybackHold{{
		App:       "plex",
		FirstHeld: p.now.Add(-10 * time.Minute),
		Deadline:  p.now.Add(50 * time.Minute),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Reason:    "image-only",
	}}
	p.confirm.answer = true
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)

	res, err := p.manual(t)
	if err != nil {
		t.Fatalf("Update now: %v\n%s", err, p.out)
	}
	if p.confirm.asks != 1 {
		t.Fatalf("asks = %d, want one question (no second confirm)", p.confirm.asks)
	}
	if !strings.Contains(p.confirm.questions[0], "plex") {
		t.Fatalf("question = %q, want the playing app", p.confirm.questions[0])
	}
	if len(p.app.calls) != 2 || p.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the whole update applied", p.app.calls)
	}
	if p.app.calls[0].Holds != nil {
		t.Fatal("Update now still overlaid the app")
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"plex", "sonarr"}) {
		t.Fatalf("steps = %+v, want both apps moving", res.Steps)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want cleared by Update now", p.state.state.Playback)
	}
}

func TestPlaybackHoldYesProceedsLikeUpdateNow(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.confirm.answer = true
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)

	_, err := p.manual(t)
	if err != nil {
		t.Fatalf("--yes update: %v\n%s", err, p.out)
	}
	if p.confirm.asks != 1 {
		t.Fatalf("asks = %d, want the single unattended confirm", p.confirm.asks)
	}
	if len(p.app.calls) != 2 || p.app.calls[0].Holds != nil {
		t.Fatalf("applies = %+v, want the update applied without an overlay", p.app.calls)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want nil", p.state.state.Playback)
	}
}

func TestPlaybackHoldDoesNotProbeUnchangedOrUndeclaredApps(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"sonarr": "2.0.0"},
		digests: map[string]string{"sonarr": digestB},
	})
	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		t.Fatalf("probed an app whose pod template did not differ: %s%s", r.URL.Hostname(), r.URL.Path)
		return nil, nil
	}

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.doer.requests) != 0 {
		t.Fatalf("probes = %v, want none", p.doer.requests)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want none", p.state.state.Playback)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"sonarr"}) {
		t.Fatalf("steps = %+v, want only sonarr moving", res.Steps)
	}
}

func TestPlaybackHoldMultipleAppsCoexist(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "jellyfin", "sonarr"}, "")
	p.u.PlaybackHold = 24 * time.Hour
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	target := p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "jellyfin": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "jellyfin": digestB, "sonarr": digestB},
	})
	plexFirst := p.now.Add(-2 * time.Hour)
	jellyFirst := p.now.Add(-30 * time.Minute)
	p.state.state.Playback = []PlaybackHold{
		{App: "plex", FirstHeld: plexFirst, Deadline: plexFirst.Add(24 * time.Hour), Target: "0.5.0",
			Image: snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA}, Streams: 1, Reason: "image-only"},
		{App: "jellyfin", FirstHeld: jellyFirst, Deadline: jellyFirst.Add(24 * time.Hour), Target: "0.5.0",
			Image: snapshot.ImageRef{Repository: "registry.example.com/seedbox/jellyfin", Tag: "1.0.0", Digest: digestA}, Streams: 1, Reason: "image-only"},
	}
	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		switch r.URL.Hostname() {
		case "plex":
			return playbackResponse(200, `{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)
		case "jellyfin":
			return playbackResponse(200, `[{"NowPlayingItem":{"Name":"Film"}}]`)
		}
		return nil, fmt.Errorf("unexpected probe %s", r.URL.Hostname())
	}

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 2 || len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"sonarr"}) {
		t.Fatalf("applies=%d steps=%+v, want only sonarr moving", len(p.app.calls), res.Steps)
	}
	overlay := p.holdsAt(t, 0, target)
	for _, app := range []string{"plex", "jellyfin"} {
		got, ok := overlay["apps"].(map[string]any)[app].(map[string]any)["image"].(map[string]any)
		if !ok || got["tag"] != "1.0.0" || got["digest"] != digestA {
			t.Fatalf("overlay for %s = %#v, want the old image", app, got)
		}
	}
	byApp := map[string]PlaybackHold{}
	for _, h := range p.state.state.Playback {
		byApp[h.App] = h
	}
	if len(byApp) != 2 ||
		!byApp["plex"].FirstHeld.Equal(plexFirst) ||
		!byApp["jellyfin"].FirstHeld.Equal(jellyFirst) {
		t.Fatalf("Playback = %+v, want both holds with their own first-held", p.state.state.Playback)
	}
	if !strings.Contains(p.out.String(), "plex") || !strings.Contains(p.out.String(), "jellyfin") {
		t.Fatalf("rows missing an app:\n%s", p.out)
	}
}

func TestPlaybackHoldRenderErrorFailsOpenWithWarning(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	bad := buildPlaybackRelease(t, "0.5.0", playbackChartOpts{
		tags:     map[string]string{"plex": "2.0.0"},
		digests:  map[string]string{"plex": digestB},
		template: `{{ fail "render broke" }}`,
	})
	p.charts["0.5.0"] = bad
	p.harness.charts.charts["0.5.0"] = bad
	p.harness.charts.releases = append(p.harness.charts.releases, release.Published{Version: "0.5.0", MinBox: "0.4.0", UpgradeFrom: "0.4.0"})
	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		t.Fatalf("probed despite a render error: %s", r.URL.Hostname())
		return nil, nil
	}

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("a render error blocked the update: %v\n%s", err, p.out)
	}
	out := p.out.String()
	if strings.Count(out, "can't compare") != 1 {
		t.Fatalf("output has %d compare warnings, want one:\n%s", strings.Count(out, "can't compare"), out)
	}
	if !strings.Contains(out, "plex: can't compare its pod template. Updating without a playback hold") ||
		!strings.Contains(out, "render broke") {
		t.Fatalf("output lacks the fail-open compare warning:\n%s", out)
	}
	if len(p.app.calls) == 0 || !res.Current && len(res.Steps) == 0 {
		t.Fatalf("a render error did not let the update proceed: applies=%d res=%+v", len(p.app.calls), res)
	}
	if len(p.state.state.Playback) != 0 {
		t.Fatalf("Playback = %+v, want no hold after a failed comparison", p.state.state.Playback)
	}
	if len(p.doer.requests) != 0 {
		t.Fatalf("probes = %v, want none on a render error", p.doer.requests)
	}
}

func TestPlaybackHoldStateReloadsFromDiskAndReplays(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.install(t, "0.5.0")
	firstHeld := p.now.Add(-15 * time.Minute)
	store := FileState{Path: t.TempDir() + "/update.json"}
	want := State{Playback: []PlaybackHold{{
		App:       "plex",
		FirstHeld: firstHeld,
		Deadline:  firstHeld.Add(time.Hour),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Streams:   1,
		Reason:    "image-only",
	}}}
	if err := store.Save(want); err != nil {
		t.Fatalf("Save: %v", err)
	}
	loaded, err := store.Load()
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if !reflect.DeepEqual(loaded.Playback, want.Playback) {
		t.Fatalf("Playback = %+v, want %+v", loaded.Playback, want.Playback)
	}
	p.state.state = loaded
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("replayed update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 0 {
		t.Fatalf("a replayed hold applied %d times", len(p.app.calls))
	}
	if !res.Current || len(p.state.state.Playback) != 1 ||
		!p.state.state.Playback[0].FirstHeld.Equal(firstHeld) {
		t.Fatalf("replayed state = %+v holds=%+v, want still held with first-held preserved",
			res, p.state.state.Playback)
	}
}

func TestPlaybackHoldImageOnlyDeadlineNewTargetMovesNormally(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	firstHeld := p.now.Add(-2 * time.Hour)
	p.state.state.Playback = []PlaybackHold{{
		App:       "plex",
		FirstHeld: firstHeld,
		Deadline:  firstHeld.Add(time.Hour),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Streams:   1,
		Reason:    "image-only",
	}}
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 2 || p.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the image hold deadline to move the normal update", p.app.calls)
	}
	if p.app.calls[0].Holds != nil {
		t.Fatal("the deadline move still carried a playback overlay")
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"plex", "sonarr"}) {
		t.Fatalf("steps = %+v, want both apps moving after the deadline", res.Steps)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want cleared after the deadline", p.state.state.Playback)
	}
	if !strings.Contains(p.out.String(), "the playback hold ended at") {
		t.Fatalf("deadline row missing:\n%s", p.out)
	}
}

func TestPlaybackHoldDisabledSameReleaseClearsWithoutProbing(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.install(t, "0.5.0")
	p.u.PlaybackHold = 0
	p.state.state.Playback = []PlaybackHold{{
		App:       "plex",
		FirstHeld: p.now.Add(-time.Hour),
		Deadline:  p.now.Add(time.Hour),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Reason:    "image-only",
	}}
	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		t.Fatalf("disabled playback hold probed %s", r.URL.Hostname())
		return nil, nil
	}

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.doer.requests) != 0 {
		t.Fatalf("probes = %v, want none", p.doer.requests)
	}
	if len(p.app.calls) != 2 || p.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the same-release image move", p.app.calls)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.5.0" || !reflect.DeepEqual(res.Steps[0].Moving, []string{"plex"}) {
		t.Fatalf("steps = %+v, want one same-version plex move", res.Steps)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want stale hold cleared", p.state.state.Playback)
	}
	if p.app.calls[0].Holds != nil {
		t.Fatal("a disabled hold still overlaid values")
	}
}

func TestPlaybackHoldCheckPreservesExistingHoldAndReportsWouldHold(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.install(t, "0.5.0")
	firstHeld := p.now.Add(-30 * time.Minute)
	oldHold := PlaybackHold{
		App:       "plex",
		FirstHeld: firstHeld,
		Deadline:  firstHeld.Add(time.Hour),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Streams:   1,
		Reason:    "image-only",
	}
	p.state.state = State{Playback: []PlaybackHold{oldHold}}
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)

	res, err := p.check(t)
	if err != nil {
		t.Fatalf("--check: %v\n%s", err, p.out)
	}
	if p.state.saves != 1 || !p.state.state.LastCheck.Equal(p.now) {
		t.Fatalf("saves=%d LastCheck=%v, want only the check time", p.state.saves, p.state.state.LastCheck)
	}
	if !reflect.DeepEqual(p.state.state.Playback, []PlaybackHold{oldHold}) {
		t.Fatalf("Playback = %+v, want the existing hold untouched by --check", p.state.state.Playback)
	}
	if len(p.app.calls) != 0 || p.confirm.asks != 0 {
		t.Fatalf("--check applied or asked: applies=%d asks=%d", len(p.app.calls), p.confirm.asks)
	}
	if !res.Current || !strings.Contains(p.out.String(), "would hold") {
		t.Fatalf("result=%+v output:\n%s", res, p.out)
	}
}

func TestPlaybackHoldWholeChartPinnedAppStoresNoOverlay(t *testing.T) {
	// The whole-chart hold wins over an image-only overlay, and its row names
	// the reason. Kept focused on the overlay shape.
	hold := PlaybackHold{
		App: "jellyfin", Whole: true, Reason: "pod changes beyond its image",
		FirstHeld: time.Unix(1, 0), Deadline: time.Unix(2, 0),
		Target: "0.5.0", Streams: 2,
	}
	raw, err := json.Marshal(hold)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{`"firstHeld"`, `"deadline"`, `"target"`, `"streams"`, `"reason"`} {
		if !strings.Contains(string(raw), field) {
			t.Fatalf("PlaybackHold JSON %s missing %s", raw, field)
		}
	}
}

var _ = chartv2.Chart{}

// A values-file edit after the installed release was applied is a real pod
// template change: the comparison's current side is the deployed release's own
// values, not today's file on both sides.
func TestPlaybackHoldValuesEditSinceApplyIsBeyondImage(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	oldValues, err := os.ReadFile(p.values)
	if err != nil {
		t.Fatal(err)
	}
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0"},
		digests: map[string]string{"plex": digestB},
	})
	if err := os.WriteFile(p.values, append(oldValues, []byte("    marker: \"debug\"\n")...), 0o600); err != nil {
		t.Fatal(err)
	}
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)

	if _, err := p.timer(t); err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != 0 {
		t.Fatalf("applies = %+v, want no apply while a beyond-image hold is active; Playback=%+v output:\n%s", p.app.calls, p.state.state.Playback, p.out)
	}
	if len(p.state.state.Playback) != 1 {
		t.Fatalf("Playback = %+v, want one whole-release hold", p.state.state.Playback)
	}
	hold := p.state.state.Playback[0]
	if !hold.Whole || hold.Reason != playbackReasonBeyondImage {
		t.Fatalf("download hold = %+v, want whole-release beyond-image for a values-file env change", hold)
	}
}

// Declining the normal manual confirmation applies nothing, so an existing
// image hold must stay recorded; the next timer run still moves the held app.
func TestPlaybackHoldDeclinedManualConfirmKeepsImageHold(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.install(t, "0.5.0")
	firstHeld := p.now.Add(-30 * time.Minute)
	p.state.state.Playback = []PlaybackHold{{
		App:       "plex",
		FirstHeld: firstHeld,
		Deadline:  firstHeld.Add(time.Hour),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Streams:   1,
		Reason:    playbackReasonImageOnly,
	}}
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[]}}`)
	p.confirm.answer = false

	_, err := p.manual(t)
	if !errors.Is(err, release.ErrCancelled) {
		t.Fatalf("declined manual update err = %v, want ErrCancelled\n%s", err, p.out)
	}
	if len(p.app.calls) != 0 {
		t.Fatalf("applies = %+v, want none on a declined update", p.app.calls)
	}
	if len(p.state.state.Playback) != 1 || p.state.state.Playback[0].App != "plex" ||
		p.state.state.Playback[0].Image.Tag != "1.0.0" {
		t.Fatalf("Playback after decline = %+v, want the plex image hold kept", p.state.state.Playback)
	}

	p.confirm.answer = true
	p.install(t, "0.5.0")
	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("timer after decline: %v\n%s", err, p.out)
	}
	if len(p.app.calls) == 0 || len(res.Steps) != 1 || res.Steps[0].From != "0.5.0" ||
		!reflect.DeepEqual(res.Steps[0].Moving, []string{"plex"}) {
		t.Fatalf("after decline: applies=%d steps=%+v, want the same-release plex image move", len(p.app.calls), res.Steps)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback after clearing = %+v, want nil", p.state.state.Playback)
	}
}

// A rollback hold's app actually runs the held image, not the installed
// chart's pin, so a playback hold must keep that running image.
func TestPlaybackHoldRollbackImageIsCurrentImage(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex"}, "")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0"},
		digests: map[string]string{"plex": digestB},
	})
	p.install(t, "0.5.0")
	target := p.publish(t, "0.6.0", playbackChartOpts{
		tags:    map[string]string{"plex": "3.0.0"},
		digests: map[string]string{"plex": digestC},
	})
	p.holds.holds = []snapshot.Hold{{
		App:      "plex",
		At:       snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Avoiding: snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "2.0.0", Digest: digestB},
		Snapshot: "0.4.0-0.5.0-20260102T030405Z",
		By:       snapshot.ByUpdate,
	}}
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(p.state.state.Playback) != 1 {
		t.Fatalf("Playback = %+v, want one image-only hold", p.state.state.Playback)
	}
	got := p.state.state.Playback[0]
	if got.Image.Tag != "1.0.0" || got.Image.Digest != digestA {
		t.Fatalf("recorded playback image = %s, want the rollback hold's 1.0.0@%s; steps=%+v output:\n%s",
			got.Image, digestA, res.Steps, p.out)
	}
	overlay := p.holdsAt(t, 0, target)
	img, _ := overlay["apps"].(map[string]any)["plex"].(map[string]any)["image"].(map[string]any)
	if img["tag"] != "1.0.0" || img["digest"] != digestA {
		t.Fatalf("apply overlay image = %v, want the running 1.0.0@%s", img, digestA)
	}
}

// A whole-release hold applies no step, so an image hold it would have cleared
// stays in update.json and keeps keeping its app at its running image.
func TestPlaybackHoldWholeHoldKeepsClearedImageHold(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "jellyfin"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "jellyfin": "2.0.0"},
		digests: map[string]string{"plex": digestB, "jellyfin": digestB},
	})
	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		switch r.URL.Hostname() {
		case "plex":
			return playbackResponse(200, `{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)
		case "jellyfin":
			return playbackResponse(200, `[]`)
		}
		return nil, fmt.Errorf("unexpected probe %s", r.URL.Hostname())
	}
	if _, err := p.timer(t); err != nil {
		t.Fatalf("0.4 -> 0.5: %v\n%s", err, p.out)
	}
	if len(p.state.state.Playback) != 1 || p.state.state.Playback[0].App != "plex" {
		t.Fatalf("after 0.4 -> 0.5, Playback = %+v, want plex held", p.state.state.Playback)
	}
	p.install(t, "0.5.0")
	applies := len(p.app.calls)

	p.publish(t, "0.6.0", playbackChartOpts{
		tags:      map[string]string{"plex": "2.0.0", "jellyfin": "2.0.0"},
		digests:   map[string]string{"plex": digestB, "jellyfin": digestB},
		appMarker: map[string]string{"jellyfin": "debug"},
	})
	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		switch r.URL.Hostname() {
		case "plex":
			return playbackResponse(200, `{"MediaContainer":{"Metadata":[]}}`)
		case "jellyfin":
			return playbackResponse(200, `[{"NowPlayingItem":{"Name":"Film"}}]`)
		}
		return nil, fmt.Errorf("unexpected probe %s", r.URL.Hostname())
	}
	if _, err := p.timer(t); err != nil {
		t.Fatalf("0.5 -> 0.6 blocked: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != applies {
		t.Fatalf("whole hold applied: calls = %d, want %d", len(p.app.calls), applies)
	}
	if !hasPlaybackHold(p.state.state.Playback, "plex", "1.0.0", digestA) {
		t.Fatalf("after blocked run Playback = %+v, want plex's image hold kept", p.state.state.Playback)
	}

	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		switch r.URL.Hostname() {
		case "plex":
			return playbackResponse(200, `{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)
		case "jellyfin":
			return playbackResponse(200, `[]`)
		}
		return nil, fmt.Errorf("unexpected probe %s", r.URL.Hostname())
	}
	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("0.5 -> 0.6 clear: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != applies+2 || len(res.Steps) != 1 {
		t.Fatalf("applies=%d steps=%+v, want the 0.6.0 move applied while plex is held", len(p.app.calls)-applies, res.Steps)
	}
	if !hasPlaybackHold(p.state.state.Playback, "plex", "1.0.0", digestA) {
		t.Fatalf("after clear Playback = %+v, want plex held at its running 1.0.0@%s", p.state.state.Playback, digestA)
	}
}

func hasPlaybackHold(holds []PlaybackHold, app, tag, digest string) bool {
	for _, h := range holds {
		if h.App == app && h.Image.Tag == tag && h.Image.Digest == digest {
			return true
		}
	}
	return false
}

// The probe asks the app that is running, on its current port, not the target
// chart's new default port.
func TestPlaybackHoldProbeUsesRunningAppPort(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:      map[string]string{"plex": "2.0.0"},
		digests:   map[string]string{"plex": digestB},
		appMarker: map[string]string{"plex": "debug"},
		ports:     map[string]int{"plex": 32401},
	})
	var ports []string
	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		ports = append(ports, r.URL.Port())
		if r.URL.Port() != "32400" {
			return nil, fmt.Errorf("dial tcp %s: connect: connection refused", r.URL.Host)
		}
		return playbackResponse(200, `{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)
	}
	if _, err := p.timer(t); err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(ports) != 1 || ports[0] != "32400" {
		t.Fatalf("probed ports = %v, want the running app's 32400", ports)
	}
	if len(p.app.calls) != 0 || len(p.state.state.Playback) != 1 || !p.state.state.Playback[0].Whole {
		t.Fatalf("applies=%d Playback=%+v, want a whole-release hold with no apply\n%s",
			len(p.app.calls), p.state.state.Playback, p.out)
	}
}

// An app's error response body can echo the credential it rejected; the
// fail-open warning keeps the reason and drops the body.
func TestPlaybackHoldProbeWarningDropsResponseBody(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0"},
		digests: map[string]string{"plex": digestB},
	})
	seen := &notices{}
	p.u.Notify = seen.add
	p.doer.respond = func(*http.Request) (*http.Response, error) {
		return playbackResponse(401, `{"error":"rejected token plex-secret-token"}`)
	}
	if _, err := p.timer(t); err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if strings.Contains(p.out.String(), "plex-secret-token") || strings.Contains(p.out.String(), "rejected token") {
		t.Fatalf("warning leaked the probe credential or response body:\n%s", p.out)
	}
	if !strings.Contains(p.out.String(), "401 Unauthorized") {
		t.Fatalf("warning lost the reason:\n%s", p.out)
	}
	if len(p.app.calls) == 0 || len(p.state.state.Playback) != 0 {
		t.Fatalf("applies=%d Playback=%+v, want fail-open update without a hold", len(p.app.calls), p.state.state.Playback)
	}
	if got := fmt.Sprintf("%+v", seen.got); strings.Contains(got, "plex-secret-token") || strings.Contains(got, "rejected token") {
		t.Fatalf("notices leaked the probe credential or response body: %s", got)
	}
}

// A namespaced user without services/proxy gets a clear fail-open warning and
// the update still runs; no API error body or credential reaches the output or
// notices.
func TestPlaybackHoldServiceProxyDeniedFailsOpenWithOneWarning(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0"},
		digests: map[string]string{"plex": digestB},
	})
	seen := &notices{}
	p.u.Notify = seen.add
	p.doer.respond = func(*http.Request) (*http.Response, error) {
		return nil, errors.New("Kubernetes API service proxy refused the request: 403 Forbidden")
	}
	if _, err := p.timer(t); err != nil {
		t.Fatalf("update with denied service proxy: %v\n%s", err, p.out)
	}
	out := p.out.String()
	if got := strings.Count(out, "cannot probe playback"); got != 1 {
		t.Fatalf("warnings = %d, want one fail-open warning:\n%s", got, out)
	}
	if !strings.Contains(out, "403 Forbidden") || !strings.Contains(out, "updating without a hold") {
		t.Fatalf("warning lacks the reason or fail-open wording:\n%s", out)
	}
	if len(p.app.calls) == 0 || len(p.state.state.Playback) != 0 {
		t.Fatalf("applies=%d Playback=%+v, want the update to proceed without a hold",
			len(p.app.calls), p.state.state.Playback)
	}
	// The update applied, so the last step's notice is the current release; the
	// refusal warning itself is never a notice.
	if got := fmt.Sprintf("%+v", seen.got); strings.Contains(got, "plex-secret-token") || strings.Contains(got, "services/proxy") {
		t.Fatalf("notices leaked a credential or API body: %s", got)
	}
	if strings.Contains(out, "plex-secret-token") || strings.Contains(out, "services/proxy") {
		t.Fatalf("output leaked a credential or API body:\n%s", out)
	}
}

// A stale hold for an app the user disabled clears without moving, stopping or
// snapshotting that app, and the clear row does not claim a probe said nobody
// was playing.
func TestPlaybackHoldStaleHoldDisabledAppClearsWithoutMove(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	if err := os.WriteFile(p.values, []byte("apps:\n  sonarr:\n    enabled: true\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	firstHeld := p.now.Add(-time.Hour)
	p.state.state.Playback = []PlaybackHold{{
		App:       "plex",
		FirstHeld: firstHeld,
		Deadline:  firstHeld.Add(24 * time.Hour),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Streams:   1,
		Reason:    playbackReasonImageOnly,
	}}
	p.doer.respond = func(r *http.Request) (*http.Response, error) {
		t.Fatalf("disabled app's stale hold probed %s", r.URL.Hostname())
		return nil, nil
	}

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, p.out)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"sonarr"}) {
		t.Fatalf("steps = %+v, want only sonarr moving", res.Steps)
	}
	for _, app := range p.scales() {
		if strings.HasPrefix(app, "plex") {
			t.Fatalf("scales = %v, want disabled plex untouched", p.scales())
		}
	}
	for _, take := range p.snaps.takes {
		for _, app := range take.apps {
			if app == "plex" {
				t.Fatalf("snapshots = %+v, want disabled plex untouched", p.snaps.takes)
			}
		}
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want the stale hold cleared", p.state.state.Playback)
	}
	if strings.Contains(p.out.String(), "nobody is playing") {
		t.Fatalf("clear row claimed a probe result nobody made:\n%s", p.out)
	}
}

// A stale hold for an app the target chart no longer ships is dropped and the
// remaining apps still update, rather than failing every timer check.
func TestPlaybackHoldStaleHoldRemovedAppClears(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	target := p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	target.Variants = []byte(strings.ReplaceAll(string(target.Variants), "plex:", "plex_removed:"))
	p.charts["0.5.0"] = target
	p.harness.charts.charts["0.5.0"] = target
	firstHeld := p.now.Add(-time.Hour)
	p.state.state.Playback = []PlaybackHold{{
		App:       "plex",
		FirstHeld: firstHeld,
		Deadline:  firstHeld.Add(24 * time.Hour),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Streams:   1,
		Reason:    playbackReasonImageOnly,
	}}
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[]}}`)

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("update failed on a stale hold for a removed app: %v\n%s", err, p.out)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"sonarr"}) {
		t.Fatalf("steps = %+v, want sonarr moving and plex dropped", res.Steps)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want the stale hold cleared", p.state.state.Playback)
	}
}

// When a held image already equals the target image, clearing the hold must
// not leave a planned move, snapshot or wrong "ran" image behind.
func TestPlaybackHoldHeldImageEqualsTargetSkipsMove(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.u.PlaybackHold = 24 * time.Hour
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)
	if _, err := p.timer(t); err != nil {
		t.Fatalf("holding update: %v\n%s", err, p.out)
	}
	if len(p.state.state.Playback) != 1 || p.state.state.Playback[0].Image.Tag != "1.0.0" {
		t.Fatalf("setup hold = %+v, want plex held at 1.0.0", p.state.state.Playback)
	}
	p.install(t, "0.5.0")
	p.publish(t, "0.6.0", playbackChartOpts{
		tags:    map[string]string{"plex": "1.0.0", "sonarr": "3.0.0"},
		digests: map[string]string{"plex": digestA, "sonarr": digestC},
	})
	p.now = p.now.Add(30 * time.Minute)
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[]}}`)
	beforeSnaps := len(p.snaps.takes)
	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("clearing update: %v\n%s", err, p.out)
	}
	if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"sonarr"}) {
		t.Fatalf("steps = %+v, want only sonarr moving", res.Steps)
	}
	if _, ok := res.Steps[0].Images["plex"]; ok {
		t.Fatalf("Images = %+v, want no plex move", res.Steps[0].Images)
	}
	for _, take := range p.snaps.takes[beforeSnaps:] {
		for _, app := range take.apps {
			if app == "plex" {
				t.Fatalf("snapshots = %+v, want plex not snapshotted", p.snaps.takes[beforeSnaps:])
			}
		}
	}
}

// A rollback-held app whose target keeps the avoided image has no pod-template
// difference while the hold stands, so no playback hold is recorded and a
// second timer check at the new release applies nothing.
func TestPlaybackHoldRollbackAppNotHeldWhenTargetMatches(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
	})
	p.publish(t, "0.6.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "3.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestC},
	})
	p.install(t, "0.5.0")
	p.holds.holds = []snapshot.Hold{{
		App:      "plex",
		At:       snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Avoiding: snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "2.0.0", Digest: digestB},
		Since:    p.now.Add(-time.Hour),
		By:       snapshot.ByUpdate,
	}}
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)

	if _, err := p.timer(t); err != nil {
		t.Fatalf("first update: %v\n%s", err, p.out)
	}
	if len(p.state.state.Playback) != 0 {
		t.Fatalf("Playback = %+v, want no playback hold while the rollback hold keeps plex at 1.0.0", p.state.state.Playback)
	}
	p.install(t, "0.6.0")
	p.now = p.now.Add(30 * time.Minute)
	before := len(p.app.calls)
	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("second update: %v\n%s", err, p.out)
	}
	if len(p.app.calls) != before || !res.Current {
		t.Fatalf("second timer applied %d times, current=%v; want no apply at the current release",
			len(p.app.calls)-before, res.Current)
	}
}

// A multi-step update compares each intermediate chart with its own effective
// values, so a key the final release adds does not fail the intermediate
// chart's schema.
func TestPlaybackHoldMultiStepUsesEachStepValues(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	okSchema := `{"type":"object"}`
	noNewKey := `{"type":"object","not":{"required":["newFeature"]}}`
	p.publish(t, "0.4.0", playbackChartOpts{schema: okSchema})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0", "sonarr": "2.0.0"},
		digests: map[string]string{"plex": digestB, "sonarr": digestB},
		schema:  noNewKey,
	})
	p.publish(t, "0.6.0", playbackChartOpts{
		tags:        map[string]string{"plex": "3.0.0", "sonarr": "3.0.0"},
		digests:     map[string]string{"plex": digestC, "sonarr": digestC},
		schema:      okSchema,
		extraTop:    "newFeature: true\n",
		upgradeFrom: "0.5.0",
	})
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[]}}`)

	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("multi-step update failed: %v\n%s", err, p.out)
	}
	if len(res.Steps) != 2 {
		t.Fatalf("steps = %+v, want 2", res.Steps)
	}
}

// A login error body that reflects the password is dropped from the warning
// reason, while the HTTP status stays as the reason.
func TestProbeErrorReasonDropsLoginResponseBody(t *testing.T) {
	he := &apps.HTTPError{
		Method: http.MethodPost,
		URL:    "http://jellyfin:8096/Users/AuthenticateByName",
		Status: http.StatusUnauthorized,
		Body:   `{"error":"login rejected password jellyfin-login-secret at /api/v1/namespaces/s5n-alice/services/http:jellyfin:8096/proxy"}`,
	}
	err := fmt.Errorf("sign in as s5n: %w", he)
	got := probeErrorReason(err)
	if !strings.Contains(got, "401 Unauthorized") {
		t.Fatalf("reason = %q, want the HTTP 401 status", got)
	}
	for _, leak := range []string{"jellyfin-login-secret", "/api/v1/namespaces", "login rejected"} {
		if strings.Contains(got, leak) {
			t.Fatalf("reason leaked %q: %q", leak, got)
		}
	}
}

const (
	nobodyPlaying  = `{"MediaContainer":{"Metadata":[]}}`
	someonePlaying = `{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`
)

func heldPlex(t *testing.T) *playbackHarness {
	t.Helper()
	p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{
		tags:    map[string]string{"plex": "2.0.0"},
		digests: map[string]string{"plex": digestB},
	})
	p.install(t, "0.5.0")
	firstHeld := p.now.Add(-30 * time.Minute)
	p.state.state.Playback = []PlaybackHold{{
		App:       "plex",
		FirstHeld: firstHeld,
		Deadline:  firstHeld.Add(time.Hour),
		Target:    "0.5.0",
		Image:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestA},
		Reason:    playbackReasonImageOnly,
	}}
	return p
}

func TestPlaybackHoldSurvivesAFailedStep(t *testing.T) {
	p := heldPlex(t)
	p.doer.respond = playbackJSON(nobodyPlaying)
	p.app.errFor["0.5.0"] = errors.New("the API server did not answer")
	if _, err := p.timer(t); err == nil {
		t.Fatal("the failing apply passed")
	}
	p.app.errFor = map[string]error{}
	before := len(p.app.calls)
	res, err := p.timer(t)
	if err != nil {
		t.Fatalf("next run: %v\n%s", err, p.out)
	}
	if len(p.app.calls) == before || len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Moving, []string{"plex"}) {
		t.Fatalf("current %v, steps %+v; want plex moved to the image it was held from\n%s", res.Current, res.Steps, p.out)
	}
	if p.state.state.Playback != nil {
		t.Fatalf("Playback = %+v, want cleared once plex moved", p.state.state.Playback)
	}
}

func TestPlaybackHoldDeadlineDoesNotRestartAfterAFailedStep(t *testing.T) {
	p := heldPlex(t)
	p.doer.respond = playbackJSON(someonePlaying)
	p.now = p.now.Add(45 * time.Minute)
	p.snaps.checkErr = errors.New("no space")
	if _, err := p.timer(t); err == nil {
		t.Fatal("the failing snapshot check passed")
	}
	p.snaps.checkErr = nil
	p.now = p.now.Add(time.Hour)
	if _, err := p.timer(t); err != nil {
		t.Fatalf("next run: %v\n%s", err, p.out)
	}
	if len(p.app.calls) == 0 || p.state.state.Playback != nil {
		t.Fatalf("applies %d, Playback %+v; want plex moved, its deadline passed an hour ago", len(p.app.calls), p.state.state.Playback)
	}
}

func TestPlaybackHoldIsGoneOnceTheAppMoved(t *testing.T) {
	wiring := errors.New("the wiring failed")
	for name, applies := range map[string][]error{
		"on the first apply":      {nil, wiring},
		"after Helm gave up once": {errors.New("CrashLoopBackOff"), nil, wiring},
	} {
		t.Run(name, func(t *testing.T) {
			p := heldPlex(t)
			p.doer.respond = playbackJSON(nobodyPlaying)
			p.app.errSeq = map[string][]error{"0.5.0": applies}
			p.cluster.restarts = map[string]int32{"plex": 1}
			if _, err := p.timer(t); err == nil {
				t.Fatal("the failing hooks passed")
			}
			if len(p.app.calls) != len(applies) {
				t.Fatalf("applies = %d, want %d", len(p.app.calls), len(applies))
			}
			if p.state.state.Playback != nil {
				t.Fatalf("Playback = %+v, want none: plex already runs the new image", p.state.state.Playback)
			}
		})
	}
}

func TestADeclinedUpdateKeepsWhatAnotherRunRecorded(t *testing.T) {
	p := heldPlex(t)
	p.doer.respond = playbackJSON(nobodyPlaying)
	p.u.Confirm = askedDuring{answer: false, do: func() { p.state.state.Failed = []string{"0.6.0"} }}
	if _, err := p.manual(t); !errors.Is(err, release.ErrCancelled) {
		t.Fatalf("err = %v, want ErrCancelled", err)
	}
	if !reflect.DeepEqual(p.state.state.Failed, []string{"0.6.0"}) {
		t.Fatalf("Failed = %v, want the failure the timer recorded kept", p.state.state.Failed)
	}
}

func TestPlaybackHoldStartsOverForANewSession(t *testing.T) {
	const jellyfinPlaying = `[{"NowPlayingItem":{"Name":"Film"}}]`
	p := newPlaybackHarness(t, []string{"plex", "jellyfin"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{appCPU: map[string]string{"plex": "2", "jellyfin": "2"}})
	for _, wake := range []struct {
		after          time.Duration
		plex, jellyfin string
	}{
		{0, nobodyPlaying, jellyfinPlaying},
		{10 * time.Minute, someonePlaying, `[]`},
		{55 * time.Minute, nobodyPlaying, jellyfinPlaying},
	} {
		p.now = p.now.Add(wake.after)
		p.doer.respond = func(r *http.Request) (*http.Response, error) {
			if r.URL.Hostname() == "plex" {
				return playbackResponse(200, wake.plex)
			}
			return playbackResponse(200, wake.jellyfin)
		}
		if _, err := p.timer(t); err != nil {
			t.Fatalf("timer: %v\n%s", err, p.out)
		}
	}
	if len(p.app.calls) != 0 {
		t.Fatalf("applies = %d over a session that just started\n%s", len(p.app.calls), p.out)
	}
}

func TestPlaybackHoldKeepsOnlyTheImageOnceNobodyPlays(t *testing.T) {
	p := heldPlex(t)
	p.doer.respond = playbackJSON(nobodyPlaying)
	p.app.errFor["0.5.0"] = errors.New("the API server did not answer")
	if _, err := p.timer(t); err == nil {
		t.Fatal("the failing apply passed")
	}
	p.app.errFor = map[string]error{}
	p.now = p.now.Add(2 * time.Hour)
	p.doer.respond = playbackJSON(someonePlaying)
	before := len(p.app.calls)
	if _, err := p.timer(t); err != nil {
		t.Fatalf("timer: %v\n%s", err, p.out)
	}
	holds := p.state.state.Playback
	if len(p.app.calls) != before || len(holds) != 1 || holds[0].Image.Tag != "1.0.0" || !holds[0].FirstHeld.Equal(p.now) {
		t.Fatalf("applies %d, Playback %+v; want a new hold on 1.0.0 from now", len(p.app.calls)-before, holds)
	}
}
