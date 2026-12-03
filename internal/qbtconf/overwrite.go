package qbtconf

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// Change is one key a preset run replaces, as the file held it and as it becomes.
type Change struct {
	// Key is the Session setting's own name, spelled as the site's table spells it.
	Key string
	// Old is the raw value the file held; OldStock says the key was absent, so the app
	// ran on its own default.
	Old      string
	OldStock bool
	// New is the raw value written; NewStock says the preset leaves the key at stock, so
	// its line is removed.
	New      string
	NewStock bool
}

// Before is the change's old value as the site's page spells it, saying so when the file
// had no value and the app used its own.
func (c Change) Before(libtorrent string) string { return c.text(c.Old, c.OldStock, libtorrent) }

// After is the change's new value as the site's page spells it.
func (c Change) After(libtorrent string) string { return c.text(c.New, c.NewStock, libtorrent) }

func (c Change) text(value string, stock bool, libtorrent string) string {
	if !stock {
		return Label(c.Key, value)
	}
	if v, ok := Stock(c.Key, libtorrent); ok {
		return v + " (stock)"
	}
	return "stock"
}

// Libtorrent21 is the other line the chart ships; a build naming neither has two stock
// sizes box cannot name.
const Libtorrent21 = "2.1"

// keysInOrder is every Session key any preset may write, in the order the site's table
// shows them.
var keysInOrder = []string{
	keySendBufferWatermark,
	keySendBufferLowWatermark,
	keySendBufferWatermarkFactor,
	keyAsyncIOThreadsCount,
	keyDiskQueueSize,
	keyMaxConnections,
	keyMaxConnectionsPerTorrent,
	keyMaxUploads,
	keyMaxUploadsPerTorrent,
	keyFilePoolSize,
	keySocketBacklogSize,
	keyPeerTurnoverInterval,
	keyPieceExtentAffinity,
	keyRequestQueueSize,
	keyBTProtocol,
}

// Keys lists the Session keys a preset may write, in table order and without the
// prefix: the names the site's page and the change list use.
func Keys() []string {
	out := make([]string, 0, len(keysInOrder))
	for _, key := range keysInOrder {
		out = append(out, shortKey(key))
	}
	return out
}

// shortKey is a key's own name, which is how the site's table and the change list spell
// it; the file spells it Session\<name>.
func shortKey(key string) string { return strings.TrimPrefix(key, `Session\`) }

// stockDefaults is qBittorrent's own value for each key a preset may write, spelled as
// the site's page spells it, on libtorrent 2.1
// (src/base/bittorrent/sessionimpl.cpp:495-623 at release-5.3.1).
var stockDefaults = map[string]string{
	"SendBufferWatermark":       "500 KiB",
	"SendBufferLowWatermark":    "10 KiB",
	"SendBufferWatermarkFactor": "50",
	"AsyncIOThreadsCount":       "10",
	"DiskQueueSize":             "100 MiB",
	"MaxConnections":            "500",
	"MaxConnectionsPerTorrent":  "100",
	"MaxUploads":                "20",
	"MaxUploadsPerTorrent":      "4",
	"FilePoolSize":              "100",
	"SocketBacklogSize":         "30",
	"PeerTurnoverInterval":      "300 s",
	"PieceExtentAffinity":       iniFalse,
	"RequestQueueSize":          "1500",
	"BTProtocol":                "Both",
}

// Stock is qBittorrent's own value of a key as the site's page spells it, and whether it is
// known: two keys differ by libtorrent line
// (src/base/bittorrent/sessionimpl.cpp:501-505,622-626 at release-5.3.1).
func Stock(key, libtorrent string) (string, bool) {
	switch shortKey(key) {
	case shortKey(keyDiskQueueSize):
		switch libtorrent {
		case Libtorrent12:
			return "1 MiB", true
		case Libtorrent21:
			return "100 MiB", true
		}
		return "", false
	case shortKey(keyRequestQueueSize):
		switch libtorrent {
		case Libtorrent12:
			return "500", true
		case Libtorrent21:
			return "1500", true
		}
		return "", false
	}
	v, ok := stockDefaults[shortKey(key)]
	return v, ok
}

// Label spells a stored value the way the site's page does: KiB for the send-buffer
// watermarks, MiB for the disk queue, seconds for the peer turnover, "no limit" for -1.
func Label(key, value string) string {
	value = printable(value)
	switch shortKey(key) {
	case shortKey(keySendBufferWatermark), shortKey(keySendBufferLowWatermark):
		return value + " KiB"
	case shortKey(keyPeerTurnoverInterval):
		return value + " s"
	case shortKey(keyDiskQueueSize):
		if n, err := strconv.Atoi(value); err == nil {
			return strconv.Itoa(n/mib) + " MiB"
		}
	}
	if value == unlimited {
		return "no limit"
	}
	if value == "" {
		return "(empty)"
	}
	return value
}

// printable is a raw value made safe to show: the seedbox's user writes the file, and an
// escape sequence in it would reach root's terminal.
func printable(value string) string {
	if strings.ContainsFunc(value, func(r rune) bool { return !unicode.IsPrint(r) }) {
		return strconv.Quote(value)
	}
	return value
}

// Overwrite writes a preset over a file: every key the preset names takes its value, and
// every other key in the table loses its line, so the app's own default applies again.
// Changes are in table order; a file that already is the preset comes back byte for byte.
func Overwrite(existing []byte, name, libtorrent string) ([]byte, []Change, error) {
	p := findPreset(name)
	if p == nil {
		return nil, nil, fmt.Errorf("unknown preset %q: choose one of %s", name, strings.Join(Presets(), ", "))
	}
	want := make(map[string]string, len(p.keys))
	for _, entry := range p.keys {
		want[shortKey(entry.key)] = p.value(entry, libtorrent)
	}
	doc := Parse(existing)
	var changes []Change
	for _, full := range keysInOrder {
		key := shortKey(full)
		old, had := doc.Get("BitTorrent", full)
		value, writes := want[key]
		switch {
		case writes && had && old == value:
			continue
		case writes:
			doc.Set("BitTorrent", full, value)
			changes = append(changes, Change{Key: key, Old: old, OldStock: !had, New: value})
		case had:
			doc.Delete("BitTorrent", full)
			changes = append(changes, Change{Key: key, Old: old, NewStock: true})
		}
	}
	marker, marked := doc.Get(presetSection, presetKey)
	if len(changes) == 0 && marked && marker == name {
		return existing, nil, nil
	}
	doc.Set(presetSection, presetKey, name)
	return doc.Render(), changes, nil
}

// Restore puts back the 15 keys and the marker as a backup held them: a key the backup does
// not name loses its line, and a backup with no marker leaves one that names no preset.
func Restore(existing, backup []byte) ([]byte, []Change) {
	from, doc := Parse(backup), Parse(existing)
	var changes []Change
	for _, full := range keysInOrder {
		key := shortKey(full)
		want, held := from.Get("BitTorrent", full)
		old, had := doc.Get("BitTorrent", full)
		switch {
		case held && had && old == want:
			continue
		case held:
			doc.Set("BitTorrent", full, want)
			changes = append(changes, Change{Key: key, Old: old, OldStock: !had, New: want})
		case had:
			doc.Delete("BitTorrent", full)
			changes = append(changes, Change{Key: key, Old: old, NewStock: true})
		}
	}
	marker, marked := from.Get(presetSection, presetKey)
	current, has := doc.Get(presetSection, presetKey)
	same := marked && marker == current || !marked && (!has || current == noPreset)
	if len(changes) == 0 && same {
		return existing, nil
	}
	// The chart may still pass the preset being undone, and a file with no marker would be
	// seeded with it at the next start.
	if !marked {
		marker = noPreset
	}
	doc.Set(presetSection, presetKey, marker)
	return doc.Render(), changes
}
