package delconf

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
)

// The two libtorrent lines the image is built on. A preset's disk queue is spelled
// differently per line: 1.2 keeps the queued writes in its own cache, which
// max_queued_disk_bytes only fills (src/disk_buffer_pool.cpp at v1.2.20), while 2.1
// removed cache_size and takes the queue itself (include/libtorrent/settings_pack.hpp
// at v1.2.20 and v2.1.3: cache_size exists only in the former).
const (
	Libtorrent12 = "1.2"
	Libtorrent21 = "2.1"
)

// presetPlugin is the image's core plugin that applies session-settings.json at every
// daemon start (apps/deluge/README.md, "Session settings preset"), and labelPlugin is
// Deluge's own: an Arr with a category set fails its client test when the plugin is
// inactive (Sonarr's Deluge.cs:328-337 at v5.0.0.3041).
const (
	presetPlugin = "SessionSettings"
	labelPlugin  = "Label"
)

// mib is the unit every byte-sized setting takes.
const mib = 1024 * 1024

// presetEntry is one libtorrent session setting and the value a preset writes. The value
// is an int or a bool: settings_pack keeps its switches and its numbers apart, and a
// switch given a number is a setting the plugin skips.
type presetEntry struct {
	key   string
	value any
}

// preset is a named tuning, applied through the SessionSettings plugin. A key it leaves
// out keeps libtorrent's own default.
type preset struct {
	name string
	keys []presetEntry
}

// The settings_pack names a preset may write, spelled once. The numbers are int_types in
// both lines (v1.2.20 and v2.1.3) -- watermarks in bytes, the factor and the turnover in
// percent, the queue in bytes -- and piece_extent_affinity is a bool.
const (
	keySendBufferWatermark       = "send_buffer_watermark"
	keySendBufferLowWatermark    = "send_buffer_low_watermark"
	keySendBufferWatermarkFactor = "send_buffer_watermark_factor"
	keyMaxQueuedDiskBytes        = "max_queued_disk_bytes"
	keyCacheSize                 = "cache_size"
	keyConnectionsLimit          = "connections_limit"
	keyFilePoolSize              = "file_pool_size"
	keyAioThreads                = "aio_threads"
	keyPeerTurnoverInterval      = "peer_turnover_interval"
	keyPieceExtentAffinity       = "piece_extent_affinity"
)

// presets is the tuning table: the same three names qBittorrent's presets take, with
// the same disk queue (internal/qbtconf/preset.go), applied to the session settings
// Deluge exposes.
var presets = []preset{
	{
		name: "light",
		keys: []presetEntry{
			{keySendBufferWatermark, 500 * 1024},
			{keySendBufferLowWatermark, 10 * 1024},
			{keySendBufferWatermarkFactor, 50},
			{keyMaxQueuedDiskBytes, 64 * mib},
			{keyConnectionsLimit, 200},
			{keyFilePoolSize, 1000},
			{keyAioThreads, 4},
		},
	},
	{
		name: "1g",
		keys: []presetEntry{
			{keySendBufferWatermark, 4 * 1024 * 1024},
			{keySendBufferLowWatermark, 256 * 1024},
			{keySendBufferWatermarkFactor, 150},
			{keyMaxQueuedDiskBytes, 128 * mib},
			{keyConnectionsLimit, 1000},
			{keyFilePoolSize, 5000},
			{keyAioThreads, 8},
			{keyPeerTurnoverInterval, 30},
			{keyPieceExtentAffinity, true},
		},
	},
	{
		name: "10g+",
		keys: []presetEntry{
			{keySendBufferWatermark, 10 * 1024 * 1024},
			{keySendBufferLowWatermark, 1 * 1024 * 1024},
			{keySendBufferWatermarkFactor, 250},
			{keyMaxQueuedDiskBytes, 512 * mib},
			{keyConnectionsLimit, 5000},
			{keyFilePoolSize, 25000},
			{keyAioThreads, 8},
			{keyPeerTurnoverInterval, 30},
			{keyPieceExtentAffinity, true},
		},
	},
}

// Presets lists the names a caller may seed, in the order box offers them.
func Presets() []string {
	names := make([]string, 0, len(presets))
	for _, p := range presets {
		names = append(names, p.name)
	}
	return names
}

// ValidatePreset refuses a name that is not a preset, naming the ones that are.
func ValidatePreset(name string) error {
	if findPreset(name) == nil {
		return fmt.Errorf("unknown preset %q: choose one of %s", name, strings.Join(Presets(), ", "))
	}
	return nil
}

// SeedPreset writes the tuning into session-settings.json and reports whether it did.
// The file is written only when it has no settings at all: once it exists it is the
// person's, and a later preset would mix two tunings.
func SeedPreset(existing []byte, name, libtorrent string) ([]byte, bool, error) {
	if name == "" || len(strings.TrimSpace(string(existing))) > 0 {
		return existing, false, nil
	}
	p := findPreset(name)
	if p == nil {
		return nil, false, fmt.Errorf("unknown preset %q: choose one of %s", name, strings.Join(Presets(), ", "))
	}
	settings := presetValues(p, libtorrent)
	out, err := json.Marshal(settings)
	if err != nil {
		return nil, false, err
	}
	return append(out, '\n'), true, nil
}

// PresetValue spells a setting as the file holds it, for a caller that prints what the
// seed wrote.
func PresetValue(name, libtorrent, key string) (any, bool) {
	p := findPreset(name)
	if p == nil {
		return nil, false
	}
	v, ok := presetValues(p, libtorrent)[key]
	return v, ok
}

// presetValues is one preset's settings on one libtorrent line: 1.2's queue waits inside
// its cache, so the 2.x size would drain it and a quarter of it is what both take.
func presetValues(p *preset, libtorrent string) map[string]any {
	settings := make(map[string]any, len(p.keys)+1)
	for _, entry := range p.keys {
		settings[entry.key] = entry.value
	}
	if libtorrent == Libtorrent12 {
		if value, ok := settings[keyMaxQueuedDiskBytes].(int); ok {
			settings[keyMaxQueuedDiskBytes] = value / 4
			settings[keyCacheSize] = value / 4
		}
	} else {
		delete(settings, keyCacheSize)
	}
	return settings
}

// Keys lists a preset's settings for one libtorrent line, sorted: what a test or a
// receipt reads without inventing a second table.
func Keys(name, libtorrent string) []string {
	keys := []string{}
	for _, key := range []string{
		keySendBufferWatermark, keySendBufferLowWatermark, keySendBufferWatermarkFactor,
		keyMaxQueuedDiskBytes, keyCacheSize, keyConnectionsLimit, keyFilePoolSize,
		keyAioThreads, keyPeerTurnoverInterval, keyPieceExtentAffinity,
	} {
		if _, ok := PresetValue(name, libtorrent, key); ok {
			keys = append(keys, key)
		}
	}
	sort.Strings(keys)
	return keys
}

func findPreset(name string) *preset {
	for i := range presets {
		if presets[i].name == name {
			return &presets[i]
		}
	}
	return nil
}
