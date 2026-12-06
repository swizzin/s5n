// Package rtconf writes the files rTorrent and ruTorrent read at start: the person's rc,
// the tuning preset's rc, and ruTorrent's config.local.php. The rc files are seeded once,
// so a person's later edit is theirs; config.local.php is the chart's and is rewritten on
// every start, because the paths it names are the pod's.
package rtconf

import (
	"fmt"
	"strings"
)

// RCTemplate is the person's /config/rtorrent.rc, written only when the file is absent.
// The chart's rc imports it after the preset and before the keys box owns, so a line a
// person adds here survives every start.
const RCTemplate = `# Your own rTorrent settings. box imports this file before the settings it owns,
# so a key here is overridden only where box must (the SCGI socket, the session
# directory, the peer port and the download directory).
#
# Examples:
# throttle.global_down.max_rate.set_kb = 0
# throttle.global_up.max_rate.set_kb = 0
# schedule = watch_directory,5,5,load.start=/data/downloads/watch/*.torrent
`

// LocalPHP is ruTorrent's conf/config.local.php, the file config.php includes last
// (conf/config.php:153 at v5.3.28). The image ships one with these values; the chart
// rewrites it so the paths are the pod's whatever the image's next build assumes.
// Everything ruTorrent writes is under /config, and the RPC is the pod's Unix socket
// rather than a port.
const LocalPHP = `<?php

// Written by box on every start: the chart owns these keys, and an image update must
// not move the profile back under a read-only path.
$profilePath = '/config/rutorrent/share';
$profileMask = 0770;
$tempDirectory = '/config/rutorrent/tmp';
$log_file = 'php://stderr';
$scgi_host = 'unix:///run/rtorrent/rpc.sock';
$scgi_port = 0;
$topDirectory = '/data/downloads';

// The programs the bundled plugins run. The paths are the image's; ffmpeg and sox
// exist only in the full variant, and a plugin that asks for one in slim reports it.
$pathToExternals['php'] = '/usr/local/bin/php';
$pathToExternals['curl'] = '/usr/bin/curl';
$pathToExternals['gzip'] = '/usr/bin/gzip';
$pathToExternals['mediainfo'] = '/usr/bin/mediainfo';
$pathToExternals['ffmpeg'] = '/usr/bin/ffmpeg';
$pathToExternals['sox'] = '/usr/bin/sox';
$pathToExternals['unzip'] = '/usr/bin/unzip';
$pathToExternals['pgrep'] = '/usr/bin/pgrep';

// The feeds plugin needs the public address when the route keeps a prefix.
$publicURL = getenv('RU_PUBLIC_URL') ?: '';
`

// SeedRC returns the person's rc, writing the template only when the file is empty.
func SeedRC(existing []byte) (out []byte, changed bool) {
	if len(strings.TrimSpace(string(existing))) > 0 {
		return existing, false
	}
	return []byte(RCTemplate), true
}

// presetEntry is one rc line a preset writes.
type presetEntry struct{ key, value string }

// preset is a named tuning of rTorrent's own limits. A key a preset leaves out keeps
// rTorrent's default.
type preset struct {
	name string
	keys []presetEntry
}

const mib = 1024 * 1024

// The commands a preset writes, named once so the table reads as values. Each is a
// canonical 0.16 setter; the sources are cited at the table.
const (
	keyMaxPeers       = "throttle.max_peers.normal.set"
	keyMaxUploads     = "throttle.max_uploads.global.set"
	keyFilesMinAlloc  = "system.sockets.files.min_alloc.set"
	keySocketsMax     = "system.sockets.max_size.set"
	keySendBuffer     = "network.send_buffer.size.set"
	keyReceiveBuffer  = "network.receive_buffer.size.set"
	keyPiecesMemory   = "pieces.memory.max.set"
	keyPreloadType    = "pieces.preload.type.set"
	keyPreloadMinSize = "pieces.preload.min_size.set"
	keyPreloadMinRate = "pieces.preload.min_rate.set"
)

// presets is the tuning table. Every command is canonical 0.16: throttle's limits
// (src/command_throttle.cc:118-126 at v0.16.29), the socket pool and its per-category
// allocation (src/command_system.cc:133-160), the socket buffers
// (src/command_network.cc:362-365) and the piece cache and preload
// (src/command_local.cc:95-110).
var presets = []preset{
	{
		name: "light",
		keys: []presetEntry{
			{keyMaxPeers, "100"},
			{keyMaxUploads, "50"},
			{keyFilesMinAlloc, "64"},
			{keySocketsMax, "1024"},
			{keySendBuffer, "32768"},
			{keyReceiveBuffer, "32768"},
			{keyPiecesMemory, fmt.Sprint(64 * mib)},
			{keyPreloadType, "0"},
		},
	},
	{
		name: "1g",
		keys: []presetEntry{
			{keyMaxPeers, "500"},
			{keyMaxUploads, "200"},
			{keyFilesMinAlloc, "256"},
			{keySocketsMax, "4096"},
			{keySendBuffer, fmt.Sprint(1 * mib)},
			{keyReceiveBuffer, fmt.Sprint(1 * mib)},
			{keyPiecesMemory, fmt.Sprint(256 * mib)},
			{keyPreloadType, "1"},
			{keyPreloadMinSize, fmt.Sprint(1 * mib)},
			{keyPreloadMinRate, "50000"},
		},
	},
	{
		name: "10g+",
		keys: []presetEntry{
			{keyMaxPeers, "2000"},
			// 0 is rTorrent's "no global upload cap" (command_throttle.cc:127-130).
			{keyMaxUploads, "0"},
			{keyFilesMinAlloc, "1024"},
			{keySocketsMax, "16384"},
			{keySendBuffer, fmt.Sprint(4 * mib)},
			{keyReceiveBuffer, fmt.Sprint(4 * mib)},
			{keyPiecesMemory, fmt.Sprint(1024 * mib)},
			// 2 preloads and keeps the pieces, the setting a seedbox seeds from.
			{keyPreloadType, "2"},
			{keyPreloadMinSize, fmt.Sprint(4 * mib)},
			{keyPreloadMinRate, "500000"},
		},
	},
}

// Presets lists the names a caller may seed, in the order box offers them.
func Presets() []string {
	out := make([]string, 0, len(presets))
	for _, p := range presets {
		out = append(out, p.name)
	}
	return out
}

// ValidatePreset refuses a name that is not a preset, naming the ones that are.
func ValidatePreset(name string) error {
	if findPreset(name) == nil {
		return fmt.Errorf("unknown preset %q: choose one of %s", name, strings.Join(Presets(), ", "))
	}
	return nil
}

// PresetRC is rtorrent.preset.rc for one preset. The caller writes it only when the file
// is absent: the file's presence is the record that a preset was seeded, so a later
// choice cannot mix two tunings.
func PresetRC(name string) ([]byte, error) {
	p := findPreset(name)
	if p == nil {
		return nil, fmt.Errorf("unknown preset %q: choose one of %s", name, strings.Join(Presets(), ", "))
	}
	var b strings.Builder
	fmt.Fprintf(&b, "# box preset %s: seeded once, then yours to edit.\n", p.name)
	for _, e := range p.keys {
		fmt.Fprintf(&b, "%s = %s\n", e.key, e.value)
	}
	return []byte(b.String()), nil
}

func findPreset(name string) *preset {
	for i := range presets {
		if presets[i].name == name {
			return &presets[i]
		}
	}
	return nil
}
