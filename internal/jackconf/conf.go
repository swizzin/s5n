// Package jackconf writes the settings Jackett's chart owns into ServerConfig.json
// before the app starts. The file is the app's own: it saves it whenever a setting
// changes (ConfigurationService.SaveConfig, src/Jackett.Common/Services/ConfigurationService.cs:179
// at v0.25.97), so only the keys the chart decides are replaced and every other byte
// keeps the value the app or the operator gave it.
//
// The chart owns how the app is reached and who may reach it: the port, the URL
// prefix, the listen bind, the update check and the dashboard password. The API key
// and the indexers are the operator's and are never written here.
package jackconf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"strings"
)

// ServerConfig is the app's settings file, under the data folder its image names:
// XDG_CONFIG_HOME=/config and RuntimeSettings.DataFolder appends "Jackett"
// (src/Jackett.Common/Models/Config/RuntimeSettings.cs:29-38 at v0.25.97).
const ServerConfig = "Jackett/ServerConfig.json"

// Downloads is the data contract's downloads tree, the one writable tree that outlives
// a pod and that the rest of the box shares.
const Downloads = "/data/downloads"

// Blackhole is where a set BlackholeDir is moved when it lies outside the data
// contract: Jackett writes a grabbed .torrent there for a person to fetch by hand.
const Blackhole = Downloads + "/blackhole"

// Settings is what the chart decides: the port the app listens on and the prefix it
// serves itself under.
type Settings struct {
	Port     int
	BasePath string
}

// Ensure returns the file Jackett reads at every start and whether it differs from
// existing. The keys it sets are the chart's:
//
//   - Port, so the Service, the probe and the app agree;
//   - BasePathOverride, the route's prefix (ServerService.BasePath,
//     src/Jackett.Server/Services/ServerService.cs:64-76 at v0.25.97);
//   - AllowExternal, because the pod's Service reaches it on every interface;
//   - AdminPassword empty, which makes its dashboard login answer without a password
//     (SecurityService.CheckAuthorised, src/Jackett.Server/Services/SecurityService.cs:15-18):
//     box's login at the Gateway is the only one;
//   - UpdateDisabled, because the image is pinned and box moves it;
//   - BaseUrlOverride empty, so every link it builds is the box's own address.
func Ensure(existing []byte, s Settings) ([]byte, bool, error) {
	if s.Port < 1 || s.Port > 65535 {
		return nil, false, fmt.Errorf("port %d is not a port", s.Port)
	}
	keys := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(existing)) > 0 {
		if err := json.Unmarshal(existing, &keys); err != nil {
			return nil, false, fmt.Errorf("%s is not the JSON Jackett writes: %w", ServerConfig, err)
		}
	}
	set := func(key string, value any) {
		raw, err := json.Marshal(value)
		if err != nil {
			panic(err) // a string, an int and a bool always marshal
		}
		keys[key] = raw
	}
	set("Port", s.Port)
	set("BasePathOverride", prefix(s.BasePath))
	set("BaseUrlOverride", "")
	set("AllowExternal", true)
	set("AdminPassword", "")
	set("UpdateDisabled", true)

	if raw, ok := keys["BlackholeDir"]; ok {
		var dir string
		if err := json.Unmarshal(raw, &dir); err != nil {
			return nil, false, fmt.Errorf("%s: BlackholeDir is %s, not a path", ServerConfig, raw)
		}
		if dir != "" && dir != Downloads && !strings.HasPrefix(dir, Downloads+"/") {
			set("BlackholeDir", Blackhole)
		}
	}

	out, err := json.MarshalIndent(keys, "", "  ")
	if err != nil {
		return nil, false, fmt.Errorf("%s: %w", ServerConfig, err)
	}
	out = append(out, '\n')
	return out, string(out) != string(existing), nil
}

// prefix is a base path the way the app stores it: one leading slash and none after,
// because BasePath trims the trailing one at every request. An app served at the
// site root stores none.
func prefix(base string) string {
	base = strings.TrimSpace(base)
	if base == "" || base == "/" {
		return ""
	}
	return "/" + strings.Trim(base, "/")
}

// Port is the port a ServerConfig.json holds, for a rewriter or a diagnostic to read
// the same key this package writes; ok is false for a file that is absent or says
// nothing.
func Port(raw []byte) (port int, ok bool) {
	var keys map[string]json.RawMessage
	if err := json.Unmarshal(raw, &keys); err != nil {
		return 0, false
	}
	value, present := keys["Port"]
	if !present {
		return 0, false
	}
	var p int
	if err := json.Unmarshal(value, &p); err != nil {
		return 0, false
	}
	if p < 1 || p > 65535 {
		return 0, false
	}
	return p, true
}
