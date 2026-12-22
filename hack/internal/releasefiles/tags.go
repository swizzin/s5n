package releasefiles

import (
	"strings"

	"github.com/Masterminds/semver/v3"
)

// NewestStableTag is the highest stable release in tags, or "" when there is none.
func NewestStableTag(tags []string, prefix, exclude string) string {
	var best *semver.Version
	bestTag := ""
	for _, raw := range tags {
		tag := strings.TrimSpace(raw)
		version, ok := strings.CutPrefix(tag, prefix)
		if !ok || tag == exclude {
			continue
		}
		v, err := semver.StrictNewVersion(version)
		if err != nil || v.Prerelease() != "" {
			continue
		}
		if best == nil || v.GreaterThan(best) || (v.Equal(best) && tag > bestTag) {
			best, bestTag = v, tag
		}
	}
	return bestTag
}
