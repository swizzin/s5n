package update

import (
	"context"
	"fmt"
	"reflect"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/snapshot"
)

func TestPlanSteps(t *testing.T) {
	rel := func(version, minBox, upgradeFrom string) release.Published {
		return release.Published{Version: version, MinBox: minBox, UpgradeFrom: upgradeFrom}
	}
	cases := []struct {
		name      string
		installed string
		target    string
		box       string
		releases  []release.Published
		// running and pins are the k0s path: what the host runs and each release's
		// pin. Empty running is a box whose cluster is not box's, which is never
		// clamped.
		running string
		pins    map[string]string
		want    []Step
		wantErr string
	}{
		{
			name:      "one step when the target may follow the installed release",
			installed: "0.4.0",
			target:    "0.5.0",
			box:       "0.4.0",
			releases:  []release.Published{rel("0.4.0", "0.4.0", "0.4.0"), rel("0.5.0", "0.4.0", "0.4.0")},
			want:      []Step{{From: "0.4.0", To: "0.5.0"}},
		},
		{
			name:      "two steps through the release the target may follow",
			installed: "0.4.0",
			target:    "0.6.0",
			box:       "0.4.0",
			releases: []release.Published{
				rel("0.4.0", "0.4.0", "0.4.0"),
				rel("0.5.0", "0.4.0", "0.4.0"),
				rel("0.6.0", "0.4.0", "0.5.0"),
			},
			want: []Step{{From: "0.4.0", To: "0.5.0"}, {From: "0.5.0", To: "0.6.0"}},
		},
		{
			name:      "the newest reachable intermediate wins",
			installed: "0.4.0",
			target:    "0.7.0",
			box:       "0.4.0",
			releases: []release.Published{
				rel("0.4.0", "0.4.0", "0.4.0"),
				rel("0.5.0", "0.4.0", "0.4.0"),
				rel("0.6.0", "0.4.0", "0.4.0"),
				rel("0.7.0", "0.4.0", "0.6.0"),
			},
			want: []Step{{From: "0.4.0", To: "0.6.0"}, {From: "0.6.0", To: "0.7.0"}},
		},
		{
			name:      "a gap is an error naming where the path stops",
			installed: "0.4.0",
			target:    "0.6.0",
			box:       "0.4.0",
			releases: []release.Published{
				rel("0.4.0", "0.4.0", "0.4.0"),
				rel("0.6.0", "0.4.0", "0.5.0"),
			},
			wantErr: "no published release can be upgraded from 0.4.0",
		},
		{
			name:      "an intermediate this box is too old for is not on the path",
			installed: "0.4.0",
			target:    "0.6.0",
			box:       "0.4.0",
			releases: []release.Published{
				rel("0.4.0", "0.4.0", "0.4.0"),
				rel("0.5.0", "9.0.0", "0.4.0"),
				rel("0.6.0", "0.4.0", "0.5.0"),
			},
			wantErr: "no published release can be upgraded from 0.4.0",
		},
		{
			name:      "a malformed floor is an error naming the release",
			installed: "0.4.0",
			target:    "0.5.0",
			box:       "0.4.0",
			releases: []release.Published{
				rel("0.4.0", "0.4.0", "0.4.0"),
				rel("0.5.0", "0.4.0", "soon"),
			},
			wantErr: "release 0.5.0: annotation " + release.UpgradeFromAnnotation,
		},
		{
			name:      "a target at or below the installed release is no steps",
			installed: "0.5.0",
			target:    "0.5.0",
			box:       "0.4.0",
			releases:  []release.Published{rel("0.5.0", "0.4.0", "0.4.0")},
			want:      nil,
		},
		{
			name:      "prereleases are not steps",
			installed: "0.4.0",
			target:    "0.7.0",
			box:       "0.4.0",
			releases: []release.Published{
				rel("0.4.0", "0.4.0", "0.4.0"),
				rel("0.6.0-rc.1", "0.4.0", "0.4.0"),
				rel("0.7.0", "0.4.0", "0.6.0-rc.1"),
			},
			// 0.7.0's floor names a prerelease that is not on the path, so
			// there is no hop from 0.4.0: the answer must be the gap, not a
			// silent step over an rc.
			wantErr: "no published release can be upgraded from 0.4.0",
		},
		{
			name:      "a target two minors ahead of what runs stops at the next minor",
			installed: "0.4.0",
			target:    "0.7.0",
			box:       "0.4.0",
			releases: []release.Published{
				rel("0.4.0", "0.4.0", "0.4.0"),
				rel("0.5.0", "0.4.0", "0.4.0"),
				rel("0.6.0", "0.4.0", "0.4.0"),
				rel("0.7.0", "0.4.0", "0.6.0"),
			},
			running: "v1.37.2+k0s.1",
			pins: map[string]string{
				"0.4.0": "v1.37.2+k0s.1",
				"0.5.0": "v1.37.3+k0s.0",
				"0.6.0": "v1.38.0+k0s.0",
				"0.7.0": "v1.39.0+k0s.0",
			},
			// Not 0.7.0: its k0s is two minors ahead, and a hop moves one. 0.6.0 is the
			// newest release whose pin is within one minor of 1.37.
			want: []Step{{From: "0.4.0", To: "0.6.0"}, {From: "0.6.0", To: "0.7.0"}},
		},
		{
			name:      "a release that pins an older k0s is still a step",
			installed: "0.4.0",
			target:    "0.5.0",
			box:       "0.4.0",
			releases:  []release.Published{rel("0.4.0", "0.4.0", "0.4.0"), rel("0.5.0", "0.4.0", "0.4.0")},
			running:   "v1.39.1+k0s.0",
			pins:      map[string]string{"0.4.0": "v1.39.1+k0s.0", "0.5.0": "v1.37.2+k0s.1"},
			want:      []Step{{From: "0.4.0", To: "0.5.0"}},
		},
		{
			name:      "a pin a hop cannot reach is an error naming the minor",
			installed: "0.4.0",
			target:    "0.5.0",
			box:       "0.4.0",
			releases:  []release.Published{rel("0.4.0", "0.4.0", "0.4.0"), rel("0.5.0", "0.4.0", "0.4.0")},
			running:   "v1.37.2+k0s.1",
			pins:      map[string]string{"0.4.0": "v1.37.2+k0s.1", "0.5.0": "v1.39.0+k0s.0"},
			wantErr:   "no published release between 0.4.0 and 0.5.0 pins a k0s within one minor of v1.37.2+k0s.1",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var k0s K0sPath
			if tc.running != "" {
				pins := tc.pins
				k0s = K0sPath{Running: tc.running, Pin: func(v string) (string, error) { return pins[v], nil }}
			}
			got, err := planSteps(tc.installed, tc.target, tc.box, tc.releases, k0s)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("planSteps = %v, %v; want the error naming %q", got, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("planSteps: %v", err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("planSteps = %+v, want %+v", got, tc.want)
			}
		})
	}
}

// variants is a variants.yaml with one digest per app.
func variants(sonarrDigest string) []byte {
	return variantsRepo(sonarrDigest, "registry.example.com/seedbox/sonarr")
}

// variantsRepo moves sonarr's repository, not just its digest.
func variantsRepo(sonarrDigest, sonarrRepo string) []byte {
	return []byte(fmt.Sprintf(`qbittorrent:
  default:
    repository: registry.example.com/seedbox/qbittorrent
    tag: "5.3.0"
    digest: sha256:1111111111111111111111111111111111111111111111111111111111111111
sonarr:
  default:
    repository: %s
    tag: "5.0.0"
    digest: %s
  alt:
    repository: registry.example.com/seedbox/sonarr-alt
    tag: "5.1.0"
    digest: sha256:9999999999999999999999999999999999999999999999999999999999999999
radarr:
  default:
    repository: registry.example.com/seedbox/radarr
    tag: "7.0.0"
    digest: sha256:3333333333333333333333333333333333333333333333333333333333333333
`, sonarrRepo, sonarrDigest))
}

// variantsTagOnly has no sonarr digest, so its tag is the only handle.
func variantsTagOnly(sonarrTag string) []byte {
	return []byte(fmt.Sprintf(`sonarr:
  default:
    repository: registry.example.com/seedbox/sonarr
    tag: %q
`, sonarrTag))
}

// variantsBoth moves sonarr and radarr independently.
func variantsBoth(sonarrDigest, radarrDigest string) []byte {
	return variantsMoving(sonarrDigest, radarrDigest, "7.0.0")
}

// variantsMoving names radarr's tag so labels differ.
func variantsMoving(sonarrDigest, radarrDigest, radarrTag string) []byte {
	return []byte(fmt.Sprintf(`qbittorrent:
  default:
    repository: registry.example.com/seedbox/qbittorrent
    tag: "5.3.0"
    digest: sha256:1111111111111111111111111111111111111111111111111111111111111111
sonarr:
  default:
    repository: registry.example.com/seedbox/sonarr
    tag: "5.0.0"
    digest: %s
radarr:
  default:
    repository: registry.example.com/seedbox/radarr
    tag: "%s"
    digest: %s
`, sonarrDigest, radarrTag, radarrDigest))
}

func TestMovingApps(t *testing.T) {
	const (
		digestOld = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
		digestNew = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	)
	// on is the values with every app enabled and sonarr's image as the case
	// needs it.
	on := func(sonarrImage map[string]any) map[string]any {
		return map[string]any{"apps": map[string]any{
			"qbittorrent": map[string]any{"enabled": true},
			"sonarr":      map[string]any{"enabled": true, "image": sonarrImage},
			"radarr":      map[string]any{"enabled": false},
		}}
	}
	defaultImage := map[string]any{"variant": "default"}
	old := release.Chart{Version: "0.4.0", Variants: variants(digestOld)}
	next := release.Chart{Version: "0.5.0", Variants: variants(digestNew)}
	same := release.Chart{Version: "0.5.1", Variants: variants(digestOld)}
	movedRepo := release.Chart{Version: "0.5.2", Variants: variantsRepo(digestOld, "registry.example.com/seedbox/sonarr-next")}
	// A variant the values select that the old release does not ship.
	noOldAlt := release.Chart{Version: "0.4.0", Variants: []byte(`sonarr:
  default:
    repository: registry.example.com/seedbox/sonarr
    digest: sha256:1111111111111111111111111111111111111111111111111111111111111111
`)}

	cases := []struct {
		name     string
		from     release.Chart
		to       release.Chart
		values   map[string]any
		holds    []snapshot.Hold
		moving   []string
		held     []string
		heldBack []string
		images   map[string]ImageChange
	}{
		{
			name: "no pin moves the app whose chart digest moved",
			from: old, to: next, values: on(defaultImage),
			moving: []string{"sonarr"},
			images: map[string]ImageChange{"sonarr": {
				Ran:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestOld},
				MovedTo: snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestNew},
			}},
		},
		{
			name: "a digest pin on the image the release ships holds nothing",
			from: old, to: next,
			values: on(map[string]any{"variant": "default", "digest": digestNew}),
		},
		{
			name: "a digest pin holds it",
			from: old, to: next,
			values: on(map[string]any{"variant": "default", "digest": digestOld}),
			held:   []string{"sonarr"},
		},
		{
			name: "a tag pin holds it",
			from: old, to: next,
			values: on(map[string]any{"variant": "default", "tag": "5.0.0"}),
			held:   []string{"sonarr"},
		},
		{
			name: "a pin does not hold an app whose repository moved",
			from: old, to: movedRepo,
			values: on(map[string]any{"variant": "default", "digest": digestOld}),
			moving: []string{"sonarr"},
		},
		{
			name: "a pin on an app the chart did not move is neither",
			from: old, to: same,
			values: on(map[string]any{"variant": "default", "digest": digestOld}),
		},
		{
			name: "a variant box cannot see on both sides still moves, pin or not",
			from: noOldAlt, to: next,
			values: on(map[string]any{"variant": "alt", "digest": digestOld}),
			moving: []string{"sonarr"},
		},
		{
			name: "a chart with no variants.yaml moves nothing",
			from: release.Chart{Version: "0.4.0"}, to: release.Chart{Version: "0.5.0"},
			values: on(defaultImage),
		},
		{
			// The release still pins the avoided image, so the app stays.
			name: "a rollback hold keeps the app until the release pins another",
			from: old, to: next, values: on(defaultImage),
			holds: []snapshot.Hold{{
				App:      "sonarr",
				At:       snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestOld},
				Avoiding: snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestNew},
				By:       snapshot.ByUpdate,
			}},
			heldBack: []string{"sonarr"},
		},
		{
			// The release pins another image, so the hold lapsed.
			name: "a rollback hold lapses when the release pins another image",
			from: old, to: next, values: on(defaultImage),
			holds: []snapshot.Hold{{
				App:      "sonarr",
				At:       snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestOld},
				Avoiding: snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "4.9.0", Digest: digestC},
				By:       snapshot.ByUpdate,
			}},
			moving: []string{"sonarr"},
			images: map[string]ImageChange{"sonarr": {
				Ran:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestOld},
				MovedTo: snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestNew},
			}},
		},
		{
			// A hand pin wins; the hold stands aside.
			name: "a values pin wins over a hold",
			from: old, to: next,
			values: on(map[string]any{"variant": "default", "digest": digestOld}),
			holds: []snapshot.Hold{{
				App:      "sonarr",
				At:       snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestC},
				Avoiding: snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0", Digest: digestNew},
				By:       snapshot.ByUpdate,
			}},
			held: []string{"sonarr"},
		},
		{
			// A tag-only pin still replaces the pod, so the step copies.
			name:   "a tag-only release that changes the tag moves the app",
			from:   release.Chart{Version: "0.4.0", Variants: variantsTagOnly("5.0.0")},
			to:     release.Chart{Version: "0.5.0", Variants: variantsTagOnly("5.0.1")},
			values: on(defaultImage),
			moving: []string{"sonarr"},
			images: map[string]ImageChange{"sonarr": {
				Ran:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0"},
				MovedTo: snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.1"},
			}},
		},
		{
			// The same tag on both sides: nothing moved.
			name:   "a tag-only release that keeps its tag moves nothing",
			from:   release.Chart{Version: "0.4.0", Variants: variantsTagOnly("5.0.0")},
			to:     release.Chart{Version: "0.5.0", Variants: variantsTagOnly("5.0.0")},
			values: on(defaultImage),
		},
		{
			// A tag-only hold lapses on the next tag.
			name:   "a hold on a tag-only image lapses when the release pins another tag",
			from:   release.Chart{Version: "0.4.0", Variants: variantsTagOnly("5.0.0")},
			to:     release.Chart{Version: "0.5.0", Variants: variantsTagOnly("5.0.1")},
			values: on(defaultImage),
			holds: []snapshot.Hold{{
				App:      "sonarr",
				At:       snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "4.9.0"},
				Avoiding: snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.0"},
				By:       snapshot.ByUpdate,
			}},
			moving: []string{"sonarr"},
			images: map[string]ImageChange{"sonarr": {
				Ran:     snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "4.9.0"},
				MovedTo: snapshot.ImageRef{Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0.1"},
			}},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			moving, held, heldBack, images, err := movingApps(tc.from, tc.to, nil, tc.values, tc.holds, nil)
			if err != nil {
				t.Fatalf("movingApps: %v", err)
			}
			if !reflect.DeepEqual(moving, tc.moving) {
				t.Fatalf("moving = %v, want %v", moving, tc.moving)
			}
			if !reflect.DeepEqual(held, tc.held) {
				t.Fatalf("held = %v, want %v", held, tc.held)
			}
			if !reflect.DeepEqual(heldBack, tc.heldBack) {
				t.Fatalf("heldBack = %v, want %v", heldBack, tc.heldBack)
			}
			for _, app := range moving {
				if _, ok := images[app]; !ok {
					t.Fatalf("images has no entry for moving app %s: %v", app, images)
				}
			}
			if tc.images != nil && !reflect.DeepEqual(images, tc.images) {
				t.Fatalf("images = %+v, want %+v", images, tc.images)
			}
		})
	}
}

// An update reads the k0s a host runs once, and a release's pin only where the path needs
// it: a chart move no k0s minor stands between reads the target's pin and nothing else.
func TestAnUpdatePathsK0sOneMinorAtATime(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.charts.publish("0.6.0", "0.4.0", "0.4.0", digestC)
	h.charts.publish("0.7.0", "0.4.0", "0.4.0", digestD)
	pins := map[string]string{
		"0.4.0": "v1.37.2+k0s.1",
		"0.5.0": "v1.37.3+k0s.0",
		"0.6.0": "v1.38.0+k0s.0",
		"0.7.0": "v1.39.0+k0s.0",
	}
	var read []string
	h.u.K0sRunning = func(context.Context) (string, error) { return "v1.37.2+k0s.1", nil }
	h.u.K0sPin = func(_ context.Context, version string) (string, error) {
		read = append(read, version)
		return pins[version], nil
	}
	res, err := h.run(t, true)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	want := []Step{{From: "0.4.0", To: "0.6.0"}, {From: "0.6.0", To: "0.7.0"}}
	var got []Step
	for _, step := range res.Steps {
		got = append(got, step.Step)
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("steps = %+v, want %+v", got, want)
	}
	for _, version := range read {
		if version == "0.4.0" || version == "0.5.0" {
			t.Errorf("the path read %s's pin, which is not on it: reads %v", version, read)
		}
	}
}

// A box whose cluster is not box's reads no k0s of its own, and no release's pin: there is
// nothing to clamp.
func TestAnUpdateOfAKindBoxReadsNoK0sPins(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.u.K0sRunning = func(context.Context) (string, error) { return "", nil }
	h.u.K0sPin = func(context.Context, string) (string, error) {
		t.Error("a box whose cluster is not box's read a release's k0s pin")
		return "", nil
	}
	if _, err := h.run(t, true); err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
}
