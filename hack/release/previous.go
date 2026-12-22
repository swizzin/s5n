package main

import (
	"flag"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/swizzin/s5n/hack/internal/releasefiles"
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
	return releasefiles.NewestStableTag(strings.Fields(out), prefix, exclude), nil
}
