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

// TestEveryCatalogAppHasACell: the matrix is the catalog, one entry per app in its own
// order, so an app added to the chart gets a cell with no workflow edit and an app
// removed takes its cell with it.
func TestEveryCatalogAppHasACell(t *testing.T) {
	cat := load(t)
	cells := Cells(cat)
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
		"flood":       "qbittorrent flood",
		"maintainerr": "plex maintainerr",
		// Sonarr calls many apps and needs none: its cell is Sonarr alone.
		"sonarr":  "sonarr",
		"seerr":   "seerr",
		"autobrr": "autobrr",
	}
	cells := map[string]string{}
	for _, cell := range Cells(cat) {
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
	for _, cell := range Cells(cat) {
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

// TestMatrixIsJSONForWorkflow: the output is the object `fromJSON` hands to
// strategy.matrix, with every entry naming its app and the apps it runs.
func TestMatrixIsJSONForWorkflow(t *testing.T) {
	cat := load(t)
	raw, err := json.Marshal(Matrix{Include: Cells(cat)})
	if err != nil {
		t.Fatalf("marshal the matrix: %v", err)
	}
	var read struct {
		Include []struct {
			App     string `json:"app"`
			Apps    string `json:"apps"`
			Timeout int    `json:"timeout"`
		} `json:"include"`
	}
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("unmarshal the matrix: %v", err)
	}
	if len(read.Include) != len(cat.Apps()) {
		t.Fatalf("parsed %d entries, want %d", len(read.Include), len(cat.Apps()))
	}
	for _, entry := range read.Include {
		if entry.App == "" || entry.Apps == "" || entry.Timeout <= 0 {
			t.Errorf("entry %+v does not name its app, its apps and a timeout", entry)
		}
	}
}
