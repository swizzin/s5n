package hostguard

import (
	"net/netip"
	"testing"
)

func TestNormalizeMasksSortsAndAddsRoot(t *testing.T) {
	got, err := Normalize(Spec{
		V4:      []string{"10.96.0.0/12", "10.244.1.9/16", "10.96.0.0/12"},
		V6:      []string{"fd00::/64"},
		Trusted: []int{973, 0, 972, 973},
		Exempt: []Exempt{
			{Addr: "10.96.0.10", Port: 53, UDP: true},
			{Addr: "10.96.0.1", Port: 443},
			{Addr: "10.96.0.10", Port: 53},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"10.96.0.0/12", "10.244.0.0/16"}; !equal(got.V4, want) {
		t.Errorf("V4 = %v, want %v", got.V4, want)
	}
	if want := []string{"fd00::/64"}; !equal(got.V6, want) {
		t.Errorf("V6 = %v, want %v", got.V6, want)
	}
	if want := []int{0, 972, 973}; !equalInts(got.Trusted, want) {
		t.Errorf("Trusted = %v, want %v", got.Trusted, want)
	}
	if len(got.Exempt) != 3 {
		t.Fatalf("Exempt = %v, want three entries", got.Exempt)
	}
	// Sorted by address, then port, tcp before udp.
	if got.Exempt[0] != (Exempt{Addr: "10.96.0.1", Port: 443}) {
		t.Errorf("Exempt[0] = %v", got.Exempt[0])
	}
	if got.Exempt[1].UDP || !got.Exempt[2].UDP {
		t.Errorf("Exempt = %v, want tcp:53 before udp:53", got.Exempt)
	}
}

func TestNormalizeRefusesTheWrongFamilyAndAnEverythingNetwork(t *testing.T) {
	if _, err := Normalize(Spec{V4: []string{"fd00::/64"}}); err == nil {
		t.Error("a v6 prefix in V4 was accepted")
	}
	if _, err := Normalize(Spec{V6: []string{"10.244.0.0/16"}}); err == nil {
		t.Error("a v4 prefix in V6 was accepted")
	}
	if _, err := Normalize(Spec{V4: []string{"0.0.0.0/0"}}); err == nil {
		t.Error("a /0 network was accepted: it has no interval end to write")
	}
}

func TestInIsPerFamily(t *testing.T) {
	spec, err := Normalize(Spec{V4: []string{"10.244.0.0/16"}, V6: []string{"fd00::/64"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		addr string
		want bool
	}{
		{"10.244.0.1", true},
		{"10.244.255.255", true},
		{"10.245.0.0", false},
		{"10.96.0.1", false},
		{"fd00::1", true},
		{"fd00:0:0:1::1", false},
	} {
		if got := spec.In(netip.MustParseAddr(tc.addr)); got != tc.want {
			t.Errorf("In(%s) = %v, want %v", tc.addr, got, tc.want)
		}
	}
}

func TestEmptyIsNoNetworks(t *testing.T) {
	if !(Spec{Trusted: []int{0}}).Empty() {
		t.Error("a spec with no networks is not empty")
	}
	if (Spec{V4: []string{"10.244.0.0/16"}}).Empty() {
		t.Error("a spec with a network is empty")
	}
}

func equal(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func equalInts(a, b []int) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}
