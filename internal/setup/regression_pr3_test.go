package setup

import "testing"

func TestAdoptingUnattendedCreatesMissingTargetRoots(t *testing.T) {
	h := newHarness(t)
	h.host.dirs["/home"] = true
	opts := h.migrating(map[string]string{
		"domain":   "box.example.com",
		"login":    "alice",
		"password": h.passwordFile(t),
		"config":   "/home/s5n/alice/config",
	})
	opts.DataPath = "/home/s5n/alice/data"
	opts.Unattended = true
	if _, err := h.run(opts); err != nil {
		t.Fatalf("unattended adopting migration refused missing target roots: %v\n%s", err, h.out)
	}
	for _, dir := range []string{"/home/s5n/alice/data", "/home/s5n/alice/config"} {
		if !h.host.dirs[dir] {
			t.Errorf("%s was not created", dir)
		}
	}
}
