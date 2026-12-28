// Command proven checks whether a commit's tree has already passed CI on main, or on the
// branch the last argument names.
//
// A commit is proven by any one of:
//   - a ci.yaml run on main, event push, completed and successful, on that sha;
//   - a completed successful ci.yaml pull-request run on that sha whose pull request
//     targets main and whose base sha is an ancestor of it: the merge ref the run
//     tested was that commit's own tree (a fast-forward landing);
//   - its merged pull request's last ci.yaml run succeeded, the merge commit that run tested
//     has the same tree, its first parent is proven, in the commit's first-parent history
//     and in the pull request's branch, and no push run on the commit, or on one between
//     them, failed or was rerun. A rebase merge puts several commits above that parent.
//     A run names the merge commit in referenced_workflows:
//     https://docs.github.com/en/rest/actions/workflow-runs#get-a-workflow-run
//
// GitHub clears a run's pull_requests once its pull request is closed or merged, which
// is when rule 2 is asked, so a completed run's pull request is read from
// commits/<sha>/pulls and matched by its head sha.
//
// Usage:
//
//	proven check <sha> [branch]   print the proof line on stdout, exit 0; or the reason on stderr, exit 1
//	proven base <head> [branch]   print the nearest proven first-parent commit (50 deep) on stdout,
//	                              its proof line on stderr; exit 1 when none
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
	"slices"
	"strings"
)

const (
	branchMain = "main"
	success    = "success"
	maxCommits = 50
	testPath   = "/.github/workflows/test.yaml@"
	usage      = "usage: proven check <sha> [branch] | proven base <head> [branch]"
)

type apiFunc func(endpoint string) ([]byte, error)

type options struct {
	root string // git working tree
	repo string // owner/repo, or {owner}/{repo} for gh to resolve from the checkout
	api  apiFunc

	branch string
}

func main() {
	o := options{root: ".", repo: os.Getenv("GITHUB_REPOSITORY"), api: ghAPI}
	if o.repo == "" {
		o.repo = "{owner}/{repo}"
	}
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr, o))
}

func run(args []string, stdout, stderr io.Writer, o options) int {
	o.branch = branchMain
	if len(args) == 3 {
		o.branch = args[2]
	}
	if len(args) < 2 || len(args) > 3 || o.branch == "" {
		fmt.Fprintln(stderr, usage)
		return 2
	}
	switch args[0] {
	case "check":
		return checkCmd(args[1], stdout, stderr, o)
	case "base":
		return baseCmd(args[1], stdout, stderr, o)
	default:
		fmt.Fprintln(stderr, usage)
		return 2
	}
}

func checkCmd(arg string, stdout, stderr io.Writer, o options) int {
	sha, err := o.resolve(arg)
	if err != nil {
		fmt.Fprintln(stderr, "proven:", err)
		return 2
	}
	commits, err := o.firstParents(sha, maxCommits)
	if err != nil {
		fmt.Fprintln(stderr, "proven:", err)
		return 2
	}
	proof, _, err := o.prove(commits)
	if err != nil {
		fmt.Fprintln(stderr, "proven:", err)
		return 2
	}
	if proof == "" {
		fmt.Fprintf(stderr, "proven: %s is not proven: no successful run on %s or on a pull request into it tested this tree\n", short(sha), o.branch)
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
	commits, err := o.firstParents(head, maxCommits)
	if err != nil {
		fmt.Fprintln(stderr, "proven:", err)
		return 2
	}
	for len(commits) > 0 {
		proof, read, err := o.prove(commits)
		if err != nil {
			fmt.Fprintln(stderr, "proven:", err)
			return 2
		}
		if proof != "" {
			fmt.Fprintln(stderr, proof)
			fmt.Fprintln(stdout, commits[0])
			return 0
		}
		commits = commits[read:]
	}
	fmt.Fprintf(stderr, "proven: no proven commit in the first %d first-parent commits of %s\n", maxCommits, short(head))
	return 1
}

func (o options) prove(commits []string) (proof string, read int, err error) {
	for i := 0; i < len(commits); {
		sha := commits[i]
		own, failed, err := o.proveOwnRun(sha)
		if err != nil {
			return "", 0, err
		}
		if own != "" {
			if proof == "" {
				proof = own
			}
			return proof, i + 1, nil
		}
		if failed {
			return "", i + 1, nil
		}
		merged, back, err := o.proveMerge(commits[i:])
		if err != nil {
			return "", 0, err
		}
		if merged == "" {
			return "", i + 1, nil
		}
		for _, between := range commits[i+1 : i+back] {
			_, failed, err := o.provePush(between)
			if err != nil {
				return "", 0, err
			}
			if failed {
				return "", i + 1, nil
			}
		}
		if proof == "" {
			proof = merged
		}
		i += back
	}
	return "", len(commits), nil
}

func (o options) proveOwnRun(sha string) (proof string, failed bool, err error) {
	if proof, err := o.provePullRequest(sha); err != nil || proof != "" {
		return proof, false, err
	}
	return o.provePush(sha)
}

func (o options) proveMerge(commits []string) (proof string, back int, err error) {
	sha := commits[0]
	var pulls []pullRequest
	if err := o.get(o.pullsEndpoint(sha), &pulls); err != nil {
		return "", 0, err
	}
	for _, p := range pulls {
		if p.MergedAt == "" || p.MergeCommitSHA != sha || p.Base.Ref != o.branch {
			continue
		}
		run, tested, err := o.lastTested(p)
		if err != nil {
			return "", 0, err
		}
		if tested == "" {
			continue
		}
		back, err := o.testedOn(tested, commits)
		if err != nil {
			return "", 0, err
		}
		if back == 0 {
			continue
		}
		current, err := o.contains(p.Head.SHA, commits[back])
		if err != nil {
			return "", 0, err
		}
		if current {
			return fmt.Sprintf("run %d: pull request #%d tested the same tree", run, p.Number), back, nil
		}
	}
	return "", 0, nil
}

func (o options) lastTested(p pullRequest) (id int64, tested string, err error) {
	var runs workflowRuns
	if err := o.get(o.runsEndpoint("pull_request", p.Head.SHA), &runs); err != nil {
		return 0, "", err
	}
	var last workflowRun
	for _, r := range runs.WorkflowRuns {
		if r.ID > last.ID {
			last = r
		}
	}
	if !isSuccessfulPRRun(last, p.Head.SHA) {
		return 0, "", nil
	}
	for _, w := range last.ReferencedWorkflows {
		if w.Ref == fmt.Sprintf("refs/pull/%d/merge", p.Number) && strings.Contains(w.Path, testPath) {
			return last.ID, w.SHA, nil
		}
	}
	return 0, "", nil
}

func (o options) testedOn(tested string, commits []string) (back int, err error) {
	var c struct {
		Tree    gitRef   `json:"tree"`
		Parents []gitRef `json:"parents"`
	}
	if err := o.get("repos/"+o.repo+"/git/commits/"+tested, &c); err != nil {
		return 0, err
	}
	tree, err := o.git("show", "-s", "--format=%T", commits[0])
	if err != nil {
		return 0, err
	}
	if len(c.Parents) == 0 || c.Tree.SHA != strings.TrimSpace(tree) {
		return 0, nil
	}
	return max(slices.Index(commits, c.Parents[0].SHA), 0), nil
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
		if p.Base.Ref != o.branch {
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

func (o options) provePush(sha string) (proof string, failed bool, err error) {
	var runs workflowRuns
	if err := o.get(o.runsEndpoint("push", sha), &runs); err != nil {
		return "", false, err
	}
	for _, r := range runs.WorkflowRuns {
		if isSuccessfulPushRun(r, sha, o.branch) {
			return fmt.Sprintf("run %d: push to %s", r.ID, o.branch), false, nil
		}
		if r.HeadBranch != o.branch || failed {
			continue
		}
		if failed, err = o.hasFailure(r); err != nil {
			return "", false, err
		}
	}
	return "", failed, nil
}

func (o options) hasFailure(r workflowRun) (bool, error) {
	if r.Attempt > 1 || (r.Status == "completed" && r.Conclusion != "cancelled") {
		return true, nil
	}
	var page struct {
		Total int `json:"total_count"`
		Jobs  []struct {
			Name       string `json:"name"`
			Conclusion string `json:"conclusion"`
		} `json:"jobs"`
	}
	if err := o.get(fmt.Sprintf("repos/%s/actions/runs/%d/jobs?per_page=100", o.repo, r.ID), &page); err != nil {
		return false, err
	}
	if page.Total > len(page.Jobs) {
		return true, nil
	}
	for _, j := range page.Jobs {
		if !strings.HasPrefix(j.Name, "test / ") {
			continue
		}
		setup := j.Name == "test / changes" || j.Name == "test / images"
		switch {
		case j.Conclusion == "", j.Conclusion == success, j.Conclusion == "skipped":
		case j.Conclusion == "cancelled" && setup:
		default:
			return true, nil
		}
	}
	return false, nil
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
	Attempt      int              `json:"run_attempt"`
	PullRequests []runPullRequest `json:"pull_requests"`

	ReferencedWorkflows []referencedWorkflow `json:"referenced_workflows"`
}

type referencedWorkflow struct {
	Path string `json:"path"`
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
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
	MergedAt       string `json:"merged_at"`
	MergeCommitSHA string `json:"merge_commit_sha"`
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

func (o options) contains(head, base string) (bool, error) {
	var c struct {
		MergeBase gitRef `json:"merge_base_commit"`
	}
	if err := o.get("repos/"+o.repo+"/compare/"+base+"..."+head+"?per_page=1", &c); err != nil {
		return false, err
	}
	return c.MergeBase.SHA == base, nil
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
