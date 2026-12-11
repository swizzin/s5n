package main

import (
	"fmt"
	"strings"
)

// Verdict is what a change runs: whether the e2e runs at all, which apps it proves when
// it is scoped to some, and the lines the job logs either way -- one per changed path,
// then the selection and whether the platform scenarios run.
type Verdict struct {
	// Run is whether the e2e runs at all.
	Run bool
	// All is whether it runs every app and the platform scenarios, which is what a path
	// outside the allowlist selects.
	All bool
	// Apps are the catalog apps a scoped run proves, sorted; empty when All.
	Apps []string
	// Platform is whether the platform scenarios (e2e-kind, e2e-box, e2e-k0s) run, which
	// All implies. A bump of a platform pin runs them and no app cell.
	Platform bool
	// Cells is whether the app cells and the wiring groups run, which All implies. It is
	// false for a platform-only bump -- no app's entry moved, so nothing a cell asserts is
	// what that change moved -- and for a skipped run.
	Cells bool
	// Jobs are the cheap jobs -- go, lint, shellcheck, chart and the release rehearsal --
	// that this change can reach.
	Jobs Jobs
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
// group, the platform scenarios, and every cheap job. Every way of not knowing answers this.
func everything(reason string) Verdict {
	return Verdict{Run: true, All: true, Platform: true, Cells: true, Jobs: allJobs(), Reason: reason}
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
// isSelector is hack/changes itself: the command that scopes CI. No e2e runs it -- box, the
// chart and the e2e scripts never call it -- so its proof is its own tests, which the go job
// runs, and a change to it alone asks the e2e nothing.
func isSelector(path string) bool {
	return strings.HasPrefix(path, "hack/changes/")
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
