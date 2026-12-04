package hostroot

import "testing"

// A second spelling of a path is the bug this package exists to prevent.
func TestPathsAreOneSet(t *testing.T) {
	if RecordPath != Dir+"/"+RecordName || SeedboxDir != Dir+"/"+SeedboxName {
		t.Fatalf("paths drifted: %q %q %q", RecordPath, SeedboxDir, Dir)
	}
}
