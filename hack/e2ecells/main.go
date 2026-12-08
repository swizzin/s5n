// Command e2ecells prints the e2e's app cells as a GitHub Actions matrix: one cell per
// catalog app, with the apps that app needs beside it and how the chart serves it, as
// JSON.
//
// It exists so a new catalog app gets a cell with no edit to the workflow, and so the
// apps a cell brings are the catalog's `requires` and nothing a script remembered. The
// catalog is read through internal/catalog, so this prints what a validated manifest
// says; a cell's route, login and client paths are the app's own entries with the
// catalog's defaults applied here, once.
//
// Usage:
//
//	go run ./hack/e2ecells [-apps "sonarr radarr"] [chart dir]
//
// The chart dir defaults to charts/s5n, and -apps is the selection hack/changes made: the
// apps whose change this run proves. An empty -apps is every app, which is what a push to
// develop and the release run. The output is `{"include": [...]}`, the shape
// `strategy.matrix` takes from `fromJSON`.
package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"strings"

	"github.com/swizzin/s5n/internal/catalog"
)

// defaultDir is the chart, relative to the repository root, which is where the e2e
// scripts run this from.
const defaultDir = "charts/s5n"

// cellTimeout is the job's timeout in whole minutes: a cell is one kind cluster, a
// seeded source, the migration and the box it installs. The slowest measured job is
// six minutes (nzbget), so this is twice that; a job prints its own `wall time (cell)`.
const cellTimeout = 12

// Cell is one matrix entry: the app the cell proves, and everything the scenario needs
// to assert it without reading the catalog again.
type Cell struct {
	// App is the catalog app under test.
	App string `json:"app"`
	// Apps are the apps the cell's release runs: App's requirements before it, then
	// App, space-separated.
	Apps string `json:"apps"`
	// Exposure is how the chart serves App: `path` or `host`.
	Exposure string `json:"exposure"`
	// Login is who signs a person in to App: `portal` or `own`.
	Login string `json:"login"`
	// ClientPaths are the prefixes App answers without a session, space-separated.
	ClientPaths string `json:"clientPaths,omitempty"`
	// Timeout is the job's timeout in minutes.
	Timeout int `json:"timeout"`
}

// Matrix is what `strategy.matrix: ${{ fromJSON(...) }}` reads.
type Matrix struct {
	Include []Cell `json:"include"`
}

func main() {
	fs := flag.NewFlagSet("e2ecells", flag.ExitOnError)
	apps := fs.String("apps", "", "the apps to print a cell for, space-separated; empty is every app")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: e2ecells [-apps \"app ...\"] [chart dir]")
	}
	_ = fs.Parse(os.Args[1:])
	dir := defaultDir
	switch args := fs.Args(); len(args) {
	case 0:
	case 1:
		dir = args[0]
	default:
		fs.Usage()
		os.Exit(2)
	}
	keep := Selection(*apps)
	cat, err := catalog.Load(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2ecells: %v\n", err)
		os.Exit(1)
	}
	cells, err := Cells(cat, keep)
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2ecells: %v\n", err)
		os.Exit(1)
	}
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	if err := out.Encode(Matrix{Include: cells}); err != nil {
		fmt.Fprintf(os.Stderr, "e2ecells: %v\n", err)
		os.Exit(1)
	}
}

// Selection is the app list a matrix is scoped to: the space-separated argument as names,
// empty for every app. The caller validates the names against the catalog: hack/changes
// selects app names from the chart's own catalog, so a disagreement is a bug in one of
// the two, and an error quits the job rather than printing an empty matrix.
func Selection(arg string) []string {
	return strings.Fields(arg)
}

// Cells returns one cell per catalog app, in the manifest's order, or only the selected
// apps' cells when keep is not empty.
func Cells(cat *catalog.Catalog, keep []string) ([]Cell, error) {
	want := map[string]bool{}
	for _, name := range keep {
		want[name] = true
	}
	for name := range want {
		if _, ok := cat.App(name); !ok {
			return nil, fmt.Errorf("no catalog app named %q", name)
		}
	}
	apps := cat.Apps()
	out := make([]Cell, 0, len(apps))
	for _, app := range apps {
		if len(want) > 0 && !want[app.Name] {
			continue
		}
		out = append(out, Cell{
			App:         app.Name,
			Apps:        strings.Join(Closure(cat, app.Name), " "),
			Exposure:    exposure(app),
			Login:       login(app),
			ClientPaths: strings.Join(app.ClientPaths, " "),
			Timeout:     cellTimeout,
		})
	}
	return out, nil
}

// exposure is the app's exposure with the catalog's default spelled out.
func exposure(app catalog.App) string {
	if app.Exposure == "" {
		return string(catalog.ExposurePath)
	}
	return string(app.Exposure)
}

// login is the app's login with the catalog's default spelled out.
func login(app catalog.App) string {
	if app.Login == "" {
		return string(catalog.LoginPortal)
	}
	return string(app.Login)
}

// Closure is the apps one cell runs: the app itself and, before it, the apps it needs.
// Each `requires` entry is a set with one member present, so the first member is the
// one a bare cell brings -- jfa-go brings Jellyfin, Tautulli Plex -- and a requirement
// that has requirements of its own is followed. An app the catalog does not hold
// yields itself alone, so a cell names its app even when the entry is gone.
func Closure(cat *catalog.Catalog, name string) []string {
	byName := make(map[string]catalog.App, len(cat.Apps()))
	for _, app := range cat.Apps() {
		byName[app.Name] = app
	}
	return closure(byName, name)
}

// closure is Closure over entries by name, for the test with a chain no catalog holds.
func closure(byName map[string]catalog.App, name string) []string {
	var out []string
	seen := map[string]bool{}
	var add func(string)
	add = func(app string) {
		if seen[app] {
			return
		}
		seen[app] = true
		if entry, ok := byName[app]; ok {
			for _, group := range entry.Requires {
				if len(group) > 0 {
					add(group[0])
				}
			}
		}
		out = append(out, app)
	}
	add(name)
	return out
}
