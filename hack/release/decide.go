package main

import (
	"fmt"
	"sort"
	"strconv"
	"strings"

	"github.com/Masterminds/semver/v3"
	"github.com/swizzin/s5n/hack/internal/releasefiles"
	"go.yaml.in/yaml/v3"
)

// tagPrefix is what every release tag starts with; hack/changes reads the tag a release
// push is since from the decision's own output.
const tagPrefix = "s5n-v"

// The chart's two files are the shared package's, so this decision and the change selection
// cannot disagree about what a bump is.
const (
	variantsFile = releasefiles.Variants
	platformFile = releasefiles.Platform
)

// Decision is the verdict for the range since the last s5n-v* tag.
type Decision struct {
	// Release is whether the push may cut a chart release.
	Release bool
	// Version is the version to tag, without the s5n-v prefix, when Release
	// is true: the last tag's patch raised by one.
	Version string
	// Inert is whether the range changed only files that ship nothing and that no
	// e2e asserts, so there is nothing to release and nothing to scope.
	Inert bool
	// Reason is one line for the log, whichever way the verdict went.
	Reason string
}

// decideRange reports whether a push to main may cut a chart release.
//
// changed is the net diff since the last s5n-v* tag, so a merge commit needs no case of its
// own; the byte slices are variants.yaml and platform.yaml at that tag and at HEAD, empty
// when absent; prevVersion has no prefix and is empty with no tag.
//
// A release is cut only when every changed path is one of the two files, both files' changes
// are bumps Renovate may merge unattended (a patch, minor or digest; past a patch, k0s and 0.x
// pins excepted) and something moved, so the release confirms what CI ran the full e2e on.
func decideRange(changed []string, oldVariants, newVariants, oldPlatform, newPlatform []byte, prevVersion string) (Decision, error) {
	if prevVersion == "" {
		// v0.2.0 predates the s5n-v family, so it is not a base to count a patch from.
		return Decision{Reason: "no " + tagPrefix + "* tag to build on: v0.2.0 predates the family, so nothing is released until a maintainer tags one"}, nil
	}
	since := tagPrefix + prevVersion
	if len(changed) == 0 {
		return Decision{Reason: "no commits since " + since}, nil
	}
	var other, inert []string
	for _, path := range changed {
		switch {
		case releasefiles.Released[path]:
		case releasefiles.Inert[path]:
			inert = append(inert, path)
		default:
			other = append(other, path)
		}
	}
	if len(other) > 0 {
		sort.Strings(other)
		return Decision{Reason: "changed since " + since + ": " + strings.Join(other, ", ") + " (an automatic release only moves " + variantsFile + " and " + platformFile + ")"}, nil
	}
	// Nothing moved that a release ships or an e2e asserts, and that is a known answer: the
	// run that scopes the e2e reads it, where an empty range proves nothing.
	if len(inert) == len(changed) {
		sort.Strings(inert)
		return Decision{Inert: true, Reason: "changed since " + since + ": " + strings.Join(inert, ", ") + " (inert: nothing ships it and no e2e asserts it, so there is nothing to release or to scope)"}, nil
	}

	oldApps, err := parseVariants(oldVariants)
	if err != nil {
		return Decision{}, fmt.Errorf("%s at %s: %w", variantsFile, since, err)
	}
	newApps, err := parseVariants(newVariants)
	if err != nil {
		return Decision{}, fmt.Errorf("%s at HEAD: %w", variantsFile, err)
	}
	images, reason := variantReason(oldApps, newApps)
	if reason != "" {
		return Decision{Reason: reason}, nil
	}

	oldPins, err := parsePins(oldPlatform)
	if err != nil {
		return Decision{}, fmt.Errorf("%s at %s: %w", platformFile, since, err)
	}
	newPins, err := parsePins(newPlatform)
	if err != nil {
		return Decision{}, fmt.Errorf("%s at HEAD: %w", platformFile, err)
	}
	pins, reason := pinReason(oldPins, newPins)
	if reason != "" {
		return Decision{Reason: reason}, nil
	}

	if images+pins == 0 {
		return Decision{Reason: "neither " + variantsFile + " nor " + platformFile + " moved since " + since}, nil
	}
	prev, err := semver.NewVersion(prevVersion)
	if err != nil {
		return Decision{}, fmt.Errorf("%s%s is not a version: %w", tagPrefix, prevVersion, err)
	}
	next := prev.IncPatch()
	return Decision{
		Release: true,
		Version: next.String(),
		Reason: fmt.Sprintf("%d app image and %d platform pin bump(s) since %s, each one a release may carry: releasing %s%s",
			images, pins, since, tagPrefix, next),
	}, nil
}

// variant is one image the chart ships: repository, tag, digest. The tag and digest may be
// empty -- the s5n image's own entry, whose tag is the chart's appVersion and whose digest
// is stamped at packaging.
type variant struct {
	Repository string
	Tag        string
	Digest     string
}

// parseVariants reads variants.yaml as app -> variant -> image, the shape internal/admission
// reads the same way.
func parseVariants(b []byte) (map[string]map[string]variant, error) {
	var apps map[string]map[string]struct {
		Repository string `yaml:"repository"`
		Tag        string `yaml:"tag"`
		Digest     string `yaml:"digest"`
	}
	if err := yaml.Unmarshal(b, &apps); err != nil {
		return nil, err
	}
	out := make(map[string]map[string]variant, len(apps))
	for app, byName := range apps {
		out[app] = make(map[string]variant, len(byName))
		for name, v := range byName {
			out[app][name] = variant{Repository: v.Repository, Tag: v.Tag, Digest: v.Digest}
		}
	}
	return out, nil
}

// variantReason: how many app images moved, and the reason to refuse when one did not move
// the way a release may. A patch, minor or digest change is a move (renovate.json merges an app
// minor on main); a major tag, a changed repository, or an added or removed app or variant is not.
func variantReason(oldApps, newApps map[string]map[string]variant) (int, string) {
	moved := 0
	for _, key := range unionKeys(oldApps, newApps) {
		app, name := key.app, key.name
		oldV, inOld := oldApps[app][name]
		newV, inNew := newApps[app][name]
		switch {
		case !inNew:
			return 0, "variant " + key.String() + " was removed"
		case !inOld:
			return 0, "variant " + key.String() + " was added"
		case oldV.Repository != newV.Repository:
			return 0, "variant " + key.String() + ": the repository changed"
		case oldV.Tag == newV.Tag && oldV.Digest == newV.Digest:
			continue
		case oldV.Tag == newV.Tag:
			moved++ // digest-only
		default:
			switch classify(oldV.Tag, newV.Tag) {
			case bumpPatch, bumpMinor:
				moved++
			case bumpMajor:
				return 0, "variant " + key.String() + ": " + oldV.Tag + " -> " + newV.Tag + " is a major bump"
			default:
				return 0, "variant " + key.String() + ": " + oldV.Tag + " -> " + newV.Tag + " is not a patch, minor or digest bump"
			}
		}
	}
	return moved, ""
}

// parsePins reads platform.yaml as key -> scalar: a version, a whole image reference, or a
// k0s asset checksum, one key per component with its inline `# renovate:` marker.
func parsePins(b []byte) (map[string]string, error) {
	var doc map[string]any
	if err := yaml.Unmarshal(b, &doc); err != nil {
		return nil, err
	}
	out := make(map[string]string, len(doc))
	for k, v := range doc {
		out[k] = scalar(v)
	}
	return out, nil
}

func scalar(v any) string {
	switch t := v.(type) {
	case nil:
		return ""
	case string:
		return t
	default:
		return fmt.Sprint(t)
	}
}

// isK0sSumKey: a platform.yaml key pinning a k0s asset checksum rather than a version. A
// checksum move is not a downgrade, it is another release's bytes.
func isK0sSumKey(key string) bool {
	return strings.HasPrefix(key, "k0sSHA256")
}

// pinReason: how many pins moved, and the reason to refuse when one moved past a minor, or past
// a patch for k0s (a Kubernetes minor, which no CI job boots) or a 0.x pin (semver's breaking
// position). The
// k0s sums add nothing -- a k0s bump is counted once on the k0s line -- and sums that move
// without that line are refused, since they would describe an unpinned release.
func pinReason(oldPins, newPins map[string]string) (int, string) {
	moved := 0
	for _, key := range sortedKeys(oldPins, newPins) {
		oldV, inOld := oldPins[key]
		newV, inNew := newPins[key]
		switch {
		case !inNew:
			return 0, "pin " + key + " was removed"
		case !inOld:
			return 0, "pin " + key + " was added"
		case oldV == newV:
			continue
		}
		if isK0sSumKey(key) {
			// A checksum describes the k0s release above it, so it moves with that line.
			if oldPins["k0s"] == newPins["k0s"] {
				return 0, "pin " + key + " changed and the k0s version did not: the sums are of that release's asset, so they move with the k0s line or not at all"
			}
			continue
		}
		switch classify(pinVersion(oldV), pinVersion(newV)) {
		case bumpNone:
			moved++ // the version did not move: only the digest did
		case bumpPatch:
			moved++
		case bumpMinor:
			if key == "k0s" {
				return 0, "pin k0s: " + oldV + " -> " + newV + " is a minor bump: a Kubernetes minor, and no CI job boots k0s"
			}
			if preOne(pinVersion(oldV)) {
				return 0, "pin " + key + ": " + oldV + " -> " + newV + " is a minor bump of a 0.x version, which semver lets break"
			}
			moved++
		case bumpMajor:
			return 0, "pin " + key + ": " + oldV + " -> " + newV + " is a major bump"
		default:
			return 0, "pin " + key + ": " + oldV + " -> " + newV + " is not a patch, minor or digest bump"
		}
	}
	return moved, ""
}

// pinVersion: the image tag when the value is a whole reference, the value otherwise.
func pinVersion(value string) string {
	ref := value
	if i := strings.Index(ref, "@"); i >= 0 {
		ref = ref[:i]
	}
	if i := strings.LastIndex(ref, ":"); i >= 0 && strings.Contains(ref[:i], "/") {
		return ref[i+1:]
	}
	return ref
}

// preOne reports whether a version is 0.x, where a minor is semver's breaking change.
func preOne(v string) bool {
	sv, err := semver.NewVersion(v)
	return err == nil && sv.Major() == 0
}

// bump is how one tag or pin moved between two releases.
type bump int

const (
	// bumpNone is an unchanged value: it names the same version and digest.
	bumpNone bump = iota
	// bumpPatch is a patch-level move, the first two components unchanged -- Renovate's own
	// rule for a docker tag (dist/workers/repository/process/lookup/update-type.js): major is
	// the first component, minor the second, and anything else is a patch. So 5.0.0.2907 ->
	// 5.0.0.2910 is a patch, which is what lets it automerge.
	bumpPatch
	// bumpMinor is the second component moving; bumpMajor is the first.
	bumpMinor
	bumpMajor
	// bumpOther is a move this program will not call a bump: a non-numeric tag, a
	// downgrade, or a tag it cannot parse.
	bumpOther
)

// classify names how newTag moves from oldTag, the way Renovate would.
func classify(oldTag, newTag string) bump {
	if oldTag == newTag {
		return bumpNone
	}
	oldParts, newParts := numericParts(oldTag), numericParts(newTag)
	if len(oldParts) == 0 || len(newParts) == 0 {
		return bumpOther
	}
	if compareParts(newParts, oldParts) <= 0 {
		return bumpOther // not an update: a downgrade or a sideways move
	}
	if section(oldParts, 0) != section(newParts, 0) {
		return bumpMajor
	}
	if section(oldParts, 1) != section(newParts, 1) {
		return bumpMinor
	}
	return bumpPatch
}

// numericParts reads a version's leading dot-separated numbers: 1.2.3 is [1 2 3],
// v1.37.2+k0s.1 is [1 37 2]. A leading "v" and any metadata are not part of them, and a
// tag that names no number is not a version this program reasons about.
func numericParts(v string) []int {
	s := strings.TrimPrefix(v, "v")
	if i := strings.IndexAny(s, "-+"); i >= 0 {
		s = s[:i]
	}
	if s == "" {
		return nil
	}
	parts := make([]int, 0, 4)
	for _, p := range strings.Split(s, ".") {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil
		}
		parts = append(parts, n)
	}
	return parts
}

func section(parts []int, i int) int {
	if i < len(parts) {
		return parts[i]
	}
	return 0
}

// compareParts orders two component lists, missing components as zero.
func compareParts(a, b []int) int {
	n := len(a)
	if len(b) > n {
		n = len(b)
	}
	for i := 0; i < n; i++ {
		if section(a, i) != section(b, i) {
			return section(a, i) - section(b, i)
		}
	}
	return 0
}

// variantKey names one app variant, for a reason line.
type variantKey struct{ app, name string }

func (k variantKey) String() string { return k.app + "." + k.name }

// display names a variant for a release body: an app's default variant is the
// app, anything else carries its variant name.
func (k variantKey) display() string {
	if k.name == "default" {
		return k.app
	}
	return k.String()
}

// unionKeys is every app variant in either file, sorted, so a reason line is
// stable and an added or removed variant is seen.
func unionKeys(a, b map[string]map[string]variant) []variantKey {
	seen := map[variantKey]bool{}
	var keys []variantKey
	for _, m := range []map[string]map[string]variant{a, b} {
		for app, byName := range m {
			for name := range byName {
				k := variantKey{app, name}
				if !seen[k] {
					seen[k] = true
					keys = append(keys, k)
				}
			}
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	return keys
}

func sortedKeys(a, b map[string]string) []string {
	seen := map[string]bool{}
	var keys []string
	for _, m := range []map[string]string{a, b} {
		for k := range m {
			if !seen[k] {
				seen[k] = true
				keys = append(keys, k)
			}
		}
	}
	sort.Strings(keys)
	return keys
}

// movedImages is the app images that moved between two variants.yaml files, one
// line each, for the s5n release's body.
func movedImages(oldVariants, newVariants []byte) ([]string, error) {
	oldApps, err := parseVariants(oldVariants)
	if err != nil {
		return nil, err
	}
	newApps, err := parseVariants(newVariants)
	if err != nil {
		return nil, err
	}
	var moved []string
	for _, key := range unionKeys(oldApps, newApps) {
		oldV, inOld := oldApps[key.app][key.name]
		newV, inNew := newApps[key.app][key.name]
		switch {
		case !inOld:
			moved = append(moved, fmt.Sprintf("%s: added (%s:%s)", key.display(), newV.Repository, newV.Tag))
		case !inNew:
			moved = append(moved, fmt.Sprintf("%s: removed", key.display()))
		case oldV == newV:
			continue
		case oldV.Tag == newV.Tag:
			moved = append(moved, fmt.Sprintf("%s: %s digest updated", key.display(), oldV.Tag))
		default:
			moved = append(moved, fmt.Sprintf("%s: %s -> %s", key.display(), oldV.Tag, newV.Tag))
		}
	}
	return moved, nil
}

// allImages is every app image in one variants.yaml, for a first release, when
// there is no previous tag to diff against.
func allImages(apps map[string]map[string]variant) []string {
	var keys []variantKey
	for app, byName := range apps {
		for name := range byName {
			keys = append(keys, variantKey{app, name})
		}
	}
	sort.Slice(keys, func(i, j int) bool { return keys[i].String() < keys[j].String() })
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		v := apps[k.app][k.name]
		if v.Tag == "" {
			out = append(out, fmt.Sprintf("%s: %s (the chart's appVersion)", k.display(), v.Repository))
			continue
		}
		out = append(out, fmt.Sprintf("%s: %s:%s", k.display(), v.Repository, v.Tag))
	}
	return out
}

// movedPins is the platform pins that moved between two platform.yaml files,
// one line each, for the s5n release's body: a platform bump ships in the chart
// like an image, so the release has to say which pins a user's update brings.
func movedPins(oldPlatform, newPlatform []byte) ([]string, error) {
	oldPins, err := parsePins(oldPlatform)
	if err != nil {
		return nil, err
	}
	newPins, err := parsePins(newPlatform)
	if err != nil {
		return nil, err
	}
	var moved []string
	for _, key := range sortedKeys(oldPins, newPins) {
		oldV, inOld := oldPins[key]
		newV, inNew := newPins[key]
		switch {
		case !inOld:
			moved = append(moved, fmt.Sprintf("%s: added (%s)", key, newV))
		case !inNew:
			moved = append(moved, fmt.Sprintf("%s: removed", key))
		case oldV == newV:
			continue
		case isK0sSumKey(key):
			// The k0s line above already says which release the user gets,
			// and the sums are of that release's asset: a line of hex in the
			// body would say nothing a reader could act on.
			continue
		case pinVersion(oldV) == pinVersion(newV):
			moved = append(moved, fmt.Sprintf("%s: %s digest updated", key, pinVersion(oldV)))
		default:
			moved = append(moved, fmt.Sprintf("%s: %s -> %s", key, pinVersion(oldV), pinVersion(newV)))
		}
	}
	return moved, nil
}

// allPins is every pin in one platform.yaml, for a first release.
func allPins(pins map[string]string) []string {
	keys := make([]string, 0, len(pins))
	for k := range pins {
		if isK0sSumKey(k) {
			continue // a checksum, not a version: the k0s line is the pin
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		out = append(out, fmt.Sprintf("%s: %s", k, pinVersion(pins[k])))
	}
	return out
}
