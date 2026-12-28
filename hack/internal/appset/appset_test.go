package appset

import (
	"os"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/catalog"
)

func TestAClosureFollowsAChain(t *testing.T) {
	byName := map[string]catalog.App{
		"top":    {Name: "top", Requires: [][]string{{"middle"}}},
		"middle": {Name: "middle", Requires: [][]string{{"base", "other"}}},
		"base":   {Name: "base"},
		"other":  {Name: "other"},
		"lonely": {Name: "lonely", Calls: []string{"top"}},
	}
	if got := strings.Join(closure(byName, "top"), " "); got != "base middle top" {
		t.Errorf("closure(top) = %q, want %q", got, "base middle top")
	}
	if got := strings.Join(closure(byName, "lonely"), " "); got != "lonely" {
		t.Errorf("closure(lonely) = %q, want %q", got, "lonely")
	}
	if got := strings.Join(closure(byName, "gone"), " "); got != "gone" {
		t.Errorf("closure(gone) = %q, want %q", got, "gone")
	}
	loop := map[string]catalog.App{
		"a": {Name: "a", Requires: [][]string{{"b"}}},
		"b": {Name: "b", Requires: [][]string{{"a"}}},
	}
	if got := strings.Join(closure(loop, "a"), " "); got != "b a" {
		t.Errorf("closure(a) over a loop = %q, want %q", got, "b a")
	}
}

func TestInstalledIsWhatTheCellInstalls(t *testing.T) {
	raw, err := os.ReadFile("../../e2e/scenarios/cell.sh")
	if err != nil {
		t.Fatal(err)
	}
	patterns := make([]string, 0, len(NeedDownloader))
	for _, app := range NeedDownloader {
		patterns = append(patterns, `*" `+app+` "*`)
	}
	want := strings.Join(patterns, " | ") + `) source_apps="` + Downloader + ` ${source_apps}" ;;`
	if got := strings.Count(string(raw), `source_apps="`); got != 1 || !strings.Contains(string(raw), want) {
		t.Errorf("cell.sh adds apps %d times, want once, by the line\n%s", got, want)
	}
	cat, err := catalog.Load("../../../charts/s5n")
	if err != nil {
		t.Fatal(err)
	}
	for app, want := range map[string]string{"qui": "qbittorrent qui", "sonarr": "sonarr", "flood": "rtorrent flood"} {
		if got := strings.Join(Installed(cat, app), " "); got != want {
			t.Errorf("Installed(%s) = %q, want %q", app, got, want)
		}
	}
}
