package wiring

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

// TestOwnedRecordRoundTrip pins owned.json's shape: every field survives a marshal
// and parse unchanged.
func TestOwnedRecordRoundTrip(t *testing.T) {
	want := &OwnedRecord{
		Version: 1,
		Arr: map[string]ArrOwned{
			"sonarr": {
				DownloadClient: 1,
				Sabnzbd:        2,
				Nzbget:         3,
				Transmission:   4,
				Rtorrent:       5,
				Deluge:         6,
			},
		},
		Prowlarr: ProwlarrOwned{
			Applications:    map[string]int{"radarr": 7},
			Fingerprints:    map[string]string{"radarr": "fp-app"},
			DownloadClients: map[string]int{"qbit": 8},
		},
		Tautulli:    &TautulliOwned{PlexTokenFingerprint: "fp-tautulli"},
		Maintainerr: &MaintainerrOwned{PlexTokenFingerprint: "fp-maintainerr"},
		Qui: &QuiOwned{
			Instance:        9,
			ArrInstances:    map[string]int{"sonarr": 10},
			ArrFingerprints: map[string]string{"sonarr": "fp-qui"},
		},
		Autobrr: &AutobrrOwned{
			Clients:      map[string]int{"qbit": 11},
			Fingerprints: map[string]string{"qbit": "fp-autobrr"},
		},
		Pbh: &PbhOwned{Downloader: "qbittorrent-id"},
		Seerr: map[string]SeerrOwned{
			"seerr": {
				Initialized: true,
				Servers: map[string]SeerrServerOwned{
					"sonarr": {ID: 12, Fingerprint: "fp-seerr"},
				},
			},
		},
		Bazarr: map[string]BazarrOwned{
			"bazarr": {
				JellyfinKeyFingerprint: "fp-jf",
				PlexTokenFingerprint:   "fp-plex",
			},
		},
	}
	raw, err := json.Marshal(want)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	got, err := ParseOwnedRecord(raw)
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("round-trip = %+v, want %+v", got, want)
	}
}

// TestOwnedHelpers pins the nil handling every accessor relies on.
func TestOwnedHelpers(t *testing.T) {
	tests := []struct {
		name string
		run  func(t *testing.T)
	}{
		{
			name: "at returns the zero value for nil",
			run: func(t *testing.T) {
				var p *int
				if got := at(p); got != 0 {
					t.Fatalf("at(nil) = %d, want 0", got)
				}
				v := 7
				if got := at(&v); got != 7 {
					t.Fatalf("at(&v) = %d, want 7", got)
				}
			},
		},
		{
			name: "ensure allocates only when nil",
			run: func(t *testing.T) {
				var p *int
				first := ensure(&p)
				if first == nil || *first != 0 {
					t.Fatalf("ensure(&nil) = %v, want a zero pointer", first)
				}
				*first = 3
				if second := ensure(&p); second != first {
					t.Fatalf("ensure replaced the existing pointer %p with %p", first, second)
				}
			},
		},
		{
			name: "allocMap allocates a nil map",
			run: func(t *testing.T) {
				var m map[string]int
				allocMap(&m)
				if m == nil {
					t.Fatal("allocMap left a nil map")
				}
				allocMap(&m)
				if m == nil {
					t.Fatal("allocMap cleared an existing map")
				}
			},
		},
		{
			name: "put allocates and keeps siblings",
			run: func(t *testing.T) {
				var m map[string]int
				put(&m, "a", 1)
				put(&m, "b", 2)
				if m["a"] != 1 || m["b"] != 2 {
					t.Fatalf("map = %v, want a=1 b=2", m)
				}
			},
		},
		{
			name: "edit updates or inserts one entry",
			run: func(t *testing.T) {
				m := map[string]int{"a": 1}
				edit(&m, "a", func(v *int) { *v += 10 })
				edit(&m, "c", func(v *int) { *v = 5 })
				if m["a"] != 11 || m["c"] != 5 {
					t.Fatalf("map = %v, want a=11 c=5", m)
				}
				var nilMap map[string]int
				edit(&nilMap, "x", func(v *int) { *v = 9 })
				if nilMap["x"] != 9 {
					t.Fatalf("map = %v, want x=9", nilMap)
				}
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, tc.run)
	}
}

// TestParseOwnedRecordAllocatesDefaultMaps pins which maps a minimal owned.json
// leaves usable without allocating Qui, whose absence means "not recorded".
func TestParseOwnedRecordAllocatesDefaultMaps(t *testing.T) {
	got, err := ParseOwnedRecord([]byte(`{}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if got.Version != 1 || got.Arr == nil {
		t.Fatalf("version = %d, Arr = %v; want 1 and an empty map", got.Version, got.Arr)
	}
	if got.Prowlarr.Applications == nil || got.Prowlarr.Fingerprints == nil || got.Prowlarr.DownloadClients == nil {
		t.Fatalf("Prowlarr maps = %+v, want all allocated", got.Prowlarr)
	}
	if got.Autobrr == nil || got.Autobrr.Clients == nil || got.Autobrr.Fingerprints == nil {
		t.Fatalf("Autobrr = %+v, want allocated maps", got.Autobrr)
	}
	if got.Qui != nil {
		t.Fatalf("Qui = %+v, want nil when absent", got.Qui)
	}
	if got.Pbh == nil {
		t.Fatal("Pbh = nil, want allocated")
	}
}

// An owned record written when PBH had a Transmission downloader keeps its
// qBittorrent id and drops the old field on the next write.
func TestParseOwnedRecordDropsTheOldPbhTransmission(t *testing.T) {
	rec, err := ParseOwnedRecord([]byte(`{"version":1,"pbh":{"downloader":"qbittorrent-id","transmission":"transmission-id"}}`))
	if err != nil {
		t.Fatalf("parse: %v", err)
	}
	if rec.PbhDownloaderID() != "qbittorrent-id" {
		t.Fatalf("pbh downloader = %q, want qbittorrent-id", rec.PbhDownloaderID())
	}
	raw, err := json.Marshal(rec)
	if err != nil {
		t.Fatalf("marshal: %v", err)
	}
	if strings.Contains(string(raw), `"transmission"`) {
		t.Fatalf("marshal kept the old pbh transmission field: %s", raw)
	}
}
