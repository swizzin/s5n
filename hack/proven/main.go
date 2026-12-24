// Command proven checks whether a commit's tree has already passed CI on main.
//
// A commit is proven by any one of:
//   - a ci.yaml run on main, event push, completed and successful, on that sha;
//   - a completed successful ci.yaml pull-request run on that sha whose pull request
//     targets main and whose base sha is an ancestor of it: the merge ref the run
//     tested was that commit's own tree (a fast-forward landing).
//
// GitHub clears a run's pull_requests once its pull request is closed or merged, which
// is when rule 2 is asked, so a completed run's pull request is read from
// commits/<sha>/pulls and matched by its head sha.
//
// Usage:
//
//	proven check <sha>   print the proof line on stdout, exit 0; or the reason on stderr, exit 1
//	proven base <head>   print the nearest proven first-parent commit (50 deep) on stdout,
//	                     its proof line on stderr; exit 1 when none
//
// API failures exit 2, never proven.
package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"strings"
)

const (
	branchMain = "main"
	success    = "success"
)

type apiFunc func(endpoint string) ([]byte, error)

type options struct {
	root string // git working tree
	repo string // owner/repo, or {owner}/{repo} for gh to resolve from the checkout
	api  apiFunc
}

func main() {
	o := options{root: ".", repo: os.Getenv("GITHUB_REPOSITORY"), api: ghAPI}
	if o.repo == "" {
		o.repo = "{owner}/{repo}"
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, o))
}

func run(args []string, stdout, stderr io.Writer, o options) int {
	if len(args) != 2 {
		fmt.Fprintln(stderr, "usage: proven check <sha> | proven base <head>")
		return 2
	}
	switch args[0] {
	case "check":
		return checkCmd(args[1], stdout, stderr, o)
	case "base":
		return baseCmd(args[1], stdout, stderr, o)
	default:
		fmt.Fprintln(stderr, "usage: proven check <sha> | proven base <head>")
		return 2
	}
}

func checkCmd(arg string, stdout, stderr io.Writer, o options) int {
	sha, err := o.resolve(arg)
	if err != nil {
		fmt.Fprintln(stderr, "proven:", err)
		return 2
	}
	proof, reason, err := o.prove(sha)
	if err != nil {
		fmt.Fprintln(stderr, "proven:", err)
		return 2
	}
	if proof == "" {
		fmt.Fprintf(stderr, "proven: %s is not proven: %s\n", short(sha), reason)
		return 1
	}
	fmt.Fprintln(stdout, proof)
	return 0
}

func baseCmd(headArg string, stdout, stderr io.Writer, o options) int {
	head, err := o.resolve(headArg)
	if err != nil {
		fmt.Fprintln(stderr, "proven:", err)
		return 2
	}
	commits, err := o.firstParents(head, 50)
	if err != nil {
		fmt.Fprintln(stderr, "proven:", err)
		return 2
	}
	for _, sha := range commits {
		proof, _, err := o.prove(sha)
		if err != nil {
			fmt.Fprintln(stderr, "proven:", err)
			return 2
		}
		if proof != "" {
			fmt.Fprintln(stderr, proof)
			fmt.Fprintln(stdout, sha)
			return 0
		}
	}
	fmt.Fprintf(stderr, "proven: no proven commit in the first 50 first-parent commits of %s\n", short(head))
	return 1
}

// prove checks the rules in preference order. The pull-request rule goes first: a
// landed commit often also has a later push run, and the pull request is the proof
// that says its tree already passed before the push.
func (o options) prove(sha string) (proof, reason string, err error) {
	if proof, err = o.provePullRequest(sha); err != nil || proof != "" {
		return proof, "", err
	}
	if proof, err = o.provePush(sha); err != nil || proof != "" {
		return proof, "", err
	}
	return "", "no successful push to main and no successful pull request into main", nil
}

func (o options) provePullRequest(sha string) (string, error) {
	var runs workflowRuns
	if err := o.get(o.runsEndpoint("pull_request", sha), &runs); err != nil {
		return "", err
	}
	var successful []workflowRun
	for _, r := range runs.WorkflowRuns {
		if isSuccessfulPRRun(r, sha) {
			successful = append(successful, r)
		}
	}
	if len(successful) == 0 {
		return "", nil
	}
	var fromCommits []pullRequest
	fetched := false
	for _, r := range successful {
		candidates := runPullRequests(r)
		if len(candidates) == 0 {
			if !fetched {
				var err error
				fromCommits, err = o.mergeHeadPRs(sha)
				if err != nil {
					return "", err
				}
				fetched = true
			}
			candidates = fromCommits
		}
		if proof := o.proveCandidates(r.ID, candidates, sha); proof != "" {
			return proof, nil
		}
	}
	return "", nil
}

func isSuccessfulPRRun(r workflowRun, sha string) bool {
	return r.Event == "pull_request" && r.HeadSHA == sha && r.Status == "completed" && r.Conclusion == success
}

func runPullRequests(r workflowRun) []pullRequest {
	candidates := make([]pullRequest, 0, len(r.PullRequests))
	for _, p := range r.PullRequests {
		candidates = append(candidates, pullRequest{Number: p.Number, Base: p.Base})
	}
	return candidates
}

func (o options) mergeHeadPRs(sha string) ([]pullRequest, error) {
	var all []pullRequest
	if err := o.get(o.pullsEndpoint(sha), &all); err != nil {
		return nil, err
	}
	var matched []pullRequest
	for _, p := range all {
		if p.Head.SHA == sha {
			matched = append(matched, p)
		}
	}
	return matched, nil
}

func (o options) proveCandidates(runID int64, candidates []pullRequest, sha string) string {
	for _, p := range candidates {
		if p.Base.Ref != branchMain {
			continue
		}
		ancestor, err := o.isAncestor(p.Base.SHA, sha)
		if err != nil || !ancestor {
			continue
		}
		return fmt.Sprintf("run %d: pull request #%d", runID, p.Number)
	}
	return ""
}

func (o options) provePush(sha string) (string, error) {
	var runs workflowRuns
	if err := o.get(o.runsEndpoint("push", sha), &runs); err != nil {
		return "", err
	}
	for _, r := range runs.WorkflowRuns {
		if isSuccessfulPushRun(r, sha, branchMain) {
			return fmt.Sprintf("run %d: push to main", r.ID), nil
		}
	}
	return "", nil
}

func isSuccessfulPushRun(r workflowRun, sha, branch string) bool {
	return r.Event == "push" && r.HeadBranch == branch && r.HeadSHA == sha && r.Status == "completed" && r.Conclusion == success
}

func (o options) get(endpoint string, v any) error {
	body, err := o.api(endpoint)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("decoding %s: %w", endpoint, err)
	}
	return nil
}

func (o options) runsEndpoint(event, sha string) string {
	return "repos/" + o.repo + "/actions/workflows/ci.yaml/runs?event=" + event + "&head_sha=" + sha + "&per_page=100"
}

func (o options) pullsEndpoint(sha string) string {
	return "repos/" + o.repo + "/commits/" + sha + "/pulls?per_page=100"
}

type workflowRuns struct {
	WorkflowRuns []workflowRun `json:"workflow_runs"`
}

type workflowRun struct {
	ID           int64            `json:"id"`
	Event        string           `json:"event"`
	HeadBranch   string           `json:"head_branch"`
	HeadSHA      string           `json:"head_sha"`
	Status       string           `json:"status"`
	Conclusion   string           `json:"conclusion"`
	PullRequests []runPullRequest `json:"pull_requests"`
}

type runPullRequest struct {
	Number int    `json:"number"`
	Base   gitRef `json:"base"`
}

type pullRequest struct {
	Number int    `json:"number"`
	Base   gitRef `json:"base"`
	Head   struct {
		SHA string `json:"sha"`
	} `json:"head"`
}

type gitRef struct {
	Ref string `json:"ref"`
	SHA string `json:"sha"`
}

func (o options) resolve(arg string) (string, error) {
	out, err := o.git("rev-parse", "--verify", arg+"^{commit}")
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (o options) firstParents(head string, n int) ([]string, error) {
	out, err := o.git("rev-list", "--first-parent", "-n", fmt.Sprintf("%d", n), head)
	if err != nil {
		return nil, err
	}
	var shas []string
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if line != "" {
			shas = append(shas, line)
		}
	}
	return shas, nil
}

func (o options) git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = o.root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

// isAncestor: git answers "no" with exit 1 and nothing on stderr; anything else is an
// error, and the caller treats an error as not proven.
func (o options) isAncestor(base, head string) (bool, error) {
	cmd := exec.Command("git", "merge-base", "--is-ancestor", base, head)
	cmd.Dir = o.root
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

func ghAPI(endpoint string) ([]byte, error) {
	cmd := exec.Command("gh", "api", endpoint)
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		if msg := strings.TrimSpace(stderr.String()); msg != "" {
			return nil, fmt.Errorf("gh api %s: %v: %s", endpoint, err, msg)
		}
		return nil, fmt.Errorf("gh api %s: %w", endpoint, err)
	}
	return stdout.Bytes(), nil
}

func short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
