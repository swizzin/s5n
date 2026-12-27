package main

import (
	"encoding/json"
	"sort"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
)

func loadCatalog(t *testing.T) *catalog.Catalog {
	t.Helper()
	cat, err := catalog.Load("../../" + chartsDir)
	if err != nil {
		t.Fatalf("load the chart's catalog: %v", err)
	}
	return cat
}

func loadGroups(t *testing.T) []Group {
	t.Helper()
	groups, err := LoadGroups("../../" + groupsPath)
	if err != nil {
		t.Fatalf("load the groups: %v", err)
	}
	return groups
}

// TestEveryCatalogEdgeIsInAGroup: the invariant the split rests on. A `calls:` entry
// the catalog gains and no group runs with both ends is a call the NetworkPolicy
// admits and no test ever makes, so it fails here until a group carries the pair.
func TestEveryCatalogEdgeIsInAGroup(t *testing.T) {
	cat := loadCatalog(t)
	groups := loadGroups(t)
	for _, caller := range cat.Apps() {
		for _, callee := range caller.Calls {
			var carriers []string
			for _, g := range groups {
				if hasApp(g, caller.Name) && hasApp(g, callee) {
					carriers = append(carriers, g.Name)
				}
			}
			if len(carriers) == 0 {
				t.Errorf("%s calls %s, and no group runs both: add one of them to a group, or the pair to a new one", caller.Name, callee)
			}
		}
	}
}

// TestEveryGroupAppIsACatalogApp: a group names apps the chart has. A typo would
// otherwise be a value the e2e sets and no manifest answers.
func TestEveryGroupAppIsACatalogApp(t *testing.T) {
	cat := loadCatalog(t)
	for _, g := range loadGroups(t) {
		for _, app := range g.Apps {
			if _, ok := cat.App(app); !ok {
				t.Errorf("group %s names %q, which is not a catalog app", g.Name, app)
			}
		}
	}
}

// TestAnExplainedEdgeNamesAGroupAndItsApps: a per-group reason is for an edge that
// group really runs, so a reason left behind by a moved app fails here.
func TestAnExplainedEdgeNamesAGroupAndItsApps(t *testing.T) {
	cat := loadCatalog(t)
	groups := map[string]bool{}
	for _, g := range loadGroups(t) {
		groups[g.Name] = true
	}
	for key, why := range unwrittenIn {
		if !groups[key[0]] {
			t.Errorf("unwrittenIn names group %q, which is not a group", key[0])
			continue
		}
		g := groupNamed(t, key[0])
		app, ok := cat.App(key[1])
		if !ok || !hasApp(g, key[1]) || !hasApp(g, key[2]) {
			t.Errorf("group %s: the reason for %s -> %s names an app it does not run", g.Name, key[1], key[2])
			continue
		}
		if !contains(app.Calls, key[2]) {
			t.Errorf("group %s: %s -> %s is not a catalog call", g.Name, key[1], key[2])
		}
		if why == "" {
			t.Errorf("group %s: %s -> %s has no reason", g.Name, key[1], key[2])
		}
	}
}

// groupNamed is one group by name, for a test that starts from a reason.
func groupNamed(t *testing.T, name string) Group {
	t.Helper()
	for _, g := range loadGroups(t) {
		if g.Name == name {
			return g
		}
	}
	t.Fatalf("no group named %q", name)
	return Group{}
}

// contains reports whether a list holds a name.
func contains(list []string, name string) bool {
	for _, item := range list {
		if item == name {
			return true
		}
	}
	return false
}

// TestTheGroupsAreTheDecidedFour: the four stacks the design draws, one of them the
// migration group. A rename or a fifth group is a decision, not a refactor.
func TestTheGroupsAreTheDecidedFour(t *testing.T) {
	groups := loadGroups(t)
	var names, migrations []string
	for _, g := range groups {
		names = append(names, g.Name)
		if g.Migrate {
			migrations = append(migrations, g.Name)
		}
	}
	sort.Strings(names)
	want := []string{"cross-app", "media", "torrent", "usenet"}
	if strings.Join(names, " ") != strings.Join(want, " ") {
		t.Errorf("the groups are %v, want %v", names, want)
	}
	if len(migrations) != 1 || migrations[0] != "cross-app" {
		t.Errorf("the migration groups are %v, want the cross-app one alone", migrations)
	}
}

// TestAGroupRunsEachAppOnce: a duplicate is a release that renders the same app
// twice, which the chart accepts and the e2e would not notice.
func TestAGroupRunsEachAppOnce(t *testing.T) {
	for _, g := range loadGroups(t) {
		if len(g.Apps) < 2 {
			t.Errorf("group %s runs %d apps, and a group is a stack", g.Name, len(g.Apps))
		}
		seen := map[string]bool{}
		for _, app := range g.Apps {
			if seen[app] {
				t.Errorf("group %s runs %s twice", g.Name, app)
			}
			seen[app] = true
		}
		if g.Timeout <= 0 {
			t.Errorf("group %s names no timeout in minutes", g.Name)
		}
	}
}

// TestEveryEdgeInsideAGroupIsWrittenOrExplained: every catalog edge a group runs is
// either a receipt row the wiring Job writes -- which is what the group asserts -- or
// one of the pairs unwritten names with the reason. A new `calls:` entry therefore
// arrives with a decision about the row, not a silent gap.
func TestEveryEdgeInsideAGroupIsWrittenOrExplained(t *testing.T) {
	cat := loadCatalog(t)
	explained := map[[2]string]bool{}
	for _, entry := range unwritten {
		for _, pair := range entry.pairs {
			explained[pair] = true
		}
	}
	for _, g := range loadGroups(t) {
		for _, caller := range cat.Apps() {
			if !hasApp(g, caller.Name) {
				continue
			}
			for _, callee := range caller.Calls {
				if !hasApp(g, callee) {
					continue
				}
				rows := receiptRows(g, caller.Name, callee)
				pair := [2]string{caller.Name, callee}
				_, inGroup := unwrittenIn[[3]string{g.Name, caller.Name, callee}]
				switch {
				case len(rows) > 0 && (explained[pair] || inGroup):
					t.Errorf("group %s: %s -> %s is both a receipt row (%v) and one of unwritten", g.Name, caller.Name, callee, rows)
				case len(rows) == 0 && !explained[pair] && !inGroup:
					t.Errorf("group %s runs %s -> %s and the Job writes no row for it: give it one in receiptRows, or say why in unwritten", g.Name, caller.Name, callee)
				}
			}
		}
	}
}

// TestAReceiptRowNamesAnAppInTheGroup: every row begins with the app it belongs to,
// so a typo'd step name -- which the group job would then assert against a receipt
// that never has it -- fails here instead.
func TestAReceiptRowNamesAnAppInTheGroup(t *testing.T) {
	cat := loadCatalog(t)
	for _, g := range loadGroups(t) {
		for _, caller := range cat.Apps() {
			if !hasApp(g, caller.Name) {
				continue
			}
			for _, callee := range caller.Calls {
				if !hasApp(g, callee) {
					continue
				}
				for _, row := range receiptRows(g, caller.Name, callee) {
					// qui's and autobrr's rows are the caller's; an Arr's client row
					// is named after the Arr; a pair like PBH's downloader or
					// Jellyfin's login is named after the callee.
					for _, alternative := range strings.Split(row, "|") {
						app, _, ok := strings.Cut(alternative, "/")
						if !ok || !hasApp(g, app) {
							t.Errorf("%s -> %s: row %q does not begin with an app the group runs", caller.Name, callee, alternative)
						}
					}
				}
			}
		}
	}
}

// TestMatrixIsJSONForWorkflow: the output is the object `fromJSON` hands to
// strategy.matrix, with every entry naming its group, its apps and its timeout.
func TestMatrixIsJSONForWorkflow(t *testing.T) {
	cat := loadCatalog(t)
	groups := loadGroups(t)
	raw, err := json.Marshal(Matrix{Include: Rows(cat, groups)})
	if err != nil {
		t.Fatalf("marshal the matrix: %v", err)
	}
	var read struct {
		Include []struct {
			Group    string `json:"group"`
			Apps     string `json:"apps"`
			Timeout  int    `json:"timeout"`
			Migrate  bool   `json:"migrate"`
			Receipts string `json:"receipts"`
		} `json:"include"`
	}
	if err := json.Unmarshal(raw, &read); err != nil {
		t.Fatalf("unmarshal the matrix: %v", err)
	}
	if len(read.Include) != len(groups) {
		t.Fatalf("parsed %d entries, want %d", len(read.Include), len(groups))
	}
	for i, entry := range read.Include {
		if entry.Group != groups[i].Name {
			t.Errorf("entry %d is %q, want %q", i, entry.Group, groups[i].Name)
		}
		if entry.Apps == "" || entry.Timeout <= 0 {
			t.Errorf("%s: apps %q, timeout %d", entry.Group, entry.Apps, entry.Timeout)
		}
		if entry.Receipts == "" {
			// Only the media group's Plex rows are pending, never absent: every group
			// writes at least one row per edge it runs.
			t.Errorf("%s: no receipt rows", entry.Group)
		}
	}
}

// TestASelectionRunsTheGroupsThatHoldItsApps: a change to one app proves every stack that
// wires it and no other, in the file's order; the receipt rows stay the group's own.
func TestASelectionRunsTheGroupsThatHoldItsApps(t *testing.T) {
	cat := loadCatalog(t)
	groups := loadGroups(t)
	for _, tc := range []struct {
		apps string
		want string
	}{
		// Every group runs sonarr: a client, the usenet indexers and the media servers
		// each prove an edge to it.
		{"sonarr", "torrent usenet media cross-app"},
		{"plex", "media"},
		{"sabnzbd", "usenet"},
		// Navidrome is in no group: its cell is the whole of what proves it, and the
		// matrix still holds the one row that names none.
		{"navidrome", "none"},
	} {
		out := Selection(cat, groups, strings.Fields(tc.apps))
		var got []string
		for _, row := range out.Include {
			got = append(got, row.Group)
		}
		if strings.Join(got, " ") != tc.want {
			t.Errorf("a selection of %s printed groups %q, want %q", tc.apps, strings.Join(got, " "), tc.want)
		}
	}
}

// TestNoSelectionIsEveryGroup: an empty -apps is a push to main, which runs everything.
func TestNoSelectionIsEveryGroup(t *testing.T) {
	cat := loadCatalog(t)
	groups := loadGroups(t)
	out := Selection(cat, groups, nil)
	if len(out.Include) != len(groups) {
		t.Fatalf("no selection printed %d rows, want all %d groups", len(out.Include), len(groups))
	}
	for _, row := range out.Include {
		if row.Receipts == "" || row.Apps == "" || row.Timeout <= 0 {
			t.Errorf("row %+v lost what the catalog gives it", row)
		}
	}
}

// TestNoGroupIsANamedRow: `strategy.matrix` may not be empty, so a selection in no group
// prints the one row the workflow's scenario step skips by name.
func TestNoGroupIsANamedRow(t *testing.T) {
	out := Selection(loadCatalog(t), loadGroups(t), []string{"navidrome"})
	if len(out.Include) != 1 || out.Include[0].Group != noGroup {
		t.Fatalf("a selection in no group printed %+v, want the %q row", out.Include, noGroup)
	}
	if got := out.Include[0].Timeout; got < 5 {
		t.Errorf("the %q row's timeout is %dm, and its job's setup alone can take over one", noGroup, got)
	}
}
