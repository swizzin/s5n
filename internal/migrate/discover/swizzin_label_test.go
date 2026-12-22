package discover

import "testing"

func TestTwoFoldersOfOneNameAreToldApart(t *testing.T) {
	taken := map[string]bool{}
	for _, c := range [][2]string{
		{"/home/alice/Downloads", "downloads"},
		{"/home/alice/nzbget/downloads", "nzbget"},
		{"/home/alice/downloads", "downloads-2"},
	} {
		if got := swizzinLabel(c[0], "/home/alice", taken); got != c[1] {
			t.Errorf("%s is %s, want %s", c[0], got, c[1])
		}
	}
}
