package main

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
)

func load(t *testing.T) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.Load("../../charts/s5n")
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	return cat
}

// mustCells is every cell, which is what a run with no selection prints.
func mustCells(t *testing.T, cat *catalog.Catalog) []Cell {
	t.Helper()
	cells, err := Cells(cat, nil)
	if err != nil {
		t.Fatal(err)
	}
	return cells
}

// TestEveryCatalogAppHasACell: the matrix is the catalog, one entry per app in its own
// order, so an app added to the chart gets a cell with no workflow edit and an app
// removed takes its cell with it.
func TestEveryCatalogAppHasACell(t *testing.T) {
	cat := load(t)
	cells := mustCells(t, cat)
	apps := cat.Apps()
	if len(cells) != len(apps) {
		t.Fatalf("%d cells for %d catalog apps", len(cells), len(apps))
	}
	for i, app := range apps {
		if cells[i].App != app.Name {
			t.Errorf("cell %d is %q, want catalog app %q", i, cells[i].App, app.Name)
		}
		if cells[i].Timeout <= 0 {
			t.Errorf("%s: timeout %d", app.Name, cells[i].Timeout)
		}
	}
}

// TestCellBringsItsRequirements: the only apps beside a cell's own are the catalog's
// `requires`, one per set and before the app that needs it; a `calls` edge brings
// nothing, because a neighbour is not a dependency.
func TestCellBringsItsRequirements(t *testing.T) {
	cat := load(t)
	want := map[string]string{
		// A requirement with a choice: the first entry of the set.
		"jfa-go":      "jellyfin jfa-go",
		"tautulli":    "plex tautulli",
		"flood":       "rtorrent flood",
		"maintainerr": "plex maintainerr",
		"seerr":       "plex seerr",
		"bazarr":      "sonarr bazarr",
		// Sonarr calls many apps and needs none: its cell is Sonarr alone.
		"sonarr":  "sonarr",
		"autobrr": "autobrr",
	}
	cells := map[string]string{}
	for _, cell := range mustCells(t, cat) {
		cells[cell.App] = cell.Apps
	}
	for app, apps := range want {
		if got := cells[app]; got != apps {
			t.Errorf("%s's cell runs %q, want %q", app, got, apps)
		}
	}
}

// TestACellRunsEachAppOnce: a second requirement set naming an app the cell already
// holds does not run it twice.
func TestACellRunsEachAppOnce(t *testing.T) {
	cat := load(t)
	for _, cell := range mustCells(t, cat) {
		apps := strings.Fields(cell.Apps)
		if len(apps) == 0 {
			t.Fatalf("%s: the cell names no app", cell.App)
		}
		if apps[len(apps)-1] != cell.App {
			t.Errorf("%s: the cell ends on %q, want its own app last", cell.App, apps[len(apps)-1])
		}
		seen := map[string]bool{}
		for _, app := range apps {
			if seen[app] {
				t.Errorf("%s: the cell runs %q twice (%s)", cell.App, app, cell.Apps)
			}
			seen[app] = true
		}
	}
}

// TestAClosureFollowsAChain: a requirement with a requirement of its own is followed,
// in the order the apps start.
func TestAClosureFollowsAChain(t *testing.T) {
	byName := map[string]catalog.App{
		"top":    {Name: "top", Requires: [][]string{{"middle"}}},
		"middle": {Name: "middle", Requires: [][]string{{"base", "other"}}},
		"base":   {Name: "base"},
		"other":  {Name: "other"},
		"lonely": {Name: "lonely", Calls: []string{"top"}},
	}
	if got := strings.Join(closure(byName, "top"), " "); got != "base middle top" {
		t.Errorf("closure(top) = %q, want %q", got, "base middle top")
	}
	// A `calls` edge is not a requirement, and an app the catalog dropped is still
	// its own cell.
	if got := strings.Join(closure(byName, "lonely"), " "); got != "lonely" {
		t.Errorf("closure(lonely) = %q, want %q", got, "lonely")
	}
	if got := strings.Join(closure(byName, "gone"), " "); got != "gone" {
		t.Errorf("closure(gone) = %q, want %q", got, "gone")
	}
	// A requirement naming itself or looping back terminates.
	loop := map[string]catalog.App{
		"a": {Name: "a", Requires: [][]string{{"b"}}},
		"b": {Name: "b", Requires: [][]string{{"a"}}},
	}
	if got := strings.Join(closure(loop, "a"), " "); got != "b a" {
		t.Errorf("closure(a) over a loop = %q, want %q", got, "b a")
	}
}

// TestCellCarriesHowTheChartServesIt: the catalog's exposure, login and client paths,
// defaults spelled out, so the scenario asserts a route without reading the chart.
func TestCellCarriesHowTheChartServesIt(t *testing.T) {
	cat := load(t)
	cells := map[string]Cell{}
	for _, cell := range mustCells(t, cat) {
		cells[cell.App] = cell
	}
	want := map[string]Cell{
		// A path route behind the box's login is the catalog's default.
		"sonarr":   {Exposure: "path", Login: "portal"},
		"plex":     {Exposure: "host", Login: "own"},
		"seerr":    {Exposure: "host", Login: "own"},
		"jellyfin": {Exposure: "host", Login: "own"},
		"pbh":      {Exposure: "host", Login: "portal"},
		// The prefixes a phone or reader app reaches with its own credential.
		"navidrome":   {Exposure: "path", Login: "portal", ClientPaths: "/rest"},
		"calibre-web": {Exposure: "path", Login: "portal", ClientPaths: "/opds"},
		"jfa-go":      {Exposure: "path", Login: "portal", ClientPaths: "/invite /user/invite /lang/form /css /fonts"},
		"qbittorrent": {Exposure: "path", Login: "portal"},
	}
	for app, spec := range want {
		got := cells[app]
		if got.Exposure != spec.Exposure {
			t.Errorf("%s: exposure %q, want %q", app, got.Exposure, spec.Exposure)
		}
		if got.Login != spec.Login {
			t.Errorf("%s: login %q, want %q", app, got.Login, spec.Login)
		}
		if got.ClientPaths != spec.ClientPaths {
			t.Errorf("%s: client paths %q, want %q", app, got.ClientPaths, spec.ClientPaths)
		}
	}
	// No entry leaves the scenario to guess a default.
	for _, cell := range mustCells(t, cat) {
		if cell.Exposure != "path" && cell.Exposure != "host" {
			t.Errorf("%s: exposure %q is neither path nor host", cell.App, cell.Exposure)
		}
		if cell.Login != "portal" && cell.Login != "own" {
			t.Errorf("%s: login %q is neither portal nor own", cell.App, cell.Login)
		}
	}
}

// TestMatrixIsJSONForWorkflow: the output is the object `fromJSON` hands to
// strategy.matrix, with every entry naming its app and the apps it runs.
func TestMatrixIsJSONForWorkflow(t *testing.T) {
	cat := load(t)
	raw, err := json.Marshal(Matrix{Include: mustCells(t, cat)})
	if err != nil {
		t.Fatalf("marshal the matrix: %v", err)
	}
	var read struct {
		Include []struct {
			App         string `json:"app"`
			Apps        string `json:"apps"`
			Exposure    string `json:"exposure"`
			Login       string `json:"login"`
			ClientPaths string `json:"clientPaths"`
			Timeout     int    `json:"timeout"`
		} `json:"include"`
	}
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("unmarshal the matrix: %v", err)
	}
	if len(read.Include) != len(cat.Apps()) {
		t.Fatalf("parsed %d entries, want %d", len(read.Include), len(cat.Apps()))
	}
	for _, entry := range read.Include {
		if entry.App == "" || entry.Apps == "" || entry.Timeout <= 0 ||
			entry.Exposure == "" || entry.Login == "" {
			t.Errorf("entry %+v does not name its app, its apps, how it is served and a timeout", entry)
		}
	}
}

// TestASelectionPrintsItsOwnCells: a scoped run's matrix is the selected apps' cells and
// nothing else, in the catalog's order, each still carrying what its scenario asserts.
func TestASelectionPrintsItsOwnCells(t *testing.T) {
	cat := load(t)
	cells, err := Cells(cat, Selection("radarr sonarr"))
	if err != nil {
		t.Fatal(err)
	}
	var apps []string
	for _, cell := range cells {
		apps = append(apps, cell.App)
	}
	if got := strings.Join(apps, " "); got != "sonarr radarr" {
		t.Fatalf("a selection of radarr and sonarr printed %q", got)
	}
	for _, cell := range cells {
		if cell.Apps == "" || cell.Timeout <= 0 || cell.Exposure == "" || cell.Login == "" {
			t.Errorf("cell %+v lost what the catalog gives it", cell)
		}
	}
}

// TestNoSelectionIsEveryApp: an empty -apps is a push to develop's full run, not no cells.
func TestNoSelectionIsEveryApp(t *testing.T) {
	cat := load(t)
	cells, err := Cells(cat, Selection(""))
	if err != nil {
		t.Fatal(err)
	}
	if len(cells) != len(cat.Apps()) {
		t.Fatalf("no selection printed %d cells, want all %d", len(cells), len(cat.Apps()))
	}
}

// TestAnUnknownAppIsAnError: hack/changes selects names from this same catalog, so a name
// it does not have is a bug, and an empty matrix would hide it.
func TestAnUnknownAppIsAnError(t *testing.T) {
	if _, err := Cells(load(t), Selection("sonarr nosuchapp")); err == nil {
		t.Fatal("a name the catalog does not have printed a matrix")
	}
}

// mustShards is every cell packed, which is what a full run's matrix holds.
func mustShards(t *testing.T, cat *catalog.Catalog, selection string) []Shard {
	t.Helper()
	shards, err := Shards(cat, Selection(selection))
	if err != nil {
		t.Fatal(err)
	}
	return shards
}

// shardCells decodes a shard's cells, as the scenario's job does.
func shardCells(t *testing.T, s Shard) []Cell {
	t.Helper()
	var cells []Cell
	if err := json.Unmarshal([]byte(s.Cells), &cells); err != nil {
		t.Fatalf("shard %q holds no cells: %v", s.Name, err)
	}
	return cells
}

// TestOneAppIsOneShard: a selection of one app is one job proving that app.
func TestOneAppIsOneShard(t *testing.T) {
	shards := mustShards(t, load(t), "radarr")
	if len(shards) != 1 {
		t.Fatalf("one app packed into %d shards", len(shards))
	}
	if shards[0].Apps != "radarr" {
		t.Errorf("the shard proves %q, want radarr", shards[0].Apps)
	}
	cells := shardCells(t, shards[0])
	if len(cells) != 1 || cells[0].App != "radarr" {
		t.Fatalf("the shard's cells are %+v, want radarr alone", cells)
	}
	if cells[0].Apps != "radarr" || cells[0].Exposure == "" || cells[0].Login == "" {
		t.Errorf("the packed cell lost what the catalog gives it: %+v", cells[0])
	}
	if shards[0].Timeout < cellTimeout {
		t.Errorf("the shard's timeout is %d minutes, under a cell's %d", shards[0].Timeout, cellTimeout)
	}
}

// TestTheFullCatalogIsAHandfulOfShards: every app lands in exactly one shard, no shard
// holds another's app twice, every shard is inside the budget, and the count is the one
// the budget was chosen for.
func TestTheFullCatalogIsAHandfulOfShards(t *testing.T) {
	cat := load(t)
	shards := mustShards(t, cat, "")
	if len(shards) != 7 {
		t.Errorf("the full catalog packed into %d shards, want 7", len(shards))
	}
	seen := map[string]int{}
	proved := 0
	for _, s := range shards {
		cells := shardCells(t, s)
		load := 0
		ran := map[string]bool{}
		for _, cell := range cells {
			seen[cell.App]++
			proved++
			load += Own(cell.App)
			for _, app := range strings.Fields(cell.Apps) {
				if ran[app] {
					t.Errorf("shard %q installs %s twice", s.Name, app)
				}
				ran[app] = true
			}
		}
		if load > shardBudgetSeconds {
			t.Errorf("shard %q holds %ds of work, over the budget of %ds", s.Name, load, shardBudgetSeconds)
		}
		if got := strings.Join(cellApps(cells), " "); got != s.Apps {
			t.Errorf("shard %q says it proves %q and holds %q", s.Name, s.Apps, got)
		}
		if s.Timeout < cellTimeout {
			t.Errorf("shard %q has a timeout of %d minutes, under a cell's %d", s.Name, s.Timeout, cellTimeout)
		}
	}
	if proved != len(cat.Apps()) {
		t.Errorf("the shards prove %d cells, want all %d apps", proved, len(cat.Apps()))
	}
	for app, n := range seen {
		if n != 1 {
			t.Errorf("%s is proved %d times", app, n)
		}
	}
}

// cellApps is the apps a shard's cells prove, in their order.
func cellApps(cells []Cell) []string {
	out := make([]string, 0, len(cells))
	for _, cell := range cells {
		out = append(out, cell.App)
	}
	return out
}

// TestOverlappingCellsStayApart: a cell whose release runs an app another cell brings
// cannot share its shard: bazarr brings sonarr, Tautulli/Seerr/Maintainerr bring Plex,
// flood brings rTorrent and jfa-go brings Jellyfin.
func TestOverlappingCellsStayApart(t *testing.T) {
	cat := load(t)
	for _, pair := range [][2]string{
		{"sonarr", "bazarr"},
		{"tautulli", "seerr"},
		{"tautulli", "maintainerr"},
		{"seerr", "maintainerr"},
		{"rtorrent", "flood"},
		{"jellyfin", "jfa-go"},
	} {
		shards := mustShards(t, cat, pair[0]+" "+pair[1])
		where := map[string]int{}
		for i, s := range shards {
			for _, cell := range shardCells(t, s) {
				where[cell.App] = i
			}
		}
		if where[pair[0]] == where[pair[1]] {
			t.Errorf("%s and %s share shard %d, and one brings the other", pair[0], pair[1], where[pair[0]])
		}
	}
}

// TestAShardNeverRepeatsAnApp: the rule holds for every shard of the full catalog, not
// only for the pairs chosen above.
func TestAShardNeverRepeatsAnApp(t *testing.T) {
	cat := load(t)
	byName := map[string]catalog.App{}
	for _, app := range cat.Apps() {
		byName[app.Name] = app
	}
	for _, s := range mustShards(t, cat, "") {
		ran := map[string]bool{}
		for _, cell := range shardCells(t, s) {
			for _, app := range closure(byName, cell.App) {
				if ran[app] {
					t.Errorf("shard %q runs %s in two of its cells", s.Name, app)
				}
				ran[app] = true
			}
		}
	}
}

// TestAnUnmeasuredAppGetsTheDefault: a catalog app this build has no measurement for is
// packed as the slowest cell measured, never refused.
func TestAnUnmeasuredAppGetsTheDefault(t *testing.T) {
	if got := Weight("nosuchapp"); got != defaultWeightSeconds {
		t.Errorf("an unmeasured app weighs %ds, want the default %ds", got, defaultWeightSeconds)
	}
	if got, want := Own("nosuchapp"), defaultWeightSeconds-sharedSetupSeconds; got != want {
		t.Errorf("an unmeasured app costs %ds on top of the setup, want %ds", got, want)
	}
	// A measured one is its own number, less the setup.
	if got, want := Own("netronome"), cellWeightsSeconds["netronome"]-sharedSetupSeconds; got != want {
		t.Errorf("netronome costs %ds on top of the setup, want %ds", got, want)
	}
}

// TestAShardsNameFitsAJobName: the matrix name is the shard's apps, cut where the list
// would not fit, with the count of the ones left out.
func TestAShardsNameFitsAJobName(t *testing.T) {
	long := []string{"transmission", "maintainerr", "nzbhydra2", "filebrowser", "qbittorrent"}
	name := shardName(long)
	if len(name) > nameWidth {
		t.Errorf("the name %q is %d characters, over %d", name, len(name), nameWidth)
	}
	if !strings.HasSuffix(name, " +2") {
		t.Errorf("the name %q does not say how many apps it left out", name)
	}
	short := []string{"sonarr", "radarr"}
	if got := shardName(short); got != "sonarr radarr" {
		t.Errorf("a short shard is named %q, want its apps", got)
	}
}

// TestAShardsTimeoutFollowsItsCells: twice the estimated wall time, and never under a
// one-app cell's, so a hung step fails its job instead of the run.
func TestAShardsTimeoutFollowsItsCells(t *testing.T) {
	if got := shardTimeout(36); got != cellTimeout {
		t.Errorf("a one-app shard's timeout is %d minutes, want a cell's %d", got, cellTimeout)
	}
	small, big := shardTimeout(300), shardTimeout(500)
	if big <= small {
		t.Errorf("500s of cells get %d minutes and 300s get %d: the timeout does not follow the cells", big, small)
	}
	if want := (2*(sharedSetupSeconds+500) + 59) / 60; big != want {
		t.Errorf("500s of cells get %d minutes, want %d", big, want)
	}
}

// TestShardMatrixIsJSONForWorkflow: the output is the object `fromJSON` hands to
// strategy.matrix, and every entry names its apps, carries its cells and a timeout.
func TestShardMatrixIsJSONForWorkflow(t *testing.T) {
	raw, err := json.Marshal(ShardMatrix{Include: mustShards(t, load(t), "")})
	if err != nil {
		t.Fatalf("marshal the shard matrix: %v", err)
	}
	var read struct {
		Include []struct {
			Name    string `json:"name"`
			Apps    string `json:"apps"`
			Cells   string `json:"cells"`
			Timeout int    `json:"timeout"`
		} `json:"include"`
	}
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("unmarshal the shard matrix: %v", err)
	}
	if len(read.Include) == 0 {
		t.Fatal("the shard matrix is empty")
	}
	for _, entry := range read.Include {
		if entry.Name == "" || entry.Apps == "" || entry.Cells == "" || entry.Timeout <= 0 {
			t.Errorf("entry %+v does not name its shard, its apps, its cells and a timeout", entry)
		}
	}
}
