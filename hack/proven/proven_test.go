package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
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
