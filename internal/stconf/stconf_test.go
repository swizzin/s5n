package stconf

// stconf_test.go holds the config Syncthing writes to the elements the chart owns: an
// option it does not name keeps its value, an element this tag added survives, and a
// second run over the result changes no byte.

import (
	"encoding/xml"
	"os"
	"strings"
	"testing"
)

// settings is the chart's: the GUI port from values.yaml, a picked node port, and the
// data contract's folder.
func settings() Settings { return Settings{GUIPort: 8384, SyncPort: 32437, Folder: "/data/sync"} }

// config is the parts of a config.xml a test asks about, decoded the way a reader would.
// It is a test's own view: the package itself never unmarshals.
type config struct {
	Version string `xml:"version,attr"`
	Device  []struct {
		ID   string `xml:"id,attr"`
		Name string `xml:"name,attr"`
	} `xml:"device"`
	GUI struct {
		Enabled bool   `xml:"enabled,attr"`
		Address string `xml:"address"`
		APIKey  string `xml:"apikey"`
	} `xml:"gui"`
	Options struct {
		Listen  []string `xml:"listenAddress"`
		Local   bool     `xml:"localAnnounceEnabled"`
		NAT     bool     `xml:"natEnabled"`
		Browser bool     `xml:"startBrowser"`
	} `xml:"options"`
	Defaults struct {
		Folder struct {
			Path string `xml:"path,attr"`
		} `xml:"folder"`
	} `xml:"defaults"`
}

func decode(t *testing.T, data []byte) config {
	t.Helper()
	var c config
	if err := xml.Unmarshal(data, &c); err != nil {
		t.Fatalf("the result is not well-formed XML: %v\n%s", err, data)
	}
	return c
}

// assertSettings is what every case ends with: the chart's settings, and the one port
// twice.
func assertSettings(t *testing.T, c config, s Settings) {
	t.Helper()
	if !c.GUI.Enabled {
		t.Error("the GUI is disabled: nothing could reach the app but a port-forward")
	}
	if want := guiAddress(s.GUIPort); c.GUI.Address != want {
		t.Errorf("gui/address = %q, want %q", c.GUI.Address, want)
	}
	want := []string{"tcp://:32437", "quic://:32437"}
	if strings.Join(c.Options.Listen, ",") != strings.Join(want, ",") {
		t.Errorf("options/listenAddress = %v, want %v", c.Options.Listen, want)
	}
	if c.Options.Local || c.Options.NAT || c.Options.Browser {
		t.Errorf("localAnnounceEnabled=%v natEnabled=%v startBrowser=%v, want every one false",
			c.Options.Local, c.Options.NAT, c.Options.Browser)
	}
	if c.Defaults.Folder.Path != s.Folder {
		t.Errorf("defaults/folder path = %q, want %q", c.Defaults.Folder.Path, s.Folder)
	}
}

// A file the pinned image wrote: its identity, its API key and its own settings are kept,
// and only the elements this package owns move.
func TestARealConfigKeepsEverythingElse(t *testing.T) {
	existing, err := os.ReadFile("testdata/config-2.1.7.xml")
	if err != nil {
		t.Fatal(err)
	}
	out, changed, err := Ensure(existing, settings())
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if !changed {
		t.Fatal("a config that binds the loopback and announces locally was reported unchanged")
	}
	before, after := decode(t, existing), decode(t, out)
	assertSettings(t, after, settings())
	if before.GUI.APIKey == "" || after.GUI.APIKey != before.GUI.APIKey {
		t.Errorf("the GUI API key changed: %q -> %q", before.GUI.APIKey, after.GUI.APIKey)
	}
	if len(after.Device) != len(before.Device) || after.Device[0].ID != before.Device[0].ID {
		t.Errorf("the device identity changed: %+v -> %+v", before.Device, after.Device)
	}
	if after.Version != before.Version || after.Version != configVersion {
		t.Errorf("config version = %q, want the image's %q", after.Version, configVersion)
	}
	// The notice that no GUI user is set is the app's own to show, and the chart does not
	// silence it.
	if !strings.Contains(string(out), "authenticationUserAndPassword") {
		t.Error("the GUI-authentication notice was dropped from the config")
	}
	// The rest of the document is the file's: comparing the untouched halves is what
	// proves the rewrite is not a struct round trip.
	for _, keep := range []string{
		"<ldap></ldap>",
		"<minHomeDiskFree unit=\"%\">1</minHomeDiskFree>",
		"<globalAnnounceServer>default</globalAnnounceServer>",
		"<relaysEnabled>true</relaysEnabled>",
	} {
		if !strings.Contains(string(out), keep) {
			t.Errorf("the result lost %s", keep)
		}
	}
}

// A second run is a no-op: the chart's init container runs on every start, and a config it
// rewrites every time would roll the pod for nothing.
func TestASecondRunChangesNoByte(t *testing.T) {
	existing, err := os.ReadFile("testdata/config-2.1.7.xml")
	if err != nil {
		t.Fatal(err)
	}
	once, _, err := Ensure(existing, settings())
	if err != nil {
		t.Fatal(err)
	}
	twice, changed, err := Ensure(once, settings())
	if err != nil {
		t.Fatalf("second run: %v", err)
	}
	if changed {
		t.Error("the second run reported a change")
	}
	if string(twice) != string(once) {
		t.Fatalf("the second run rewrote the file:\n%s\nwant\n%s", twice, once)
	}
}

// A fresh box has no file: the minimal config is what the chart's settings ask for, and it
// is itself idempotent.
func TestAnAbsentFileBecomesTheMinimalConfig(t *testing.T) {
	out, changed, err := Ensure(nil, settings())
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if !changed {
		t.Fatal("an absent file was reported unchanged")
	}
	c := decode(t, out)
	assertSettings(t, c, settings())
	if c.Version != configVersion {
		t.Errorf("config version = %q, want %q: an older one runs migrations on every first start", c.Version, configVersion)
	}

	again, changed, err := Ensure(out, settings())
	if err != nil {
		t.Fatal(err)
	}
	if changed || string(again) != string(out) {
		t.Errorf("the minimal config is not idempotent:\n%s\nwant\n%s", again, out)
	}
}

// A file with no options and no defaults is not what Syncthing writes, but a hand-written
// one must not leave the app on its own defaults.
func TestAMissingSectionIsCreated(t *testing.T) {
	out, changed, err := Ensure([]byte("<configuration version=\"52\"></configuration>"), settings())
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	if !changed {
		t.Fatal("a config with none of the settings was reported unchanged")
	}
	assertSettings(t, decode(t, out), settings())
	again, changed, err := Ensure(out, settings())
	if err != nil {
		t.Fatal(err)
	}
	if changed || string(again) != string(out) {
		t.Errorf("a created section is not stable:\n%s\nwant\n%s", again, out)
	}
}

// More than one listen address is more than one way in: only the chart's pair survives.
func TestExtraListenAddressesAreDropped(t *testing.T) {
	in := `<configuration version="52"><options>
        <listenAddress>default</listenAddress>
        <listenAddress>tcp://0.0.0.0:22000</listenAddress>
        <listenAddress>dynamic+https://relays.syncthing.net/endpoint</listenAddress>
        <localAnnounceEnabled>true</localAnnounceEnabled>
    </options></configuration>`
	out, _, err := Ensure([]byte(in), settings())
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	assertSettings(t, decode(t, out), settings())
	if n := strings.Count(string(out), "<listenAddress>"); n != 2 {
		t.Errorf("the result holds %d listen addresses, want 2:\n%s", n, out)
	}
}

// An element this package knows nothing about is a setting some other version owns: it is
// kept exactly where and as it was.
func TestUnknownElementsSurvive(t *testing.T) {
	in := `<configuration version="52">
    <gui enabled="false">
        <address>127.0.0.1:8384</address>
        <s5n-unknown keep="yes">a value</s5n-unknown>
    </gui>
    <options><futureOption>7</futureOption></options>
</configuration>`
	out, _, err := Ensure([]byte(in), settings())
	if err != nil {
		t.Fatalf("ensure: %v", err)
	}
	for _, keep := range []string{
		`<s5n-unknown keep="yes">a value</s5n-unknown>`,
		"<futureOption>7</futureOption>",
	} {
		if !strings.Contains(string(out), keep) {
			t.Errorf("the result lost %s:\n%s", keep, out)
		}
	}
	assertSettings(t, decode(t, out), settings())
}

// Edit is the other half of this package: a caller that is not the chart changes one
// element and every other byte stays as the file had it, because the rest is the app's.
func TestEditKeepsEveryOtherByte(t *testing.T) {
	in := `<configuration version="52">
    <gui enabled="true" tls="true">
        <address>0.0.0.0:8384</address>
        <user>someone</user>
        <password>$2a$10$notarealhash</password>
        <apikey>Yv4SLxTrijLrfe7buAiK5egSDPmk9hJ6</apikey>
    </gui>
    <options><futureOption keep="yes">7</futureOption></options>
</configuration>
`
	out, changed, err := Edit([]byte(in), func(root *Element) {
		gui := root.Child("gui")
		gui.SetAttr("tls", "false")
		gui.Child("user").Remove()
		gui.Child("password").Remove()
	})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	if !changed {
		t.Fatal("an edit that removed two elements was reported unchanged")
	}
	want := `<configuration version="52">
    <gui enabled="true" tls="false">
        <address>0.0.0.0:8384</address>
        <apikey>Yv4SLxTrijLrfe7buAiK5egSDPmk9hJ6</apikey>
    </gui>
    <options><futureOption keep="yes">7</futureOption></options>
</configuration>
`
	if string(out) != want {
		t.Errorf("edit changed more than it was asked to:\n%s\nwant\n%s", out, want)
	}
}

// An edit that changes nothing leaves the bytes alone: a second run over an app's real
// file is the proof that this is a token edit and not a struct round trip.
func TestEditOfNothingIsTheSameBytes(t *testing.T) {
	existing, err := os.ReadFile("testdata/config-2.1.7.xml")
	if err != nil {
		t.Fatal(err)
	}
	out, changed, err := Edit(existing, func(root *Element) {
		if gui := root.Child("gui"); gui != nil {
			gui.Attr("tls")
		}
	})
	if err != nil {
		t.Fatalf("edit: %v", err)
	}
	if changed || string(out) != string(existing) {
		t.Error("an edit that changed nothing rewrote the file")
	}
}

// Something that is not a config.xml is refused, as Ensure refuses it.
func TestEditRefusesSomethingElse(t *testing.T) {
	if _, _, err := Edit([]byte("<preferences/>"), func(*Element) {}); err == nil {
		t.Error("another root element was accepted")
	}
}

// The file is the app's, and one that is not a config.xml is refused rather than rewritten:
// an Unmarshal-into-a-struct habit is how a file is emptied of what it held.
func TestSomethingElseIsRefused(t *testing.T) {
	for name, in := range map[string]string{
		"another root":     "<preferences/>",
		"not xml":          "listen=22000",
		"unclosed element": "<configuration><options>",
	} {
		if _, _, err := Ensure([]byte(in), settings()); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	if _, _, err := Ensure([]byte("<configuration/>"), Settings{GUIPort: 0, SyncPort: 1, Folder: "/data/sync"}); err == nil {
		t.Error("a GUI port of 0 was accepted")
	}
}

func TestAConfigWithoutAnAPIKeyGetsOneThatStays(t *testing.T) {
	seen := map[string]bool{}
	for name, in := range map[string]string{
		"no file":     "",
		"no key":      `<configuration version="52"><gui enabled="true"></gui></configuration>`,
		"a blank key": `<configuration version="52"><gui enabled="true"><apikey> </apikey></gui></configuration>`,
	} {
		out, _, err := Ensure([]byte(in), settings())
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		key := decode(t, out).GUI.APIKey
		if len(key) < 20 || seen[key] {
			t.Errorf("%s: the key is %q, want a new random one", name, key)
		}
		seen[key] = true
		again, changed, err := Ensure(out, settings())
		if err != nil {
			t.Fatalf("%s, again: %v", name, err)
		}
		if changed || decode(t, again).GUI.APIKey != key {
			t.Errorf("%s: the next start changed the key", name)
		}
	}
}
