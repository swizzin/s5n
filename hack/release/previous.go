package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/Masterminds/semver/v3"
)

// previousTagCmd prints the newest stable tag of one release family, or nothing
// with a note on stderr when the family has no stable tag.
func previousTagCmd(args []string) error {
	fs := flag.NewFlagSet("previous-tag", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	family := fs.String("family", "s5n", "tag family: s5n or box")
	exclude := fs.String("exclude", "", "the tag being released, left out of the lookup")
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("previous-tag takes --family and --exclude, no positional arguments")
	}
	prefix, err := familyTagPrefix(*family)
	if err != nil {
		return err
	}
	tag, err := planner{root: "."}.previousTag(prefix, strings.TrimSpace(*exclude))
	if err != nil {
		return err
	}
	if tag == "" {
		fmt.Fprintf(os.Stderr, "no previous stable %s* tag\n", prefix)
		return nil
	}
	fmt.Println(tag)
	return nil
}

// familyTagPrefix maps the two release families to their tag prefixes.
func familyTagPrefix(family string) (string, error) {
	switch family {
	case "s5n":
		return tagPrefix, nil
	case "box":
		return boxTagPrefix, nil
	}
	return "", fmt.Errorf("family %q: only s5n or box", family)
}

// previousTag is the newest stable (non-prerelease) semver tag of one family, or
// empty when none exists.
func (p planner) previousTag(prefix, exclude string) (string, error) {
	out, err := p.git("tag", "--list", prefix+"*")
	if err != nil {
		return "", err
	}
	return stableTag(strings.Fields(out), prefix, exclude), nil
}

// stableTag picks the highest stable semver tag of one family from tags: strict
// semver versions only (coerced tags such as v0.9 or 0.9 are not versions) and
// prereleases are skipped, semver precedence orders them, and exclude is left out.
func stableTag(tags []string, prefix, exclude string) string {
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
		v, err := semver.StrictNewVersion(version)
		if err != nil || v.Prerelease() != "" {
			continue
		}
		if best == nil || v.GreaterThan(best) {
			best, bestTag = v, tag
		} else if v.Equal(best) && tag > bestTag {
			// Equal precedence (build metadata): pick deterministically by tag.
			bestTag = tag
		}
	}
	return bestTag
}
