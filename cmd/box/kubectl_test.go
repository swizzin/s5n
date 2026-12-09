package main

import (
	"testing"

	"github.com/swizzin/s5n/internal/bootstrap"
)

// A command box prints for a person names the kubectl that box's cluster has: a k0s
// box installed has no kubectl of its own.
func TestKubectlForNamesTheClustersOwn(t *testing.T) {
	if got := kubectlFor(bootstrap.K0sAdminConfig); got != "sudo k0s kubectl" {
		t.Errorf("k0s's kubeconfig: %q, want sudo k0s kubectl", got)
	}
	if got := kubectlFor("/root/.kube/config"); got != "sudo kubectl" {
		t.Errorf("another kubeconfig: %q, want sudo kubectl", got)
	}
}
