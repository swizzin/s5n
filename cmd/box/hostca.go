package main

import (
	"context"
	"fmt"

	"github.com/swizzin/s5n/internal/authelia"
	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/login"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

// hostCA is root's host-CA step for init: one ConfigMap, written by platform's
// HostCADecision, following this run's issuer. A bare apply does not get it: it
// moves no host between issuers, and a user cannot read cert-manager's
// namespace. caFile is the e2e's --ca-file, feeding the same writer.
type hostCAStep struct {
	kubeconfig string
	out        say.Reporter
	caFile     string
	// rollout restarts the workloads that mount the host-CA ConfigMap; nil makes
	// the real client from kubeconfig.
	rollout func(ctx context.Context, namespace string, out say.Reporter) error
	// applyAnchor is the decision's write for tests; nil uses decision(plan).Apply.
	applyAnchor func(ctx context.Context, plan release.AnchorPlan) (platform.HostCAResult, error)
}

// decision is platform's decision; plan.Issuer is init's answer, the only input
// a first init has.
func (a hostCAStep) decision(plan release.AnchorPlan) *platform.HostCADecision {
	return &platform.HostCADecision{
		Namespace: plan.Namespace,
		Host:      plan.Domain,
		Issuer:    plan.Issuer,
		CAFile:    a.caFile,
		Open:      func() (platform.HostCACluster, error) { return platform.NewCluster(a.kubeconfig) },
		Say:       a.out,
	}
}

// login writes OIDC client Secrets in the seedbox's namespace.
func (a hostCAStep) login() *login.Decision {
	return &login.Decision{
		Open:    func() (login.Cluster, error) { return platform.NewCluster(a.kubeconfig) },
		Say:     a.out,
		Kubectl: kubectlFor(a.kubeconfig),
	}
}

// kubectlFor is how a person runs kubectl against this kubeconfig: a box whose k0s
// box installed has only k0s's own.
func kubectlFor(kubeconfig string) string {
	if kubeconfig == bootstrap.K0sAdminConfig {
		return "sudo k0s kubectl"
	}
	return "sudo kubectl"
}

// Plan reads the anchor and OIDC client Secrets; both live in the namespace.
func (a hostCAStep) Plan(ctx context.Context, plan release.AnchorPlan) (string, error) {
	line, err := a.decision(plan).Plan(ctx)
	if err != nil {
		return "", err
	}
	missing, err := a.login().PlanClients(ctx, plan.Namespace, plan.OIDC)
	if err != nil {
		return "", err
	}
	for _, app := range missing {
		more := fmt.Sprintf("write Secret %s/%s", plan.Namespace, authelia.OIDCClientSecretName(app))
		if line == "" {
			line = more
		} else {
			line += "; " + more
		}
	}
	return line, nil
}

// Ensure writes the anchor, then OIDC Secrets, after the confirm and before the
// release: a missing client would otherwise crash-loop through Helm. A written or
// replaced root rolls the pods that mount the anchor so their process trust pool
// picks up the new root; a removal leaves running pods alone: there is no new root
// to load, the next restart picks up the missing anchor, and a pod that waits for
// the login over a private ACME root cannot become Ready once that root is gone.
func (a hostCAStep) Ensure(ctx context.Context, plan release.AnchorPlan) error {
	apply := a.applyAnchor
	if apply == nil {
		apply = func(ctx context.Context, plan release.AnchorPlan) (platform.HostCAResult, error) {
			return a.decision(plan).Apply(ctx)
		}
	}
	res, err := apply(ctx, plan)
	if err != nil {
		return err
	}
	if len(plan.OIDC) > 0 {
		if _, err := a.login().EnsureClients(ctx, plan.Namespace, plan.OIDC); err != nil {
			return err
		}
	}
	if !res.Wrote || res.Removed {
		return nil
	}
	rollout := a.rollout
	if rollout == nil {
		cs, err := kube.Clientset(a.kubeconfig)
		if err != nil {
			return fmt.Errorf("workload client for %s: %w", res.Namespace, err)
		}
		rollout = func(ctx context.Context, namespace string, out say.Reporter) error {
			return restartHostCAWorkloads(ctx, cs, namespace, out)
		}
	}
	if err := rollout(ctx, res.Namespace, a.out); err != nil {
		return fmt.Errorf("restarting pods that trust %s: %w", platform.HostCAName, err)
	}
	return nil
}

// hostCA is the step init sets on its apply.
func hostCA(kubeconfig string, out say.Reporter, caFile string) release.Anchor {
	return hostCAStep{kubeconfig: kubeconfig, out: out, caFile: caFile}
}
