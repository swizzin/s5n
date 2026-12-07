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
//	go run ./hack/e2ecells [chart dir]
//
// The chart dir defaults to charts/s5n. The output is `{"include": [...]}`, the shape
// `strategy.matrix` takes from `fromJSON`.
package main

import (
	"encoding/json"
	"fmt"
	"os"
	"strings"

	"github.com/swizzin/s5n/internal/catalog"
)

// defaultDir is the chart, relative to the repository root, which is where the e2e
// scripts run this from.
const defaultDir = "charts/s5n"

// cellTimeout is the job's timeout in whole minutes: a cell is one kind cluster, a
// seeded source, the migration and the box it installs. The slowest cell before the
// migration was 5m24s (filebrowser); the round trip roughly doubles it, so this is
// twice that until the first full run with the round trip is measured. Each job
// prints its own `wall time (cell)`.
const cellTimeout = 24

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
	dir := defaultDir
	switch len(os.Args) {
	case 1:
	case 2:
		dir = os.Args[1]
	default:
		fmt.Fprintln(os.Stderr, "usage: e2ecells [chart dir]")
		os.Exit(2)
	}
	cat, err := catalog.Load(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2ecells: %v\n", err)
		os.Exit(1)
	}
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	if err := out.Encode(Matrix{Include: Cells(cat)}); err != nil {
		fmt.Fprintf(os.Stderr, "e2ecells: %v\n", err)
		os.Exit(1)
	}
}

// Cells returns one cell per catalog app, in the manifest's order.
func Cells(cat *catalog.Catalog) []Cell {
	apps := cat.Apps()
	out := make([]Cell, 0, len(apps))
	for _, app := range apps {
		out = append(out, Cell{
			App:         app.Name,
			Apps:        strings.Join(Closure(cat, app.Name), " "),
			Exposure:    exposure(app),
			Login:       login(app),
			ClientPaths: strings.Join(app.ClientPaths, " "),
			Timeout:     cellTimeout,
		})
	}
	return out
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
