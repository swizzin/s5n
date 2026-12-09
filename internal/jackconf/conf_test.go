package jackconf

import (
	"encoding/json"
	"strings"
	"testing"
)

// serverConfig is a ServerConfig.json as the pinned image writes one: every public
// property of Jackett.Common.Models.Config.ServerConfig, serialized by
// ConfigurationService.SaveConfig with Newtonsoft's indented formatting.
const serverConfig = `{
  "Port": 9117,
  "LocalBindAddress": "127.0.0.1",
  "AllowExternal": false,
  "AllowCORS": false,
  "APIKey": "0123456789abcdef0123456789abcdef",
  "AdminPassword": "5c0f0a1e2b",
  "InstanceId": "3b1e8f4a2c",
  "BlackholeDir": "",
  "UpdateDisabled": false,
  "UpdatePrerelease": false,
  "BasePathOverride": null,
  "BaseUrlOverride": null,
  "CacheEnabled": true,
  "CacheTtl": 2100,
  "CacheMaxResultsPerIndexer": 1000,
  "FlareSolverrUrl": null,
  "FlareSolverrMaxTimeout": 55000,
  "OmdbApiKey": null,
  "OmdbApiUrl": null,
  "ProxyType": 0,
  "ProxyUrl": null,
  "ProxyPort": null,
  "ProxyUsername": null,
  "ProxyPassword": null
}
`

func decode(t *testing.T, raw []byte) map[string]any {
	t.Helper()
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatalf("the file is not JSON: %v\n%s", err, raw)
	}
	return got
}

func TestAFreshFileHoldsEverySettingTheChartDecides(t *testing.T) {
	out, changed, err := Ensure(nil, Settings{Port: 9117, BasePath: "/jackett"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !changed {
		t.Fatal("a file that was not there was not reported as written")
	}
	got := decode(t, out)
	for key, want := range map[string]any{
		"Port":             float64(9117),
		"BasePathOverride": "/jackett",
		"BaseUrlOverride":  "",
		"AllowExternal":    true,
		"AdminPassword":    "",
		"UpdateDisabled":   true,
	} {
		if got[key] != want {
			t.Errorf("%s = %#v, want %#v", key, got[key], want)
		}
	}
	// The key the app mints on its first start is not the chart's, and a blackhole
	// nobody asked for is a directory no rule makes.
	for _, key := range []string{"APIKey", "BlackholeDir", "InstanceId"} {
		if _, ok := got[key]; ok {
			t.Errorf("%s is in a file the chart made: %#v", key, got[key])
		}
	}
}

func TestAnExistingFileKeepsEverySettingTheOperatorOwns(t *testing.T) {
	out, changed, err := Ensure([]byte(serverConfig), Settings{Port: 9118, BasePath: "jackett/"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if !changed {
		t.Fatal("the port and the prefix were rewritten and no change was reported")
	}
	got := decode(t, out)
	if got["APIKey"] != "0123456789abcdef0123456789abcdef" {
		t.Errorf("APIKey = %#v: the app's key is the operator's, and a rewrite would orphan it", got["APIKey"])
	}
	if got["InstanceId"] != "3b1e8f4a2c" {
		t.Errorf("InstanceId = %#v, want the app's own", got["InstanceId"])
	}
	if got["CacheTtl"] != float64(2100) || got["CacheMaxResultsPerIndexer"] != float64(1000) {
		t.Errorf("cache settings = %#v, want the app's own", got)
	}
	if got["Port"] != float64(9118) {
		t.Errorf("Port = %#v, want 9118", got["Port"])
	}
	if got["BasePathOverride"] != "/jackett" {
		t.Errorf("BasePathOverride = %#v, want /jackett with one leading and no trailing slash", got["BasePathOverride"])
	}
	if got["AdminPassword"] != "" {
		t.Errorf("AdminPassword = %#v, want empty so no dashboard asks for one", got["AdminPassword"])
	}
	if got["AllowExternal"] != true || got["UpdateDisabled"] != true {
		t.Errorf("AllowExternal = %#v, UpdateDisabled = %#v, want true and true", got["AllowExternal"], got["UpdateDisabled"])
	}
}

func TestABlackholeOutsideTheDataContractMovesIntoIt(t *testing.T) {
	in := strings.Replace(serverConfig, `"BlackholeDir": ""`, `"BlackholeDir": "/home/seedbox/blackhole"`, 1)
	out, _, err := Ensure([]byte(in), Settings{Port: 9117, BasePath: "/jackett"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if got := decode(t, out)["BlackholeDir"]; got != Blackhole {
		t.Errorf("BlackholeDir = %#v, want %s: no other tree outlives the pod", got, Blackhole)
	}
}

func TestABlackholeUnderTheDataContractIsKept(t *testing.T) {
	in := strings.Replace(serverConfig, `"BlackholeDir": ""`, `"BlackholeDir": "/data/downloads/manual"`, 1)
	out, _, err := Ensure([]byte(in), Settings{Port: 9117, BasePath: "/jackett"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if got := decode(t, out)["BlackholeDir"]; got != "/data/downloads/manual" {
		t.Errorf("BlackholeDir = %#v, want the operator's own directory under the data contract", got)
	}
}

func TestASecondRunChangesNothing(t *testing.T) {
	first, _, err := Ensure([]byte(serverConfig), Settings{Port: 9117, BasePath: "/jackett"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	second, changed, err := Ensure(first, Settings{Port: 9117, BasePath: "/jackett"})
	if err != nil {
		t.Fatalf("Ensure: %v", err)
	}
	if changed {
		t.Fatalf("a second run rewrote the file:\n%s", second)
	}
	if string(second) != string(first) {
		t.Fatalf("a second run returned a different file without a change")
	}
}

func TestAFileTheAppDidNotWriteIsRefused(t *testing.T) {
	if _, _, err := Ensure([]byte("{not json"), Settings{Port: 9117}); err == nil {
		t.Fatal("a half-written file was guessed at: the app's own settings would be lost")
	}
}

func TestTheBaseIsEmptyAtTheSiteRoot(t *testing.T) {
	for _, base := range []string{"", "/"} {
		out, _, err := Ensure(nil, Settings{Port: 9117, BasePath: base})
		if err != nil {
			t.Fatalf("Ensure(%q): %v", base, err)
		}
		if got := decode(t, out)["BasePathOverride"]; got != "" {
			t.Errorf("BasePathOverride = %#v for base %q, want none", got, base)
		}
	}
}

func TestPortReadsTheKeyTheAppWrites(t *testing.T) {
	got, ok := Port([]byte(serverConfig))
	if !ok || got != 9117 {
		t.Fatalf("Port = %d, %v; want 9117, true", got, ok)
	}
	if _, ok := Port([]byte("{}")); ok {
		t.Fatal("a file with no Port answered one")
	}
}
