package main

import (
	"strings"
	"testing"
)

// TestImagesIsOnlyTheReleaseFiles pins the question a pull request into a release branch is
// asked: is this branch nothing but an image bump? The set is decide's own, so
// the cases are the same files a release may ship; Renovate's own config is
// inert, so it is passed over wherever it appears; everything else is a refusal.
func TestImagesIsOnlyTheReleaseFiles(t *testing.T) {
	dir := seedRepo(t)
	seed, err := planner{root: dir}.git("rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}
	base := strings.TrimSpace(seed)

	commit := func(t *testing.T, paths map[string][]byte, msg string) string {
		t.Helper()
		for path, data := range paths {
			writeFile(t, dir, path, data)
		}
		commitAll(t, dir, msg)
		out, cerr := planner{root: dir}.git("rev-parse", "HEAD")
		if cerr != nil {
			t.Fatalf("rev-parse: %v", cerr)
		}
		return strings.TrimSpace(out)
	}

	tests := []struct {
		name   string
		paths  map[string][]byte
		images bool
		reason string
	}{
		{
			name:   "an app image patch",
			paths:  map[string][]byte{variantsFile: variantsYAML("5.0.0.2910", hex64("a"))},
			images: true,
			reason: variantsFile,
		},
		{
			name:   "a platform pin patch, beside an image",
			paths:  map[string][]byte{variantsFile: variantsYAML("5.0.0.2911", hex64("a")), platformFile: platformYAML("1.9.3", "0.16.2", "4.39.28")},
			images: true,
			reason: platformFile,
		},
		{
			name:   "a bump with a hand edit beside it",
			paths:  map[string][]byte{variantsFile: variantsYAML("5.0.0.2912", hex64("a")), "internal/foo.go": []byte("package foo\n")},
			images: false,
			reason: "internal/foo.go",
		},
		{
			// Nothing to scope, but the run that scopes by a bump is where that is
			// said: main's own suite skips the e2e either way.
			name:   "Renovate's own config",
			paths:  map[string][]byte{".github/renovate.json": []byte("{}\n")},
			images: true,
			reason: ".github/renovate.json",
		},
		{
			name: "a bump with Renovate's config beside it",
			paths: map[string][]byte{
				variantsFile:            variantsYAML("5.0.0.2913", hex64("a")),
				".github/renovate.json": []byte("{}\n"),
			},
			images: true,
			reason: variantsFile,
		},
		{
			name: "a hand edit beside Renovate's config",
			paths: map[string][]byte{
				"internal/foo.go":       []byte("package foo\n"),
				".github/renovate.json": []byte("{}\n"),
			},
			images: false,
			reason: "internal/foo.go",
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			// Each case is its own branch off the seed: a case that left a file
			// behind would widen the next one's diff.
			gitIn(t, dir, "reset", "-q", "--hard", base)
			head := commit(t, tc.paths, tc.name)
			got, reason, err := planner{root: dir}.images(base, head)
			if err != nil {
				t.Fatalf("images: %v", err)
			}
			if got != tc.images {
				t.Fatalf("images = %v, want %v (%s)", got, tc.images, reason)
			}
			if !strings.Contains(reason, tc.reason) {
				t.Fatalf("reason = %q, want it to name %q", reason, tc.reason)
			}
		})
	}
}

// TestImagesRefusesAnEmptyPullRequest: a branch that changes nothing has no
// bump to test, and the reason says so rather than claiming an image moved.
func TestImagesRefusesAnEmptyPullRequest(t *testing.T) {
	dir := seedRepo(t)
	got, reason, err := planner{root: dir}.images("HEAD", "HEAD")
	if err != nil {
		t.Fatalf("images: %v", err)
	}
	if got {
		t.Fatalf("an empty diff is an image bump: %s", reason)
	}
	if !strings.Contains(reason, "nothing") {
		t.Fatalf("reason = %q, want it to say the pull request changes nothing", reason)
	}
}

// TestImagesIsTheBranchesOwnDiff: the question is what the branch changed, not
// what the base did after it forked. Base moves on with an unrelated commit; the
// branch's own commit is still only the images, so the pull request is a bump.
func TestImagesIsTheBranchesOwnDiff(t *testing.T) {
	dir := seedRepo(t)
	p := planner{root: dir}
	base, err := p.git("rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}
	base = strings.TrimSpace(base)

	gitIn(t, dir, "checkout", "-b", "renovate/app-images")
	writeFile(t, dir, variantsFile, variantsYAML("5.0.0.2910", hex64("a")))
	commitAll(t, dir, "chore(deps): update sonarr to 5.0.0.2910")
	head, err := p.git("rev-parse", "HEAD")
	if err != nil {
		t.Fatalf("rev-parse: %v", err)
	}
	head = strings.TrimSpace(head)

	// The base branch moves on while the pull request is open: a reading that
	// diffed the two tips without their merge base would see that commit too.
	gitIn(t, dir, "checkout", "main")
	writeFile(t, dir, "internal/foo.go", []byte("package foo\n"))
	commitAll(t, dir, "a maintainer's work on main, after the branch forked")

	got, reason, err := p.images(base, head)
	if err != nil {
		t.Fatalf("images: %v", err)
	}
	if !got {
		t.Fatalf("images = false for a branch that only bumps: %s", reason)
	}
}
