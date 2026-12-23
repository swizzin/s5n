// Package delconf seals the Deluge config files its two processes read at start: the
// daemon's listener and download paths, the web UI's prefix, port and own login, and the
// account and host entry that make the web UI come up connected to its daemon. Every
// other key is the person's or a migration's and is left as it was.
//
// Deluge stores each config file as two concatenated JSON objects, a version header and
// the settings (deluge/config.py:450-490 at 2.2.0), so a file is read and written whole.
package delconf

import (
	"bytes"
	"crypto/sha1" //nolint:gosec // the app's own scheme: web.conf stores sha1(salt+password)
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strconv"
	"strings"
)

// HostID is the hostlist entry the chart owns: any unique name is enough
// (deluge/ui/hostlist.py:25-28 at 2.2.0), and this one says what it is.
const HostID = "localclient"

// The RPC port the daemon binds to localhost when allow_remote is off
// (deluge/core/preferencesmanager.py:41-42, deluge/core/rpcserver.py:389-413 at 2.2.0)
// and the version header each file carries, its own `file_version`
// (configmanager.py:89: 1 for core.conf, web/server.py:703: 2, hostlist.py:106: 3).
const (
	RPCPort    = 58846
	fileCore   = 1
	fileWeb    = 2
	fileHosts  = 3
	saltLen    = 20
	authAdmin  = 10
	authNormal = 5
	authFormat = 3
)

// AutobrrUser is the daemon account autobrr's Deluge downloader signs in as, written on
// every start while autobrr is enabled and no file may set it.
const AutobrrUser = "autobrr"

// Settings is everything the chart owns across those files. A zero ThinUser or a false
// ThinClient removes the desktop client's account; the daemon's port itself is always the
// pod network's, because autobrr dials it in the release.
type Settings struct {
	// Base is the prefix the web UI builds its links and its cookie under, which the
	// route keeps (values.yaml rewritePath).
	Base string
	// HostID names the hostlist entry pointing at the daemon.
	HostID string
	// DaemonPassword is the localclient line's password and the one hostlist stores;
	// it is never the web password.
	DaemonPassword string
	// WebPassword is what a client signs in to the JSON API with (the Arrs do).
	WebPassword string
	// BypassSubnets is what gets an admin session without a login: the release's
	// addresses, the same list qBittorrent's login skip takes.
	BypassSubnets []string
	// WebPort is the port deluge-web listens on.
	WebPort int
	// ThinClient adds the desktop client's admin account, named ThinUser.
	ThinClient bool
	// ThinUser is the box login, the account the thin client signs in as.
	ThinUser string
	// ThinPassword is that account's password.
	ThinPassword string
	// Autobrr adds autobrr's downloader account, named AutobrrUser, at NORMAL.
	Autobrr bool
	// AutobrrUser is that account's name.
	AutobrrUser string
	// AutobrrPassword is that account's password.
	AutobrrPassword string
	// PeerPort is the granted peer port, which both ends of listen_ports carry.
	PeerPort int
	// DownloadDir is where a torrent is left for an Arr to import, on the data claim.
	DownloadDir string
	// TorrentFilesDir is where a .torrent copy is kept, on the config claim.
	TorrentFilesDir string
}

// SealWeb writes the web UI's prefix, port, own login and daemon connection. The login
// is a salt and a digest (deluge/ui/web/auth.py:122-130 at 2.2.0); the salt is derived
// from the password so a re-run rewrites nothing.
func SealWeb(existing []byte, s Settings) ([]byte, bool, error) {
	fields, err := parse(existing, fileWeb)
	if err != nil {
		return existing, false, err
	}
	salt, hash := webLogin(s.WebPassword)
	bypass, err := json.Marshal(nonNil(s.BypassSubnets))
	if err != nil {
		return existing, false, err
	}
	want := map[string]json.RawMessage{
		"base":                raw(s.Base),
		"port":                raw(s.WebPort),
		"https":               raw(false),
		"interface":           raw("0.0.0.0"),
		"default_daemon":      raw(s.HostID),
		"pwd_salt":            raw(salt),
		"pwd_sha1":            raw(hash),
		"auth_bypass_subnets": bypass,
	}
	return sealFile(existing, fileWeb, fields, want)
}

// SealHostlist points the web UI at its own daemon: the host entry it dials with the
// daemon's credentials (deluge/ui/hostlist.py:25-28 at 2.2.0). A person's other daemons
// stay.
func SealHostlist(existing []byte, s Settings) ([]byte, bool, error) {
	fields, err := parse(existing, fileHosts)
	if err != nil {
		return existing, false, err
	}
	hosts, err := hostEntries(fields["hosts"])
	if err != nil {
		return existing, false, err
	}
	ours := []any{s.HostID, "127.0.0.1", RPCPort, s.HostID, s.DaemonPassword}
	// An Arr connects an unconnected web UI to the first 127.0.0.1 entry:
	// https://github.com/Sonarr/Sonarr/blob/v4.0.15.2941/src/NzbDrone.Core/Download/Clients/Deluge/DelugeProxy.cs#L357
	ordered := [][]any{ours}
	for _, h := range hosts {
		if len(h) == 0 || h[0] != s.HostID {
			ordered = append(ordered, h)
		}
	}
	want := map[string]json.RawMessage{"hosts": marshal(ordered)}
	return sealFile(existing, fileHosts, fields, want)
}

// SealCore writes the daemon's listener, the data contract's paths and the two plugins
// this chart's app depends on. A person's other plugins and settings stay.
func SealCore(existing []byte, s Settings) ([]byte, bool, error) {
	fields, err := parse(existing, fileCore)
	if err != nil {
		return existing, false, err
	}
	plugins, err := pluginList(fields["enabled_plugins"])
	if err != nil {
		return existing, false, err
	}
	for _, name := range []string{labelPlugin, presetPlugin} {
		if !pluginListed(plugins, name) {
			plugins = append(plugins, name)
		}
	}
	want := map[string]json.RawMessage{
		"download_location":     raw(s.DownloadDir),
		"torrentfiles_location": raw(s.TorrentFilesDir),
		// Completed files are added in place, as qBittorrent's category paths leave
		// them: a move would be a copy across the Arr's import boundary.
		"move_completed":      raw(false),
		"move_completed_path": raw(s.DownloadDir),
		// One port, both ends: the grant holds the number peers reach.
		"listen_ports": marshal([]int{s.PeerPort, s.PeerPort}),
		"random_port":  raw(false),
		// The daemon answers the pod network: autobrr's Deluge downloader dials 58846
		// from its own pod, and the release's policy is what keeps every other pod out
		// (deluge/core/rpcserver.py:410-413 at 2.2.0: this key is the bind address).
		"allow_remote":    raw(true),
		"daemon_port":     raw(RPCPort),
		"enabled_plugins": marshal(plugins),
	}
	return sealFile(existing, fileCore, fields, want)
}

// SealAuth owns the daemon's localclient line, the desktop client's account while its
// switch is on, and autobrr's while autobrr is. Every other account is a person's or a
// migration's and comes back exactly as it was.
func SealAuth(existing []byte, s Settings) ([]byte, bool, error) {
	// The accounts this chart owns, by name, in the order they are written: the desktop
	// client is an administrator of the daemon, autobrr needs no more than NORMAL
	// (core.add_torrent_file and the label plugin's calls are @export's default level,
	// AUTH_LEVEL_NORMAL, deluge/core/rpcserver.py:58 at 2.2.0).
	type account struct {
		password string
		level    int
	}
	owned := map[string]account{}
	order := []string{}
	own := func(user, password string, level int) {
		if _, have := owned[user]; have {
			return
		}
		owned[user] = account{password, level}
		order = append(order, user)
	}
	if s.ThinClient && s.ThinUser != "" {
		own(s.ThinUser, s.ThinPassword, authAdmin)
	}
	if s.Autobrr && s.AutobrrUser != "" {
		own(s.AutobrrUser, s.AutobrrPassword, authNormal)
	}
	text := string(existing)
	trailing := strings.HasSuffix(text, "\n")
	lines := []string{}
	if strings.TrimSpace(text) != "" {
		lines = strings.Split(strings.TrimRight(text, "\n"), "\n")
	}
	out := make([]string, 0, len(lines)+2)
	have := map[string]bool{}
	ours := func(user string) bool { return user == s.ThinUser || user == s.AutobrrUser }
	for _, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		user, _, ok := splitAuth(line)
		if !ok {
			return existing, false, fmt.Errorf("auth: %q is not user:password:level", line)
		}
		switch {
		case user == s.HostID:
			out = append(out, authLine(s.HostID, s.DaemonPassword, authAdmin))
			have[s.HostID] = true
		case ours(user):
			// A line this chart owns is rewritten from the spec, and one whose switch
			// went off is dropped: its Secret key is gone, so nothing could rotate it.
			if acct, ok := owned[user]; ok {
				out = append(out, authLine(user, acct.password, acct.level))
				have[user] = true
			}
		default:
			out = append(out, line)
		}
	}
	if !have[s.HostID] {
		out = append(out, authLine(s.HostID, s.DaemonPassword, authAdmin))
	}
	for _, user := range order {
		if !have[user] {
			out = append(out, authLine(user, owned[user].password, owned[user].level))
		}
	}
	if len(out) == 0 {
		return existing, false, nil
	}
	sealed := strings.Join(out, "\n")
	if trailing || existing == nil {
		sealed += "\n"
	}
	if sealed == string(existing) {
		return existing, false, nil
	}
	return []byte(sealed), true, nil
}

func authLine(user, password string, level int) string {
	return user + ":" + password + ":" + strconv.Itoa(level)
}

// splitAuth reads one auth line: Deluge writes user:password:level (authmanager.py:209-213
// at 2.2.0), and a password is alphanumeric here because the chart generated it.
func splitAuth(line string) (user, password string, ok bool) {
	parts := strings.Split(line, ":")
	if len(parts) != authFormat || parts[0] == "" {
		return "", "", false
	}
	if _, err := strconv.Atoi(parts[2]); err != nil {
		return "", "", false
	}
	return parts[0], parts[1], true
}

// webLogin derives the salt from the password and hashes them as the app checks them:
// sha1(salt + password), both as text (deluge/ui/web/auth.py:122-130 at 2.2.0).
func webLogin(password string) (salt, hash string) {
	sum := sha1.Sum([]byte("s5n deluge web login\x00" + password)) //nolint:gosec // the app's scheme, not a signature
	salt = hex.EncodeToString(sum[:])[:2*saltLen]
	return salt, webHash(salt, password)
}

func webHash(salt, password string) string {
	sum := sha1.Sum([]byte(salt + password)) //nolint:gosec // the app's scheme, not a signature
	return hex.EncodeToString(sum[:])
}

// parse reads a two-object config file: the version header, then the settings. An empty
// file is a first start and yields defaults; anything else is refused rather than
// replaced, because a person's settings would be the loss.
func parse(existing []byte, file int) (map[string]json.RawMessage, error) {
	fields := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(existing)) == 0 {
		return fields, nil
	}
	dec := json.NewDecoder(bytes.NewReader(existing))
	var version struct {
		Format int `json:"format"`
		File   int `json:"file"`
	}
	if err := dec.Decode(&version); err != nil {
		return nil, fmt.Errorf("the version header is not a JSON object: %w", err)
	}
	if version.Format != 1 || version.File != file {
		return nil, fmt.Errorf("the version header is format %d file %d, want format 1 file %d", version.Format, version.File, file)
	}
	if err := dec.Decode(&fields); err != nil {
		return nil, fmt.Errorf("the settings are not a JSON object: %w", err)
	}
	var extra json.RawMessage
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("holds more than the two JSON objects Deluge writes")
	}
	if fields == nil {
		fields = map[string]json.RawMessage{}
	}
	return fields, nil
}

// sealFile replaces the keys the chart owns and returns the input unchanged when they
// already match, so a restart with nothing to do writes nothing.
func sealFile(existing []byte, file int, fields, want map[string]json.RawMessage) ([]byte, bool, error) {
	changed := false
	for key, value := range want {
		if !bytes.Equal(fields[key], value) {
			fields[key] = value
			changed = true
		}
	}
	if !changed {
		return existing, false, nil
	}
	version, err := json.Marshal(struct {
		Format int `json:"format"`
		File   int `json:"file"`
	}{1, file})
	if err != nil {
		return existing, false, err
	}
	settings, err := json.Marshal(fields)
	if err != nil {
		return existing, false, err
	}
	return append(append(version, '\n'), settings...), true, nil
}

func raw(v any) json.RawMessage {
	encoded, err := json.Marshal(v)
	if err != nil {
		// Only strings, ints and bools reach here.
		panic(err)
	}
	return encoded
}

func marshal(v any) json.RawMessage {
	encoded, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return encoded
}

func nonNil(list []string) []string {
	if list == nil {
		return []string{}
	}
	return list
}

// hostEntries reads hostlist's hosts: one [id, host, port, user, password] list each
// (deluge/ui/hostlist.py:25-28 at 2.2.0).
func hostEntries(raw json.RawMessage) ([][]any, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var hosts [][]any
	if err := json.Unmarshal(raw, &hosts); err != nil {
		return nil, fmt.Errorf("hosts is not a list of host lists: %w", err)
	}
	return hosts, nil
}

// pluginList reads core.conf's enabled_plugins. A list the file holds is a person's
// choice and every entry stays.
func pluginList(raw json.RawMessage) ([]string, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(raw, &list); err != nil {
		return nil, fmt.Errorf("enabled_plugins is not a list of names: %w", err)
	}
	return list, nil
}

func pluginListed(list []string, name string) bool {
	for _, have := range list {
		if have == name {
			return true
		}
	}
	return false
}
