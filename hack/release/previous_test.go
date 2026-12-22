package main

import (
	"testing"

	"github.com/swizzin/s5n/hack/internal/releasefiles"
)

// TestStableTag is the previous stable tag selection: semver precedence, not
// version sort; prereleases and non-versions skipped; exclude honored.
func TestStableTag(t *testing.T) {
	tests := []struct {
		name    string
		tags    []string
		prefix  string
		exclude string
		want    string
	}{
		{
			name:   "stable and rc tags: the rc above stable is skipped",
			tags:   []string{"s5n-v0.8.4", "s5n-v0.8.35", "s5n-v0.9.0-rc.1", "s5n-v0.9.0-rc.2"},
			prefix: tagPrefix,
			want:   "s5n-v0.8.35",
		},
		{
			name:   "semver orders 0.10.0 above 0.9.0",
			tags:   []string{"s5n-v0.9.0", "s5n-v0.10.0"},
			prefix: tagPrefix,
			want:   "s5n-v0.10.0",
		},
		{
			name:   "build metadata is a stable release",
			tags:   []string{"s5n-v0.8.35", "s5n-v0.9.0+build"},
			prefix: tagPrefix,
			want:   "s5n-v0.9.0+build",
		},
		{
			name:   "build metadata alone is stable",
			tags:   []string{"s5n-v0.9.0+build"},
			prefix: tagPrefix,
			want:   "s5n-v0.9.0+build",
		},
		{
			name:    "the tag being released is excluded",
			tags:    []string{"s5n-v0.8.35", "s5n-v0.9.0-rc.1", "s5n-v0.9.0"},
			prefix:  tagPrefix,
			exclude: "s5n-v0.9.0",
			want:    "s5n-v0.8.35",
		},
		{
			name:   "non-version tags are skipped",
			tags:   []string{"s5n-v-next", "s5n-v0.9", "s5n-vv0.9.0", "s5n-v0.9.0.1", "s5n-v0.8.35"},
			prefix: tagPrefix,
			want:   "s5n-v0.8.35",
		},
		{
			name:   "a prerelease with build metadata is skipped",
			tags:   []string{"s5n-v0.8.35", "s5n-v0.9.0-rc.1+build"},
			prefix: tagPrefix,
			want:   "s5n-v0.8.35",
		},
		{
			name:   "only prereleases leaves no stable tag",
			tags:   []string{"s5n-v0.9.0-rc.1", "s5n-v0.9.0-rc.2"},
			prefix: tagPrefix,
		},
		{
			name:   "no tags leaves no stable tag",
			prefix: tagPrefix,
		},
		{
			name:   "box family skips its rc tags too",
			tags:   []string{"box-v0.8.35", "box-v0.9.0-rc.1"},
			prefix: boxTagPrefix,
			want:   "box-v0.8.35",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := releasefiles.NewestStableTag(tt.tags, tt.prefix, tt.exclude); got != tt.want {
				t.Fatalf("NewestStableTag = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestPreviousTagFromGit drives the git wrapper over a fixture history carrying a
// stable tag below rc tags, and over a history with no stable tag.
func TestPreviousTagFromGit(t *testing.T) {
	dir := seedRepo(t)
	writeFile(t, dir, variantsFile, variantsYAML("5.0.0.2910", hex64("a")))
	commitAll(t, dir, "chore(deps): update sonarr to 5.0.0.2910")
	gitIn(t, dir, "tag", "s5n-v0.9.0-rc.1")
	gitIn(t, dir, "tag", "s5n-v0.9.0-rc.2")
	gitIn(t, dir, "tag", "box-v0.9.0-rc.1")

	tag, err := planner{root: dir}.previousTag(tagPrefix, "")
	if err != nil {
		t.Fatalf("previousTag: %v", err)
	}
	if tag != "s5n-v0.2.0" {
		t.Fatalf("previousTag = %q, want s5n-v0.2.0 (rc tags skipped)", tag)
	}
	tag, err = planner{root: dir}.previousTag(tagPrefix, "s5n-v0.2.0")
	if err != nil {
		t.Fatalf("previousTag (excluded): %v", err)
	}
	if tag != "" {
		t.Fatalf("previousTag excluding the only stable tag = %q, want empty", tag)
	}
	tag, err = planner{root: dir}.previousTag(boxTagPrefix, "")
	if err != nil {
		t.Fatalf("previousTag (box): %v", err)
	}
	if tag != "" {
		t.Fatalf("previousTag(box) = %q, want empty when only an rc exists", tag)
	}
}

// TestFamilyTagPrefix: only the two release families are accepted.
func TestFamilyTagPrefix(t *testing.T) {
	for family, want := range map[string]string{"s5n": "s5n-v", "box": "box-v"} {
		got, err := familyTagPrefix(family)
		if err != nil || got != want {
			t.Fatalf("familyTagPrefix(%q) = %q, %v; want %q", family, got, err, want)
		}
	}
	if _, err := familyTagPrefix("other"); err == nil {
		t.Fatal("familyTagPrefix accepted a family that is neither s5n nor box")
	}
}
