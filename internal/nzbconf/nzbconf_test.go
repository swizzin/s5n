package nzbconf

import (
	"bytes"
	"fmt"
	"os"
	"strings"
	"testing"
)

// imageConf is the configuration the pinned image's entrypoint writes on first
// start: /app/nzbget.conf with its own replacements applied, at 26.3.0
// (apps/nzbget/entrypoint.sh:5-26 in home-operations/containers).
func imageConf(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile("testdata/nzbget.conf")
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

// TestSealOwnsItsKeysAndLeavesTheRest: the data contract on /data, the login empty
// and the authorized list widened; the image's own keys -- the web UI's directory,
// the unpackers, the control port -- stay as the image wrote them.
func TestSealOwnsItsKeysAndLeavesTheRest(t *testing.T) {
	out, changed, err := Seal(imageConf(t), Settings{
		AuthorizedIP: []string{"10.244.0.0/16", "fd00::/64"},
		MainDir:      "/data/downloads",
		DestDir:      "/data/downloads",
		InterDir:     "/data/downloads/incomplete",
		Categories:   []string{"tv", "movies", "4K/Movies", "music"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("the first seal reported no change")
	}
	f, err := Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	want := map[string]string{
		keyMainDir:      "/data/downloads",
		keyDestDir:      "/data/downloads",
		keyInterDir:     "/data/downloads/incomplete",
		keyAuthorizedIP: "10.244.0.0/16,fd00::/64",
		keyUsername:     "",
		keyPassword:     "",
		// The image's own, untouched.
		"WebDir":         "${AppDir}/webui",
		"UnrarCmd":       "unrar",
		"SevenZipCmd":    "7z",
		"ControlPort":    "6789",
		"WriteLog":       "none",
		"ConfigTemplate": "${AppDir}/webui/nzbget.conf.template",
	}
	for key, want := range want {
		got, ok := f.Get(key)
		if !ok || got != want {
			t.Errorf("%s = %q (present %v), want %q", key, got, ok, want)
		}
	}
	// The template's four category names are still there, each with the directory
	// the Arrs' category of that spelling means.
	if got, _ := f.Get("Category1.DestDir"); got != "movies" {
		t.Errorf("Category1.DestDir = %q, want the template's Movies category repaired", got)
	}
	byName := map[string]string{}
	for i := 1; len(f.keysWithPrefix(fmt.Sprintf("Category%d.", i))) > 0; i++ {
		name, _ := f.Get(CategoryKey(i, "Name"))
		dir, _ := f.Get(CategoryKey(i, "DestDir"))
		byName[strings.ToLower(name)] = dir
	}
	for _, name := range []string{"movies", "tv", "4k/movies", "music"} {
		if _, ok := byName[name]; !ok {
			t.Errorf("category %q is missing: %v", name, byName)
		}
	}
}

// TestSealIsIdempotent: a second start must write nothing, so the pod's config
// checksum and the app's restart do not change.
func TestSealIsIdempotent(t *testing.T) {
	s := Settings{
		AuthorizedIP: []string{"10.244.0.0/16"},
		MainDir:      "/data/downloads",
		DestDir:      "/data/downloads",
		InterDir:     "/data/downloads/incomplete",
		Categories:   []string{"tv", "movies"},
	}
	first, changed, err := Seal(imageConf(t), s)
	if err != nil || !changed {
		t.Fatalf("first seal: changed=%v err=%v", changed, err)
	}
	second, changed, err := Seal(first, s)
	if err != nil {
		t.Fatal(err)
	}
	if changed {
		t.Error("a second seal reported a change")
	}
	if string(second) != string(first) {
		t.Error("a second seal rewrote the file")
	}
}

// TestSealLeavesACommentsAndSpacingAlone: only the value lines it owns change, in
// place; a comment line that carries an '=' is not a key.
func TestSealLeavesACommentsAndSpacingAlone(t *testing.T) {
	const doc = "# MainDir=/old\nMainDir=/old\n# a note = with an equals\nAuthorizedIP=127.0.0.1\n"
	out, changed, err := Seal([]byte(doc), Settings{
		MainDir: "/data/downloads", DestDir: "/data/downloads", InterDir: "/data/downloads/incomplete",
		Categories: []string{"tv"},
	})
	if err != nil || !changed {
		t.Fatalf("seal: changed=%v err=%v", changed, err)
	}
	got := string(out)
	if !strings.HasPrefix(got, "# MainDir=/old\nMainDir=/data/downloads\n# a note = with an equals\n") {
		t.Errorf("the file's comments or order changed:\n%s", got)
	}
	if !strings.HasSuffix(got, "Category1.Name=tv\nCategory1.DestDir=tv\n") {
		t.Errorf("the category was not appended at the end:\n%s", got)
	}
}

// TestSealRefusesAnEmptyFile: the chart copies the image's template first, and a
// file without the web UI's directory would serve no page.
func TestSealRefusesAnEmptyFile(t *testing.T) {
	if _, _, err := Seal(nil, Settings{MainDir: "/data/downloads"}); err == nil {
		t.Fatal("an empty file was sealed")
	}
}

// TestSetEditsTheLastOccurrence: the app reads the file in order and the last value
// wins, so an earlier duplicate is not the one to edit.
func TestSetEditsTheLastOccurrence(t *testing.T) {
	f, err := Parse([]byte("MainDir=/one\nMainDir=/two\n"))
	if err != nil {
		t.Fatal(err)
	}
	if err := f.Set("MainDir", "/three"); err != nil {
		t.Fatal(err)
	}
	if got := string(f.Bytes()); got != "MainDir=/one\nMainDir=/three\n" {
		t.Fatalf("file = %q", got)
	}
}

// TestCategoryScanStopsAtAGap: NZBGet reads Category1, Category2 and so on until a
// number has no keys, so a new category goes into the gap and not after it.
func TestCategoryScanStopsAtAGap(t *testing.T) {
	f, err := Parse([]byte("Category1.Name=tv\nCategory1.DestDir=tv\nCategory3.Name=music\nCategory3.DestDir=music\n"))
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.ensureCategory("movies"); err != nil {
		t.Fatal(err)
	}
	if got, _ := f.Get("Category2.Name"); got != "movies" {
		t.Fatalf("Category2.Name = %q, want the category in the gap", got)
	}
	// The gap is filled, so the file is contiguous again and the app reads all three.
	for i := 1; i <= 3; i++ {
		if len(f.keysWithPrefix(fmt.Sprintf("Category%d.", i))) == 0 {
			t.Fatalf("category %d is still a gap", i)
		}
	}
	if len(f.keysWithPrefix("Category4.")) != 0 {
		t.Fatal("a fourth category appeared past the three the file names")
	}
}

// TestASpaceAroundTheEqualsIsNotTheAppsKey: NZBGet's name is everything before the
// '=', so `MainDir = x` is a different, invalid option; the box's key is appended.
func TestASpaceAroundTheEqualsIsNotTheAppsKey(t *testing.T) {
	f, err := Parse([]byte("MainDir = /old\n"))
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := f.Get("MainDir"); ok {
		t.Fatalf("Get(\"MainDir\") read %q from a spaced line", v)
	}
	if err := f.Set("MainDir", "/data/downloads"); err != nil {
		t.Fatal(err)
	}
	got := string(f.Bytes())
	if got != "MainDir = /old\nMainDir=/data/downloads\n" {
		t.Fatalf("file = %q", got)
	}
}

// TestAnArrsCategoryTakesItsSpellingFromTheArr: the image ships Movies and Music, and
// the app matches a category without case, but an Arr's own test compares the name
// exactly, so a seal that only set the directory left "music" failing against
// "Music". The existing category keeps its number and takes the Arr's spelling.
func TestAnArrsCategoryTakesItsSpellingFromTheArr(t *testing.T) {
	out, _, err := Seal(imageConf(t), Settings{
		MainDir:    "/config",
		DestDir:    "/data/downloads",
		InterDir:   "/data/downloads/incomplete",
		Categories: []string{"music", "movies"},
	})
	if err != nil {
		t.Fatal(err)
	}
	f, err := Parse(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"music", "movies"} {
		index, found := f.findCategory(want)
		if !found {
			t.Fatalf("no category %q after the seal", want)
		}
		name, _ := f.Get(fmt.Sprintf(categoryName, index))
		if name != want {
			t.Errorf("Category%d.Name = %q, want the Arr's %q", index, name, want)
		}
	}
	if n := strings.Count(string(out), ".Name=music\n") + strings.Count(string(out), ".Name=Music\n"); n != 1 {
		t.Errorf("the seal left %d music categories, want the image's one, renamed", n)
	}
}

func TestSealListensForTheOtherPods(t *testing.T) {
	conf := bytes.Replace(imageConf(t), []byte("ControlIP=0.0.0.0"), []byte("ControlIP=127.0.0.1"), 1)
	out, changed, err := Seal(conf, Settings{MainDir: "/config", DestDir: "/data/downloads", InterDir: "/data/downloads/intermediate"})
	if err != nil || !changed || !bytes.Contains(out, []byte("\nControlIP=0.0.0.0")) {
		t.Fatalf("changed %v, err %v; want ControlIP=0.0.0.0", changed, err)
	}
}
