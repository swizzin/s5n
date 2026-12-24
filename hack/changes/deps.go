package main

import (
	"fmt"
	"reflect"
	"sort"
	"strings"

	"github.com/swizzin/s5n/hack/internal/releasefiles"
	"go.yaml.in/yaml/v3"
)

// The paths a dependency update moves change what a build downloads and what a toolchain
// compiles with, never what an e2e asserts, so main runs no e2e for one (her ruling,
// Dec 11). docs/architecture.md, "CI and acceptance", has why main is still the gate.

// depFiles are Go module updates': go mod tidy writes them, and nothing an e2e runs is
// asserted by them. The docs site's manifest is under site/, which decide passes over as
// unshipped (releasefiles.Unshipped), and Renovate's config is releasefiles.Inert.
var depFiles = map[string]bool{"go.mod": true, "go.sum": true}

// depPass is the dependency scan over a diff: each path's kind, the line the log carries
// for it, whether every path is one, and whether one of them moved a platform pin.
func (s selector) depPass(changed []change, base, head string) (kinds []depKind, lines []string, all, pins bool) {
	kinds = make([]depKind, len(changed))
	lines = make([]string, len(changed))
	all = true
	for i, c := range changed {
		kinds[i], lines[i] = s.dependency(c, base, head)
		all = all && kinds[i] != notDep
		pins = pins || kinds[i] == depPlatform
	}
	return kinds, lines, all, pins
}

// dependencyVerdict is what a diff of dependency updates alone runs: nothing, or the
// platform scenarios alone when a pin moved, since a pin is what those install.
func dependencyVerdict(rows, lines []string, pins bool) Verdict {
	rows = append(rows, lines...)
	if pins {
		return platformOnly(rows)
	}
	rows = append(rows, "the e2e is skipped: every changed path is a dependency update")
	return Verdict{Reason: strings.Join(rows, "\n")}
}

// platformOnly is the verdict for a pin and no app selected: the platform scenarios run and
// no app cell does.
func platformOnly(rows []string) Verdict {
	rows = append(rows, "selection: no app cell", "platform: runs")
	return Verdict{Run: true, Platform: true, Reason: strings.Join(rows, "\n")}
}

// besideDeps drops the paths that are a dependency update's or a pin's, logging their
// lines: beside a path that is not one, neither widens nor scopes the run by itself.
func besideDeps(changed []change, kinds []depKind, lines []string, rows []string) ([]change, []string) {
	var rest []change
	for i, c := range changed {
		if kinds[i] != notDep {
			rows = append(rows, lines[i])
			continue
		}
		rest = append(rest, c)
	}
	return rest, rows
}

// depKind is what one changed path is to a dependency update: passed over, the platform
// pins (which nothing but the platform scenarios prove), or not one at all.
type depKind int

const (
	notDep depKind = iota
	depOnly
	depPlatform
)

// dependency is one path's place in a dependency update, and the line the log carries for
// it. A rename, a structural platform edit and a workflow whose diff moves anything but a
// pin are not one, and are selected as they are today.
func (s selector) dependency(c change, base, head string) (depKind, string) {
	if c.old != "" {
		return notDep, ""
	}
	switch {
	case depFiles[c.path]:
		return depOnly, c.path + " -> a dependency update"
	case releasefiles.Inert[c.path]:
		return depOnly, c.path + " -> inert: ignored"
	case c.path == releasefiles.Platform:
		if !s.platformPinMove(c, base, head) {
			return notDep, ""
		}
		return depPlatform, c.path + " -> the platform scenarios"
	case workflowPath(c.path) && c.status == 'M' && s.patch != nil:
		// The lines are the rule, not the file name: a step added beside a moved pin
		// changes what CI does, and a pin is only a pin because of what moved.
		raw, err := s.patch(base, head, c.path)
		if err != nil {
			return notDep, ""
		}
		if !workflowPin(raw) {
			return notDep, ""
		}
		return depOnly, c.path + " -> a workflow pin"
	}
	return notDep, ""
}

// jobs is which cheap jobs a diff can reach, by the same paths: go's module files, Go test
// files and box's help text need the build and the linter, the chart's two release files
// need the chart validation and the rehearsal, that validation's own script needs those two
// and shellcheck, a non-pin workflow outside test.yaml needs lint, a pin and Renovate's
// config need none (golangci-lint's version needs lint), and a path on no rule needs all
// five. The union of the rows: a module bump beside a pin runs go, lint, chart and the
// rehearsal.
func (s selector) jobs(changed []change, base, head string) Jobs {
	if len(changed) == 0 {
		return allJobs() // an empty diff is no evidence to skip on
	}
	var jobs Jobs
	chart := false
	for _, c := range changed {
		switch {
		case isTestFileChange(c):
			jobs.Go, jobs.Lint = true, true
		case isBoxHelpChange(c):
			jobs.Go, jobs.Lint = true, true // TestHelpScreens, and the linter over it
		case strings.HasPrefix(c.path, "site/") && (c.old == "" || strings.HasPrefix(c.old, "site/")):
			// The docs site, which docs.yaml builds on its own and path-filters: the
			// website's manifest is all a Renovate PR there touches.
		case depFiles[c.path] && c.old == "":
			jobs.Go, jobs.Lint = true, true
		case isSelector(c.path) && (c.old == "" || isSelector(c.old)):
			jobs.Go, jobs.Lint = true, true // its own tests, and the linter over them
		case (c.path == releasefiles.Variants || c.path == releasefiles.Platform) && c.old == "":
			chart = true
		case c.path == chartCheck && c.old == "":
			chart, jobs.Shellcheck = true, true // the script both run, and the linter over it
		case releasefiles.Inert[c.path] && c.old == "":
			// Renovate reads its config; nothing ships it and no job reads it.
		case isOtherWorkflowChange(c):
			if !s.addNonTestWorkflowJobs(&jobs, c, base, head) {
				return allJobs()
			}
		case workflowPath(c.path) && c.status == 'M' && s.patch != nil:
			raw, err := s.patch(base, head, c.path)
			if err != nil {
				return allJobs()
			}
			keys, ok := workflowPinKeys(raw)
			if !ok {
				return allJobs()
			}
			// The one literal `version:` in the workflows is golangci-lint's: a new
			// linter release can fail the tree, and only the lint job finds out.
			if keys["version"] {
				jobs.Lint = true
			}
		default:
			return allJobs()
		}
	}
	if chart {
		jobs.Chart, jobs.Rehearsal = true, true
	}
	return jobs
}

// platformPinMove reports whether platform.yaml is only pin moves: a modification in place
// whose two sides are flat mappings with the same keys and some value changed. Anything
// else -- added or removed keys, a nested value, an unparseable side, a delete -- is structural.
func (s selector) platformPinMove(c change, base, head string) bool {
	if c.status != 'M' {
		return false
	}
	before, err := s.read(base, platformFile)
	if err != nil || before == nil {
		return false
	}
	after, err := s.read(head, platformFile)
	if err != nil || after == nil {
		return false
	}
	oldPins, err := platformPins(before)
	if err != nil {
		return false
	}
	newPins, err := platformPins(after)
	if err != nil || len(oldPins) != len(newPins) {
		return false
	}
	changed := false
	for key, oldValue := range oldPins {
		newValue, ok := newPins[key]
		if !ok {
			return false
		}
		if !reflect.DeepEqual(oldValue, newValue) {
			changed = true
		}
	}
	return changed
}

// platformPins decodes one side of platform.yaml as the flat mapping of scalar pins it is.
func platformPins(raw []byte) (map[string]any, error) {
	var doc any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, err
	}
	pins, ok := doc.(map[string]any)
	if !ok || len(pins) == 0 {
		return nil, fmt.Errorf("not a mapping")
	}
	for _, value := range pins {
		switch value.(type) {
		case map[string]any, []any:
			return nil, fmt.Errorf("not a flat mapping")
		}
	}
	return pins, nil
}

// addNonTestWorkflowJobs is what one non-test workflow change adds: Renovate's pin bump
// keeps its line, any other workflow change runs the lint job. False means the diff could
// not be read and every job runs.
func (s selector) addNonTestWorkflowJobs(jobs *Jobs, c change, base, head string) bool {
	if c.status != 'M' || s.patch == nil {
		jobs.Lint = true
		return true
	}
	raw, err := s.patch(base, head, c.path)
	if err != nil {
		return false
	}
	keys, ok := workflowPinKeys(raw)
	if !ok {
		jobs.Lint = true
		return true
	}
	// The one literal `version:` in the workflows is golangci-lint's: a new linter
	// release can fail the tree, and only the lint job finds out.
	if keys["version"] {
		jobs.Lint = true
	}
	return true
}

// workflowPath is a workflow file: one file directly under .github/workflows/.
func workflowPath(path string) bool {
	rest, ok := strings.CutPrefix(path, ".github/workflows/")
	if !ok || rest == "" || strings.Contains(rest, "/") {
		return false
	}
	return strings.HasSuffix(rest, ".yaml") || strings.HasSuffix(rest, ".yml")
}

// workflowPin reads one workflow file's -U0 diff: every line it removes and every line it
// adds is `uses: owner/repo@ref`, a `node-version:`/`go-version:` value or a literal `version:`, and the two sides
// pair up by action or key. A step, an `if:`, a run block or an added pin is a change to CI.
func workflowPin(diff []byte) bool {
	_, ok := workflowPinKeys(diff)
	return ok
}

// workflowPinKeys is workflowPin with the keys the moved pins hold.
func workflowPinKeys(diff []byte) (map[string]bool, bool) {
	var removed, added []string
	inHunk := false
	for _, line := range strings.Split(string(diff), "\n") {
		if strings.HasPrefix(line, "@@") {
			inHunk = true
			continue
		}
		if !inHunk || strings.HasPrefix(line, "\\") {
			continue // the file's headers, and "\ No newline at end of file"
		}
		if line == "" || (line[0] != '-' && line[0] != '+') {
			continue
		}
		key, ok := pinKey(line[1:])
		if !ok {
			return nil, false
		}
		if line[0] == '-' {
			removed = append(removed, key)
		} else {
			added = append(added, key)
		}
	}
	if len(removed) == 0 || len(added) == 0 {
		return nil, false // a pin added or removed on its own is a change to the workflow
	}
	if !sameKeys(removed, added) {
		return nil, false
	}
	keys := make(map[string]bool, len(added))
	for _, k := range added {
		keys[k] = true
	}
	return keys, true
}

// pinKey is what one changed line pins: a `uses:` line pins an action (the ref after @ is
// what moved), and a toolchain line pins a version by its key. A step's own list dash is
// YAML, not the diff's marker, which the caller has taken.
func pinKey(line string) (string, bool) {
	line = strings.TrimSpace(strings.TrimPrefix(strings.TrimSpace(line), "- "))
	if rest, ok := strings.CutPrefix(line, "uses:"); ok {
		rest = strings.TrimSpace(rest)
		if i := strings.Index(rest, " #"); i >= 0 {
			rest = strings.TrimSpace(rest[:i])
		}
		name, ref, ok := strings.Cut(rest, "@")
		if !ok || name == "" || ref == "" {
			return "", false
		}
		return "uses:" + name, true
	}
	for _, key := range []string{"node-version:", "go-version:"} {
		if strings.HasPrefix(line, key) {
			return strings.TrimSuffix(key, ":"), true
		}
	}
	// An action's own tool version, golangci-lint-action's `version: v2.15.0`, is a pin
	// only as a literal: a `version:` that reads an expression is a job output or an env
	// value, and moving that is wiring.
	if rest, ok := strings.CutPrefix(line, "version:"); ok {
		rest = strings.TrimSpace(rest)
		if rest != "" && !strings.Contains(rest, "${{") {
			return "version", true
		}
	}
	return "", false
}

// sameKeys: the two sides pair up when they hold the same keys, so a pin swapped for
// another action's is not a moved pin.
func sameKeys(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	x := append([]string(nil), a...)
	y := append([]string(nil), b...)
	sort.Strings(x)
	sort.Strings(y)
	for i := range x {
		if x[i] != y[i] {
			return false
		}
	}
	return true
}
