package main

import (
	"fmt"
	"strings"
)

// Verdict is what a change runs: whether the e2e runs at all, which apps and which
// e2e-box scenarios it proves when it is scoped to some, and the lines the job logs
// either way -- one per changed path, then the selection and whether the platform runs.
type Verdict struct {
	// Run is whether the e2e runs at all.
	Run bool
	// All is whether it runs every app and the platform scenarios, which is what a path
	// outside the allowlist selects.
	All bool
	// Apps are the catalog apps a scoped run proves, sorted; empty when All.
	Apps []string
	// Platform is whether the platform runs, which All implies: e2e-box, in the
	// scenarios Scenarios names or in every one, and e2e-k0s. A bump of a platform pin
	// runs them and no app cell.
	Platform bool
	// Scenarios are the e2e-box scenarios a scoped run proves, in the order the
	// workflow lists them; empty is every scenario. e2e-k0s runs only when it is empty:
	// it installs a host, which no one scenario's diff speaks for.
	Scenarios []string
	// Cells is whether the app cells and the wiring groups run, which All implies. It is
	// false for a platform-only bump -- no app's entry moved, so nothing a cell asserts is
	// what that change moved -- and for a skipped run.
	Cells bool
	// Jobs are the cheap jobs -- go, lint, shellcheck, chart and the release rehearsal --
	// that this change can reach.
	Jobs Jobs
	// OldBox is whether e2e-k0s's old-box leg runs: the update and stone code, the
	// floor hook and chart annotations it reads, and the leg's own files. Always
	// selected on a release cut into main by the workflow's own push condition.
	OldBox bool
	// Reason is the log: what each path selected, and the selection.
	Reason string
}

// Jobs is which of CI's cheap jobs a diff can reach: go (build, vet, test, tidiness), lint,
// shellcheck (every script hack/shell-files names), chart (helm lint and kubeconform) and
// the release rehearsal (the release scripts on this tree). Each runs unless its output is
// exactly false, so a verdict that cannot tell runs all five.
type Jobs struct {
	Go, Lint, Shellcheck, Chart, Rehearsal bool
}

// allJobs is every job, for a change that may reach anything and for every way of not
// knowing: a skipped job is an assertion not held.
func allJobs() Jobs {
	return Jobs{Go: true, Lint: true, Shellcheck: true, Chart: true, Rehearsal: true}
}

// everything is the verdict for a change that may touch anything: every app's cell and
// group, the platform scenarios, every cheap job and the old-box leg. Every way of not
// knowing answers this.
func everything(reason string) Verdict {
	return Verdict{Run: true, All: true, Platform: true, Cells: true, OldBox: true, Jobs: allJobs(), Reason: reason}
}

// withOldBox is everything except the old-box selection, which is only the paths that
// select it: a path on no allowlist rule is a known path, not an unknown one.
func withOldBox(v Verdict, oldBox bool) Verdict {
	v.OldBox = oldBox
	return v
}

// A change is one path the push touched: the status letter (M, A, D, R, C), where it is now,
// and where it came from for a rename or copy.
type change struct {
	status byte
	old    string
	path   string
}

// isDoc reports whether a path is documentation: a path ending in .md anywhere, any path
// under docs/, or any path under site/ (the website, which docs.yaml builds on its own).
// Nothing reads any of them at test or e2e time, so such a change cannot alter what an
// e2e asserts.
// isSelector is hack/changes and hack/proof: no e2e runs either -- box, the chart and the
// e2e scripts never call them -- so their proof is their own tests, which the go job runs,
// and a change to them alone asks the e2e nothing.
func isSelector(path string) bool {
	return strings.HasPrefix(path, "hack/changes/") || strings.HasPrefix(path, "hack/proof/")
}

// chartCheck is the chart's own validation script. The chart job runs it and the release
// rehearsal copies it; no e2e calls it, so a change to it asks those two jobs and no app.
const chartCheck = "hack/validate-chart.sh"

// boxHelpFile and boxHelpDir are box's help text: its pages and their golden files. The go
// job's TestHelpScreens proves them and no e2e asserts them.
const (
	boxHelpFile = "cmd/box/help.go"
	boxHelpDir  = "cmd/box/testdata/help/"
)

func isBoxHelp(path string) bool {
	return path == boxHelpFile || strings.HasPrefix(path, boxHelpDir)
}

// isBoxHelpChange reads both sides of a rename, as isTestFileChange does: a file moved out
// of or into box's help text is not a help-only change.
func isBoxHelpChange(c change) bool {
	return isBoxHelp(c.path) && (c.old == "" || isBoxHelp(c.old))
}

// isGoTest reports whether path is a Go test file an e2e never builds, except under
// testdata/, which non-test code can embed and so stays on the allowlist's rules.
func isGoTest(path string) bool {
	return strings.HasSuffix(path, "_test.go") && !inTestdata(path)
}

func inTestdata(path string) bool {
	for _, part := range strings.Split(path, "/") {
		if part == "testdata" {
			return true
		}
	}
	return false
}

// testWorkflow defines the e2e; every other workflow is the linter's alone.
const testWorkflow = ".github/workflows/test.yaml"

func isOtherWorkflow(path string) bool {
	return workflowPath(path) && path != testWorkflow
}

// isTestFileChange and isOtherWorkflowChange read both sides of a rename, as isDoc does:
// code renamed to a test file, or test.yaml renamed away, is still a change to code.
func isTestFileChange(c change) bool {
	return isGoTest(c.path) && (c.old == "" || isGoTest(c.old))
}

func isOtherWorkflowChange(c change) bool {
	return isOtherWorkflow(c.path) && (c.old == "" || isOtherWorkflow(c.old))
}

func isDoc(path string) bool {
	return strings.HasSuffix(path, ".md") || strings.HasPrefix(path, "docs/") ||
		strings.HasPrefix(path, "site/")
}

// parseNameStatus reads `git diff --name-status -z`: STATUS and path per change, with the
// status carrying git's similarity score for a rename or copy.
func parseNameStatus(out string) ([]change, error) {
	fields := strings.Split(out, "\x00")
	var changed []change
	for i := 0; i < len(fields); {
		status := fields[i]
		if status == "" { // the trailing NUL, and nothing else can be empty
			i++
			continue
		}
		i++
		if i >= len(fields) {
			return nil, fmt.Errorf("unterminated status %q in git diff", status)
		}
		switch status[0] {
		case 'R', 'C':
			if i+1 >= len(fields) {
				return nil, fmt.Errorf("unterminated rename %q in git diff", status)
			}
			changed = append(changed, change{status: status[0], old: fields[i], path: fields[i+1]})
			i += 2
		default:
			changed = append(changed, change{status: status[0], path: fields[i]})
			i++
		}
	}
	return changed, nil
}
