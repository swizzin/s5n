package apply

import (
	"strings"
	"testing"
	"time"
)

// The default confirm screen and its apply report list every adopted root with
// its container path, the copy note for an extra mount, and the widened-root
// reason.
func TestConfirmScreenAndReportListDataRoots(t *testing.T) {
	s := Summary{
		Roots: []DataRoot{
			{Host: "/srv", Container: "/data", Why: "the data root is /srv, not /srv/library, because qbittorrent stored /other"},
			{Host: "/mnt/disk2", Container: "/data/disk2", Copy: true},
		},
		Renames: []string{"library/Downloads to downloads"},
	}

	var grouped strings.Builder
	g := s.Grouped()
	for _, block := range g.Blocks {
		grouped.WriteString(block.Title + "\n")
		for _, row := range block.Rows {
			grouped.WriteString(row.Name + " " + strings.Join(row.Facts, " ") + "\n")
		}
	}
	for _, want := range []string{"/srv → /data", "/mnt/disk2 → /data/disk2", "will copy on import, not hardlink", "the data root is /srv"} {
		if !strings.Contains(grouped.String(), want) {
			t.Errorf("the confirm screen does not say %q:\n%s", want, grouped.String())
		}
	}
	text := s.Report("final", "/x/migrate-final.tar.gz", time.Now().UTC(), "test").Text()
	for _, want := range []string{"/srv", "/mnt/disk2", "/data/disk2", "will copy on import, not hardlink", "the data root is /srv"} {
		if !strings.Contains(text, want) {
			t.Errorf("the apply report does not say %q:\n%s", want, text)
		}
	}
}
