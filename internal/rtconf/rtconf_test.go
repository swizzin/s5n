package rtconf

import (
	"strings"
	"testing"
)

// TestSeedRCWritesTheTemplateOnlyWhenAbsent: the file is the person's after the first
// start, so a second run must not put the template back over their edits.
func TestSeedRCWritesTheTemplateOnlyWhenAbsent(t *testing.T) {
	out, changed := SeedRC(nil)
	if !changed {
		t.Fatal("an empty rc was not seeded")
	}
	if !strings.Contains(string(out), "throttle.global_down.max_rate.set_kb") {
		t.Fatalf("the seeded rc has no example a person can uncomment:\n%s", out)
	}
	edited := []byte("# mine\nthrottle.max_peers.normal.set = 42\n")
	again, changed := SeedRC(edited)
	if changed || string(again) != string(edited) {
		t.Fatalf("a person's rc was rewritten: changed=%v\n%s", changed, again)
	}
}

// TestPresetRCIsCanonical016: a command 0.16 renamed or removed would make the daemon
// refuse its own rc at start, so every line is one the pinned build answers to.
func TestPresetRCIsCanonical016(t *testing.T) {
	renamed := []string{
		"network.port_range", "network.port_random", "execute2", "schedule2",
		"schedule_remove2", "d.multicall2", "group2.seeding",
	}
	for _, name := range Presets() {
		rc, err := PresetRC(name)
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		if !strings.Contains(string(rc), "# box preset "+name) {
			t.Errorf("%s: no header naming the preset:\n%s", name, rc)
		}
		for _, line := range strings.Split(string(rc), "\n") {
			line = strings.TrimSpace(line)
			if line == "" || strings.HasPrefix(line, "#") {
				continue
			}
			key, _, ok := strings.Cut(line, " = ")
			if !ok || !strings.HasSuffix(key, ".set") {
				t.Errorf("%s: %q is not a 0.16 setter line", name, line)
			}
			for _, old := range renamed {
				if strings.HasPrefix(key, old) {
					t.Errorf("%s: %q uses a name 0.16 renamed", name, key)
				}
			}
		}
	}
}

// TestPresetsDiffer: three names that wrote the same file would be one preset and two
// ways of saying it.
func TestPresetsDiffer(t *testing.T) {
	seen := map[string]string{}
	for _, name := range Presets() {
		rc, err := PresetRC(name)
		if err != nil {
			t.Fatal(err)
		}
		body := string(rc)
		if other, dup := seen[body]; dup {
			t.Fatalf("%s and %s write the same rc", name, other)
		}
		seen[body] = name
	}
}

func TestPresetRefusesUnknownName(t *testing.T) {
	if _, err := PresetRC("20g"); err == nil || !strings.Contains(err.Error(), "light") {
		t.Fatalf("an unknown preset answered %v, want the names it may choose", err)
	}
	if err := ValidatePreset(""); err == nil {
		t.Fatal("an empty preset name was accepted")
	}
}

// TestLocalPHPNamesThePodsPaths: ruTorrent builds its links from these, so a path that is
// not the pod's is a page that writes outside its claim.
func TestLocalPHPNamesThePodsPaths(t *testing.T) {
	for _, want := range []string{
		"$profilePath = '/config/rutorrent/share'",
		"$tempDirectory = '/config/rutorrent/tmp'",
		"$scgi_host = 'unix:///run/rtorrent/rpc.sock'",
		"$scgi_port = 0",
		"$topDirectory = '/data/downloads'",
		"$log_file = 'php://stderr'",
		"getenv('RU_PUBLIC_URL')",
	} {
		if !strings.Contains(LocalPHP, want) {
			t.Errorf("config.local.php has no %q", want)
		}
	}
}
