package main

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func needHelm(t *testing.T) {
	t.Helper()
	if _, err := exec.LookPath("helm"); err != nil && os.Getenv("CI") == "" {
		t.Skip("no helm on PATH")
	}
}

func inTree(t *testing.T, path string) string {
	t.Helper()
	raw, err := os.ReadFile("../../" + path)
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

func copyChart(t *testing.T, dir string) {
	t.Helper()
	if err := os.CopyFS(filepath.Join(dir, chartDir), os.DirFS("../../"+chartDir)); err != nil {
		t.Fatal(err)
	}
}

func swap(t *testing.T, body string, pairs ...string) string {
	t.Helper()
	for i := 0; i < len(pairs); i += 2 {
		if strings.Count(body, pairs[i]) != 1 {
			t.Fatalf("%q is in the template %d times, want once", pairs[i], strings.Count(body, pairs[i]))
		}
		body = strings.Replace(body, pairs[i], pairs[i+1], 1)
	}
	return body
}

func TestATemplateChangeRunsTheAppItChanges(t *testing.T) {
	const (
		navidrome = "            - name: ND_CONFIGFILE\n"
		envNew    = "            - name: ND_NEW\n              value: \"1\"\n"
		rehearsal = "        {{- if $root.Values.rehearsal }}\n"
		plex      = "            {{- else if eq $inst.app \"plex\" }}\n"
		qbtPort   = "            - name: QBT_WEBUI_PORT\n"
		plexMount = "            {{- if eq $inst.app \"plex\" }}\n            - name: transcode\n              mountPath: /transcode\n            {{- end }}\n"
		ranged    = "{{- $cfg := $inst.cfg }}\n"
	)
	needHelm(t)
	template := inTree(t, workloadsFile)
	dir := t.TempDir()
	copyChart(t, dir)
	r := &renderer{ctx: t.Context(), dir: dir, names: catalogAppsInTree(t, "../.."), done: map[string][]objects{}}
	if err := r.installs([]byte(inTree(t, groupsFile))); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name  string
		edits []string
		apps  string
		says  string
	}{
		{"a note beside it", []string{navidrome, envNew + navidrome, ranged, "{{- /* a note */}}\n" + ranged}, "navidrome", ""},
		{"an if around lines that stay", []string{navidrome, "            {{- if $oidc }}\n" + navidrome, "              value: /config/navidrome.toml\n", "              value: /config/navidrome.toml\n            {{- end }}\n"}, "navidrome", ""},
		{"an app other cells install", []string{plex, plex + "            - name: PLEX_NEW\n              value: \"1\"\n"}, "maintainerr plex seerr tautulli", ""},
		{"a hidden change beside a visible one", []string{navidrome, envNew + navidrome, rehearsal, rehearsal + "        {{ fail \"rehearsal\" }}\n"}, "", "no install renders the change"},
		{"a hidden line joined to a visible one", []string{navidrome, envNew + "            {{- if $root.Values.rehearsal }}{{ fail \"no\" }}{{ end }}\n" + navidrome}, "", "no install renders the change"},
		{"a hidden if around a visible change", []string{navidrome, "            {{- if not $root.Values.rehearsal }}\n" + envNew + navidrome, "              value: /config/navidrome.toml\n", "              value: /config/navidrome.toml\n            {{- end }}\n"}, "", "no install renders the change"},
		{"the downloader three cells add", []string{qbtPort, "            - name: QBT_NEW\n              value: \"1\"\n" + qbtPort}, "autobrr pbh qbittorrent qui", ""},
		{"a block deleted whole", []string{plexMount, ""}, "maintainerr plex seerr tautulli", ""},
		{"a hidden change alone", []string{rehearsal, rehearsal + "        {{ fail \"rehearsal\" }}\n"}, "", "no install's render differs"},
		{"a note alone", []string{ranged, "{{- /* a note */}}\n" + ranged}, "", "no install's render differs"},
		{"two apps", []string{navidrome, envNew + navidrome, plex, plex + "            - name: PLEX_NEW\n              value: \"1\"\n"}, "", "it changes 2 apps"},
		{"a template that doesn't parse", []string{ranged, ranged + "{{ if }}\n"}, "", "the head's template doesn't render"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			apps, err := r.apps(template, swap(t, template, tc.edits...))
			got := strings.Join(apps, " ")
			if err != nil {
				got = err.Error()
			}
			if tc.apps != "" && got != tc.apps {
				t.Errorf("apps = %q, want %q", got, tc.apps)
			}
			if tc.apps == "" && (err == nil || !strings.Contains(got, tc.says)) {
				t.Errorf("apps = %q, want an error with %q", got, tc.says)
			}
		})
	}
}

func TestATemplateChangeFromGit(t *testing.T) {
	needHelm(t)
	dir := t.TempDir()
	gitIn(t, dir, "init", "-q", "-b", "main")
	copyChart(t, dir)
	writeFile(t, dir, groupsFile, inTree(t, groupsFile))
	commitAll(t, dir, "the chart")
	base := headOf(t, dir)
	line := "            - name: ND_CONFIGFILE\n"
	writeFile(t, dir, workloadsFile, swap(t, inTree(t, workloadsFile), line, "            - name: ND_NEW\n              value: \"1\"\n"+line))
	commitAll(t, dir, "an env")
	v, err := (repo{root: dir}).pr(base, headOf(t, dir))
	if err != nil {
		t.Fatal(err)
	}
	if v.All || !v.Cells || strings.Join(v.Apps, " ") != "navidrome" || strings.Join(v.Scenarios, " ") != "plain-helm" {
		t.Errorf("verdict = %+v, want navidrome and the plain Helm scenario alone", v)
	}
	gitIn(t, dir, "mv", workloadsFile, chartDir+"/templates/pods.yaml")
	commitAll(t, dir, "renamed")
	if v, err = (repo{root: dir}).pr(base, headOf(t, dir)); err != nil {
		t.Fatal(err)
	}
	if !v.All {
		t.Errorf("a renamed template = %+v, want every app", v)
	}
}

func TestAKindScriptChangeRunsKindAlone(t *testing.T) {
	dir, _ := newRepo(t)
	base := headOf(t, dir)
	writeFile(t, dir, kindScript, "#!/bin/bash\n")
	commitAll(t, dir, "the smoke")
	kind := headOf(t, dir)
	v, err := (repo{root: dir}).pr(base, kind)
	if err != nil {
		t.Fatal(err)
	}
	if !v.Run || v.All || v.Platform || v.Cells || len(v.Apps) != 0 {
		t.Errorf("verdict = %+v, want e2e-kind alone", v)
	}
	writeFile(t, dir, "hack/e2e/apps/sonarr.sh", "# changed\n")
	commitAll(t, dir, "and an app")
	if v, err = (repo{root: dir}).pr(base, headOf(t, dir)); err != nil {
		t.Fatal(err)
	}
	if v.All || !v.Cells || strings.Join(v.Apps, " ") != "sonarr" {
		t.Errorf("verdict = %+v, want sonarr's cell beside e2e-kind", v)
	}
	gitIn(t, dir, "mv", kindScript, "hack/e2e-other.sh")
	commitAll(t, dir, "renamed")
	if v, err = (repo{root: dir}).pr(kind, headOf(t, dir)); err != nil {
		t.Fatal(err)
	}
	if !v.All {
		t.Errorf("a renamed smoke = %+v, want every app", v)
	}
}
