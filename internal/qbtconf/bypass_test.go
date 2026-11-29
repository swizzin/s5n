package qbtconf

import (
	"net/netip"
	"reflect"
	"strings"
	"testing"
)

// The host's own sockets reach a pod from an address inside the cluster's pod
// network, so the login-skip list is the pod network with that address carved
// out: the smallest set of prefixes covering everything else.
func TestBypassSubnetsCarveTheHostOutOfThePodNetwork(t *testing.T) {
	eight := []string{
		"10.244.0.0/32", "10.244.0.2/31", "10.244.0.4/30", "10.244.0.8/29",
		"10.244.0.16/28", "10.244.0.32/27", "10.244.0.64/26", "10.244.0.128/25",
	}
	for _, tc := range []struct {
		name    string
		pods    []string
		hosts   []string
		want    []string
		wantErr string
	}{
		{
			name:  "a host address inside its node's block",
			pods:  []string{"10.244.0.0/24"},
			hosts: []string{"10.244.0.1"},
			want:  eight,
		},
		{
			name:  "the block's first address",
			pods:  []string{"10.244.0.0/24"},
			hosts: []string{"10.244.0.0"},
			want: []string{
				"10.244.0.1/32", "10.244.0.2/31", "10.244.0.4/30", "10.244.0.8/29",
				"10.244.0.16/28", "10.244.0.32/27", "10.244.0.64/26", "10.244.0.128/25",
			},
		},
		{
			name:  "the block's last address",
			pods:  []string{"10.244.0.0/24"},
			hosts: []string{"10.244.0.255"},
			want: []string{
				"10.244.0.0/25", "10.244.0.128/26", "10.244.0.192/27", "10.244.0.224/28",
				"10.244.0.240/29", "10.244.0.248/30", "10.244.0.252/31", "10.244.0.254/32",
			},
		},
		{
			name:  "a four-address block",
			pods:  []string{"10.0.0.0/30"},
			hosts: []string{"10.0.0.1"},
			want:  []string{"10.0.0.0/32", "10.0.0.2/31"},
		},
		{
			name:  "an address outside the network leaves it whole",
			pods:  []string{"10.244.0.0/24"},
			hosts: []string{"192.0.2.1"},
			want:  []string{"10.244.0.0/24"},
		},
		{
			name:  "IPv6",
			pods:  []string{"fd00:10:244::/126"},
			hosts: []string{"fd00:10:244::1"},
			want:  []string{"fd00:10:244::/128", "fd00:10:244::2/127"},
		},
		{
			name:  "both families, IPv4 first",
			pods:  []string{"10.244.0.0/24", "fd00:10:244::/126"},
			hosts: []string{"10.244.0.1", "fd00:10:244::1"},
			want:  append(append([]string{}, eight...), "fd00:10:244::/128", "fd00:10:244::2/127"),
		},
		{
			name:  "the same block named twice is one block",
			pods:  []string{"10.244.0.0/24", "10.244.0.0/24"},
			hosts: []string{"192.0.2.1"},
			want:  []string{"10.244.0.0/24"},
		},
		{
			name:  "a block that is only the host address",
			pods:  []string{"10.244.0.7/32"},
			hosts: []string{"10.244.0.7"},
			want:  nil,
		},
		{
			name:  "no pod network",
			pods:  nil,
			hosts: []string{"10.244.0.1"},
			want:  nil,
		},
		{
			name:    "a malformed block",
			pods:    []string{"10.244.0.0/33"},
			wantErr: "10.244.0.0/33",
		},
		{
			name:    "a malformed host address",
			pods:    []string{"10.244.0.0/24"},
			hosts:   []string{"not-an-address"},
			wantErr: "not-an-address",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := BypassSubnets(tc.pods, tc.hosts)
			if tc.wantErr != "" {
				if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
					t.Fatalf("BypassSubnets(%v, %v) error = %v, want it to name %q", tc.pods, tc.hosts, err, tc.wantErr)
				}
				return
			}
			if err != nil {
				t.Fatalf("BypassSubnets(%v, %v): %v", tc.pods, tc.hosts, err)
			}
			if !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("BypassSubnets(%v, %v) = %v, want %v", tc.pods, tc.hosts, got, tc.want)
			}
			for _, host := range tc.hosts {
				assertNotAdmitted(t, got, host)
			}
		})
	}
}

// assertNotAdmitted proves no prefix in the list still covers the address.
func assertNotAdmitted(t *testing.T, subnets []string, host string) {
	t.Helper()
	addr, err := netip.ParseAddr(host)
	if err != nil {
		return
	}
	for _, subnet := range subnets {
		if netip.MustParsePrefix(subnet).Contains(addr) {
			t.Fatalf("%s still admits the host's own address %s", subnet, host)
		}
	}
}

// A plain install passes no list, so the private ranges are kept: nothing read
// the cluster to derive anything narrower.
func TestSealKeepsTheDefaultListWhenItIsGivenNone(t *testing.T) {
	list, err := BypassSubnets(nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(list) != 0 {
		t.Fatalf("BypassSubnets(nil, nil) = %v, want none", list)
	}
	out, _, err := Seal(nil, "admin", "pw", 8080, nil)
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := Parse(out).Get("WebUI", "AuthSubnetWhitelist"); !ok || v != subnetListValue(defaultAuthBypass) {
		t.Fatalf("AuthSubnetWhitelist = %q (present %v), want the default list", v, ok)
	}
}

func TestSealWritesTheListItIsGiven(t *testing.T) {
	list := []string{"10.244.0.0/32", "10.244.0.2/31"}
	out, changed, err := Seal(nil, "admin", "pw", 8080, list)
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("sealing a fresh config reported no change")
	}
	want := "10.244.0.0/32, 10.244.0.2/31"
	if v, ok := Parse(out).Get("WebUI", "AuthSubnetWhitelist"); !ok || v != want {
		t.Fatalf("AuthSubnetWhitelist = %q (present %v), want %q", v, ok, want)
	}
	again, changed, err := Seal(out, "admin", "pw", 8080, list)
	if err != nil {
		t.Fatal(err)
	}
	if changed || string(again) != string(out) {
		t.Fatal("re-sealing the same list rewrote the file")
	}
	// A list that changes is a change, and the old one is replaced rather than
	// appended to.
	moved, changed, err := Seal(out, "admin", "pw", 8080, []string{"10.244.0.0/24"})
	if err != nil {
		t.Fatal(err)
	}
	if !changed {
		t.Fatal("a different list reported no change")
	}
	if v, _ := Parse(moved).Get("WebUI", "AuthSubnetWhitelist"); v != "10.244.0.0/24" {
		t.Fatalf("AuthSubnetWhitelist = %q, want the new list", v)
	}
}

// A malformed entry is refused before anything is written: a list qBittorrent
// cannot parse would leave the WebUI with a login nothing satisfies.
func TestSealRefusesAMalformedList(t *testing.T) {
	for _, bad := range []string{"10.244.0.0", "10.244.0.0/33", "not-a-subnet"} {
		if _, _, err := Seal(nil, "admin", "pw", 8080, []string{bad}); err == nil {
			t.Errorf("Seal accepted the malformed subnet %q", bad)
		}
	}
}
