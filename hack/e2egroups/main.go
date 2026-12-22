// Command e2egroups prints the e2e's wiring groups as a GitHub Actions matrix: one
// group per stack in hack/e2e/groups.yaml, with its apps, the wiring Job's receipt
// rows its catalog edges write, and whether it is the group whose references are
// seeded in a source install and read back after the migration, as JSON.
//
// It exists so a group is a file rather than a workflow, and so the edges a group
// proves are the catalog's `calls` and nothing a script remembered: the test fails
// when a `calls:` edge is in no group with both ends.
//
// Usage:
//
//	go run ./hack/e2egroups [-apps "sonarr radarr"] [groups file] [chart dir]
//
// The groups file defaults to hack/e2e/groups.yaml and the chart dir to charts/s5n, and
// -apps is the selection hack/changes made: every group that runs one of those apps. An
// empty -apps is every group, which is what a push to develop and the release run. The
// output is `{"include": [...]}`, the shape `strategy.matrix` takes from `fromJSON`.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/catalog"
)

const (
	// chartsDir is the chart, relative to the repository root, which is where the
	// e2e scripts run this from.
	chartsDir = "charts/s5n"
	// groupsPath is the groups file, relative to the repository root.
	groupsPath = "hack/e2e/groups.yaml"
	// noGroup is the row a selection that names no group prints. `strategy.matrix` may
	// not be empty, so the job runs with this one entry and the workflow skips its
	// scenario step by name: an app in no group still proves itself in its own cell.
	noGroup = "none"
)

// Group is one entry of the groups file: a stack the e2e runs in one cluster.
type Group struct {
	// Name is the group's own word: it names the cluster, the job and the log line.
	Name string `yaml:"name"`
	// Apps are the apps its release runs, one catalog app per entry.
	Apps []string `yaml:"apps"`
	// Timeout is the job's timeout in whole minutes: twice the group's measured
	// time, as the app cells' is.
	Timeout int `yaml:"timeout"`
	// Migrate says the group's cross-references are seeded in a source install and
	// read back after the migration, rather than switched on by a fresh install.
	Migrate bool `yaml:"migrate"`
}

// manifest is the file's shape, decoded with KnownFields so a typo'd key is an error
// instead of a group silently missing what it was meant to prove.
type manifest struct {
	Groups []Group `yaml:"groups"`
}

// Row is one matrix entry: what the group job needs to run its scenario without
// reading the catalog or the groups file again.
type Row struct {
	// Group is the group's name.
	Group string `json:"group"`
	// Apps are the apps its release runs, space-separated.
	Apps string `json:"apps"`
	// Timeout is the job's timeout in minutes.
	Timeout int `json:"timeout"`
	// Migrate says the scenario seeds a source and migrates it.
	Migrate bool `json:"migrate"`
	// Receipts are the wiring Job's receipt rows the group's edges write,
	// space-separated; `a|b` is one row or the other, for a name the chart decides.
	Receipts string `json:"receipts"`
}

// Matrix is what `strategy.matrix: ${{ fromJSON(...) }}` reads.
type Matrix struct {
	Include []Row `json:"include"`
}

func main() {
	fs := flag.NewFlagSet("e2egroups", flag.ExitOnError)
	apps := fs.String("apps", "", "the apps to print a group for, space-separated; empty is every group")
	fs.Usage = func() {
		fmt.Fprintln(os.Stderr, "usage: e2egroups [-apps \"app ...\"] [groups file] [chart dir]")
	}
	_ = fs.Parse(os.Args[1:])
	groups := groupsPath
	dir := chartsDir
	switch args := fs.Args(); len(args) {
	case 0:
	case 1:
		groups = args[0]
	case 2:
		groups = args[0]
		dir = args[1]
	default:
		fs.Usage()
		os.Exit(2)
	}
	list, err := LoadGroups(groups)
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2egroups: %v\n", err)
		os.Exit(1)
	}
	cat, err := catalog.Load(dir)
	if err != nil {
		fmt.Fprintf(os.Stderr, "e2egroups: %v\n", err)
		os.Exit(1)
	}
	out := json.NewEncoder(os.Stdout)
	out.SetIndent("", "  ")
	if err := out.Encode(Selection(cat, list, strings.Fields(*apps))); err != nil {
		fmt.Fprintf(os.Stderr, "e2egroups: %v\n", err)
		os.Exit(1)
	}
}

// Selection is the matrix one run prints: the groups a selection runs, or the one row that
// names no group when it runs none.
func Selection(cat *catalog.Catalog, groups []Group, apps []string) Matrix {
	kept := Filter(groups, apps)
	if len(kept) == 0 {
		return Matrix{Include: []Row{{Group: noGroup, Timeout: 1}}}
	}
	return Matrix{Include: Rows(cat, kept)}
}

// Filter is the groups a selection runs: every group that runs one of its apps. An empty
// selection is every group.
func Filter(groups []Group, apps []string) []Group {
	if len(apps) == 0 {
		return groups
	}
	want := make(map[string]bool, len(apps))
	for _, app := range apps {
		want[app] = true
	}
	out := make([]Group, 0, len(groups))
	for _, g := range groups {
		for _, app := range g.Apps {
			if want[app] {
				out = append(out, g)
				break
			}
		}
	}
	return out
}

// LoadGroups reads the groups file: the one list the matrix and the test share.
func LoadGroups(path string) ([]Group, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m manifest
	dec := yaml.NewDecoder(bytes.NewReader(raw))
	dec.KnownFields(true)
	if err := dec.Decode(&m); err != nil && !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if len(m.Groups) == 0 {
		return nil, fmt.Errorf("%s: names no group", path)
	}
	seen := map[string]bool{}
	for i, g := range m.Groups {
		if g.Name == "" {
			return nil, fmt.Errorf("%s: group %d has no name", path, i)
		}
		if seen[g.Name] {
			return nil, fmt.Errorf("%s: %q is named twice", path, g.Name)
		}
		seen[g.Name] = true
	}
	return m.Groups, nil
}

// Rows turns the groups into the matrix: the catalog gives each group's edges, and
// receiptRows gives the rows the Job writes for them.
func Rows(cat *catalog.Catalog, groups []Group) []Row {
	out := make([]Row, 0, len(groups))
	for _, g := range groups {
		out = append(out, Row{
			Group:    g.Name,
			Apps:     strings.Join(g.Apps, " "),
			Timeout:  g.Timeout,
			Migrate:  g.Migrate,
			Receipts: strings.Join(Receipts(cat, g), " "),
		})
	}
	return out
}

// Receipts is the wiring Job's receipt rows one group's edges write, in the order the
// catalog declares the callers: what the group job asserts on the Job's own receipt.
func Receipts(cat *catalog.Catalog, g Group) []string {
	var out []string
	seen := map[string]bool{}
	for _, caller := range cat.Apps() {
		if !hasApp(g, caller.Name) {
			continue
		}
		for _, callee := range caller.Calls {
			if !hasApp(g, callee) {
				continue
			}
			for _, row := range receiptRows(g, caller.Name, callee) {
				if seen[row] {
					continue
				}
				seen[row] = true
				out = append(out, row)
			}
		}
	}
	return out
}

// hasApp reports whether the group runs an app.
func hasApp(g Group, app string) bool {
	for _, name := range g.Apps {
		if name == app {
			return true
		}
	}
	return false
}

// receiptRows is the receipt row, or rows, the wiring Job writes for one catalog
// edge: the caller's own write of its reference to the callee, which the Job proves
// with the app's own test endpoint before it records the row. More than one is one
// row or another, for a name the chart decides (a Seerr per media server). No row
// means the Job writes nothing for the edge, and unwritten says why.
//
//nolint:goconst // the app names are the catalog's own words and a row is the Job's step name: a constant per name would only rename the manifest.
func receiptRows(g Group, caller, callee string) []string {
	switch caller {
	case "sonarr", "radarr", "lidarr":
		if row, ok := arrClientRows[callee]; ok {
			return []string{caller + "/" + row}
		}
	case "prowlarr":
		switch callee {
		case "sonarr", "radarr", "lidarr":
			return []string{"prowlarr/application/" + callee}
		}
		// Prowlarr's own search page grabs into a client of its own: the release's
		// download clients are rows too, named as the Arrs' are.
		if row, ok := arrClientRows[callee]; ok {
			return []string{"prowlarr/" + row}
		}
	case "qui":
		switch callee {
		case "qbittorrent":
			return []string{"qui/instance"}
		case "sonarr", "radarr", "lidarr":
			// qui has no Lidarr instance type, and its row says so: the step is
			// written skipped, which is the receipt's own answer for the pair.
			return []string{"qui/arr/" + callee}
		}
	case "autobrr":
		switch callee {
		case "qbittorrent", "transmission", "rtorrent", "deluge", "sonarr", "radarr", "lidarr":
			return []string{"autobrr/downloader/" + callee}
		}
	case "pbh":
		// PBH reads qBittorrent's Web API alone: v9.7 dropped its Transmission
		// downloader, which the Job removes rather than writes.
		if callee == "qbittorrent" {
			return []string{"pbh/downloader/qbittorrent"}
		}
	case "transmission":
		// The daemon fetches PBH's blocklist only when PBH had a downloader for it:
		// PBH v9.7 has no Transmission module, so the Job sets nothing and has no row.
		if callee == "pbh" {
			return nil
		}
	case "bazarr":
		switch callee {
		case "sonarr", "radarr", "plex", "jellyfin":
			return []string{"bazarr/" + callee}
		}
	case "seerr":
		// The chart sets a Seerr up against Plex when the release runs it and against
		// Jellyfin otherwise, and the grant owns which instances exist. So a group with
		// Plex runs the Plex one, whose row waits for a person's sign-in, and only a
		// Jellyfin-only group stores the server's address people reach it at. A
		// migrated instance is the person's, and says it is already set up. The Arrs
		// are written when the Job has a session and pending when it has none.
		switch {
		case callee == "plex" && hasApp(g, "plex"):
			return []string{"seerr/plex"}
		case callee == "jellyfin" && !hasApp(g, "plex"):
			if g.Migrate {
				return []string{"seerr/setup"}
			}
			return []string{"seerr/media-server"}
		case callee == "sonarr" || callee == "radarr":
			return []string{"seerr/" + callee}
		}
	case "tautulli":
		if callee == "plex" {
			return []string{"tautulli/plex"}
		}
	case "maintainerr":
		if callee == "plex" {
			return []string{"maintainerr/plex"}
		}
	case "jfa-go":
		// jfa-go keeps no accounts: its admin page is Jellyfin's, and the Job's
		// sign-in row is what a box holds it off until.
		if callee == "jellyfin" {
			return []string{"jellyfin/login"}
		}
	}
	return nil
}

// unwrittenIn is the edge one group runs that its own shape writes no row for: the
// same pair is a row in the group whose release is shaped the other way.
var unwrittenIn = map[[3]string]string{
	{"media", "seerr", "jellyfin"}: "this group runs Plex, so its Seerr is set up against Plex: the Jellyfin address is the row of the group that runs no Plex",
}

// arrClientRows is the row an Arr writes for each download client it is given: the
// client's own name for the client an Arr already calls by that name.
//
//nolint:goconst // two clients are named the same in the catalog and in the Job's step.
var arrClientRows = map[string]string{
	"qbittorrent":  "downloadclient",
	"sabnzbd":      "sabnzbd",
	"nzbget":       "nzbget",
	"transmission": "transmission",
	"rtorrent":     "rtorrent",
	"deluge":       "deluge",
}

// unwritten is every catalog edge the wiring Job writes no receipt row for, by the
// reason: what the reference is, and whose. The test fails on an edge that is
// neither a row nor listed here, so a new `calls:` entry is a decision either way.
//
//nolint:goconst // the pairs are the catalog's own `calls` entries, read as it spells them.
var unwritten = []struct {
	why   string
	pairs [][2]string
}{
	{
		why: "the Arr's indexers are the person's: Prowlarr pushes the ones it syncs, and a search dials the app the person pointed it at",
		pairs: [][2]string{
			{"sonarr", "prowlarr"}, {"radarr", "prowlarr"}, {"lidarr", "prowlarr"},
			{"sonarr", "jackett"}, {"radarr", "jackett"}, {"lidarr", "jackett"},
			{"sonarr", "nzbhydra2"}, {"radarr", "nzbhydra2"}, {"lidarr", "nzbhydra2"},
		},
	},
	{
		why: "qui dials the Arrs; an Arr holds no reference to qui for the Job to write",
		pairs: [][2]string{
			{"sonarr", "qui"}, {"radarr", "qui"}, {"lidarr", "qui"},
		},
	},
	{
		why: "an Arr's media-server connection is the person's own Connect setting",
		pairs: [][2]string{
			{"sonarr", "plex"}, {"sonarr", "jellyfin"},
			{"radarr", "plex"}, {"radarr", "jellyfin"},
			{"lidarr", "plex"}, {"lidarr", "jellyfin"},
		},
	},
	{
		why:   "Prowlarr's own indexers are the person's: the Job adds its download clients and the Arrs' applications, not a second indexer tool",
		pairs: [][2]string{{"prowlarr", "jackett"}, {"prowlarr", "nzbhydra2"}},
	},
	{
		why:   "qui's instance types are the Arrs it resolves a title in, and Prowlarr is not one of them",
		pairs: [][2]string{{"qui", "prowlarr"}},
	},
	{
		why:   "qui's and NZBHydra2's indexers, and NZBHydra2's downloaders and external tools, are the person's: the Job sets up none of them",
		pairs: [][2]string{{"qui", "jackett"}, {"qui", "nzbhydra2"}, {"nzbhydra2", "jackett"}, {"nzbhydra2", "prowlarr"}, {"nzbhydra2", "sabnzbd"}, {"nzbhydra2", "nzbget"}, {"nzbhydra2", "sonarr"}, {"nzbhydra2", "radarr"}, {"nzbhydra2", "lidarr"}},
	},
	{
		why: "autobrr's downloaders the Job writes are the clients and the Arrs; its usenet clients and its qui entry are the person's",
		pairs: [][2]string{
			{"autobrr", "sabnzbd"}, {"autobrr", "nzbget"},
			{"autobrr", "qui"}, {"autobrr", "prowlarr"}, {"autobrr", "jackett"}, {"autobrr", "nzbhydra2"},
		},
	},
	{
		why:   "the chart sets Flood's one client from apps.flood.client, so the Job writes nothing; the client's own API proves the edge",
		pairs: [][2]string{{"flood", "rtorrent"}, {"flood", "qbittorrent"}, {"flood", "transmission"}, {"flood", "deluge"}},
	},
	{
		why: "Seerr's Tautulli connection is the person's; the Job sets up its server, its libraries and its Arr servers",
		pairs: [][2]string{
			{"seerr", "tautulli"},
		},
	},
	{
		why: "Maintainerr's collections and its other connections are the person's; the Job writes the Plex one",
		pairs: [][2]string{
			{"maintainerr", "jellyfin"}, {"maintainerr", "sonarr"}, {"maintainerr", "radarr"},
			{"maintainerr", "seerr"}, {"maintainerr", "tautulli"},
			{"maintainerr", "qbittorrent"}, {"maintainerr", "transmission"},
		},
	},
	{
		why:   "PeerBanHelper has no Transmission module at v9.7: it writes the daemon's blocklist URL only through a downloader the Job no longer creates, and a daemon an older box pointed at it keeps fetching",
		pairs: [][2]string{{"transmission", "pbh"}},
	},
}
