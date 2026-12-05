// Package trconf seals the settings Transmission's daemon reads at start: the RPC
// address and prefix, its own login off behind the box's, the granted peer port and
// the data contract's download directory. Every other key is the person's or a
// migration's and is left byte for byte.
package trconf

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
)

// Settings is everything the chart owns in settings.json.
type Settings struct {
	// RPCURL is the prefix the RPC server mounts under, which the web client follows
	// (libtransmission/rpc-server.cc:590 at 4.1.4).
	RPCURL string
	// RPCPort is the port the app answers HTTP on.
	RPCPort int
	// PeerPort is the one port peers reach, from the grant.
	PeerPort int
	// DownloadDir is where a finished torrent is left for an Arr to import; it is on
	// the data claim, which keeps the import a hardlink.
	DownloadDir string
}

// The keys this package owns, spelled as the daemon saves them by default. 4.1.4
// writes the kebab-case form (libtransmission/api-compat.cc:1027, TR_SAVE_VERSION_FORMAT
// 4) and reads either form, so writing the file's own spelling keeps one key of each.
const (
	keyRPCEnabled       = "rpc-enabled"
	keyRPCBindAddress   = "rpc-bind-address"
	keyRPCPort          = "rpc-port"
	keyRPCURL           = "rpc-url"
	keyRPCAuthRequired  = "rpc-authentication-required"
	keyRPCWhitelist     = "rpc-whitelist-enabled"
	keyRPCHostWhitelist = "rpc-host-whitelist-enabled"
	keyPeerPort         = "peer-port"
	keyPeerPortRand     = "peer-port-random-on-start"
	keyDownloadDir      = "download-dir"
)

// Seal ensures settings.json holds the settings the chart owns, and reports whether
// anything changed. An empty file is a first start: these keys are written and the
// daemon fills the rest. A key the chart owns is replaced; every other key, a
// password or a migration's path included, is kept exactly as it was.
func Seal(existing []byte, s Settings) (out []byte, changed bool, err error) {
	fields := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(existing)) > 0 {
		dec := json.NewDecoder(bytes.NewReader(existing))
		if err := dec.Decode(&fields); err != nil {
			return existing, false, fmt.Errorf("is not a JSON object: %w", err)
		}
		var extra json.RawMessage
		if err := dec.Decode(&extra); err != io.EOF {
			return existing, false, fmt.Errorf("holds more than one JSON value")
		}
	}
	want := map[string]any{
		keyRPCEnabled:       true,
		keyRPCBindAddress:   "0.0.0.0",
		keyRPCPort:          s.RPCPort,
		keyRPCURL:           s.RPCURL,
		keyRPCAuthRequired:  false,
		keyRPCWhitelist:     false,
		keyRPCHostWhitelist: false,
		keyPeerPort:         s.PeerPort,
		keyPeerPortRand:     false,
		keyDownloadDir:      s.DownloadDir,
	}
	differs := false
	for key, value := range want {
		raw, merr := json.Marshal(value)
		if merr != nil {
			return existing, false, merr
		}
		if !bytes.Equal(fields[key], raw) {
			differs = true
			fields[key] = raw
		}
	}
	if !differs {
		return existing, false, nil
	}
	out, err = json.Marshal(fields)
	if err != nil {
		return existing, false, err
	}
	return out, true, nil
}
