package update

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/snapshot"
)

func editValues(t *testing.T, before, after string, target playbackChartOpts) *playbackHarness {
	t.Helper()
	p := newPlaybackHarness(t, []string{"sonarr"}, "")
	p.u.PlaybackHold = 0
	write := func(image string) {
		t.Helper()
		if err := os.WriteFile(p.values, []byte("apps:\n  sonarr:\n    enabled: true\n"+image), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(before)
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", target)
	write(after)
	return p
}

func digestPin(digest string) string { return "    image:\n      digest: " + digest + "\n" }

func TestAValuesEditThatChangesAnImageIsCopiedFirst(t *testing.T) {
	chartMoves := playbackChartOpts{digests: map[string]string{"sonarr": digestC}}
	cases := []struct {
		name          string
		before, after string
		target        playbackChartOpts
		ran, movedTo  string
	}{
		{"a digest pin is edited", digestPin(digestA), digestPin(digestB), playbackChartOpts{}, digestA, digestB},
		{"a digest pin is edited and the chart's image changes", digestPin(digestA), digestPin(digestB), chartMoves, digestA, digestB},
		{"a pin is added", "", digestPin(digestB), playbackChartOpts{}, digestA, digestB},
		{"a pin is removed", digestPin(digestB), "", playbackChartOpts{}, digestB, digestA},
		{"a pin is removed and the chart's image changes", digestPin(digestB), "", chartMoves, digestB, digestC},
		{"a pin stays", digestPin(digestB), digestPin(digestB), chartMoves, "", ""},
		{"the chart takes the pinned image and the pin is removed", digestPin(digestC), "", chartMoves, "", ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := editValues(t, tc.before, tc.after, tc.target)
			res, err := p.manual(t)
			if err != nil {
				t.Fatalf("%v\n%s", err, p.out)
			}
			change := res.Steps[0].Images["sonarr"]
			if change.Ran.Digest != tc.ran || change.MovedTo.Digest != tc.movedTo {
				t.Fatalf("ran %q, moved to %q; want %q to %q", change.Ran.Digest, change.MovedTo.Digest, tc.ran, tc.movedTo)
			}
			if copied := len(p.snaps.takes) == 1; copied != (tc.ran != "") {
				t.Fatalf("copies = %+v, want one only when the image changes\n%s", p.snaps.takes, p.out)
			}
		})
	}
}

func TestAPinnedAppThatCrashesIsLeftForItsOwner(t *testing.T) {
	p := editValues(t, digestPin(digestA), digestPin(digestB), playbackChartOpts{})
	p.cluster.exiting = []Exiting{{App: "sonarr", Restarts: 3}}
	p.cluster.notReady = []string{"sonarr"}
	if _, err := p.manual(t); err == nil {
		t.Fatalf("a crashing app passed the update:\n%s", p.out)
	}
	if len(p.snaps.takes) != 1 || len(p.snaps.restores) != 0 || len(p.holds.holds) != 0 {
		t.Fatalf("copies = %+v, restores = %+v, holds = %+v: a hold can't apply to a pinned app, so its copy is kept and nothing is put back",
			p.snaps.takes, p.snaps.restores, p.holds.holds)
	}
	if want := "sudo box rollback sonarr --pin"; !strings.Contains(p.out.String(), want) {
		t.Fatalf("want %q:\n%s", want, p.out)
	}
	if p.state.state.LastStep == nil || p.state.state.LastStep.Outcome != OutcomeFailed {
		t.Fatalf("last step = %+v, want failed", p.state.state.LastStep)
	}
	p.install(t, "0.5.0")
	p.out.Reset()
	if _, err := p.u.Run(context.Background(), Options{
		Apply: release.Options{GrantPath: p.grant, ValuesPath: p.values, ChartRepo: "example.invalid"}, Retry: true,
	}); err != nil {
		t.Fatal(err)
	}
	if want := "sudo box rollback sonarr --pin"; !strings.Contains(p.out.String(), want) {
		t.Fatalf("--retry: want %q:\n%s", want, p.out)
	}
}

func TestAnUnpinnedAppIsStillPutBack(t *testing.T) {
	p := editValues(t, digestPin(digestB), "", playbackChartOpts{})
	p.cluster.exiting = []Exiting{{App: "sonarr", Restarts: 3}}
	p.cluster.exitingUntil = 1
	if _, err := p.manual(t); err != nil {
		t.Fatalf("%v\n%s", err, p.out)
	}
	if len(p.holds.holds) != 1 || p.holds.holds[0].At.Digest != digestB {
		t.Fatalf("holds = %+v, want sonarr on the pinned image it ran", p.holds.holds)
	}
}

func TestATagPinIsComparedWithTheImageTheAppRuns(t *testing.T) {
	repo := "registry.example.com/seedbox/sonarr"
	cases := []struct {
		name          string
		before, after string
		record        snapshot.Pin
		ran           string
	}{
		{"a tag pin is added over an old record", "", "    image:\n      tag: \"9.0\"\n",
			snapshot.Pin{App: "sonarr", Repository: repo, Tag: "9.0", Digest: digestB}, digestA},
		{"a tag pin is edited", "    image:\n      tag: \"8.0\"\n", "    image:\n      tag: \"9.0\"\n",
			snapshot.Pin{App: "sonarr", Repository: repo, Tag: "8.0", Digest: digestC}, digestC},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := editValues(t, tc.before, tc.after, playbackChartOpts{})
			p.u.PinStore = &fakePins{pins: []snapshot.Pin{tc.record}}
			p.u.Pins = &fakeResolver{answers: map[string]string{repo + ":9.0": digestB, repo + ":8.0": digestC}}
			res, err := p.manual(t)
			if err != nil {
				t.Fatalf("%v\n%s", err, p.out)
			}
			change := res.Steps[0].Images["sonarr"]
			if change.Ran.Digest != tc.ran || change.MovedTo.Digest != digestB || len(p.snaps.takes) != 1 {
				t.Fatalf("change = %+v, copies = %+v; want a copy from %s", change, p.snaps.takes, tc.ran)
			}
		})
	}
}

func TestALaterStepIsComparedWithWhatTheLastOneLeft(t *testing.T) {
	repo := "registry.example.com/seedbox/sonarr"
	for _, tc := range []struct {
		name, resolved string
		moving         [2]int
	}{
		{"the tag is the image that runs", digestA, [2]int{0, 0}},
		{"the tag is another image", digestB, [2]int{1, 0}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			p := editValues(t, "", "    image:\n      tag: \"9.0\"\n", playbackChartOpts{})
			p.publish(t, "0.6.0", playbackChartOpts{upgradeFrom: "0.5.0", digests: map[string]string{"sonarr": digestC}})
			p.u.PinStore = &fakePins{}
			p.u.Pins = &fakeResolver{answers: map[string]string{repo + ":9.0": tc.resolved}}
			res, err := p.manual(t)
			if err != nil {
				t.Fatalf("%v\n%s", err, p.out)
			}
			if len(res.Steps) != 2 || len(res.Steps[0].Moving) != tc.moving[0] || len(res.Steps[1].Moving) != tc.moving[1] {
				t.Fatalf("steps = %+v, want %v apps moving in each", res.Steps, tc.moving)
			}
			if len(p.snaps.takes) != tc.moving[0] {
				t.Fatalf("copies = %+v\n%s", p.snaps.takes, p.out)
			}
		})
	}
}

func TestAnAppFromAnotherRepositoryIsNotPutBack(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestA)
	h.rel.state.Values = map[string]any{"apps": map[string]any{"sonarr": map[string]any{"enabled": true}}}
	h.values = variantValues(t, "alt")
	h.cluster.exiting = []Exiting{{App: "sonarr", Restarts: 3}}
	h.cluster.notReady = []string{"sonarr"}
	res, err := h.run(t, false)
	if err == nil {
		t.Fatalf("a crashing app passed the update:\n%s", h.out)
	}
	change := res.Steps[0].Images["sonarr"]
	if change.Ran.Digest != digestA || change.MovedTo.Repository != "registry.example.com/seedbox/sonarr-alt" || len(h.snaps.takes) != 1 {
		t.Fatalf("change = %+v, copies = %+v, want one copy of the old variant", change, h.snaps.takes)
	}
	if len(h.snaps.restores) != 0 || len(h.holds.holds) != 0 {
		t.Fatalf("restores = %+v, holds = %+v: a hold can't name another repository", h.snaps.restores, h.holds.holds)
	}
}
