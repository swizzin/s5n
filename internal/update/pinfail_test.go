package update

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"slices"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/pin"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/snapshot"
)

const (
	sonarrImage = "registry.example.com/seedbox/sonarr"
	radarrImage = "registry.example.com/seedbox/radarr"
)

func twoPins(t *testing.T) (*harness, *fakeResolver, *fakePins) {
	t.Helper()
	h, resolver, store := failedPinHarness(t, digestA)
	const app = ":\n    enabled: true\n    image:\n      tag: \"5.0\"\n"
	if err := os.WriteFile(h.values, []byte("wiring:\n  timeoutSeconds: 300\napps:\n  sonarr"+app+"  radarr"+app), 0o600); err != nil {
		t.Fatal(err)
	}
	h.grant = "testdata/grant-radarr.yaml"
	resolver.answers[radarrImage+":5.0"] = digestB
	h.runs("radarr", snapshot.ImageRef{Repository: radarrImage, Tag: "5.0", Digest: digestA})
	store.pins = append(store.pins, snapshot.Pin{App: "radarr", Repository: radarrImage, Tag: "5.0", Digest: digestA, Chart: "0.4.0", Resolved: h.now})
	return h, resolver, store
}

func (h *harness) movesOnFail(app, repository, digest string) {
	h.app.onFail = func() {
		ref := snapshot.ImageRef{Repository: repository, Tag: "5.0", Digest: digest}
		h.runs(app, ref)
	}
}

func (h *harness) runs(app string, images ...snapshot.ImageRef) {
	running := maps.Clone(h.cluster.running)
	if running == nil {
		running = map[string]Running{}
	}
	run := Running{Images: map[string]snapshot.ImageRef{}}
	for i, image := range images {
		run.Images[fmt.Sprintf("%s-%d", app, i)] = image
	}
	running[app] = run
	h.cluster.running = running
}

func (h *harness) wakes(t *testing.T, n int) {
	t.Helper()
	for range n {
		if _, err := h.wake(t); err != nil {
			t.Logf("wake: %v", err)
		}
	}
}

func (h *harness) wantHeld(t *testing.T, want ...string) {
	t.Helper()
	if got := HeldPins(h.state.state.PinsFailed); !slices.Equal(got, want) {
		t.Fatalf("held = %v, want %v (%+v)", got, want, h.state.state.PinsFailed)
	}
}

func TestAFailedLookupKeepsAHold(t *testing.T) {
	h, resolver, _ := failedPinHarness(t, digestA)
	h.wakes(t, 1)
	resolver.err = errors.New("429 too many requests")
	h.wakes(t, 1)
	resolver.err = nil
	h.wakes(t, 1)
	h.wantHeld(t, "sonarr")
	if len(h.snaps.takes) != 1 {
		t.Errorf("copied %d times, want once", len(h.snaps.takes))
	}
}

func TestOnlyAnAppStillOnItsOldImageIsHeld(t *testing.T) {
	h, _, _ := twoPins(t)
	h.movesOnFail("sonarr", sonarrImage, digestB)
	h.wakes(t, 4)
	h.wantHeld(t, "radarr")
	if len(h.snaps.takes) != 1 {
		t.Errorf("copied %d times, want once", len(h.snaps.takes))
	}
}

func TestALaterFailureKeepsAnEarlierHold(t *testing.T) {
	h, resolver, _ := twoPins(t)
	resolver.answers[radarrImage+":5.0"] = digestA
	h.wakes(t, 1)
	h.wantHeld(t, "sonarr")
	resolver.answers[radarrImage+":5.0"] = digestC
	h.movesOnFail("radarr", radarrImage, digestC)
	h.wakes(t, 1)
	h.wantHeld(t, "sonarr")
}

func TestAPinThatFailedBesideAnotherIsTriedAgainOnceThatOneUpdates(t *testing.T) {
	h, resolver, store := twoPins(t)
	h.wakes(t, 1)
	h.wantHeld(t, "radarr", "sonarr")
	resolver.answers[radarrImage+":5.0"] = digestC
	delete(h.app.errFor, "0.4.0")
	h.wakes(t, 1)
	h.wantHeld(t)
	if at, _ := snapshot.PinFor(store.pins, "sonarr"); at.Digest != digestA {
		t.Fatalf("sonarr moved in radarr's step: %+v", at)
	}
	h.app.errFor["0.4.0"] = errors.New("admission denied the pod")
	h.wakes(t, 3)
	h.wantHeld(t, "sonarr")
	if len(h.snaps.takes) != 3 {
		t.Errorf("%d copies, want one for each of the three tries", len(h.snaps.takes))
	}
}

func (h *harness) newReleaseBesideAHold(t *testing.T) []release.Options {
	t.Helper()
	h.wakes(t, 1)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestA)
	applies := len(h.app.calls)
	res, err := h.wake(t)
	if err != nil || res.Target != "0.5.0" || len(h.app.calls) == applies {
		t.Fatalf("target %s, err %v\n%s", res.Target, err, h.out)
	}
	h.wantHeld(t, "sonarr")
	return h.app.calls[applies:]
}

func wantRendered(t *testing.T, calls []release.Options, tag, digest string) {
	t.Helper()
	if len(calls) == 0 {
		t.Fatal("nothing was applied")
	}
	for _, call := range calls {
		overlay, err := call.Holds(t.Context(), nil, release.Chart{}, map[string]any{})
		if err != nil {
			t.Fatal(err)
		}
		if gotTag, got := pinOf(overlay, "sonarr"); gotTag != tag || got != digest {
			t.Fatalf("rendered %s@%s, want %s@%s, the image sonarr runs", gotTag, got, tag, digest)
		}
		if _, tagged := call.PinDigests["sonarr"]; tagged {
			t.Fatalf("rendered %v, want no digest for the held tag", call.PinDigests)
		}
	}
}

func TestANewReleaseKeepsAHeldAppOnTheImageItRuns(t *testing.T) {
	recorded, _, _ := failedPinHarness(t, digestA)
	wantRendered(t, recorded.newReleaseBesideAHold(t), "5.0", digestA)
	never, _, _ := failedPinHarness(t, "")
	wantRendered(t, never.newReleaseBesideAHold(t), "5.0.0", digestC)
}

func TestAHeldAppBetweenTwoRebuildsStaysThere(t *testing.T) {
	h, _, _ := failedPinHarness(t, digestA)
	h.runs("sonarr", snapshot.ImageRef{Repository: sonarrImage, Tag: "5.0", Digest: digestC})
	wantRendered(t, h.newReleaseBesideAHold(t), "5.0", digestC)
}

func TestAnAppOnTheFailedImageIsUpdatedAgain(t *testing.T) {
	failed := snapshot.ImageRef{Repository: sonarrImage, Tag: "5.0", Digest: digestB}
	for name, images := range map[string][]snapshot.ImageRef{
		"every instance": {failed},
		"one of two":     {failed, {Repository: sonarrImage, Tag: "5.0", Digest: digestA}},
	} {
		t.Run(name, func(t *testing.T) {
			h, _, store := failedPinHarness(t, digestA)
			h.wakes(t, 1)
			h.runs("sonarr", images...)
			delete(h.app.errFor, "0.4.0")
			h.wakes(t, 1)
			h.wantHeld(t)
			if store.pins[0].Digest != digestB || len(h.snaps.takes) != 1 {
				t.Fatalf("pins %+v, %d copies, want the new digest and the first copy only", store.pins, len(h.snaps.takes))
			}
		})
	}
}

func TestAHoldIsLiftedBeforeTheAppMoves(t *testing.T) {
	for name, fault := range map[string]func(*harness){
		"the health gate fails": func(h *harness) { h.cluster.healthy = false },
		"box is killed":         func(h *harness) { h.cluster.healthErr = context.Canceled },
	} {
		t.Run(name, func(t *testing.T) {
			h, _, _ := failedPinHarness(t, digestA)
			h.u.HealthWait, h.u.Poll = time.Millisecond, time.Millisecond
			h.wakes(t, 1)
			h.wantHeld(t, "sonarr")
			delete(h.app.errFor, "0.4.0")
			fault(h)
			if _, err := h.run(t, false); err == nil {
				t.Fatalf("the update passed:\n%s", h.out)
			}
			h.wantHeld(t)
			h.cluster.healthy, h.cluster.healthErr = true, nil
			h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestC)
			applies := len(h.app.calls)
			h.wakes(t, 1)
			if len(h.app.calls) == applies {
				t.Fatal("the timer applied nothing")
			}
			for _, call := range h.app.calls[applies:] {
				if call.PinDigests["sonarr"] != digestB {
					t.Fatalf("rendered %v over a config the new image may have changed", call.PinDigests)
				}
			}
		})
	}
}

func TestAHoldThatEndsIsRetriedInTheSameRun(t *testing.T) {
	h, _, store := twoPins(t)
	h.wakes(t, 1)
	h.wantHeld(t, "radarr", "sonarr")
	store.pins[1].Digest = digestB
	delete(h.app.errFor, "0.4.0")
	res, err := h.wake(t)
	if err != nil || res.Current || len(res.pinsWait) != 0 || store.pins[0].Digest != digestB {
		t.Fatalf("current %v, waiting %v, err %v, pins %+v", res.Current, res.pinsWait, err, store.pins)
	}
	h.wantHeld(t)
}

func TestRetryTriesAHeldPin(t *testing.T) {
	h, _, store := failedPinHarness(t, digestA)
	h.wakes(t, 1)
	delete(h.app.errFor, "0.4.0")
	res, err := h.retry(t)
	if err != nil || res.NothingHeld || store.pins[0].Digest != digestB {
		t.Fatalf("nothing held %v, err %v, pins %+v", res.NothingHeld, err, store.pins)
	}
	h.wantHeld(t)
}

type pinAnswer struct {
	app, recorded, digest string
	resolved              bool
}

func pinAnswers(in []pinAnswer) []pin.Answer {
	out := make([]pin.Answer, 0, len(in))
	for _, a := range in {
		out = append(out, pin.Answer{Tagged: pin.Tagged{App: a.app, Tag: "5.0", Recorded: a.recorded}, Digest: a.digest, Resolved: a.resolved})
	}
	return out
}

func TestStillFailed(t *testing.T) {
	answer := func(app, recorded, digest string) pinAnswer { return pinAnswer{app, recorded, digest, true} }
	failure := PinFailure{Held: map[string]string{"sonarr": digestB, "radarr": digestB}}
	for name, tc := range map[string]struct {
		answers []pinAnswer
		held    []string
	}{
		"nothing changed":        {[]pinAnswer{answer("sonarr", digestA, digestB), answer("radarr", digestA, digestB)}, []string{"radarr", "sonarr"}},
		"one was rebuilt":        {[]pinAnswer{answer("sonarr", digestA, digestB), answer("radarr", digestA, digestC)}, []string{"sonarr"}},
		"the tag went back":      {[]pinAnswer{answer("sonarr", digestA, digestA), answer("radarr", digestA, digestB)}, []string{"radarr"}},
		"one was unpinned":       {[]pinAnswer{answer("sonarr", digestA, digestB)}, nil},
		"one updated since":      {[]pinAnswer{answer("sonarr", digestB, digestB), answer("radarr", digestA, digestB)}, nil},
		"the registry is silent": {[]pinAnswer{{"sonarr", digestA, digestA, false}, {"radarr", digestA, digestA, false}}, []string{"radarr", "sonarr"}},
	} {
		if got := HeldPins(stillFailed([]PinFailure{failure}, pinAnswers(tc.answers))); !slices.Equal(got, tc.held) {
			t.Errorf("%s: held %v, want %v", name, got, tc.held)
		}
	}
	if !maps.Equal(failure.Held, map[string]string{"sonarr": digestB, "radarr": digestB}) {
		t.Error("the record it was given changed")
	}
}
