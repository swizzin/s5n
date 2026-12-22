package jellyfin

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/swizzin/s5n/internal/migrate/rewrite"
)

// https://github.com/swizzin/swizzin/blob/master/scripts/install/jellyfin.sh writes these.
func TestSwizzinsForcedHTTPSIsTurnedOff(t *testing.T) {
	dir := t.TempDir()
	file := filepath.Join(dir, filepath.FromSlash(networkFile))
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		t.Fatal(err)
	}
	source := "<NetworkConfiguration>\n  <RequireHttps>true</RequireHttps>\n  <EnableHttps>true</EnableHttps>\n  <EnableIPV4>true</EnableIPV4>\n  <CertificatePath>/home/alice/.ssl/alice.pfx</CertificatePath>\n  <BaseUrl>/jellyfin</BaseUrl>\n</NetworkConfiguration>\n"
	if err := os.WriteFile(file, []byte(source), 0o644); err != nil {
		t.Fatal(err)
	}
	in := rewrite.Input{App: "jellyfin", Dir: dir}
	a := &analysis{app: in.App, in: in}
	if err := a.network(in); err != nil {
		t.Fatal(err)
	}
	if raw, _ := os.ReadFile(file); string(raw) != source {
		t.Fatal("the check pass changed the file")
	}
	if err := a.writeLibraries(); err != nil {
		t.Fatal(err)
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"<RequireHttps>false<", "<EnableHttps>false<", "<EnableIPV4>true<", "<CertificatePath />", "<BaseUrl />"} {
		if !strings.Contains(string(raw), want) {
			t.Errorf("network.xml lacks %s:\n%s", want, raw)
		}
	}
	again := &analysis{app: in.App, in: in}
	if err := again.network(in); err != nil || len(again.libraryEdits) != 0 {
		t.Fatalf("a second pass found %d edits, err %v", len(again.libraryEdits), err)
	}
}
