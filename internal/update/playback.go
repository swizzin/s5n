package update

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/apps"
	"github.com/swizzin/s5n/internal/catalog"
	"github.com/swizzin/s5n/internal/playback"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/snapshot"
)

// playbackProbeWait bounds one app's playback probe: one optional login and one
// GET, with no retry storm.
var playbackProbeWait = 5 * time.Second

// Playback hold reasons as update.json and status show them.
const (
	playbackReasonImageOnly   = "image-only"
	playbackReasonBeyondImage = "pod changes beyond its image"
)

// PlaybackHold is one app update held while someone is playing it: an
// image-only hold keeps that app on its image while the chart advances; a
// whole-chart hold keeps the release where it is until nobody is playing or the
// deadline passes.
type PlaybackHold struct {
	App string `json:"app"`
	// Whole says this hold blocks the whole chart move; empty App on a whole
	// hold never happens.
	Whole bool `json:"whole,omitempty"`
	// FirstHeld is kept across retries and caps the hold at FirstHeld +
	// update.playback-hold.
	FirstHeld time.Time `json:"firstHeld"`
	Deadline  time.Time `json:"deadline"`
	// Target is the release this run or an earlier one was moving to.
	Target string `json:"target"`
	// Image is the image the app is held at; set on image-only holds and kept
	// from an earlier image hold when it becomes a whole-chart hold.
	Image snapshot.ImageRef `json:"image,omitempty"`
	// Streams is the last stream count the probe reported.
	Streams int `json:"streams"`
	// Reason is image-only or pod changes beyond its image.
	Reason string `json:"reason,omitempty"`
}

// playbackPlaying is one candidate app's probe result for reporting.
type playbackPlaying struct {
	App      string
	Streams  int
	Users    []string
	Whole    bool
	Held     bool
	Deadline time.Time
	Image    snapshot.ImageRef
	Reason   string
}

// playbackOutcome is one run's playback decision, before a manual Wait or
// Update now overrides it.
type playbackOutcome struct {
	holds         []PlaybackHold
	blocked       bool
	overlays      map[string]map[string]any
	playing       []playbackPlaying
	warnings      []string
	old           []PlaybackHold
	nobodyPlaying map[string]bool

	installed     string
	target        string
	fromChart     release.Chart
	toChart       release.Chart
	stepCharts    map[string]release.Chart
	targetValues  map[string]any
	compareTarget map[string]any
	rollbackHolds []snapshot.Hold

	origSteps        []StepPlan
	playbackOnlyStep bool
}

// probeState opens the release Secret at most once for this run's probes.
type probeState struct {
	opened bool
	secret playback.SecretReader
	err    error
}

// planPlayback compares rendered pod templates for enabled apps that declare a
// playback probe, probes only the apps whose template differs, and returns the
// hold decision. Existing holds are matched by app so first-held survives
// retries; with holding disabled it returns a clearing outcome without probing.
func (u *Updater) planPlayback(
	ctx context.Context,
	sb *seedbox.Seedbox,
	namespace string,
	fromChart, toChart release.Chart,
	stepPlans []StepPlan,
	stepCharts map[string]release.Chart,
	targetValues map[string]any,
	deployedValues map[string]any,
	holds []snapshot.Hold,
	records []snapshot.Pin,
	cat *catalog.Catalog,
	existing []PlaybackHold,
	installed, target string,
	now time.Time,
	applyOpts release.Options,
) *playbackOutcome {
	decls := playbackDecls(targetValues, cat)
	if (len(decls) == 0 && len(existing) == 0) || (len(stepPlans) == 0 && len(existing) == 0) {
		return nil
	}
	out := &playbackOutcome{
		overlays:      map[string]map[string]any{},
		nobodyPlaying: map[string]bool{},
		old:           append([]PlaybackHold(nil), existing...),
		installed:     installed,
		target:        target,
		fromChart:     fromChart,
		toChart:       toChart,
		stepCharts:    stepCharts,
		targetValues:  targetValues,
		compareTarget: targetValues,
		rollbackHolds: holds,
	}
	if u.PlaybackHold <= 0 || len(decls) == 0 {
		return out
	}
	compareCurrent, currentErr := playbackCurrentComparison(sb, fromChart, deployedValues, targetValues, records, existing, holds)
	targets := newPlaybackTargets(ctx, sb, applyOpts, deployedValues)
	if full, err := targets.get(toChart); err == nil {
		out.compareTarget = full
		out.targetValues = full
	}
	oldByApp := playbackOldByApp(existing)
	probe := &probeState{}
	for _, app := range release.EnabledApps(targetValues) {
		decl, ok := decls[app]
		if !ok {
			continue
		}
		if currentErr != nil {
			out.warnings = append(out.warnings, compareWarning(app, currentErr))
			continue
		}
		old, hadOld := oldByApp[app]
		hold, overlay, playing, idle, warning, err := u.judgePlaybackApp(
			ctx, namespace, app, decl, fromChart, compareCurrent, compareCurrent, targets,
			holds, stepPlans, stepCharts, toChart, old, hadOld, target, now, probe,
		)
		if err != nil {
			out.warnings = append(out.warnings, compareWarning(app, err))
			continue
		}
		if idle {
			out.nobodyPlaying[app] = true
		}
		if warning != "" {
			out.warnings = append(out.warnings, warning)
		}
		if playing != nil {
			out.playing = append(out.playing, *playing)
		}
		if hold == nil {
			continue
		}
		if hold.Whole {
			out.blocked = true
		} else {
			out.overlays[app] = overlay
		}
		out.holds = append(out.holds, *hold)
	}
	return out
}

// compareWarning is the fail-open row when a pod template cannot be rendered:
// the update proceeds without a hold instead of being blocked by a comparison
// those values might not even need.
func compareWarning(app string, err error) string {
	return fmt.Sprintf("%s: can't compare its pod template. Updating without a playback hold (%v)", app, err)
}

// playbackTargets computes each step chart's effective values through
// release.EffectiveValues, the same function Apply uses, caching the result
// (or error) per chart version.
type playbackTargets struct {
	ctx      context.Context
	sb       *seedbox.Seedbox
	opts     release.Options
	deployed map[string]any
	reporter say.Reporter
	values   map[string]map[string]any
	errs     map[string]error
}

func newPlaybackTargets(ctx context.Context, sb *seedbox.Seedbox, opts release.Options, deployed map[string]any) *playbackTargets {
	return &playbackTargets{
		ctx:      ctx,
		sb:       sb,
		opts:     opts,
		deployed: deployed,
		reporter: &say.Plain{},
		values:   map[string]map[string]any{},
		errs:     map[string]error{},
	}
}

func (t *playbackTargets) get(ch release.Chart) (map[string]any, error) {
	if v, ok := t.values[ch.Version]; ok {
		return v, nil
	}
	if err, ok := t.errs[ch.Version]; ok {
		return nil, err
	}
	var cat *catalog.Catalog
	var err error
	if len(ch.Catalog) > 0 {
		cat, err = catalog.Parse(ch.Ref+"/"+catalog.FileName, ch.Catalog, ch.Values, ch.Schema)
		if err != nil {
			err = fmt.Errorf("chart %s: %w", ch.Version, err)
			t.errs[ch.Version] = err
			return nil, err
		}
	}
	deployed := t.deployed
	readDeployed := func() (map[string]any, bool, error) {
		return deployed, true, nil
	}
	vals, err := release.EffectiveValues(t.ctx, t.sb, ch, t.opts, cat, readDeployed, t.reporter)
	if err != nil {
		err = fmt.Errorf("chart %s: %w", ch.Version, err)
		t.errs[ch.Version] = err
		return nil, err
	}
	t.values[ch.Version] = vals
	return vals, nil
}

// playbackDecls maps each enabled app whose catalog entry declares playback to
// that declaration.
func playbackDecls(values map[string]any, cat *catalog.Catalog) map[string]catalog.Playback {
	decls := map[string]catalog.Playback{}
	if cat == nil {
		return decls
	}
	for _, app := range release.EnabledApps(values) {
		entry, ok := cat.App(app)
		if !ok || entry.Playback == nil {
			continue
		}
		decls[app] = *entry.Playback
	}
	return decls
}

// playbackCurrentComparison builds the current side of the comparison: the
// deployed release's own configuration when Helm records it (so edits to the
// values file after the apply show up as template changes), else the effective
// values the current chart would render in this run; then the recorded digest
// each tag pin renders, and the image every playback or rollback hold keeps the
// app at.
func playbackCurrentComparison(sb *seedbox.Seedbox, fromChart release.Chart, deployedValues, targetValues map[string]any, records []snapshot.Pin, existing []PlaybackHold, holds []snapshot.Hold) (map[string]any, error) {
	var compare map[string]any
	if len(deployedValues) > 0 {
		compare = cloneValues(deployedValues)
	} else {
		currentValues, err := sb.Effective(seedbox.Chart{Values: fromChart.Values, Schema: fromChart.Schema})
		if err != nil {
			return nil, fmt.Errorf("playback: the installed release's effective values: %w", err)
		}
		compare = cloneValues(currentValues)
	}
	pinned := map[string]bool{}
	for _, h := range holds {
		tag, digest := pinOf(compare, h.App)
		pinned[h.App] = tag != "" || digest != ""
	}
	for _, rec := range records {
		if rec.App == "" || rec.Digest == "" {
			continue
		}
		if tag, _ := pinOf(targetValues, rec.App); tag != "" {
			overlayImageDigest(compare, rec.App, rec.Digest)
		}
	}
	for _, h := range existing {
		if h.Image.Label() == "" {
			continue
		}
		overlay := map[string]any{}
		addHold(overlay, snapshot.Hold{App: h.App, At: h.Image})
		overlayValues(compare, overlay)
	}
	// A rollback hold's app runs the held image, not the installed chart's pin.
	for _, h := range holds {
		if h.App == "" || h.At.Label() == "" || pinned[h.App] {
			continue
		}
		overlay := map[string]any{}
		addHold(overlay, snapshot.Hold{App: h.App, At: h.At})
		overlayValues(compare, overlay)
	}
	return compare, nil
}

// playbackOldByApp merges existing holds per app, keeping the earliest
// first-held and any image a hold remembers.
func playbackOldByApp(existing []PlaybackHold) map[string]PlaybackHold {
	out := map[string]PlaybackHold{}
	for _, h := range existing {
		if h.App == "" {
			continue
		}
		prev, seen := out[h.App]
		if !seen || (!h.FirstHeld.IsZero() && (prev.FirstHeld.IsZero() || h.FirstHeld.Before(prev.FirstHeld))) {
			prev = h
		}
		if prev.Image.Label() == "" && h.Image.Label() != "" {
			prev.Image = h.Image
		}
		out[h.App] = prev
	}
	return out
}

// judgePlaybackApp compares one declared app's pod template, probes it when it
// differs, and returns the hold to record (if it should hold) plus the row's
// playing facts and any fail-open warning.
func (u *Updater) judgePlaybackApp(
	ctx context.Context,
	namespace, app string,
	decl catalog.Playback,
	fromChart release.Chart,
	compareCurrent, probeValues map[string]any,
	targets *playbackTargets,
	holds []snapshot.Hold,
	stepPlans []StepPlan,
	stepCharts map[string]release.Chart,
	toChart release.Chart,
	old PlaybackHold,
	hadOld bool,
	target string,
	now time.Time,
	probe *probeState,
) (*PlaybackHold, map[string]any, *playbackPlaying, bool, string, error) {
	roll, err := comparePlaybackRoll(fromChart, app, compareCurrent, targets, holds, stepPlans, stepCharts, toChart)
	if err != nil {
		return nil, nil, nil, false, "", err
	}
	if roll.Kind == PodRollNone {
		return nil, nil, nil, false, "", nil
	}
	result, warning := u.probePlayback(ctx, namespace, app, decl, probeValues, probe)
	if warning != "" {
		return nil, nil, nil, false, warning, nil
	}
	if !result.Playing {
		return nil, nil, nil, true, "", nil
	}
	firstHeld := now
	if hadOld && !old.FirstHeld.IsZero() {
		firstHeld = old.FirstHeld
	}
	deadline := firstHeld.Add(u.PlaybackHold)
	playing := playbackPlaying{
		App:      app,
		Streams:  result.Streams,
		Users:    append([]string(nil), result.Users...),
		Whole:    roll.Kind == PodRollBeyondImage,
		Deadline: deadline,
		Image:    roll.Image,
	}
	if !now.Before(deadline) {
		// The deadline fails open: say so and let the update go.
		return nil, nil, &playing, false, "", nil
	}
	playing.Held = true
	hold := &PlaybackHold{
		App:       app,
		FirstHeld: firstHeld,
		Deadline:  deadline,
		Target:    target,
		Streams:   result.Streams,
	}
	if roll.Kind == PodRollImageOnly {
		hold.Image = roll.Image
		hold.Reason = playbackReasonImageOnly
		playing.Reason = hold.Reason
		return hold, roll.Overlay, &playing, false, "", nil
	}
	hold.Whole = true
	hold.Reason = playbackReasonBeyondImage
	if hadOld && old.Image.Label() != "" {
		hold.Image = old.Image
	}
	playing.Image = hold.Image
	playing.Reason = hold.Reason
	return hold, nil, &playing, false, "", nil
}

// comparePlaybackRoll classifies one app across every target step, taking the
// most serious difference: beyond-image beats image-only, and any render error
// stops the update rather than guessing.
func comparePlaybackRoll(from release.Chart, app string, currentValues map[string]any, targets *playbackTargets, holds []snapshot.Hold, stepPlans []StepPlan, stepCharts map[string]release.Chart, toChart release.Chart) (PodRoll, error) {
	charts := make([]release.Chart, 0, len(stepPlans))
	if len(stepPlans) == 0 {
		charts = append(charts, toChart)
	} else {
		seen := map[string]bool{}
		for _, sp := range stepPlans {
			if seen[sp.To] {
				continue
			}
			seen[sp.To] = true
			ch, ok := stepCharts[sp.To]
			if !ok {
				return PodRoll{}, fmt.Errorf("%s: no chart was loaded for step %s", app, sp.To)
			}
			charts = append(charts, ch)
		}
	}
	out := PodRoll{App: app, Kind: PodRollNone}
	for _, ch := range charts {
		targetValues, err := targets.get(ch)
		if err != nil {
			return PodRoll{}, fmt.Errorf("%s: target release: %w", app, err)
		}
		roll, err := ComparePodRoll(from, ch, currentValues, targetValues, holds, app)
		if err != nil {
			return PodRoll{}, fmt.Errorf("%s: compare rendered pod template: %w", app, err)
		}
		switch roll.Kind {
		case PodRollBeyondImage:
			out = roll
		case PodRollImageOnly:
			if out.Kind != PodRollBeyondImage {
				out = roll
			}
		}
	}
	return out, nil
}

// probePlayback asks one app whether anyone is playing, failing open with one
// warning that names the reason and never a credential.
func (u *Updater) probePlayback(ctx context.Context, namespace, app string, decl catalog.Playback, values map[string]any, state *probeState) (playback.Result, string) {
	if !state.opened {
		state.opened = true
		if u.OpenSecret == nil {
			state.err = errors.New("no Secret reader")
		} else {
			state.secret, state.err = u.OpenSecret(namespace)
			if state.err == nil && state.secret == nil {
				state.err = errors.New("no Secret reader")
			}
		}
	}
	if state.err != nil {
		return playback.Result{}, fmt.Sprintf("%s: cannot probe playback (%v), updating without a hold", app, state.err)
	}
	pctx, cancel := context.WithTimeout(ctx, playbackProbeWait)
	defer cancel()
	result, err := playback.Probe(pctx, playback.Options{
		App:     app,
		Decl:    decl,
		Values:  values,
		Secrets: state.secret,
		HTTP:    u.PlaybackHTTP,
	})
	if err != nil {
		return playback.Result{}, fmt.Sprintf("%s: cannot probe playback (%s), updating without a hold", app, probeErrorReason(err))
	}
	return result, ""
}

// probeErrorReason is a probe error with any HTTP response body dropped: an
// app or a proxy can echo the credential it rejected, and a warning must name
// the reason and never a credential.
func probeErrorReason(err error) string {
	text := err.Error()
	var he *apps.HTTPError
	if errors.As(err, &he) {
		clean := *he
		clean.Body = ""
		text = strings.ReplaceAll(text, he.Error(), clean.Error())
	}
	return text
}

// overlayImageDigest sets one app's pinned image digest in a cloned values
// document.
func overlayImageDigest(values map[string]any, app, digest string) {
	if digest == "" {
		return
	}
	appsMap, ok := values["apps"].(map[string]any)
	if !ok {
		appsMap = map[string]any{}
		values["apps"] = appsMap
	}
	entry, ok := appsMap[app].(map[string]any)
	if !ok {
		entry = map[string]any{}
		appsMap[app] = entry
	}
	image, ok := entry["image"].(map[string]any)
	if !ok {
		image = map[string]any{}
		entry["image"] = image
	}
	image["digest"] = digest
}

// playbackHolds returns the holds a run records in update.json. A whole-chart
// hold applies no step, so an existing image hold the run would otherwise clear
// is still in force and keeps its record and first-held time.
func playbackHolds(pb *playbackOutcome) []PlaybackHold {
	if pb == nil {
		return nil
	}
	out := append([]PlaybackHold(nil), pb.holds...)
	if !pb.blocked {
		if len(out) == 0 {
			return nil
		}
		return out
	}
	seen := make(map[string]bool, len(out))
	for _, h := range out {
		seen[h.App] = true
	}
	for _, old := range pb.old {
		if old.App == "" || old.Image.Label() == "" || seen[old.App] {
			continue
		}
		out = append(out, old)
		seen[old.App] = true
	}
	if len(out) == 0 {
		return nil
	}
	return out
}

func DropAppliedHolds(store StateStore, version string) error {
	state, err := store.Load()
	if err != nil || len(state.Playback) == 0 {
		return err
	}
	var waiting []PlaybackHold
	for _, h := range state.Playback {
		if cmp, err := compareVersions(h.Target, version); err == nil && cmp <= 0 {
			continue
		}
		h.Image = snapshot.ImageRef{}
		waiting = append(waiting, h)
	}
	state.Playback = waiting
	return store.Save(state)
}

func withUnmovedHolds(next, before []PlaybackHold, nobodyPlaying map[string]bool) []PlaybackHold {
	out := append([]PlaybackHold(nil), next...)
	for _, old := range before {
		if slices.ContainsFunc(next, func(h PlaybackHold) bool { return h.App == old.App }) {
			continue
		}
		if nobodyPlaying[old.App] {
			if old.Image.Label() == "" {
				continue
			}
			old.FirstHeld, old.Deadline = time.Time{}, time.Time{}
		}
		out = append(out, old)
	}
	return out
}

// playbackPrompts reports whether a manual run must ask Wait or Update now.
func (p *playbackOutcome) prompts() []playbackPlaying {
	if p == nil {
		return nil
	}
	var out []playbackPlaying
	for _, playing := range p.playing {
		if playing.Held {
			out = append(out, playing)
		}
	}
	return out
}

// adjustPlaybackHold changes the planned steps for the timer/default hold path:
// retained image holds overlay their kept image and leave Moving; cleared old
// holds fault back in as an image move from the image they actually ran.
func (u *Updater) adjustPlaybackHold(res *Result, playbackOnly bool) error {
	pb := res.playback
	if pb == nil {
		return nil
	}
	if pb.origSteps == nil {
		pb.origSteps = cloneStepPlans(res.Steps)
	}
	pb.playbackOnlyStep = playbackOnly
	if pb.blocked {
		if playbackOnly {
			res.Steps = nil
			res.Current = true
		}
		return nil
	}
	heldImage := map[string]bool{}
	for _, h := range pb.holds {
		if !h.Whole {
			heldImage[h.App] = true
		}
	}
	for i := range res.Steps {
		sp := &res.Steps[i]
		if len(heldImage) > 0 {
			sp.Moving = withoutApps(sp.Moving, heldImage)
			for app := range heldImage {
				delete(sp.Images, app)
			}
		}
		if len(pb.overlays) > 0 {
			sp.PlaybackOverlay = combineOverlays(pb.overlays)
		}
	}
	var cleared []PlaybackHold
	for _, old := range pb.old {
		if old.Image.Label() == "" || heldImage[old.App] {
			continue
		}
		cleared = append(cleared, old)
	}
	if len(cleared) > 0 {
		if err := ensureHeldImageMoves(res, cleared, pb); err != nil {
			return err
		}
	}
	if playbackOnly && len(res.Steps) == 1 && res.Steps[0].From == res.Steps[0].To &&
		len(res.Steps[0].Moving) == 0 && len(res.Steps[0].Held) == 0 && len(res.Steps[0].HeldBack) == 0 {
		res.Steps = nil
		res.Current = true
	}
	if len(res.Steps) > 0 {
		res.Current = false
	}
	return nil
}

// playbackUpdateNow applies the whole update including playing apps and drops
// every playback hold, putting each previously held app back into the first
// step's moving apps from the image it actually ran.
func (u *Updater) playbackUpdateNow(res *Result) error {
	pb := res.playback
	if pb == nil {
		return nil
	}
	res.Steps = cloneStepPlans(pb.origSteps)
	for i := range res.Steps {
		res.Steps[i].PlaybackOverlay = nil
	}
	res.playbackNext = nil
	var olds []PlaybackHold
	for _, old := range pb.old {
		if old.Image.Label() != "" {
			olds = append(olds, old)
		}
	}
	if len(olds) > 0 {
		if err := ensureHeldImageMoves(res, olds, pb); err != nil {
			return err
		}
	}
	if len(res.Steps) > 0 {
		res.Current = false
	}
	return nil
}

// ensureHeldImageMoves adds each held app whose image differs from the target
// back into the first step's moving apps, so a snapshot and the health gate
// cover the move from the image it actually ran.
func ensureHeldImageMoves(res *Result, olds []PlaybackHold, pb *playbackOutcome) error {
	chart := pb.toChart
	if len(res.Steps) > 0 {
		if ch, ok := pb.stepCharts[res.Steps[0].To]; ok {
			chart = ch
		}
	}
	type move struct {
		old PlaybackHold
		to  snapshot.ImageRef
	}
	enabled := map[string]bool{}
	for _, app := range release.EnabledApps(pb.targetValues) {
		enabled[app] = true
	}
	var moves []move
	for _, old := range olds {
		if !enabled[old.App] {
			removeImageMove(res.Steps, old.App)
			continue
		}
		to, ok := renderedImage(chart, pb.compareTarget, pb.rollbackHolds, old.App)
		if !ok {
			removeImageMove(res.Steps, old.App)
			continue
		}
		if sameImage(old.Image, to) {
			removeImageMove(res.Steps, old.App)
			continue
		}
		moves = append(moves, move{old: old, to: to})
	}
	if len(moves) == 0 {
		return nil
	}
	if len(res.Steps) == 0 {
		res.Steps = []StepPlan{{Step: Step{From: pb.installed, To: pb.installed}, Digest: pb.toChart.Digest}}
		if len(pb.overlays) > 0 {
			res.Steps[0].PlaybackOverlay = combineOverlays(pb.overlays)
		}
		res.Current = false
	}
	sp := &res.Steps[0]
	globs, err := ChartGlobs(chart)
	if err != nil {
		return err
	}
	for _, m := range moves {
		snap := len(globs[m.old.App]) > 0
		if change, ok := sp.Images[m.old.App]; ok {
			change.Ran = m.old.Image
			if change.MovedTo.Label() == "" {
				change.MovedTo = m.to
			}
			change.Snapshot = snap
			sp.Images[m.old.App] = change
		} else {
			sp.Images[m.old.App] = ImageChange{Ran: m.old.Image, MovedTo: m.to, Snapshot: snap}
		}
		if !containsApp(sp.Moving, m.old.App) {
			sp.Moving = append(sp.Moving, m.old.App)
			sort.Strings(sp.Moving)
		}
	}
	return nil
}

// removeImageMove drops a planned image move for an app whose hold means it is
// already on the image it will run, or that the target no longer ships.
func removeImageMove(steps []StepPlan, app string) {
	drop := map[string]bool{app: true}
	for i := range steps {
		steps[i].Moving = withoutApps(steps[i].Moving, drop)
		delete(steps[i].Images, app)
	}
}

// withPlaybackOverlay merges a step's one-run image overlay with the apply's
// rollback holds, keeping both in the existing Holds overlay path.
func withPlaybackOverlay(base func(context.Context, *seedbox.Seedbox, release.Chart, map[string]any) (map[string]any, error), overlay map[string]any) func(context.Context, *seedbox.Seedbox, release.Chart, map[string]any) (map[string]any, error) {
	return func(ctx context.Context, sb *seedbox.Seedbox, chart release.Chart, values map[string]any) (map[string]any, error) {
		out := cloneValues(overlay)
		if base != nil {
			held, err := base(ctx, sb, chart, values)
			if err != nil {
				return nil, err
			}
			if len(held) > 0 {
				if out == nil {
					out = map[string]any{}
				}
				overlayValues(out, held)
			}
		}
		return out, nil
	}
}

func combineOverlays(overlays map[string]map[string]any) map[string]any {
	out := map[string]any{}
	appsList := make([]string, 0, len(overlays))
	for app := range overlays {
		appsList = append(appsList, app)
	}
	sort.Strings(appsList)
	for _, app := range appsList {
		overlayValues(out, overlays[app])
	}
	return out
}

func cloneStepPlans(in []StepPlan) []StepPlan {
	if in == nil {
		return nil
	}
	out := make([]StepPlan, len(in))
	for i, sp := range in {
		out[i] = sp
		out[i].Moving = append([]string(nil), sp.Moving...)
		out[i].Restarting = append([]string(nil), sp.Restarting...)
		out[i].Held = append([]string(nil), sp.Held...)
		out[i].HeldBack = append([]string(nil), sp.HeldBack...)
		if sp.Images != nil {
			out[i].Images = make(map[string]ImageChange, len(sp.Images))
			for k, v := range sp.Images {
				out[i].Images[k] = v
			}
		}
		if sp.PlaybackOverlay != nil {
			out[i].PlaybackOverlay = cloneValues(sp.PlaybackOverlay)
		}
	}
	return out
}

func withoutApps(in []string, drop map[string]bool) []string {
	if len(in) == 0 {
		return in
	}
	out := make([]string, 0, len(in))
	for _, app := range in {
		if !drop[app] {
			out = append(out, app)
		}
	}
	return out
}

func containsApp(list []string, app string) bool {
	for _, v := range list {
		if v == app {
			return true
		}
	}
	return false
}

// playbackRows is what a run says about playback: probe warnings, each playing
// app with its streams, reasons, outcome and deadline, and the hold state.
func playbackRows(res Result, opts Options) (warnings []string, rows []say.Row) {
	pb := res.playback
	if pb == nil {
		return nil, nil
	}
	warnings = append(warnings, pb.warnings...)
	for _, playing := range pb.playing {
		if !playing.Held && !playing.Deadline.IsZero() {
			rows = append(rows, say.Row{
				Mark: say.MarkNote,
				Name: playing.App,
				Facts: []string{fmt.Sprintf("%s playing — the playback hold ended at %s. Updating anyway",
					streamCount(playing.Streams, playing.Users), playing.Deadline.Local().Format("Jan 2 15:04"))},
			})
			continue
		}
		if !playing.Held {
			continue
		}
		row := playbackHoldRow(playing)
		if opts.Check {
			row.Facts = []string{"would hold: " + strings.Join(row.Facts, " ")}
		}
		rows = append(rows, row)
	}
	retained := map[string]bool{}
	for _, h := range playbackHolds(pb) {
		retained[h.App] = true
	}
	deadlineRow := map[string]bool{}
	for _, playing := range pb.playing {
		if !playing.Held {
			deadlineRow[playing.App] = true
		}
	}
	warned := map[string]bool{}
	for _, warning := range pb.warnings {
		for _, old := range pb.old {
			if strings.HasPrefix(warning, old.App+":") {
				warned[old.App] = true
			}
		}
	}
	said := map[string]bool{}
	for _, old := range pb.old {
		if old.App == "" || retained[old.App] || deadlineRow[old.App] || warned[old.App] || said[old.App] {
			continue
		}
		said[old.App] = true
		fact := "playback hold cleared"
		if pb.nobodyPlaying[old.App] {
			fact = "nobody is playing, playback hold cleared"
		}
		if opts.Check {
			fact = strings.Replace(fact, "cleared", "would clear", 1)
		}
		rows = append(rows, say.Row{Mark: say.MarkNote, Name: old.App, Facts: []string{fact}})
	}
	return warnings, rows
}

// playbackHoldRow is one held playing app's row, worded as the plan's examples:
// "plex: 1 playing — update held at <image> until <time>" or "jellyfin: 1
// playing — pod changes beyond its image; update held until <time>".
func playbackHoldRow(playing playbackPlaying) say.Row {
	stream := streamCount(playing.Streams, playing.Users)
	facts := []string{}
	if playing.Whole {
		reason := playing.Reason
		if reason == "" {
			reason = playbackReasonBeyondImage
		}
		facts = append(facts, fmt.Sprintf("%s playing — %s; update held until %s",
			stream, reason, playing.Deadline.Local().Format("Jan 2 15:04")))
	} else {
		image := playing.Image.Label()
		if image != "" {
			facts = append(facts, fmt.Sprintf("%s playing — update held at %s until %s",
				stream, image, playing.Deadline.Local().Format("Jan 2 15:04")))
		} else {
			facts = append(facts, fmt.Sprintf("%s playing — update held until %s",
				stream, playing.Deadline.Local().Format("Jan 2 15:04")))
		}
	}
	return say.Row{Mark: say.MarkNeeds, Name: playing.App, Facts: facts}
}

func streamCount(streams int, users []string) string {
	if streams <= 0 {
		return "nobody"
	}
	word := "streams"
	if streams == 1 {
		word = "stream"
	}
	text := fmt.Sprintf("%d %s", streams, word)
	if len(users) > 0 {
		text += " (" + strings.Join(users, ", ") + ")"
	}
	return text
}

// playbackAsk is the one manual question when someone is playing: yes updates
// now, no waits and keeps the hold for the timer.
func playbackAsk(res Result, playing []playbackPlaying) string {
	verb := fmt.Sprintf("update %s from %s to %s now?", res.Name, res.Installed, res.Target)
	if res.Installed == res.Target {
		verb = fmt.Sprintf("move %s's held images now?", res.Name)
	}
	parts := make([]string, 0, len(playing))
	for _, p := range playing {
		part := fmt.Sprintf("%s has %s playing", p.App, streamCount(p.Streams, p.Users))
		if p.Whole {
			reason := p.Reason
			if reason == "" {
				reason = playbackReasonBeyondImage
			}
			part += " and " + reason
		}
		parts = append(parts, part)
	}
	return verb + " " + strings.Join(parts, ", ") + ". Choosing no will wait until nobody is playing"
}

// playbackWaitLine says what Wait leaves in place and when the timer tries again.
func playbackWaitLine(pb *playbackOutcome) string {
	if pb == nil || len(pb.holds) == 0 {
		return "waiting. The timer will try again until nobody is playing or the hold ends"
	}
	var earliest time.Time
	for _, h := range pb.holds {
		if earliest.IsZero() || h.Deadline.Before(earliest) {
			earliest = h.Deadline
		}
	}
	if earliest.IsZero() {
		return "waiting. The timer will try again until nobody is playing or the hold ends"
	}
	return fmt.Sprintf("waiting. The timer will try again until nobody is playing, and will update anyway at %s",
		earliest.Local().Format("Jan 2 15:04"))
}
