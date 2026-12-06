package delconf

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestSeedPresetWritesTheTuningOnce(t *testing.T) {
	out, changed, err := SeedPreset(nil, "10g+", Libtorrent21)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("an empty file was left empty")
	}
	var got map[string]any
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatalf("session-settings.json is not one JSON object: %v\n%s", err, out)
	}
	if got["max_queued_disk_bytes"] != float64(512*mib) {
		t.Errorf("max_queued_disk_bytes = %v, want %d", got["max_queued_disk_bytes"], 512*mib)
	}
	// A switch is a bool, not 1: settings_pack keeps them in different lists, and the
	// plugin skips a setting whose type does not match.
	if got["piece_extent_affinity"] != true {
		t.Errorf("piece_extent_affinity = %#v, want true", got["piece_extent_affinity"])
	}
	if _, ok := got["cache_size"]; ok {
		t.Error("a 2.1 preset wrote cache_size, which 2.1 removed")
	}

	person := []byte(`{"max_queued_disk_bytes": 1048576}`)
	kept, changed, err := SeedPreset(person, "10g+", Libtorrent21)
	if err != nil {
		t.Fatal(err)
	}
	if changed || string(kept) != string(person) {
		t.Fatalf("a person's file was overwritten:\n%s", kept)
	}
}

// 1.2's queue waits inside its cache, so the same preset is spelled with cache_size and
// a quarter of the 2.x queue.
func TestSeedPresetSpeaksEachLibtorrentLine(t *testing.T) {
	raw, _, err := SeedPreset(nil, "10g+", Libtorrent12)
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	if got["cache_size"] != float64(128*mib) || got["max_queued_disk_bytes"] != float64(128*mib) {
		t.Fatalf("1.2 preset = %#v, want a 128 MiB cache and queue", got)
	}
	if keys := Keys("10g+", Libtorrent21); contains(keys, "cache_size") {
		t.Fatalf("2.1 keys = %v: cache_size is not a 2.1 setting", keys)
	}
	if keys := Keys("10g+", Libtorrent12); !contains(keys, "cache_size") {
		t.Fatalf("1.2 keys = %v: the cache size is how 1.2 sizes the queue", keys)
	}
}

func TestEveryPresetWritesOnlySessionSettings(t *testing.T) {
	want := map[string][]string{
		"light": {"aio_threads", "connections_limit", "file_pool_size", "max_queued_disk_bytes", "send_buffer_low_watermark", "send_buffer_watermark", "send_buffer_watermark_factor"},
		"1g":    {"aio_threads", "connections_limit", "file_pool_size", "max_queued_disk_bytes", "peer_turnover_interval", "piece_extent_affinity", "send_buffer_low_watermark", "send_buffer_watermark", "send_buffer_watermark_factor"},
		"10g+":  {"aio_threads", "connections_limit", "file_pool_size", "max_queued_disk_bytes", "peer_turnover_interval", "piece_extent_affinity", "send_buffer_low_watermark", "send_buffer_watermark", "send_buffer_watermark_factor"},
	}
	for name, keys := range want {
		got := Keys(name, Libtorrent21)
		if strings.Join(got, ",") != strings.Join(keys, ",") {
			t.Errorf("%s on 2.1 writes %v, want %v", name, got, keys)
		}
	}
	if err := ValidatePreset("10g+"); err != nil {
		t.Error(err)
	}
	if err := ValidatePreset("11g"); err == nil {
		t.Error("an unknown preset was accepted")
	}
}

func contains(list []string, want string) bool {
	for _, have := range list {
		if have == want {
			return true
		}
	}
	return false
}
