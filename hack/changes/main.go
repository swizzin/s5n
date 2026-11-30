// Command changes decides whether a change needs the acceptance test.
//
// The e2e jobs are the expensive half of CI: a kind cluster each, ten to twenty minutes
// apiece. A change that only writes documentation cannot alter what any of them asserts, and
// on develop that is the common case, so those runs skip them: a push to develop against
// develop's last green run, a pull request into develop against its merge base.
//
// The rule lives here rather than in a `paths:` filter because the edges are the whole
// point: a first push, a force push, a rename out of docs/, an empty diff, a base that is
// not an object here. A workflow cannot test its own `if:`; this can (changes_test.go).
//
// Usage:
//
//	changes e2e BASE HEAD   a push: e2e=true|false on stdout, the reason on stderr
//	changes pr BASE HEAD    a pull request: the same, from the merge base of the two shas
//
// Which commits those are is the caller's question: a push to develop asks from the head of
// develop's last green run, a pull request into develop from its base and head shas.
package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "e2e":
		err = e2eCmd(os.Args[2:])
	case "pr":
		err = prCmd(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "changes:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: changes e2e <base> <head> | changes pr <base> <head>")
	os.Exit(2)
}

// e2eCmd prints the verdict as KEY=VALUE on stdout, with the reason on stderr -- the shape
// hack/release decide prints.
func e2eCmd(args []string) error {
	v, err := decide(args, (repo{root: "."}).e2e)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, v.Reason)
	fmt.Print(verdictLine(v))
	return nil
}

// prCmd is e2eCmd for a pull request's two shas.
func prCmd(args []string) error {
	v, err := decide(args, (repo{root: "."}).pr)
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, v.Reason)
	fmt.Print(verdictLine(v))
	return nil
}

// decide runs one mode over its two shas: both take a base and a head, and both write a
// reason and one KEY=VALUE line.
func decide(args []string, mode func(base, head string) (Verdict, error)) (Verdict, error) {
	if len(args) != 2 {
		usage()
	}
	return mode(args[0], args[1])
}

// verdictLine is the one line the workflow appends to $GITHUB_OUTPUT.
func verdictLine(v Verdict) string {
	return fmt.Sprintf("e2e=%t\n", v.Run)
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
// Every way of not knowing answers "run it": an all-zero base is a first push or a tag, an
// unresolvable base is a shallow clone, a non-ancestor is a force push, an empty diff
// proves nothing. A wasted runner costs minutes; a skipped assertion costs why CI exists.
func (r repo) e2e(base, head string) (Verdict, error) {
	if strings.Trim(base, "0") == "" {
		return Verdict{Run: true, Reason: "the e2e runs: no base commit (a branch's first push)"}, nil
	}
	ancestor, err := r.isAncestor(base, head)
	if err != nil {
		// The base is not in this checkout (a shallow clone, or collected), so there is no diff.
		return Verdict{Run: true, Reason: fmt.Sprintf("the e2e runs: cannot tell whether %s is behind %s (%v)", short(base), short(head), err)}, nil
	}
	if !ancestor {
		return Verdict{Run: true, Reason: fmt.Sprintf("the e2e runs: %s is not an ancestor of %s (a force push)", short(base), short(head))}, nil
	}
	changed, err := r.changed(base, head)
	if err != nil {
		return Verdict{}, err
	}
	return docsOnly(changed), nil
}

// pr is a pull request's verdict: the e2e runs unless every path the pull request itself
// changed is documentation. Its diff starts at the merge base of the two shas, so code the
// target gained after the branch point is not the pull request's to answer for -- and its
// head sha, not the merge commit GitHub checks out, is what a two-dot diff must end at.
// Every way of not knowing (a sha the event did not carry, an absent object, unrelated
// histories) answers "run it", as a push does.
func (r repo) pr(base, head string) (Verdict, error) {
	if strings.Trim(base, "0") == "" || strings.Trim(head, "0") == "" {
		return Verdict{Run: true, Reason: "the e2e runs: the event carried no base or head commit"}, nil
	}
	from, err := r.mergeBase(base, head)
	if err != nil {
		return Verdict{Run: true, Reason: fmt.Sprintf("the e2e runs: no merge base for %s and %s (%v)", short(base), short(head), err)}, nil
	}
	changed, err := r.changed(from, head)
	if err != nil {
		return Verdict{}, err
	}
	return docsOnly(changed), nil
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
