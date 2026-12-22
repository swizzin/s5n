package release

import (
	"fmt"
	"sort"
	"strings"

	"github.com/Masterminds/semver/v3"
)

// VersionSkip is a release passed over for a newer min-box; a user who asked
// for the newest is owed the reason.
type VersionSkip struct {
	Version string
	MinBox  string
}

// Published is one released tag and the two annotations box plans with. An OCI
// tag knows nothing about which release may follow which, so this is read from
// the archive, one cached pull per version (see Releases).
type Published struct {
	// Version is the published tag, equal to the chart's version.
	Version string
	// MinBox and UpgradeFrom are the annotations; empty means no floor.
	MinBox      string
	UpgradeFrom string
}

// parseVersion reads one version the way semver orders it. A leading "v" is
// accepted, because a tag may carry one.
func parseVersion(v string) (*semver.Version, error) {
	return semver.NewVersion(v)
}

// ParseStrictVersion reads one release version with strict semver rules: a
// leading "v" or missing components are not accepted. Release tag and cut
// checks use this; SelectVersion keeps its looser parser for published tags.
func ParseStrictVersion(v string) (*semver.Version, error) {
	return semver.StrictNewVersion(v)
}

// NewestStableTag returns the highest stable semver tag in tags carrying prefix,
// or "" when none exists. Only strict versions count (coerced tags such as v0.9
// or 0.9 are skipped), prereleases are skipped, semver precedence orders them,
// equal-precedence tags break by tag name, and exclude is left out.
func NewestStableTag(tags []string, prefix, exclude string) string {
	var best *semver.Version
	bestTag := ""
	for _, raw := range tags {
		tag := strings.TrimSpace(raw)
		if tag == "" || tag == exclude {
			continue
		}
		version, ok := strings.CutPrefix(tag, prefix)
		if !ok {
			continue
		}
		v, err := ParseStrictVersion(version)
		if err != nil || v.Prerelease() != "" {
			continue
		}
		if best == nil || v.GreaterThan(best) {
			best, bestTag = v, tag
		} else if v.Equal(best) && tag > bestTag {
			bestTag = tag
		}
	}
	return bestTag
}

func OffersTo(boxVersion string, v *semver.Version) bool {
	if v.Prerelease() == "" {
		return true
	}
	own, err := semver.NewVersion(boxVersion)
	if err != nil || IsDevVersion(boxVersion) || own.Prerelease() == "" {
		return false
	}
	return own.Major() == v.Major() && own.Minor() == v.Minor() && own.Patch() == v.Patch()
}

// SelectVersion picks the newest release this box can use. Ordering is semver,
// not string order; non-versions are ignored, and so is what OffersTo refuses. minBoxOf pulls one release's annotation, and an
// error stops selection rather than falling through to an older release.
// exclude names releases a step failed on: treated as absent, not refused.
func SelectVersion(tags []string, boxVersion string, minBoxOf func(version string) (string, error), exclude func(version string) bool) (string, []VersionSkip, error) {
	type release struct {
		tag     string
		version *semver.Version
	}
	var releases []release
	for _, tag := range tags {
		v, err := semver.NewVersion(tag)
		if err != nil {
			continue
		}
		if !OffersTo(boxVersion, v) {
			continue
		}
		releases = append(releases, release{tag: tag, version: v})
	}
	sort.SliceStable(releases, func(i, j int) bool {
		if c := releases[i].version.Compare(releases[j].version); c != 0 {
			return c > 0
		}
		return releases[i].tag > releases[j].tag
	})
	if len(releases) == 0 {
		return "", nil, fmt.Errorf("no published release is a version box can install")
	}

	var skipped []VersionSkip
	excluded := 0
	for _, r := range releases {
		if exclude != nil && exclude(r.tag) {
			excluded++
			continue
		}
		minBox, err := minBoxOf(r.tag)
		if err != nil {
			return "", skipped, err
		}
		if minBox == "" || IsDevVersion(boxVersion) {
			return r.tag, skipped, nil
		}
		floor, err := semver.NewVersion(minBox)
		if err != nil {
			return "", skipped, fmt.Errorf("release %s: annotation %s %q is not a version: %v",
				r.tag, MinBoxAnnotation, minBox, err)
		}
		own, err := semver.NewVersion(boxVersion)
		if err != nil {
			return "", skipped, fmt.Errorf("box version %q is not a version: %v", boxVersion, err)
		}
		if own.LessThan(floor) {
			skipped = append(skipped, VersionSkip{Version: r.tag, MinBox: minBox})
			continue
		}
		return r.tag, skipped, nil
	}
	if excluded == len(releases) {
		return "", skipped, fmt.Errorf("every published release has already failed on this box")
	}
	return "", skipped, fmt.Errorf("every published release needs a newer box than %s", boxVersion)
}
