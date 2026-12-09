package syncthing

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

// sourcePlan: the source kept its home in the official image's volume, and a
// shared folder in the library tree. Every path is invented.
const sourcePlan = `version: 2
apps:
  syncthing:
    kind: kubernetes
    source: syncthing
    config: /srv/apps/syncthing
    paths:
      - from: /var/syncthing/config
        to: /config
      - from: /library
        to: /data/media
`

// sourceConfig is one of the two configs a source writes, by the version in its
// root element.
func sourceConfig(t *testing.T, tag string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("testdata", "config-"+tag+".xml"))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// input stages one source's home: config.xml and the identity beside it.
func input(t *testing.T, tag string) rewrite.Input {
	t.Helper()
	p, err := plan.Parse([]byte(sourcePlan))
	if err != nil {
		t.Fatalf("parse plan: %v", err)
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		configName: sourceConfig(t, tag),
		"cert.pem": "the device's certificate",
		"key.pem":  "the device's key",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return rewrite.Input{App: "syncthing", Dir: dir, Plan: p}
}

func read(t *testing.T, dir string) string {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(dir, configName))
	if err != nil {
		t.Fatal(err)
	}
	return string(raw)
}

// changes is a report's edits by place, for a test that asks whether one happened.
func changes(rep rewrite.Report) map[string]rewrite.Change {
	out := map[string]rewrite.Change{}
	for _, c := range rep.Changes {
		out[c.Where] = c
	}
	return out
}

// left is a report's left values by place.
func left(rep rewrite.Report) map[string]rewrite.Left {
	out := map[string]rewrite.Left{}
	for _, l := range rep.Left {
		out[l.Where] = l
	}
	return out
}

// The whole job on a 2.x source: every folder moves through the plan, the
// device's identity and its peers stay, the GUI's own login goes, and every byte
// the edit did not name is still the file's.
func TestItMovesTheFoldersAndDropsTheGUIsLogin(t *testing.T) {
	in := input(t, "2.1.7")
	source := sourceConfig(t, "2.1.7")

	rep, err := (rewriter{}).Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if rep.Blocked() {
		t.Fatalf("the plan blocked the run: %v", rep.Uncovered)
	}
	if got := read(t, in.Dir); got != source {
		t.Fatalf("Check wrote to the file")
	}
	got := changes(rep)
	for _, where := range []string{"folder[sync]/path", "folder[shared]/path", "gui/user", "gui/password", "gui/tls"} {
		if _, ok := got[where]; !ok {
			t.Errorf("the report does not name %s: %v", where, rep.Changes)
		}
	}
	if _, ok := got["gui/apikey"]; ok {
		t.Error("the report says the API key changed")
	}

	if _, err := (rewriter{}).Write(context.Background(), in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	want := strings.ReplaceAll(source, `path="/var/syncthing/config/Sync"`, `path="/config/Sync"`)
	want = strings.ReplaceAll(want, `path="/library/Shared"`, `path="/data/media/Shared"`)
	want = strings.ReplaceAll(want, `    <gui enabled="true" tls="true" sendBasicAuthPrompt="false">`, `    <gui enabled="true" tls="false" sendBasicAuthPrompt="false">`)
	want = strings.ReplaceAll(want, "        <user>operator</user>\n        <password>$2a$10$abcdefghijklmnopqrstuvwxyz</password>\n", "")
	if out := read(t, in.Dir); out != want {
		t.Errorf("the staging file is not the source's with the named edits:\n%s\nwant\n%s", out, want)
	}
	if !strings.Contains(read(t, in.Dir), `<apikey>Yv4SLxTrijLrfe7buAiK5egSDPmk9hJ6</apikey>`) {
		t.Error("the GUI's API key was lost")
	}
	// The identity is not the rewriter's to carry, but a run that left it is not
	// one box can be the same device with.
	for _, name := range []string{"cert.pem", "key.pem"} {
		if _, err := os.Stat(filepath.Join(in.Dir, name)); err != nil {
			t.Errorf("%s did not survive the rewrite: %v", name, err)
		}
	}
	// What the chart's init owns is left, and said once: the report's rows are
	// what explain why a value a person set is not the one the box has.
	kept := left(rep)
	for _, where := range []string{"options/listenAddress", "gui/address"} {
		if _, ok := kept[where]; !ok {
			t.Errorf("the report does not leave %s: %v", where, rep.Left)
		}
	}
	if _, ok := kept["defaults/folder@path"]; ok {
		t.Errorf("the report leaves an empty default folder path: %#v", kept["defaults/folder@path"])
	}
}

// A 1.x source is the same app's file at another version: the folders and the GUI
// login move, and elements this version has that 2.x dropped survive.
func TestA1xConfigIsRewrittenToo(t *testing.T) {
	in := input(t, "1.27")
	rep, err := (rewriter{}).Write(context.Background(), in)
	if err != nil {
		t.Fatalf("Write: %v", err)
	}
	out := read(t, in.Dir)
	for _, want := range []string{
		`<folder id="sync" label="Sync" path="/config/Sync"`,
		`<folder id="shared" label="Shared" path="/data/media/Shared"`,
		`<apikey>0123456789abcdef0123456789abcdef</apikey>`,
		`<versioning type="simple">`,
		`<param key="keep" val="5"></param>`,
		"<unackedNotificationID>authenticationUserAndPassword</unackedNotificationID>",
		`<device id="W7ZM46M-VRCOU3D-K7ZMJQH-CK4HQI6-ZK2ETCJ-B45HKOP-WOOPDDU-VID5QQ6"`,
	} {
		if !strings.Contains(out, want) {
			t.Errorf("the result lost %s", want)
		}
	}
	for _, gone := range []string{"<user>operator</user>", "<password>", `tls="true"`} {
		if strings.Contains(out, gone) {
			t.Errorf("the result still holds %s", gone)
		}
	}
	if len(rep.Uncovered) != 0 {
		t.Errorf("a 1.x folder is uncovered: %v", rep.Uncovered)
	}
	// The chart's init owns the default a new folder starts from, so the source's
	// is left and named rather than rewritten.
	if got, ok := left(rep)["defaults/folder@path"]; !ok || got.What != "~/Sync" {
		t.Errorf("the report leaves defaults/folder@path = %#v, want the source's ~/Sync", got)
	}
}

// syncthingHomePlan: the official image's home, and two folders kept in it, one
// stored as ~/<name> and one by its absolute path.
const syncthingHomePlan = `version: 2
apps:
  syncthing:
    kind: kubernetes
    source: syncthing
    config: /srv/apps/syncthing/config
    home: /var/syncthing
    homeHost: /srv/apps/syncthing
    paths:
      - from: /var/syncthing/config
        to: /config
      - from: /var/syncthing/home-abs
        to: /data/sync/home-abs
      - from: /var/syncthing/home-tilde
        to: /data/sync/home-tilde
`

// homeConfig is a config.xml whose folders are in the image's home, as a source
// that added them through its GUI writes them.
const homeConfig = `<configuration version="52">
    <folder id="tilde" label="Tilde" path="~/home-tilde" type="sendreceive"></folder>
    <folder id="abs" label="Absolute" path="/var/syncthing/home-abs" type="sendreceive"></folder>
</configuration>
`

// staged writes one config and the identity beside it into a fresh directory and
// returns the input a rewriter is handed for it.
func staged(t *testing.T, planDoc, config string) rewrite.Input {
	t.Helper()
	p, err := plan.Parse([]byte(planDoc))
	if err != nil {
		t.Fatalf("parse plan: %v", err)
	}
	dir := t.TempDir()
	for name, content := range map[string]string{
		configName: config,
		"cert.pem": "the device's certificate",
		"key.pem":  "the device's key",
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return rewrite.Input{App: "syncthing", Dir: dir, Plan: p}
}

// A folder written ~/<name> is in the source image's home: the file gets the
// absolute path the plan settles, so the box's copy holds no path it cannot read.
func TestItExpandsAFolderPathWrittenFromTheHome(t *testing.T) {
	in := staged(t, syncthingHomePlan, homeConfig)
	rep, err := (rewriter{}).Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if rep.Blocked() {
		t.Fatalf("the plan blocked the run: %v", rep.Uncovered)
	}
	if _, ok := changes(rep)["folder[tilde]/path"]; !ok {
		t.Errorf("the report does not name the expanded folder path: %v", rep.Changes)
	}
	if _, err := (rewriter{}).Write(context.Background(), in); err != nil {
		t.Fatalf("Write: %v", err)
	}
	out := read(t, in.Dir)
	for _, want := range []string{`path="/data/sync/home-tilde"`, `path="/data/sync/home-abs"`} {
		if !strings.Contains(out, want) {
			t.Errorf("the result does not hold %s:\n%s", want, out)
		}
	}
	if strings.Contains(out, `path="~`) {
		t.Errorf("the result still holds a ~ path:\n%s", out)
	}
	// The absolute path is the plan's target, so a second pass has nothing to do.
	again, err := (rewriter{}).Write(context.Background(), in)
	if err != nil {
		t.Fatalf("second Write: %v", err)
	}
	if len(again.Changes) != 0 {
		t.Errorf("the second pass reports %v", again.Changes)
	}
}

// An image whose home box cannot name leaves a ~ path with no directory to be
// relative to: the rewriter refuses and names the folder, and writes nothing.
func TestAFolderPathWithNoKnownHomeIsRefused(t *testing.T) {
	doc := strings.Replace(syncthingHomePlan, "    home: /var/syncthing\n    homeHost: /srv/apps/syncthing\n", "", 1)
	in := staged(t, doc, homeConfig)
	source := read(t, in.Dir)
	_, err := (rewriter{}).Check(context.Background(), in)
	if err == nil {
		t.Fatal("Check accepted a ~ folder path with no home to expand it from")
	}
	if !strings.Contains(err.Error(), "tilde") || !strings.Contains(err.Error(), "~/home-tilde") {
		t.Errorf("the refusal does not name the folder: %v", err)
	}
	if got := read(t, in.Dir); got != source {
		t.Error("the refused Check changed the file")
	}
}

// A folder path no rule covers is the operator's to settle: Check names it and
// nothing is written.
func TestAnUncoveredFolderPathStopsTheWrite(t *testing.T) {
	in := input(t, "2.1.7")
	in.Plan.Apps["syncthing"] = plan.App{
		Kind: "kubernetes", Source: "syncthing", Config: "/srv/apps/syncthing",
		Paths: []plan.PathRule{{From: "/var/syncthing/config", To: "/config"}},
	}
	source := read(t, in.Dir)
	rep, err := (rewriter{}).Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Uncovered) != 1 || rep.Uncovered[0].Path != "/library/Shared" {
		t.Fatalf("uncovered = %#v, want the shared folder's path", rep.Uncovered)
	}
	if !rep.Blocked() {
		t.Error("a folder path no rule covers did not block the run")
	}
	if _, err := (rewriter{}).Write(context.Background(), in); err == nil {
		t.Fatal("Write accepted a folder path no rule covers")
	}
	if got := read(t, in.Dir); got != source {
		t.Error("a blocked Write changed the file")
	}
}

// A second pass over the result changes nothing, which is what lets apply run the
// rewriter twice without a second different answer.
func TestWriteIsIdempotent(t *testing.T) {
	in := input(t, "2.1.7")
	if _, err := (rewriter{}).Write(context.Background(), in); err != nil {
		t.Fatalf("first Write: %v", err)
	}
	once := read(t, in.Dir)
	rep, err := (rewriter{}).Write(context.Background(), in)
	if err != nil {
		t.Fatalf("second Write: %v", err)
	}
	if len(rep.Changes) != 0 {
		t.Errorf("the second pass reports %v", rep.Changes)
	}
	if got := read(t, in.Dir); got != once {
		t.Errorf("the second pass changed the file:\n%s\nwant\n%s", got, once)
	}
}

// Without the identity the copied home is a new device, and every peer would have
// to accept it again: that is a refusal, not a config box writes.
func TestAHomeWithoutItsIdentityIsRefused(t *testing.T) {
	for _, missing := range []string{"cert.pem", "key.pem"} {
		t.Run(missing, func(t *testing.T) {
			in := input(t, "2.1.7")
			if err := os.Remove(filepath.Join(in.Dir, missing)); err != nil {
				t.Fatal(err)
			}
			_, err := (rewriter{}).Check(context.Background(), in)
			if err == nil {
				t.Fatalf("Check accepted a home without %s", missing)
			}
			if !strings.Contains(err.Error(), missing) {
				t.Errorf("the refusal does not name %s: %v", missing, err)
			}
		})
	}
}

// A config the source never wrote is not this rewriter's to block: the chart's
// init writes a fresh one, and the run says so rather than pretending it moved
// something.
func TestAConfigThatIsNotThereIsANote(t *testing.T) {
	in := input(t, "2.1.7")
	if err := os.Remove(filepath.Join(in.Dir, configName)); err != nil {
		t.Fatal(err)
	}
	rep, err := (rewriter{}).Check(context.Background(), in)
	if err != nil {
		t.Fatalf("Check: %v", err)
	}
	if len(rep.Notes) != 1 || !strings.Contains(rep.Notes[0], "new device") {
		t.Errorf("notes = %v, want one saying the box is a new device", rep.Notes)
	}
}
