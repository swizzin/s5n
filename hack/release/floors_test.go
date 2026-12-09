package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// chartYAML is a charts/s5n/Chart.yaml with only the fields the floors are read from.
func chartYAML(upgradeFrom string) []byte {
	return []byte("apiVersion: v2\nname: s5n\nversion: 0.8.0\nannotations:\n" +
		"  " + minBoxKey + ": \"0.7.0\"\n" +
		"  " + upgradeFromKey + ": \"" + upgradeFrom + "\"\n")
}

// e2eSh with one UPGRADE_FROM= assignment, the way hack/e2e-box.sh's upgrade scenario has it.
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
