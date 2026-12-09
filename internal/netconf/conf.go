// Package netconf writes Netronome's config.toml before the app starts. The chart
// owns the file (only `generate-config` and `update` write it, and every setting a
// person changes in its UI is a database row), so an init container writes it as the
// app's user at every start. A ConfigMap cannot carry it: its mount point is created
// on the config claim by the kubelet as root, and a config tree on a box belongs to
// the seedbox's user (docs/box.md "migrate").
package netconf

import (
	"fmt"
	"strconv"
)

// Config is what the chart decides: the address the app listens on, the prefix it
// serves itself under, and the database on the config claim.
type Config struct {
	Port     int
	BaseURL  string
	Database string
}

// The fixed settings, each one a decision the chart makes:
//
//   - the listener binds every interface, because the pod's own answer is what the
//     Service reaches;
//   - the whitelist covers every address, which is how its own login is off behind a
//     reverse proxy (internal/config/config.go:726-732 at v0.17.0);
//   - trusted_proxies is empty because the peer is the Gateway's proxy pod, whose
//     address this chart cannot name: a forwarded header is not trusted;
//   - an update check would call GitHub from the pod, and box updates the image.
const (
	host      = "0.0.0.0"
	whitelist = `["0.0.0.0/0", "::/0"]`
)

// Write returns the file Netronome reads at every start and whether it differs
// from existing. The file is the whole configuration, so a difference in any line
// is a rewrite rather than an edit.
func Write(existing []byte, cfg Config) ([]byte, bool) {
	out := []byte(render(cfg))
	return out, string(existing) != string(out)
}

func render(cfg Config) string {
	base := cfg.BaseURL
	if base == "" {
		base = "/"
	}
	return fmt.Sprintf(`check_for_updates = false

[database]
type = "sqlite"
path = %q

[server]
host = %q
port = %s
base_url = %q

[logging]
level = "info"

[auth]
whitelist = %s
trusted_proxies = []
`, cfg.Database, host, strconv.Itoa(cfg.Port), base, whitelist)
}
