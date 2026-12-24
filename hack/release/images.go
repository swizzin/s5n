package main

import (
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"

	"github.com/swizzin/s5n/hack/internal/releasefiles"
)

// imagesCmd prints whether a pull request's whole change is the two chart files an automatic
// release ships, or files that are inert, as KEY=VALUE for $GITHUB_OUTPUT with the reason on
// stderr.
//
// The workflow asks it of a pull request into a release branch: an image bump is tested on its merge
// ref, scoped by its own diff, against the decision's own file set, not a second list in YAML.
func imagesCmd(args []string) error {
	if len(args) != 2 {
		usage()
	}
	p := planner{root: "."}
	images, reason, err := p.images(args[0], args[1])
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, reason)
	fmt.Printf("images=%t\n", images)
	return nil
}

// images: every path that differs between a pull request's base and head is a file an
// automatic release ships, or one that is inert. The diff is the three-dot one (what the
// branch changed), and an empty diff is nothing to test. Renovate's config is inert: it
// ships nothing, so an inert-only pull request answers true here and the scoped run says
// there is nothing to scope.
func (p planner) images(base, head string) (bool, string, error) {
	base, head = strings.TrimSpace(base), strings.TrimSpace(head)
	if base == "" || head == "" {
		return false, "", errors.New("images needs a base and a head commit")
	}
	out, err := p.git("diff", "--name-only", base+"..."+head)
	if err != nil {
		return false, "", err
	}
	var changed, other []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			changed = append(changed, line)
		}
	}
	for _, path := range changed {
		if !releasefiles.Released[path] && !releasefiles.Inert[path] {
			other = append(other, path)
		}
	}
	switch {
	case len(changed) == 0:
		return false, "the pull request changes nothing", nil
	case len(other) > 0:
		sort.Strings(other)
		return false, "changed " + strings.Join(other, ", ") + " (an image bump moves only " +
			variantsFile + " and " + platformFile + ")", nil
	}
	sort.Strings(changed)
	return true, "only " + strings.Join(changed, ", ") + " changed", nil
}
