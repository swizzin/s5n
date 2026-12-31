package bootstrap

import (
	"strings"
	"testing"
)

// The config box writes closes both metrics listeners, each with its reason beside it,
// and nothing else about the file moves.
func TestTheK0sConfigClosesTheMetricsListeners(t *testing.T) {
	config := k0sNodeConfig(testNodeIP)
	const added = `    kuberouter:
      # box scrapes no kube-router metrics, and it listens on :8080 otherwise.
      metricsPort: 0
    kubeProxy:
      # box scrapes no kube-proxy metrics, and it listens on every address otherwise.
      metricsBindAddress: 127.0.0.1:10249
`
	if !strings.Contains(config, added) {
		t.Fatalf("the config does not carry the two metrics blocks:\n%s", config)
	}
	old := k0sNodeConfigBeforeMetrics(testNodeIP)
	if strings.Contains(old, "metricsPort") || strings.Contains(old, "metricsBindAddress") {
		t.Fatalf("the earlier template already carries a metrics key:\n%s", old)
	}
	// Byte for byte, the new template is the old one plus those six lines: the update
	// recognises an earlier box's file by exactly this difference.
	if got := strings.Replace(config, added, "", 1); got != old {
		t.Fatalf("the new template is not the old one plus the metrics blocks:\n%s", got)
	}
}

// The update rewrites one file only: box's own earlier bytes. Its current bytes are left
// alone, and so is anything the operator edited.
func TestTheUpdateRewritesOnlyBoxesOwnConfig(t *testing.T) {
	current := []byte(k0sNodeConfig(testNodeIP))
	next, outcome := k0sConfigMetrics(current)
	if outcome != k0sConfigCurrent || string(next) != string(current) {
		t.Errorf("a current config read as %v and %q, want it unchanged", outcome, next)
	}

	old := []byte(k0sNodeConfigBeforeMetrics(testNodeIP))
	next, outcome = k0sConfigMetrics(old)
	if outcome != k0sConfigOlder {
		t.Fatalf("an earlier box's config read as %v, want the old template", outcome)
	}
	if string(next) != string(current) {
		t.Errorf("the rewrite is not the current template:\n%s", next)
	}

	// The address in the file is kept: it is the one that box pinned, whatever it is.
	other := []byte(k0sNodeConfigBeforeMetrics("192.0.2.99"))
	if next, outcome = k0sConfigMetrics(other); outcome != k0sConfigOlder || !strings.Contains(string(next), "address: 192.0.2.99") {
		t.Errorf("another address read as %v and did not keep it:\n%s", outcome, next)
	}

	for _, edited := range [][]byte{
		[]byte(strings.Replace(k0sNodeConfig(testNodeIP), "name: k0s", "name: mine", 1)),
		[]byte(strings.Replace(k0sNodeConfig(testNodeIP), "    serviceCIDR: "+k0sServiceCIDR+"\n", "    serviceCIDR: "+k0sServiceCIDR+"\n    # mine\n", 1)),
		[]byte("apiVersion: k0s.k0sproject.io/v1beta1\nkind: ClusterConfig\n"),
	} {
		if _, outcome := k0sConfigMetrics(edited); outcome != k0sConfigEdited {
			t.Errorf("an operator's file read as %v, want it left alone:\n%s", outcome, edited)
		}
	}
}

func TestTheDualStackConfigIsBoxesOwn(t *testing.T) {
	config := k0sDualStackConfig(testNodeIP)
	const added = `    dualStack:
      enabled: true
      IPv6podCIDR: fd5a:5a5a::/108
      IPv6serviceCIDR: fd5a:5a5a:1::/108
`
	if got := strings.Replace(config, added, "", 1); got != k0sNodeConfig(testNodeIP) || got == config {
		t.Fatalf("the config is not the IPv4 one plus the dualStack block:\n%s", config)
	}
	next, outcome := k0sConfigMetrics([]byte(config))
	if outcome != k0sConfigCurrent || string(next) != config {
		t.Errorf("read as %v, want box's current config left alone", outcome)
	}
	edited := strings.Replace(config, "fd5a:5a5a::/108", "fd00::/108", 1)
	if _, outcome := k0sConfigMetrics([]byte(edited)); outcome != k0sConfigEdited {
		t.Errorf("another pod network read as %v, want the operator's file", outcome)
	}
}
