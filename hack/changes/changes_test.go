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
  flood:
    description: a client's front end
  qbittorrent:
    description: a torrent client
  radarr:
    description: films
  rtorrent:
    description: a torrent client
  sabnzbd:
    description: usenet
  sonarr:
    description: tv
`

// The cheap jobs' lines as the workflow prints them: a job's line is false only when the
// change cannot reach it, and an absent line runs it.
const (
	allJobsLine     = "go=true\nlint=true\nshellcheck=true\nchart=true\nrehearsal=true\n"
	goJobsLine      = "go=true\nlint=true\nshellcheck=false\nchart=false\nrehearsal=false\n"
	goChartJobsLine = "go=true\nlint=true\nshellcheck=false\nchart=true\nrehearsal=true\n"
	chartJobsLine   = "go=false\nlint=false\nshellcheck=false\nchart=true\nrehearsal=true\n"
	noJobsLine      = "go=false\nlint=false\nshellcheck=false\nchart=false\nrehearsal=false\n"
	lintJobsLine    = "go=false\nlint=true\nshellcheck=false\nchart=false\nrehearsal=false\n"
)

// variantsFixture is a variants.yaml with one entry per app, each with a digest.
func variantsFixture(sonarr, radarr string) string {
	return "sonarr:\n  default:\n    repository: registry.example.com/sonarr\n    digest: " + sonarr + "\n" +
		"radarr:\n  default:\n    repository: registry.example.com/radarr\n    digest: " + radarr + "\n"
}

// qbtFixture is qBittorrent's block: the build a box runs by default and the 10 Gbit
// profile beside it, so one app carries two entries a bump can move apart.
func qbtFixture(tenG string) string {
	return "qbittorrent:\n  default:\n    repository: registry.example.com/qbittorrent\n" +
		"    tag: \"5.3.1-lt2.1\"\n    digest: sha256:aa\n" +
		"  lt1.2-10g:\n    repository: registry.example.com/qbittorrent\n" +
		"    tag: \"5.3.1-lt1.2-10g\"\n    digest: " + tenG + "\n"
}

// toolboxFixture is the toolbox image, which is no catalog app but is proved by rtorrent's
// cell and group.
func toolboxFixture(digest string) string {
	return "toolbox:\n  default:\n    repository: registry.example.com/toolbox\n" +
		"    tag: \"1.0.0\"\n    digest: " + digest + "\n"
}

// rtorrentFixture is rTorrent's own variants.yaml entry, for a diff that moves both it
// and the toolbox image its cell proves.
func rtorrentFixture(digest string) string {
	return "rtorrent:\n  default:\n    repository: registry.example.com/rtorrent\n" +
		"    tag: \"0.16.30\"\n    digest: " + digest + "\n"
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
	gitIn(t, dir, "init", "-q", "-b", "main")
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
// apps it belongs to, one on no rule or a Go test selects nothing or everything as the
// rule says, and documentation selects nothing.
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
		{"an app's wiring test", "internal/wiring/bazarr_test.go", nil, false},
		{"an app's client", "internal/apps/sonarr.go", []string{"sonarr"}, false},
		{"an app's client test", "internal/apps/sonarr_test.go", nil, false},
		{"the shared client code", "internal/apps/http.go", nil, true},
		{"a shared client test", "internal/apps/clients_test.go", nil, false},
		{"a test named for no app", "internal/wiring/_test.go", nil, false},
		{"the chart's validation", "hack/validate-chart.sh", nil, false},
		{"an app's migration", "internal/migrate/deluge/rewrite.go", []string{"deluge"}, false},
		{"a renamed migration directory", "internal/migrate/qbit/read.go", []string{"qbittorrent"}, false},
		{"a shared migration", "internal/migrate/arr/arr.go", []string{"lidarr", "prowlarr", "radarr", "sonarr"}, false},
		{"a config seeder", "internal/bazconf/conf.go", []string{"bazarr"}, false},
		{"the rpc filter's package", "internal/rpcfilter/policy.go", []string{"flood", "rtorrent"}, false},
		{"the rpc filter's own test", "internal/rpcfilter/filter_test.go", nil, false},
		{"the rpc filter's command", "internal/prep/rpc_filter.go", []string{"flood", "rtorrent"}, false},
		{"the rpc filter's command test", "internal/prep/rpc_filter_test.go", nil, false},
		{"the wiring Job itself", "internal/wiring/wiring.go", nil, true},
		{"the one pod spec", "charts/s5n/templates/workloads.yaml", nil, true},
		{"the platform", "internal/platform/envoy.go", nil, true},
		{"this command", "hack/changes/select.go", nil, false},
		{"the proof map", "hack/proof/proof.yaml", nil, false},
		{"an app's own file outside the allowlist", "internal/migrate/plan/plan.go", nil, true},
		{"a doc", "docs/box.md", nil, false},
		{"the website", "site/src/pages/index.astro", nil, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := fakeFiles(files).decide([]change{{status: 'M', path: tc.path}}, "base", "head")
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

// TestGoTestsAndNonTestWorkflowsSelectNoE2E: a Go test selects no e2e and runs go and
// lint; a workflow outside test.yaml selects no e2e and runs lint; test.yaml and
// testdata/ keep their rules.
func TestGoTestsAndNonTestWorkflowsSelectNoE2E(t *testing.T) {
	files := map[string]string{
		"base:charts/s5n/catalog.yaml": testCatalog,
		"head:charts/s5n/catalog.yaml": testCatalog,
	}
	for _, tc := range []struct {
		name     string
		changed  []change
		run      bool
		all      bool
		apps     []string
		jobs     string
		reasonIn []string
	}{{
		name:     "a platform test alone",
		changed:  []change{{status: 'M', path: "internal/platform/platform_test.go"}},
		jobs:     goJobsLine,
		reasonIn: []string{"internal/platform/platform_test.go -> a Go test: the go job"},
	}, {
		name:     "an app's own test alone",
		changed:  []change{{status: 'M', path: "internal/apps/sabnzbd_test.go"}},
		jobs:     goJobsLine,
		reasonIn: []string{"internal/apps/sabnzbd_test.go -> a Go test: the go job"},
	}, {
		name: "an app's code and an unrelated platform test",
		changed: []change{
			{status: 'M', path: "internal/apps/sonarr.go"},
			{status: 'M', path: "internal/platform/platform_test.go"},
		},
		run:  true,
		apps: []string{"sonarr"},
		jobs: allJobsLine,
	}, {
		name:     "a workflow outside test.yaml",
		changed:  []change{{status: 'M', path: ".github/workflows/ci.yaml"}},
		jobs:     lintJobsLine,
		reasonIn: []string{".github/workflows/ci.yaml -> a workflow: the lint job"},
	}, {
		name:    "test.yaml defines the e2e",
		changed: []change{{status: 'M', path: ".github/workflows/test.yaml"}},
		run:     true,
		all:     true,
		jobs:    allJobsLine,
	}, {
		name:    "a testdata file stays on its rule",
		changed: []change{{status: 'M', path: "internal/platform/testdata/x.yaml"}},
		run:     true,
		all:     true,
		jobs:    allJobsLine,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			v := fakeFiles(files).decide(tc.changed, "base", "head")
			if v.Run != tc.run {
				t.Fatalf("Run=%t, want %t (%s)", v.Run, tc.run, v.Reason)
			}
			if v.All != tc.all {
				t.Errorf("All=%t, want %t (%s)", v.All, tc.all, v.Reason)
			}
			if got := strings.Join(v.Apps, " "); got != strings.Join(tc.apps, " ") {
				t.Errorf("selected apps %q, want %q", got, strings.Join(tc.apps, " "))
			}
			if got := jobsLine(v.Jobs); got != tc.jobs {
				t.Errorf("jobs are\n%swant\n%s", got, tc.jobs)
			}
			for _, line := range tc.reasonIn {
				if !strings.Contains(v.Reason, line) {
					t.Errorf("the log does not carry %q:\n%s", line, v.Reason)
				}
			}
		})
	}
}

// TestTheAPIRuleSelectsTheFreshScenario: the dashboard API's own paths run the one e2e
// that signs in and reads it -- e2e-box's fresh -- with no app cell and no other scenario.
// An app's path beside one is the union, a shared path is everything, and a file beside
// the API's that the rule does not name is a path off the allowlist, as before.
func TestTheAPIRuleSelectsTheFreshScenario(t *testing.T) {
	files := map[string]string{
		"base:charts/s5n/catalog.yaml": testCatalog,
		"head:charts/s5n/catalog.yaml": testCatalog,
	}
	for _, tc := range []struct {
		name     string
		changed  []change
		want     []string // apps
		scenario []string
		all      bool
		cells    bool
		skip     bool
	}{
		{"the API's package", []change{{status: 'M', path: "internal/boxapi/server.go"}}, nil, []string{"fresh"}, false, false, false},
		{"the API's command", []change{{status: 'M', path: "cmd/s5n/api.go"}}, nil, []string{"fresh"}, false, false, false},
		{"the API's command test", []change{{status: 'M', path: "cmd/s5n/api_test.go"}}, nil, nil, false, false, true},
		{"the contract", []change{{status: 'M', path: "contract/box-api-v1.schema.json"}}, nil, []string{"fresh"}, false, false, false},
		{"a second contract version", []change{{status: 'A', path: "contract/box-api-v2.schema.json"}}, nil, []string{"fresh"}, false, false, false},
		{"the dashboard template", []change{{status: 'M', path: "charts/s5n/templates/dashboard.yaml"}}, nil, []string{"fresh"}, false, false, false},
		{"the dashboard's values", []change{{status: 'M', path: "charts/s5n/ci/dashboard-values.yaml"}}, nil, []string{"fresh"}, false, false, false},
		{"the API beside its documentation", []change{
			{status: 'M', path: "internal/boxapi/hub.go"},
			{status: 'M', path: "docs/box.md"},
		}, nil, []string{"fresh"}, false, false, false},
		{"the API beside an app's wiring step", []change{
			{status: 'M', path: "cmd/s5n/api.go"},
			{status: 'M', path: "internal/wiring/sonarr.go"},
		}, []string{"sonarr"}, []string{"fresh"}, false, true, false},
		{"the API beside a shared path", []change{
			{status: 'M', path: "cmd/s5n/api.go"},
			{status: 'M', path: "cmd/s5n/main.go"},
		}, nil, nil, true, true, false},
		{"a file beside the API's command the rule does not name", []change{{status: 'M', path: "cmd/s5n/api_stream.go"}}, nil, nil, true, true, false},
		{"a contract that is not the API's", []change{{status: 'M', path: "contract/other.schema.json"}}, nil, nil, true, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := fakeFiles(files).decide(tc.changed, "base", "head")
			if v.All != tc.all {
				t.Fatalf("All=%t, want %t (%s)", v.All, tc.all, v.Reason)
			}
			if got := strings.Join(v.Apps, " "); got != strings.Join(tc.want, " ") {
				t.Errorf("selected apps %q, want %q", got, strings.Join(tc.want, " "))
			}
			if got := strings.Join(v.Scenarios, " "); got != strings.Join(tc.scenario, " ") {
				t.Errorf("selected scenarios %q, want %q", got, strings.Join(tc.scenario, " "))
			}
			if v.Run == tc.skip {
				t.Errorf("Run=%t, want %t", v.Run, !tc.skip)
			}
			if v.Cells != tc.cells {
				t.Errorf("Cells=%t, want %t", v.Cells, tc.cells)
			}
			// Every API path says why in the log, and an unnamed one says that.
			if tc.scenario != nil && !strings.Contains(v.Reason, "-> the dashboard API: fresh") {
				t.Errorf("the log does not name the API rule:\n%s", v.Reason)
			}
			if tc.skip && !strings.Contains(v.Reason, "a Go test: the go job") {
				t.Errorf("the log does not say the API test is a Go test:\n%s", v.Reason)
			}
			if tc.all && !strings.Contains(v.Reason, "selection: every app") {
				t.Errorf("the log does not say the selection is every app:\n%s", v.Reason)
			}
		})
	}
}

// TestTheSwizzinRuleSelectsTheMigrateSwizzinScenario: the classic swizzin reader's own
// paths run only the scenario that proves the fixture host root and its home moves, with
// no app cell and no other scenario. An app's path beside one is the union, a shared
// discovery path is everything, and an unrelated app path does not select it.
//
//nolint:gocognit // one table walks the classic paths, their unions and the unrelated path.
func TestTheSwizzinRuleSelectsTheMigrateSwizzinScenario(t *testing.T) {
	files := map[string]string{
		"base:charts/s5n/catalog.yaml": testCatalog,
		"head:charts/s5n/catalog.yaml": testCatalog,
	}
	for _, tc := range []struct {
		name     string
		changed  []change
		want     []string // apps
		scenario []string
		all      bool
		cells    bool
		platform bool
		skip     bool
	}{
		{"the reader", []change{{status: 'M', path: "internal/migrate/discover/swizzin/apps.go"}}, nil, []string{"migrate-swizzin"}, false, false, true, false},
		{"the reader's data planner", []change{{status: 'M', path: "internal/migrate/discover/swizzin_data.go"}}, nil, []string{"migrate-swizzin"}, false, false, true, false},
		{"the scenario", []change{{status: 'M', path: "hack/e2e/scenarios/migrate-swizzin.sh"}}, nil, []string{"migrate-swizzin"}, false, false, true, false},
		{"the reader's Go test", []change{{status: 'M', path: "internal/migrate/discover/swizzin/reader_test.go"}}, nil, nil, false, false, false, true},
		{"the reader beside its documentation", []change{
			{status: 'M', path: "internal/migrate/discover/swizzin/apps.go"},
			{status: 'M', path: "docs/box.md"},
		}, nil, []string{"migrate-swizzin"}, false, false, true, false},
		{"the reader beside an app's wiring step", []change{
			{status: 'M', path: "internal/migrate/discover/swizzin/apps.go"},
			{status: 'M', path: "internal/wiring/sonarr.go"},
		}, []string{"sonarr"}, []string{"migrate-swizzin"}, false, true, true, false},
		{"the reader beside a shared discovery path", []change{
			{status: 'M', path: "internal/migrate/discover/swizzin/apps.go"},
			{status: 'M', path: "internal/migrate/discover/source.go"},
		}, nil, nil, true, true, true, false},
		{"the API beside the reader", []change{
			{status: 'M', path: "cmd/s5n/api.go"},
			{status: 'M', path: "internal/migrate/discover/swizzin/apps.go"},
		}, nil, []string{"fresh", "migrate-swizzin"}, false, false, true, false},
		{"a file beside the reader the rule does not name", []change{{status: 'M', path: "internal/migrate/discover/swizzin.go"}}, nil, nil, true, true, true, false},
		{"an app's own path does not select it", []change{{status: 'M', path: "hack/e2e/apps/sonarr.sh"}}, []string{"sonarr"}, nil, false, true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := fakeFiles(files).decide(tc.changed, "base", "head")
			if v.All != tc.all {
				t.Fatalf("All=%t, want %t (%s)", v.All, tc.all, v.Reason)
			}
			if got := strings.Join(v.Apps, " "); got != strings.Join(tc.want, " ") {
				t.Errorf("selected apps %q, want %q", got, strings.Join(tc.want, " "))
			}
			if got := strings.Join(v.Scenarios, " "); got != strings.Join(tc.scenario, " ") {
				t.Errorf("selected scenarios %q, want %q", got, strings.Join(tc.scenario, " "))
			}
			if v.Run == tc.skip {
				t.Errorf("Run=%t, want %t", v.Run, !tc.skip)
			}
			if v.Cells != tc.cells {
				t.Errorf("Cells=%t, want %t", v.Cells, tc.cells)
			}
			if v.Platform != tc.platform {
				t.Errorf("Platform=%t, want %t", v.Platform, tc.platform)
			}
			if tc.scenario != nil && !strings.Contains(v.Reason, "-> the swizzin migration: migrate-swizzin") {
				t.Errorf("the log does not name the swizzin rule:\n%s", v.Reason)
			}
			if tc.skip && !strings.Contains(v.Reason, "a Go test: the go job") {
				t.Errorf("the log does not say the reader's test is a Go test:\n%s", v.Reason)
			}
			if tc.all && !strings.Contains(v.Reason, "selection: every app") {
				t.Errorf("the log does not say the selection is every app:\n%s", v.Reason)
			}
		})
	}
}

// TestAPlatformPinBesideAScopedScenarioRunsEveryPlatformScenario: a moved platform pin
// runs the platform scenarios in full and e2e-k0s, even beside an API or swizzin path
// whose own rule names a single scenario. The workflow filters e2e-box and skips
// e2e-k0s whenever Scenarios is non-empty, so a pin must leave it empty.
func TestAPlatformPinBesideAScopedScenarioRunsEveryPlatformScenario(t *testing.T) {
	files := map[string]string{
		"base:charts/s5n/catalog.yaml":  testCatalog,
		"head:charts/s5n/catalog.yaml":  testCatalog,
		"base:charts/s5n/platform.yaml": platformFixture("v1.37.2+k0s.1"),
		"head:charts/s5n/platform.yaml": platformFixture("v1.37.3+k0s.0"),
	}
	for _, tc := range []struct {
		name    string
		changed []change
	}{
		{"a pin beside the swizzin reader", []change{
			{status: 'M', path: "charts/s5n/platform.yaml"},
			{status: 'M', path: "internal/migrate/discover/swizzin/apps.go"},
		}},
		{"a pin beside the API", []change{
			{status: 'M', path: "charts/s5n/platform.yaml"},
			{status: 'M', path: "cmd/s5n/api.go"},
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := fakeFiles(files).decide(tc.changed, "base", "head")
			if !v.Run || !v.Platform || v.All {
				t.Fatalf("Run=%t Platform=%t All=%t, want a scoped platform run (%s)", v.Run, v.Platform, v.All, v.Reason)
			}
			if len(v.Scenarios) != 0 {
				t.Errorf("selected scenarios %q, want none so every platform scenario and e2e-k0s run", v.Scenarios)
			}
			if v.Cells {
				t.Errorf("Cells=true, want no app cell beside a pin")
			}
			if !strings.Contains(v.Reason, "platform: runs") {
				t.Errorf("the log does not say the platform scenarios run:\n%s", v.Reason)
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
	}, "base", "head")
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

// TestTheSelectionAloneRunsItsOwnTests: no e2e runs hack/changes, so a change to it alone
// skips the e2e and runs go and lint, which hold its tests; beside an app's file it neither
// widens nor narrows the run, and a file moved out of it is a change to wherever it went.
func TestTheSelectionAloneRunsItsOwnTests(t *testing.T) {
	files := fakeFiles(map[string]string{
		"base:charts/s5n/catalog.yaml": testCatalog,
		"head:charts/s5n/catalog.yaml": testCatalog,
	})
	v := files.decide([]change{
		{status: 'M', path: "hack/changes/deps.go"},
		{status: 'M', path: "hack/changes/changes_test.go"},
	}, "base", "head")
	if v.Run || v.All {
		t.Fatalf("hack/changes alone ran the e2e: %s", v.Reason)
	}
	if !v.Jobs.Go || !v.Jobs.Lint || v.Jobs.Shellcheck || v.Jobs.Chart || v.Jobs.Rehearsal {
		t.Errorf("hack/changes alone ran jobs %+v, want go and lint", v.Jobs)
	}

	v = files.decide([]change{
		{status: 'M', path: "hack/changes/deps.go"},
		{status: 'M', path: "hack/e2e/apps/sonarr.sh"},
	}, "base", "head")
	if !v.Run || v.All || strings.Join(v.Apps, " ") != "sonarr" {
		t.Errorf("hack/changes beside sonarr's file = %+v, want sonarr alone", v)
	}

	v = files.decide([]change{{status: 'R', old: "hack/changes/deps.go", path: "hack/deps.go"}}, "base", "head")
	if !v.Run || !v.All {
		t.Errorf("a file moved out of hack/changes = %+v, want every app", v)
	}
}

// TestARenameOutOfDocsRunsTheE2E: a doc that became code changes what an e2e reads, so
// both sides of a rename count.
func TestARenameOutOfDocsRunsTheE2E(t *testing.T) {
	v := fakeFiles(map[string]string{
		"base:charts/s5n/catalog.yaml": testCatalog,
		"head:charts/s5n/catalog.yaml": testCatalog,
	}).decide([]change{{status: 'R', old: "docs/box.md", path: "box.txt"}}, "base", "head")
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
			name: "the toolbox image entry",
			file: "charts/s5n/variants.yaml",
			base: variantsFixture("sha256:aa", "sha256:bb") + toolboxFixture("sha256:aa"),
			head: variantsFixture("sha256:aa", "sha256:bb") + toolboxFixture("sha256:cc"),
			want: []string{"rtorrent"},
		},
		{
			name: "the toolbox and rtorrent entries",
			file: "charts/s5n/variants.yaml",
			base: variantsFixture("sha256:aa", "sha256:bb") + rtorrentFixture("sha256:aa") + toolboxFixture("sha256:aa"),
			head: variantsFixture("sha256:aa", "sha256:bb") + rtorrentFixture("sha256:cc") + toolboxFixture("sha256:cc"),
			want: []string{"rtorrent"},
		},
		{
			name: "an app's entry in values.yaml",
			file: "charts/s5n/values.yaml",
			base: valuesFixture(true),
			head: valuesFixture(false),
			want: []string{"sonarr"},
		},
		{
			name: "a non-catalog name in values.yaml",
			file: "charts/s5n/values.yaml",
			base: valuesFixture(true),
			head: strings.Replace(valuesFixture(true), "apps:\n", "apps:\n  toolbox:\n    enabled: true\n", 1),
			all:  true,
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
			}).decide([]change{{status: 'M', path: tc.file}}, "base", "head")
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
		v := fakeFiles(files).decide([]change{{status: status, path: "charts/s5n/variants.yaml"}}, "base", "head")
		if !v.All {
			t.Errorf("status %c on variants.yaml = %+v, want every app", status, v)
		}
	}
}

// TestNoCatalogRunsEverything: a selection may only name an app the head chart declares,
// and a catalog that cannot be read is nothing to scope on.
func TestNoCatalogRunsEverything(t *testing.T) {
	v := fakeFiles(nil).decide([]change{{status: 'M', path: "hack/e2e/apps/sonarr.sh"}}, "base", "head")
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

	// One app's file on top of it: a push to main is scoped to that app by the
	// same allowlist a pull request into it is.
	writeFile(t, dir, "hack/e2e/apps/sonarr.sh", "values() { :; }\n")
	writeFile(t, dir, "charts/s5n/catalog.yaml", testCatalog)
	commitAll(t, dir, "sonarr: a comment")
	scoped := headOf(t, dir)
	if v, err := repo.e2e(docs, scoped); err != nil || !v.Run || v.All || strings.Join(v.Apps, " ") != "sonarr" {
		t.Fatalf("a push of one app's file: %+v, %v; want sonarr alone", v, err)
	}
	// The same commit as a pull request: the same selection.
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

// TestTheRPCFilterSelectsItsTwoApps: the filter fronts rTorrent's XML-RPC port and is
// Flood's SCGI door to that client, so a change to it runs both apps' cells and the
// torrent group that carries the callers -- on a push to main as on a pull request.
func TestTheRPCFilterSelectsItsTwoApps(t *testing.T) {
	dir, seed := newRepo(t)
	r := repo{root: dir}

	gitIn(t, dir, "checkout", "-q", "-b", "a-filter")
	writeFile(t, dir, "internal/rpcfilter/policy.go", "package rpcfilter\n")
	commitAll(t, dir, "rpcfilter: a policy")
	pushed := headOf(t, dir)
	v, err := r.e2e(seed, pushed)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Run || v.All || strings.Join(v.Apps, " ") != "flood rtorrent" {
		t.Fatalf("a push of the filter = %+v, %v; want flood and rtorrent", v, err)
	}
	if !strings.Contains(v.Reason, "internal/rpcfilter/policy.go -> flood rtorrent") {
		t.Errorf("the log does not name the selection:\n%s", v.Reason)
	}

	gitIn(t, dir, "checkout", "-q", "-b", "the-filter-command", seed)
	writeFile(t, dir, "internal/prep/rpc_filter.go", "package prep\n")
	commitAll(t, dir, "s5n: the filter command")
	if v, err := r.pr(seed, headOf(t, dir)); err != nil || !v.Run || v.All || strings.Join(v.Apps, " ") != "flood rtorrent" {
		t.Fatalf("a pull request of the filter command = %+v, %v; want flood and rtorrent", v, err)
	}
}

// TestPRFromGit is a pull request's half: the base is the merge base of its two
// shas, so code main gained after the branch point is not the pull request's
// to answer for.
func TestPRFromGit(t *testing.T) {
	dir, seed := newRepo(t)
	r := repo{root: dir}

	// The branch: one documentation commit off the seed.
	gitIn(t, dir, "checkout", "-q", "-b", "feature")
	writeFile(t, dir, "docs/guide.md", "two\n")
	commitAll(t, dir, "docs: a second paragraph")
	docs := headOf(t, dir)

	// main moves on with code while the pull request is open, so its tip is
	// not an ancestor of the branch's head and a two-dot diff would be empty.
	gitIn(t, dir, "checkout", "-q", "main")
	writeFile(t, dir, "code.go", "package main\n\n// more\n")
	commitAll(t, dir, "code: a line")
	main := headOf(t, dir)

	if v, err := r.pr(main, docs); err != nil || v.Run {
		t.Fatalf("documentation-only pull request: %+v, %v; want the e2e skipped", v, err)
	}

	// The same branch with one app's commit: the merge base still is the seed,
	// and the app's entry is the pull request's own.
	gitIn(t, dir, "checkout", "-q", "feature")
	writeFile(t, dir, "internal/migrate/deluge/rewrite.go", "package deluge\n")
	commitAll(t, dir, "deluge: a rewriter")
	app := headOf(t, dir)
	if v, err := r.pr(main, app); err != nil || !v.Run || v.All || strings.Join(v.Apps, " ") != "deluge" {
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
	if v, err := r.pr(main, strings.Repeat("0", 40)); err != nil || !v.Run || !v.All {
		t.Fatalf("all-zero head: %+v, %v; want the e2e to run", v, err)
	}

	// A base this checkout does not have: nothing to diff, so nothing to skip.
	if v, err := r.pr(strings.Repeat("a", 40), docs); err != nil || !v.Run || !v.All {
		t.Fatalf("unknown base: %+v, %v; want the e2e to run", v, err)
	}

	// Unrelated histories: no merge base to diff from.
	gitIn(t, dir, "checkout", "-q", "--orphan", "stranger")
	commitAll(t, dir, "an unrelated root")
	if v, err := r.pr(main, headOf(t, dir)); err != nil || !v.Run || !v.All {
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
	if got := verdictLine(everything("x")); got != "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=true\n"+allJobsLine {
		t.Errorf("verdictLine(everything) = %q", got)
	}
	if got := verdictLine(Verdict{Run: true, Apps: []string{"radarr", "sonarr"}, Cells: true, Jobs: allJobs()}); got != "e2e=true\napps=radarr sonarr\nplatform=false\nscenarios=\ncells=true\noldbox=false\n"+allJobsLine {
		t.Errorf("verdictLine(scoped) = %q", got)
	}
	// A platform-only bump: the platform scenarios and no cell, and the chart's own jobs.
	if got := verdictLine(Verdict{Run: true, Platform: true, Jobs: Jobs{Chart: true, Rehearsal: true}}); got != "e2e=true\napps=\nplatform=true\nscenarios=\ncells=false\noldbox=false\n"+chartJobsLine {
		t.Errorf("verdictLine(platform only) = %q", got)
	}
	// The API's own paths: e2e-box's fresh alone and no app cell, with every cheap job.
	if got := verdictLine(Verdict{Run: true, Platform: true, Scenarios: []string{"fresh"}, Jobs: allJobs()}); got != "e2e=true\napps=\nplatform=true\nscenarios=fresh\ncells=false\noldbox=false\n"+allJobsLine {
		t.Errorf("verdictLine(api only) = %q", got)
	}
	if got := verdictLine(Verdict{}); got != "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n"+noJobsLine {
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
// default build beside its 10 Gbit one.
func imageFixture(sonarr, radarr, tenG string) string {
	return variantsFixture(sonarr, radarr) + qbtFixture(tenG)
}

// TestABumpScopesItsOwnDiff is the rule that keeps an image bump cheap: the pull request
// is tested by main, but what it runs is the diff it carries. A moved app image is that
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
		want:    "e2e=true\napps=sonarr\nplatform=false\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
	}, {
		name:    "two apps' digests in variants.yaml",
		changed: []change{{status: 'M', path: variantsFile}},
		head:    map[string]string{variantsFile: imageFixture("sha256:cc", "sha256:dd", "sha256:aa")},
		want:    "e2e=true\napps=radarr sonarr\nplatform=false\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
	}, {
		name:    "the other qBittorrent build",
		changed: []change{{status: 'M', path: variantsFile}},
		head:    map[string]string{variantsFile: imageFixture("sha256:aa", "sha256:bb", "sha256:cc")},
		want:    "e2e=true\napps=qbittorrent\nplatform=false\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
	}, {
		name:    "a platform pin alone",
		changed: []change{{status: 'M', path: platformFile}},
		head:    map[string]string{platformFile: platformFixture("v1.37.3+k0s.0")},
		want:    "e2e=true\napps=\nplatform=true\nscenarios=\ncells=false\noldbox=false\n" + chartJobsLine,
	}, {
		name:    "a pin and an app image",
		changed: []change{{status: 'M', path: variantsFile}, {status: 'M', path: platformFile}},
		head: map[string]string{
			variantsFile: imageFixture("sha256:cc", "sha256:bb", "sha256:aa"),
			platformFile: platformFixture("v1.37.3+k0s.0"),
		},
		want: "e2e=true\napps=sonarr\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
	}, {
		name:    "a platform key added",
		changed: []change{{status: 'M', path: platformFile}},
		head:    map[string]string{platformFile: platformFixture("v1.37.3+k0s.0") + "envoyGateway: 1.5.0\n"},
		want:    "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
	}, {
		name:    "a platform key removed",
		changed: []change{{status: 'M', path: platformFile}},
		head:    map[string]string{platformFile: "k0s: v1.37.3+k0s.0\n"},
		want:    "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
	}, {
		// The e2e is everything -- go.mod is not a bump file -- and the cheap jobs are
		// what the two paths can reach: no script moved, so shellcheck does not run.
		name:    "an app image and another file",
		changed: []change{{status: 'M', path: variantsFile}, {status: 'M', path: "go.mod"}},
		head:    map[string]string{variantsFile: imageFixture("sha256:cc", "sha256:bb", "sha256:aa")},
		want:    "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + goChartJobsLine,
	}, {
		// A bump is scoped by the two files a release moves: an API path is not one of
		// them, so a bump beside it is every app, whatever the allowlist says.
		name:     "the API's own path",
		changed:  []change{{status: 'M', path: "cmd/s5n/api.go"}},
		head:     map[string]string{"cmd/s5n/api.go": "package main\n"},
		want:     "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + allJobsLine,
		reasonIn: []string{"cmd/s5n/api.go -> not a bump file: every app"},
	}, {
		name:    "a comment beside the entries",
		changed: []change{{status: 'M', path: variantsFile}},
		head: map[string]string{variantsFile: "# the images a box runs\n" +
			imageFixture("sha256:aa", "sha256:bb", "sha256:aa")},
		want: "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + chartJobsLine,
	}, {
		// Renovate's config ships nothing and asserts nothing, so a bump beside it is
		// scoped by the bump, not by the config.
		name:     "an app image beside Renovate's config",
		changed:  []change{{status: 'M', path: variantsFile}, {status: 'M', path: renovateConfig}},
		head:     map[string]string{variantsFile: imageFixture("sha256:cc", "sha256:bb", "sha256:aa"), renovateConfig: "{}\n"},
		want:     "e2e=true\napps=sonarr\nplatform=false\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
		reasonIn: []string{renovateConfig + " -> inert: ignored"},
	}, {
		// An inert-only diff is a known answer, where an empty diff is not.
		name:     "Renovate's config alone",
		changed:  []change{{status: 'M', path: renovateConfig}},
		head:     map[string]string{renovateConfig: "{}\n"},
		want:     "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + noJobsLine,
		reasonIn: []string{renovateConfig + " -> inert: ignored", "no e2e runs what changed"},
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
	gitIn(t, dir, "checkout", "-q", "-b", "renovate-qbittorrent-10g")
	writeFile(t, dir, "charts/s5n/variants.yaml", imageFixture("sha256:aa", "sha256:bb", "sha256:cc"))
	commitAll(t, dir, "renovate: qBittorrent 10 Gbit build")
	r := repo{root: dir}
	v, err := r.bump(seed, headOf(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if got := verdictLine(v); got != "e2e=true\napps=qbittorrent\nplatform=false\nscenarios=\ncells=true\noldbox=false\n"+chartJobsLine {
		t.Fatalf("a qBittorrent bump = %q, want qbittorrent's cell alone (reason: %s)", got, v.Reason)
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

// TestAReleasePushScopesTheTagDiff is a push to a release branch that is an automatic release: the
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
			want:    "e2e=true\napps=sonarr\nplatform=false\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
		},
		{
			name:    "a pin alone",
			commits: []commit{{platformFile, platformFixture("v1.37.3+k0s.0")}},
			want:    "e2e=true\napps=\nplatform=true\nscenarios=\ncells=false\noldbox=false\n" + chartJobsLine,
		},
		{
			name: "two bumps, one after the other",
			commits: []commit{
				{variantsFile, imageFixture("sha256:cc", "sha256:bb", "sha256:aa")},
				{platformFile, platformFixture("v1.37.3+k0s.0")},
			},
			want: "e2e=true\napps=sonarr\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
		},
		{
			name: "a bump and a hand fix",
			commits: []commit{
				{variantsFile, imageFixture("sha256:cc", "sha256:bb", "sha256:aa")},
				{"code.go", "package main\n\n// a hand fix\n"},
			},
			want: "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + allJobsLine,
		},
		{
			// A Go module bump is a dependency update on main and a maintainer's
			// change on a release branch: a push there is never given the dependency skip, and
			// this is the row that says so.
			name:    "a Go module bump",
			commits: []commit{{"go.mod", goModBumped}, {"go.sum", goSumBumped}},
			want:    "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + goJobsLine,
		},
		{
			// Renovate's config is in the range without being a bump: the app image
			// beside it is what the e2e proves.
			name: "a bump and Renovate's config",
			commits: []commit{
				{variantsFile, imageFixture("sha256:cc", "sha256:bb", "sha256:aa")},
				{renovateConfig, "{\n  \"extends\": [\"config:recommended\"]\n}\n"},
			},
			want: "e2e=true\napps=sonarr\nplatform=false\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
		},
		{
			name: "a bump and the website",
			commits: []commit{
				{variantsFile, imageFixture("sha256:cc", "sha256:bb", "sha256:aa")},
				{"site/src/content/docs/index.md", "words\n"},
			},
			want: "e2e=true\napps=sonarr\nplatform=false\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
		},
		{
			name: "the website and its workflow",
			commits: []commit{
				{"site/src/content/docs/index.md", "words\n"},
				{".github/workflows/docs.yaml", "name: docs\n"},
			},
			want: "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + lintJobsLine,
		},
		{
			name: "a hand fix under the website",
			commits: []commit{
				{"code.go", "package main\n\n// a hand fix\n"},
				{"site/src/content/docs/index.md", "words\n"},
			},
			want: "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + allJobsLine,
		},
		{
			name:    "the e2e's own workflow",
			commits: []commit{{".github/workflows/test.yaml", "name: test\n"}},
			want:    "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + allJobsLine,
		},
		{
			// Since the last tag main took nothing an e2e asserts: there is nothing
			// to scope, and that is not the same as an empty diff.
			name:    "Renovate's config alone",
			commits: []commit{{renovateConfig, "{\n  \"extends\": [\"config:recommended\"]\n}\n"}},
			want:    "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + noJobsLine,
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
	apps := catalogAppsInTree(t, root)
	checkRulesInTree(t, root, apps, "internal/migrate/", migrateDirs)
	checkRulesInTree(t, root, apps, "internal/", confPackages)
	checkRPCFilterInTree(t, root, apps)
	checkAPIInTree(t, root)
	checkMigrateSwizzinInTree(t, root)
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

// catalogAppsInTree is the chart's catalog as a set: the names a rule may select.
func catalogAppsInTree(t *testing.T, root string) map[string]bool {
	t.Helper()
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
	return apps
}

// checkRulesInTree is one table's half: each directory is under prefix and in the tree, and
// each app it names is the catalog's.
func checkRulesInTree(t *testing.T, root string, apps map[string]bool, prefix string, rules map[string][]string) {
	t.Helper()
	for dir, list := range rules {
		if _, err := os.Stat(filepath.Join(root, prefix+dir)); err != nil {
			t.Errorf("%s%s: %v", prefix, dir, err)
		}
		for _, app := range list {
			if !apps[app] {
				t.Errorf("%s%s names %q, which the catalog does not", prefix, dir, app)
			}
		}
	}
}

// checkRPCFilterInTree is the filter's half: the package and the command its rule names are
// in the tree, and its two apps are the catalog's.
func checkRPCFilterInTree(t *testing.T, root string, apps map[string]bool) {
	t.Helper()
	for _, path := range []string{rpcFilterFile, rpcFilterTestFile, rpcFilterDir} {
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	for _, app := range rpcFilterApps {
		if !apps[app] {
			t.Errorf("the rpc filter names %q, which the catalog does not", app)
		}
	}
}

// checkAPIInTree is the API rule's half: every path it names is in the tree, and so is a
// version of the contract, which the rule matches by shape rather than by file.
func checkAPIInTree(t *testing.T, root string) {
	t.Helper()
	for _, path := range []string{apiDir, apiCommand, apiCommandTest, apiTemplate, apiValues} {
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
	contracts, err := filepath.Glob(filepath.Join(root, apiContractPrefix+"*"+apiContractSuffix))
	if err != nil || len(contracts) == 0 {
		t.Errorf("no %s*%s in the tree", apiContractPrefix, apiContractSuffix)
	}
}

// checkMigrateSwizzinInTree is the swizzin rule's half: the reader directory, its data
// planner and the scenario the rule names are all in the tree.
func checkMigrateSwizzinInTree(t *testing.T, root string) {
	t.Helper()
	for _, path := range []string{"internal/migrate/discover/swizzin", "internal/migrate/discover/swizzin_data.go", migrateSwizzinScenario} {
		if _, err := os.Stat(filepath.Join(root, path)); err != nil {
			t.Errorf("%s: %v", path, err)
		}
	}
}

// goModFixture and goSumFixture are what a Go module bump rewrites; goModBumped moves the
// one requirement line Renovate moves.
const (
	goModFixture = "module example.com/s5n\n\ngo 1.25\n\nrequire k8s.io/api v0.34.1\n"
	goModBumped  = "module example.com/s5n\n\ngo 1.25\n\nrequire k8s.io/api v0.35.0\n"
	goSumFixture = "k8s.io/api v0.34.1 h1:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa=\n"
	goSumBumped  = "k8s.io/api v0.35.0 h1:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb=\n"
)

// workflowFixture is a workflow with the shapes a dependency update moves: pinned actions,
// the toolchain's version and golangci-lint's own, beside a run block that is not a pin.
const workflowFixture = `name: docs
on: [push]
jobs:
  build:
    runs-on: ubuntu-latest
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
      - uses: actions/setup-node@1e60f620b9541d16bece96c5465dc8ee9832be0b # v4.0.3
        with:
          node-version: 22
      - run: npm ci
      - uses: golangci/golangci-lint-action@ba0d7d2ec06a0ea1cb5fa41b2e4a3ab91d21278a # v9.3.0
        with:
          version: v2.15.0
`

// TestAWorkflowPinIsALineThatPins pins the rule the selection reads out of a unified diff:
// a workflow change that moves a pinned action or the toolchain's version is a dependency
// update, and anything else in it -- a step, an `if:`, a run block, a pin added without one
// removed -- changes what CI does.
func TestAWorkflowPinIsALineThatPins(t *testing.T) {
	sha := func(c string) string { return strings.Repeat(c, 40) }
	for _, tc := range []struct {
		name string
		diff string
		want bool
	}{
		{
			name: "a pinned action's sha",
			diff: "diff --git a/.github/workflows/docs.yaml b/.github/workflows/docs.yaml\n" +
				"--- a/.github/workflows/docs.yaml\n+++ b/.github/workflows/docs.yaml\n" +
				"@@ -7 +7 @@ jobs:\n" +
				"-      - uses: actions/checkout@" + sha("a") + " # v7.0.1\n" +
				"+      - uses: actions/checkout@" + sha("b") + " # v7.0.2\n",
			want: true,
		},
		{
			name: "the toolchain's version",
			diff: "@@ -10 +10 @@ jobs:\n-          node-version: 22\n+          node-version: 26\n",
			want: true,
		},
		{
			name: "two pins in two hunks",
			diff: "@@ -7 +7 @@\n-      - uses: actions/checkout@" + sha("a") + "\n" +
				"+      - uses: actions/checkout@" + sha("b") + "\n" +
				"@@ -10 +10 @@\n-          node-version: 22\n+          node-version: 26\n",
			want: true,
		},
		{
			name: "a pin beside a new step",
			diff: "@@ -7 +7,2 @@\n-      - uses: actions/checkout@" + sha("a") + "\n" +
				"+      - uses: actions/checkout@" + sha("b") + "\n+      - run: npm ci\n",
			want: false,
		},
		{
			name: "a run block",
			diff: "@@ -12 +12 @@\n-      - run: npm ci\n+      - run: npm ci --audit\n",
			want: false,
		},
		{
			name: "an if: beside a pin",
			diff: "@@ -7 +7 @@\n-      - uses: actions/checkout@" + sha("a") + "\n" +
				"+      - uses: actions/checkout@" + sha("b") + "\n" +
				"+        if: github.event_name == 'push'\n",
			want: false,
		},
		{
			name: "a different action",
			diff: "@@ -7 +7 @@\n-      - uses: actions/checkout@" + sha("a") + "\n" +
				"+      - uses: actions/cache@" + sha("b") + "\n",
			want: false,
		},
		{
			name: "a pin added without one removed",
			diff: "@@ -7,0 +8 @@\n+      - uses: actions/cache@" + sha("b") + "\n",
			want: false,
		},
		{
			name: "a comment beside a pin",
			diff: "@@ -7 +7 @@\n-      - uses: actions/checkout@" + sha("a") + " # v7.0.1\n" +
				"+      - uses: actions/checkout@" + sha("a") + " # the checkout action\n",
			want: true,
		},
		{
			name: "a line with no newline at the end",
			diff: "@@ -10 +10 @@\n-          go-version: 1.25.4\n\\ No newline at end of file\n" +
				"+          go-version: 1.26.0\n\\ No newline at end of file\n",
			want: true,
		},
		{
			name: "an action's literal tool version",
			diff: "@@ -156 +156 @@\n-          version: v2.15.0\n+          version: v2.16.0\n",
			want: true,
		},
		{
			name: "a version read from an expression",
			diff: "@@ -131 +131 @@\n-      version: ${{ steps.decide.outputs.version }}\n" +
				"+      version: ${{ steps.route.outputs.version }}\n",
			want: false,
		},
		{
			name: "a literal version swapped for an expression",
			diff: "@@ -213 +213 @@\n-          version: v3.19.0\n+          version: ${{ env.HELM_VERSION }}\n",
			want: false,
		},
		{
			name: "a pin and a go-version-file",
			diff: "@@ -10 +10 @@\n-          go-version-file: go.mod\n+          go-version-file: go.work\n",
			want: false,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := workflowPin([]byte(tc.diff)); got != tc.want {
				t.Errorf("workflowPin = %t, want %t, for\n%s", got, tc.want, tc.diff)
			}
		})
	}
}

// TestADependencyUpdateRunsNoE2EOnDevelop is her ruling of Dec 11: a dependency update's
// own paths change what a build downloads, not what an e2e asserts, so main runs none of
// it -- on the pull request and on the push that merges it. A moved platform pin is the
// exception and is the platform scenarios alone, and a path beside the dependency files is
// selected exactly as it is today. main never asks this question: its own two paths are
// hack/release's (TestAReleasePushScopesTheTagDiff).
func TestADependencyUpdateRunsNoE2EOnDevelop(t *testing.T) {
	dir, _ := newRepo(t)
	writeFile(t, dir, "go.mod", goModFixture)
	writeFile(t, dir, "go.sum", goSumFixture)
	writeFile(t, dir, "site/package.json", "{\n  \"name\": \"docs\"\n}\n")
	writeFile(t, dir, "site/package-lock.json", "{\n  \"lockfileVersion\": 3\n}\n")
	writeFile(t, dir, ".github/workflows/docs.yaml", workflowFixture)
	writeFile(t, dir, renovateConfig, "{\n  \"extends\": [\"config:recommended\"]\n}\n")
	commitAll(t, dir, "the files a dependency update moves")
	start := headOf(t, dir)
	writeFile(t, dir, "charts/s5n/catalog.yaml", testCatalog)
	r := repo{root: dir}

	pinned := strings.Replace(workflowFixture,
		"actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1",
		"actions/checkout@0000000000000000000000000000000000000001 # v8.0.0", 1)
	newStep := pinned + "      - run: echo hi\n"

	for _, tc := range []struct {
		name     string
		push     bool // a push to main rather than a pull request into it
		writes   map[string]string
		want     string // verdictLine: what the changes job prints
		reasonIn []string
	}{{
		name:   "a Go module bump",
		writes: map[string]string{"go.mod": goModBumped, "go.sum": goSumBumped},
		want:   "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + goJobsLine,
		reasonIn: []string{
			"go.mod -> a dependency update", "go.sum -> a dependency update",
		},
	}, {
		name:   "the docs site's manifest",
		writes: map[string]string{"site/package.json": "{\n  \"name\": \"docs\",\n  \"version\": \"2\"\n}\n"},
		want:   "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + noJobsLine,
	}, {
		name:     "Renovate's config",
		writes:   map[string]string{renovateConfig: "{\n  \"extends\": [\"config:recommended\"],\n  \"rangeStrategy\": \"pin\"\n}\n"},
		want:     "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + noJobsLine,
		reasonIn: []string{renovateConfig + " -> inert: ignored"},
	}, {
		name:     "a pinned action",
		writes:   map[string]string{".github/workflows/docs.yaml": pinned},
		want:     "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + noJobsLine,
		reasonIn: []string{".github/workflows/docs.yaml -> a workflow pin"},
	}, {
		name: "a toolchain version",
		writes: map[string]string{".github/workflows/docs.yaml": strings.Replace(
			workflowFixture, "node-version: 22", "node-version: 26", 1)},
		want: "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + noJobsLine,
	}, {
		name: "golangci-lint's version",
		writes: map[string]string{".github/workflows/docs.yaml": strings.Replace(
			workflowFixture, "version: v2.15.0", "version: v2.16.0", 1)},
		want:     "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + lintJobsLine,
		reasonIn: []string{".github/workflows/docs.yaml -> a workflow pin"},
	}, {
		name:   "a pin and a new step in the same workflow",
		writes: map[string]string{".github/workflows/docs.yaml": newStep},
		want:   "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + lintJobsLine,
		reasonIn: []string{
			".github/workflows/docs.yaml -> a workflow: the lint job",
		},
	}, {
		name:     "a pin beside a Go module bump",
		writes:   map[string]string{"go.mod": goModBumped, ".github/workflows/docs.yaml": pinned},
		want:     "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + goJobsLine,
		reasonIn: []string{"go.mod -> a dependency update", "a workflow pin"},
	}, {
		name:   "a platform pin beside a Go module bump",
		writes: map[string]string{"go.mod": goModBumped, platformFile: platformFixture("v1.37.3+k0s.0")},
		want:   "e2e=true\napps=\nplatform=true\nscenarios=\ncells=false\noldbox=false\n" + goChartJobsLine,
		reasonIn: []string{
			"charts/s5n/platform.yaml -> the platform scenarios",
		},
	}, {
		name:     "a dependency update beside an app's file",
		writes:   map[string]string{"go.mod": goModBumped, "hack/e2e/apps/sonarr.sh": "values() { :; }\n"},
		want:     "e2e=true\napps=sonarr\nplatform=false\nscenarios=\ncells=true\noldbox=false\n" + allJobsLine,
		reasonIn: []string{"hack/e2e/apps/sonarr.sh -> sonarr"},
	}, {
		name:   "a dependency update beside a file on no rule",
		writes: map[string]string{"go.mod": goModBumped, "code.go": "package main\n\n// a line\n"},
		want:   "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + allJobsLine,
	}, {
		name:   "a push of a Go module bump",
		push:   true,
		writes: map[string]string{"go.mod": goModBumped, "go.sum": goSumBumped},
		want:   "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + goJobsLine,
	}, {
		name:   "a push of a toolchain version",
		push:   true,
		writes: map[string]string{".github/workflows/docs.yaml": strings.Replace(workflowFixture, "node-version: 22", "node-version: 26", 1)},
		want:   "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + noJobsLine,
	}, {
		name:   "a push of a platform pin alone",
		push:   true,
		writes: map[string]string{platformFile: platformFixture("v1.37.3+k0s.0")},
		want:   "e2e=true\napps=\nplatform=true\nscenarios=\ncells=false\noldbox=false\n" + chartJobsLine,
	}, {
		name:   "a push of a dependency update beside an app's file",
		push:   true,
		writes: map[string]string{"go.mod": goModBumped, "hack/e2e/apps/sonarr.sh": "values() { :; }\n"},
		want:   "e2e=true\napps=sonarr\nplatform=false\nscenarios=\ncells=true\noldbox=false\n" + allJobsLine,
	}, {
		name: "a push of a dependency update beside a workflow step",
		push: true,
		writes: map[string]string{"go.mod": goModBumped,
			".github/workflows/docs.yaml": newStep},
		want: "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + goJobsLine,
		reasonIn: []string{
			"go.mod -> a dependency update",
			".github/workflows/docs.yaml -> a workflow: the lint job",
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			gitIn(t, dir, "checkout", "-q", "-B", "a-dependency-update", start)
			for path, body := range tc.writes {
				writeFile(t, dir, path, body)
			}
			commitAll(t, dir, "chore(deps): update a dependency")
			head := headOf(t, dir)
			var v Verdict
			var err error
			if tc.push {
				v, err = r.e2e(start, head)
			} else {
				v, err = r.pr(start, head)
			}
			if err != nil {
				t.Fatal(err)
			}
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

// TestAPlatformPinJoinsTheSelectionAndAStructuralEditRunsEveryApp: a pin move in
// platform.yaml adds the platform scenarios to whatever sits beside it in pr and e2e mode,
// while anything else on the file -- keys added or removed, an unparseable side, a
// delete -- runs every app in all three modes.
func TestAPlatformPinJoinsTheSelectionAndAStructuralEditRunsEveryApp(t *testing.T) {
	dir, _ := newRepo(t)
	const ciWorkflow = "name: ci\non: [push]\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo one\n"
	writeFile(t, dir, ".github/workflows/ci.yaml", ciWorkflow)
	commitAll(t, dir, "a workflow beside the chart")
	start := headOf(t, dir)
	r := repo{root: dir}

	pinned := platformFixture("v1.37.3+k0s.0")
	nonPinWorkflow := strings.Replace(ciWorkflow, "echo one", "echo two", 1)
	withoutMetallb := strings.Replace(platformFixture("v1.37.3+k0s.0"),
		"metallb: 0.16.2   # renovate: datasource=helm depName=metallb\n", "", 1)

	for _, tc := range []struct {
		name   string
		push   bool // a push to main rather than a pull request into it
		writes map[string]string
		remove []string
		want   string // verdictLine: what the changes job prints
	}{{
		name:   "e2e: a pin beside an app's e2e file",
		push:   true,
		writes: map[string]string{platformFile: pinned, "hack/e2e/apps/sonarr.sh": "values() { :; }\n"},
		want:   "e2e=true\napps=sonarr\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + allJobsLine,
	}, {
		name:   "e2e: a pin beside an app's image digest",
		push:   true,
		writes: map[string]string{platformFile: pinned, variantsFile: variantsFixture("sha256:cc", "sha256:bb")},
		want:   "e2e=true\napps=sonarr\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
	}, {
		name:   "e2e: a pin beside a non-pin workflow change",
		push:   true,
		writes: map[string]string{platformFile: pinned, ".github/workflows/ci.yaml": nonPinWorkflow},
		want:   "e2e=true\napps=\nplatform=true\nscenarios=\ncells=false\noldbox=false\n" + "go=false\nlint=true\nshellcheck=false\nchart=true\nrehearsal=true\n",
	}, {
		name:   "pr: a pin beside an app's e2e file",
		writes: map[string]string{platformFile: pinned, "hack/e2e/apps/sonarr.sh": "values() { :; }\n"},
		want:   "e2e=true\napps=sonarr\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + allJobsLine,
	}, {
		name:   "e2e: a pin beside a Go test",
		push:   true,
		writes: map[string]string{platformFile: pinned, "internal/platform/platform_test.go": "package platform\n"},
		want:   "e2e=true\napps=\nplatform=true\nscenarios=\ncells=false\noldbox=false\n" + goChartJobsLine,
	}, {
		name:   "e2e: a new key alone",
		push:   true,
		writes: map[string]string{platformFile: pinned + "envoyGateway: 1.5.0\n"},
		want:   "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
	}, {
		name:   "e2e: a key removed alone",
		push:   true,
		writes: map[string]string{platformFile: withoutMetallb},
		want:   "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
	}, {
		name:   "e2e: an unparseable side",
		push:   true,
		writes: map[string]string{platformFile: "k0s: [\n"},
		want:   "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
	}, {
		name:   "e2e: a pin alone",
		push:   true,
		writes: map[string]string{platformFile: pinned},
		want:   "e2e=true\napps=\nplatform=true\nscenarios=\ncells=false\noldbox=false\n" + chartJobsLine,
	}, {
		name:   "e2e: a pin beside a file on no rule",
		push:   true,
		writes: map[string]string{platformFile: pinned, "code.go": "package main\n\n// a line\n"},
		want:   "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + allJobsLine,
	}, {
		name:   "e2e: platform.yaml deleted",
		push:   true,
		remove: []string{platformFile},
		want:   "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + chartJobsLine,
	}} {
		t.Run(tc.name, func(t *testing.T) {
			gitIn(t, dir, "checkout", "-q", "-B", "a-platform-change", start)
			for path, body := range tc.writes {
				writeFile(t, dir, path, body)
			}
			for _, path := range tc.remove {
				if err := os.Remove(filepath.Join(dir, path)); err != nil {
					t.Fatal(err)
				}
			}
			commitAll(t, dir, "ci(changes): a platform change")
			head := headOf(t, dir)
			var v Verdict
			var err error
			if tc.push {
				v, err = r.e2e(start, head)
			} else {
				v, err = r.pr(start, head)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := verdictLine(v); got != tc.want {
				t.Errorf("the verdict is\n%swant\n%s\nreason:\n%s", got, tc.want, v.Reason)
			}
			if v.Reason == "" {
				t.Error("no reason for the log")
			}
		})
	}
}

// TestTheCheapJobsFollowTheDiff is the amendment's table: each of go, lint, shellcheck,
// chart and the release rehearsal runs only when the diff can reach what it checks, mixed
// rows are the union, and a path on no rule runs all five. The workflow runs a job unless
// its line is exactly false, so a range nothing can read is an error here rather than a
// verdict.
func TestTheCheapJobsFollowTheDiff(t *testing.T) {
	dir, _ := newRepo(t)
	writeFile(t, dir, "go.mod", goModFixture)
	writeFile(t, dir, "go.sum", goSumFixture)
	writeFile(t, dir, "site/package.json", "{\n  \"name\": \"docs\"\n}\n")
	writeFile(t, dir, ".github/workflows/docs.yaml", workflowFixture)
	writeFile(t, dir, renovateConfig, "{\n  \"extends\": [\"config:recommended\"]\n}\n")
	commitAll(t, dir, "the files a dependency update moves")
	start := headOf(t, dir)
	r := repo{root: dir}

	pinned := strings.Replace(workflowFixture,
		"actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1",
		"actions/checkout@0000000000000000000000000000000000000001 # v8.0.0", 1)

	for _, tc := range []struct {
		name   string
		writes map[string]string
		want   string // jobsLine: the five lines the workflow reads
	}{
		{
			name:   "the docs site alone",
			writes: map[string]string{"site/package.json": "{\n  \"name\": \"docs\",\n  \"version\": \"2\"\n}\n"},
			want:   noJobsLine,
		},
		{
			// Documentation is not the site: a help golden is a file `go` checks, and a
			// page under docs/ is the same as any other file to these jobs.
			name:   "a page under docs/",
			writes: map[string]string{"docs/box.md": "a page\n"},
			want:   allJobsLine,
		},
		{
			name:   "Renovate's config alone",
			writes: map[string]string{renovateConfig: "{\n  \"extends\": [\"config:recommended\"],\n  \"rangeStrategy\": \"pin\"\n}\n"},
			want:   noJobsLine,
		},
		{
			name:   "a workflow pin alone",
			writes: map[string]string{".github/workflows/docs.yaml": pinned},
			want:   noJobsLine,
		},
		{
			name:   "golangci-lint's version",
			writes: map[string]string{".github/workflows/docs.yaml": strings.Replace(workflowFixture, "version: v2.15.0", "version: v2.16.0", 1)},
			want:   lintJobsLine,
		},
		{
			name:   "a workflow pin and a new step",
			writes: map[string]string{".github/workflows/docs.yaml": pinned + "      - run: echo hi\n"},
			want:   lintJobsLine,
		},
		{
			name:   "go.mod and go.sum",
			writes: map[string]string{"go.mod": goModBumped, "go.sum": goSumBumped},
			want:   goJobsLine,
		},
		{
			name:   "go.sum alone",
			writes: map[string]string{"go.sum": goSumBumped},
			want:   goJobsLine,
		},
		{
			name:   "go.mod beside a workflow pin",
			writes: map[string]string{"go.mod": goModBumped, ".github/workflows/docs.yaml": pinned},
			want:   goJobsLine,
		},
		{
			name:   "a platform pin",
			writes: map[string]string{platformFile: platformFixture("v1.37.3+k0s.0")},
			want:   chartJobsLine,
		},
		{
			name:   "an app image",
			writes: map[string]string{variantsFile: variantsFixture("sha256:cc", "sha256:bb")},
			want:   chartJobsLine,
		},
		{
			name: "a pin and an app image",
			writes: map[string]string{
				platformFile: platformFixture("v1.37.3+k0s.0"),
				variantsFile: variantsFixture("sha256:cc", "sha256:bb"),
			},
			want: chartJobsLine,
		},
		{
			name:   "a platform pin beside go.mod",
			writes: map[string]string{platformFile: platformFixture("v1.37.3+k0s.0"), "go.mod": goModBumped},
			want:   goChartJobsLine,
		},
		{
			name:   "go.mod beside an app's file",
			writes: map[string]string{"go.mod": goModBumped, "hack/e2e/apps/sonarr.sh": "values() { :; }\n"},
			want:   allJobsLine,
		},
		{
			name:   "a chart template",
			writes: map[string]string{"charts/s5n/templates/workloads.yaml": "kind: Deployment\n"},
			want:   allJobsLine,
		},
		{
			name:   "a script",
			writes: map[string]string{"hack/e2e-kind.sh": "#!/bin/bash\n"},
			want:   allJobsLine,
		},
		{
			name:   "the chart's validation",
			writes: map[string]string{chartCheck: "#!/bin/bash\n"},
			want:   "go=false\nlint=false\nshellcheck=true\nchart=true\nrehearsal=true\n",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitIn(t, dir, "checkout", "-q", "-B", "a-change", start)
			for path, body := range tc.writes {
				writeFile(t, dir, path, body)
			}
			commitAll(t, dir, "a change")
			j, err := r.jobs(start, headOf(t, dir))
			if err != nil {
				t.Fatal(err)
			}
			if got := jobsLine(j); got != tc.want {
				t.Errorf("the jobs are\n%swant\n%s", got, tc.want)
			}
		})
	}

	// Nothing between base and head is no evidence to skip on, and a range the checkout
	// cannot read is an error: the workflow prints no line and every job runs.
	if j, err := r.jobs(start, start); err != nil || jobsLine(j) != allJobsLine {
		t.Errorf("an empty diff = %q, %v; want every job", jobsLine(j), err)
	}
	if _, err := r.jobs(strings.Repeat("a", 40), start); err == nil {
		t.Error("a base this checkout does not have decided the jobs; want an error")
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
	}, "base", "head")
	if !v.All {
		t.Fatalf("a rename out of the wiring Job = %+v, want every app", v)
	}
	v = fakeFiles(files).decide([]change{
		{status: 'R', old: "hack/e2e/apps/sonarr.sh", path: "hack/e2e/apps/radarr.sh"},
	}, "base", "head")
	if got := strings.Join(v.Apps, " "); got != "radarr sonarr" {
		t.Fatalf("a rename between two apps' files selected %q, want both", got)
	}
}

// TestAK0sChangeRunsThePlatformScenarios: a change to hack/e2e-k0s.sh or
// hack/k0s-sums/** is only read by e2e-k0s and the cheap Go checks, so it selects
// the platform scenarios and no app cell unless an app is also selected.
func TestAK0sChangeRunsThePlatformScenarios(t *testing.T) {
	dir, _ := newRepo(t)
	const ciWorkflow = "name: ci\non: [push]\njobs:\n  build:\n    runs-on: ubuntu-latest\n    steps:\n      - run: echo one\n"
	writeFile(t, dir, "hack/e2e-k0s.sh", "#!/bin/bash\necho one\n")
	writeFile(t, dir, "hack/k0s-sums/main.go", "package main\n\nvar one = 1\n")
	writeFile(t, dir, "hack/k0s-sums/pins.go", "package main\n\nvar pins = 1\n")
	writeFile(t, dir, "hack/e2e/apps/sonarr.sh", "values() { :; }\n")
	writeFile(t, dir, ".github/workflows/ci.yaml", ciWorkflow)
	commitAll(t, dir, "the k0s paths")
	start := headOf(t, dir)
	r := repo{root: dir}

	nonPinWorkflow := strings.Replace(ciWorkflow, "echo one", "echo two", 1)

	for _, tc := range []k0sChangeCase{{
		name:     "e2e: the k0s script alone",
		writes:   map[string]string{"hack/e2e-k0s.sh": "#!/bin/bash\necho two\n"},
		platform: true,
		reasonIn: []string{"hack/e2e-k0s.sh -> the platform scenarios"},
	}, {
		name:     "e2e: a k0s-sums package alone",
		writes:   map[string]string{"hack/k0s-sums/main.go": "package main\n\nvar one = 2\n"},
		platform: true,
		reasonIn: []string{"hack/k0s-sums/main.go -> the platform scenarios"},
	}, {
		name:     "pr: the k0s script alone",
		pr:       true,
		writes:   map[string]string{"hack/e2e-k0s.sh": "#!/bin/bash\necho two\n"},
		platform: true,
		reasonIn: []string{"hack/e2e-k0s.sh -> the platform scenarios"},
	}, {
		name: "e2e: the k0s script beside an app's e2e file",
		writes: map[string]string{
			"hack/e2e-k0s.sh":         "#!/bin/bash\necho two\n",
			"hack/e2e/apps/sonarr.sh": "values() { :; }\n# a comment\n",
		},
		apps:     []string{"sonarr"},
		platform: true,
		cells:    true,
		reasonIn: []string{"hack/e2e-k0s.sh -> the platform scenarios", "hack/e2e/apps/sonarr.sh -> sonarr"},
	}, {
		name: "e2e: the k0s script beside a non-pin workflow change",
		writes: map[string]string{
			"hack/e2e-k0s.sh":           "#!/bin/bash\necho two\n",
			".github/workflows/ci.yaml": nonPinWorkflow,
		},
		platform: true,
		reasonIn: []string{"hack/e2e-k0s.sh -> the platform scenarios", ".github/workflows/ci.yaml -> a workflow: the lint job"},
	}, {
		name: "e2e: a k0s-sums package beside a path on no rule",
		writes: map[string]string{
			"hack/k0s-sums/pins.go": "package main\n\nvar pins = 2\n",
			"code.go":               "package main\n\n// a line\n",
		},
		all:       true,
		platform:  true,
		scenarios: nil,
		cells:     true,
		reasonIn: []string{
			"hack/k0s-sums/pins.go -> the platform scenarios",
			"code.go -> not on the allowlist: every app",
		},
	}} {
		t.Run(tc.name, func(t *testing.T) {
			checkK0sChange(t, dir, start, r, tc)
		})
	}
}

// k0sChangeCase is one row of the k0s selection table.
type k0sChangeCase struct {
	name      string
	pr        bool // a pull request rather than a push to main
	writes    map[string]string
	apps      []string
	all       bool
	platform  bool
	scenarios []string
	cells     bool
	reasonIn  []string
}

// checkK0sChange applies one row's writes to the fixture and asserts the verdict.
func checkK0sChange(t *testing.T, dir, start string, r repo, tc k0sChangeCase) {
	t.Helper()
	gitIn(t, dir, "checkout", "-q", "-B", "a-k0s-change", start)
	for path, body := range tc.writes {
		writeFile(t, dir, path, body)
	}
	commitAll(t, dir, "ci: a k0s change")
	head := headOf(t, dir)
	var v Verdict
	var err error
	if tc.pr {
		v, err = r.pr(start, head)
	} else {
		v, err = r.e2e(start, head)
	}
	if err != nil {
		t.Fatal(err)
	}
	if !v.Run {
		t.Errorf("Run=false, want the e2e to run (%s)", v.Reason)
	}
	if v.All != tc.all {
		t.Errorf("All=%t, want %t (%s)", v.All, tc.all, v.Reason)
	}
	if got := strings.Join(v.Apps, " "); got != strings.Join(tc.apps, " ") {
		t.Errorf("selected apps %q, want %q", got, strings.Join(tc.apps, " "))
	}
	if v.Platform != tc.platform {
		t.Errorf("Platform=%t, want %t", v.Platform, tc.platform)
	}
	if got := strings.Join(v.Scenarios, " "); got != strings.Join(tc.scenarios, " ") {
		t.Errorf("selected scenarios %q, want %q", got, strings.Join(tc.scenarios, " "))
	}
	if v.Cells != tc.cells {
		t.Errorf("Cells=%t, want %t", v.Cells, tc.cells)
	}
	for _, line := range tc.reasonIn {
		if !strings.Contains(v.Reason, line) {
			t.Errorf("the log does not carry %q:\n%s", line, v.Reason)
		}
	}
}

// TestABoxHelpChangeRunsGoAndLintOnly: box's help screens are proven by the go job's
// TestHelpScreens, and no e2e asserts them. A change whose every side is cmd/box/help.go
// or a golden under cmd/box/testdata/help/ skips the e2e and runs go and lint; beside any
// other path, cmd/box's own files included, the diff keeps today's selection.
func TestABoxHelpChangeRunsGoAndLintOnly(t *testing.T) {
	dir, _ := newRepo(t)
	writeFile(t, dir, "cmd/box/help.go", "package main\n")
	writeFile(t, dir, "cmd/box/testdata/help/box.txt", "usage\n")
	writeFile(t, dir, "cmd/box/main.go", "package main\n")
	writeFile(t, dir, "cmd/box/other.txt", "other\n")
	commitAll(t, dir, "box files")
	start := headOf(t, dir)
	r := repo{root: dir}

	const helpOnly = "e2e=false\napps=\nplatform=false\nscenarios=\ncells=false\noldbox=false\n" + goJobsLine
	const everyApp = "e2e=true\napps=\nplatform=true\nscenarios=\ncells=true\noldbox=false\n" + allJobsLine

	for _, tc := range []struct {
		name     string
		pr       bool
		writes   map[string]string
		rename   [2]string
		want     string
		reasonIn []string
	}{
		{
			name:     "e2e: help.go alone",
			writes:   map[string]string{"cmd/box/help.go": "package main\n\n// help\n"},
			want:     helpOnly,
			reasonIn: []string{"cmd/box/help.go -> box's help text: the go job", "the e2e is skipped: no e2e runs what changed"},
		},
		{
			name:     "e2e: a help golden alone",
			writes:   map[string]string{"cmd/box/testdata/help/box.txt": "usage v2\n"},
			want:     helpOnly,
			reasonIn: []string{"cmd/box/testdata/help/box.txt -> box's help text: the go job", "the e2e is skipped: no e2e runs what changed"},
		},
		{
			name: "e2e: help.go and a help golden",
			writes: map[string]string{
				"cmd/box/help.go":               "package main\n\n// help\n",
				"cmd/box/testdata/help/box.txt": "usage v2\n",
			},
			want: helpOnly,
			reasonIn: []string{
				"cmd/box/help.go -> box's help text: the go job",
				"cmd/box/testdata/help/box.txt -> box's help text: the go job",
				"the e2e is skipped: no e2e runs what changed",
			},
		},
		{
			name: "e2e: help.go beside cmd/box/main.go",
			writes: map[string]string{
				"cmd/box/help.go": "package main\n\n// help\n",
				"cmd/box/main.go": "package main\n\n// main\n",
			},
			want: everyApp,
		},
		{
			name: "e2e: a help golden beside cmd/box/main.go",
			writes: map[string]string{
				"cmd/box/testdata/help/box.txt": "usage v2\n",
				"cmd/box/main.go":               "package main\n\n// main\n",
			},
			want: everyApp,
		},
		{
			name:     "pr: help.go alone",
			pr:       true,
			writes:   map[string]string{"cmd/box/help.go": "package main\n\n// help\n"},
			want:     helpOnly,
			reasonIn: []string{"cmd/box/help.go -> box's help text: the go job", "the e2e is skipped: no e2e runs what changed"},
		},
		{
			name:   "e2e: a help golden renamed out",
			rename: [2]string{"cmd/box/testdata/help/box.txt", "cmd/box/other2.txt"},
			want:   everyApp,
		},
		{
			name:   "e2e: a file renamed into help",
			rename: [2]string{"cmd/box/other.txt", "cmd/box/testdata/help/new.txt"},
			want:   everyApp,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitIn(t, dir, "checkout", "-q", "-B", "a-help-change", start)
			for path, body := range tc.writes {
				writeFile(t, dir, path, body)
			}
			if tc.rename[0] != "" {
				gitIn(t, dir, "mv", tc.rename[0], tc.rename[1])
			}
			commitAll(t, dir, "ci(changes): a box help change")
			head := headOf(t, dir)
			var v Verdict
			var err error
			if tc.pr {
				v, err = r.pr(start, head)
			} else {
				v, err = r.e2e(start, head)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := verdictLine(v); got != tc.want {
				t.Errorf("the verdict is\n%swant\n%s\nreason:\n%s", got, tc.want, v.Reason)
			}
			for _, line := range tc.reasonIn {
				if !strings.Contains(v.Reason, line) {
					t.Errorf("the log does not carry %q:\n%s", line, v.Reason)
				}
			}
		})
	}
}

func oldBoxFixture(t *testing.T) (string, string, map[string]string, repo) {
	t.Helper()
	dir, _ := newRepo(t)
	baseFiles := map[string]string{
		"internal/update/floor.go":            "package update\n// one\n",
		"internal/update/floor_test.go":       "package update\n",
		"cmd/box/update.go":                   "package main\n",
		"cmd/box/update_test.go":              "package main\n",
		"cmd/box/stone.go":                    "package main\n",
		"cmd/box/stone_test.go":               "package main\n",
		"cmd/box/main.go":                     "package main\n",
		"cmd/box/settings.go":                 "package main\n",
		"hack/release/floors.go":              "package main\n",
		"hack/release/floors_test.go":         "package main\n",
		"hack/release/plan.go":                "package main\n",
		"hack/e2e/scenarios/old-box.sh":       "#!/usr/bin/env bash\n",
		"hack/e2e/ocimirror/main.go":          "package main\n",
		"hack/e2e-k0s.sh":                     "#!/usr/bin/env bash\n",
		"hack/e2e/apps/sonarr.sh":             "# sonarr\n",
		"hack/k0s-sums/main.go":               "package main\n",
		"charts/s5n/templates/workloads.yaml": "kind: Deployment\n",
		"charts/s5n/values.yaml":              valuesFixture(true),
	}
	for path, body := range baseFiles {
		writeFile(t, dir, path, body)
	}
	commitAll(t, dir, "the old-box selection's paths")
	return dir, headOf(t, dir), baseFiles, repo{root: dir}
}

// oldBoxChange writes one change on a branch of the fixture repo and returns its verdict.
func oldBoxChange(t *testing.T, dir, start, branch string, writes map[string]string) Verdict {
	t.Helper()
	gitIn(t, dir, "checkout", "-q", "-B", branch, start)
	for path, body := range writes {
		writeFile(t, dir, path, body)
	}
	commitAll(t, dir, "ci: an old-box selection case")
	v, err := (repo{root: dir}).e2e(start, headOf(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func assertOldBoxVerdict(t *testing.T, v Verdict, want bool) {
	t.Helper()
	if v.OldBox != want {
		t.Fatalf("OldBox=%t, want %t (reason:\n%s)", v.OldBox, want, v.Reason)
	}
	if !strings.Contains(verdictLine(v), fmt.Sprintf("oldbox=%t\n", want)) {
		t.Errorf("verdictLine = %q, want oldbox=%t", verdictLine(v), want)
	}
}

// TestOldBoxSelectionPaths: the old-box leg runs for the update/stone code, the floor
// hook, the chart's annotations and the leg's own files, and for no other path.
func TestOldBoxSelectionPaths(t *testing.T) {
	dir, start, baseFiles, _ := oldBoxFixture(t)
	positives := []string{
		"internal/update/floor.go", "internal/update/floor_test.go",
		"cmd/box/update.go", "cmd/box/update_test.go",
		"cmd/box/stone.go", "cmd/box/stone_test.go",
		"hack/release/floors.go", "hack/release/floors_test.go",
		"charts/s5n/Chart.yaml", "hack/e2e/scenarios/old-box.sh",
		"hack/e2e/ocimirror/main.go", "hack/e2e-k0s.sh",
	}
	for i, path := range positives {
		t.Run(path, func(t *testing.T) {
			body := baseFiles[path] + "// changed\n"
			if path == "charts/s5n/Chart.yaml" {
				body = "apiVersion: v2\nname: s5n\nversion: 0.9.0\nannotations:\n  box.s5n/min-box: \"0.9.0\"\n  box.s5n/upgrade-from: \"0.8.32\"\n"
			}
			v := oldBoxChange(t, dir, start, fmt.Sprintf("old-box-positive-%d", i), map[string]string{path: body})
			assertOldBoxVerdict(t, v, true)
			if !strings.Contains(v.Reason, path+" -> e2e-k0s old-box") {
				t.Errorf("the reason does not name the old-box path:\n%s", v.Reason)
			}
		})
	}

	negatives := []struct {
		name  string
		write map[string]string
	}{
		{"an app's e2e file", map[string]string{"hack/e2e/apps/sonarr.sh": "values() { :; }\n"}},
		{"an app's migration", map[string]string{"internal/migrate/deluge/rewrite.go": "package deluge\n"}},
		{"a platform pin move", map[string]string{platformFile: platformFixture("v1.37.3+k0s.0")}},
		{"a doc", map[string]string{"docs/guide.md": "two\n"}},
		{"the README", map[string]string{"README.md": "# s5n\n"}},
		{"unrelated cmd/box code", map[string]string{"cmd/box/main.go": "package main\n// changed\n"}},
		{"another cmd/box file", map[string]string{"cmd/box/settings.go": "package main\n// changed\n"}},
		{"an app's chart values entry", map[string]string{"charts/s5n/values.yaml": valuesFixture(false)}},
		{"a chart template", map[string]string{"charts/s5n/templates/workloads.yaml": "kind: StatefulSet\n"}},
		{"another release file", map[string]string{"hack/release/plan.go": "package main\n// changed\n"}},
		{"the selector itself", map[string]string{"hack/changes/select.go": "package main\n// changed\n"}},
		{"a k0s sums package", map[string]string{"hack/k0s-sums/main.go": "package main\n// changed\n"}},
	}
	for i, tc := range negatives {
		t.Run(tc.name, func(t *testing.T) {
			v := oldBoxChange(t, dir, start, fmt.Sprintf("old-box-negative-%d", i), tc.write)
			assertOldBoxVerdict(t, v, false)
		})
	}

	t.Run("an old-box path beside an app and a platform pin", func(t *testing.T) {
		v := oldBoxChange(t, dir, start, "old-box-union", map[string]string{
			"hack/e2e-k0s.sh":         baseFiles["hack/e2e-k0s.sh"] + "# changed\n",
			"hack/e2e/apps/sonarr.sh": "values() { :; }\n# changed\n",
		})
		if !v.OldBox || !v.Platform {
			t.Fatalf("union: OldBox=%t Platform=%t, want both (%s)", v.OldBox, v.Platform, v.Reason)
		}
	})

	t.Run("a rename out of an old-box path still selects it", func(t *testing.T) {
		gitIn(t, dir, "checkout", "-q", "-B", "old-box-rename", start)
		gitIn(t, dir, "mv", "cmd/box/update.go", "cmd/box/helper.go")
		commitAll(t, dir, "ci: move an old-box file out")
		v, err := (repo{root: dir}).e2e(start, headOf(t, dir))
		if err != nil {
			t.Fatal(err)
		}
		if !v.OldBox {
			t.Fatalf("a rename out of cmd/box/update.go did not select old-box: %s", v.Reason)
		}
	})
}

// TestOldBoxSelectionUnknown: a call that cannot tell (no base, an empty diff, a force
// push) still selects the old-box leg.
func TestOldBoxSelectionUnknown(t *testing.T) {
	_, start, _, r := oldBoxFixture(t)

	t.Run("an empty diff selects it conservatively", func(t *testing.T) {
		v, err := r.e2e(start, start)
		if err != nil {
			t.Fatal(err)
		}
		assertOldBoxVerdict(t, v, true)
		if !v.All {
			t.Fatalf("empty diff: %+v, want everything", v)
		}
	})

	t.Run("no base selects it conservatively", func(t *testing.T) {
		for _, base := range []string{"", strings.Repeat("0", 40)} {
			v, err := r.e2e(base, start)
			if err != nil {
				t.Fatal(err)
			}
			assertOldBoxVerdict(t, v, true)
			if !v.All {
				t.Fatalf("base %q: %+v, want everything", base, v)
			}
		}
	})

	t.Run("a force push selects it conservatively", func(t *testing.T) {
		orphanDir, _ := newRepo(t)
		gitIn(t, orphanDir, "checkout", "-q", "--orphan", "stranger")
		commitAll(t, orphanDir, "an unrelated root")
		v, err := (repo{root: orphanDir}).e2e(start, headOf(t, orphanDir))
		if err != nil {
			t.Fatal(err)
		}
		assertOldBoxVerdict(t, v, true)
		if !v.All {
			t.Fatalf("non-ancestor base: %+v, want everything", v)
		}
	})
}

func TestAnOpenPathSelectsThePlainHelmScenario(t *testing.T) {
	const catalogPath, valuesPath = "charts/s5n/catalog.yaml", "charts/s5n/values.yaml"
	opened := strings.Replace(testCatalog, "description: usenet\n", "description: usenet\n    clientPaths: [/api]\n", 1)
	values := func(app, value string) string { return "apps:\n  " + app + ":\n    enabled: " + value + "\n" }
	for _, tc := range []struct {
		name           string
		base, head     string
		before, after  string
		path           string
		apps, scenario string
	}{
		{"the guide", testCatalog, testCatalog, "", "", helmGuide, "", "plain-helm"},
		{"the scenario", testCatalog, testCatalog, "", "", plainHelmScript, "", "plain-helm"},
		{"another guide", testCatalog, testCatalog, "", "", "site/src/content/docs/guides/other.mdx", "", ""},
		{"a path opened", testCatalog, opened, "", "", catalogPath, "sabnzbd", "plain-helm"},
		{"a path closed", opened, testCatalog, "", "", catalogPath, "sabnzbd", "plain-helm"},
		{"an open app's values", opened, opened, values("sabnzbd", "false"), values("sabnzbd", "true"), valuesPath, "sabnzbd", "plain-helm"},
		{"a closed app's values", opened, opened, values("sonarr", "false"), values("sonarr", "true"), valuesPath, "sonarr", ""},
		{"an open app's schema", opened, opened, "", "", schemaFile, "sabnzbd", "plain-helm"},
		{"an open app's cell", opened, opened, "", "", "hack/e2e/apps/sabnzbd.sh", "sabnzbd", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			v := fakeFiles(map[string]string{
				"base:" + catalogPath: tc.base, "head:" + catalogPath: tc.head,
				"base:" + valuesPath: tc.before, "head:" + valuesPath: tc.after,
				"base:" + schemaFile: `{"properties":{"apps":{"properties":{"sabnzbd":{"type":"object"}}}}}`,
				"head:" + schemaFile: `{"properties":{"apps":{"properties":{"sabnzbd":{"type":"string"}}}}}`,
			}).decide([]change{{status: 'M', path: tc.path}}, "base", "head")
			if v.All {
				t.Fatalf("everything runs: %s", v.Reason)
			}
			if got := strings.Join(v.Apps, " "); got != tc.apps {
				t.Errorf("selected apps %q, want %q", got, tc.apps)
			}
			if got := strings.Join(v.Scenarios, " "); got != tc.scenario {
				t.Errorf("selected scenarios %q, want %q", got, tc.scenario)
			}
			if want := tc.apps != "" || tc.scenario != ""; v.Run != want {
				t.Errorf("Run=%t, want %t (%s)", v.Run, want, v.Reason)
			}
		})
	}
}

func TestADocThatBecomesCodeStillRunsEverything(t *testing.T) {
	for _, old := range []string{"docs/guide.md", helmGuide} {
		v := fakeFiles(map[string]string{
			"base:charts/s5n/catalog.yaml": testCatalog, "head:charts/s5n/catalog.yaml": testCatalog,
		}).decide([]change{{status: 'R', old: old, path: "hack/e2e/apps/sabnzbd.sh"}}, "base", "head")
		if !v.All {
			t.Errorf("%s renamed to a cell's file = %+v, want everything", old, v)
		}
	}
}
