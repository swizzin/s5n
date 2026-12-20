package seedbox

import (
	"os"
	"strings"
	"testing"
)

// The grant records two host paths and nothing else; the claim names come from the
// namespace, so two boxes on one host never ask for the same cluster-scoped PV.
func TestStorageDerivesClaims(t *testing.T) {
	s := loadFixture(t, "values.yaml")
	vols, err := s.Storage()
	if err != nil {
		t.Fatalf("Storage: %v", err)
	}
	want := []Volume{
		{Kind: "data", Path: "/srv/s5n/data", Claim: "alice-s5n-data"},
		{Kind: "config", Path: "/srv/s5n/config", Claim: "alice-s5n-config"},
	}
	if len(vols) != len(want) {
		t.Fatalf("volumes = %+v, want %+v", vols, want)
	}
	for i := range want {
		if vols[i] != want[i] {
			t.Errorf("volume %d = %+v, want %+v", i, vols[i], want[i])
		}
	}
}

// The claim names are in the values handed to Helm, and they are box's: the chart's
// defaults never reach the release.
func TestEffectiveCarriesBoxClaims(t *testing.T) {
	s := loadFixture(t, "values.yaml")
	values, err := s.Effective(realChart(t))
	if err != nil {
		t.Fatalf("Effective: %v", err)
	}
	storage := values["storage"].(map[string]any)
	for kind, want := range map[string]string{"data": "alice-s5n-data", "config": "alice-s5n-config"} {
		got := storage[kind].(map[string]any)["existingClaim"]
		if got != want {
			t.Errorf("storage.%s.existingClaim = %v, want %s", kind, got, want)
		}
	}
}

func TestStorageRefusesABadPath(t *testing.T) {
	cases := []struct {
		name  string
		grant string
		want  string
	}{
		{
			name:  "missing",
			grant: "namespace: alice\ngateway:\n  host: alice.example.com\nallow: [all]\nstorage:\n  data:\n    path: /srv/s5n/data\n  config: {}\n",
			want:  "storage.config.path is missing",
		},
		{
			name:  "relative",
			grant: "namespace: alice\ngateway:\n  host: alice.example.com\nallow: [all]\nstorage:\n  data:\n    path: data\n  config:\n    path: /srv/s5n/config\n",
			want:  "a host path must be absolute",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := loadForTest(t, writeTemp(t, "grant.yaml", c.grant), "")
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			_, err = s.Storage()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
}

// A grant's mounts become volumes after data and config, each with a claim of its own
// name: box serves it at /data/<name>, so the claim is what the chart mounts there.
func TestStorageCarriesGrantedMounts(t *testing.T) {
	s, err := loadForTest(t, writeTemp(t, "grant.yaml", "namespace: alice\ngateway:\n  host: alice.example.com\nallow: [all]\nstorage:\n  data:\n    path: /srv/s5n/data\n  config:\n    path: /srv/s5n/config\n  mounts:\n    ulysses:\n      path: /mnt/ulysses/media\n    brodie:\n      path: /mnt/brodie\n"), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	vols, err := s.Storage()
	if err != nil {
		t.Fatalf("Storage: %v", err)
	}
	want := []Volume{
		{Kind: "data", Path: "/srv/s5n/data", Claim: "alice-s5n-data"},
		{Kind: "config", Path: "/srv/s5n/config", Claim: "alice-s5n-config"},
		{Kind: "mount-brodie", Path: "/mnt/brodie", Claim: "alice-s5n-mount-brodie", Mount: "brodie"},
		{Kind: "mount-ulysses", Path: "/mnt/ulysses/media", Claim: "alice-s5n-mount-ulysses", Mount: "ulysses"},
	}
	if len(vols) != len(want) {
		t.Fatalf("volumes = %+v, want %+v", vols, want)
	}
	for i := range want {
		if vols[i] != want[i] {
			t.Errorf("volume %d = %+v, want %+v", i, vols[i], want[i])
		}
	}
	if got := vols[3].Key(); got != "storage.mounts.ulysses.path" {
		t.Errorf("Key() = %q, want the grant's key", got)
	}
}

// A mount's name is a directory under /data and half a claim name; its path is a host
// path like the two roots. A name the data contract owns, a path that is not absolute,
// one shared path and a path overlapping a root are each refused by name.
func TestStorageRefusesAMountItCannotServe(t *testing.T) {
	base := `namespace: alice
gateway:
  host: alice.example.com
allow: [all]
storage:
  data:
    path: /srv/s5n/data
  config:
    path: /srv/s5n/config
  mounts:
`
	cases := []struct {
		name  string
		mount string
		want  string
	}{
		{"a contract directory", "    media:\n      path: /mnt/media\n", `"media" is one of the data contract's directories`},
		{"an uppercase name", "    Media:\n      path: /mnt/media\n", "lowercase letters, digits and dashes"},
		{"a name with a slash", "    a/b:\n      path: /mnt/a\n", "lowercase letters, digits and dashes"},
		{"a name too long", "    " + strings.Repeat("a", MaxMountName+1) + ":\n      path: /mnt/a\n", "at most 40 characters"},
		{"a relative path", "    hdd:\n      path: mnt/hdd\n", "a host path must be absolute"},
		{"a missing path", "    hdd: {}\n", "storage.mounts.hdd.path is missing"},
		{"one directory twice", "    hdd:\n      path: /mnt/hdd\n    slow:\n      path: /mnt/hdd\n", "one host directory is one mount"},
		{"inside the data root", "    hdd:\n      path: /srv/s5n/data/hdd\n", "overlaps storage.data.path"},
		{"the data root itself", "    hdd:\n      path: /srv/s5n/data\n", "overlaps storage.data.path"},
		{"containing both roots", "    hdd:\n      path: /srv/s5n\n", "overlaps storage.data.path"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			s, err := loadForTest(t, writeTemp(t, "grant.yaml", base+c.mount), "")
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			_, err = s.Storage()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("error = %v, want %q", err, c.want)
			}
		})
	}
}

// A mount's claim is written under storage.mounts, where the chart mounts it, and the
// user's file cannot name it.
func TestEffectiveCarriesMountClaims(t *testing.T) {
	s, err := loadForTest(t, writeTemp(t, "grant.yaml", "namespace: alice\nallow: [all]\ngateway:\n  host: alice.example.com\nstorage:\n  data:\n    path: /srv/s5n/data\n  config:\n    path: /srv/s5n/config\n  mounts:\n    hdd:\n      path: /mnt/hdd\n"), "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	values, err := s.Effective(realChart(t))
	if err != nil {
		t.Fatalf("Effective: %v", err)
	}
	storage := values["storage"].(map[string]any)
	mounts, ok := storage["mounts"].(map[string]any)
	if !ok {
		t.Fatalf("storage.mounts = %v, want the granted mount's claim", storage["mounts"])
	}
	if got := mounts["hdd"].(map[string]any)["existingClaim"]; got != "alice-s5n-mount-hdd" {
		t.Errorf("storage.mounts.hdd.existingClaim = %v, want alice-s5n-mount-hdd", got)
	}
}

// The host path is the grant's record and the claim name box's own: a user who
// writes either gets an error naming the key.
func TestStorageRulesAreBoxOwned(t *testing.T) {
	path, ok := GrantRule([]string{"storage", "data", "path"})
	if !ok || !path.BoxOnly {
		t.Errorf("storage.data.path rule = %+v (found %v), want BoxOnly", path, ok)
	}
	mount, ok := GrantRule([]string{"storage", "mounts", "hdd", "path"})
	if !ok || !mount.BoxOnly {
		t.Errorf("storage.mounts.hdd.path rule = %+v (found %v), want BoxOnly", mount, ok)
	}
	for _, keys := range [][]string{
		{"storage", "data", "existingClaim"},
		{"storage", "config", "existingClaim"},
		{"storage", "data", "size"},
		{"storage", "mounts", "hdd", "existingClaim"},
	} {
		rule, ok := GrantRule(keys)
		if !ok || !rule.BoxSets {
			t.Errorf("%v rule = %+v (found %v), want BoxSets", keys, rule, ok)
		}
	}

	// The grant file itself may not name a claim either.
	s := loadFixture(t, "values.yaml")
	grant := copyFixture(t, "grant.yaml")
	before, err := os.ReadFile(grant)
	if err != nil {
		t.Fatal(err)
	}
	s.Grant.Path = grant
	s.Grant.Src = before
	if err := s.SetGrant("storage.data.existingClaim", "alice-s5n-data"); err == nil ||
		!strings.Contains(err.Error(), "is set by box") {
		t.Errorf("SetGrant(existingClaim) error = %v, want a box-sets refusal", err)
	}
	after, err := os.ReadFile(grant)
	if err != nil {
		t.Fatal(err)
	}
	if string(after) != string(before) {
		t.Error("the grant changed on a refused edit")
	}

	// The grant writes a mount's path: it is root's record, so a user's file and a
	// claim name stay refused while the path is the one edit that belongs here.
	granted, err := loadForTest(t, copyFixture(t, "grant.yaml"), fixture(t, "values.yaml"))
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	if err := granted.SetGrant("storage.mounts.hdd.path", "/mnt/hdd"); err != nil {
		t.Errorf("SetGrant(storage.mounts.hdd.path) error = %v, want the grant to record it", err)
	}

	// ... and the user's file may not, which is checked with the line.
	values := writeTemp(t, "values.yaml", "storage:\n  data:\n    existingClaim: mine-data\n")
	s, err = loadForTest(t, fixture(t, "grant.yaml"), values)
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	_, err = s.Merge()
	if err == nil {
		t.Fatal("Merge accepted a values file that names a claim")
	}
	if !strings.Contains(err.Error(), "values.yaml:3: storage.data.existingClaim is set by box") {
		t.Errorf("error = %v, want it to name the key and line", err)
	}
}
