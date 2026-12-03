package qbtconf

// overwrite_test.go is Overwrite and Restore: the 15 keys and the marker, and nothing else
// in a file qBittorrent wrote.

import (
	"strconv"
	"strings"
	"testing"
)

// messy is a conf with what qBittorrent and a person leave in one: comments, a blank line
// inside a section, odd spacing, a section this file's keys do not belong to, and a key
// with a preset's own name somewhere else.
const messy = `# qBittorrent config
; written by the app
[BitTorrent]
Session\DefaultSavePath=/data/downloads
Session\MaxConnections  =  777
Session\MaxConnectionsPerTorrent=100
# a comment between keys
Session\RequestQueueSize=900

[Other]
Session\MaxConnections=42
Session\RequestQueueSize=1

[WebUI]
Port=8080
`

// rendered is the file as it stands before a change, so a diff of lines proves what a
// rewrite touched: everything else is byte for byte.
func rendered(data string) []string {
	return strings.Split(string(Parse([]byte(data)).Render()), "\n")
}

//nolint:gocognit // one test walks every preset and both halves of the table
func TestOverwriteWritesTheWholeTable(t *testing.T) {
	for _, p := range presetSpecs {
		t.Run(p.name, func(t *testing.T) {
			out, changes, err := Overwrite([]byte(messy), p.name, Libtorrent21)
			if err != nil {
				t.Fatal(err)
			}
			doc := Parse(out)
			if v, ok := doc.Get("s5n", "Preset"); !ok || v != p.name {
				t.Fatalf("[s5n] Preset = %q (present %v), want %q:\n%s", v, ok, p.name, out)
			}
			checkPresetKeys(t, doc, p.keys, "")
			// Every other key in the table lost its line.
			for _, key := range Keys() {
				if _, written := p.keys[`Session\`+key]; written {
					continue
				}
				if v, ok := doc.Get("BitTorrent", `Session\`+key); ok {
					t.Errorf("%s is not in %s and kept %q:\n%s", key, p.name, v, out)
				}
			}
			seen := map[string]bool{}
			for _, c := range changes {
				seen[c.Key] = true
			}
			for _, key := range Keys() {
				_, written := p.keys[`Session\`+key]
				hasValue := strings.Contains(messy, `Session\`+key)
				if (written || hasValue) && !seen[key] {
					t.Errorf("%s changes and is not in the change list: %v", key, changes)
				}
			}
		})
	}
}

// A key a preset does not write goes back to stock: its line is removed, and the change
// says so.
func TestOverwriteReturnsStockKeysToStock(t *testing.T) {
	ten, _, err := Overwrite(nil, "10g+", Libtorrent21)
	if err != nil {
		t.Fatal(err)
	}
	out, changes, err := Overwrite(ten, "light", Libtorrent21)
	if err != nil {
		t.Fatal(err)
	}
	var request *Change
	for i := range changes {
		if changes[i].Key == "RequestQueueSize" {
			request = &changes[i]
		}
	}
	if request == nil {
		t.Fatalf("light left 10g+'s RequestQueueSize: changes %v\n%s", changes, out)
	}
	if !request.NewStock || request.Old != "50000" || request.After(Libtorrent21) != "1500 (stock)" {
		t.Fatalf("RequestQueueSize change = %+v (%q), want 50000 -> 1500 (stock)", *request, request.After(Libtorrent21))
	}
	if _, ok := Parse(out).Get("BitTorrent", keyRequestQueueSize); ok {
		t.Fatalf("light kept RequestQueueSize:\n%s", out)
	}
}

// libtorrent 1.2 takes the disk queue out of its own cache, so 10g+ writes 128 MiB there.
func TestOverwriteOnLibtorrent12(t *testing.T) {
	out, changes, err := Overwrite(nil, "10g+", Libtorrent12)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := Parse(out).Get("BitTorrent", keyDiskQueueSize); !ok || v != "134217728" {
		t.Fatalf("DiskQueueSize = %q (present %v), want 134217728", v, ok)
	}
	for _, c := range changes {
		if c.Key == "DiskQueueSize" && c.After(Libtorrent12) != "128 MiB" {
			t.Fatalf("the change shows %q, want 128 MiB", c.After(Libtorrent12))
		}
	}
}

// A key outside [BitTorrent] is another key, whatever its name: QSettings sections do not
// share keys.
func TestOverwriteLeavesOtherSectionsAlone(t *testing.T) {
	out, _, err := Overwrite([]byte(messy), "light", Libtorrent21)
	if err != nil {
		t.Fatal(err)
	}
	doc := Parse(out)
	for _, key := range []string{`Session\MaxConnections`, `Session\RequestQueueSize`} {
		if v, ok := doc.Get("Other", key); !ok || (key == `Session\MaxConnections` && v != "42") || (key == `Session\RequestQueueSize` && v != "1") {
			t.Errorf("[Other] %s = %q (present %v), want the value it had\n%s", key, v, ok, out)
		}
	}
}

// Only the 15 keys and the marker change: a comment, a blank line, an unknown section and
// an odd indent are all still there, byte for byte.
//
//nolint:gocognit // the point is a file with comments, odd spacing and unknown sections
func TestOverwriteChangesOnlyItsKeys(t *testing.T) {
	for _, p := range presetSpecs {
		t.Run(p.name, func(t *testing.T) {
			out, _, err := Overwrite([]byte(messy), p.name, Libtorrent21)
			if err != nil {
				t.Fatal(err)
			}
			before := rendered(messy)
			after := strings.Split(string(out), "\n")
			// The rewrite appends the marker's section, so compare the lines that are not
			// a Session key or the marker.
			kept := func(lines []string) []string {
				var out []string
				for _, line := range lines {
					trimmed := strings.TrimSpace(line)
					key, _, ok := strings.Cut(trimmed, "=")
					key = strings.TrimSpace(key)
					if ok && strings.HasPrefix(key, `Session\`) {
						if _, isOurs := stock[strings.TrimPrefix(key, `Session\`)]; isOurs {
							continue
						}
					}
					if ok && key == presetKey || trimmed == "["+presetSection+"]" {
						continue
					}
					out = append(out, line)
				}
				// The section separator Render puts before the marker is not a changed
				// line: the marker's own header was filtered with it.
				for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
					out = out[:len(out)-1]
				}
				return out
			}
			if got, want := strings.Join(kept(after), "\n"), strings.Join(kept(before), "\n"); got != want {
				t.Fatalf("a line outside the 15 keys changed:\nbefore:\n%s\nafter:\n%s", want, got)
			}
			for _, line := range []string{"# qBittorrent config", "; written by the app", "# a comment between keys", "Session\\DefaultSavePath=/data/downloads", "[Other]", "Session\\MaxConnections=42", "[WebUI]", "Port=8080"} {
				if !strings.Contains(string(out), line) {
					t.Errorf("the file lost %q:\n%s", line, out)
				}
			}
		})
	}
}

// A file that already is the preset comes back as it was, so a second run of the same
// command changes nothing.
func TestOverwriteWithNothingToChange(t *testing.T) {
	once, _, err := Overwrite([]byte(messy), "1g", Libtorrent21)
	if err != nil {
		t.Fatal(err)
	}
	again, changes, err := Overwrite(once, "1g", Libtorrent21)
	if err != nil {
		t.Fatal(err)
	}
	if len(changes) != 0 || string(again) != string(once) {
		t.Fatalf("a second run of the same preset rewrote the file: %v\n%s", changes, again)
	}
}

func TestOverwriteRefusesAnUnknownName(t *testing.T) {
	out, changes, err := Overwrite(nil, "20g", Libtorrent21)
	if err == nil {
		t.Fatal("an unknown preset name was accepted")
	}
	for _, name := range Presets() {
		if !strings.Contains(err.Error(), name) {
			t.Errorf("the refusal names %q but not %q: %v", err, name, err)
		}
	}
	if out != nil || changes != nil {
		t.Fatalf("a refused preset returned bytes: %q (changes %v)", out, changes)
	}
}

// The keys no preset may write are still not written when a preset overwrites a file that
// holds them: they are not in the table, so they are not box's to remove either.
func TestOverwriteNeverWritesTheForbiddenKeys(t *testing.T) {
	held := "[BitTorrent]\nSession\\Preallocation=true\nSession\\IgnoreLimitsOnLAN=true\n"
	for _, p := range presetSpecs {
		out, _, err := Overwrite([]byte(held), p.name, Libtorrent21)
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range nowhere {
			if !strings.Contains(held, key) && strings.Contains(string(out), key+"=") {
				t.Errorf("%s wrote %q:\n%s", p.name, key, out)
			}
		}
		if !strings.Contains(string(out), "Session\\Preallocation=true") || !strings.Contains(string(out), "Session\\IgnoreLimitsOnLAN=true") {
			t.Errorf("%s removed a key that is not its own:\n%s", p.name, out)
		}
	}
}

// The table order is the site's table order, and every key a preset names is in it.
func TestKeysCoversEveryPresetEntryInTableOrder(t *testing.T) {
	keys := Keys()
	if len(keys) != 15 {
		t.Fatalf("Keys() has %d names, the site's table has 15: %v", len(keys), keys)
	}
	position := map[string]int{}
	for i, key := range keys {
		position[key] = i
	}
	for _, p := range presets {
		last := -1
		for _, entry := range p.keys {
			i, ok := position[shortKey(entry.key)]
			if !ok {
				t.Fatalf("%s writes %s, which Keys() does not list", p.name, entry.key)
			}
			if i < last {
				t.Fatalf("Keys() is not in table order: %s comes after %d", entry.key, last)
			}
			last = i
		}
	}
}

func TestRestorePutsBackTheKeysAndTheMarker(t *testing.T) {
	original := "[BitTorrent]\nSession\\MaxConnections=500\nSession\\MaxUploads=20\n"
	preset, _, err := Overwrite([]byte(original), "10g+", Libtorrent21)
	if err != nil {
		t.Fatal(err)
	}
	out, changes := Restore(preset, []byte(original))
	doc := Parse(out)
	if v, ok := doc.Get("BitTorrent", keyMaxConnections); !ok || v != "500" {
		t.Errorf("MaxConnections = %q (present %v), want 500", v, ok)
	}
	if _, ok := doc.Get("BitTorrent", `Session\SocketBacklogSize`); ok {
		t.Errorf("a key the backup does not hold was not removed:\n%s", out)
	}
	if v, _ := doc.Get(presetSection, presetKey); v != noPreset {
		t.Errorf("the marker is %q, want %q:\n%s", v, noPreset, out)
	}
	seen := map[string]Change{}
	for _, c := range changes {
		seen[c.Key] = c
	}
	if c, ok := seen["MaxConnections"]; !ok || c.Old != "-1" || c.New != "500" {
		t.Errorf("MaxConnections change = %+v, want -1 -> 500", seen["MaxConnections"])
	}
	if c, ok := seen["SocketBacklogSize"]; !ok || !c.NewStock {
		t.Errorf("SocketBacklogSize change = %+v, want it returned to stock", seen["SocketBacklogSize"])
	}
}

func TestRestoreWithNothingToChange(t *testing.T) {
	original := "[BitTorrent]\nSession\\MaxConnections=500\n"
	out, changes := Restore([]byte(original), []byte(original))
	if len(changes) != 0 || string(out) != original {
		t.Fatalf("restoring the file onto itself changed it: %v\n%s", changes, out)
	}
}

func TestChangeSpellsUnitsTheWayThePageDoes(t *testing.T) {
	cases := []struct {
		key, old string
		stock    bool
		want     string
	}{
		{"DiskQueueSize", "536870912", false, "512 MiB"},
		{"DiskQueueSize", "", true, "100 MiB (stock)"},
		{"SendBufferWatermark", "4096", false, "4096 KiB"},
		{"PeerTurnoverInterval", "300", false, "300 s"},
		{"MaxConnections", "-1", false, "no limit"},
		{"MaxUploads", "20", false, "20"},
	}
	for _, tc := range cases {
		c := Change{Key: tc.key, Old: tc.old, OldStock: tc.stock}
		if got := c.Before(Libtorrent21); got != tc.want {
			t.Errorf("%s before = %q, want %q", tc.key, got, tc.want)
		}
	}
}

// The two sizes a libtorrent line decides have no answer for a build that names neither
// line, so the change says "stock" rather than guessing.
func TestStockOnAnUnknownLine(t *testing.T) {
	for _, key := range []string{"DiskQueueSize", "RequestQueueSize"} {
		if _, ok := Stock(key, ""); ok {
			t.Errorf("%s has a stock value on an unknown libtorrent line", key)
		}
		if got := (Change{Key: key, NewStock: true}).After(""); got != "stock" {
			t.Errorf("%s shown at stock on an unknown line = %q, want stock", key, got)
		}
	}
	if v, ok := Stock("DiskQueueSize", Libtorrent12); !ok || v != "1 MiB" {
		t.Errorf("1.2's DiskQueueSize = %q (known %v), want 1 MiB", v, ok)
	}
	if v, ok := Stock("RequestQueueSize", Libtorrent12); !ok || v != "500" {
		t.Errorf("1.2's RequestQueueSize = %q (known %v), want 500", v, ok)
	}
	if got := (Change{Key: "MaxConnections", NewStock: true}).After(""); got != "500 (stock)" {
		t.Errorf("a line-independent stock value on an unknown line = %q, want 500 (stock)", got)
	}
}

func TestLabelSpellsAStoredValue(t *testing.T) {
	if got := Label("DiskQueueSize", strconv.Itoa(64*mib)); got != "64 MiB" {
		t.Errorf("Label(DiskQueueSize, 64 MiB) = %q", got)
	}
	if got := Label("MaxConnections", "1000"); got != "1000" {
		t.Errorf("Label(MaxConnections, 1000) = %q", got)
	}
}

// The seedbox's user writes the file, and box shows its values on root's terminal.
func TestLabelShowsNoControlCharacters(t *testing.T) {
	for _, key := range Keys() {
		if got := Label(key, "1\x1b]0;x\a"); strings.ContainsAny(got, "\x1b\a") {
			t.Errorf("%s = %q, want the escape quoted", key, got)
		}
	}
}

// The chart still passes the preset until the next apply, so an undone file must not be
// seeded with it again.
func TestAnUndoneFileIsNotSeededAgain(t *testing.T) {
	before := []byte("[BitTorrent]\nSession\\MaxConnections=800\n")
	set, _, err := Overwrite(before, "10g+", Libtorrent21)
	if err != nil {
		t.Fatal(err)
	}
	undone, _ := Restore(set, before)
	again, changed, err := SeedPreset(undone, "10g+", Libtorrent21)
	if err != nil {
		t.Fatal(err)
	}
	if changed || string(again) != string(undone) {
		t.Fatalf("the start after an undo wrote the preset back:\n%s", again)
	}
	if v, _ := Parse(undone).Get("BitTorrent", `Session\MaxConnections`); v != "800" {
		t.Fatalf("MaxConnections = %q, want 800", v)
	}
}
