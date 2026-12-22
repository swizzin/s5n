package apply

// owned.go is step 9: the connections a rewriter pointed at the box go into
// wiring's record, so wiring adopts them by id instead of creating a second one
// (AGENTS.md, invariant 11; docs/box.md, "Migrated connections are adopted by ID").
// The record is `<release>-wiring`'s owned.json, seeded before the Job first runs,
// which is why migrate needs an installed release: the ConfigMap is Helm's and its
// install-time patch would drop an unrendered key.

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"sort"

	"github.com/swizzin/s5n/internal/migrate/rewrite"
	"github.com/swizzin/s5n/internal/wiring"
)

// OwnedStore is the record's `owned.json` key: Read returns it (nil when absent),
// Write replaces it; the implementation updates with the resourceVersion it read.
type OwnedStore interface {
	Read(ctx context.Context) ([]byte, error)
	Write(ctx context.Context, data []byte) error
}

// seedOwned merges this run's adopted connections into the record. An app this run
// brought a config for has a new database, so what the record said about its old one goes.
func seedOwned(data []byte, reports []rewrite.Report, apps map[string]string) (*wiring.OwnedRecord, []rewrite.Owned, error) {
	rec, err := wiring.ParseOwnedRecord(data)
	if err != nil {
		return nil, nil, err
	}
	var seeded []rewrite.Owned
	adopted := map[string]bool{}
	for _, rep := range reports {
		switch apps[rep.App] {
		case appSonarr, appRadarr, appLidarr:
			delete(rec.Arr, rep.App)
		case appProwlarr:
			rec.Prowlarr = wiring.ProwlarrOwned{}
		case appPBH:
			rec.Pbh = nil
		case appAutobrr:
			rec.Autobrr = nil
		case appQui:
			rec.Qui = nil
		}
		connections := slices.Clone(rep.Owned)
		slices.SortStableFunc(connections, func(a, b rewrite.Owned) int {
			switch {
			case a.Disabled == b.Disabled:
				return 0
			case b.Disabled:
				return -1
			}
			return 1
		})
		for _, o := range connections {
			// Holder is the app storing the connection; Target is what it now points
			// at.
			slot := rep.App + "/" + apps[o.Target]
			if o.Kind == kindDownloadClient && adopted[slot] {
				continue
			}
			if err := place(rec, rep.App, o, apps); err != nil {
				return nil, nil, err
			}
			adopted[slot] = true
			seeded = append(seeded, o)
		}
	}
	sort.Slice(seeded, func(i, j int) bool {
		if seeded[i].Kind != seeded[j].Kind {
			return seeded[i].Kind < seeded[j].Kind
		}
		return seeded[i].ID < seeded[j].ID
	})
	return rec, seeded, nil
}

const kindDownloadClient = "downloadclient"

var arrClientSlots = map[string]func(*wiring.OwnedRecord, string, int){
	appQBittorrent:  (*wiring.OwnedRecord).SetArrDownloadClientID,
	appSabnzbd:      (*wiring.OwnedRecord).SetArrSabnzbdClientID,
	appNzbget:       (*wiring.OwnedRecord).SetArrNzbgetClientID,
	appTransmission: (*wiring.OwnedRecord).SetArrTransmissionClientID,
	appRtorrent:     (*wiring.OwnedRecord).SetArrRtorrentClientID,
	appDeluge:       (*wiring.OwnedRecord).SetArrDelugeClientID,
}

// place files one connection under wiring's key: the storing instance, or PBH's
func place(rec *wiring.OwnedRecord, holder string, o rewrite.Owned, apps map[string]string) error {
	app := apps[holder]
	switch o.Kind {
	case kindDownloadClient:
		if app == appProwlarr {
			rec.SetProwlarrDownloadClientID(apps[o.Target], o.ID)
			return nil
		}
		if app != appSonarr && app != appRadarr && app != appLidarr {
			return fmt.Errorf("%s (%s): this box has no place in owned.json for a %s on %s", holder, app, o.Kind, app)
		}
		slot, ok := arrClientSlots[apps[o.Target]]
		if !ok {
			return fmt.Errorf("%s: the download client %q now points at %q, and owned.json has no place for one", holder, o.Name, o.Target)
		}
		slot(rec, holder, o.ID)
		return nil
	case "application":
		if app != appProwlarr {
			return fmt.Errorf("%s (%s): a Prowlarr application can only be recorded on Prowlarr, not on %s", holder, app, app)
		}
		// Keyed by the Arr it reaches, not the Prowlarr that stores it.
		if !isArr(o.Target, apps) {
			return fmt.Errorf("%s: the application %q now points at %q, which is not an Arr instance this migration adopts", holder, o.Name, o.Target)
		}
		rec.SetProwlarrApplicationID(o.Target, o.ID)
		return nil
	case "pbh-downloader":
		if app != appPBH {
			return fmt.Errorf("%s (%s): a downloader can only be recorded on PeerBanHelper", holder, app)
		}
		rec.SetPbhDownloaderID(o.StringID)
		return nil
	}
	return fmt.Errorf("%s: owned.json has no place for a %s", holder, o.Kind)
}

// isArr reports whether target is an Arr instance of this migration, which is
func isArr(target string, apps map[string]string) bool {
	app, ok := apps[target]
	return ok && (app == appSonarr || app == appRadarr || app == appLidarr || app == appProwlarr)
}

// encodeOwned is the record as owned.json holds it: the Job's own encoding,
func encodeOwned(rec *wiring.OwnedRecord) ([]byte, error) {
	raw, err := json.MarshalIndent(rec, "", "  ")
	if err != nil {
		return nil, fmt.Errorf("encode owned.json: %w", err)
	}
	return append(raw, '\n'), nil
}
