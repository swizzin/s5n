package update

import (
	"os"
	"reflect"
	"regexp"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/snapshot"
)

func TestThePlanCountsTheAppsAnUpdateOnlyRestarts(t *testing.T) {
	cases := []struct {
		name       string
		opts       playbackChartOpts
		restarting []string
		heading    string
	}{
		{"an image moves and the prep image changes",
			playbackChartOpts{tags: map[string]string{"sonarr": "2.0.0"}, digests: map[string]string{"sonarr": digestB}, initImage: "registry.example.com/prep:two"},
			[]string{"emby", "jellyfin", "plex"}, "sonarr will update · 3 more apps will restart"},
		{"only the prep image changes",
			playbackChartOpts{initImage: "registry.example.com/prep:two"},
			[]string{"emby", "jellyfin", "plex", "sonarr"}, "4 apps will restart"},
		{"one app's settings change",
			playbackChartOpts{initImage: "registry.example.com/prep:one", appMarker: map[string]string{"plex": "changed"}},
			[]string{"plex"}, "1 app will restart"},
		{"nothing in a pod changes",
			playbackChartOpts{initImage: "registry.example.com/prep:one"}, nil, "no app will update"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p := newPlaybackHarness(t, []string{"emby", "jellyfin", "plex", "sonarr"}, "")
			p.u.PlaybackHold = 0
			p.publish(t, "0.4.0", playbackChartOpts{initImage: "registry.example.com/prep:one"})
			p.install(t, "0.4.0")
			p.publish(t, "0.5.0", tc.opts)
			res, err := p.check(t)
			if err != nil {
				t.Fatal(err)
			}
			if len(res.Steps) != 1 || !reflect.DeepEqual(res.Steps[0].Restarting, tc.restarting) {
				t.Fatalf("steps = %+v, want %v restarting", res.Steps, tc.restarting)
			}
			if want := "playback 0.4.0 → 0.5.0 · 1 step · " + tc.heading + "\n"; !strings.HasPrefix(p.out.String(), want) {
				t.Fatalf("plan:\n%s\nwant %q first", p.out, want)
			}
		})
	}
}

func TestThePlanCountsAcrossStepsOnce(t *testing.T) {
	steps := []StepPlan{
		{Restarting: []string{"plex", "sonarr"}},
		{Moving: []string{"sonarr"}, Restarting: []string{"plex"}},
	}
	if got := restartingApps(steps); !reflect.DeepEqual(got, []string{"plex"}) {
		t.Fatalf("restarting = %v, want plex only: sonarr is named as updating", got)
	}
}

func TestAHeldAppIsNotCountedAsRestarting(t *testing.T) {
	p := heldPlex(t)
	res, err := p.check(t)
	if err != nil {
		t.Fatal(err)
	}
	for _, step := range res.Steps {
		if containsApp(step.Restarting, "plex") {
			t.Fatalf("steps = %+v: plex keeps its image while someone plays", res.Steps)
		}
	}
}

func TestThePlanSaysWhenItCannotTellWhatRestarts(t *testing.T) {
	p := newPlaybackHarness(t, []string{"sonarr"}, "")
	p.u.PlaybackHold = 0
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{template: `{{ fail "no" }}`})
	if _, err := p.check(t); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.out.String(), "box can't tell which other apps will restart") {
		t.Fatalf("plan:\n%s", p.out)
	}
}

func TestThePlanSpeaksInTheFuture(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)
	h.charts.publish("0.6.0", "0.4.0", "0.5.0", digestA)
	if _, err := h.run(t, true); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(h.out.String(), "2 steps") {
		t.Fatalf("want a plan with a row per step:\n%s", h.out)
	}
	if found := regexp.MustCompile(`\b(moves?|moved|updates|restarts)\b`).FindString(h.out.String()); found != "" {
		t.Fatalf("the plan says %q; say what will happen:\n%s", found, h.out)
	}
}

func TestAnInstanceComingOrGoingRestartsNoOther(t *testing.T) {
	one := map[string]string{"sonarr": "a"}
	two := map[string]string{"sonarr": "a", "sonarr-4k": "b"}
	if replacesPod(one, two) || replacesPod(two, one) {
		t.Fatal("sonarr's own pod is the same on both sides")
	}
	if !replacesPod(two, map[string]string{"sonarr": "changed"}) {
		t.Fatal("sonarr's own pod changed")
	}
}

func TestAnOldHoldOnAPinnedAppRestartsNothing(t *testing.T) {
	p := newPlaybackHarness(t, []string{"plex"}, "")
	values := "apps:\n  plex:\n    enabled: true\n    image:\n      digest: " + digestB + "\n"
	if err := os.WriteFile(p.values, []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.publish(t, "0.5.0", playbackChartOpts{})
	p.holds.holds = []snapshot.Hold{{
		App:      "plex",
		At:       snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "0.9.0", Digest: digestA},
		Avoiding: snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: digestC},
	}}
	p.doer.respond = playbackJSON(`{"MediaContainer":{"Metadata":[{"Player":{"state":"playing"}}]}}`)
	res, err := p.timer(t)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Steps) != 1 || len(res.Steps[0].Restarting) != 0 || len(p.state.state.Playback) != 0 {
		t.Fatalf("steps = %+v, playback = %+v: plex already runs its pin, so nothing waits for its stream", res.Steps, p.state.state.Playback)
	}
}
