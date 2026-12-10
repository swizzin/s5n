package main

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// TestMain clears every GIT_* the test process inherited before any test runs.
// Under a hook or a rebase, GIT_DIR and GIT_INDEX_FILE name the outer
// repository, and the git these tests run -- init, commit, diff -- would follow
// them out of the fixture directory into it.
func TestMain(m *testing.M) {
	for _, kv := range os.Environ() {
		if k, _, _ := strings.Cut(kv, "="); strings.HasPrefix(k, "GIT_") {
			_ = os.Unsetenv(k)
		}
	}
	os.Exit(m.Run())
}

// gitIn runs git in a fixture repository, with the environment pinned so the
// test neither reads nor needs the developer's config.
func gitIn(t *testing.T, dir string, args ...string) {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=changes test", "GIT_AUTHOR_EMAIL=test@example.com",
		"GIT_COMMITTER_NAME=changes test", "GIT_COMMITTER_EMAIL=test@example.com",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null",
	)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("git %s: %v: %s", strings.Join(args, " "), err, out)
	}
}

// headOf is a fixture repository's HEAD.
func headOf(t *testing.T, dir string) string {
	t.Helper()
	out, err := exec.Command("git", "-C", dir, "rev-parse", "HEAD").Output()
	if err != nil {
		t.Fatalf("rev-parse HEAD: %v", err)
	}
	return strings.TrimSpace(string(out))
}

func writeFile(t *testing.T, dir, path, body string) {
	t.Helper()
	full := filepath.Join(dir, path)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func commitAll(t *testing.T, dir, msg string) {
	t.Helper()
	gitIn(t, dir, "add", "-A")
	gitIn(t, dir, "commit", "-q", "-m", msg)
}

// renovateConfig is the file main takes that a release does not ship and an e2e cannot
// assert: Renovate reads it, nothing else does.
const renovateConfig = ".github/renovate.json"

// testCatalog is the apps these tests may select, by the names the chart declares.
const testCatalog = `apps:
  bazarr:
    description: subtitles
  deluge:
    description: a client
  qbittorrent:
    description: a torrent client
  radarr:
    description: films
  sonarr:
    description: tv
`

// variantsFixture is a variants.yaml with one entry per app, each with a digest.
func variantsFixture(sonarr, radarr string) string {
	return "sonarr:\n  default:\n    repository: registry.example.com/sonarr\n    digest: " + sonarr + "\n" +
		"radarr:\n  default:\n    repository: registry.example.com/radarr\n    digest: " + radarr + "\n"
}

// zenFixture is qBittorrent's block: the build a box runs by default and the Zen 3 profile
// beside it, whose bytes the e2e cannot run (SIGILL off a Zen 3 CPU) and which is still
// qBittorrent's entry.
func zenFixture(znver3 string) string {
	return "qbittorrent:\n  default:\n    repository: registry.example.com/qbittorrent\n" +
		"    tag: \"5.3.1-lt2.1\"\n    digest: sha256:aa\n" +
		"  lt1.2-10g-znver3:\n    repository: registry.example.com/qbittorrent\n" +
		"    tag: \"5.3.1-lt1.2-10g-znver3\"\n    digest: " + znver3 + "\n"
}

// platformFixture is platform.yaml: k0s and a chart pin, one per datasource shape.
func platformFixture(k0s string) string {
	return "k0s: " + k0s + "       # renovate: datasource=github-releases depName=k0sproject/k0s\n" +
		"metallb: 0.16.2   # renovate: datasource=helm depName=metallb\n"
}

// valuesFixture is a values.yaml with a fact outside the apps and one entry per app.
func valuesFixture(sonarrEnabled bool) string {
	return "global:\n  data:\n    path: /data\napps:\n  sonarr:\n    enabled: " +
		map[bool]string{true: "true", false: "false"}[sonarrEnabled] + "\n  radarr:\n    enabled: true\n"
}

// newRepo seeds a fixture with one commit holding a Go file, a doc and the chart files a
// selection reads.
func newRepo(t *testing.T) (string, string) {
	t.Helper()
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "develop")
	writeFile(t, dir, "code.go", "package main\n")
	writeFile(t, dir, "docs/guide.md", "one\n")
	writeFile(t, dir, "charts/s5n/catalog.yaml", testCatalog)
	writeFile(t, dir, "charts/s5n/variants.yaml", variantsFixture("sha256:aa", "sha256:bb"))
	writeFile(t, dir, "charts/s5n/values.yaml", valuesFixture(true))
	writeFile(t, dir, "charts/s5n/platform.yaml", platformFixture("v1.37.2+k0s.1"))
	commitAll(t, dir, "seed")
	return dir, headOf(t, dir)
}

// TestParseNameStatus pins the wire format `git diff --name-status -z` writes:
// a rename carries two paths, and reading only the second is how a file moved
// out of docs/ would pass for documentation.
func TestParseNameStatus(t *testing.T) {
	out := "M\x00README.md\x00R100\x00docs/box.md\x00box.txt\x00D\x00internal/x.go\x00"
	got, err := parseNameStatus(out)
	if err != nil {
		t.Fatal(err)
	}
	want := []change{
		{status: 'M', path: "README.md"},
		{status: 'R', old: "docs/box.md", path: "box.txt"},
		{status: 'D', path: "internal/x.go"},
	}
	if len(got) != len(want) {
		t.Fatalf("parsed %d changes, want %d: %+v", len(got), len(want), got)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Errorf("change %d = %+v, want %+v", i, got[i], want[i])
		}
	}
}

// fakeFiles is a selector over files held in memory, keyed "rev:path": one diff of two
// revisions, without a repository.
func fakeFiles(files map[string]string) selector {
	return selector{read: func(rev, path string) ([]byte, error) {
		body, ok := files[rev+":"+path]
		if !ok {
			return nil, nil
		}
		return []byte(body), nil
	}}
}

// TestTheSelectionRule is the case table for the allowlist itself: a path selects the
// apps it belongs to, one on no rule selects everything, and documentation selects
// nothing.
func TestTheSelectionRule(t *testing.T) {
	files := map[string]string{
		"base:charts/s5n/catalog.yaml": testCatalog,
		"head:charts/s5n/catalog.yaml": testCatalog,
	}
	for _, tc := range []struct {
		name string
		path string
		want []string // nil and all false is the e2e skipped
		all  bool
	}{
		{"an app's e2e file", "hack/e2e/apps/sonarr.sh", []string{"sonarr"}, false},
		{"an app's wiring step", "internal/wiring/bazarr.go", []string{"bazarr"}, false},
		{"an app's migration", "internal/migrate/deluge/rewrite.go", []string{"deluge"}, false},
		{"a renamed migration directory", "internal/migrate/qbit/read.go", []string{"qbittorrent"}, false},
		{"a shared migration", "internal/migrate/arr/arr.go", []string{"lidarr", "prowlarr", "radarr", "sonarr"}, false},
		{"a config seeder", "internal/bazconf/conf.go", []string{"bazarr"}, false},
		{"the wiring Job itself", "internal/wiring/wiring.go", nil, true},
		{"the one pod spec", "charts/s5n/templates/workloads.yaml", nil, true},
		{"the platform", "internal/platform/envoy.go", nil, true},
		{"this command", "hack/changes/select.go", nil, true},
		{"an app's own file outside the allowlist", "internal/migrate/plan/plan.go", nil, true},
		{"a doc", "docs/box.md", nil, false},
		{"the website", "site/src/pages/index.astro", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := fakeFiles(files).decide([]change{{status: 'M', path: tc.path}}, "base", "head", true)
			if v.All != tc.all {
				t.Fatalf("%s selected All=%t, want %t (%s)", tc.path, v.All, tc.all, v.Reason)
			}
			if got := strings.Join(v.Apps, " "); got != strings.Join(tc.want, " ") {
				t.Errorf("%s selected %q, want %q", tc.path, got, strings.Join(tc.want, " "))
			}
			wantRun := tc.all || len(tc.want) > 0
			if v.Run != wantRun {
				t.Errorf("%s: Run=%t, want %t", tc.path, v.Run, wantRun)
			}
			if v.Reason == "" {
				t.Error("no reason for the log")
			}
		})
	}
}

// TestDocumentationOnlyIsSkipped: the skip is the case this command exists for, and one
// code path beside the docs is enough to run it.
func TestDocumentationOnlyIsSkipped(t *testing.T) {
	v := fakeFiles(nil).decide([]change{
		{status: 'M', path: "README.md"},
		{status: 'A', path: "docs/box.md"},
		{status: 'M', path: "docs/brand/logo.svg"},
		{status: 'R', old: "docs/one.md", path: "docs/two.md"},
	}, "base", "head", true)
	if v.Run {
		t.Fatalf("documentation only ran the e2e: %s", v.Reason)
	}
	if v.All {
		t.Error("a skipped run may not select every app")
	}
	if v.Reason == "" {
		t.Fatal("no reason for the log")
	}
}

// TestARenameOutOfDocsRunsTheE2E: a doc that became code changes what an e2e reads, so
// both sides of a rename count.
func TestARenameOutOfDocsRunsTheE2E(t *testing.T) {
	v := fakeFiles(map[string]string{
		"base:charts/s5n/catalog.yaml": testCatalog,
		"head:charts/s5n/catalog.yaml": testCatalog,
	}).decide([]change{{status: 'R', old: "docs/box.md", path: "box.txt"}}, "base", "head", true)
	if !v.Run || !v.All {
		t.Fatalf("a rename out of docs = %+v, want every app", v)
	}
}

// TestChartFilesReadAsAParsedDiff is the rule that keeps a Renovate bump cheap: the app
// whose entry differs is selected, and a comment, a re-indent or a reordering beside it
// is not a change at all.
func TestChartFilesReadAsAParsedDiff(t *testing.T) {
	for _, tc := range []struct {
		name       string
		file       string
		base, head string
		want       []string
		all        bool
	}{
		{
			name: "a digest bump under one app in variants.yaml",
			file: "charts/s5n/variants.yaml",
			base: variantsFixture("sha256:aa", "sha256:bb"),
			head: variantsFixture("sha256:cc", "sha256:bb"),
			want: []string{"sonarr"},
		},
		{
			name: "a comment in an app's entry",
			file: "charts/s5n/variants.yaml",
			base: variantsFixture("sha256:aa", "sha256:bb"),
			head: strings.Replace(variantsFixture("sha256:aa", "sha256:bb"),
				"  default:\n    repository: registry.example.com/sonarr",
				"  default:\n    # the project's own build\n    repository: registry.example.com/sonarr", 1),
		},
		{
			name: "two apps' entries",
			file: "charts/s5n/variants.yaml",
			base: variantsFixture("sha256:aa", "sha256:bb"),
			head: variantsFixture("sha256:cc", "sha256:dd"),
			want: []string{"radarr", "sonarr"},
		},
		{
			name: "an app's entry in values.yaml",
			file: "charts/s5n/values.yaml",
			base: valuesFixture(true),
			head: valuesFixture(false),
			want: []string{"sonarr"},
		},
		{
			name: "a hunk outside any app key in values.yaml",
			file: "charts/s5n/values.yaml",
			base: valuesFixture(true),
			head: strings.Replace(valuesFixture(true), "path: /data", "path: /srv/data", 1),
			all:  true,
		},
		{
			name: "an app's entry in the schema",
			file: "charts/s5n/values.schema.json",
			base: `{"properties": {"apps": {"properties": {"sonarr": {"type": "object", "description": "tv"}}}}}`,
			head: `{"properties": {"apps": {"properties": {"sonarr": {"type": "object", "description": "the tv grabber"}}}}}`,
			want: []string{"sonarr"},
		},
		{
			name: "the schema's shared definitions",
			file: "charts/s5n/values.schema.json",
			base: `{"properties": {"apps": {"properties": {"sonarr": {"type": "object"}}}}, "definitions": {"image": {"type": "object"}}}`,
			head: `{"properties": {"apps": {"properties": {"sonarr": {"type": "object"}}}}, "definitions": {"image": {"type": "string"}}}`,
			all:  true,
		},
		{
			name: "an app the catalog does not have",
			file: "charts/s5n/variants.yaml",
			base: variantsFixture("sha256:aa", "sha256:bb"),
			head: variantsFixture("sha256:aa", "sha256:bb") + "gone:\n  default:\n    digest: sha256:cc\n",
			all:  true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := fakeFiles(map[string]string{
				"base:charts/s5n/catalog.yaml": testCatalog,
				"head:charts/s5n/catalog.yaml": testCatalog,
				"base:" + tc.file:              tc.base,
				"head:" + tc.file:              tc.head,
			}).decide([]change{{status: 'M', path: tc.file}}, "base", "head", true)
			if v.All != tc.all {
				t.Fatalf("All=%t, want %t (%s)", v.All, tc.all, v.Reason)
			}
			if got := strings.Join(v.Apps, " "); got != strings.Join(tc.want, " ") {
				t.Errorf("selected %q, want %q (%s)", got, strings.Join(tc.want, " "), v.Reason)
			}
			if wantRun := tc.all || len(tc.want) > 0; v.Run != wantRun {
				t.Errorf("Run=%t, want %t (%s)", v.Run, wantRun, v.Reason)
			}
		})
	}
}

// TestAChartFileAddedOrDeletedRunsEverything: there is no entry to compare when the file
// is on one side only, and every app it named is a decision.
func TestAChartFileAddedOrDeletedRunsEverything(t *testing.T) {
	files := map[string]string{"base:charts/s5n/catalog.yaml": testCatalog, "head:charts/s5n/catalog.yaml": testCatalog}
	for _, status := range []byte{'A', 'D'} {
		v := fakeFiles(files).decide([]change{{status: status, path: "charts/s5n/variants.yaml"}}, "base", "head", true)
		if !v.All {
			t.Errorf("status %c on variants.yaml = %+v, want every app", status, v)
		}
	}
}

// TestNoCatalogRunsEverything: a selection may only name an app the head chart declares,
// and a catalog that cannot be read is nothing to scope on.
func TestNoCatalogRunsEverything(t *testing.T) {
	v := fakeFiles(nil).decide([]change{{status: 'M', path: "hack/e2e/apps/sonarr.sh"}}, "base", "head", true)
	if !v.Run || !v.All {
		t.Fatalf("no catalog = %+v, want every app", v)
	}
}

// TestADigestBumpSelectsItsApp is the same case through git: what a Renovate pull request
// looks like to the command, variants.yaml read as a document rather than as lines.
func TestADigestBumpSelectsItsApp(t *testing.T) {
	dir, seed := newRepo(t)
	gitIn(t, dir, "checkout", "-q", "-b", "renovate-sonarr")
	writeFile(t, dir, "charts/s5n/variants.yaml", variantsFixture("sha256:cc", "sha256:bb"))
	writeFile(t, dir, "charts/s5n/values.yaml", valuesFixture(false))
	commitAll(t, dir, "renovate: sonarr")
	v, err := (repo{root: dir}).pr(seed, headOf(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if !v.Run || v.All || strings.Join(v.Apps, " ") != "sonarr" {
		t.Fatalf("a digest bump = %+v, want sonarr's cell alone", v)
	}
	if !strings.Contains(v.Reason, "selection: sonarr") {
		t.Errorf("the log does not name the selection:\n%s", v.Reason)
	}
	if !strings.Contains(v.Reason, "platform: skipped") {
		t.Errorf("the log does not skip the platform scenarios:\n%s", v.Reason)
	}
	if !strings.Contains(v.Reason, "charts/s5n/variants.yaml -> sonarr") {
		t.Errorf("the log does not name the changed app entry:\n%s", v.Reason)
	}
	if !strings.Contains(v.Reason, "apps.sonarr") {
		t.Errorf("the log does not name where in values.yaml the entry is:\n%s", v.Reason)
	}
}

// TestAPodChangeRunsEverything is the safe default: the one pod spec draws every app, so
// no selection may narrow it.
func TestAPodChangeRunsEverything(t *testing.T) {
	dir, seed := newRepo(t)
	gitIn(t, dir, "checkout", "-q", "-b", "a-pod")
	writeFile(t, dir, "charts/s5n/templates/workloads.yaml", "kind: Deployment\n")
	commitAll(t, dir, "a pod")
	v, err := (repo{root: dir}).pr(seed, headOf(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if !v.Run || !v.All || len(v.Apps) != 0 {
		t.Fatalf("a pod change = %+v, want every app", v)
	}
	if !strings.Contains(v.Reason, "not on the allowlist") {
		t.Errorf("the log does not say why:\n%s", v.Reason)
	}
}

// TestE2EFromGit is the wrapper's half: what a real push looks like to the
// command, including the cases where it must not claim to know.
func TestE2EFromGit(t *testing.T) {
	dir, seed := newRepo(t)
	repo := repo{root: dir}

	// A branch's first push, as GitHub reports it: no base commit at all.
	if v, err := repo.e2e(strings.Repeat("0", 40), seed); err != nil || !v.Run || !v.All {
		t.Fatalf("all-zero base: %+v, %v; want the e2e to run", v, err)
	}

	// One documentation commit: the skip this exists for.
	writeFile(t, dir, "docs/guide.md", "two\n")
	commitAll(t, dir, "docs: a second paragraph")
	docs := headOf(t, dir)
	if v, err := repo.e2e(seed, docs); err != nil || v.Run {
		t.Fatalf("documentation only: %+v, %v; want the e2e skipped", v, err)
	}

	// One app's file on top of it: a push to develop is still everything.
	writeFile(t, dir, "hack/e2e/apps/sonarr.sh", "values() { :; }\n")
	writeFile(t, dir, "charts/s5n/catalog.yaml", testCatalog)
	commitAll(t, dir, "sonarr: a comment")
	scoped := headOf(t, dir)
	if v, err := repo.e2e(docs, scoped); err != nil || !v.Run || !v.All {
		t.Fatalf("a push of one app's file: %+v, %v; want every app", v, err)
	}
	// The same commit as a pull request: only that app's cell and groups.
	if v, err := repo.pr(docs, scoped); err != nil || !v.Run || v.All || strings.Join(v.Apps, " ") != "sonarr" {
		t.Fatalf("a pull request of one app's file: %+v, %v; want sonarr alone", v, err)
	}

	// One code commit on top of it: the diff spans both, and a path that is
	// not on the allowlist runs everything.
	writeFile(t, dir, "code.go", "package main\n\n// more\n")
	commitAll(t, dir, "code: a line")
	code := headOf(t, dir)
	if v, err := repo.e2e(seed, code); err != nil || !v.Run || !v.All {
		t.Fatalf("doc then code: %+v, %v; want the e2e to run", v, err)
	}

	// Nothing between base and head: no evidence to skip on.
	if v, err := repo.e2e(code, code); err != nil || !v.Run || !v.All {
		t.Fatalf("empty diff: %+v, %v; want the e2e to run", v, err)
	}

	// A force push: the base is still an object here, but head does not
	// descend from it.
	gitIn(t, dir, "commit", "-q", "--amend", "-m", "code: a line, rewritten")
	rewritten := headOf(t, dir)
	if v, err := repo.e2e(code, rewritten); err != nil || !v.Run || !v.All {
		t.Fatalf("force push: %+v, %v; want the e2e to run", v, err)
	}

	// A base this checkout does not have: nothing to diff, so nothing to skip.
	if v, err := repo.e2e(strings.Repeat("a", 40), rewritten); err != nil || !v.Run || !v.All {
		t.Fatalf("unknown base: %+v, %v; want the e2e to run", v, err)
	}
}

// TestPRFromGit is a pull request's half: the base is the merge base of its two
// shas, so code develop gained after the branch point is not the pull request's
// to answer for.
func TestPRFromGit(t *testing.T) {
	dir, seed := newRepo(t)
	r := repo{root: dir}

	// The branch: one documentation commit off the seed.
	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	writeFile(t, dir, "docs/guide.md", "two\n")
	commitAll(t, dir, "docs: a second paragraph")
	docs := headOf(t, dir)

	// develop moves on with code while the pull request is open, so its tip is
	// not an ancestor of the branch's head and a two-dot diff would be empty.
	gitIn(t, dir, "checkout", "-q", "develop")
	writeFile(t, dir, "code.go", "package main\n\n// more\n")
	commitAll(t, dir, "code: a line")
	develop := headOf(t, dir)

	if v, err := r.pr(develop, docs); err != nil || v.Run {
		t.Fatalf("documentation-only pull request: %+v, %v; want the e2e skipped", v, err)
	}

	// The same branch with one app's commit: the merge base still is the seed,
	// and the app's entry is the pull request's own.
	gitIn(t, dir, "checkout", "-q", "feature")
	writeFile(t, dir, "internal/migrate/deluge/rewrite.go", "package deluge\n")
	commitAll(t, dir, "deluge: a rewriter")
	app := headOf(t, dir)
	if v, err := r.pr(develop, app); err != nil || !v.Run || v.All || strings.Join(v.Apps, " ") != "deluge" {
		t.Fatalf("an app's pull request: %+v, %v; want deluge alone", v, err)
	}

	// Nothing between the branch point and the head: no evidence to skip on.
	if v, err := r.pr(seed, seed); err != nil || !v.Run || !v.All {
		t.Fatalf("empty diff: %+v, %v; want the e2e to run", v, err)
	}

	// Shas the event did not carry: an unset base is not a branch point.
	if v, err := r.pr("", docs); err != nil || !v.Run || !v.All {
		t.Fatalf("no base sha: %+v, %v; want the e2e to run", v, err)
	}
	if v, err := r.pr(develop, strings.Repeat("0", 40)); err != nil || !v.Run || !v.All {
		t.Fatalf("all-zero head: %+v, %v; want the e2e to run", v, err)
	}

	// A base this checkout does not have: nothing to diff, so nothing to skip.
	if v, err := r.pr(strings.Repeat("a", 40), docs); err != nil || !v.Run || !v.All {
		t.Fatalf("unknown base: %+v, %v; want the e2e to run", v, err)
	}

	// Unrelated histories: no merge base to diff from.
	gitIn(t, dir, "checkout", "-q", "--orphan", "stranger")
	commitAll(t, dir, "an unrelated root")
	if v, err := r.pr(develop, headOf(t, dir)); err != nil || !v.Run || !v.All {
		t.Fatalf("no merge base: %+v, %v; want the e2e to run", v, err)
	}
}

// TestE2ERenameOutOfDocs is the case that reads both sides of a rename: git
// lists only the new path for an ordinary diff, so a doc that became code must
// still run the e2e.
func TestE2ERenameOutOfDocs(t *testing.T) {
	dir, seed := newRepo(t)
	gitIn(t, dir, "mv", "docs/guide.md", "GUIDE.txt")
	commitAll(t, dir, "move the guide out of docs")
	if v, err := (repo{root: dir}).e2e(seed, headOf(t, dir)); err != nil || !v.Run || !v.All {
		t.Fatalf("rename out of docs: %+v, %v; want the e2e to run", v, err)
	}
}

// TestVerdictLine pins the contract with the workflow: KEY=VALUE for
// $GITHUB_OUTPUT, one per line, and an empty apps is every app.
func TestVerdictLine(t *testing.T) {
	if got := verdictLine(everything("x")); got != "e2e=true\napps=\nplatform=true\ncells=true\n" {
		t.Errorf("verdictLine(everything) = %q", got)
	}
	if got := verdictLine(Verdict{Run: true, Apps: []string{"radarr", "sonarr"}, Cells: true}); got != "e2e=true\napps=radarr sonarr\nplatform=false\ncells=true\n" {
		t.Errorf("verdictLine(scoped) = %q", got)
	}
	// A platform-only bump: the platform scenarios and no cell.
	if got := verdictLine(Verdict{Run: true, Platform: true}); got != "e2e=true\napps=\nplatform=true\ncells=false\n" {
		t.Errorf("verdictLine(platform only) = %q", got)
	}
	if got := verdictLine(Verdict{}); got != "e2e=false\napps=\nplatform=false\ncells=false\n" {
		t.Errorf("verdictLine(skipped) = %q", got)
	}
}

// bumpBase is the chart a bump pull request starts from: the catalog, every app image in
// variants.yaml, and two platform pins.
func bumpBase() map[string]string {
	return map[string]string{
		"charts/s5n/catalog.yaml":  testCatalog,
		"charts/s5n/variants.yaml": imageFixture("sha256:aa", "sha256:bb", "sha256:aa"),
		"charts/s5n/platform.yaml": platformFixture("v1.37.2+k0s.1"),
	}
}

// imageFixture is every app's entry in variants.yaml: two apps' digests and qBittorrent's
// default build beside its Zen 3 one.
func imageFixture(sonarr, radarr, znver3 string) string {
	return variantsFixture(sonarr, radarr) + zenFixture(znver3)
}

// TestABumpScopesItsOwnDiff is the rule that keeps an image bump cheap: the pull request
// is tested by develop, but what it runs is the diff it carries. A moved app image is that
// app's cells and groups; a moved pin is the platform scenarios and no cell; both are the
// union; anything else is the whole matrix, because the file set is the release's.
func TestABumpScopesItsOwnDiff(t *testing.T) {
	for _, tc := range []struct {
		name     string
		changed  []change
		head     map[string]string // the head side of the files the change is in
		want     string            // verdictLine: what the changes job prints
		reasonIn []string          // lines the log must carry
	}{{
		name:    "one app's digest in variants.yaml",
		changed: []change{{status: 'M', path: variantsFile}},
		head:    map[string]string{variantsFile: imageFixture("sha256:cc", "sha256:bb", "sha256:aa")},
		want:    "e2e=true\napps=sonarr\nplatform=false\ncells=true\n",
	}, {
		name:    "two apps' digests in variants.yaml",
		changed: []change{{status: 'M', path: variantsFile}},
		head:    map[string]string{variantsFile: imageFixture("sha256:cc", "sha256:dd", "sha256:aa")},
		want:    "e2e=true\napps=radarr sonarr\nplatform=false\ncells=true\n",
	}, {
		name:    "the Zen 3 build, which the e2e cannot run",
		changed: []change{{status: 'M', path: variantsFile}},
		head:    map[string]string{variantsFile: imageFixture("sha256:aa", "sha256:bb", "sha256:cc")},
		want:    "e2e=true\napps=qbittorrent\nplatform=false\ncells=true\n",
	}, {
		name:    "a platform pin alone",
		changed: []change{{status: 'M', path: platformFile}},
		head:    map[string]string{platformFile: platformFixture("v1.37.3+k0s.0")},
		want:    "e2e=true\napps=\nplatform=true\ncells=false\n",
	}, {
		name:    "a pin and an app image",
		changed: []change{{status: 'M', path: variantsFile}, {status: 'M', path: platformFile}},
		head: map[string]string{
			variantsFile: imageFixture("sha256:cc", "sha256:bb", "sha256:aa"),
			platformFile: platformFixture("v1.37.3+k0s.0"),
		},
		want: "e2e=true\napps=sonarr\nplatform=true\ncells=true\n",
	}, {
		name:    "an app image and another file",
		changed: []change{{status: 'M', path: variantsFile}, {status: 'M', path: "go.mod"}},
		head:    map[string]string{variantsFile: imageFixture("sha256:cc", "sha256:bb", "sha256:aa")},
		want:    "e2e=true\napps=\nplatform=true\ncells=true\n",
	}, {
		name:    "a comment beside the entries",
		changed: []change{{status: 'M', path: variantsFile}},
		head: map[string]string{variantsFile: "# the images a box runs\n" +
			imageFixture("sha256:aa", "sha256:bb", "sha256:aa")},
		want: "e2e=false\napps=\nplatform=false\ncells=false\n",
	}, {
		// Renovate's config ships nothing and asserts nothing, so a bump beside it is
		// scoped by the bump, not by the config.
		name:     "an app image beside Renovate's config",
		changed:  []change{{status: 'M', path: variantsFile}, {status: 'M', path: renovateConfig}},
		head:     map[string]string{variantsFile: imageFixture("sha256:cc", "sha256:bb", "sha256:aa"), renovateConfig: "{}\n"},
		want:     "e2e=true\napps=sonarr\nplatform=false\ncells=true\n",
		reasonIn: []string{renovateConfig + " -> inert: ignored"},
	}, {
		// An inert-only diff is a known answer, where an empty diff is not.
		name:     "Renovate's config alone",
		changed:  []change{{status: 'M', path: renovateConfig}},
		head:     map[string]string{renovateConfig: "{}\n"},
		want:     "e2e=false\napps=\nplatform=false\ncells=false\n",
		reasonIn: []string{renovateConfig + " -> inert: ignored", "the only paths changed are inert"},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			files := map[string]string{}
			for path, body := range bumpBase() {
				files["base:"+path] = body
				files["head:"+path] = body
			}
			for path, body := range tc.head {
				files["head:"+path] = body
			}
			v := fakeFiles(files).bump(tc.changed, "base", "head")
			if got := verdictLine(v); got != tc.want {
				t.Errorf("the verdict is\n%swant\n%s\nreason:\n%s", got, tc.want, v.Reason)
			}
			if v.Reason == "" {
				t.Error("no reason for the log")
			}
			for _, line := range tc.reasonIn {
				if !strings.Contains(v.Reason, line) {
					t.Errorf("the log does not carry %q:\n%s", line, v.Reason)
				}
			}
		})
	}
}

// TestABumpFromGit is the same rule through git: the pull request's branch sha as the event
// carries it, the merge base as the diff's start, and a head this checkout does not have as
// "cannot tell" rather than as a skip.
func TestABumpFromGit(t *testing.T) {
	dir, seed := newRepo(t)
	gitIn(t, dir, "checkout", "-q", "-b", "renovate-qbittorrent-znver3")
	writeFile(t, dir, "charts/s5n/variants.yaml", imageFixture("sha256:aa", "sha256:bb", "sha256:cc"))
	commitAll(t, dir, "renovate: qBittorrent Zen 3 build")
	r := repo{root: dir}
	v, err := r.bump(seed, headOf(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if got := verdictLine(v); got != "e2e=true\napps=qbittorrent\nplatform=false\ncells=true\n" {
		t.Fatalf("a Zen 3 bump = %q, want qbittorrent's cell alone (reason: %s)", got, v.Reason)
	}
	if !strings.Contains(v.Reason, "charts/s5n/variants.yaml -> qbittorrent") {
		t.Errorf("the log does not name the moved entry:\n%s", v.Reason)
	}

	// The pull request's base is main, which this checkout may not hold.
	if v, err := r.bump(strings.Repeat("a", 40), headOf(t, dir)); err != nil || !v.Run || !v.All {
		t.Fatalf("a base this checkout has not: %+v, %v; want the e2e to run", v, err)
	}
	if v, err := r.bump("", headOf(t, dir)); err != nil || !v.Run || !v.All {
		t.Fatalf("no base sha: %+v, %v; want the e2e to run", v, err)
	}
}

// TestAReleasePushScopesTheTagDiff is a push to main that is an automatic release: the
// diff since the last s5n-v* tag is what the e2e proves, by the rule a bump's pull request
// gets. Two bumps merged one after the other are both in it, and a push that carries
// anything else is the full matrix.
func TestAReleasePushScopesTheTagDiff(t *testing.T) {
	const tag = "s5n-v0.8.3"
	type commit struct{ path, body string }
	for _, tc := range []struct {
		name    string
		commits []commit
		want    string
	}{
		{
			name:    "one app image",
			commits: []commit{{variantsFile, imageFixture("sha256:cc", "sha256:bb", "sha256:aa")}},
			want:    "e2e=true\napps=sonarr\nplatform=false\ncells=true\n",
		},
		{
			name:    "a pin alone",
			commits: []commit{{platformFile, platformFixture("v1.37.3+k0s.0")}},
			want:    "e2e=true\napps=\nplatform=true\ncells=false\n",
		},
		{
			name: "two bumps, one after the other",
			commits: []commit{
				{variantsFile, imageFixture("sha256:cc", "sha256:bb", "sha256:aa")},
				{platformFile, platformFixture("v1.37.3+k0s.0")},
			},
			want: "e2e=true\napps=sonarr\nplatform=true\ncells=true\n",
		},
		{
			name: "a bump and a hand fix",
			commits: []commit{
				{variantsFile, imageFixture("sha256:cc", "sha256:bb", "sha256:aa")},
				{"code.go", "package main\n\n// a hand fix\n"},
			},
			want: "e2e=true\napps=\nplatform=true\ncells=true\n",
		},
		{
			// Renovate's config is in the range without being a bump: the app image
			// beside it is what the e2e proves.
			name: "a bump and Renovate's config",
			commits: []commit{
				{variantsFile, imageFixture("sha256:cc", "sha256:bb", "sha256:aa")},
				{renovateConfig, "{\n  \"extends\": [\"config:recommended\"]\n}\n"},
			},
			want: "e2e=true\napps=sonarr\nplatform=false\ncells=true\n",
		},
		{
			// Since the last tag main took nothing an e2e asserts: there is nothing
			// to scope, and that is not the same as an empty diff.
			name:    "Renovate's config alone",
			commits: []commit{{renovateConfig, "{\n  \"extends\": [\"config:recommended\"]\n}\n"}},
			want:    "e2e=false\napps=\nplatform=false\ncells=false\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			gitIn(t, dir, "init", "-q", "-b", "main")
			for path, body := range bumpBase() {
				writeFile(t, dir, path, body)
			}
			writeFile(t, dir, "code.go", "package main\n")
			commitAll(t, dir, "release: s5n 0.8.3")
			gitIn(t, dir, "tag", tag)
			for i, c := range tc.commits {
				writeFile(t, dir, c.path, c.body)
				commitAll(t, dir, fmt.Sprintf("bump %d", i+1))
			}
			v, err := (repo{root: dir}).bump(tag, headOf(t, dir))
			if err != nil {
				t.Fatal(err)
			}
			if got := verdictLine(v); got != tc.want {
				t.Fatalf("a release push = %q, want %q (reason: %s)", got, tc.want, v.Reason)
			}
		})
	}
}

// TestEveryAllowlistEntryIsInTheTree: a rule naming a package that has moved or gone
// selects an app for nothing, and a rule naming a name the chart does not declare would
// print an empty matrix. Both fail here rather than in a run nobody scoped.
func TestEveryAllowlistEntryIsInTheTree(t *testing.T) {
	root := "../.."
	raw, err := os.ReadFile(filepath.Join(root, "charts/s5n/catalog.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	doc, err := parseChart(raw)
	if err != nil {
		t.Fatal(err)
	}
	entries, _, err := entriesAt("apps")(doc)
	if err != nil {
		t.Fatal(err)
	}
	apps := make(map[string]bool, len(entries))
	for name := range entries {
		apps[name] = true
	}
	for dir, list := range migrateDirs {
		if _, err := os.Stat(filepath.Join(root, "internal/migrate", dir)); err != nil {
			t.Errorf("internal/migrate/%s: %v", dir, err)
		}
		for _, app := range list {
			if !apps[app] {
				t.Errorf("internal/migrate/%s names %q, which the catalog does not", dir, app)
			}
		}
	}
	for dir, list := range confPackages {
		if _, err := os.Stat(filepath.Join(root, "internal", dir)); err != nil {
			t.Errorf("internal/%s: %v", dir, err)
		}
		for _, app := range list {
			if !apps[app] {
				t.Errorf("internal/%s names %q, which the catalog does not", dir, app)
			}
		}
	}
	// Every pre-start config seeder in the tree is one of the table's: a new one is a
	// decision, since without an entry it selects every app.
	dirs, err := os.ReadDir(filepath.Join(root, "internal"))
	if err != nil {
		t.Fatal(err)
	}
	for _, d := range dirs {
		name := d.Name()
		if !d.IsDir() || !strings.HasSuffix(name, "conf") {
			continue
		}
		if _, ok := confPackages[name]; !ok {
			if why, known := notAnApp[name]; !known {
				t.Errorf("internal/%s is a new *conf package with no confPackages entry%s", name, why)
			}
		}
	}
}

// TestARenameReadsBothSides: a file moved out of a shared package is a change to that
// package, which the head no longer shows, so a rename selects what it left as well as
// where it landed.
func TestARenameReadsBothSides(t *testing.T) {
	files := map[string]string{
		"base:charts/s5n/catalog.yaml": testCatalog,
		"head:charts/s5n/catalog.yaml": testCatalog,
	}
	v := fakeFiles(files).decide([]change{
		{status: 'R', old: "internal/wiring/wiring.go", path: "internal/wiring/deluge.go"},
	}, "base", "head", true)
	if !v.All {
		t.Fatalf("a rename out of the wiring Job = %+v, want every app", v)
	}
	v = fakeFiles(files).decide([]change{
		{status: 'R', old: "hack/e2e/apps/sonarr.sh", path: "hack/e2e/apps/radarr.sh"},
	}, "base", "head", true)
	if got := strings.Join(v.Apps, " "); got != "radarr sonarr" {
		t.Fatalf("a rename between two apps' files selected %q, want both", got)
	}
}
