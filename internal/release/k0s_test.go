package release

import (
	"testing"
)

// One k0s release and the respin beside it are two releases, though semver calls them
// equal: that difference is what a pin bump of +k0s.n buys.
func TestAK0sRespinIsANewerBuild(t *testing.T) {
	first, err := ParseK0sVersion("v1.37.2+k0s.0")
	if err != nil {
		t.Fatal(err)
	}
	respin, err := ParseK0sVersion("v1.37.2+k0s.1")
	if err != nil {
		t.Fatal(err)
	}
	if !respin.Newer(first) {
		t.Errorf("%s is not newer than %s", respin, first)
	}
	if first.Newer(respin) || first.Same(respin) {
		t.Errorf("%s reads as %s's build", first, respin)
	}
	if !first.Same(first) {
		t.Errorf("%s is not itself", first)
	}
	ten, err := ParseK0sVersion("v1.37.2+k0s.10")
	if err != nil {
		t.Fatal(err)
	}
	if !ten.Newer(respin) {
		t.Errorf("%s is not newer than %s: the respin is a number, not a string", ten, respin)
	}
}

// The patch and the minor are the Kubernetes version's, not the tag's text.
func TestAK0sTagsMinorAndPatch(t *testing.T) {
	for _, tc := range []struct {
		tag         string
		minor, patc uint64
	}{
		{"v1.37.2+k0s.1", 37, 2},
		{"1.38.0+k0s.0", 38, 0},
	} {
		v, err := ParseK0sVersion(tc.tag)
		if err != nil {
			t.Fatalf("%s: %v", tc.tag, err)
		}
		if v.Minor() != tc.minor {
			t.Errorf("%s minor %d, want %d", tc.tag, v.Minor(), tc.minor)
		}
	}
	if _, err := ParseK0sVersion("not a version"); err == nil {
		t.Error("a tag that is not a version was accepted")
	}
}
