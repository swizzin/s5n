package update

import (
	"fmt"
	"slices"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"

	"github.com/swizzin/s5n/internal/admission"
	"github.com/swizzin/s5n/internal/pin"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/snapshot"
)

// Step is one release-to-release move; the pair names a snapshot.
type Step struct {
	From string
	To   string
}

// K0sPath is what an update path knows about k0s: the version this host runs, and how to
// read a published release's pin. Running empty is a box whose cluster is not box's, and
// nobody's path is clamped.
type K0sPath struct {
	Running string
	Pin     func(version string) (string, error)
}

// planSteps is the update path: the releases to install, in order, so no
// migration is skipped. A release's box.s5n/upgrade-from is the oldest it can be
// installed over; when the target's floor is above installed, step to the
// newest release between that the current one meets and this box's min-box
// allows. Every step is published -- an invented version is a migration nobody
// ran -- and a malformed annotation is an error, never a skipped migration.
//
// Kubernetes moves one minor at a time, so a hop may not move k0s more than one minor
// either: when the target's pin is further ahead, the hop is the newest published release
// whose pin is within one minor, and the path reads that release's pin for the hop after
// it.
func planSteps(installed, target, boxVersion string, releases []release.Published, k0s K0sPath) ([]Step, error) {
	cur, err := semver.NewVersion(installed)
	if err != nil {
		return nil, fmt.Errorf("installed release %q is not a version: %v", installed, err)
	}
	want, err := semver.NewVersion(target)
	if err != nil {
		return nil, fmt.Errorf("target release %q is not a version: %v", target, err)
	}
	if !want.GreaterThan(cur) {
		return nil, nil
	}

	byVersion := make(map[string]release.Published, len(releases))
	for _, r := range releases {
		v, err := semver.NewVersion(r.Version)
		if err != nil {
			continue
		}
		// A prerelease is never an unasked step, but --chart-version may name
		// one as the target, so it must be found here.
		byVersion[v.String()] = r
	}

	var steps []Step
	for cur.LessThan(want) {
		from := cur
		next, version, pin, err := nextStep(from, want, boxVersion, releases, byVersion, k0s)
		if err != nil {
			return nil, err
		}
		if next == nil {
			return nil, fmt.Errorf("cannot update from %s to %s: no published release can be upgraded from %s",
				installed, target, from.Original())
		}
		if !version.GreaterThan(from) {
			// Never loop or move a box backwards on a stale release list.
			return nil, fmt.Errorf("cannot update from %s to %s: release %s does not move the box forward",
				installed, target, next.Version)
		}
		steps = append(steps, Step{From: from.Original(), To: next.Version})
		cur = version
		if pin != "" {
			// This hop moves k0s to the release's pin, so the next hop starts there.
			k0s.Running = pin
		}
	}
	return steps, nil
}

// nextStep is one hop: the target when its floor allows it, else the newest
// release between that does and that this box meets min-box for. Either way the release's
// k0s pin must be within one minor of what runs.
func nextStep(from, target *semver.Version, boxVersion string, releases []release.Published, byVersion map[string]release.Published, k0s K0sPath) (*release.Published, *semver.Version, string, error) {
	targetRelease, ok := byVersion[target.String()]
	if !ok {
		return nil, nil, "", fmt.Errorf("release %s is not in the published list", target.Original())
	}
	floor, err := upgradeFrom(targetRelease)
	if err != nil {
		return nil, nil, "", err
	}
	pin, fits, err := k0sFits(k0s, targetRelease)
	if err != nil {
		return nil, nil, "", err
	}
	if fits && (floor == nil || !from.LessThan(floor)) {
		return &targetRelease, target, pin, nil
	}

	type candidate struct {
		rel     *release.Published
		version *semver.Version
	}
	var candidates []candidate
	for i := range releases {
		r := releases[i]
		v, err := semver.NewVersion(r.Version)
		if err != nil || v.Prerelease() != "" {
			continue
		}
		if !v.GreaterThan(from) || !v.LessThan(target) {
			continue
		}
		candidateFloor, err := upgradeFrom(r)
		if err != nil {
			return nil, nil, "", err
		}
		if candidateFloor != nil && from.LessThan(candidateFloor) {
			continue
		}
		meets, err := meetsMinBox(r, boxVersion)
		if err != nil {
			return nil, nil, "", err
		}
		if !meets {
			continue
		}
		candidates = append(candidates, candidate{rel: &releases[i], version: v})
	}
	// Newest first: the first that keeps k0s within a minor is this hop, and no candidate
	// older than it is read.
	sort.Slice(candidates, func(i, j int) bool { return candidates[i].version.GreaterThan(candidates[j].version) })
	for _, c := range candidates {
		pin, fits, err := k0sFits(k0s, *c.rel)
		if err != nil {
			return nil, nil, "", err
		}
		if !fits {
			continue
		}
		return c.rel, c.version, pin, nil
	}
	if k0s.Running != "" && (!fits || len(candidates) > 0) {
		return nil, nil, "", fmt.Errorf("cannot update to %s: no published release between %s and %s pins a k0s within one minor of %s, and Kubernetes moves one minor at a time",
			target.Original(), from.Original(), target.Original(), k0s.Running)
	}
	return nil, nil, "", nil
}

// k0sFits reports whether one release's k0s pin is at most one minor ahead of what the
// host runs, and returns that pin. A box whose cluster is not box's fits everything.
func k0sFits(k0s K0sPath, r release.Published) (pin string, fits bool, err error) {
	if k0s.Running == "" || k0s.Pin == nil {
		return "", true, nil
	}
	pin, err = k0s.Pin(r.Version)
	if err != nil {
		return "", false, err
	}
	if strings.TrimSpace(pin) == "" {
		// The target named with --chart-version may be a chart that pins no k0s.
		return "", true, nil
	}
	running, err := release.ParseK0sVersion(k0s.Running)
	if err != nil {
		return "", false, fmt.Errorf("the k0s this host runs: %w", err)
	}
	want, err := release.ParseK0sVersion(pin)
	if err != nil {
		return "", false, fmt.Errorf("release %s pins k0s %q: %w", r.Version, pin, err)
	}
	return pin, want.Minor() <= running.Minor()+1, nil
}

// upgradeFrom is one release's floor, nil when it declares none.
func upgradeFrom(r release.Published) (*semver.Version, error) {
	if r.UpgradeFrom == "" {
		return nil, nil
	}
	v, err := semver.NewVersion(r.UpgradeFrom)
	if err != nil {
		return nil, fmt.Errorf("release %s: annotation %s %q is not a version: %v",
			r.Version, release.UpgradeFromAnnotation, r.UpgradeFrom, err)
	}
	return v, nil
}

// meetsMinBox: a release this box is too old for is not a step.
func meetsMinBox(r release.Published, boxVersion string) (bool, error) {
	if r.MinBox == "" || release.IsDevVersion(boxVersion) {
		return true, nil
	}
	floor, err := semver.NewVersion(r.MinBox)
	if err != nil {
		return false, fmt.Errorf("release %s: annotation %s %q is not a version: %v",
			r.Version, release.MinBoxAnnotation, r.MinBox, err)
	}
	own, err := semver.NewVersion(boxVersion)
	if err != nil {
		return false, fmt.Errorf("box version %q is not a version: %v", boxVersion, err)
	}
	return !own.LessThan(floor), nil
}

// ImageChange is one app's image on each side of a step; the pair travels with
// the plan because after the release moves nothing can say what it ran.
type ImageChange struct {
	Ran     snapshot.ImageRef
	MovedTo snapshot.ImageRef
	// Snapshot says the catalog names files an upgrade can rewrite, so the step
	// stops and copies the app; one without them is moved uncopied, unstoppable
	// and never rolled back.
	Snapshot bool
	// Earlier says an unfinished update already moved and copied the app.
	Earlier bool
}

// movingApps is the enabled apps whose image moves, the ones a pin or hold keeps
// in place, and each move's image pair -- exactly what a step snapshots.
//
// Images compare by repository and digest, by tag when neither release pins one.
// An app in only one release has nothing to migrate. A pin holds an app on one
// image; it cannot hold one whose repository changes.
func movingApps(from, to release.Chart, installed, values map[string]any, holds []snapshot.Hold, answers map[string]pin.Answer) (moving, held, heldBack []string, images map[string]ImageChange, err error) {
	if len(from.Variants) == 0 || len(to.Variants) == 0 {
		return nil, nil, nil, nil, nil
	}
	oldImages, err := admission.Images(from.Variants)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("release %s: %w", from.Version, err)
	}
	newImages, err := admission.Images(to.Variants)
	if err != nil {
		return nil, nil, nil, nil, fmt.Errorf("release %s: %w", to.Version, err)
	}
	images = make(map[string]ImageChange)
	for _, app := range release.EnabledApps(values) {
		kind, change := appDecision(app, values, oldImages, newImages, holds, answers)
		if ran, movedTo, ok := valuesImages(from, to, installed, values, holds, answers, app); ok {
			switch {
			case !sameImage(ran, movedTo):
				kind, change = moveMoves, ImageChange{Ran: ran, MovedTo: movedTo}
			case kind == moveMoves:
				kind = moveNone
			}
		}
		switch kind {
		case moveMoves:
			moving = append(moving, app)
			images[app] = change
		case moveHeld:
			held = append(held, app)
		case moveHeldBack:
			heldBack = append(heldBack, app)
		}
	}
	sort.Strings(moving)
	sort.Strings(held)
	sort.Strings(heldBack)
	return moving, held, heldBack, images, nil
}

func valuesImages(from, to release.Chart, installed, values map[string]any, holds []snapshot.Hold, answers map[string]pin.Answer, app string) (ran, movedTo snapshot.ImageRef, ok bool) {
	if !slices.Contains(release.EnabledApps(installed), app) {
		return ran, movedTo, false
	}
	if ran, ok = renderedImage(from, installed, nil, app); !ok {
		return ran, movedTo, false
	}
	if movedTo, ok = renderedImage(to, values, holds, app); !ok {
		return ran, movedTo, false
	}
	if answer, tagged := answers[app]; tagged {
		movedTo.Digest = answer.Digest
	}
	return ran, movedTo, true
}

// appMove is what one step does with one app.
type appMove int

const (
	// moveNone: not affected. moveMoves: image changes. moveHeld: a values pin
	// holds it. moveHeldBack: a rollback hold keeps it on its image.
	moveNone appMove = iota
	moveMoves
	moveHeld
	moveHeldBack
)

// appDecision decides one app's fate: selected variant, both releases' images,
// values pins and holds.
func appDecision(app string, values map[string]any, oldImages, newImages map[string]map[string]admission.Image, holds []snapshot.Hold, answers map[string]pin.Answer) (appMove, ImageChange) {
	variant := variantOf(values, app)
	oldImage, oldOK := oldImages[app][variant]
	newImage, newOK := newImages[app][variant]
	oldApp, newApp := hasApp(oldImages, app), hasApp(newImages, app)
	switch {
	case oldOK && newOK:
		return shippedMove(app, values, oldImage, newImage, holds, answers)
	case !oldApp && !newApp:
		// Neither release ships it: there is no install to migrate.
		return moveNone, ImageChange{}
	case oldApp && newApp:
		// The variant is missing on one side: box cannot tell whether the image
		// moved, so snapshot. A zero image makes the copy refuse rather than
		// record one box never saw.
		return moveMoves, ImageChange{Ran: imageRef(oldImage), MovedTo: imageRef(newImage)}
	default:
		// The app is in one release only; nothing to migrate.
		return moveNone, ImageChange{}
	}
}

// shippedMove decides an app both releases ship: the digest is the image, so a
// re-pushed tag reads as a move. A pin is applied first; a hold decides only
// when no pin does.
func shippedMove(app string, values map[string]any, oldImage, newImage admission.Image, holds []snapshot.Hold, answers map[string]pin.Answer) (appMove, ImageChange) {
	// What the chart did is remembered first, because the pin may hide it.
	chartMoved := imageMoved(oldImage, newImage)
	shipped := imageRef(newImage)
	tag, digest := pinOf(values, app)
	pinned := tag != "" || digest != ""
	switch {
	case digest != "":
		oldImage.Digest, newImage.Digest = digest, digest
	case tag != "":
		if answer, ok := answers[app]; ok {
			return pinnedMove(answer, chartMoved, shipped)
		}
		// A tag pin with no registry answer drops the digest: box cannot see
		// whether the tags match, and must not read a rebuild as no move.
		oldImage.Digest, newImage.Digest = "", ""
	}
	if h, ok := holdFor(holds, app); ok && !pinned {
		// The app runs what the rollback left it on, not this chart's image.
		moved := imageRef(newImage)
		if !holdLapsed(moved, h) {
			return moveHeldBack, ImageChange{}
		}
		if !sameImage(h.At, moved) {
			return moveMoves, ImageChange{Ran: h.At, MovedTo: moved}
		}
		return moveNone, ImageChange{}
	}
	if imageMoved(oldImage, newImage) {
		return moveMoves, ImageChange{Ran: imageRef(oldImage), MovedTo: imageRef(newImage)}
	}
	if chartMoved && pinned && (digest == "" || digest != shipped.Digest) {
		return moveHeld, ImageChange{}
	}
	return moveNone, ImageChange{}
}

// pinnedMove decides a tag-pinned app from what the tag resolved to: a rebuilt tag
// is an image move, and the chart's own pins are not the app's image at all.
func pinnedMove(answer pin.Answer, chartMoved bool, shipped snapshot.ImageRef) (appMove, ImageChange) {
	ran := snapshot.ImageRef{Repository: answer.Repository, Tag: answer.Tag, Digest: answer.Recorded}
	movedTo := snapshot.ImageRef{Repository: answer.Repository, Tag: answer.Tag, Digest: answer.Digest}
	switch {
	case answer.Digest == "":
		// Nothing to render; Resolve refuses this pin before the plan.
		return moveNone, ImageChange{}
	case answer.Recorded == "" || answer.Moved():
		return moveMoves, ImageChange{Ran: ran, MovedTo: movedTo}
	case chartMoved && !sameImage(movedTo, shipped):
		return moveHeld, ImageChange{}
	}
	return moveNone, ImageChange{}
}

// imageMoved compares two images by sameImage's identity. The tag is the case a
// digest cannot answer: a release pinning none moves the app by tag alone, and
// reading that as no move would snapshot nothing for a release that replaced
// every pod.
func imageMoved(oldImage, newImage admission.Image) bool {
	return !sameImage(imageRef(oldImage), imageRef(newImage))
}

// imageRef is the chart's image as the snapshot records it.
func imageRef(img admission.Image) snapshot.ImageRef {
	return snapshot.ImageRef{Repository: img.Repository, Tag: img.Tag, Digest: img.Digest}
}

// pinOf is the values' pin on one app: digest, else tag (which drops the
// variant's digest); neither leaves the chart's.
func pinOf(values map[string]any, app string) (tag, digest string) {
	apps, _ := values["apps"].(map[string]any)
	entry, _ := apps[app].(map[string]any)
	image, _ := entry["image"].(map[string]any)
	digest, _ = image["digest"].(string)
	tag, _ = image["tag"].(string)
	return strings.TrimSpace(tag), strings.TrimSpace(digest)
}

// pinLabel names the values' pin for the plan, which carries no values.
func pinLabel(values map[string]any, app string) string {
	tag, digest := pinOf(values, app)
	if tag != "" {
		return tag
	}
	return digest
}

func hasApp(images map[string]map[string]admission.Image, app string) bool {
	_, ok := images[app]
	return ok
}

// variantOf is the values' selected variant, defaulting to "default".
func variantOf(values map[string]any, app string) string {
	apps, _ := values["apps"].(map[string]any)
	entry, _ := apps[app].(map[string]any)
	image, _ := entry["image"].(map[string]any)
	variant, _ := image["variant"].(string)
	variant = strings.TrimSpace(variant)
	if variant == "" {
		return "default"
	}
	return variant
}
