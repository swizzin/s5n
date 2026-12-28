// Command changes decides how much of the acceptance test a change needs.
//
// The e2e jobs are the expensive half of CI: a kind cluster each, four to fifteen minutes
// apiece. A change that only writes documentation cannot alter what any of them asserts,
// and on main that is the common case, so those runs skip it: a push to main against
// main's last green run, a pull request into main against its merge base.
//
// A change that names the apps it touches runs those apps and nothing else, on a pull
// request into main and on a push to main alike. The allowlist is select.go's: an
// app's own package, its wiring step, its e2e file, and its entry in the chart's per-app
// files, the last read as a parsed diff so a digest bump under one app selects that app.
// Any path on no rule selects every app -- a file the tests do not own can change what any
// of them asserts -- and the platform scenarios run when one did. A scoped run leaves the
// rest of the matrix to the push to a release branch that is not an automatic release, which
// runs it in full.
//
// A dependency update's own paths are passed over the same way documentation is, on its pull
// request and on the push that merges it: go.mod and go.sum, the docs site, a workflow's
// pinned action or toolchain version, and Renovate's config change what a build downloads,
// not what an e2e asserts (deps.go). A moved platform pin adds the platform scenarios to
// whatever sits beside it, and a structural edit to platform.yaml runs every app.
//
// The one change that is scoped by its own files rather than by a tree is a bump of the
// chart's two release files, variants.yaml and platform.yaml: a pull request into a release
// branch that carries one and a push to a release branch that is an
// automatic release (the diff since the last tag is that pull request's change). A moved
// app image runs that app's cells, a moved pin the platform scenarios and no cell, and a
// path outside the two selects everything. An inert path -- Renovate's config, which ships
// nothing and which no test reads -- is passed over: beside a bump it neither widens nor
// scopes one, and alone it is a diff with nothing in it to prove.
//
// The rule lives here rather than in a `paths:` filter because the edges are the whole
// point: a first push, a force push, a rename out of docs/, an empty diff, a base that is
// not an object here. A workflow cannot test its own `if:`; this can (changes_test.go).
//
// Usage:
//
//	changes e2e BASE HEAD   a push to main: the verdict on stdout, the reason on stderr
//	changes pr BASE HEAD    a pull request: the same, from the merge base of the two shas
//	changes bump BASE HEAD  a bump's own diff: a pull request into a release branch that moves the
//	                        chart's two release files, or a release's push (tag to HEAD)
//	changes jobs BASE HEAD  only the five cheap jobs' lines, for the two verdicts the
//	                        workflow answers itself
//
// Which commits those are is the caller's question: a push to main asks from the head of
// main's last green run, a pull request into main from its base and head shas, and a
// release's push from the tag hack/release decides the diff is since.
package main

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	r := repo{root: "."}
	var err error
	switch os.Args[1] {
	case "e2e":
		err = verdictCmd(os.Args[2:], r.e2e)
	case "pr":
		err = verdictCmd(os.Args[2:], r.pr)
	case "bump":
		err = verdictCmd(os.Args[2:], r.bump)
	case "jobs":
		err = jobsCmd(os.Args[2:], r.jobs)
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "changes:", err)
		os.Exit(1)
	}
}

func jobsCmd(args []string, mode func(base, head string) (Jobs, error)) error {
	if len(args) != 2 {
		usage()
	}
	j, err := mode(args[0], args[1])
	if err != nil {
		return err
	}
	fmt.Print(jobsLine(j))
	return nil
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: changes e2e|pr|bump|jobs <base> <head>")
	os.Exit(2)
}

// verdictCmd prints the verdict as KEY=VALUE on stdout, with the reason on stderr -- the
// shape hack/release decide prints.
func verdictCmd(args []string, mode func(base, head string) (Verdict, error)) error {
	if len(args) != 2 {
		usage()
	}
	v, err := mode(args[0], args[1])
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, v.Reason)
	fmt.Print(verdictLine(v))
	return nil
}

// verdictLine is the line, or lines, the workflow appends to $GITHUB_OUTPUT. An empty
// `apps` is every app and an empty `scenarios` is every scenario: that is what the
// matrices read as "no filter", and `cells` is what says whether the app cells run at
// all. A job's own line is false only when this change cannot reach it, and an absent
// line runs the job.
func verdictLine(v Verdict) string {
	apps := ""
	if v.Run && !v.All {
		apps = strings.Join(v.Apps, " ")
	}
	return fmt.Sprintf("e2e=%t\napps=%s\nplatform=%t\nscenarios=%s\ncells=%t\noldbox=%t\n",
		v.Run, apps, v.Platform, strings.Join(v.Scenarios, " "), v.Cells, v.OldBox) + jobsLine(v.Jobs)
}

// jobsLine is the five cheap jobs' lines, which `changes jobs` prints alone for the two
// verdicts the step answers itself: an inert-only push to a release branch, and a bump's own call.
func jobsLine(j Jobs) string {
	return fmt.Sprintf("go=%t\nlint=%t\nshellcheck=%t\nchart=%t\nrehearsal=%t\n",
		j.Go, j.Lint, j.Shellcheck, j.Chart, j.Rehearsal)
}

// repo reads git history from a working tree: "." for the command, a temp dir for a test.
type repo struct {
	root string
}

func (r repo) git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = r.root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

// e2e is the push's verdict: the e2e runs unless it is certain only documentation changed.
// Every way of not knowing answers "everything": an all-zero base is a first push or a tag,
// an unresolvable base is a shallow clone, a non-ancestor is a force push, an empty diff
// proves nothing. A wasted runner costs minutes; a skipped assertion costs why CI exists.
func (r repo) e2e(base, head string) (Verdict, error) {
	if strings.Trim(base, "0") == "" {
		return everything("the e2e runs, every app: no base commit (a branch's first push)"), nil
	}
	ancestor, err := r.isAncestor(base, head)
	if err != nil {
		// The base is not in this checkout (a shallow clone, or collected), so there is no diff.
		return everything(fmt.Sprintf("the e2e runs, every app: cannot tell whether %s is behind %s (%v)", short(base), short(head), err)), nil
	}
	if !ancestor {
		return everything(fmt.Sprintf("the e2e runs, every app: %s is not an ancestor of %s (a force push)", short(base), short(head))), nil
	}
	changed, err := r.changed(base, head)
	if err != nil {
		return Verdict{}, err
	}
	return (selector{read: r.blob, patch: r.patch, chart: r.chart}).decide(changed, base, head), nil
}

// pr is a pull request's verdict: the same as a push's, over the paths the pull request
// itself changed. Its diff starts at the merge base of the two shas, so code the target
// gained after the branch point is not the pull request's to answer for -- and its head
// sha, not the merge commit GitHub checks out, is what a two-dot diff must end at. Every
// way of not knowing (a sha the event did not carry, an absent object, unrelated
// histories) answers "everything", as a push does.
func (r repo) pr(base, head string) (Verdict, error) {
	if strings.Trim(base, "0") == "" || strings.Trim(head, "0") == "" {
		return everything("the e2e runs, every app: the event carried no base or head commit"), nil
	}
	from, err := r.mergeBase(base, head)
	if err != nil {
		return everything(fmt.Sprintf("the e2e runs, every app: no merge base for %s and %s (%v)", short(base), short(head), err)), nil
	}
	changed, err := r.changed(from, head)
	if err != nil {
		return Verdict{}, err
	}
	return (selector{read: r.blob, patch: r.patch, chart: r.chart}).decide(changed, from, head), nil
}

// bump is a bump's own diff, scoped by the two files a release moves: a pull request into
// main (from the merge base to its head; the run tests main's merge ref, the tree it ships)
// or a push to a release branch that hack/release decided is a release (from the tag that release is
// since, to the pushed commit).
func (r repo) bump(base, head string) (Verdict, error) {
	if strings.Trim(base, "0") == "" || strings.Trim(head, "0") == "" {
		return everything("the e2e runs, every app: the event carried no base or head commit"), nil
	}
	if err := r.ensure(base, head); err != nil {
		return everything("the e2e runs, every app: " + err.Error()), nil
	}
	from, err := r.mergeBase(base, head)
	if err != nil {
		return everything(fmt.Sprintf("the e2e runs, every app: no merge base for %s and %s (%v)", short(base), short(head), err)), nil
	}
	changed, err := r.changed(from, head)
	if err != nil {
		return Verdict{}, err
	}
	return (selector{read: r.blob, patch: r.patch, chart: r.chart}).bump(changed, from, head), nil
}

// jobs is the five cheap jobs a diff can reach, asked for the step's own two verdicts: an
// inert-only push to a release branch, and a bump's called run. A range it cannot read is an error, so
// the step prints no line and every job runs.
func (r repo) jobs(base, head string) (Jobs, error) {
	if strings.Trim(base, "0") == "" || strings.Trim(head, "0") == "" {
		return Jobs{}, fmt.Errorf("the event carried no base or head commit")
	}
	if err := r.ensure(base, head); err != nil {
		return Jobs{}, err
	}
	from, err := r.mergeBase(base, head)
	if err != nil {
		return Jobs{}, err
	}
	changed, err := r.changed(from, head)
	if err != nil {
		return Jobs{}, err
	}
	return (selector{read: r.blob, patch: r.patch, chart: r.chart}).jobs(changed, from, head), nil
}

// ensure gives the checkout the commits a bump's diff needs. The called run tests the
// branch a bump lands on, so a pull request's head is no local ref there; a shallow checkout
// has neither that nor the tag. Either failing is the caller's "cannot tell".
func (r repo) ensure(shas ...string) error {
	for _, sha := range shas {
		if _, err := r.git("cat-file", "-e", sha+"^{commit}"); err == nil {
			continue
		}
		if _, err := r.git("fetch", "--quiet", "--no-tags", "origin", sha); err != nil {
			return fmt.Errorf("the checkout has no %s, and fetching it failed", short(sha))
		}
	}
	return nil
}

// blob is a file at a revision, nil when it is not there: the head of an added file, the
// base of a deleted one.
func (r repo) blob(rev, path string) ([]byte, error) {
	out, err := r.git("show", rev+":"+path)
	if err == nil {
		return []byte(out), nil
	}
	if _, absent := r.git("cat-file", "-e", rev+":"+path); absent != nil {
		return nil, nil
	}
	return nil, err
}

func (r repo) chart(rev, dir string) error {
	out, err := r.git("archive", "--format=tar", rev, chartDir)
	if err != nil {
		return err
	}
	files := tar.NewReader(strings.NewReader(out))
	for {
		entry, err := files.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		if entry.Typeflag == tar.TypeXGlobalHeader || entry.Typeflag == tar.TypeDir {
			continue
		}
		if entry.Typeflag != tar.TypeReg || !filepath.IsLocal(entry.Name) {
			return fmt.Errorf("%s is no regular file", entry.Name)
		}
		raw, err := io.ReadAll(files)
		if err != nil {
			return err
		}
		path := filepath.Join(dir, entry.Name)
		if err := errors.Join(os.MkdirAll(filepath.Dir(path), 0o700), os.WriteFile(path, raw, 0o600)); err != nil {
			return err
		}
	}
}

// patch is one path's -U0 unified diff: a workflow's pin is a fact about the lines that
// moved, which the status letter does not carry.
func (r repo) patch(base, head, path string) ([]byte, error) {
	out, err := r.git("diff", "-U0", "--no-color", "--no-ext-diff", "--no-textconv", base, head, "--", path)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

// mergeBase is the commit the pull request branched from: the two-dot diff from there to the
// head is the pull request's own change.
func (r repo) mergeBase(base, head string) (string, error) {
	out, err := r.git("merge-base", base, head)
	if err != nil {
		return "", err
	}
	from := strings.TrimSpace(out)
	if from == "" {
		return "", fmt.Errorf("git merge-base %s %s: no common ancestor", short(base), short(head))
	}
	return from, nil
}

// isAncestor: git answers "no" with exit 1 and nothing on stderr; every other failure is an
// error, because "cannot tell" must never be read as "skip".
func (r repo) isAncestor(base, head string) (bool, error) {
	cmd := exec.Command("git", "merge-base", "--is-ancestor", base, head)
	cmd.Dir = r.root
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	err := cmd.Run()
	if err == nil {
		return true, nil
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) && exit.ExitCode() == 1 && stderr.Len() == 0 {
		return false, nil
	}
	return false, fmt.Errorf("git merge-base --is-ancestor: %w: %s", err, strings.TrimSpace(stderr.String()))
}

// changed is every path that differs between base and head, with status letter and both
// sides of a rename: --name-only would report only the new path, and a file moved out of
// docs/ would then look like documentation.
func (r repo) changed(base, head string) ([]change, error) {
	out, err := r.git("diff", "--name-status", "-z", "-M", base, head)
	if err != nil {
		return nil, err
	}
	return parseNameStatus(out)
}

// short is a commit for a log line: full shas make the reason unreadable.
func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
