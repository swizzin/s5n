package hostguard

import (
	"strings"
	"testing"
)

func TestRecordRoundTrips(t *testing.T) {
	spec, err := Normalize(Spec{
		V4:      []string{"10.244.0.0/16", "10.96.0.0/12"},
		V6:      []string{"fd00::/64"},
		Trusted: []int{972, 973},
		Exempt: []Exempt{
			{Addr: "10.96.0.1", Port: 443},
			{Addr: "10.96.0.10", Port: 53},
			{Addr: "10.96.0.10", Port: 53, UDP: true},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	got, err := Parse("guard.conf", Render(spec))
	if err != nil {
		t.Fatal(err)
	}
	if got.String() != spec.String() {
		t.Errorf("round trip = %q, want %q", got.String(), spec.String())
	}
	if len(got.Exempt) != 3 || !got.Exempt[2].UDP {
		t.Errorf("exemptions = %v", got.Exempt)
	}
}

func TestRecordAcceptsCommentsAndBlankLines(t *testing.T) {
	raw := `# a comment
v4: 10.244.0.0/16   # the pod network

v6:
trusted: 0 973
exempt:
`
	if _, err := Parse("guard.conf", []byte(raw)); err != nil {
		t.Fatal(err)
	}
}

func TestRecordRefusesWhatBoxDidNotWrite(t *testing.T) {
	full := "v4: 10.244.0.0/16\nv6:\ntrusted: 0\nexempt:\n"
	for _, tc := range []struct {
		name string
		raw  string
		want string
	}{
		{"unknown key", full + "podnetwork: 10.0.0.0/8\n", `unknown key "podnetwork"`},
		{"repeated key", full + "v4: 10.0.0.0/8\n", "v4 is set twice"},
		{"missing key", "v4: 10.244.0.0/16\nv6:\ntrusted: 0\n", "no exempt line"},
		{"bad network", "v4: 10.244.0.0\nv6:\ntrusted: 0\nexempt:\n", "is not a network"},
		{"bad uid", "v4: 10.244.0.0/16\nv6:\ntrusted: root\nexempt:\n", `"root" is not a uid`},
		{"bad exemption", "v4: 10.244.0.0/16\nv6:\ntrusted: 0\nexempt: 10.96.0.1\n", "is not <addr>:<port>"},
		{"no colon", "v4 10.244.0.0/16\n", "malformed line"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := Parse("guard.conf", []byte(tc.raw))
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("Parse = %v, want an error naming %q", err, tc.want)
			}
			if !strings.Contains(err.Error(), "guard.conf:") {
				t.Errorf("error %q does not name the file", err)
			}
		})
	}
}
