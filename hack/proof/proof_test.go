package main

import (
	"slices"
	"strings"
	"testing"
)

const repo = "../.."

var checkout = newTree(repo)

func problems(t *testing.T, m proofMap) []string {
	t.Helper()
	bad, err := m.check(checkout)
	if err != nil {
		t.Fatal(err)
	}
	return bad
}

func loadMap(t *testing.T) proofMap {
	t.Helper()
	m, err := load(repo)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestEveryCommandAndScenarioIsOnTheMap(t *testing.T) {
	for _, b := range problems(t, loadMap(t)) {
		t.Errorf("%s: %s", mapFile, b)
	}
}

func TestTheMapCannotClaimWhatNothingProves(t *testing.T) {
	drop := func(m *proofMap, command string) {
		m.Rows = slices.DeleteFunc(m.Rows, func(r row) bool {
			return slices.ContainsFunc(r.Run, func(run string) bool {
				c, _ := splitRun(run)
				return c == command
			})
		})
	}
	add := func(r row) func(*proofMap) {
		return func(m *proofMap) { m.Rows = append(m.Rows, r) }
	}
	for _, tc := range []struct {
		name   string
		change func(*proofMap)
		want   string
	}{
		{"a command on no row", func(m *proofMap) { drop(m, "pin") }, "no row runs `box pin`"},
		{"a flag on no row", func(m *proofMap) { drop(m, "logs") }, "no row runs `box logs --follow`"},
		{"a command box doesn't have", add(row{Do: "x", Run: []string{"backup"}, Gap: "x"}), "`box backup` is on no help screen"},
		{"a flag box doesn't have", add(row{Do: "x", Run: []string{"pin --forever"}, Gap: "x"}), "`box pin --forever` is on no help screen"},
		{"a step that's gone", add(row{Do: "x", Run: []string{"update"}, E2E: map[string]string{"update": "no such step"}}), `logs no step with "no such step"`},
		{"a Go test that's gone", add(row{Do: "x", Run: []string{"pin"}, Unit: []string{"cmd/box TestNoSuchThing"}}), `no Go test "cmd/box TestNoSuchThing"`},
		{"a command the scenario never runs", add(row{Do: "x", Run: []string{"unpin"}, E2E: map[string]string{"update": "box shell: mkbrr"}}), "never runs `box unpin`"},
		{"a flag the scenario never passes", add(row{Do: "x", Run: []string{"update --retry"}, E2E: map[string]string{"update": "box shell: mkbrr"}}), "with --retry"},
		{"a row with no proof and no gap", add(row{Do: "x", Run: []string{"pin"}}), "say what is missing in `gap`"},
		{"a scenario off the map", func(m *proofMap) { delete(m.Scenarios, "jellyfin") }, "hack/e2e/scenarios/jellyfin.sh is under no name"},
		{"a scenario on no row", func(m *proofMap) {
			for _, r := range m.Rows {
				delete(r.E2E, "jellyfin")
			}
		}, "no row names the scenario jellyfin"},
		{"a scenario CI doesn't run", func(m *proofMap) {
			m.Scenarios["later"] = scenario{Script: "hack/e2e/scenarios/fresh.sh", Real: "cluster in CI"}
		}, "scenario later: .github/workflows/test.yaml does not run"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := loadMap(t)
			tc.change(&m)
			bad := problems(t, m)
			if !slices.ContainsFunc(bad, func(b string) bool { return strings.Contains(b, tc.want) }) {
				t.Errorf("no problem says %q:\n%s", tc.want, strings.Join(bad, "\n"))
			}
		})
	}
}
