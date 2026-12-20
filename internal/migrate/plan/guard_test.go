package plan

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseRefusesADataRootHoldingCredentials(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, ".config", "box"), 0o755); err != nil {
		t.Fatal(err)
	}
	src := fmt.Sprintf("version: 3\ndata:\n  - {root: %s}\napps: {}\n", dir)
	_, err := Parse([]byte(src))
	if err == nil {
		t.Fatal("Parse accepted a data root holding .config/box")
	}
	for _, want := range []string{dir, ".config/box", "repointing each app's paths to them", "swizzin reader does the move itself"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("refusal = %v, want %q", err, want)
		}
	}
}
