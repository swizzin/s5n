// Command release decides whether a push to a release branch may cut a chart release, and writes
// the body of the release it cuts.
//
// A release is cut on a push to a release branch, after CI is green (docs/box.md, "Where a release
// lives"). The decision is whether the net change since the last s5n-v* tag is only bumps of
// charts/s5n/variants.yaml or charts/s5n/platform.yaml: any upgrade of a tag, pin or digest,
// since what Renovate does not merge by itself (a major, a k0s minor, a 0.x pin's minor) reached
// the branch through the maintainer's merge. Anything else -- an added or removed variant or pin, a
// changed repository, a downgrade, any other file -- waits for the maintainer's own tag. CI,
// docs and tests are passed over: no artifact an automatic release publishes is built from them.
//
// The decision is a pure function over the changed paths and the two files at the tag and
// at HEAD (decide.go), so the case table is the test; a thin git wrapper builds those
// inputs. It is a hack because the decision belongs to the release workflow, which cannot
// unit-test itself.
//
// Usage:
//
//	release decide              the push's verdict, KEY=VALUE on stdout
//	release previous-tag        the newest stable tag of a family, s5n-v* or box-v*
//	release notes PREV NEW      the s5n-v* release body between two refs
//	release notes --all REF     every app image and platform pin a ref ships
//	release images BASE HEAD    whether a pull request only bumps those files
//	release floors              check the chart's min-box and upgrade-from and box's install floor
//	release older               refuse images and pins older than the last stable release's
//	release bump                raise every pin Renovate manages, for the go and chart jobs
//
// images is what a pull request into a release branch runs when it may be an image bump (see
// docs/box.md, "Automatic chart releases"); floors is what a cut and every pull request
// run against the chart's two stated floors and box's install floor (docs/box.md, "A
// minimum box version", "An install floor").
package main

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"
)

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "decide":
		if len(os.Args) != 2 {
			usage()
		}
		err = decideCmd()
	case "previous-tag":
		err = previousTagCmd(os.Args[2:])
	case "notes":
		err = notesCmd(os.Args[2:])
	case "images":
		err = imagesCmd(os.Args[2:])
	case "bump":
		err = bumpCmd(os.Args[2:])
	case "older":
		err = olderCmd(os.Args[2:])
	case "floors":
		if len(os.Args) != 2 {
			usage()
		}
		err = floorsCmd()
	case "prep-tag":
		err = prepTagCmd()
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "release:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: release decide | release previous-tag [--family s5n|box] [--exclude <tag>] | release notes <prev-ref> <new-ref> | release notes --all <ref> | release images <base> <head> | release older [--exclude <tag>] | release floors | release bump")
	os.Exit(2)
}

// decideCmd prints the verdict as KEY=VALUE on stdout, for $GITHUB_OUTPUT, and the reason
// on stderr, where it is the job's log.
func decideCmd() error {
	p := planner{root: "."}
	d, err := p.decide()
	if err != nil {
		return err
	}
	fmt.Fprintln(os.Stderr, d.Reason)
	out, err := p.decisionOutput(d)
	if err != nil {
		return err
	}
	fmt.Print(out)
	return nil
}

// decisionOutput is the decision as the lines $GITHUB_OUTPUT takes. `since` is the tag the
// diff is from: a run that scopes by that diff (test.yaml's changes job) asks the
// decision's own range, rather than naming a tag a second time.
// `inert` is printed only for an inert-only range, so an absent line is never read as one.
func (p planner) decisionOutput(d Decision) (string, error) {
	var b strings.Builder
	fmt.Fprintf(&b, "release=%t\nversion=%s\n", d.Release, d.Version)
	tag, _, err := p.lastTag()
	if err != nil {
		return "", err
	}
	if tag != "" {
		fmt.Fprintf(&b, "since=%s\n", tag)
	}
	if d.Inert {
		b.WriteString("inert=true\n")
	}
	fmt.Fprintf(&b, "reason=%s\n", d.Reason)
	return b.String(), nil
}

// planner reads git history from a working tree: "" for the command, a temp dir for a test.
type planner struct {
	root string
}

func (p planner) git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = p.root
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("git %s: %v: %s", strings.Join(args, " "), err, msg)
		}
		return "", fmt.Errorf("git %s: %w", strings.Join(args, " "), err)
	}
	return stdout.String(), nil
}

// decide builds the decision's inputs from git: the last tag, the paths that differ since
// it, and both files at each side.
func (p planner) decide() (Decision, error) {
	tag, version, err := p.lastTag()
	if err != nil {
		return Decision{}, err
	}
	if tag == "" {
		return decideRange(nil, nil, nil, nil, nil, "")
	}
	changed, err := p.changedSince(tag)
	if err != nil {
		return Decision{}, err
	}
	files, err := p.releaseFiles(tag)
	if err != nil {
		return Decision{}, err
	}
	return decideRange(changed, files[0], files[1], files[2], files[3], version)
}

func (p planner) releaseFiles(tag string) (files [4][]byte, err error) {
	for i, side := range [4]struct{ ref, file string }{
		{tag, variantsFile}, {"HEAD", variantsFile},
		{tag, platformFile}, {"HEAD", platformFile},
	} {
		files[i], err = p.fileAt(side.ref, side.file)
		if err != nil {
			return files, err
		}
	}
	return files, nil
}

// lastTag is the highest stable s5n-v* tag by semver and its version without the
// prefix; empty when the family has never had a stable release.
func (p planner) lastTag() (tag, version string, err error) {
	tag, err = p.previousTag(tagPrefix, "")
	if err != nil {
		return "", "", err
	}
	return tag, strings.TrimPrefix(tag, tagPrefix), nil
}

// changedSince is the net diff between the tag and HEAD, so a merge commit contributes the
// files it actually changed.
func (p planner) changedSince(tag string) ([]string, error) {
	out, err := p.git("diff", "--name-only", tag, "HEAD")
	if err != nil {
		return nil, err
	}
	var paths []string
	for _, line := range strings.Split(out, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			paths = append(paths, line)
		}
	}
	return paths, nil
}

// fileAt is one file's bytes at a ref. A file that did not exist there is empty, not an
// error: platform.yaml only became a chart file with the release that added it.
func (p planner) fileAt(ref, file string) ([]byte, error) {
	if _, err := p.git("cat-file", "-e", ref+":"+file); err != nil {
		return nil, nil
	}
	out, err := p.git("show", ref+":"+file)
	if err != nil {
		return nil, err
	}
	return []byte(out), nil
}

// notesCmd prints the release body: the app images and platform pins that moved between two
// refs, through the decision's own parsers.
func notesCmd(args []string) error {
	if len(args) != 2 {
		usage()
	}
	p := planner{root: "."}
	first, newRef := args[0] == "--all", args[1]
	newVariants, err := p.fileAt(newRef, variantsFile)
	if err != nil {
		return err
	}
	newPlatform, err := p.fileAt(newRef, platformFile)
	if err != nil {
		return err
	}
	apps, err := parseVariants(newVariants)
	if err != nil {
		return fmt.Errorf("%s at %s: %w", variantsFile, newRef, err)
	}
	pins, err := parsePins(newPlatform)
	if err != nil {
		return fmt.Errorf("%s at %s: %w", platformFile, newRef, err)
	}
	if first {
		fmt.Print(body("", allImages(apps), allPins(pins)))
		return nil
	}

	oldVariants, err := p.fileAt(args[0], variantsFile)
	if err != nil {
		return err
	}
	oldPlatform, err := p.fileAt(args[0], platformFile)
	if err != nil {
		return err
	}
	images, err := movedImages(oldVariants, newVariants)
	if err != nil {
		return err
	}
	movedPinsList, err := movedPins(oldPlatform, newPlatform)
	if err != nil {
		return err
	}
	fmt.Print(body(args[0], images, movedPinsList))
	return nil
}

// body is the release's markdown: both sections, so a reader sees what an update brings.
// prev is the previous tag, empty for a first release.
func body(prev string, images, pins []string) string {
	var b strings.Builder
	if prev == "" {
		b.WriteString("The first s5n release: every image and platform pin it ships.\n\n")
	}
	section := func(title string, lines []string) {
		b.WriteString("### " + title + "\n\n")
		if len(lines) == 0 {
			b.WriteString("- none\n")
		}
		for _, l := range lines {
			b.WriteString("- " + l + "\n")
		}
		b.WriteString("\n")
	}
	if prev == "" {
		section("App images", images)
		section("Platform pins", pins)
		return b.String()
	}
	section("App images that moved since "+prev, images)
	section("Platform pins that moved since "+prev, pins)
	return b.String()
}
