package platform

// The platform layer's converge half: a box that already has one is moved to a
// release's pins. A probe answers whether a capability is present; it cannot answer
// whose it is, so a capability the probe found is only box's to move when the release
// carrying it carries box's managed-by label. That distinction is what keeps a re-run
// of bootstrap and every update hop from freezing a box on the platform it was born
// with, without touching an operator's own implementation.

import (
	"context"
	"fmt"

	"github.com/swizzin/s5n/internal/bootstrap"
)

// releaseComponent is one capability a Helm release carries: the release whose
// version is the component's version in the plan.
var releaseComponent = []struct {
	component bootstrap.PlatformComponent
	name      string
	namespace string
}{
	{bootstrap.ComponentGatewayAPI, EnvoyGatewayRelease, EnvoyGatewayNamespace},
	{bootstrap.ComponentLoadBalancer, MetalLBRelease, MetalLBNamespace},
	{bootstrap.ComponentCertManager, CertManagerRelease, CertManagerNamespace},
}

// Manage makes every component box owns an install, so the plan moves it to the
// release's pins: a capability the probe found present stays box's to upgrade while
// the release carrying it is box's own. A component the operator declared external is
// never touched, and one a foreign release provides stays the probe's, verified and
// never upgraded.
func Manage(ctx context.Context, components []bootstrap.ComponentResult, releases Releases) ([]bootstrap.ComponentResult, error) {
	out := append([]bootstrap.ComponentResult(nil), components...)
	if releases == nil {
		return out, nil
	}
	envoy := gatewayComponentOf(out)
	for i, c := range out {
		// Only a capability the probe found, and only one the operator did not make
		// external: an absent one is already an install, and a conditional one is
		// settled by the Gateway's own address.
		if c.Mode == bootstrap.ModeExternal || c.Action != "use" {
			continue
		}
		name, namespace, ok := releaseOf(c.Component)
		if !ok {
			continue
		}
		if c.Component == bootstrap.ComponentGatewayAPI && envoy.Action == "install" {
			// The Gateway's install carries Envoy Gateway's release already.
			continue
		}
		version, owned, exists, err := releases.Version(ctx, name, namespace)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		if !exists || !owned {
			continue
		}
		out[i].Action = "install"
		out[i].Reason = fmt.Sprintf("box's own %s %s, moved to the pin", name, version)
	}
	return out, nil
}

// releaseOf is the release carrying one component, if a release carries it.
func releaseOf(component bootstrap.PlatformComponent) (name, namespace string, ok bool) {
	for _, r := range releaseComponent {
		if r.component == component {
			return r.name, r.namespace, true
		}
	}
	return "", "", false
}

// gatewayComponentOf is the Gateway's component result: its install carries Envoy
// Gateway's release, so that component must not plan a second step for it.
func gatewayComponentOf(components []bootstrap.ComponentResult) bootstrap.ComponentResult {
	for _, c := range components {
		if c.Component == bootstrap.ComponentGateway {
			return c
		}
	}
	return bootstrap.ComponentResult{Component: bootstrap.ComponentGateway}
}
