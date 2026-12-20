package setup

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/seedbox"
)

// The fixture chart's first declared port, and the app that holds it: the tests
// assert one decision by name and the multi-port one by both.
const (
	torrentApp     = "qbittorrent"
	torrentPortKey = "apps.qbittorrent.torrent.port"
)

// The band is Kubernetes' own, min(max(16, size/32), 128) ports from the start of
// the range (pkg/registry/core/service/portallocator's calculateRangeOffset at the
// pinned version): its first 128, not the upper part the API server assigns from.
func TestStaticBandMatchesKubernetes(t *testing.T) {
	cases := []struct {
		name       string
		start, end int
		lo, hi     int
	}{
		{"the default range", 30000, 32767, 30000, 30085},
		{"a thousand ports", 30000, 31000, 30000, 30030},
		{"fifteen hundred ports", 30000, 31500, 30000, 30045},
		{"at the minimum", 30000, 30016, 30000, 30015},
		{"below the minimum", 30000, 30010, 30000, 29999},
		{"a range wider than the cap", 20000, 60000, 20000, 20127},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			lo, hi := staticBand(c.start, c.end)
			if lo != c.lo || hi != c.hi {
				t.Fatalf("staticBand(%d, %d) = %d-%d, want %d-%d", c.start, c.end, lo, hi, c.lo, c.hi)
			}
		})
	}
}

func inBand(port int) bool {
	lo, hi := staticBand(nodePortRangeStart, nodePortRangeEnd)
	return port >= lo && port <= hi
}

// An empty cluster: any of the band's ports, the draw decides which.
func TestPickPortEmptyCluster(t *testing.T) {
	lo, hi := staticBand(nodePortRangeStart, nodePortRangeEnd)
	for _, want := range []int{lo, lo + 1, hi} {
		got, err := pickPort(lo, hi, nil, func(n int) int {
			if n != hi-lo+1 {
				t.Fatalf("the draw was offered %d ports, want the band's %d", n, hi-lo+1)
			}
			return want - lo
		})
		if err != nil {
			t.Fatalf("pickPort: %v", err)
		}
		if got != want {
			t.Fatalf("pickPort = %d, want %d", got, want)
		}
		if !inBand(got) {
			t.Fatalf("%d is outside the band", got)
		}
	}
}

// One free port left is that port, whatever the draw says.
func TestPickPortAlmostFull(t *testing.T) {
	lo, hi := staticBand(nodePortRangeStart, nodePortRangeEnd)
	var held []NodePort
	for port := lo; port <= hi; port++ {
		if port == hi-3 {
			continue
		}
		held = append(held, NodePort{Port: port, Service: fmt.Sprintf("other/svc-%d", port)})
	}
	got, err := pickPort(lo, hi, held, func(int) int { return 0 })
	if err != nil {
		t.Fatalf("pickPort: %v", err)
	}
	if got != hi-3 {
		t.Fatalf("pickPort = %d, want the one free port %d", got, hi-3)
	}
}

// A full band is not a refusal: the draw moves past it, into the part of the range
// Kubernetes assigns its own nodePorts from.
func TestPickPortFullBandPicksAboveIt(t *testing.T) {
	lo, hi := staticBand(nodePortRangeStart, nodePortRangeEnd)
	var held []NodePort
	for port := lo; port <= hi; port++ {
		held = append(held, NodePort{Port: port, Service: fmt.Sprintf("other/svc-%d", port)})
	}
	got, err := pickPort(lo, hi, held, func(n int) int {
		if want := nodePortRangeEnd - hi; n != want {
			t.Fatalf("the draw was offered %d ports, want the rest of the range's %d", n, want)
		}
		return 0
	})
	if err != nil {
		t.Fatalf("pickPort: %v", err)
	}
	if got != hi+1 {
		t.Fatalf("pickPort = %d, want the first port above the band %d", got, hi+1)
	}
	if inBand(got) {
		t.Fatalf("%d is inside the band", got)
	}
}

// TCP and UDP on one number are one Service in the way, not two.
func TestPickPortCountsServicesNotPorts(t *testing.T) {
	var held []NodePort
	for port := nodePortRangeStart; port <= nodePortRangeEnd; port++ {
		held = append(held, NodePort{Port: port, Service: "other/peers"})
	}
	// A second protocol on one number is the same Service.
	held = append(held, NodePort{Port: nodePortRangeStart, Service: "other/peers"})
	_, err := pickPort(nodePortRangeStart, nodePortRangeStart, held, func(int) int { return 0 })
	if err == nil {
		t.Fatal("a full range was picked from")
	}
	if !strings.Contains(err.Error(), "1 Service in this cluster") {
		t.Fatalf("error = %q, want one Service", err)
	}
}

// A port outside the band is not in the way: the upper range is where the API
// server puts its own allocations.
func TestPickPortIgnoresPortsOutsideTheBand(t *testing.T) {
	lo, hi := staticBand(nodePortRangeStart, nodePortRangeEnd)
	got, err := pickPort(lo, hi, []NodePort{
		{Port: 31111, Service: "envoy-gateway-system/envoy"},
		{Port: 32767, Service: "default/kubernetes"},
	}, func(n int) int {
		if n != hi-lo+1 {
			t.Fatalf("the draw was offered %d ports, want %d", n, hi-lo+1)
		}
		return 0
	})
	if err != nil {
		t.Fatalf("pickPort: %v", err)
	}
	if got != lo {
		t.Fatalf("pickPort = %d, want the band's first port %d", got, lo)
	}
}

// catalogAt is the fixture chart's manifest, loaded as cmd/box loads the release's.
func catalogAt(t *testing.T, dir string) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.Load(dir)
	if err != nil {
		t.Fatalf("load %s: %v", dir, err)
	}
	return cat
}

// torrentHarness is a harness on the qBittorrent fixture chart, with the cluster
// holding the ports the test says.
func torrentHarness(t *testing.T, held []NodePort) *harness {
	t.Helper()
	h := newHarness(t)
	h.chartDir = "testdata/chart-torrent"
	h.decision.Catalog = catalogAt(t, h.chartDir)
	// The chart ships no peer port: init decides it from the catalog's ports.
	h.prompt.inputs = []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}
	h.prompt.multis = [][]string{{"alpha", torrentApp}}
	h.decision.NodePorts = func(context.Context) ([]NodePort, error) { return held, nil }
	// The first free port in the band, so the assertion is about the pick.
	h.decision.Rand = func(int) int { return 0 }
	return h
}

// The port is decided at init from the cluster's Services and recorded in the
// grant: the fix for a fixed port the API server had already given away.
func TestTorrentPortIsPickedAndRecorded(t *testing.T) {
	h := torrentHarness(t, []NodePort{
		{Port: 30000, Service: "envoy-gateway-system/envoy"},
		{Port: 31111, Service: "envoy-gateway-system/envoy"},
	})
	res, err := h.run(h.options())
	if err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if !contains(res.GrantChanged, torrentPortKey) {
		t.Fatalf("grant keys changed = %v, want %s", res.GrantChanged, torrentPortKey)
	}
	grant := h.read(h.grantPath)
	// 30000 is held, so the band's first free port is 30001.
	if !strings.Contains(grant, "torrent:\n      port: 30001") {
		t.Fatalf("the grant does not record the picked port:\n%s", grant)
	}
	if got := h.out.String(); !strings.Contains(got, "· qbittorrent torrent port  picked    30001\n") {
		t.Fatalf("init did not report the port it picked:\n%s", got)
	}
}

// A grant with a port keeps it and nothing reads the cluster -- the peers learned
// that number from the tracker -- which is also the path a user's run takes, where a
// cluster-wide LIST is not permitted.
func TestTorrentPortIsKeptAndTheClusterIsNotRead(t *testing.T) {
	h := newHarness(t)
	h.chartDir = "testdata/chart-torrent"
	h.decision.Catalog = catalogAt(t, h.chartDir)
	write(t, h.grantPath, torrentGrant)
	reads := 0
	h.decision.NodePorts = func(context.Context) ([]NodePort, error) {
		reads++
		return nil, fmt.Errorf("the cluster must not be read when the grant has a port")
	}

	res, err := h.run(h.options())
	if err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if reads != 0 {
		t.Fatalf("the cluster was read %d times, want 0", reads)
	}
	if contains(res.GrantChanged, torrentPortKey) {
		t.Fatalf("the grant's port was rewritten: %v", res.GrantChanged)
	}
	if !strings.Contains(h.read(h.grantPath), "port: 30042") {
		t.Fatalf("the grant lost its port:\n%s", h.read(h.grantPath))
	}
}

// A catalog without the node ports an older chart lacked gets no ports: box uses
// the catalog's own list and no longer assumes qBittorrent's torrent port.
func TestAnOlderCatalogWithoutNodePortsIsNotGivenTheLegacyTorrentPort(t *testing.T) {
	h := torrentHarness(t, []NodePort{{Port: 30000, Service: "other/svc"}})
	chart := chartAt(t, h.chartDir)
	const legacyManifest = `apps:
  alpha:
    description: the first app
    group: library
  beta:
    description: the second app
    group: media
    instances: true
  gamma:
    description: the app with its own host
    group: tools
    exposure: host
  qbittorrent:
    description: the app with the peer port
    group: torrent
  transmission:
    description: the app with a second node port
    group: indexers
`
	cat, err := catalog.Parse("catalog.yaml", []byte(legacyManifest), chart.Values, chart.Schema)
	if err != nil {
		t.Fatalf("parse a catalog without node ports: %v", err)
	}
	h.decision.Catalog = cat

	res, err := h.run(h.options())
	if err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if contains(res.GrantChanged, torrentPortKey) {
		t.Fatalf("grant keys changed = %v, want no port from a catalog that declares none", res.GrantChanged)
	}
	if strings.Contains(h.read(h.grantPath), "torrent:") {
		t.Fatalf("the grant was given a torrent block the catalog never declared:\n%s", h.read(h.grantPath))
	}
	if strings.Contains(h.out.String(), "torrent port") {
		t.Fatalf("init reported a port for a catalog that declares none:\n%s", h.out)
	}
}

// A full band still gets a port: box moves past the band, into the rest of the
// range, and records which number it picked.
func TestTorrentPortIsPickedAboveTheBandWhenItIsFull(t *testing.T) {
	lo, hi := staticBand(nodePortRangeStart, nodePortRangeEnd)
	var held []NodePort
	for port := lo; port <= hi; port++ {
		held = append(held, NodePort{Port: port, Service: fmt.Sprintf("other/svc-%d", port)})
	}
	h := torrentHarness(t, held)

	res, err := h.run(h.options())
	if err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	if !contains(res.GrantChanged, torrentPortKey) {
		t.Fatalf("grant keys changed = %v, want %s", res.GrantChanged, torrentPortKey)
	}
	if grant := h.read(h.grantPath); !strings.Contains(grant, fmt.Sprintf("torrent:\n      port: %d", hi+1)) {
		t.Fatalf("the grant does not record the port above the band:\n%s", grant)
	}
	if got := h.out.String(); !strings.Contains(got, fmt.Sprintf("· qbittorrent torrent port  picked    %d\n", hi+1)) {
		t.Fatalf("init did not report the port above the band:\n%s", got)
	}
}

// Only a NodePort range with no free port at all refuses, before anything is
// written.
func TestTorrentPortRefusesWhenTheWholeRangeIsFull(t *testing.T) {
	var held []NodePort
	for port := nodePortRangeStart; port <= nodePortRangeEnd; port++ {
		held = append(held, NodePort{Port: port, Service: fmt.Sprintf("other/svc-%d", port)})
	}
	h := torrentHarness(t, held)

	_, err := h.run(h.options())
	if err == nil {
		t.Fatal("init installed a box with no free port in the range")
	}
	for _, want := range []string{"30000-32767", "NodePort range"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("error = %q, want it to name %q", err, want)
		}
	}
	if h.exists(h.grantPath) {
		t.Fatalf("the grant was written anyway:\n%s", h.read(h.grantPath))
	}
	if len(h.applied) != 0 {
		t.Fatalf("apply ran %d times, want 0", len(h.applied))
	}
	if len(h.host.mkdirs) != 0 {
		t.Fatalf("directories were created anyway: %v", h.host.mkdirs)
	}
}

// Every app that declares a port gets one, in catalog order, and a port this run
// already decided is held like a Service's: two apps never share a number.
func TestEveryEnabledAppsPortIsDecided(t *testing.T) {
	h := torrentHarness(t, []NodePort{{Port: 30000, Service: "other/svc"}})
	apps := []string{"alpha", torrentApp, "transmission"}

	ports, err := h.decision.decidePorts(context.Background(), apps, apps, nil, h.options())
	if err != nil {
		t.Fatalf("decide the ports: %v\n%s", err, h.out)
	}
	if len(ports) != 2 {
		t.Fatalf("ports = %v, want qBittorrent's and the second app's", ports)
	}
	if got := ports[torrentPortKey]; got != 30001 {
		t.Fatalf("qBittorrent's port = %d, want 30001", got)
	}
	// 30001 is decided above: the next app's port must not reuse it.
	if got := ports["apps.transmission.torrent.port"]; got != 30002 {
		t.Fatalf("the second app's port = %d, want 30002", got)
	}
	got := h.out.String()
	if !strings.Contains(got, "· qbittorrent torrent port  picked    30001\n") {
		t.Fatalf("init did not report qBittorrent's port by name:\n%s", got)
	}
	// One block: the column carrying the port is the same on every row, so a list of
	// ports scans.
	if col := portColumn(t, got); col < 0 {
		t.Fatalf("the two port rows do not line up:\n%s", got)
	}
	if i, j := strings.Index(got, "qbittorrent torrent port"), strings.Index(got, "sync port"); i > j {
		t.Fatalf("the ports are not reported in catalog order:\n%s", got)
	}
}

// portColumn is the column the word "picked" starts at, when every port row has it
// there; -1 when the rows disagree.
func portColumn(t *testing.T, out string) int {
	t.Helper()
	col := -1
	for _, line := range strings.Split(out, "\n") {
		at := strings.Index(line, " picked ")
		if at < 0 {
			continue
		}
		if col == -1 {
			col = at
			continue
		}
		if at != col {
			t.Fatalf("%q puts the state at %d, want %d:\n%s", line, at, col, out)
		}
	}
	if col == -1 {
		t.Fatalf("no port row names a state:\n%s", out)
	}
	return col
}

// A port is decided for every app root allows, and only the apps this run chose are
// named: a person who picked one torrent client does not read lines about three.
func TestOnlyTheChosenAppsPortsAreNamed(t *testing.T) {
	h := torrentHarness(t, []NodePort{{Port: 30000, Service: "other/svc"}})

	ports, err := h.decision.decidePorts(context.Background(), []string{torrentApp, "transmission"}, []string{torrentApp}, nil, h.options())
	if err != nil {
		t.Fatalf("decide the ports: %v\n%s", err, h.out)
	}
	if len(ports) != 2 {
		t.Fatalf("ports = %v, want both apps' ports decided for the grant", ports)
	}
	out := h.out.String()
	if !strings.Contains(out, "qbittorrent torrent port") {
		t.Fatalf("the chosen app's port was not named:\n%s", out)
	}
	if strings.Contains(out, "sync port") {
		t.Fatalf("a port for an app this run did not choose was printed:\n%s", out)
	}
}

// The first plan shows the port as a grant addition and the second adds nothing: a
// re-run cannot move a port peers are announcing.
func TestPlanShowsTheTorrentPortOnce(t *testing.T) {
	h := torrentHarness(t, []NodePort{{Port: 30000, Service: "other/svc"}})
	if _, err := h.run(h.options()); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}

	chart := chartAt(t, h.chartDir)
	sb, err := seedbox.Load(h.grantPath, h.valuesPath)
	if err != nil {
		t.Fatalf("load the files init wrote: %v", err)
	}
	sb.Groups = h.decision.Catalog.AppGroups()
	effective, err := sb.Effective(chart)
	if err != nil {
		t.Fatalf("effective values: %v", err)
	}
	// A first install has no deployed release, so every value is an addition.
	var shown *seedbox.Change
	for _, change := range seedbox.Diff(map[string]any{}, effective) {
		if change.Path == torrentPortKey {
			c := change
			shown = &c
		}
	}
	if shown == nil {
		t.Fatal("the first install's plan does not show the torrent port")
	}
	if shown.Kind != seedbox.Added {
		t.Fatalf("the port is shown as %v, want an addition", shown.Kind)
	}
	if got, ok := asInt(shown.New); !ok || got != 30001 {
		t.Fatalf("the plan adds %v, want 30001", shown.New)
	}

	// The same answers again: the grant keeps the port, so the plan is empty.
	h.prompt = &fakePrompt{inputs: []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}}
	h.prompt.multis = [][]string{{"alpha", torrentApp}}
	h.decision.Prompt = h.prompt
	res, err := h.run(h.options())
	if err != nil {
		t.Fatalf("second init: %v\n%s", err, h.out)
	}
	if contains(res.GrantChanged, torrentPortKey) {
		t.Fatalf("the second run spliced the port: %v", res.GrantChanged)
	}
	again, err := seedbox.Load(h.grantPath, h.valuesPath)
	if err != nil {
		t.Fatalf("load the files after the second run: %v", err)
	}
	again.Groups = h.decision.Catalog.AppGroups()
	effective2, err := again.Effective(chart)
	if err != nil {
		t.Fatalf("effective values: %v", err)
	}
	if changes := seedbox.Diff(effective, effective2); len(changes) != 0 {
		t.Fatalf("the second run's plan is not empty: %v", changes)
	}
}

// A chart with no peer port is no reason to read the cluster or write anything.
func TestTorrentPortUnaskedWithoutTheKey(t *testing.T) {
	h := newHarness(t) // testdata/chart has no qbittorrent
	h.prompt.inputs = []string{"box.example.com", "/srv/s5n/data", "/srv/s5n/config"}
	h.prompt.multis = [][]string{{"alpha"}}
	h.decision.NodePorts = func(context.Context) ([]NodePort, error) {
		t.Fatal("the cluster was read for a chart with no peer port")
		return nil, nil
	}
	if _, err := h.run(h.options()); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
}

// Root allows every app, so every app that declares a port gets one even when
// nothing is on yet: a port assigned at allow needs nothing of the user's path, and
// the first apply that turns the app on keeps the number.
func TestTorrentPortDecidedWithNoAppOn(t *testing.T) {
	h := torrentHarness(t, nil)
	h.prompt.multis = [][]string{{"alpha"}}
	if _, err := h.run(h.options()); err != nil {
		t.Fatalf("init: %v\n%s", err, h.out)
	}
	grant := h.read(h.grantPath)
	for _, want := range []string{torrentPortKey, "apps.transmission.torrent.port"} {
		if !strings.Contains(grant, strings.Split(want, ".")[2]+":\n      port:") {
			t.Fatalf("the grant does not record %s:\n%s", want, grant)
		}
	}
}

// torrentGrant is a box that already has a peer port.
const torrentGrant = `# root's grant for this box
namespace: seedbox
login: alice

global:
  puid: 1000
  pgid: 1000

storage:
  data:
    path: /srv/s5n/data
  config:
    path: /srv/s5n/config

gateway:
  host: box.example.com

allow:
  - all

apps:
  qbittorrent:
    torrent:
      port: 30042
  transmission:
    torrent:
      port: 30043
`

// migratingOptions is what `box migrate apply` gives init on a host with no box:
// every app off, the plan's answers given, and the apps it will switch on named.
func migratingOptions(h *harness, switchesOn ...string) Options {
	opts := h.unattended()
	opts.Apps = []string{"none"}
	opts.Adopting = true
	opts.SwitchesOn = switchesOn
	return opts
}

// A migrate install answers `--apps none` and switches the plan's apps on later, so
// the peer port is decided for the box that is coming, not this run's list:
// otherwise a migrated box keeps 31111, the port a LoadBalancer Service already
// took.
func TestTorrentPortIsDecidedForTheAppsAPlanBrings(t *testing.T) {
	h := torrentHarness(t, []NodePort{
		{Port: 30000, Service: "envoy-gateway-system/envoy"},
		{Port: 31111, Service: "envoy-gateway-system/envoy"},
	})
	res, err := h.run(migratingOptions(h, "alpha", torrentApp))
	if err != nil {
		t.Fatalf("a migrating init: %v\n%s", err, h.out)
	}
	if !contains(res.GrantChanged, torrentPortKey) {
		t.Fatalf("grant keys changed = %v, want %s", res.GrantChanged, torrentPortKey)
	}
	// 30000 is held: the band's first free port is 30001, with every app off.
	grant := h.read(h.grantPath)
	if !strings.Contains(grant, "torrent:\n      port: 30001") {
		t.Fatalf("the grant does not record the port the plan's qBittorrent will use:\n%s", grant)
	}
	if !strings.Contains(h.read(h.valuesPath), "qbittorrent:\n    enabled: false") {
		t.Fatalf("the box did not go in with qBittorrent off:\n%s", h.read(h.valuesPath))
	}
	if got := h.out.String(); !strings.Contains(got, "· qbittorrent torrent port  picked    30001\n") {
		t.Fatalf("the migrating init did not say it picked a port:\n%s", got)
	}
}

// A plan without qBittorrent still gets its ports picked: root allows every app, so
// the number is ready for the day the user turns it on.
func TestTorrentPortDecidedWhenThePlanBringsNoQbittorrent(t *testing.T) {
	h := torrentHarness(t, nil)
	if _, err := h.run(migratingOptions(h, "alpha")); err != nil {
		t.Fatalf("a migrating init with no qBittorrent in the plan: %v\n%s", err, h.out)
	}
	if !strings.Contains(h.read(h.grantPath), "torrent:\n      port:") {
		t.Fatalf("the grant holds no peer port:\n%s", h.read(h.grantPath))
	}
}

// The source's peer port is preferred when this cluster can use it: peers and any
// forward point at it, so moving it drops every connection until the next announce.
// Kept only inside this cluster's NodePort range and unheld.
func TestTorrentPortKeepsTheSourcesPortWhenThisClusterCanUseIt(t *testing.T) {
	h := torrentHarness(t, []NodePort{{Port: 30000, Service: "other/svc"}})
	opts := migratingOptions(h, torrentApp)
	opts.SourcePorts = map[string]int{torrentPortKey: 30047}

	if _, err := h.run(opts); err != nil {
		t.Fatalf("a migrating init with the source's port: %v\n%s", err, h.out)
	}
	if grant := h.read(h.grantPath); !strings.Contains(grant, "torrent:\n      port: 30047") {
		t.Fatalf("the grant does not keep the source's port:\n%s", grant)
	}
	if got := h.out.String(); !strings.Contains(got, "· qbittorrent torrent port  kept      30047 from the source\n") {
		t.Fatalf("init did not say it kept the source's port:\n%s", got)
	}
}

// A source port this run keeps is not free for an earlier pick: decidePorts walks the
// catalog, so qBittorrent is decided before the app that announced the number, and a
// draw that lands on it would move that app's peers.
func TestALaterAppsSourcePortIsNotPickedAway(t *testing.T) {
	h := torrentHarness(t, nil)
	opts := migratingOptions(h, torrentApp, "transmission")
	opts.SourcePorts = map[string]int{"apps.transmission.torrent.port": 30042}
	// The draw would hand 30042 to qBittorrent: the 43rd free port from 30000.
	h.decision.Rand = func(n int) int {
		if n < 43 {
			t.Fatalf("the draw was offered %d ports, want the band's own", n)
		}
		return 42
	}

	if _, err := h.run(opts); err != nil {
		t.Fatalf("a migrating init: %v\n%s", err, h.out)
	}
	var kept, picked bool
	for _, row := range strings.Split(h.out.String(), "\n") {
		if !strings.Contains(row, "30042") {
			continue
		}
		if strings.Contains(row, "sync port") && strings.Contains(row, "kept") && strings.Contains(row, "from the source") {
			kept = true
		}
		if strings.Contains(row, "picked") {
			picked = true
		}
	}
	if !kept {
		t.Fatalf("the app whose source announced 30042 did not keep it:\n%s", h.out)
	}
	if picked {
		t.Fatalf("a pick took the port the source announced:\n%s", h.out)
	}
	if got := strings.Count(h.read(h.grantPath), "port: 30042"); got != 1 {
		t.Fatalf("the grant records 30042 %d times, want once, for the app whose source announced it:\n%s", got, h.read(h.grantPath))
	}
}

// The source's port is a hint, not an answer: one outside the range or already held
// is picked fresh from the band, and init says so.
func TestTorrentPortPicksWhenTheSourcesPortCannotBeUsed(t *testing.T) {
	for _, tc := range []struct {
		name  string
		port  int
		held  []NodePort
		want  int
		avoid int
	}{
		{
			name: "the source listened outside the NodePort range",
			port: 6881,
			want: 30000,
		},
		{
			name: "the source's port is already a Service's",
			port: 30047,
			held: []NodePort{{Port: 30047, Service: "other/svc"}},
			want: 30000,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := torrentHarness(t, tc.held)
			opts := migratingOptions(h, torrentApp)
			opts.SourcePorts = map[string]int{torrentPortKey: tc.port}

			if _, err := h.run(opts); err != nil {
				t.Fatalf("a migrating init: %v\n%s", err, h.out)
			}
			if grant := h.read(h.grantPath); !strings.Contains(grant, fmt.Sprintf("torrent:\n      port: %d", tc.want)) {
				t.Fatalf("the grant does not record the port box picked (%d):\n%s", tc.want, grant)
			}
			got := h.out.String()
			if !strings.Contains(got, fmt.Sprintf("· qbittorrent torrent port  picked    %d\n", tc.want)) {
				t.Fatalf("init did not say it picked %d:\n%s", tc.want, got)
			}
			if strings.Contains(got, "(the source's, kept)") {
				t.Fatalf("init said it kept a port it could not use:\n%s", got)
			}
		})
	}
}
