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
	// Reason is the log: what each path selected, and the selection.
	Reason string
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
