package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain clears every GIT_* the test process inherited: under a hook or a rebase,
// GIT_DIR and GIT_INDEX_FILE name the outer repository and the git these tests run
// would follow them out of the fixture directory.
func TestMain(m *testing.M) {
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GIT_") {
			_ = os.Unsetenv(k)
		}
	}
	os.Exit(m.Run())
}

func gitIn(t *testing.T, dir string, args ...string) string {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=proven test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=proven test", "GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
	)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
	return strings.TrimSpace(string(out))
}

func commit(t *testing.T, dir, msg string) string {
	t.Helper()
	gitIn(t, dir, "commit", "-q", "--allow-empty", "-m", msg)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

// fixture is a checkout with a main commit (head), its parent (base), and a side
// branch commit that is not an ancestor of head.
type fixture struct {
	dir, base, head, side string
}

func newFixture(t *testing.T) fixture {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	base := commit(t, dir, "one")
	head := commit(t, dir, "two")
	gitIn(t, dir, "checkout", "-q", "-b", "side", base)
	side := commit(t, dir, "side")
	gitIn(t, dir, "checkout", "-q", "main")
	return fixture{dir: dir, base: base, head: head, side: side}
}

func body(got, empty string) []byte {
	if got == "" {
		return []byte(empty)
	}
	return []byte(got)
}

// canned answers a single commit's endpoints with the fixture's JSON.
type canned struct {
	t     *testing.T
	sha   string
	push  string
	pr    string
	pulls string
}

func (c canned) api(endpoint string) ([]byte, error) {
	c.t.Helper()
	switch {
	case strings.HasPrefix(endpoint, "repos/swizzin/s5n/actions/workflows/ci.yaml/runs?"):
		if !strings.Contains(endpoint, "head_sha="+c.sha) {
			c.t.Errorf("runs query does not name the commit: %s", endpoint)
		}
		if strings.Contains(endpoint, "event=push") {
			if strings.Contains(endpoint, "branch=") {
				c.t.Errorf("push runs query filters by branch: %s", endpoint)
			}
			return body(c.push, `{"workflow_runs":[]}`), nil
		}
		if strings.Contains(endpoint, "event=pull_request") {
			return body(c.pr, `{"workflow_runs":[]}`), nil
		}
		c.t.Errorf("unexpected runs query: %s", endpoint)
	case strings.HasPrefix(endpoint, "repos/swizzin/s5n/actions/runs/"):
		return []byte(`{"total_count":0,"jobs":[]}`), nil
	case strings.HasPrefix(endpoint, "repos/swizzin/s5n/commits/"+c.sha+"/pulls"):
		return body(c.pulls, `[]`), nil
	}
	return nil, fmt.Errorf("unexpected endpoint %s", endpoint)
}

func pushRuns(id int, branch, sha, status, conclusion string) string {
	return fmt.Sprintf(`{"workflow_runs":[{"id":%d,"event":"push","head_branch":%q,"head_sha":%q,"status":%q,"conclusion":%q}]}`,
		id, branch, sha, status, conclusion)
}

func prRuns(id int, sha, baseRef, baseSHA, conclusion string) string {
	return fmt.Sprintf(`{"workflow_runs":[{"id":%d,"event":"pull_request","head_branch":"bench/x","head_sha":%q,"status":"completed","conclusion":%q,"pull_requests":[{"number":12,"base":{"ref":%q,"sha":%q}}]}]}`,
		id, sha, conclusion, baseRef, baseSHA)
}

func prRunsNoPR(id int, sha string) string {
	return fmt.Sprintf(`{"workflow_runs":[{"id":%d,"event":"pull_request","head_branch":"bench/x","head_sha":%q,"status":"completed","conclusion":"success","pull_requests":[]}]}`,
		id, sha)
}

func pullsBody(number int, headSHA, baseRef, baseSHA string) string {
	return fmt.Sprintf(`[{"number":%d,"base":{"ref":%q,"sha":%q},"head":{"sha":%q}}]`,
		number, baseRef, baseSHA, headSHA)
}

func TestCheck(t *testing.T) {
	fx := newFixture(t)
	cases := []struct {
		name            string
		push, pr, pulls string
		wantProof       string
	}{
		{
			name:      "a push run on main alone proves",
			push:      pushRuns(105, "main", fx.head, "completed", "success"),
			wantProof: "run 105: push to main",
		},
		{
			name:      "a pull request run into main alone proves",
			pr:        prRuns(201, fx.head, "main", fx.base, "success"),
			wantProof: "run 201: pull request #12",
		},
		{
			name:      "a merged pull request run proves from the pulls endpoint",
			pr:        prRunsNoPR(202, fx.head),
			pulls:     pullsBody(13, fx.head, "main", fx.base),
			wantProof: "run 202: pull request #13",
		},
		{
			name: "a pull request into a release branch does not prove",
			pr:   prRuns(203, fx.head, "release/0.9", fx.base, "success"),
		},
		{
			name:  "a merged pull request into a release branch does not prove",
			pr:    prRunsNoPR(204, fx.head),
			pulls: pullsBody(14, fx.head, "release/0.9", fx.base),
		},
		{
			name: "a main pull request whose base sha is not an ancestor does not prove",
			pr:   prRuns(205, fx.head, "main", fx.side, "success"),
		},
		{
			name:  "a main pull request from the pulls endpoint whose base is not an ancestor does not prove",
			pr:    prRunsNoPR(206, fx.head),
			pulls: pullsBody(16, fx.head, "main", fx.side),
		},
		{
			name: "a failed pull request run does not prove",
			pr:   prRuns(207, fx.head, "main", fx.base, "failure"),
		},
		{
			name: "a cancelled pull request run does not prove",
			pr:   prRuns(208, fx.head, "main", fx.base, "cancelled"),
		},
		{
			name: "a push run on a release branch does not prove",
			push: pushRuns(102, "release/0.9", fx.head, "completed", "success"),
		},
		{
			name: "a failed push run on main does not prove",
			push: pushRuns(108, "main", fx.head, "completed", "failure"),
		},
		{
			name: "a cancelled push run on main does not prove",
			push: pushRuns(109, "main", fx.head, "completed", "cancelled"),
		},
		{
			name: "an in-progress push run on main does not prove",
			push: pushRuns(110, "main", fx.head, "in_progress", ""),
		},
		{
			name:  "a pull request whose head is not the commit does not prove",
			pr:    prRunsNoPR(209, fx.head),
			pulls: pullsBody(17, fx.side, "main", fx.base),
		},
		{
			name: "nothing proves",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			c := canned{t: t, sha: fx.head, push: tc.push, pr: tc.pr, pulls: tc.pulls}
			code := run([]string{"check", fx.head}, &out, &errOut, options{root: fx.dir, repo: "swizzin/s5n", api: c.api})
			if tc.wantProof == "" {
				if code != 1 {
					t.Fatalf("exit = %d, want 1; stdout=%q stderr=%q", code, out.String(), errOut.String())
				}
				if out.Len() != 0 {
					t.Errorf("stdout = %q, want empty", out.String())
				}
				if !strings.Contains(errOut.String(), "not proven") {
					t.Errorf("stderr = %q, want the reason", errOut.String())
				}
				return
			}
			if code != 0 {
				t.Fatalf("exit = %d, want 0; stderr=%q", code, errOut.String())
			}
			if got := out.String(); got != tc.wantProof+"\n" {
				t.Errorf("stdout = %q, want %q", got, tc.wantProof+"\n")
			}
		})
	}
}

func TestCheckResolvesShortSHA(t *testing.T) {
	fx := newFixture(t)
	var out, errOut bytes.Buffer
	c := canned{t: t, sha: fx.head, push: pushRuns(101, "main", fx.head, "completed", "success")}
	code := run([]string{"check", fx.head[:8]}, &out, &errOut, options{root: fx.dir, repo: "swizzin/s5n", api: c.api})
	if code != 0 {
		t.Fatalf("exit = %d, want 0; stderr=%q", code, errOut.String())
	}
	if got, want := out.String(), "run 101: push to main\n"; got != want {
		t.Errorf("stdout = %q, want %q", got, want)
	}
}

func TestCheckAPIErrorExits2(t *testing.T) {
	fx := newFixture(t)
	cases := map[string]apiFunc{
		"runs error": func(endpoint string) ([]byte, error) {
			return nil, fmt.Errorf("boom")
		},
		"bad json": func(endpoint string) ([]byte, error) {
			return []byte(`{not json`), nil
		},
	}
	for name, api := range cases {
		t.Run(name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			code := run([]string{"check", fx.head}, &out, &errOut, options{root: fx.dir, repo: "swizzin/s5n", api: api})
			if code != 2 {
				t.Fatalf("exit = %d, want 2; stdout=%q stderr=%q", code, out.String(), errOut.String())
			}
			if out.Len() != 0 {
				t.Errorf("stdout = %q, want empty (an error is never proven)", out.String())
			}
			if !strings.Contains(errOut.String(), "boom") && !strings.Contains(errOut.String(), "decoding") {
				t.Errorf("stderr = %q, want the error", errOut.String())
			}
		})
	}
}

func shaFromEndpoint(endpoint string) string {
	if i := strings.Index(endpoint, "head_sha="); i >= 0 {
		rest := endpoint[i+len("head_sha="):]
		if j := strings.IndexByte(rest, '&'); j >= 0 {
			return rest[:j]
		}
		return rest
	}
	const marker = "/commits/"
	if i := strings.Index(endpoint, marker); i >= 0 {
		rest := endpoint[i+len(marker):]
		if j := strings.IndexByte(rest, '/'); j >= 0 {
			return rest[:j]
		}
		return rest
	}
	return ""
}

func provenAPI(t *testing.T, proven map[string]int) apiFunc {
	t.Helper()
	return func(endpoint string) ([]byte, error) {
		sha := shaFromEndpoint(endpoint)
		if sha == "" {
			return nil, fmt.Errorf("no commit in endpoint %s", endpoint)
		}
		switch {
		case strings.Contains(endpoint, "/actions/workflows/ci.yaml/runs?event=push"):
			if id, ok := proven[sha]; ok {
				return []byte(pushRuns(id, "main", sha, "completed", "success")), nil
			}
			return []byte(`{"workflow_runs":[]}`), nil
		case strings.Contains(endpoint, "/actions/workflows/ci.yaml/runs?event=pull_request"):
			return []byte(`{"workflow_runs":[]}`), nil
		case strings.Contains(endpoint, "/pulls"):
			return []byte(`[]`), nil
		}
		return nil, fmt.Errorf("unexpected endpoint %s", endpoint)
	}
}

func TestBase(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	var chain []string
	for i := 0; i < 3; i++ {
		chain = append(chain, commit(t, dir, fmt.Sprintf("c%d", i)))
	}
	head := chain[2]

	t.Run("head proven returns head", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"base", head}, &out, &errOut, options{
			root: dir, repo: "swizzin/s5n", api: provenAPI(t, map[string]int{head: 502}),
		})
		if code != 0 {
			t.Fatalf("exit = %d, want 0; stderr=%q", code, errOut.String())
		}
		if got, want := out.String(), head+"\n"; got != want {
			t.Errorf("stdout = %q, want %q", got, want)
		}
		if !strings.Contains(errOut.String(), "run 502: push to main") {
			t.Errorf("stderr = %q, want the proof line", errOut.String())
		}
	})

	t.Run("nearest proven first-parent ancestor", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"base", head}, &out, &errOut, options{
			root: dir, repo: "swizzin/s5n", api: provenAPI(t, map[string]int{chain[0]: 500, chain[1]: 501}),
		})
		if code != 0 {
			t.Fatalf("exit = %d, want 0; stderr=%q", code, errOut.String())
		}
		if got, want := out.String(), chain[1]+"\n"; got != want {
			t.Errorf("stdout = %q, want %q", got, want)
		}
		if !strings.Contains(errOut.String(), "run 501: push to main") {
			t.Errorf("stderr = %q, want the proof line", errOut.String())
		}
	})

	t.Run("nothing proven exits 1", func(t *testing.T) {
		var out, errOut bytes.Buffer
		code := run([]string{"base", head}, &out, &errOut, options{
			root: dir, repo: "swizzin/s5n", api: provenAPI(t, map[string]int{}),
		})
		if code != 1 {
			t.Fatalf("exit = %d, want 1; stdout=%q stderr=%q", code, out.String(), errOut.String())
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
		if !strings.Contains(errOut.String(), "no proven commit") {
			t.Errorf("stderr = %q, want the reason", errOut.String())
		}
	})

	t.Run("API error exits 2", func(t *testing.T) {
		var out, errOut bytes.Buffer
		api := func(endpoint string) ([]byte, error) { return nil, fmt.Errorf("boom") }
		code := run([]string{"base", head}, &out, &errOut, options{root: dir, repo: "swizzin/s5n", api: api})
		if code != 2 {
			t.Fatalf("exit = %d, want 2; stdout=%q stderr=%q", code, out.String(), errOut.String())
		}
		if out.Len() != 0 {
			t.Errorf("stdout = %q, want empty", out.String())
		}
	})
}

func TestBaseWalksFiftyFirstParents(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	var chain []string
	for i := 0; i < 51; i++ {
		chain = append(chain, commit(t, dir, fmt.Sprintf("c%d", i)))
	}
	oldest := chain[0]
	head := chain[len(chain)-1]
	var out, errOut bytes.Buffer
	code := run([]string{"base", head}, &out, &errOut, options{
		root: dir, repo: "swizzin/s5n", api: provenAPI(t, map[string]int{oldest: 500}),
	})
	if code != 1 {
		t.Fatalf("exit = %d, want 1 past 50; stdout=%q stderr=%q", code, out.String(), errOut.String())
	}
	if out.Len() != 0 {
		t.Errorf("stdout = %q, want empty", out.String())
	}
}

type fakeRun struct {
	id         int
	status     string
	conclusion string
	ref        string
	tested     string
}

type fakePR struct {
	number      int
	head        string
	baseRef     string
	mergeCommit string
	unmerged    bool
	runs        []fakeRun
}

type fakePush struct {
	status     string
	conclusion string
	attempt    int
	jobs       string
	total      int
}

type fakeGitHub struct {
	t      *testing.T
	dir    string
	pushed map[string]int
	last   map[string]fakePush
	prs    []fakePR
}

func (g fakeGitHub) api(endpoint string) ([]byte, error) {
	if sha, ok := strings.CutPrefix(endpoint, "repos/swizzin/s5n/git/commits/"); ok {
		ids := strings.Fields(gitIn(g.t, g.dir, "show", "-s", "--format=%T %P", sha))
		return json.Marshal(map[string]any{
			"tree":    map[string]string{"sha": ids[0]},
			"parents": []map[string]string{{"sha": ids[1]}},
		})
	}
	if strings.HasPrefix(endpoint, "repos/swizzin/s5n/actions/runs/99/jobs?") {
		for _, p := range g.last {
			return []byte(fmt.Sprintf(`{"total_count":%d,"jobs":[%s]}`, p.total, p.jobs)), nil
		}
	}
	if pair, ok := strings.CutPrefix(endpoint, "repos/swizzin/s5n/compare/"); ok {
		pair, _, _ = strings.Cut(pair, "?")
		base, head, _ := strings.Cut(pair, "...")
		return json.Marshal(map[string]any{
			"merge_base_commit": map[string]string{"sha": gitIn(g.t, g.dir, "merge-base", base, head)},
		})
	}
	sha := shaFromEndpoint(endpoint)
	switch {
	case strings.Contains(endpoint, "event=push"):
		if id, ok := g.pushed[sha]; ok {
			return []byte(pushRuns(id, "main", sha, "completed", "success")), nil
		}
		if p, ok := g.last[sha]; ok {
			return json.Marshal(map[string]any{"workflow_runs": []map[string]any{{
				"id": 99, "event": "push", "head_branch": "main", "head_sha": sha,
				"status": p.status, "conclusion": p.conclusion, "run_attempt": p.attempt,
			}}})
		}
		return []byte(`{"workflow_runs":[]}`), nil
	case strings.Contains(endpoint, "event=pull_request"):
		runs := []map[string]any{}
		for _, p := range g.prs {
			if p.head != sha {
				continue
			}
			for _, r := range p.runs {
				runs = append(runs, map[string]any{
					"id": r.id, "event": "pull_request", "head_sha": sha, "status": r.status, "conclusion": r.conclusion,
					"referenced_workflows": []map[string]string{{
						"path": "swizzin/s5n/.github/workflows/test.yaml@" + r.tested, "ref": r.ref, "sha": r.tested,
					}},
				})
			}
		}
		return json.Marshal(map[string]any{"workflow_runs": runs})
	case strings.Contains(endpoint, "/pulls"):
		pulls := []map[string]any{}
		for _, p := range g.prs {
			if p.mergeCommit != sha && p.head != sha {
				continue
			}
			pull := map[string]any{
				"number": p.number, "merge_commit_sha": p.mergeCommit, "merged_at": "2026-12-28T00:00:00Z",
				"base": map[string]string{"ref": p.baseRef, "sha": ""}, "head": map[string]string{"sha": p.head},
			}
			if p.unmerged {
				pull["merged_at"] = nil
			}
			pulls = append(pulls, pull)
		}
		return json.Marshal(pulls)
	}
	return nil, fmt.Errorf("unexpected endpoint %s", endpoint)
}

func commitFile(t *testing.T, dir, name string) string {
	t.Helper()
	if err := os.WriteFile(filepath.Join(dir, name), []byte(name), 0o600); err != nil {
		t.Fatal(err)
	}
	gitIn(t, dir, "add", name)
	return commit(t, dir, name)
}

func mergeOf(t *testing.T, dir, base, head string) string {
	t.Helper()
	gitIn(t, dir, "checkout", "-q", "--detach", base)
	gitIn(t, dir, "merge", "-q", "--no-ff", "-m", "merge", head)
	return gitIn(t, dir, "rev-parse", "HEAD")
}

func TestMergedPullRequest(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	base := commitFile(t, dir, "base")
	head := commitFile(t, dir, "one")
	gitIn(t, dir, "checkout", "-q", "--detach", base)
	other := commitFile(t, dir, "two")
	tested := mergeOf(t, dir, base, head)
	landed := mergeOf(t, dir, base, head)
	if tested == landed {
		gitIn(t, dir, "commit", "-q", "--amend", "-m", "landed")
		landed = gitIn(t, dir, "rev-parse", "HEAD")
	}
	otherTested := mergeOf(t, dir, base, other)
	gitIn(t, dir, "checkout", "-q", "--detach", landed)
	next := commitFile(t, dir, "three")
	nextTested := mergeOf(t, dir, landed, next)
	gitIn(t, dir, "commit", "-q", "--amend", "-m", "third landed")
	third := gitIn(t, dir, "rev-parse", "HEAD")
	otherSame := mergeOf(t, dir, landed, other)
	gitIn(t, dir, "commit", "-q", "--amend", "-m", "second landed")
	second := gitIn(t, dir, "rev-parse", "HEAD")
	sideBase := mergeOf(t, dir, other, head)

	green := func(id, number int, sha string) fakeRun {
		return fakeRun{id: id, status: "completed", conclusion: "success", ref: fmt.Sprintf("refs/pull/%d/merge", number), tested: sha}
	}
	first := fakePR{number: 1, head: head, baseRef: "main", mergeCommit: landed, runs: []fakeRun{green(11, 1, tested)}}
	with := func(change func(*fakePR)) fakePR {
		p := first
		change(&p)
		return p
	}
	atBase := map[string]int{base: 100}
	cases := []struct {
		name   string
		commit string
		pushed map[string]int
		prs    []fakePR
		want   string
	}{
		{"the same tree on a proven parent", landed, atBase, []fakePR{first}, "run 11: pull request #1 tested the same tree"},
		{"two merges in a row", third, atBase, []fakePR{first, {
			number: 3, head: next, baseRef: "main", mergeCommit: third, runs: []fakeRun{green(13, 3, nextTested)},
		}}, "run 13: pull request #3 tested the same tree"},
		{"a branch without its parent commit", second, map[string]int{landed: 101}, []fakePR{{
			number: 2, head: other, baseRef: "main", mergeCommit: second, runs: []fakeRun{green(12, 2, otherSame)},
		}}, ""},
		{"an unproven parent", landed, nil, []fakePR{first}, ""},
		{"an unproven commit between", third, atBase, []fakePR{{
			number: 3, head: next, baseRef: "main", mergeCommit: third, runs: []fakeRun{green(13, 3, nextTested)},
		}}, ""},
		{"main gained other files after the run", second, map[string]int{landed: 101}, []fakePR{{
			number: 2, head: other, baseRef: "main", mergeCommit: second, runs: []fakeRun{green(12, 2, otherTested)},
		}}, ""},
		{"the same tree tested on another base", second, map[string]int{landed: 101}, []fakePR{{
			number: 2, head: other, baseRef: "main", mergeCommit: second, runs: []fakeRun{green(12, 2, sideBase)},
		}}, ""},
		{"a later run failed", landed, atBase, []fakePR{with(func(p *fakePR) {
			p.runs = []fakeRun{green(11, 1, tested), {id: 12, status: "completed", conclusion: "failure", ref: "refs/pull/1/merge", tested: tested}}
		})}, ""},
		{"a later run is going", landed, atBase, []fakePR{with(func(p *fakePR) {
			p.runs = []fakeRun{{id: 12, status: "in_progress", ref: "refs/pull/1/merge", tested: tested}, green(11, 1, tested)}
		})}, ""},
		{"the run was another pull request's", landed, atBase, []fakePR{with(func(p *fakePR) {
			p.runs = []fakeRun{green(11, 9, tested)}
		})}, ""},
		{"a pull request into a release branch", landed, atBase, []fakePR{with(func(p *fakePR) { p.baseRef = "release/0.9" })}, ""},
		{"a pull request that never merged", landed, atBase, []fakePR{with(func(p *fakePR) { p.unmerged = true })}, ""},
		{"another commit merged it", landed, atBase, []fakePR{with(func(p *fakePR) { p.head, p.mergeCommit = landed, second })}, ""},
		{"no run", landed, atBase, []fakePR{with(func(p *fakePR) { p.runs = nil })}, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			g := fakeGitHub{t: t, dir: dir, pushed: tc.pushed, prs: tc.prs}
			code := run([]string{"check", tc.commit}, &out, &errOut, options{root: dir, repo: "swizzin/s5n", api: g.api})
			wantCode, wantOut := 0, tc.want+"\n"
			if tc.want == "" {
				wantCode, wantOut = 1, ""
			}
			if code != wantCode || out.String() != wantOut {
				t.Fatalf("exit %d, stdout %q; want %d, %q; stderr %q", code, out.String(), wantCode, wantOut, errOut.String())
			}
		})
	}
}

func TestRebaseMerge(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	base := commitFile(t, dir, "base")
	commitFile(t, dir, "one")
	head := commitFile(t, dir, "two")
	tested := mergeOf(t, dir, base, head)
	gitIn(t, dir, "checkout", "-q", "--detach", base)
	commitFile(t, dir, "one")
	gitIn(t, dir, "commit", "-q", "--amend", "-m", "one landed")
	below := gitIn(t, dir, "rev-parse", "HEAD")
	commitFile(t, dir, "two")
	gitIn(t, dir, "commit", "-q", "--amend", "-m", "two landed")
	landed := gitIn(t, dir, "rev-parse", "HEAD")
	more := commitFile(t, dir, "three")
	pr := fakePR{number: 1, head: head, baseRef: "main", mergeCommit: landed, runs: []fakeRun{{
		id: 11, status: "completed", conclusion: "success", ref: "refs/pull/1/merge", tested: tested,
	}}}
	moved := pr
	moved.mergeCommit = more
	for _, tc := range []struct {
		name, mode, commit string
		pushed             map[string]int
		last               map[string]fakePush
		pr                 fakePR
		want               string
	}{
		{"two commits on a proven one", "check", landed, map[string]int{base: 100}, nil, pr, "run 11: pull request #1 tested the same tree"},
		{"it is the base", "base", landed, map[string]int{base: 100}, nil, pr, landed},
		{"the commit it was tested on isn't proven", "check", landed, nil, nil, pr, ""},
		{"only the commit between is proven", "check", landed, map[string]int{below: 100}, nil, pr, ""},
		{"its own push run failed", "check", landed, map[string]int{base: 100}, map[string]fakePush{landed: {"completed", "failure", 1, "", 0}}, pr, ""},
		{"a push run failed on the commit between", "check", landed, map[string]int{base: 100}, map[string]fakePush{below: {"completed", "failure", 1, "", 0}}, pr, ""},
		{"the base is then the commit it was tested on", "base", landed, map[string]int{base: 100}, map[string]fakePush{below: {"completed", "failure", 1, "", 0}}, pr, base},
		{"the first of the two alone", "check", below, map[string]int{base: 100}, nil, pr, ""},
		{"another file landed with it", "check", more, map[string]int{base: 100}, nil, moved, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var out, errOut bytes.Buffer
			g := fakeGitHub{t: t, dir: dir, pushed: tc.pushed, last: tc.last, prs: []fakePR{tc.pr}}
			run([]string{tc.mode, tc.commit}, &out, &errOut, options{root: dir, repo: "swizzin/s5n", api: g.api})
			if got := strings.TrimSpace(out.String()); got != tc.want {
				t.Fatalf("stdout %q, want %q; stderr %q", got, tc.want, errOut.String())
			}
		})
	}
}

func TestReleaseBranch(t *testing.T) {
	const branch = "release/0.9"
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", branch)
	base := commitFile(t, dir, "base")
	head := commitFile(t, dir, "one")
	tested := mergeOf(t, dir, base, head)
	gitIn(t, dir, "commit", "-q", "--amend", "-m", "landed")
	landed := gitIn(t, dir, "rev-parse", "HEAD")
	merged := func(into string) []fakePR {
		return []fakePR{{
			number: 1, head: head, baseRef: into, mergeCommit: landed,
			runs: []fakeRun{{id: 11, status: "completed", conclusion: "success", ref: "refs/pull/1/merge", tested: tested}},
		}}
	}
	cases := []struct {
		name, parentRan, into string
		args                  []string
		want                  int
	}{
		{"a merge into the named branch", branch, branch, []string{"check", landed, branch}, 0},
		{"a parent tested on main only", "main", branch, []string{"check", landed, branch}, 1},
		{"a pull request into main", branch, "main", []string{"check", landed, branch}, 1},
		{"no branch means main", branch, branch, []string{"check", landed}, 1},
		{"an empty branch", branch, branch, []string{"check", landed, ""}, 2},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			g := fakeGitHub{t: t, dir: dir, prs: merged(tc.into)}
			api := func(endpoint string) ([]byte, error) {
				if strings.Contains(endpoint, "event=push") && strings.Contains(endpoint, base) {
					return []byte(pushRuns(100, tc.parentRan, base, "completed", "success")), nil
				}
				return g.api(endpoint)
			}
			var out, errOut bytes.Buffer
			if code := run(tc.args, &out, &errOut, options{root: dir, repo: "swizzin/s5n", api: api}); code != tc.want {
				t.Fatalf("exit %d, want %d; stdout %q stderr %q", code, tc.want, out.String(), errOut.String())
			}
		})
	}
}

func TestMergedPullRequestAfterAPushRun(t *testing.T) {
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	base := commitFile(t, dir, "base")
	head := commitFile(t, dir, "one")
	tested := mergeOf(t, dir, base, head)
	gitIn(t, dir, "commit", "-q", "--amend", "-m", "landed")
	landed := gitIn(t, dir, "rev-parse", "HEAD")
	const goFailed = `{"name":"test / go","conclusion":"failure"}`
	const cancelled = `{"name":"test / changes","conclusion":"cancelled"},{"name":"test / images","conclusion":"cancelled"},{"name":"test / go","conclusion":"skipped"},{"name":"test / lint","conclusion":"success"},{"name":"ci-passed","conclusion":"failure"}`
	cases := map[string]struct {
		push fakePush
		want int
	}{
		"cancelled":                    {fakePush{"completed", "cancelled", 1, cancelled, 5}, 0},
		"a test job timed out":         {fakePush{"completed", "cancelled", 1, `{"name":"test / e2e-box (preinstalled)","conclusion":"cancelled"}`, 1}, 1},
		"cancelled after a job failed": {fakePush{"completed", "cancelled", 1, goFailed, 1}, 1},
		"cancelled with unread jobs":   {fakePush{"completed", "cancelled", 1, cancelled, 101}, 1},
		"failed":                       {fakePush{"completed", "failure", 1, goFailed, 1}, 1},
		"timed out":                    {fakePush{"completed", "timed_out", 1, "", 0}, 1},
		"going":                        {fakePush{"in_progress", "", 1, `{"name":"test / changes","conclusion":null}`, 1}, 0},
		"going after a job failed":     {fakePush{"in_progress", "", 1, goFailed, 1}, 1},
		"rerun going":                  {fakePush{"in_progress", "", 2, "", 0}, 1},
		"rerun queued":                 {fakePush{"queued", "", 2, "", 0}, 1},
		"rerun cancelled":              {fakePush{"completed", "cancelled", 2, cancelled, 5}, 1},
		"rerun green":                  {fakePush{"completed", "success", 2, "", 0}, 0},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			g := fakeGitHub{t: t, dir: dir, pushed: map[string]int{base: 100}, last: map[string]fakePush{landed: tc.push}, prs: []fakePR{{
				number: 1, head: head, baseRef: "main", mergeCommit: landed,
				runs: []fakeRun{{id: 11, status: "completed", conclusion: "success", ref: "refs/pull/1/merge", tested: tested}},
			}}}
			var out, errOut bytes.Buffer
			if code := run([]string{"check", landed}, &out, &errOut, options{root: dir, repo: "swizzin/s5n", api: g.api}); code != tc.want {
				t.Fatalf("exit %d, want %d; stdout %q stderr %q", code, tc.want, out.String(), errOut.String())
			}
		})
	}
}
