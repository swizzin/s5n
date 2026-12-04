package qbtconf

// preset_test.go is the preset table itself: every key and value is written out here, so a
// tuning change has to change this file too.

import (
	"os"
	"strconv"
	"strings"
	"testing"
)

// presetSpec is one row of the table, independent of the code that ships it.
type presetSpec struct {
	name string
	keys map[string]string
}

var presetSpecs = []presetSpec{
	{"light", map[string]string{
		`Session\SendBufferWatermark`:       "500",
		`Session\SendBufferLowWatermark`:    "10",
		`Session\SendBufferWatermarkFactor`: "50",
		`Session\AsyncIOThreadsCount`:       "4",
		`Session\DiskQueueSize`:             "67108864",
		`Session\MaxConnections`:            "200",
		`Session\MaxConnectionsPerTorrent`:  "50",
		`Session\FilePoolSize`:              "1000",
		`Session\BTProtocol`:                "TCP",
	}},
	{"1g", map[string]string{
		`Session\SendBufferWatermark`:       "4096",
		`Session\SendBufferLowWatermark`:    "256",
		`Session\SendBufferWatermarkFactor`: "150",
		`Session\AsyncIOThreadsCount`:       "8",
		`Session\DiskQueueSize`:             "134217728",
		`Session\MaxConnections`:            "1000",
		`Session\MaxConnectionsPerTorrent`:  "200",
		`Session\MaxUploads`:                "-1",
		`Session\MaxUploadsPerTorrent`:      "-1",
		`Session\FilePoolSize`:              "5000",
		`Session\SocketBacklogSize`:         "1000",
		`Session\PeerTurnoverInterval`:      "30",
		`Session\PieceExtentAffinity`:       "true",
		`Session\BTProtocol`:                "TCP",
	}},
	{"10g+", map[string]string{
		`Session\SendBufferWatermark`:       "10240",
		`Session\SendBufferLowWatermark`:    "1024",
		`Session\SendBufferWatermarkFactor`: "250",
		`Session\AsyncIOThreadsCount`:       "8",
		`Session\DiskQueueSize`:             "536870912",
		`Session\MaxConnections`:            "-1",
		`Session\MaxConnectionsPerTorrent`:  "-1",
		`Session\MaxUploads`:                "-1",
		`Session\MaxUploadsPerTorrent`:      "-1",
		`Session\FilePoolSize`:              "25000",
		`Session\SocketBacklogSize`:         "10000",
		`Session\PeerTurnoverInterval`:      "30",
		`Session\PieceExtentAffinity`:       "true",
		`Session\RequestQueueSize`:          "50000",
		`Session\BTProtocol`:                "TCP",
	}},
}

// nowhere is every key no preset may write: the TLS check, the LAN limits, preallocation,
// the libtorrent 1.2 cache keys, the socket buffers and choking, and anything naming a path, a
// category or a tag.
var nowhere = []string{
	"ValidateHTTPSTrackerCertificate",
	"IgnoreLimitsOnLAN",
	"Preallocation",
	"DiskCache",
	"CoalesceReadWrite",
	"SuggestMode",
	"SocketSendBufferSize",
	"SocketReceiveBufferSize",
	"ChokingAlgorithm",
	"SeedChokingAlgorithm",
	"Path",
	"Category",
	"Tag",
}

func TestPresetsAreInTableOrder(t *testing.T) {
	got := Presets()
	if len(got) != len(presetSpecs) {
		t.Fatalf("Presets() = %v, the table has %d names", got, len(presetSpecs))
	}
	for i := range presetSpecs {
		if got[i] != presetSpecs[i].name {
			t.Fatalf("Presets()[%d] = %q, the table says %q", i, got[i], presetSpecs[i].name)
		}
	}
}

func checkPresetKeys(t *testing.T, doc *Document, keys map[string]string, skip string) {
	t.Helper()
	for key, want := range keys {
		if key == skip {
			continue
		}
		if got, ok := doc.Get("BitTorrent", key); !ok || got != want {
			t.Errorf("[BitTorrent] %s = %q (present %v), want %q", key, got, ok, want)
		}
	}
}

func TestSeedPresetWritesTheWholeTable(t *testing.T) {
	for _, p := range presetSpecs {
		t.Run(p.name, func(t *testing.T) {
			out, changed, err := SeedPreset(nil, p.name, "2.1")
			if err != nil {
				t.Fatal(err)
			}
			if !changed {
				t.Fatal("a preset on an empty file changed nothing")
			}
			doc := Parse(out)
			if v, ok := doc.Get("s5n", "Preset"); !ok || v != p.name {
				t.Errorf("[s5n] Preset = %q (present %v), want %q:\n%s", v, ok, p.name, out)
			}
			checkPresetKeys(t, doc, p.keys, "")
			if n := strings.Count(string(out), `Session\`); n != len(p.keys) {
				t.Errorf("wrote %d Session keys, the table has %d:\n%s", n, len(p.keys), out)
			}
			for _, key := range nowhere {
				if strings.Contains(string(out), key) {
					t.Errorf("a preset wrote %q, which it must never set:\n%s", key, out)
				}
			}
		})
	}
}

// A value the file already holds is the person's, or an earlier seed's: the preset writes
// the rest and leaves that one byte for byte, an empty value included.
func TestSeedPresetKeepsAValueTheFileHas(t *testing.T) {
	for _, p := range presetSpecs {
		for _, heldValue := range []string{"12345", "", "not a number"} {
			t.Run(p.name+"/"+heldValue, func(t *testing.T) {
				held := "[BitTorrent]\nSession\\DiskQueueSize=" + heldValue + "\n"
				out, changed, err := SeedPreset([]byte(held), p.name, "2.1")
				if err != nil {
					t.Fatal(err)
				}
				if !changed {
					t.Fatal("a preset wrote nothing over a file holding one of its keys")
				}
				doc := Parse(out)
				if v, ok := doc.Get("BitTorrent", `Session\DiskQueueSize`); !ok || v != heldValue {
					t.Errorf("an existing DiskQueueSize was replaced: %q (present %v), want %q\n%s", v, ok, heldValue, out)
				}
				checkPresetKeys(t, doc, p.keys, `Session\DiskQueueSize`)
			})
		}
	}
}

// QSettings keys on Linux are case-sensitive, so a differently cased key is another key:
// the preset writes its own and leaves the other alone.
func TestSeedPresetTreatsADifferentlyCasedKeyAsAnotherKey(t *testing.T) {
	held := "[BitTorrent]\nSession\\disqueuesize=12345\n"
	out, changed, err := SeedPreset([]byte(held), "light", "2.1")
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("a differently cased key suppressed the preset's own")
	}
	doc := Parse(out)
	if v, ok := doc.Get("BitTorrent", `Session\DiskQueueSize`); !ok || v != "67108864" {
		t.Errorf("Session\\DiskQueueSize = %q (present %v), want 67108864:\n%s", v, ok, out)
	}
	if v, ok := doc.Get("BitTorrent", `Session\disqueuesize`); !ok || v != "12345" {
		t.Errorf("an existing Session\\disqueuesize was touched: %q (present %v)\n%s", v, ok, out)
	}
}

func TestSeedPresetRunsOnce(t *testing.T) {
	out, _, err := SeedPreset(nil, "1g", "2.1")
	if err != nil {
		t.Fatal(err)
	}
	again, changed, err := SeedPreset(out, "1g", "2.1")
	if err != nil {
		t.Fatal(err)
	}
	if changed || string(again) != string(out) {
		t.Fatalf("a second run of the same preset rewrote the file:\n%s", again)
	}
}

// The marker is what makes it once: a later preset must not write the keys the first one
// left at their stock default, or the file ends as a mix of two.
func TestSeedPresetALaterPresetChangesNothing(t *testing.T) {
	light, _, err := SeedPreset(nil, "light", "2.1")
	if err != nil {
		t.Fatal(err)
	}
	out, changed, err := SeedPreset(light, "10g+", "2.1")
	if err != nil {
		t.Fatal(err)
	}
	if changed || string(out) != string(light) {
		t.Fatalf("10g+ rewrote a file light had seeded:\n%s", out)
	}
	if v, ok := Parse(out).Get("s5n", "Preset"); !ok || v != "light" {
		t.Fatalf("[s5n] Preset = %q (present %v), want light", v, ok)
	}
}

func TestSeedPresetWithNoNameChangesNothing(t *testing.T) {
	for _, held := range []string{"", "[BitTorrent]\nSession\\DiskQueueSize=536870912\n"} {
		out, changed, err := SeedPreset([]byte(held), "", "2.1")
		if err != nil {
			t.Fatal(err)
		}
		if changed || string(out) != held {
			t.Errorf("a run with no preset rewrote the file: %q", out)
		}
	}
}

func TestSeedPresetRefusesAnUnknownName(t *testing.T) {
	out, changed, err := SeedPreset(nil, "20g", "2.1")
	if err == nil {
		t.Fatal("an unknown preset name was accepted")
	}
	for _, name := range Presets() {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal names %q but not %q: %v", err, name, err)
		}
	}
	if changed || out != nil {
		t.Fatalf("a refused preset returned bytes: %q (changed %v)", out, changed)
	}
}

// 10g+ is the one preset that differs by libtorrent line, and only in its disk queue.
func TestSeedPresetOnLibtorrent12(t *testing.T) {
	for _, p := range presetSpecs {
		t.Run(p.name, func(t *testing.T) {
			out, _, err := SeedPreset(nil, p.name, Libtorrent12)
			if err != nil {
				t.Fatal(err)
			}
			doc := Parse(out)
			want := p.keys[`Session\DiskQueueSize`]
			if p.name == "10g+" {
				want = "134217728"
			}
			if got, ok := doc.Get("BitTorrent", `Session\DiskQueueSize`); !ok || got != want {
				t.Errorf("DiskQueueSize = %q (present %v), want %q", got, ok, want)
			}
			checkPresetKeys(t, doc, p.keys, `Session\DiskQueueSize`)
		})
	}
}

// stock is qBittorrent 5.3.1's own value for each key a preset may write, on libtorrent 2.1
// (src/base/bittorrent/sessionimpl.cpp:495-623 at release-5.3.1).
var stock = map[string]string{
	"SendBufferWatermark": "500 KiB", "SendBufferLowWatermark": "10 KiB", "SendBufferWatermarkFactor": "50",
	"AsyncIOThreadsCount": "10", "DiskQueueSize": "100 MiB", "MaxConnections": "500",
	"MaxConnectionsPerTorrent": "100", "MaxUploads": "20", "MaxUploadsPerTorrent": "4",
	"FilePoolSize": "100", "SocketBacklogSize": "30", "PeerTurnoverInterval": "300 s",
	"PieceExtentAffinity": "false", "RequestQueueSize": "1500", "BTProtocol": "Both",
}

// shown is a value as the site's page spells it.
func shown(key, value string) string {
	switch key {
	case "SendBufferWatermark", "SendBufferLowWatermark":
		return value + " KiB"
	case "PeerTurnoverInterval":
		return value + " s"
	case "DiskQueueSize":
		n, _ := strconv.Atoi(value)
		return strconv.Itoa(n/mib) + " MiB"
	}
	if value == "-1" {
		return "no limit"
	}
	return value
}

// The site's page lists every value of every preset with stock beside it, so a change to the
// table changes the page.
func TestTheSitePageListsEveryPresetValue(t *testing.T) {
	page, err := os.ReadFile("../../site/src/content/docs/apps/qbittorrent.mdx")
	if err != nil {
		t.Fatal(err)
	}
	rows := 0
	for _, line := range strings.Split(string(page), "\n") {
		if strings.HasPrefix(line, "| `") && strings.Count(line, "|") == 6 {
			rows++
		}
	}
	if rows != len(stock) {
		t.Errorf("the page has %d preset rows, want %d", rows, len(stock))
	}
	for key, def := range stock {
		row := "| `" + key + "` | " + def
		for _, p := range presetSpecs {
			cell := "stock"
			if v, ok := p.keys[`Session\`+key]; ok {
				cell = shown(key, v)
			}
			if p.name == "10g+" && key == "DiskQueueSize" {
				cell += "; 128 MiB on libtorrent 1.2"
			}
			row += " | " + cell
		}
		row += " |"
		if !strings.Contains(string(page), row+"\n") {
			t.Errorf("the page has no row %q", row)
		}
	}
}
