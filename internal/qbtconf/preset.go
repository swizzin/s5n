package qbtconf

import (
	"fmt"
	"strconv"
	"strings"
)

// The marker recording which preset a file was seeded with. It is what makes the seed once,
// so a later preset cannot write the keys the first one left stock and end as a mix of two
// tunings.
const (
	presetSection = "s5n"
	presetKey     = "Preset"
	// noPreset marks a file an undo took back to having none.
	noPreset = "none"
)

// presetEntry is one [BitTorrent] Session\ key and the value a preset writes.
type presetEntry struct{ key, value string }

// preset is a named tuning. A key it leaves stock is absent, so qBittorrent's own default
// applies.
type preset struct {
	name string
	keys []presetEntry
}

// mib is a mebibyte, the unit Session\DiskQueueSize takes: the app hands it to libtorrent as
// max_queued_disk_bytes (src/base/bittorrent/sessionimpl.cpp:2120 at release-5.3.1).
const mib = 1024 * 1024

// btProtocolTCP is what every preset writes: BTProtocol is an enum, which QSettings stores as
// its name (src/base/settingsstorage.h:102 at release-5.3.1), never as its integer.
const btProtocolTCP = "TCP"

// unlimited is qBittorrent's "no limit" for a connection or upload count.
const unlimited = "-1"

// The Session\ keys a preset may write, spelled once so the table below reads as values.
const (
	keySendBufferWatermark       = `Session\SendBufferWatermark`
	keySendBufferLowWatermark    = `Session\SendBufferLowWatermark`
	keySendBufferWatermarkFactor = `Session\SendBufferWatermarkFactor`
	keyAsyncIOThreadsCount       = `Session\AsyncIOThreadsCount`
	keyDiskQueueSize             = `Session\DiskQueueSize`
	keyMaxConnections            = `Session\MaxConnections`
	keyMaxConnectionsPerTorrent  = `Session\MaxConnectionsPerTorrent`
	keyMaxUploads                = `Session\MaxUploads`
	keyMaxUploadsPerTorrent      = `Session\MaxUploadsPerTorrent`
	keyFilePoolSize              = `Session\FilePoolSize`
	keySocketBacklogSize         = `Session\SocketBacklogSize`
	keyPeerTurnoverInterval      = `Session\PeerTurnoverInterval`
	keyPieceExtentAffinity       = `Session\PieceExtentAffinity`
	keyRequestQueueSize          = `Session\RequestQueueSize`
	keyBTProtocol                = `Session\BTProtocol`
)

// presets is the tuning table. SendBufferWatermark and SendBufferLowWatermark are KiB in the
// file, which the app multiplies by 1024 (src/base/bittorrent/sessionimpl.cpp:2159-2160 at
// release-5.3.1).
var presets = []preset{
	{
		name: "light",
		keys: []presetEntry{
			{keySendBufferWatermark, "500"},
			{keySendBufferLowWatermark, "10"},
			{keySendBufferWatermarkFactor, "50"},
			{keyAsyncIOThreadsCount, "4"},
			{keyDiskQueueSize, strconv.Itoa(64 * mib)},
			{keyMaxConnections, "200"},
			{keyMaxConnectionsPerTorrent, "50"},
			{keyFilePoolSize, "1000"},
			{keyBTProtocol, btProtocolTCP},
		},
	},
	{
		name: "1g",
		keys: []presetEntry{
			{keySendBufferWatermark, "4096"},
			{keySendBufferLowWatermark, "256"},
			{keySendBufferWatermarkFactor, "150"},
			{keyAsyncIOThreadsCount, "8"},
			{keyDiskQueueSize, strconv.Itoa(128 * mib)},
			{keyMaxConnections, "1000"},
			{keyMaxConnectionsPerTorrent, "200"},
			{keyMaxUploads, unlimited},
			{keyMaxUploadsPerTorrent, unlimited},
			{keyFilePoolSize, "5000"},
			{keySocketBacklogSize, "1000"},
			{keyPeerTurnoverInterval, "30"},
			{keyPieceExtentAffinity, iniTrue},
			{keyBTProtocol, btProtocolTCP},
		},
	},
	{
		name: "10g+",
		keys: []presetEntry{
			{keySendBufferWatermark, "10240"},
			{keySendBufferLowWatermark, "1024"},
			{keySendBufferWatermarkFactor, "250"},
			{keyAsyncIOThreadsCount, "8"},
			{keyDiskQueueSize, strconv.Itoa(512 * mib)},
			{keyMaxConnections, unlimited},
			{keyMaxConnectionsPerTorrent, unlimited},
			{keyMaxUploads, unlimited},
			{keyMaxUploadsPerTorrent, unlimited},
			{keyFilePoolSize, "25000"},
			{keySocketBacklogSize, "10000"},
			{keyPeerTurnoverInterval, "30"},
			{keyPieceExtentAffinity, iniTrue},
			{keyRequestQueueSize, "50000"},
			{keyBTProtocol, btProtocolTCP},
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

// Libtorrent12 is the line whose 10g+ disk queue differs: 1.2 takes the queue out of its own
// cache (src/disk_buffer_pool.cpp:344 at v1.2.20), so the 2.x size would drain it.
const Libtorrent12 = "1.2"

// value is what the entry writes on one libtorrent line.
func (p *preset) value(entry presetEntry, libtorrent string) string {
	if libtorrent == Libtorrent12 && p.name == "10g+" && entry.key == keyDiskQueueSize {
		return strconv.Itoa(128 * mib)
	}
	return entry.value
}

// SeedPreset writes a tuning into qBittorrent.conf, only where the file has no value of its
// own, then marks it so a later preset writes nothing. A key with any value, empty included,
// is never touched. libtorrent is the build's line: Libtorrent12, or anything else for 2.x.
func SeedPreset(existing []byte, name, libtorrent string) (out []byte, changed bool, err error) {
	if name == "" {
		return existing, false, nil
	}
	p := findPreset(name)
	if p == nil {
		return nil, false, fmt.Errorf("unknown preset %q: choose one of %s", name, strings.Join(Presets(), ", "))
	}
	doc := Parse(existing)
	if _, ok := doc.Get(presetSection, presetKey); ok {
		return existing, false, nil
	}
	for _, entry := range p.keys {
		if _, ok := doc.Get("BitTorrent", entry.key); ok {
			continue
		}
		doc.Set("BitTorrent", entry.key, p.value(entry, libtorrent))
	}
	doc.Set(presetSection, presetKey, name)
	return doc.Render(), true, nil
}

func findPreset(name string) *preset {
	for i := range presets {
		if presets[i].name == name {
			return &presets[i]
		}
	}
	return nil
}

// ValidatePreset refuses a name that is not a preset, naming the ones that are.
func ValidatePreset(name string) error {
	if findPreset(name) == nil {
		return fmt.Errorf("unknown preset %q: choose one of %s", name, strings.Join(Presets(), ", "))
	}
	return nil
}
