package main

// nzbgetconfig_test.go drives the NZBGet init container: the pod's defaults step has
// already copied the image's template, and this step seals the paths, the login and
// the Arrs' categories into it as the app's user.

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// The keys the image's template carries that the chart does not own, chosen because a
// seal that rewrote the file would lose them.
const nzbgetSource = `# Configuration file for NZBGet
MainDir=/config
DestDir=${MainDir}/completed
InterDir=${MainDir}/intermediate
WebDir=${AppDir}/webui
ControlIP=0.0.0.0
ControlPort=6789
ControlUsername=nzbget
ControlPassword=tegbzn6789
AuthorizedIP=127.0.0.1
WriteLog=none
Category1.Name=Movies
Category1.DestDir=
`

func TestNzbgetConfigSealsItsKeys(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "nzbget.conf")
	if err := os.WriteFile(conf, []byte(nzbgetSource), 0o644); err != nil {
		t.Fatal(err)
	}
	args := []string{
		"--conf", conf,
		"--authorized-ip", "10.244.0.0/16, fd00::/64",
		"--main-dir", "/config",
		"--dest-dir", "/data/downloads",
		"--inter-dir", "/data/downloads/incomplete",
		"--category", "movies",
		"--category", "tv",
		"--category", "4K/Movies",
	}
	if err := runNzbgetConfig(args); err != nil {
		t.Fatal(err)
	}
	first, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"MainDir=/config\n",
		"DestDir=/data/downloads\n",
		"InterDir=/data/downloads/incomplete\n",
		"AuthorizedIP=10.244.0.0/16,fd00::/64\n",
		"ControlUsername=\n",
		"ControlPassword=\n",
		"WebDir=${AppDir}/webui\n",
		"ControlPort=6789\n",
		// The Arr tests the name exactly, so the image's "Movies" takes its spelling.
		"Category1.Name=movies\n",
		"Category1.DestDir=movies\n",
		"Category2.Name=tv\n",
		"Category2.DestDir=tv\n",
		"Category3.Name=4K/Movies\n",
	} {
		if !strings.Contains(string(first), want) {
			t.Errorf("the file does not hold %q:\n%s", want, first)
		}
	}

	// A second start over its own file writes nothing: the app restarts on a changed
	// config, and an unchanged pod must not restart.
	before, err := os.Stat(conf)
	if err != nil {
		t.Fatal(err)
	}
	if err := runNzbgetConfig(args); err != nil {
		t.Fatal(err)
	}
	second, err := os.ReadFile(conf)
	if err != nil {
		t.Fatal(err)
	}
	after, err := os.Stat(conf)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(first, second) {
		t.Errorf("a second start rewrote the file:\n%s", second)
	}
	if !after.ModTime().Equal(before.ModTime()) {
		t.Error("a second start touched the file")
	}
}

// TestNzbgetConfigRefusesAMissingFile: the defaults step copies the image's template
// before this runs, and a file invented here would serve no web UI.
func TestNzbgetConfigRefusesAMissingFile(t *testing.T) {
	conf := filepath.Join(t.TempDir(), "nzbget.conf")
	err := runNzbgetConfig([]string{"--conf", conf})
	if err == nil {
		t.Fatal("a missing file was sealed")
	}
	if !strings.Contains(err.Error(), "defaults step") {
		t.Errorf("error = %v, want the step that writes the template named", err)
	}
}
