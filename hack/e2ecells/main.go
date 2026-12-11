// Command e2ecells prints the e2e's app cells as a GitHub Actions matrix: one cell per
// catalog app, with the apps that app needs beside it and how the chart serves it, as
// JSON. With -shard it packs the same cells into shards: one job, one kind cluster, one
// platform install, and each cell's flow in turn on that cluster.
//
// It exists so a new catalog app gets a cell with no edit to the workflow, and so the
// apps a cell brings are the catalog's `requires` and nothing a script remembered. The
// catalog is read through internal/catalog, so this prints what a validated manifest
// says; a cell's route, login and client paths are the app's own entries with the
// catalog's defaults applied here, once.
//
// Usage:
//
//	go run ./hack/e2ecells [-shard] [-apps "sonarr radarr"] [chart dir]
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
	"sort"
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

// sharedSetupSeconds is what every cell job pays whatever its app: the registry and
// chart package, kind create, the image and box builds, and the platform install the
// first cutover does. What a cell costs on top of it is its own work.
const sharedSetupSeconds = 200

// shardBudgetSeconds is the most own work one shard may hold. With the setup added
// once, the full catalog packs into a handful of jobs of about eleven minutes each.
const shardBudgetSeconds = 500

// defaultWeightSeconds is the measured cost of an app this table does not know, taken
// as the slowest cell measured so a new app never overfills the shard it lands in.
const defaultWeightSeconds = 426

// cellWeightsSeconds are the measured wall times of the one-app cell jobs, in whole
// seconds, from a full run of every cell. A measurement, not a promise: it decides how
// the cells are packed, and an app missing here is packed with defaultWeightSeconds.
var cellWeightsSeconds = map[string]int{
	"sabnzbd":      426,
	"pbh":          415,
	"flood":        408,
	"deluge":       386,
	"transmission": 381,
	"radarr":       353,
	"nzbhydra2":    346,
	"jfa-go":       345,
	"maintainerr":  338,
	"bazarr":       327,
	"qbittorrent":  324,
	"lidarr":       304,
	"rtorrent":     303,
	"plex":         293,
	"tautulli":     291,
	"autobrr":      291,
	"nzbget":       288,
	"emby":         288,
	"jellyfin":     285,
	"seerr":        283,
	"prowlarr":     282,
	"sonarr":       277,
	"filebrowser":  272,
	"jackett":      271,
	"syncthing":    268,
	"navidrome":    252,
	"qui":          251,
	"calibre-web":  247,
	"netronome":    236,
}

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
	// Timeout is the one-app job's timeout in minutes. A packed shard's own timeout
	// covers all of its cells, so the scenario reads this only when a cell runs alone.
	Timeout int `json:"timeout"`
}

// Matrix is what `strategy.matrix: ${{ fromJSON(...) }}` reads.
type Matrix struct {
	Include []Cell `json:"include"`
}

// Shard is one matrix entry in -shard mode: the cells one job runs, in order, on one
// kind cluster.
type Shard struct {
	// Name is the shard in the job's name: its app names, cut when they would not fit.
	Name string `json:"name"`
	// Apps are the apps the shard proves, space-separated: one cell each, in order.
	Apps string `json:"apps"`
	// Cells is the same cells as JSON, which the job hands the scenario: the app, the
	// apps its release runs, how the chart serves it and its client paths.
	Cells string `json:"cells"`
	// Timeout is the job's timeout in minutes.
	Timeout int `json:"timeout"`
}

// ShardMatrix is what a -shard run prints.
type ShardMatrix struct {
	Include []Shard `json:"include"`
}

func main() {
	fs := flag.NewFlagSet("e2ecells", flag.ExitOnError)
	apps := fs.String("apps", "", "the apps to print a cell for, space-separated; empty is every app")
	shards := fs.Bool("shard", false, "print the selected cells packed into shards, one job each")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: e2ecells [-shard] [-apps \"app ...\"] [chart dir]")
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
	var doc any
	if *shards {
		packed, err := Shards(cat, keep)
		if err != nil {
			fmt.Fprintf(os.Stderr, "e2ecells: %v\n", err)
			os.Exit(1)
		}
		doc = ShardMatrix{Include: packed}
	} else {
		cells, err := Cells(cat, keep)
		if err != nil {
			fmt.Fprintf(os.Stderr, "e2ecells: %v\n", err)
			os.Exit(1)
		}
		doc = Matrix{Include: cells}
	}
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	if err := out.Encode(doc); err != nil {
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

// Shards packs the selected cells into shards: each shard is one job, one kind cluster,
// one image and box build and one platform install, running each of its cells' flows in
// turn. The packing is heaviest cell first into the shard that already holds the most
// work and still fits the budget, so the shards come out even.
//
// A shard's cells never share an app: two cells whose `apps` overlap go in different
// shards. Each cell rebuilds the release for the app it proves, and asserts the release
// runs the apps it brought and no other, so a required app another cell installed would
// be both an app installed twice and a release the cell refuses.
func Shards(cat *catalog.Catalog, keep []string) ([]Shard, error) {
	cells, err := Cells(cat, keep)
	if err != nil {
		return nil, err
	}
	order := make([]Cell, len(cells))
	copy(order, cells)
	sort.SliceStable(order, func(i, j int) bool { return Weight(order[i].App) > Weight(order[j].App) })
	var packed []*shard
	for _, cell := range order {
		cost := Own(cell.App)
		var best *shard
		for _, s := range packed {
			if s.load+cost > shardBudgetSeconds || s.overlaps(cell) {
				continue
			}
			if best == nil || s.load > best.load {
				best = s
			}
		}
		if best == nil {
			best = &shard{apps: map[string]bool{}}
			packed = append(packed, best)
		}
		best.add(cell, cost)
	}
	out := make([]Shard, 0, len(packed))
	for _, s := range packed {
		entry, err := s.entry()
		if err != nil {
			return nil, err
		}
		out = append(out, entry)
	}
	return out, nil
}

// Weight is the measured whole-job time of one app's cell, or the default for an app
// the measurements do not know.
func Weight(app string) int {
	if w, ok := cellWeightsSeconds[app]; ok {
		return w
	}
	return defaultWeightSeconds
}

// Own is what one app's cell costs beyond the setup every job pays: its measured time
// less the shared setup, never less than nothing.
func Own(app string) int {
	if own := Weight(app) - sharedSetupSeconds; own > 0 {
		return own
	}
	return 0
}

// shard is one job's cells while they are being placed.
type shard struct {
	cells []Cell
	// apps is every app the shard's cells run, requirements included.
	apps map[string]bool
	// load is the sum of the cells' own cost.
	load int
}

// overlaps says this shard already runs an app the cell would install.
func (s *shard) overlaps(cell Cell) bool {
	for _, app := range strings.Fields(cell.Apps) {
		if s.apps[app] {
			return true
		}
	}
	return false
}

// add places the cell and the apps it runs in this shard.
func (s *shard) add(cell Cell, cost int) {
	s.cells = append(s.cells, cell)
	for _, app := range strings.Fields(cell.Apps) {
		s.apps[app] = true
	}
	s.load += cost
}

// entry is the shard as the workflow reads it: a readable name, the cells' apps, the
// cells themselves as JSON, and the job's timeout.
func (s *shard) entry() (Shard, error) {
	names := make([]string, 0, len(s.cells))
	for _, cell := range s.cells {
		names = append(names, cell.App)
	}
	cells, err := json.Marshal(s.cells)
	if err != nil {
		return Shard{}, fmt.Errorf("encode the shard's cells: %w", err)
	}
	return Shard{
		Name:    shardName(names),
		Apps:    strings.Join(names, " "),
		Cells:   string(cells),
		Timeout: shardTimeout(s.load),
	}, nil
}

// nameWidth is how much of a shard's app list its job name shows.
const nameWidth = 40

// shardName is the shard in the job's name: its app names, and how many were left out
// when the list is longer than a job name should be.
func shardName(apps []string) string {
	if len(strings.Join(apps, " ")) <= nameWidth {
		return strings.Join(apps, " ")
	}
	for keep := len(apps) - 1; keep > 0; keep-- {
		left := len(apps) - keep
		short := fmt.Sprintf("%s +%d", strings.Join(apps[:keep], " "), left)
		if len(short) <= nameWidth {
			return short
		}
	}
	return fmt.Sprintf("%d apps", len(apps))
}

// shardTimeout is the job's timeout in whole minutes: twice the shard's estimated wall
// time, the shared setup and then each cell's own, and never less than one cell's.
func shardTimeout(load int) int {
	minutes := (2*(sharedSetupSeconds+load) + 59) / 60
	if minutes < cellTimeout {
		return cellTimeout
	}
	return minutes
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
