package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/update"
)

// chartYAML is a charts/s5n/Chart.yaml with only the fields the floors are read from.
func chartYAML(upgradeFrom string) []byte {
	return []byte("apiVersion: v2\nname: s5n\nversion: 0.8.0\nannotations:\n" +
		"  " + minBoxKey + ": \"0.7.0\"\n" +
		"  " + upgradeFromKey + ": \"" + upgradeFrom + "\"\n")
}

// e2eSh with one UPGRADE_FROM= assignment, the way hack/e2e/scenarios/upgrade.sh has it.
func e2eSh(upgradeFrom string) []byte {
	return []byte("#!/usr/bin/env bash\nset -euo pipefail\n\nUPGRADE_FROM=" + upgradeFrom + "\n")
}

// TestCheckUpgradeFrom: the chart's floor and the e2e's scenario install agree, or the
// refusal names both values and both files.
func TestCheckUpgradeFrom(t *testing.T) {
	tests := []struct {
		name    string
		chart   []byte
		e2e     []byte
		wantErr []string
	}{
		{
			name:  "the chart's floor is the e2e's release",
			chart: chartYAML("0.6.0"),
			e2e:   e2eSh("0.6.0"),
		},
		{
			name:    "the e2e moved off the chart's floor",
			chart:   chartYAML("0.6.0"),
			e2e:     e2eSh("0.5.0"),
			wantErr: []string{"UPGRADE_FROM is 0.5.0", upgradeFromKey + " is 0.6.0", e2eFile, chartFile},
		},
		{
			name:    "the e2e names no release",
			chart:   chartYAML("0.6.0"),
			e2e:     []byte("#!/usr/bin/env bash\n"),
			wantErr: []string{"no UPGRADE_FROM= line"},
		},
		{
			name:    "the chart states no floor",
			chart:   chartYAML(""),
			e2e:     e2eSh("0.6.0"),
			wantErr: []string{"no " + upgradeFromKey},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			dir := t.TempDir()
			chartPath := filepath.Join(dir, chartFile)
			e2ePath := filepath.Join(dir, e2eFile)
			if err := os.MkdirAll(filepath.Dir(chartPath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.MkdirAll(filepath.Dir(e2ePath), 0o755); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(chartPath, tt.chart, 0o644); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(e2ePath, tt.e2e, 0o644); err != nil {
				t.Fatal(err)
			}
			_, err := checkUpgradeFrom(chartPath, e2ePath)
			switch {
			case len(tt.wantErr) == 0 && err != nil:
				t.Fatalf("checkUpgradeFrom: %v", err)
			case len(tt.wantErr) > 0 && err == nil:
				t.Fatal("checkUpgradeFrom accepted the drift")
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not name %q", err, want)
				}
			}
		})
	}
}

// TestCheckFloorTable: box's install floor table is valid, the floor never passes the
// chart's upgrade-from, and each stone is a published box tag outside a cut.
func TestCheckFloorTable(t *testing.T) {
	one := []update.FloorRaise{{Floor: "0.9.0", Stone: "0.8.25"}}
	chart := func(upgradeFrom string) chartFloors {
		return chartFloors{Version: "0.8.0", MinBox: "0.7.0", UpgradeFrom: upgradeFrom}
	}
	tests := []struct {
		name    string
		history []update.FloorRaise
		floor   string
		chart   chartFloors
		tags    []string
		cut     bool
		wantErr []string
	}{
		{
			name:  "today's empty table at the chart's floor",
			floor: "0.6.0",
			chart: chart("0.6.0"),
		},
		{
			name:    "a stone is a published box tag",
			history: one,
			floor:   "0.9.0",
			chart:   chart("0.9.0"),
			tags:    []string{"box-v0.8.25"},
		},
		{
			name:    "a stone with no box tag is refused",
			history: one,
			floor:   "0.9.0",
			chart:   chart("0.9.0"),
			tags:    []string{"box-v0.8.24"},
			wantErr: []string{"stepping-stone box 0.8.25", "box-v0.8.25"},
		},
		{
			name:    "a cut in progress skips the box tag check",
			history: one,
			floor:   "0.9.0",
			chart:   chart("0.9.0"),
			cut:     true,
		},
		{
			name:    "the install floor above the chart's upgrade-from is refused",
			history: []update.FloorRaise{{Floor: "0.7.0", Stone: "0.6.20"}},
			floor:   "0.7.0",
			chart:   chart("0.6.0"),
			wantErr: []string{"install floor 0.7.0 is above", upgradeFromKey + " 0.6.0"},
		},
		{
			name:    "a malformed floor table is refused",
			history: []update.FloorRaise{{Floor: "0.9.0", Stone: "latest"}},
			floor:   "0.9.0",
			chart:   chart("0.9.0"),
			wantErr: []string{"stone \"latest\" is not a version"},
		},
		{
			name:    "a raised floor with no row is refused",
			floor:   "0.7.0",
			chart:   chart("0.7.0"),
			wantErr: []string{"no stepping stone"},
		},
		{
			name:    "a chart without upgrade-from is refused",
			floor:   "0.6.0",
			chart:   chart(""),
			wantErr: []string{"no " + upgradeFromKey},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := checkFloorTable(tt.history, tt.floor, tt.chart, tt.tags, tt.cut)
			if len(tt.wantErr) == 0 {
				if err != nil {
					t.Fatalf("checkFloorTable: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("checkFloorTable accepted the drift")
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not name %q", err, want)
				}
			}
		})
	}
}

// TestTheShippedFloorTable runs check over the floor table that ships.
func TestTheShippedFloorTable(t *testing.T) {
	root := filepath.Join("..", "..")
	f, err := readChartFloors(filepath.Join(root, chartFile))
	if err != nil {
		t.Fatal(err)
	}
	if err := checkInstallFloor(f, nil, false); err != nil {
		t.Fatalf("the shipped install floor table: %v", err)
	}
}

// TestCutInProgress is check 2's gate: a version above every s5n-v* tag and untagged is a
// cut; a tagged one, or one an automatic patch release has passed, is not.
func TestCutInProgress(t *testing.T) {
	tests := []struct {
		name    string
		version string
		tags    []string
		want    bool
		wantErr bool
	}{
		{name: "the version is above every tag", version: "0.7.4", tags: []string{"s5n-v0.7.2", "s5n-v0.7.3"}, want: true},
		{name: "no s5n-v tag at all", version: "0.7.3", want: true},
		{name: "an rc above the stable tags is a cut in progress", version: "0.9.0-rc.1", tags: []string{"s5n-v0.8.35"}, want: true},
		{name: "the next rc above the previous rc is a cut in progress", version: "0.9.0-rc.2", tags: []string{"s5n-v0.8.35", "s5n-v0.9.0-rc.1"}, want: true},
		{name: "the stable cut above the rc tags is a cut in progress", version: "0.9.0", tags: []string{"s5n-v0.8.35", "s5n-v0.9.0-rc.1", "s5n-v0.9.0-rc.2"}, want: true},
		{name: "an rc already tagged is not a cut", version: "0.9.0-rc.1", tags: []string{"s5n-v0.8.35", "s5n-v0.9.0-rc.1"}},
		{name: "a stable already tagged after rc tags is not a cut", version: "0.9.0", tags: []string{"s5n-v0.9.0-rc.1", "s5n-v0.9.0"}},
		{name: "build metadata on another tag is not this stable tag", version: "0.9.0", tags: []string{"s5n-v0.8.35", "s5n-v0.9.0+build"}, want: true},
		{name: "a coerced non-version tag does not tag the stable cut", version: "0.9.0", tags: []string{"s5n-v0.9", "s5n-vv0.9.0"}, want: true},
		{name: "a newer rc line does not suppress a stable patch cut", version: "0.8.36", tags: []string{"s5n-v0.8.35", "s5n-v0.9.0-rc.1"}, want: true},
		{name: "an rc cut behind a newer rc is not in progress", version: "0.9.0-rc.1", tags: []string{"s5n-v0.8.35", "s5n-v0.9.0-rc.2"}},
		{name: "an rc cut below a stable release is not in progress", version: "0.9.0-rc.1", tags: []string{"s5n-v0.8.35", "s5n-v0.9.0"}},
		{name: "the version is already tagged", version: "0.7.3", tags: []string{"s5n-v0.7.2", "s5n-v0.7.3"}},
		{name: "an automatic patch release is above the version", version: "0.7.3", tags: []string{"s5n-v0.7.4"}},
		{name: "the version is not a version", version: "next", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := cutInProgress(tt.version, tt.tags)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("cutInProgress(%q) accepted it: %v", tt.version, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("cutInProgress: %v", err)
			}
			if got != tt.want {
				t.Fatalf("cutInProgress(%q, %v) = %t, want %t", tt.version, tt.tags, got, tt.want)
			}
		})
	}
}

// TestTheShippedChartFloorIsTheE2EsUpgradeFrom runs check 1 over the tree that ships, not a
// fixture: a release whose chart and upgrade scenario drifted would pass a fixture.
func TestTheShippedChartFloorIsTheE2EsUpgradeFrom(t *testing.T) {
	root := filepath.Join("..", "..")
	f, err := checkUpgradeFrom(filepath.Join(root, chartFile), filepath.Join(root, e2eFile))
	if err != nil {
		t.Fatalf("the shipped floors disagree: %v", err)
	}
	if f.Version == "" || f.MinBox == "" {
		t.Fatalf("the shipped chart states version %q and min-box %q, and a cut needs both", f.Version, f.MinBox)
	}
}

// TestMinBoxReadsThisCatalog is check 2 over this checkout. It is opt-in: it needs the
// box-v<min-box> tag in this repository and the network the old tree's modules download
// from, so CI runs check 2 where it belongs -- in hack/release-rehearsal.sh at a cut.
func TestMinBoxReadsThisCatalog(t *testing.T) {
	if os.Getenv("S5N_FLOORS_OLD_TREE") == "" {
		t.Skip("set S5N_FLOORS_OLD_TREE=1: needs the box-v<min-box> tag and its module downloads")
	}
	root := filepath.Join("..", "..")
	f, err := readChartFloors(filepath.Join(root, chartFile))
	if err != nil {
		t.Fatal(err)
	}
	if own, err := minBoxIsThisRelease(f); err != nil {
		t.Fatal(err)
	} else if own {
		t.Skipf("min-box %s is this release's own box: there is no older box to read the catalog with", f.MinBox)
	}
	if err := checkMinBoxCatalog(root, f); err != nil {
		t.Fatal(err)
	}
}

// TestPreviousK0sSkipsPrereleases: the tag before a release is the newest
// stable tag, so an rc above it never becomes the k0s floor.
func TestPreviousK0sSkipsPrereleases(t *testing.T) {
	stablePath := filepath.Join("..", "..", platformFile)
	stablePlatform, err := os.ReadFile(stablePath)
	if err != nil {
		t.Fatal(err)
	}
	stablePin, err := readPlatformK0s(stablePath)
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	gitIn(t, dir, "init", "-b", "main")
	writeFile(t, dir, platformFile, stablePlatform)
	commitAll(t, dir, "the stable platform")
	gitIn(t, dir, "tag", "s5n-v0.2.0")

	rcPlatform := string(stablePlatform)
	at := strings.Index(rcPlatform, "k0s: ")
	if at < 0 {
		t.Fatalf("the shipped %s has no k0s pin", platformFile)
	}
	end := strings.IndexByte(rcPlatform[at:], '\n')
	if end < 0 {
		end = len(rcPlatform) - at
	}
	rcPlatform = rcPlatform[:at] + "k0s: v1.99.0+k0s.0" + rcPlatform[at+end:]
	writeFile(t, dir, platformFile, []byte(rcPlatform))
	commitAll(t, dir, "an rc platform pin")
	gitIn(t, dir, "tag", "s5n-v0.9.0-rc.1")
	gitIn(t, dir, "tag", "s5n-v0.9.0-rc.2")

	p := planner{root: dir}
	out, err := p.git("tag", "--list", tagPrefix+"*")
	if err != nil {
		t.Fatal(err)
	}
	pin, tag, err := previousK0s(p, strings.Fields(out))
	if err != nil {
		t.Fatalf("previousK0s: %v", err)
	}
	if tag != "s5n-v0.2.0" || pin != stablePin {
		t.Fatalf("previousK0s = %q from %q, want %q from s5n-v0.2.0 (rc tags skipped)", pin, tag, stablePin)
	}
}

// TestK0sOneMinor: a k0s pin may move a patch, a respin or one minor from the release
// before it, and not two: box moves k0s one minor per hop, and a minor no release pinned
// leaves a box with no published release to hop through.
func TestK0sOneMinor(t *testing.T) {
	tests := []struct {
		name    string
		next    string
		prev    string
		wantErr []string
	}{
		{name: "the same pin", next: "v1.37.2+k0s.1", prev: "v1.37.2+k0s.1"},
		{name: "a respin", next: "v1.37.2+k0s.2", prev: "v1.37.2+k0s.1"},
		{name: "a patch", next: "v1.37.3+k0s.0", prev: "v1.37.2+k0s.1"},
		{name: "one minor", next: "v1.38.0+k0s.0", prev: "v1.37.3+k0s.0"},
		{name: "a hand downgrade", next: "v1.36.2+k0s.0", prev: "v1.37.3+k0s.0"},
		{
			name:    "two minors",
			next:    "v1.39.0+k0s.0",
			prev:    "v1.37.3+k0s.0",
			wantErr: []string{"two minors above", "v1.39.0+k0s.0", "v1.37.3+k0s.0", "one minor per hop"},
		},
		{
			name:    "a pin that is not a version",
			next:    "latest",
			prev:    "v1.37.3+k0s.0",
			wantErr: []string{"pins k0s \"latest\""},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := k0sOneMinor(platformFile, tt.next, "s5n-v0.7.3", tt.prev)
			if len(tt.wantErr) == 0 {
				if err != nil {
					t.Fatalf("k0sOneMinor: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("k0sOneMinor accepted the gap")
			}
			for _, want := range tt.wantErr {
				if !strings.Contains(err.Error(), want) {
					t.Errorf("refusal %q does not name %q", err, want)
				}
			}
		})
	}
}

// TestMinBoxIsThisRelease: a floor at the chart's own version is the box the cut ships,
// which has no tag yet; a lower floor is an older box to check; a higher one is a typo.
func TestMinBoxIsThisRelease(t *testing.T) {
	tests := []struct {
		name    string
		f       chartFloors
		want    bool
		wantErr bool
	}{
		{name: "the floor is this release", f: chartFloors{Version: "0.8.0", MinBox: "0.8.0"}, want: true},
		{name: "an rc chart names its own rc box", f: chartFloors{Version: "0.9.0-rc.1", MinBox: "0.9.0-rc.1"}, want: true},
		{name: "the stable cut after rc tags names its own box", f: chartFloors{Version: "0.9.0", MinBox: "0.9.0"}, want: true},
		{name: "an rc floor above an older rc is above its own version", f: chartFloors{Version: "0.9.0-rc.1", MinBox: "0.9.0-rc.2"}, wantErr: true},
		{name: "an rc floor at the stable release is above its own version", f: chartFloors{Version: "0.9.0-rc.1", MinBox: "0.9.0"}, wantErr: true},
		{name: "the floor is an older box", f: chartFloors{Version: "0.8.0", MinBox: "0.7.0"}},
		{name: "a patch keeps an older floor", f: chartFloors{Version: "0.8.3", MinBox: "0.8.0"}},
		{name: "the floor is above the release", f: chartFloors{Version: "0.8.0", MinBox: "0.9.0"}, wantErr: true},
		{name: "the floor is not a version", f: chartFloors{Version: "0.8.0", MinBox: "next"}, wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := minBoxIsThisRelease(tt.f)
			if tt.wantErr {
				if err == nil {
					t.Fatalf("minBoxIsThisRelease(%+v) accepted it: %v", tt.f, got)
				}
				return
			}
			if err != nil {
				t.Fatalf("minBoxIsThisRelease: %v", err)
			}
			if got != tt.want {
				t.Fatalf("minBoxIsThisRelease(%+v) = %t, want %t", tt.f, got, tt.want)
			}
		})
	}
}
