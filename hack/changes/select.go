package main

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/swizzin/s5n/hack/internal/releasefiles"
	"go.yaml.in/yaml/v3"
)

// The allowlist: which changed paths belong to which catalog app, so a change to one app
// runs that app's cell and the groups that run it rather than every job.
//
// It is an allowlist and not a pattern of "looks like an app" because the default has to
// be the safe one: a path on no rule selects every app, since a file the tests do not own
// can change what any of them asserts. internal/wiring/wiring.go reads every app's catalog
// entry, so it cannot name one app.
//
// The rules are deliberately few. A package named for its app -- internal/migrate/deluge,
// internal/wiring/bazarr.go, hack/e2e/apps/sonarr.sh -- is that app's by its name, and a
// name the catalog does not have is not on the allowlist at all.

// migrateDirs maps internal/migrate's directories that are not named for the app they
// serve. A directory named for a catalog app needs no entry.
//
//nolint:goconst // the app names are the catalog's own words: a constant per name would only rename the manifest.
var migrateDirs = map[string][]string{
	// arr rewrites the stored paths and addresses of all four of the Arrs.
	"arr":           {"sonarr", "radarr", "lidarr", "prowlarr"},
	"calibreweb":    {"calibre-web"},
	"jfago":         {"jfa-go"},
	"peerbanhelper": {"pbh"},
	"qbit":          {"qbittorrent"},
}

// rpcFilterDir and the command's two files are the filter in front of rTorrent's RPC
// socket, which is also Flood's SCGI door to that client. The rtorrent and flood cells, and
// the torrent group they run, carry the arrs and flood profiles' callers; the rtorrent cell
// also carries the toolbox profile's.
const (
	rpcFilterFile     = "internal/prep/rpc_filter.go"
	rpcFilterTestFile = "internal/prep/rpc_filter_test.go"
	rpcFilterDir      = "internal/rpcfilter/"
)

// rpcFilterApps are the apps a change to the filter selects.
var rpcFilterApps = []string{"flood", "rtorrent"}

// variantApps maps a variants.yaml entry that is not a catalog app to the catalog apps
// whose e2e proves it. The toolbox is a chart image, not an app, so a bump runs the
// rtorrent cell and the torrent group that exercise its pyrosimple client.
var variantApps = map[string][]string{
	"toolbox": {"rtorrent"},
}

// The dashboard API's own paths: the surface box's page reads, the command that serves it
// and that command's test, one version of the contract it is held to, and the chart's
// dashboard template and the values the e2e installs it with. Only e2e-box's fresh
// scenario calls assert_dashboard, so these alone prove that scenario and no app cell.
const (
	apiDir         = "internal/boxapi/"
	apiCommand     = "cmd/s5n/api.go"
	apiCommandTest = "cmd/s5n/api_test.go"
	apiTemplate    = "charts/s5n/templates/dashboard.yaml"
	apiValues      = "charts/s5n/ci/dashboard-values.yaml"
)

// apiContractPrefix and apiContractSuffix are one version of the contract:
// contract/box-api-v<version>.schema.json.
const (
	apiContractPrefix = "contract/box-api-v"
	apiContractSuffix = ".schema.json"
)

// apiScenarios is what the API's own paths run: fresh is the scenario that signs in
// through the portal and reads the app list, the person's own row and the status stream.
var apiScenarios = []string{"fresh"}

// migrateSwizzinScenario and migrateSwizzinScenarios are the classic swizzin source's
// own e2e: the reader, its home-move data planner and the scenario that proves the
// whole flow against a fixture host root. A change to one of those paths alone runs
// that scenario and no app cell.
const migrateSwizzinScenario = "hack/e2e/scenarios/migrate-swizzin.sh"

var migrateSwizzinScenarios = []string{"migrate-swizzin"}

// isMigrateSwizzinPath reports whether path belongs to the classic swizzin surface:
// the reader package, its data planner beside it and the scenario itself.
func isMigrateSwizzinPath(path string) bool {
	switch {
	case strings.HasPrefix(path, "internal/migrate/discover/swizzin/"):
		return true
	case path == "internal/migrate/discover/swizzin_data.go":
		return true
	case path == migrateSwizzinScenario:
		return true
	}
	return false
}

const (
	helmGuide       = "site/src/content/docs/guides/helm.mdx"
	plainHelmScript = "hack/e2e/scenarios/plain-helm.sh"
)

var plainHelmScenarios = []string{"plain-helm"}

// scenarioList is the e2e-box scenarios a scoped run proves, in the order the workflow
// lists them.
func scenarioList(api, swizzin, plainHelm bool) []string {
	var out []string
	if api {
		out = append(out, apiScenarios...)
	}
	if swizzin {
		out = append(out, migrateSwizzinScenarios...)
	}
	if plainHelm {
		out = append(out, plainHelmScenarios...)
	}
	return out
}

// k0sScript and k0sSumsDir are the e2e-k0s job's own paths: only e2e-k0s runs the
// script, and only e2e-k0s and the cheap Go checks read hack/k0s-sums. A change to
// either runs the platform scenarios and no app cell unless an app is also selected.
const (
	k0sScript  = "hack/e2e-k0s.sh"
	k0sSumsDir = "hack/k0s-sums/"
	kindScript = "hack/e2e-kind.sh"
)

func isK0sPath(path string) bool {
	return path == k0sScript || strings.HasPrefix(path, k0sSumsDir)
}

// The old-box leg's own paths: the update and stone code it moves, the floor hook
// and chart annotations it checks, and the scenario, mirror helper and driver that
// run it. Everything else -- an app's file, a platform pin move, a doc, another
// chart or box path -- does not select it.
const oldBoxScenario = "hack/e2e/scenarios/old-box.sh"

func isOldBoxPath(path string) bool {
	switch {
	case strings.HasPrefix(path, "internal/update/"):
		return true
	case strings.HasPrefix(path, "cmd/box/"):
		name := strings.TrimPrefix(path, "cmd/box/")
		if strings.Contains(name, "/") || !strings.HasSuffix(name, ".go") {
			return false
		}
		return strings.HasPrefix(name, "update") || strings.HasPrefix(name, "stone")
	case path == "hack/release/floors.go" || path == "hack/release/floors_test.go":
		return true
	case path == "charts/s5n/Chart.yaml":
		return true
	case path == oldBoxScenario || path == k0sScript:
		return true
	case strings.HasPrefix(path, "hack/e2e/ocimirror/"):
		return true
	}
	return false
}

// changePaths is both sides of a change: a rename changed the old path too.
func changePaths(c change) []string {
	paths := []string{c.path}
	if c.old != "" {
		paths = append(paths, c.old)
	}
	return paths
}

// changedOldBox reports whether any changed side of a path, not a doc, is the old-box
// leg's.
func changedOldBox(changed []change) bool {
	for _, c := range changed {
		for _, path := range changePaths(c) {
			if isOldBoxPath(path) && !isDoc(path) {
				return true
			}
		}
	}
	return false
}

// confPackages maps a pre-start config seeder to the app whose file it writes. These
// directories are named for the file they write, not for the app that reads it.
var confPackages = map[string][]string{
	"bazconf":   {"bazarr"},
	"delconf":   {"deluge"},
	"jackconf":  {"jackett"},
	"jellyconf": {"jellyfin"},
	"jfaconf":   {"jfa-go"},
	"netconf":   {"netronome"},
	"nzbconf":   {"nzbget"},
	"nzhconf":   {"nzbhydra2"},
	"qbtconf":   {"qbittorrent"},
	"qbtpreset": {"qbittorrent"},
	"rtconf":    {"rtorrent"},
	"sabconf":   {"sabnzbd"},
	"stconf":    {"syncthing"},
	"trconf":    {"transmission"},
	"ttlconf":   {"tautulli"},
}

// The two files an automatic release moves are the shared package's, so this selection and
// hack/release cannot disagree about what a bump is. A bump pull request changes them and
// nothing else.
const (
	variantsFile = releasefiles.Variants
	platformFile = releasefiles.Platform
)

const (
	catalogFile = "charts/s5n/catalog.yaml"
	valuesFile  = "charts/s5n/values.yaml"
	schemaFile  = "charts/s5n/values.schema.json"
)

func (s selector) openPathApps(revs ...string) map[string]bool {
	open := map[string]bool{}
	for _, rev := range revs {
		data, err := s.read(rev, catalogFile)
		if err != nil {
			continue
		}
		var doc struct {
			Apps map[string]struct {
				ClientPaths []string `yaml:"clientPaths"`
			} `yaml:"apps"`
		}
		if yaml.Unmarshal(data, &doc) != nil {
			continue
		}
		for app, entry := range doc.Apps {
			if len(entry.ClientPaths) > 0 {
				open[app] = true
			}
		}
	}
	return open
}

// chartFile is one file the chart keeps its per-app facts in. Its diff is read as a
// parsed document, not by line: a Renovate digest bump under one app's key selects that
// app, while a comment beside it, a reordering or a re-indent selects nothing.
type chartFile struct {
	// path is the file, relative to the repository root.
	path string
	// entry is how a log line names one app's entry, the app's name being the verb.
	entry string
	// split is the per-app entries and everything beside them.
	split func(doc any) (apps map[string]any, rest any, err error)
}

var chartFiles = []chartFile{
	{path: catalogFile, entry: "apps.%s", split: entriesAt("apps")},
	{path: valuesFile, entry: "apps.%s", split: entriesAt("apps")},
	{path: schemaFile, entry: "properties.apps.properties.%s", split: entriesAt("properties", "apps", "properties")},
	// variants.yaml is nothing but the per-app entries, so anything in it is an app's.
	{path: variantsFile, split: entireDoc},
}

// notAnApp is the internal/<x>conf package that writes no app's config, so the guard in
// changes_test.go knows which one it may leave out.
var notAnApp = map[string]string{"hostconf": "box's own /etc/s5n/box.yaml"}

// selector decides what a diff runs. read is a file at a revision, nil when the file is
// not there: the command's own git, a test's fixture. patch is one path's -U0 diff, which
// only a workflow's pin needs, and nil is "cannot tell".
type selector struct {
	read  func(rev, path string) ([]byte, error)
	patch func(base, head, path string) ([]byte, error)
	chart func(rev, dir string) error
}

// decide is what a main change runs: the e2e by whether it can reach one, and the cheap
// jobs by the same paths.
func (s selector) decide(changed []change, base, head string) Verdict {
	v := s.decideE2E(changed, base, head)
	v.Jobs = s.jobs(changed, base, head)
	return v
}

// decideE2E is the allowlist's rule: the e2e is skipped when every path is documentation,
// one app's cell and groups run when every path is on the allowlist, and everything runs
// otherwise. A pull request and a push to main are answered alike, over the diff its
// caller chose; what a release's own push runs is bump's, by the two files it moves, and a
// dependency update is the other path either may pass over.
func (s selector) decideE2E(changed []change, base, head string) Verdict {
	var rows []string
	var kept []change
	selector := false
	oldBox := changedOldBox(changed)
	for _, c := range changed {
		if isDoc(c.path) && (c.old == "" || isDoc(c.old)) && c.path != helmGuide && c.old != helmGuide {
			rows = append(rows, c.path+" -> documentation")
			continue
		}
		if oldBox {
			for _, path := range changePaths(c) {
				if isOldBoxPath(path) && !isDoc(path) {
					rows = append(rows, path+" -> e2e-k0s old-box")
				}
			}
		}
		if row, ok := noE2E(c); ok {
			rows = append(rows, row)
			selector = true
			continue
		}
		kept = append(kept, c)
	}
	if len(kept) == 0 {
		if len(changed) == 0 {
			return everything("selection: every app\nplatform: runs\nthe e2e runs: no path changed")
		}
		if selector {
			rows = append(rows, "the e2e is skipped: no e2e runs what changed")
			return Verdict{Reason: strings.Join(rows, "\n"), OldBox: oldBox}
		}
		rows = append(rows, fmt.Sprintf("the e2e is skipped: every changed path (%d) is documentation", len(changed)))
		return Verdict{Reason: strings.Join(rows, "\n")}
	}
	kinds, depLines, dependencies, pins := s.depPass(kept, base, head)
	if dependencies {
		v := dependencyVerdict(rows, depLines, pins)
		v.OldBox = oldBox
		return v
	}
	rest, rows := besideDeps(kept, kinds, depLines, rows)
	// Solved after depPass so Renovate's workflow-pin diff keeps its own line.
	rest, rows, skipped := withoutOtherWorkflows(rest, rows)
	if skipped {
		if pins {
			v := platformOnly(rows)
			v.OldBox = oldBox
			return v
		}
		rows = append(rows, "the e2e is skipped: no e2e runs what changed")
		return Verdict{Reason: strings.Join(rows, "\n"), OldBox: oldBox}
	}
	// The apps the head chart declares: a selection may only name one of them, because a
	// cell and a group are built from this manifest.
	names, err := s.catalogApps(head)
	if err != nil {
		return everything("the e2e runs, every app: " + err.Error())
	}
	want := map[string]bool{}
	all := false
	api := false
	swizzin := false
	kind := false
	plainHelm := false
	open := s.openPathApps(base, head)
	for _, c := range rest {
		// Both sides of a rename: a file that left a shared package changes it, so the
		// path it came from is a change the head no longer shows.
		for _, path := range changePaths(c) {
			if isK0sPath(path) {
				rows = append(rows, path+" -> the platform scenarios")
				pins = true
				continue
			}
			if path == kindScript {
				rows = append(rows, path+" -> e2e-kind")
				kind = true
				continue
			}
			if isAPI(path) {
				rows = append(rows, path+" -> the dashboard API: "+strings.Join(apiScenarios, " "))
				api = true
				continue
			}
			if isMigrateSwizzinPath(path) {
				rows = append(rows, path+" -> the swizzin migration: "+strings.Join(migrateSwizzinScenarios, " "))
				swizzin = true
				continue
			}
			docs := isDoc(c.path) && (c.old == "" || isDoc(c.old))
			if path == plainHelmScript || docs && path == helmGuide {
				rows = append(rows, path+" -> the Helm guide: "+strings.Join(plainHelmScenarios, " "))
				plainHelm = true
				continue
			}
			if docs {
				rows = append(rows, path+" -> documentation")
				continue
			}
			apps, lines, isAll := s.pathApps(change{status: c.status, path: path}, base, head, names)
			rows = append(rows, lines...)
			for _, app := range apps {
				if open[app] && !plainHelm && (path == workloadsFile || path == catalogFile || path == valuesFile || path == schemaFile) {
					rows = append(rows, app+" has a path open without the login -> "+strings.Join(plainHelmScenarios, " "))
					plainHelm = true
				}
			}
			if isAll {
				all = true
			}
			for _, app := range apps {
				want[app] = true
			}
		}
	}
	if all {
		rows = append(rows, "selection: every app")
		rows = append(rows, "platform: runs")
		v := everything(strings.Join(rows, "\n"))
		v.OldBox = oldBox
		return v
	}
	scenarios := scenarioList(api, swizzin, plainHelm)
	if len(want) == 0 && len(scenarios) == 0 {
		if pins {
			v := platformOnly(rows)
			v.OldBox = oldBox
			return v
		}
		if kind {
			rows = append(rows, "selection: e2e-kind alone")
			return Verdict{Run: true, OldBox: oldBox, Reason: strings.Join(rows, "\n")}
		}
		// Every changed path is outside the app entries a chart file keeps, which is a
		// comment: a parsed diff sees nothing an e2e asserts.
		rows = append(rows, "the e2e is skipped: no app entry changed")
		return Verdict{Reason: strings.Join(rows, "\n"), OldBox: oldBox}
	}
	apps := sortedKeys(want)
	if len(apps) == 0 {
		rows = append(rows, "selection: no app cell")
	} else {
		rows = append(rows, "selection: "+strings.Join(apps, " "))
	}
	v := Verdict{Run: true, Apps: apps, Cells: len(apps) > 0, OldBox: oldBox}
	if pins {
		// A pin runs the platform scenarios in full, beside any app, API or swizzin path.
		rows = append(rows, "platform: runs")
		v.Platform = true
		v.Reason = strings.Join(rows, "\n")
		return v
	}
	if len(scenarios) == 0 {
		rows = append(rows, "platform: skipped")
		v.Reason = strings.Join(rows, "\n")
		return v
	}
	rows = append(rows, "platform: runs", "scenarios: "+strings.Join(scenarios, " "))
	v.Platform, v.Scenarios = true, scenarios
	v.Reason = strings.Join(rows, "\n")
	return v
}

// noE2E is the log row for a path no e2e runs -- a Go test, box's help text, this command,
// and the chart's validation script -- on both sides of a rename. Its proof is a cheap job's.
func noE2E(c change) (string, bool) {
	switch {
	case isTestFileChange(c):
		return c.path + " -> a Go test: the go job", true
	case isBoxHelpChange(c):
		return c.path + " -> box's help text: the go job", true
	case isSelector(c.path) && (c.old == "" || isSelector(c.old)):
		return c.path + " -> a check on the tests: the go job", true
	case c.path == chartCheck && (c.old == "" || c.old == chartCheck):
		return c.path + " -> the chart's validation: the chart job runs it", true
	}
	return "", false
}

func besideRelease(c change) (string, bool) {
	if isDoc(c.path) && (c.old == "" || isDoc(c.old)) {
		return c.path + " -> documentation", true
	}
	if isOtherWorkflowChange(c) {
		return c.path + " -> a workflow: the lint job", true
	}
	return noE2E(c)
}

// withoutOtherWorkflows drops non-test workflow changes from rest, logging them, and
// reports whether nothing is left.
func withoutOtherWorkflows(rest []change, rows []string) ([]change, []string, bool) {
	kept := make([]change, 0, len(rest))
	workflow := false
	for _, c := range rest {
		if isOtherWorkflowChange(c) {
			rows = append(rows, c.path+" -> a workflow: the lint job")
			workflow = true
			continue
		}
		kept = append(kept, c)
	}
	return kept, rows, workflow && len(kept) == 0
}

// bump is an automatic release's own diff, wherever it is proven: an image bump's pull
// request into a release branch, tested on its merge ref, or a push to one whose
// net change since the last tag is the two files a release moves (hack/release decides). A
// moved variants.yaml entry selects that app's cell and groups; a moved platform.yaml pin
// is the platform scenarios and no cell at all; both are the union. An inert path is passed
// over: it ships nothing and no test reads it, so it neither widens a bump nor is one, and a
// diff of nothing else is a known answer rather than an empty one. A path outside the two
// files is every app, whatever the caller's own gate said: this is the selection's
// question, not that gate's.
func (s selector) bump(changed []change, base, head string) Verdict {
	v := s.bumpE2E(changed, base, head)
	v.Jobs = s.jobs(changed, base, head)
	return v
}

// bumpE2E is a bump's e2e verdict: what hack/release blesses is the chart, not a tree.
//
//nolint:gocognit // bump's own body, unchanged: the wrapper's name is what is new here
func (s selector) bumpE2E(changed []change, base, head string) Verdict {
	if len(changed) == 0 {
		return everything("the e2e runs, every app: no path changed")
	}
	var rows []string
	var kept []change
	for _, c := range changed {
		if releasefiles.Inert[c.path] && (c.old == "" || releasefiles.Inert[c.old]) {
			rows = append(rows, c.path+" -> inert: ignored")
			continue
		}
		if row, ok := besideRelease(c); ok {
			rows = append(rows, row)
			continue
		}
		kept = append(kept, c)
	}
	if len(kept) == 0 {
		rows = append(rows, "the e2e is skipped: no e2e runs what changed")
		return Verdict{Reason: strings.Join(rows, "\n")}
	}
	oldBox := changedOldBox(kept)
	want := map[string]bool{}
	platform := false
	for _, c := range kept {
		// A bump edits lines, and a file that moved is not a bump: it is not this rule's
		// to scope.
		if c.old != "" {
			return withOldBox(everything(c.old+" -> "+c.path+" -> a file moved: every app"), oldBox)
		}
		switch c.path {
		case variantsFile:
			names, err := s.catalogApps(head)
			if err != nil {
				return everything("the e2e runs, every app: " + err.Error())
			}
			f, ok := chartFileAt(variantsFile)
			if !ok {
				return withOldBox(everything(variantsFile+" -> no chart file rule: every app"), oldBox)
			}
			apps, lines, all := s.chartApps(f, base, head, names)
			rows = append(rows, lines...)
			if all {
				return withOldBox(everything(strings.Join(rows, "\n")), oldBox)
			}
			for _, app := range apps {
				want[app] = true
			}
		case platformFile:
			// A pin is a line in a file that stays: a structural edit -- keys added or
			// removed, an unparseable side, a delete -- is no bump this rule can scope.
			if !s.platformPinMove(c, base, head) {
				rows = append(rows, platformFile+" -> a structural edit: every app")
				return withOldBox(everything(strings.Join(rows, "\n")), oldBox)
			}
			platform = true
			rows = append(rows, platformFile+" -> the platform scenarios")
		default:
			rows = append(rows, c.path+" -> not a bump file: every app")
			return withOldBox(everything(strings.Join(rows, "\n")), oldBox)
		}
	}
	apps := sortedKeys(want)
	if len(apps) == 0 && !platform {
		rows = append(rows, "the e2e is skipped: no app entry or pin changed")
		return Verdict{Reason: strings.Join(rows, "\n"), OldBox: oldBox}
	}
	// No app's entry moved in a platform-only bump, so no cell can assert it: the pin is
	// what the platform scenarios install.
	if len(apps) == 0 {
		rows = append(rows, "selection: no app cell", "platform: runs")
		return Verdict{Run: true, Platform: true, OldBox: oldBox, Reason: strings.Join(rows, "\n")}
	}
	runs := "skipped"
	if platform {
		runs = "runs"
	}
	rows = append(rows, "selection: "+strings.Join(apps, " "), "platform: "+runs)
	return Verdict{Run: true, Apps: apps, Platform: platform, Cells: true, OldBox: oldBox, Reason: strings.Join(rows, "\n")}
}

// chartFileAt is the per-app rule for one path, if the selection reads it.
func chartFileAt(path string) (chartFile, bool) {
	for _, f := range chartFiles {
		if f.path == path {
			return f, true
		}
	}
	return chartFile{}, false
}

// pathApps is what one changed path selects, the lines the job logs, and whether the path
// is not on the allowlist at all -- which is every app.
func (s selector) pathApps(c change, base, head string, names map[string]bool) (apps []string, lines []string, all bool) {
	path := c.path
	if path == workloadsFile {
		return s.templateApps(c, base, head, names)
	}
	for _, f := range chartFiles {
		if f.path == path {
			return s.chartApps(f, base, head, names)
		}
	}
	if name, ok := underNamed(path, "hack/e2e/apps/", ".sh"); ok && names[name] {
		return []string{name}, []string{path + " -> " + name}, false
	}
	// A file named for its app in a shared package is that app's, its test beside it too.
	for _, dir := range []string{"internal/wiring/", "internal/apps/"} {
		if name, ok := appFile(path, dir); ok && names[name] {
			return []string{name}, []string{path + " -> " + name}, false
		}
	}
	if dir, ok := under(path, "internal/migrate/"); ok {
		if apps, ok := migrateDirs[dir]; ok {
			return apps, []string{path + " -> " + strings.Join(apps, " ")}, false
		}
		if names[dir] {
			return []string{dir}, []string{path + " -> " + dir}, false
		}
	}
	if dir, ok := under(path, "internal/"); ok {
		if apps, ok := confPackages[dir]; ok {
			return apps, []string{path + " -> " + strings.Join(apps, " ")}, false
		}
	}
	if path == rpcFilterFile || path == rpcFilterTestFile || strings.HasPrefix(path, rpcFilterDir) {
		return rpcFilterApps, []string{path + " -> " + strings.Join(rpcFilterApps, " ")}, false
	}
	return nil, []string{path + " -> not on the allowlist: every app"}, true
}

// isAPI reports whether a path is the dashboard API's own, which selects the fresh
// scenario and no app cell. Everything else on the API's surface -- main.go, the pod spec,
// a NetworkPolicy, the shared values -- is box's and the chart's, and stays shared.
func isAPI(path string) bool {
	switch path {
	case apiCommand, apiCommandTest, apiTemplate, apiValues:
		return true
	}
	if strings.HasPrefix(path, apiDir) {
		return true
	}
	version, ok := strings.CutPrefix(path, apiContractPrefix)
	if !ok {
		return false
	}
	version, ok = strings.CutSuffix(version, apiContractSuffix)
	return ok && version != "" && !strings.Contains(version, "/")
}

// chartApps is what a change inside one of the chart's per-app files touches: the apps
// whose entry differs, and every app when anything beside the entries does.
func (s selector) chartApps(f chartFile, base, head string, names map[string]bool) (apps []string, lines []string, all bool) {
	// A file that is only on one side is an add or a delete: there is no entry to
	// compare, and every app it named is a decision.
	before, err := s.read(base, f.path)
	if err != nil || before == nil {
		return nil, []string{f.path + " -> not in the base: every app"}, true
	}
	after, err := s.read(head, f.path)
	if err != nil || after == nil {
		return nil, []string{f.path + " -> not in the head: every app"}, true
	}
	oldDoc, err := parseChart(before)
	if err != nil {
		return nil, []string{f.path + " -> cannot be parsed in the base: every app"}, true
	}
	newDoc, err := parseChart(after)
	if err != nil {
		return nil, []string{f.path + " -> cannot be parsed in the head: every app"}, true
	}
	oldApps, oldRest, err := f.split(oldDoc)
	if err != nil {
		return nil, []string{f.path + " -> " + err.Error() + ": every app"}, true
	}
	newApps, newRest, err := f.split(newDoc)
	if err != nil {
		return nil, []string{f.path + " -> " + err.Error() + ": every app"}, true
	}
	if !reflect.DeepEqual(oldRest, newRest) {
		return nil, []string{f.path + " -> an entry outside the apps: every app"}, true
	}
	var changed []string
	for app := range oldApps {
		if !reflect.DeepEqual(oldApps[app], newApps[app]) {
			changed = append(changed, app)
		}
	}
	for app := range newApps {
		if _, ok := oldApps[app]; !ok {
			changed = append(changed, app)
		}
	}
	sort.Strings(changed)
	var selected []string
	seen := map[string]bool{}
	for _, app := range changed {
		if names[app] {
			if !seen[app] {
				seen[app] = true
				selected = append(selected, app)
			}
			line := f.path + " -> " + app
			if f.entry != "" {
				line += " (" + fmt.Sprintf(f.entry, app) + ")"
			}
			lines = append(lines, line)
			continue
		}
		mapped, ok := variantApps[app]
		if f.path != variantsFile || !ok {
			return nil, []string{f.path + " -> " + app + " is no catalog app: every app"}, true
		}
		for _, target := range mapped {
			if !names[target] {
				return nil, []string{f.path + " -> " + app + " maps to " + target + ", which is no catalog app: every app"}, true
			}
			if !seen[target] {
				seen[target] = true
				selected = append(selected, target)
			}
		}
		lines = append(lines, f.path+" -> "+app+" ("+strings.Join(mapped, " ")+")")
	}
	sort.Strings(selected)
	return selected, lines, false
}

// catalogApps is the apps the chart at rev declares: the only names a selection may hold,
// since a cell and a group are the catalog's.
func (s selector) catalogApps(rev string) (map[string]bool, error) {
	raw, err := s.read(rev, "charts/s5n/catalog.yaml")
	if err != nil {
		return nil, fmt.Errorf("cannot read the chart's catalog: %v", err)
	}
	if raw == nil {
		return nil, fmt.Errorf("the chart's catalog is not in %s", short(rev))
	}
	var doc struct {
		Apps map[string]any `yaml:"apps"`
	}
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("cannot parse the chart's catalog: %v", err)
	}
	if len(doc.Apps) == 0 {
		return nil, fmt.Errorf("the chart's catalog names no app")
	}
	names := make(map[string]bool, len(doc.Apps))
	for name := range doc.Apps {
		names[name] = true
	}
	return names, nil
}

// parseChart reads one of the chart's files as a document. JSON is YAML, so the schema
// file reads the same way.
func parseChart(raw []byte) (any, error) {
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	return doc, nil
}

// entriesAt is a chart file whose per-app entries are the map at path, with everything
// beside them as the rest.
func entriesAt(path ...string) func(any) (map[string]any, any, error) {
	return func(doc any) (map[string]any, any, error) {
		entries, ok := at(doc, path...).(map[string]any)
		if !ok {
			return nil, nil, fmt.Errorf("no %s mapping", strings.Join(path, "."))
		}
		return entries, without(doc, path...), nil
	}
}

// entireDoc is a file that is nothing but the per-app entries.
func entireDoc(doc any) (map[string]any, any, error) {
	entries, ok := doc.(map[string]any)
	if !ok {
		return nil, nil, fmt.Errorf("not a mapping")
	}
	return entries, nil, nil
}

// at walks a decoded document to the map at path.
func at(doc any, path ...string) any {
	for _, key := range path {
		m, ok := doc.(map[string]any)
		if !ok {
			return nil
		}
		doc = m[key]
	}
	return doc
}

// without is doc with the mapping at path removed, copying the maps along the way so the
// caller's document still holds it.
func without(doc any, path ...string) any {
	m, ok := doc.(map[string]any)
	if !ok || len(path) == 0 {
		return doc
	}
	out := make(map[string]any, len(m))
	for k, v := range m {
		out[k] = v
	}
	if len(path) == 1 {
		delete(out, path[0])
		return out
	}
	out[path[0]] = without(m[path[0]], path[1:]...)
	return out
}

// underNamed is the single-segment name between a directory and a suffix:
// hack/e2e/apps/sonarr.sh names sonarr. A deeper path names no app.
func underNamed(path, dir, suffix string) (string, bool) {
	rest, ok := strings.CutPrefix(path, dir)
	if !ok || !strings.HasSuffix(rest, suffix) {
		return "", false
	}
	name := strings.TrimSuffix(rest, suffix)
	if name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return name, true
}

// appFile is the app a Go file directly under dir is named for, with or without its
// _test suffix: internal/apps/sabnzbd_test.go names sabnzbd.
func appFile(path, dir string) (string, bool) {
	name, ok := underNamed(path, dir, ".go")
	if !ok {
		return "", false
	}
	if base, isTest := strings.CutSuffix(name, "_test"); isTest {
		name = base
	}
	return name, name != ""
}

// under is the first directory under a prefix, for a path inside it.
func under(path, prefix string) (string, bool) {
	rest, ok := strings.CutPrefix(path, prefix)
	if !ok {
		return "", false
	}
	dir, _, found := strings.Cut(rest, "/")
	if !found || dir == "" {
		return "", false
	}
	return dir, true
}

// sortedKeys is a set's members, for a log line that reads the same twice.
func sortedKeys(set map[string]bool) []string {
	keys := make([]string, 0, len(set))
	for k := range set {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}
