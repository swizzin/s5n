package nzbget

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/nzbconf"
)

// sourcePlan: downloads under /downloads and the config under /config, box's tree
// /data and /config. Every path is invented.
const sourcePlan = `version: 2
apps:
  nzbget:
    kind: kubernetes
    source: nzbget
    config: /srv/apps/nzbget
    paths:
      - from: /downloads
        to: /data/downloads
      - from: /config
        to: /config
`

// sourceConf is the shape an NZBGet source writes: the roots absolute, one category
// with a directory of its own and one that follows DestDir, a news server and its
// own control login.
const sourceConf = `# Configuration file for NZBGet
MainDir=/downloads
DestDir=/downloads/complete
InterDir=/downloads/incomplete
NzbDir=${MainDir}/nzb
QueueDir=${MainDir}/queue
ScriptDir=${MainDir}/scripts
ControlIP=0.0.0.0
ControlPort=6789
ControlUsername=person
ControlPassword=hunter2
AuthorizedIP=127.0.0.1
Category1.Name=tv
Category1.DestDir=/downloads/complete/tv
Category2.Name=movies
Category2.DestDir=movies
Server1.Name=news.example.test
Server1.Host=news.example.test
Server1.Port=563
`

func input(t *testing.T, doc, conf string) rewrite.Input {
	t.Helper()
	p, err := plan.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("parse plan: %v", err)
	}
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, configName), []byte(conf), 0o600); err != nil {
		t.Fatal(err)
	}
	return rewrite.Input{App: "nzbget", Dir: dir, Plan: p}
}

// TestRewritesTheRootsAndCategoryDirectories is the whole job: the three roots and
// an absolute category directory move, a relative one already follows DestDir, and
// the server, the port and the login are the app's own.
func TestRewritesTheRootsAndCategoryDirectories(t *testing.T) {
	in := input(t, sourcePlan, sourceConf)
	rep, err := rewriter.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if rep.Blocked() {
		t.Fatalf("the plan blocked the run: %v", rep.Uncovered)
	}
	before, _ := os.ReadFile(filepath.Join(in.Dir, configName))
	if string(before) != sourceConf {
		t.Fatalf("Check wrote to the file:\n%s", before)
	}

	rep, err = rewriter.Write(context.Background(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(in.Dir, configName))
	if err != nil {
		t.Fatal(err)
	}
	f, err := nzbconf.Parse(raw)
	if err != nil {
		t.Fatalf("the rewritten file does not parse: %v", err)
	}
	want := map[string]string{
		"MainDir":           "/config",
		"DestDir":           "/data/downloads/complete",
		"InterDir":          "/data/downloads/incomplete",
		"Category1.DestDir": "/data/downloads/complete/tv",
		"Category2.DestDir": "movies",
		"NzbDir":            "${MainDir}/nzb",
		"ControlPort":       "6789",
		"ControlUsername":   "person",
		"Server1.Host":      "news.example.test",
	}
	for key, want := range want {
		if got, ok := f.Get(key); !ok || got != want {
			t.Errorf("%s = %q (present %v), want %q", key, got, ok, want)
		}
	}
	where := map[string]int{}
	for _, c := range rep.Changes {
		where[c.Where] = c.Count
	}
	if where["DestDir"] != 1 || where["Category1.DestDir"] != 1 {
		t.Errorf("the report's changes = %v, want DestDir and Category1.DestDir", rep.Changes)
	}
	if _, ok := where["Category2.DestDir"]; ok {
		t.Errorf("a relative category directory was reported as changed: %v", rep.Changes)
	}
}

// TestAnAbsolutePathWithNoRuleBlocksTheWrite: the plan is the only thing that may
// settle a source path, and a gap stops every app before one file is written.
func TestAnAbsolutePathWithNoRuleBlocksTheWrite(t *testing.T) {
	in := input(t, strings.Replace(sourcePlan, "/downloads\n        to: /data/downloads", "/elsewhere\n        to: /data/downloads", 1), sourceConf)
	rep, err := rewriter.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Uncovered) == 0 {
		t.Fatalf("no gap was reported for a path the plan does not cover")
	}
	if _, err := rewriter.Write(context.Background(), in); err == nil {
		t.Fatal("Write accepted a plan with a gap")
	}
}

// TestTheImagesOwnConfigIsAlreadyCoherent: the image's entrypoint writes MainDir on
// the config claim and DestDir and InterDir as ${MainDir}/..., which the plan maps
// onto itself, so a source already on box's shape has nothing to rewrite and no gap.
func TestTheImagesOwnConfigIsAlreadyCoherent(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "nzbconf", "testdata", "nzbget.conf"))
	if err != nil {
		t.Fatal(err)
	}
	in := input(t, sourcePlan, string(raw))
	rep, err := rewriter.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if rep.Blocked() {
		t.Fatalf("the image's own config left gaps: %v", rep.Uncovered)
	}
	if len(rep.Changes) != 0 {
		t.Fatalf("the image's own config was rewritten: %v", rep.Changes)
	}
}

// TestAMissingConfIsNotedNotFailed: an app the source never started has no file, and
// the chart writes one on the box.
func TestAMissingConfIsNotedNotFailed(t *testing.T) {
	in := input(t, sourcePlan, sourceConf)
	if err := os.Remove(filepath.Join(in.Dir, configName)); err != nil {
		t.Fatal(err)
	}
	rep, err := rewriter.Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Notes) == 0 {
		t.Error("a missing nzbget.conf was not noted")
	}
}

// linuxserverConf is a source on another image's install: its web UI, its config
// template, its certificate store and its unpackers are that image's paths, and
// its daemon runs as that image's account.
const linuxserverConf = `MainDir=/downloads
DestDir=${MainDir}/complete
InterDir=${MainDir}/incomplete
WebDir=/app/nzbget/webui
ConfigTemplate=/app/nzbget/webui/nzbget.conf.template
ScriptDir=${MainDir}/scripts
NzbDir=${MainDir}/nzb
QueueDir=${MainDir}/queue
TempDir=${MainDir}/tmp
LockFile=${MainDir}/nzbget.lock
LogFile=${MainDir}/nzbget.log
CertStore=/app/nzbget/cacert.pem
UnrarCmd=/usr/bin/unrar
SevenZipCmd=/usr/bin/7z
DaemonUsername=abc
Category1.Name=tv
Category1.DestDir=/downloads/complete/tv
`

// TestTheImagesOwnPathsAreTheChartImages: a source image that keeps its UI and
// its unpackers elsewhere is replaced with the chart image's, or the app is Ready
// and answers 503 with no page to serve. The paths that follow ${MainDir} need no
// edit: the config claim moves them.
func TestTheImagesOwnPathsAreTheChartImages(t *testing.T) {
	in := input(t, sourcePlan, linuxserverConf)
	rep, err := rewriter.Write(context.Background(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	raw, err := os.ReadFile(filepath.Join(in.Dir, configName))
	if err != nil {
		t.Fatal(err)
	}
	f, err := nzbconf.Parse(raw)
	if err != nil {
		t.Fatalf("the rewritten file does not parse: %v", err)
	}
	want := map[string]string{
		"MainDir":        "/config",
		"WebDir":         "${AppDir}/webui",
		"ConfigTemplate": "${AppDir}/webui/nzbget.conf.template",
		"CertStore":      "${AppDir}/cacert.pem",
		"UnrarCmd":       "unrar",
		"SevenZipCmd":    "7z",
		"DaemonUsername": "root",
		// The data: an absolute path goes through the plan's table, and one that
		// follows ${MainDir} is already the config claim's.
		"DestDir":           "${MainDir}/complete",
		"InterDir":          "${MainDir}/incomplete",
		"Category1.DestDir": "/data/downloads/complete/tv",
		// The app's own state, which follows the config claim through ${MainDir}.
		"ScriptDir": "${MainDir}/scripts",
		"NzbDir":    "${MainDir}/nzb",
		"QueueDir":  "${MainDir}/queue",
		"TempDir":   "${MainDir}/tmp",
		"LockFile":  "${MainDir}/nzbget.lock",
		"LogFile":   "${MainDir}/nzbget.log",
	}
	for key, want := range want {
		if got, ok := f.Get(key); !ok || got != want {
			t.Errorf("%s = %q (present %v), want %q", key, got, ok, want)
		}
	}
	notes := strings.Join(rep.Notes, "\n")
	for _, key := range []string{"WebDir", "ConfigTemplate", "CertStore", "UnrarCmd", "SevenZipCmd", "DaemonUsername"} {
		if !strings.Contains(notes, key+": set for the chart's image") {
			t.Errorf("no note says %s is set for the chart's image:\n%s", key, notes)
		}
	}
	if strings.Contains(notes, "ScriptDir is the image's own") {
		t.Errorf("a path that already follows ${MainDir} was reported as replaced:\n%s", notes)
	}
}

func TestTheReportSaysItsLoginIsSwitchedOff(t *testing.T) {
	for conf, want := range map[string]bool{
		sourceConf: true,
		strings.NewReplacer("ControlUsername=person", "ControlUsername=", "ControlPassword=hunter2", "ControlPassword=").Replace(sourceConf): false,
		strings.Replace(sourceConf, "ControlPassword=hunter2", "ControlPassword=", 1):                                                        false,
	} {
		rep, err := rewriter.Check(t.Context(), input(t, sourcePlan, conf))
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.Contains(strings.Join(rep.Notes, "\n"), "its own login is switched off"); got != want {
			t.Errorf("the note is there: %v, want %v: %q", got, want, rep.Notes)
		}
	}
}
