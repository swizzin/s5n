package main

import (
	"context"
	"net/netip"
	"os/exec"
	"strings"
	"testing"
)

// A proof that sees an unprivileged connection says what the host saw: the address
// that connected, where the dial came from, conntrack's entry for that tuple, and
// the table the host was running. Without those, a failure is a sentence nobody can
// act on.
func TestTheProofNamesTheAddressAnUnprivilegedUidReached(t *testing.T) {
	previous := guardProbe
	previousCredential := guardCredential
	var asked [][2]string
	// A test cannot change uid, so both dials run as the test.
	guardCredential = nil
	guardProbe = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		// A connected probe prints where it dialled from and exits 0.
		return exec.CommandContext(ctx, "/bin/sh", "-c", "echo 10.244.0.1:40000")
	}
	t.Cleanup(func() { guardProbe = previous; guardCredential = previousCredential })

	h := hostGuard{
		live: func(context.Context) (string, error) {
			return "set cluster4 ipv4_addr interval=true elements=2\n  10.96.0.0", nil
		},
		conntrack: func(proto string, src, dst netip.AddrPort) string {
			asked = append(asked, [2]string{proto, src.String() + "->" + dst.String()})
			return "ipv4 2 tcp 6 431999 ESTABLISHED src=10.244.0.1 dst=10.96.0.9 sport=40000 dport=80"
		},
	}
	proof, err := h.Prove(context.Background(), []string{"10.96.0.9:80"})
	if err != nil {
		t.Fatalf("Prove: %v", err)
	}
	if !proof.RootConnected || !proof.UnprivilegedConnected {
		t.Fatalf("proof = %+v, want root and an unprivileged uid connected", proof)
	}
	text := strings.Join(proof.Evidence, "\n")
	for _, want := range []string{
		"uid 65534 connected to 10.96.0.9:80",
		"the dial came from 10.244.0.1:40000",
		"conntrack: ipv4 2 tcp 6 431999 ESTABLISHED",
		"set cluster4 ipv4_addr interval=true elements=2",
		"10.96.0.0",
	} {
		if !strings.Contains(text, want) {
			t.Errorf("the evidence has no %q:\n%s", want, text)
		}
	}
	if len(asked) == 0 || asked[0][0] != "tcp" || asked[0][1] != "10.244.0.1:40000->10.96.0.9:80" {
		t.Errorf("conntrack was asked for %v, want the dial's own tuple", asked)
	}
}

// A refused uid is the guard working: no evidence, and no warning either.
func TestTheProofRecordsNothingWhenTheUidIsRefused(t *testing.T) {
	previous := guardProbe
	previousCredential := guardCredential
	guardCredential = nil
	guardProbe = func(ctx context.Context, name string, args ...string) *exec.Cmd {
		return exec.CommandContext(ctx, "/bin/sh", "-c", "exit 3")
	}
	t.Cleanup(func() { guardProbe = previous; guardCredential = previousCredential })

	proof, err := (hostGuard{live: func(context.Context) (string, error) {
		t.Error("a refused proof read the table")
		return "", nil
	}}).Prove(context.Background(), []string{"10.96.0.9:80"})
	if err != nil {
		t.Fatalf("Prove: %v", err)
	}
	if proof.UnprivilegedConnected || len(proof.Evidence) > 0 || proof.Warning != "" {
		t.Errorf("proof = %+v, want a refusal and nothing else", proof)
	}
}
