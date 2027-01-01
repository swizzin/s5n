package update

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/snapshot"
)

// answerChanged runs a box already on 0.4.0 with the AppArmor answer changed.
func (h *harness) answerChanged(t *testing.T, check bool, changed bool) (Result, error) {
	t.Helper()
	return h.u.Run(t.Context(), Options{
		Apply:              release.Options{GrantPath: h.grant, ValuesPath: h.values},
		Check:              check,
		GrantAnswerChanged: changed,
	})
}

// A changed grant answer re-applies the release the box is already on, even when
// no image moves, so the apps roll onto the new values.
func TestAChangedGrantAnswerReappliesACurrentBox(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)

	res, err := h.answerChanged(t, false, true)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if res.Current {
		t.Fatalf("a box whose grant answer changed was called current:\n%s", h.out)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.4.0" || res.Steps[0].To != "0.4.0" {
		t.Fatalf("steps = %+v, want one step on the same release", res.Steps)
	}
	if len(res.Steps[0].Moving) != 0 {
		t.Fatalf("moving = %v, want no image move for a grant answer change", res.Steps[0].Moving)
	}
	if !strings.Contains(h.out.String(), "s5n 0.4.0 · 1 step · no app will update") {
		t.Fatalf("the plan does not name the same-release step:\n%s", h.out)
	}
	if h.confirm.asks != 1 {
		t.Fatalf("confirm asked %d times, want once", h.confirm.asks)
	}
	if len(h.app.calls) != 2 {
		t.Fatalf("applies = %d, want the step's apply and its hooks apply", len(h.app.calls))
	}
	for i, call := range h.app.calls {
		if call.ChartVersion != "0.4.0" {
			t.Fatalf("apply %d installed %q, want the current release 0.4.0", i, call.ChartVersion)
		}
	}
	if !h.app.calls[0].SkipHooks || h.app.calls[1].SkipHooks {
		t.Fatalf("apply hooks = %v, %v; want the step then hooks", h.app.calls[0].SkipHooks, h.app.calls[1].SkipHooks)
	}
	if len(h.scales()) != 0 || len(h.snaps.takes) != 0 {
		t.Fatalf("a grant answer change moved images: scales=%v snapshots=%d", h.scales(), len(h.snaps.takes))
	}
	if len(res.Taken) != 1 || res.Taken[0].From != "0.4.0" || res.Taken[0].To != "0.4.0" {
		t.Fatalf("taken = %+v, want the same-release step", res.Taken)
	}
}

// A failed release recorded as held on the current version does not stop the
// same-release apply a changed grant answer asks for.
func TestAChangedGrantAnswerReappliesACurrentFailedRelease(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.rel.state.Status = "failed"
	h.state.state.Failed = []string{"0.4.0"}

	res, err := h.answerChanged(t, false, true)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.4.0" || res.Steps[0].To != "0.4.0" {
		t.Fatalf("steps = %+v, want one same-release step", res.Steps)
	}
	if len(h.app.calls) == 0 || h.app.calls[0].ChartVersion != "0.4.0" {
		t.Fatalf("applies = %+v, want the current release reapplied", h.app.calls)
	}
}

// A retry with nothing held still re-applies a current box whose AppArmor answer
// changed.
func TestARetryWithAChangedGrantAnswerReappliesACurrentBox(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)

	res, err := h.u.Run(t.Context(), Options{
		Apply:              release.Options{GrantPath: h.grant, ValuesPath: h.values},
		Retry:              true,
		GrantAnswerChanged: true,
	})
	if err != nil {
		t.Fatalf("update --retry: %v\n%s", err, h.out)
	}
	if res.NothingHeld {
		t.Fatalf("retry stopped at nothing held:\n%s", h.out)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.4.0" || res.Steps[0].To != "0.4.0" {
		t.Fatalf("steps = %+v, want one same-release step", res.Steps)
	}
	if len(h.app.calls) == 0 || h.app.calls[0].ChartVersion != "0.4.0" {
		t.Fatalf("applies = %+v, want the current release reapplied", h.app.calls)
	}
}

// An unchanged grant answer leaves a current box current: no apply, no question.
func TestAnUnchangedGrantAnswerLeavesACurrentBoxCurrent(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)

	res, err := h.answerChanged(t, false, false)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if !res.Current || len(res.Steps) != 0 {
		t.Fatalf("result = %+v, want current", res)
	}
	if len(h.app.calls) != 0 || h.confirm.asks != 0 || len(h.scales()) != 0 {
		t.Fatalf("a current box wrote: applies=%d asks=%d scales=%v", len(h.app.calls), h.confirm.asks, h.scales())
	}
	if !strings.HasPrefix(h.out.String(), "· s5n 0.4.0 is current") {
		t.Fatalf("first line does not answer:\n%s", h.out)
	}
}

// A newer chart keeps its normal release-to-release step; the changed answer does
// not add a separate same-version step.
func TestAChangedGrantAnswerWithANewerChartTakesTheNormalStep(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)
	h.charts.publish("0.5.0", "0.4.0", "0.4.0", digestB)

	res, err := h.answerChanged(t, false, true)
	if err != nil {
		t.Fatalf("update: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.4.0" || res.Steps[0].To != "0.5.0" {
		t.Fatalf("steps = %+v, want the normal 0.4.0 -> 0.5.0 step", res.Steps)
	}
	if len(res.Steps[0].Moving) != 1 || res.Steps[0].Moving[0] != "sonarr" {
		t.Fatalf("moving = %v, want sonarr", res.Steps[0].Moving)
	}
	if len(h.app.calls) == 0 || h.app.calls[0].ChartVersion != "0.5.0" {
		t.Fatalf("applies = %+v, want the 0.5.0 step applied", h.app.calls)
	}
	if !strings.Contains(h.out.String(), "s5n 0.4.0 → 0.5.0 · 1 step · sonarr will update") {
		t.Fatalf("the plan is not the normal release move:\n%s", h.out)
	}
}

// --check plans the same-version step but writes and applies nothing.
func TestACheckWithAChangedGrantAnswerAppliesNothing(t *testing.T) {
	h := newHarness(t)
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestA)

	res, err := h.answerChanged(t, true, true)
	if err != nil {
		t.Fatalf("update --check: %v\n%s", err, h.out)
	}
	if len(res.Steps) != 1 || res.Steps[0].From != "0.4.0" || res.Steps[0].To != "0.4.0" {
		t.Fatalf("steps = %+v, want the planned same-release step", res.Steps)
	}
	if len(h.app.calls) != 0 || h.confirm.asks != 0 || len(h.scales()) != 0 || len(h.snaps.takes) != 0 {
		t.Fatalf("--check wrote: applies=%d asks=%d scales=%v snapshots=%d", len(h.app.calls), h.confirm.asks, h.scales(), len(h.snaps.takes))
	}
	if !strings.Contains(h.out.String(), "--check: nothing changed") {
		t.Fatalf("the check output does not say nothing was written:\n%s", h.out)
	}
}

func TestAnUnappliedGrantAnswerIsStillPending(t *testing.T) {
	broken := errors.New("not today")
	for name, tc := range map[string]struct {
		timer   bool
		playing bool
		breaks  func(*playbackHarness)
	}{
		"declined":         {},
		"waiting":          {playing: true},
		"timer held":       {timer: true, playing: true},
		"registry down":    {timer: true, breaks: func(p *playbackHarness) { p.harness.charts.err = broken }},
		"platform failed":  {timer: true, breaks: func(p *playbackHarness) { p.u.Converge = func(context.Context, Step) error { return broken } }},
		"the apply failed": {timer: true, breaks: func(p *playbackHarness) { p.app.errFor["0.4.0"] = broken }},
	} {
		t.Run(name, func(t *testing.T) {
			p := newPlaybackHarness(t, []string{"plex", "sonarr"}, "")
			p.publish(t, "0.4.0", playbackChartOpts{})
			p.install(t, "0.4.0")
			sb, err := seedbox.Load(p.grant, p.values)
			if err != nil {
				t.Fatal(err)
			}
			if err := sb.SetGrant("global.appArmor", true); err != nil {
				t.Fatal(err)
			}
			p.confirm.answer = false
			p.doer.respond = playbackJSON(nobodyPlaying)
			if tc.playing {
				p.doer.respond = playbackJSON(someonePlaying)
				p.publish(t, "0.5.0", playbackChartOpts{appMarker: map[string]string{"plex": "changed"}})
			}
			if tc.breaks != nil {
				tc.breaks(p)
			}
			opts := Options{
				Apply:              release.Options{GrantPath: p.grant, ValuesPath: p.values, ChartRepo: "example.invalid"},
				Timer:              tc.timer,
				GrantAnswerChanged: true,
			}
			_, _ = p.u.Run(t.Context(), opts)

			p.harness.charts.err, p.app.errFor, p.u.Converge = nil, map[string]error{}, nil
			p.doer.respond = playbackJSON(nobodyPlaying)
			p.harness.charts.releases = p.harness.charts.releases[:1]
			before := len(p.app.calls)
			opts.Timer, opts.GrantAnswerChanged = false, false
			p.confirm.answer = true
			res, err := p.u.Run(t.Context(), opts)
			if err != nil {
				t.Fatalf("next run: %v\n%s", err, p.out)
			}
			if len(p.app.calls) == before {
				t.Fatalf("the next run applied nothing (current %v): the AppArmor answer is lost\n%s", res.Current, p.out)
			}
		})
	}
}

func TestTheTimerTriesAFailedAppArmorChangeOncePerRelease(t *testing.T) {
	p := newPlaybackHarness(t, []string{"sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	sb, err := seedbox.Load(p.grant, p.values)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.SetGrant("global.appArmor", true); err != nil {
		t.Fatal(err)
	}
	var notices []Notice
	p.u.Notify = func(_ context.Context, n Notice) { notices = append(notices, n) }
	broken := errors.New("the API server did not answer")
	p.app.errFor["0.4.0"] = broken
	if _, err := p.timer(t); err == nil {
		t.Fatal("the failing apply passed")
	}
	tried := len(p.app.calls)

	for range 3 {
		p.out.Reset()
		res, err := p.timer(t)
		if err != nil || !res.Current {
			t.Fatalf("current %v, err %v; want a quiet check", res.Current, err)
		}
		if !strings.Contains(p.out.String(), "failed on 0.4.0 · will retry next release") {
			t.Fatalf("the pending change is not shown:\n%s", p.out)
		}
	}
	if len(p.app.calls) != tried || len(notices) != 1 || notices[0].Event != EventStopped {
		t.Fatalf("applies %d, notices %+v; want one try and its notice", len(p.app.calls), notices)
	}

	if _, err := p.manual(t); err == nil || len(p.app.calls) == tried {
		t.Fatalf("applies %d, err %v; want a manual run to try again", len(p.app.calls)-tried, err)
	}
	tried = len(p.app.calls)
	if _, err := p.timer(t); err != nil || len(p.app.calls) != tried {
		t.Fatalf("applies %d, err %v; want the timer to leave it alone after the manual run failed", len(p.app.calls)-tried, err)
	}

	p.publish(t, "0.5.0", playbackChartOpts{})
	if _, err := p.timer(t); err != nil {
		t.Fatalf("0.5.0: %v\n%s", err, p.out)
	}
	if p.app.calls[len(p.app.calls)-1].ChartVersion != "0.5.0" || p.state.state.AppArmorFailed != "" {
		t.Fatalf("state %+v; want 0.5.0 installed and the failure cleared", p.state.state)
	}
}

func TestAnAppArmorChangeNotYetTriedOnAFailedReleaseIsTried(t *testing.T) {
	p := newPlaybackHarness(t, []string{"sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	p.state.state.Failed = []string{"0.4.0"}
	sb, err := seedbox.Load(p.grant, p.values)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.SetGrant("global.appArmor", true); err != nil {
		t.Fatal(err)
	}
	if _, err := p.timer(t); err != nil || len(p.app.calls) == 0 {
		t.Fatalf("applies %d, err %v; want the change applied", len(p.app.calls), err)
	}
}

func TestAnAppliedGrantAnswerIsNotAppliedAgain(t *testing.T) {
	p := newPlaybackHarness(t, []string{"sonarr"}, "")
	p.publish(t, "0.4.0", playbackChartOpts{})
	sb, err := seedbox.Load(p.grant, p.values)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.SetGrant("global.appArmor", true); err != nil {
		t.Fatal(err)
	}
	p.install(t, "0.4.0")
	res, err := p.timer(t)
	if err != nil || !res.Current || len(p.app.calls) != 0 {
		t.Fatalf("current %v, applies %d, err %v; want nothing to do", res.Current, len(p.app.calls), err)
	}
}

func failedAppArmorHarness(t *testing.T, enabled []string, extra string) *playbackHarness {
	t.Helper()
	p := newPlaybackHarness(t, enabled, extra)
	p.publish(t, "0.4.0", playbackChartOpts{})
	p.install(t, "0.4.0")
	sb, err := seedbox.Load(p.grant, p.values)
	if err != nil {
		t.Fatal(err)
	}
	if err := sb.SetGrant("global.appArmor", true); err != nil {
		t.Fatal(err)
	}
	p.state.state.AppArmorFailed = "0.4.0"
	p.u.Apply = func(ctx context.Context, opts release.Options) (release.Result, error) {
		overlay := map[string]any{}
		if opts.Holds != nil {
			if overlay, err = opts.Holds(ctx, sb, p.charts["0.4.0"], nil); err != nil {
				return release.Result{}, err
			}
		}
		global, _ := overlay["global"].(map[string]any)
		if on, set := global["appArmor"].(bool); !set || on {
			return release.Result{}, errors.New("admission denied the profile")
		}
		deployed := p.rel.state.Values
		res, err := p.app.apply(ctx, opts)
		p.rel.state.Values = deployed
		return res, err
	}
	return p
}

func movedOnce(t *testing.T, p *playbackHarness, app string) {
	t.Helper()
	for range 3 {
		if _, err := p.timer(t); err != nil {
			t.Fatalf("%v\n%s", err, p.out)
		}
	}
	if stops := strings.Count(strings.Join(p.scales(), " "), app+"=0"); stops != 1 || len(p.snaps.takes) != 1 {
		t.Fatalf("%s stopped %d times and was copied %d times over three runs, want once\n%s", app, stops, len(p.snaps.takes), p.out)
	}
	if p.state.state.AppArmorFailed != "0.4.0" || !strings.Contains(p.out.String(), "failed on 0.4.0 · will retry next release") {
		t.Fatalf("AppArmorFailed = %q; want the change still waiting, and said\n%s", p.state.state.AppArmorFailed, p.out)
	}
}

func TestAFailedAppArmorChangeDoesNotStopOtherUpdates(t *testing.T) {
	const image = "registry.example.com/seedbox/"
	t.Run("a rebuilt pin", func(t *testing.T) {
		p := failedAppArmorHarness(t, []string{"sonarr"}, "    image:\n      tag: \"5.0\"\n")
		p.withPins(&fakeResolver{answers: map[string]string{image + "sonarr:5.0": digestB}}, []snapshot.Pin{{
			App: "sonarr", Repository: image + "sonarr", Tag: "5.0", Digest: digestA, Chart: "0.4.0", Resolved: p.now,
		}})
		movedOnce(t, p, "sonarr")
	})
	t.Run("a held app", func(t *testing.T) {
		p := failedAppArmorHarness(t, []string{"plex"}, "")
		first := p.now.Add(-10 * time.Minute)
		p.state.state.Playback = []PlaybackHold{{App: "plex", FirstHeld: first, Deadline: first.Add(time.Hour), Target: "0.4.0",
			Image: snapshot.ImageRef{Repository: image + "plex", Tag: "0.9.0", Digest: digestB}, Streams: 1, Reason: playbackReasonImageOnly}}
		p.doer.respond = playbackJSON(someonePlaying)
		if res, err := p.timer(t); err != nil || !res.Current || len(p.app.calls) != 0 {
			t.Fatalf("current %v, applies %d, err %v; want nothing while someone plays\n%s", res.Current, len(p.app.calls), err, p.out)
		}
		if holds := p.state.state.Playback; len(holds) != 1 || holds[0].Whole {
			t.Fatalf("Playback = %+v, want plex still held at its image", holds)
		}
		p.doer.respond = playbackJSON(nobodyPlaying)
		movedOnce(t, p, "plex")
		if len(p.state.state.Playback) != 0 {
			t.Fatalf("Playback = %+v, want none", p.state.state.Playback)
		}
	})
}

func TestAnUpdateAnsweredAfterTheTimerMovedTheAppIsRefused(t *testing.T) {
	h := newHarness(t)
	h.tagPinValues(t, "5.0")
	h.charts.publish("0.4.0", "0.4.0", "0.4.0", digestC)
	h.withPins(&fakeResolver{answers: map[string]string{"registry.example.com/seedbox/sonarr:5.0": digestB}}, []snapshot.Pin{{
		App: "sonarr", Repository: "registry.example.com/seedbox/sonarr", Tag: "5.0", Digest: digestA, Chart: "0.4.0", Resolved: h.now,
	}})
	h.u.Confirm = askedDuring{answer: true, do: func() { h.rel.state.Revision++ }}
	_, err := h.run(t, false)
	if err == nil || !strings.Contains(err.Error(), "another box command changed") {
		t.Fatalf("err = %v, want a refusal", err)
	}
	if len(h.app.calls) != 0 || len(h.snaps.takes) != 0 || len(h.scales()) != 0 {
		t.Fatalf("applies %d, copies %d, scales %v; want nothing touched", len(h.app.calls), len(h.snaps.takes), h.scales())
	}
}
