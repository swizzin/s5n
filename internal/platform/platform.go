// Package platform applies the platform layer box owns: the pieces k0s does not
// ship (docs/architecture.md, "platform layer"). internal/bootstrap decides which of the four
// capabilities is there and which box must install; this is the half that writes.
//
// It applies only what the decision says "install": a component it uses is left alone
// -- box never touches someone else's Gateway or LoadBalancer -- and a conflict stops
// the run before the first write. The flow is a decision over small interfaces
// (Releases, Cluster, Confirmer) with the Helm and client-go halves beside it, so the
// plan, the order, the refusals and "a refusal writes nothing" are tested from stubs.
// Versions come from the chart release's platform.yaml; no chart tarball is embedded.
package platform

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/hostguard"
	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/wait"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// The platform releases: where each chart comes from and what box calls the result.
// The versions are the chart release's platform.yaml, so a bump moves one chart line.
const (
	// EnvoyGatewayChart ships the Gateway API CRDs at the channel the controller is built
	// against; a separately pinned bundle could drift from that set.
	EnvoyGatewayChart     = "gateway-helm"
	EnvoyGatewayRef       = "oci://docker.io/envoyproxy/gateway-helm"
	EnvoyGatewayRelease   = "envoy-gateway"
	EnvoyGatewayNamespace = "envoy-gateway-system"
	// EnvoyGatewayConfigMap is where the controller's configuration lives: EnvoyGateway
	// is not a CRD, so this ConfigMap is the only object that says whether a feature is
	// on (research: envoy-gateway-config, the chart's own values.tmpl.yaml).
	EnvoyGatewayConfigMap = "envoy-gateway-config"
	// EnvoyGatewayConfigKey is the ConfigMap key holding the EnvoyGateway document: the
	// file the controller reads (gateway-helm templates/envoy-gateway-config.yaml).
	EnvoyGatewayConfigKey = "envoy-gateway.yaml"
	// envoyGatewayGroup is the group of Envoy Gateway's own objects: the SecurityPolicy
	// that carries the login and the ClientTrafficPolicy that pins the edge's paths.
	envoyGatewayGroup = "gateway.envoyproxy.io"

	// MetalLBChart is the MetalLB chart in L2 mode: `type: LoadBalancer` on bare metal.
	MetalLBChart     = "metallb"
	MetalLBRef       = "https://metallb.github.io/metallb"
	MetalLBRelease   = "metallb"
	MetalLBNamespace = "metallb-system"

	// CertManagerChart ships its CRDs, and config.gatewayAPI.enabled is what lets it
	// solve HTTP-01 through the Gateway's HTTPRoute.
	CertManagerChart     = "cert-manager"
	CertManagerRef       = "oci://quay.io/jetstack/charts/cert-manager"
	CertManagerRelease   = "cert-manager"
	CertManagerNamespace = "cert-manager"

	// The Gateway the chart's HTTPRoutes attach to (install/platform/gateway/gateway.yaml).
	GatewayNamespace = "s5n-gateway"
	GatewayName      = "s5n"

	// MetalLBPoolName and MetalLBL2Name are box's pool and advertisement.
	MetalLBPoolName = "s5n-pool"
	MetalLBL2Name   = "s5n-l2"

	// kubeDNSNamespace, kubeDNSService and corednsService are the cluster DNS Service
	// the proxy resolves its controller through (standard on k0s, kind and k3s).
	kubeDNSNamespace = "kube-system"
	kubeDNSService   = "kube-dns"
	corednsService   = "coredns"
)

// Condition names what has to be false for a step to run: a question only a write can
// settle is printed as `?` rather than guessed at.
type Condition string

const (
	// UnlessGatewayAddress: the step runs only if the Gateway box applied gets no address
	// of its own, which its status answers once it exists.
	UnlessGatewayAddress Condition = "unless the Gateway gets an address without it"
)

// Step kinds, in the order box applies them.
type StepKind string

const (
	// StepRelease is a Helm release: install-or-upgrade, with Helm's wait.
	StepRelease StepKind = "release"
	// StepManifests is an embedded manifest applied with server-side apply.
	StepManifests StepKind = "manifests"
	// StepPool is MetalLB's IPAddressPool/L2Advertisement, from the node's InternalIP.
	StepPool StepKind = "metallb-pool"
	// StepIssuers is cert-manager's two ClusterIssuers, retried like the pool: the
	// webhook's endpoint can be Ready while its server still refuses.
	StepIssuers StepKind = "cert-manager-issuers"
	// StepGatewayAddress asks whether the Gateway gets an address without MetalLB; the
	// answer decides the conditional steps.
	StepGatewayAddress StepKind = "gateway-address"
	// StepReachable is the Gateway's address answering HTTP from this host.
	StepReachable StepKind = "gateway-reachable"
	// StepFirewall trusts the cluster's networks where box installed k0s and firewalld
	// runs, before anything is installed behind it.
	StepFirewall StepKind = "host-firewall"
)

// WaitKind is what readiness means for one object.
type WaitKind string

const (
	WaitDeployment  WaitKind = "deployment"
	WaitDaemonSet   WaitKind = "daemonset"
	WaitCertificate WaitKind = "certificate"
	WaitDNS         WaitKind = "dns"
)

// Wait is one readiness check after a step; the cluster implementation bounds it.
type Wait struct {
	Kind      WaitKind
	Namespace string
	Name      string
	// Timeout bounds this wait when non-zero, else the client's own bound; a caller with
	// a shorter budget uses it.
	Timeout time.Duration
}

// String is how box names the object in its output.
func (w Wait) String() string {
	switch w.Kind {
	case WaitDaemonSet:
		return fmt.Sprintf("DaemonSet %s/%s", w.Namespace, w.Name)
	case WaitCertificate:
		return fmt.Sprintf("Certificate %s/%s", w.Namespace, w.Name)
	case WaitDNS:
		return fmt.Sprintf("DNS %s/%s", w.Namespace, w.Name)
	default:
		return fmt.Sprintf("Deployment %s/%s", w.Namespace, w.Name)
	}
}

// Release is one Helm release box owns.
type Release struct {
	Name      string
	Namespace string
	// Ref is the repository: an oci:// reference or an https chart-repo URL.
	Ref     string
	Chart   string
	Version string
	Values  map[string]any
}

// String is how the plan names a release.
func (r Release) String() string {
	return fmt.Sprintf("%s %s (Helm, %s)", r.Name, r.Version, r.Namespace)
}

// Step is one item of the plan, in application order.
type Step struct {
	Component bootstrap.PlatformComponent
	Kind      StepKind
	// What names the step for progress and done lines, with exact object names.
	What string
	// Plan is what the printed plan calls the step when What names objects. Empty
	// means What.
	Plan    string
	Release Release
	// Documents are the step's objects, parsed and pointed at the chosen class at plan
	// time, so the apply path is free of YAML.
	Documents []map[string]any
	// Before waits before the step's write, for a prerequisite of the write itself.
	Before []Wait
	Wait   []Wait
	// Unless makes the step conditional; MetalLB and its pool are skipped when the
	// Gateway has an address without them.
	Unless Condition
	// Rekey says the issuer step replaces box's root first: its key is not P-384.
	Rekey bool
	// Mode is the ownership a questioning step acts under: external's address comes from
	// elsewhere, auto's absence is box's to fix.
	Mode bootstrap.PlatformMode
	// InstalledVersion is what a deployed release has; at its pin, no Helm call.
	InstalledVersion string
	// Foreign marks a same-named release box did not install: never upgraded.
	Foreign bool
	// Already says the objects or the host state this step writes are there as box
	// would write them: the plan marks it a verify, because the step re-asserts what
	// it finds rather than adding anything.
	Already bool
	// CIDRs are the networks a StepFirewall trusts, from bootstrap's k0s config.
	CIDRs []string
}

// Plan is what bootstrap will apply, in order.
type Plan struct {
	Steps []Step
	// Notes are what the plan's component lines cannot say -- box's root is
	// replaced, which outlives this run -- printed as one `·` row before the
	// warnings.
	Notes []string
	// Warnings are what box saw and will not change, printed with the plan (a firewalld
	// it does not own, with the commands that would open it).
	Warnings []string
	// NotHandled names decided installs box does not do: printed, never dropped.
	NotHandled []string
}

var (
	actionInstall = "install"
	actionProbe   = "probe"
	actionVerify  = "verify"
	actionStop    = "stop"

	// ErrCancelled says the operator answered no. Nothing was written.
	ErrCancelled = errors.New("cancelled")
	// ErrNoRootKey says the plan replaces box's root and this run has no client for
	// the Secret: a Decision built without Root.
	ErrNoRootKey = errors.New("box's root must be replaced, and this run has no way to read or delete its Secret")
)

// Reads is the read side of the cluster.
type Cluster interface {
	// Allowed answers one SelfSubjectAccessReview.
	Allowed(ctx context.Context, a Access) (bool, error)
	// PrimaryInternalIP returns the node's primary InternalIP.
	PrimaryInternalIP(ctx context.Context) (string, error)
	NodeIPv6(ctx context.Context) (string, error)
	// Get reads one object; a missing one is (nil, false, nil), which is an answer.
	Get(ctx context.Context, group, version, kind, namespace, name string) (map[string]any, bool, error)
	// Apply server-side-applies the documents with field manager box.
	Apply(ctx context.Context, docs []map[string]any) error
	ApplyWith(ctx context.Context, manager string, docs []map[string]any) error
	// Await blocks until the object is ready or the bound expires.
	Await(ctx context.Context, w Wait) error
	// CertificateReady answers the Ready condition with cert-manager's reason; bootstrap
	// polls it for the root, the per-host step reads it after a wait.
	CertificateReady(ctx context.Context, namespace, name string) (bool, string, error)
}

// Releases is the Helm side.
type Releases interface {
	// Version is a deployed release's chart version and whether box owns it.
	Version(ctx context.Context, name, namespace string) (version string, owned, exists bool, err error)
	// Install installs or upgrades the release, waits, and stamps box's label.
	Install(ctx context.Context, spec Release) error
}

// Firewall is the one step that changes the host's filter, permanently and now
// (bootstrap.Firewalld); reading it is bootstrap's.
type Firewall interface {
	Trust(ctx context.Context, cidrs []string) error
}

// Confirmer asks the one question before the first write; the platform layer is asked
// with no, since it changes a running host.
type Confirmer interface {
	Ask(question string, def bool) (bool, error)
}

// Decision is one `box bootstrap`'s platform half.
type Decision struct {
	// Open builds the cluster client, contacting nothing, only when something is read or
	// written.
	Open     func() (Cluster, error)
	Releases Releases
	// Probe builds the Gateway probe only from a step that needs it, contacting nothing.
	Probe   func() (GatewayProbe, error)
	Confirm Confirmer
	// Say is every line; policy stays here, appearance is the reporter's.
	Say say.Reporter
	// GatewayClass is the class bootstrap chose; the class is created only when this run
	// installs the implementation.
	GatewayClass string
	// Pins is the release's platform pins: the versions this plan installs, a platform
	// patch being a chart release.
	Pins release.Versions
	// Firewall is what bootstrap found: firewalld running, the networks to trust, or the
	// warning for a host box does not change.
	Firewall bootstrap.FirewallState
	// HostFirewall carries out a StepFirewall, only where box installed k0s.
	HostFirewall Firewall
	// Guard is what bootstrap found about the host guard, and the answer root's
	// file holds.
	Guard GuardState
	// GuardReads builds the guard's read half, contacting nothing; nil plans no
	// guard step.
	GuardReads func() (GuardCluster, error)
	// HostGuard writes and proves the table; nil is a run that may not touch the
	// host's packet filter.
	HostGuard HostGuard
	Net       bootstrap.Net
	// ACMEServer points s5n-letsencrypt elsewhere; empty in every real run, it exists for
	// the e2e's Pebble.
	ACMEServer string
	// Root is the root-key re-key, opened only when the plan reads the Secret; nil
	// plans no re-key (a caller with no cluster of its own).
	Root *RootKey
	// CallerConfirms says the flow shows the plan and asks itself, as a migration's
	// single confirm does.
	CallerConfirms bool

	// AddressTimeout is how long the Gateway has to say it has no address; zero means
	// the constant.
	AddressTimeout time.Duration
	// ProbeTimeout is the whole wait for the Gateway to be Programmed; zero means
	// ProbeTimeout.
	ProbeTimeout time.Duration
	// ReachTimeout is how long that address gets to answer HTTP; zero means
	// ReachTimeout.
	ReachTimeout time.Duration
	// PoolTimeout bounds the MetalLB webhook refusing its pool; zero means two minutes.
	PoolTimeout time.Duration
	// WebhookTimeout bounds cert-manager's webhook refusing the first issuer apply; zero
	// means two minutes.
	WebhookTimeout time.Duration
	// RootTimeout bounds the root Certificate's wait before the CA issuer is applied.
	RootTimeout time.Duration
	// Poll is how often a refused pool is retried. Zero means two seconds.
	Poll time.Duration
}

// Result is what happened, for the caller and for tests.
type Result struct {
	Plan       Plan
	Installed  []string
	Verified   []string
	NotHandled []string
	// Guard is the guard's state after this run: nil when the plan had no guard
	// step, else on or off, for the caller that installs or removes the boot unit.
	Guard *bool
}

// report is the one place the flow writes.
func (d *Decision) report() say.Reporter { return say.Or(d.Say, nil) }

// Apply plans, asks and applies the platform layer.
func (d *Decision) Apply(ctx context.Context, components []bootstrap.ComponentResult) (Result, error) {
	plan, err := d.PlanFor(ctx, components)
	if err != nil {
		return Result{NotHandled: plan.NotHandled}, err
	}
	return d.ApplyPlan(ctx, plan)
}

// PlanFor is the plan Apply would make, the guard's detected step included, with
// nothing written and no question asked: a flow that shows the plan before its own
// confirm prints this one, asks (AskGuard), then applies it (ApplyPlan).
//
// The components are first made the run's own where box owns the release carrying
// them (Manage): a box that already has Envoy Gateway, MetalLB or cert-manager gets
// the release moved to the pin rather than the capability "used" at whatever version
// it was installed with.
func (d *Decision) PlanFor(ctx context.Context, components []bootstrap.ComponentResult) (Plan, error) {
	// What this reads is the cluster and the registry, and the plan it makes is the
	// first thing that prints: one line covers the apparent pause before it.
	reading := d.report().Start(say.Op{Label: "checking platform releases"})
	defer reading.Done("")
	components, err := Manage(ctx, components, d.Releases)
	if err != nil {
		return Plan{}, err
	}
	plan, err := BuildPlan(d.Pins, components, d.GatewayClass, d.ACMEServer)
	if err != nil {
		return plan, err
	}
	plan = withFirewall(plan, d.Firewall)
	d.markManifests(ctx, &plan)
	if err := d.resolve(ctx, &plan); err != nil {
		return plan, err
	}
	if err := d.planRootKey(ctx, &plan); err != nil {
		return plan, err
	}
	d.detectGuard(ctx, &plan)
	return plan, nil
}

// planRootKey marks the issuer step and adds the plan's note when this run would
// replace the root's key: the confirm names the change before anything is written.
func (d *Decision) planRootKey(ctx context.Context, plan *Plan) error {
	if d.Root == nil {
		return nil
	}
	replace, label, err := d.Root.Plan(ctx)
	if err != nil || !replace {
		return err
	}
	for i := range plan.Steps {
		if plan.Steps[i].Kind != StepIssuers {
			continue
		}
		plan.Steps[i].Rekey = true
		plan.Notes = append(plan.Notes, fmt.Sprintf("box's root: P-%d, replacing its %s key", RootKeyBits, label))
		return nil
	}
	return nil
}

// AskGuard settles the guard before a flow's own confirm, once: it asks the question
// a plan from PlanFor left open, writes an answer this run decided itself, and
// reports whether it asked.
func (d *Decision) AskGuard(plan *Plan) (bool, error) {
	return d.askGuard(plan)
}

// ApplyPlan applies a plan a flow showed and answered: it detects and asks nothing
// again, so the steps that run are the ones the person saw.
//
//nolint:gocognit // the steps are one switch: one case per kind of write, in application order.
func (d *Decision) ApplyPlan(ctx context.Context, plan Plan) (Result, error) {
	var res Result
	res.NotHandled = plan.NotHandled
	res.Plan = plan
	r := d.report()
	if !d.CallerConfirms {
		printPlan(r, plan)
	}

	if len(plan.Steps) == 0 {
		return res, nil
	}

	// The checks below are reads, the last before the confirm and the first write, and on
	// a fresh kubeconfig they are ~56 questions right after the person's "yes": one line
	// says what the run is doing however long the API takes.
	check := r.Start(say.Op{
		Name:  "access",
		Label: "checking cluster access",
		Plain: "checking cluster access",
	})
	cl, err := d.Open()
	if err != nil {
		check.Failed(err)
		return res, err
	}
	if err := preflight(ctx, cl, preflightAccess(plan)); err != nil {
		check.Failed(err)
		return res, err
	}
	check.Done("")

	// The guard's question comes before the layer's own: it is about the host the
	// layer is reached through, and its answer is root's to keep.
	if _, err := d.askGuard(&plan); err != nil {
		return res, err
	}
	// The answer may have dropped the guard's step: the caller sees what ran.
	res.Plan = plan

	if !d.CallerConfirms && planChanges(plan) {
		ok, err := d.Confirm.Ask("install the platform layer?", false)
		if err != nil {
			return res, err
		}
		if !ok {
			r.Line("oh heck, nvm")
			return res, ErrCancelled
		}
	}

	// answered is what the plan's question found; every step with Unless runs or not
	// depending on it.
	answered := ""
	runs := newComponentRuns(r)
	for _, s := range plan.Steps {
		if s.Unless != "" && answered != "" {
			continue
		}
		run := runs.begin(s)
		switch s.Kind {
		case StepRelease:
			if s.Foreign {
				return res, fmt.Errorf("a Helm release named %s already exists in %s, but box did not install it (no %s=%s label): box will not upgrade another operator's release. Remove it, or use the implementation it provides",
					s.Release.Name, s.Release.Namespace, kube.ManagedByLabel, kube.ManagedBy)
			}
			if AtPin(s.InstalledVersion, s.Release.Version) {
				r.Detail(fmt.Sprintf("%s in %s: already at %s", s.Release.Name, s.Release.Namespace, s.Release.Version))
				res.Verified = append(res.Verified, s.Release.Name)
			} else {
				r.Detail("installing " + s.Release.String())
				if err := d.Releases.Install(ctx, s.Release); err != nil {
					run.fail(err)
					return res, err
				}
				r.Detail(fmt.Sprintf("installed %s in %s", s.Release.Name, s.Release.Namespace))
				res.Installed = append(res.Installed, s.Release.Name)
			}
			for _, w := range s.Wait {
				if err := d.await(ctx, cl, w); err != nil {
					run.fail(err)
					return res, err
				}
			}
		case StepManifests:
			for _, w := range s.Before {
				if err := d.await(ctx, cl, w); err != nil {
					run.fail(err)
					return res, err
				}
			}
			r.Detail("applying " + s.What)
			if err := cl.Apply(ctx, s.Documents); err != nil {
				run.fail(err)
				return res, fmt.Errorf("%s: %w", s.What, err)
			}
			res.Installed = append(res.Installed, s.What)
			for _, w := range s.Wait {
				if err := d.await(ctx, cl, w); err != nil {
					run.fail(err)
					return res, err
				}
			}
		case StepPool:
			if err := d.applyPool(ctx, cl); err != nil {
				run.fail(err)
				return res, err
			}
			res.Installed = append(res.Installed, "MetalLB address pool")
		case StepIssuers:
			if err := d.applyIssuers(ctx, cl, s); err != nil {
				run.fail(err)
				return res, err
			}
			res.Installed = append(res.Installed, s.What)
		case StepGuard:
			if err := d.applyGuard(ctx); err != nil {
				run.fail(err)
				return res, err
			}
			res.Installed = append(res.Installed, "the host guard")
			on := d.Guard.On
			res.Guard = &on
		case StepGuardRemove:
			if d.Guard.PlanOnly {
				r.Detail("host guard: plan only, so box removed no rule")
				break
			}
			if d.HostGuard == nil {
				return res, errors.New("the plan removes the host guard and this run has no way to change the host's packet filter")
			}
			if err := d.HostGuard.Remove(ctx); err != nil {
				if errors.Is(err, hostguard.ErrNoPacketFilter) {
					// Nothing to remove, and the same fact a write records: said
					// once, then one log line.
					d.guardCannotFilter()
					off := false
					res.Guard = &off
					break
				}
				if d.Guard.Installed {
					run.fail(err)
					return res, err
				}
				r.Warn("host guard not removed: " + guardAdvice(err))
				break
			}
			r.Detail("removed the host guard's table")
			res.Installed = append(res.Installed, "removed the host guard")
			off := false
			res.Guard = &off
		case StepFirewall:
			if d.HostFirewall == nil {
				return res, errors.New("the plan trusts the cluster's pod and service networks with firewalld, and this run has no way to change the host's firewall")
			}
			if err := d.HostFirewall.Trust(ctx, s.CIDRs); err != nil {
				run.fail(err)
				return res, err
			}
			r.Detail("firewalld trusts " + strings.Join(s.CIDRs, " and "))
			res.Installed = append(res.Installed, "firewalld trusted zone")
		case StepGatewayAddress:
			answer, err := d.gatewayAddress(ctx, s.Mode)
			if err != nil {
				return res, err
			}
			answered = answer.Address
		case StepReachable:
			ipv6, err := d.gatewayIPv6(ctx, cl)
			if err != nil {
				run.fail(err)
				return res, err
			}
			address, err := d.reachable(ctx)
			if err != nil {
				return res, err
			}
			if ipv6 != "" {
				d.reachableIPv6(ctx, ipv6)
				if address, err = d.reachable(ctx); err != nil {
					return res, err
				}
			}
			res.Verified = append(res.Verified, "Gateway "+address)
			// The address is the one fact worth keeping: what the person types.
			runs.fact(address)
		}
		runs.end()
	}
	runs.finish()
	return res, nil
}

// componentRun is one component's row: started at its first step and finished as
// soon as another component's step needs the one live line, so an install that
// flashed by leaves its row before the next one starts.
type componentRun struct {
	// key is the component's plan group; "" is a step that is its own row.
	key    string
	handle say.Handle
	// own is a step in no component: it ends when the step does.
	own bool
	// facts are what the row says besides the duration.
	facts []string
}

// componentRuns keeps one row per component for the length of one apply.
type componentRuns struct {
	r say.Reporter
	// current is the row the step being applied belongs to.
	current *componentRun
}

// newComponentRuns is one apply's rows: there is one live line, so a component's
// row is drawn when another component's step takes it.
func newComponentRuns(r say.Reporter) *componentRuns {
	return &componentRuns{r: r}
}

// begin starts this step's component row, or returns the one already running; a
// step in no component is its own row. A different component's row is finished
// first: only one line animates, and a row that is no longer animating is done.
func (c *componentRuns) begin(s Step) *componentRun {
	key := planGroupOf(s)
	if c.current != nil && c.current.key != key {
		c.done(c.current)
	}
	if key == "" {
		c.current = &componentRun{own: true, handle: c.r.Start(componentOp("", s))}
		return c.current
	}
	if run := c.current; run != nil && run.key == key {
		return run
	}
	run := &componentRun{key: key, handle: c.r.Start(componentOp(key, s))}
	c.current = run
	return run
}

// componentOp is a component's step: the name its row will carry, and the live line
// that says what this run does to it. A component's own releases and the Gateway's
// address carry its name; the writes after them are named by the plan, so a run
// does not print one name three times.
func componentOp(key string, s Step) say.Op {
	what := planText(s)
	if key == "" {
		return say.Op{Name: what, Label: what, Plain: what}
	}
	name := componentName(key)
	switch s.Kind {
	case StepRelease:
		row := "installing " + name
		switch {
		case AtPin(s.InstalledVersion, s.Release.Version):
			row = "verifying " + name
		case s.InstalledVersion != "":
			row = "upgrading " + name
		}
		return say.Op{Name: name, Label: row, Plain: row}
	case StepGatewayAddress, StepReachable:
		// The address and its proof are one row, named for what it says: the
		// component's own row above already carries Envoy Gateway's name.
		return say.Op{Name: "Gateway address", Label: what}
	}
	return say.Op{Name: what, Label: what}
}

// end finishes a step that is its own row; a component's row ends when another
// component's step begins, or at the end of the run.
func (c *componentRuns) end() {
	if c.current == nil || !c.current.own {
		return
	}
	c.done(c.current)
}

// fact adds one fact to the running component's row: the Gateway's address is what
// the row for its address step says.
func (c *componentRuns) fact(text string) {
	if text == "" || c.current == nil {
		return
	}
	c.current.facts = append(c.current.facts, text)
}

// finish closes a row whose last step never ran, so a stopped run leaves no
// half-drawn component.
func (c *componentRuns) finish() {
	if c.current != nil {
		c.done(c.current)
	}
}

func (c *componentRuns) done(run *componentRun) {
	if run == nil || run.handle == nil {
		return
	}
	run.handle.Done(strings.Join(run.facts, " · "))
	run.handle = nil
	if c.current == run {
		c.current = nil
	}
}

// fail ends a component's row as a ✗; the command renders the error once.
func (run *componentRun) fail(err error) {
	if run == nil || run.handle == nil {
		return
	}
	run.handle.Failed(err)
	run.handle = nil
}

// componentName is the name a component's row carries: the one the plan used.
func componentName(key string) string {
	for _, c := range planComponents {
		if c.key == key {
			return c.name
		}
	}
	return key
}

// resolve reads which releases are deployed, so the plan says install or verify. A
// release at another version is an upgrade: Helm's action, one write.
func (d *Decision) resolve(ctx context.Context, plan *Plan) error {
	boxMetalLB := false
	for i := range plan.Steps {
		s := &plan.Steps[i]
		if s.Kind != StepRelease {
			continue
		}
		v, owned, ok, err := d.Releases.Version(ctx, s.Release.Name, s.Release.Namespace)
		if err != nil {
			return err
		}
		if ok && owned {
			s.InstalledVersion = v
			if s.Release.Name == MetalLBRelease {
				boxMetalLB = true
			}
			continue
		}
		if ok {
			// A same-named release box did not install is the operator's. A conditional
			// step may never run, so it is only marked; an unconditional one is refused
			// before the confirm.
			s.Foreign = true
			if s.Unless == "" {
				return fmt.Errorf("a Helm release named %s already exists in %s, but box did not install it (no %s=%s label): box will not upgrade another operator's release. Remove it, or use the implementation it provides",
					s.Release.Name, s.Release.Namespace, kube.ManagedByLabel, kube.ManagedBy)
			}
		}
	}
	if boxMetalLB {
		// Box's own MetalLB is already there: verify or upgrade it, and drop the
		// Gateway question, since box's MetalLB is exactly what gives the Gateway an
		// address and keeping the question would skip its upgrade.
		plan.settle()
	}
	return nil
}

// settle drops the Gateway question and makes every conditional step unconditional.
func (p *Plan) settle() {
	steps := make([]Step, 0, len(p.Steps))
	for _, s := range p.Steps {
		if s.Kind == StepGatewayAddress {
			continue
		}
		s.Unless = ""
		steps = append(steps, s)
	}
	p.Steps = steps
}

// gatewayAddress asks whether the Gateway got an address without box's MetalLB: in
// auto mode no address installs MetalLB, in external mode it is a refusal.
func (d *Decision) gatewayAddress(ctx context.Context, mode bootstrap.PlatformMode) (GatewayAnswer, error) {
	p, err := d.probe()
	if err != nil {
		return GatewayAnswer{}, err
	}
	r := d.report()
	quick := d.AddressTimeout
	if quick <= 0 {
		quick = AddressTimeout
	}
	timeout := d.ProbeTimeout
	if timeout <= 0 {
		timeout = ProbeTimeout
	}
	if quick > timeout || mode == bootstrap.ModeExternal {
		// External mode said something else hands out addresses, and a slow
		// LoadBalancer is still a working one: it gets the whole wait.
		quick = timeout
	}
	r.Detail(fmt.Sprintf("waiting up to %s for Gateway %s/%s to report an address", quick, GatewayNamespace, GatewayName))
	answer, err := p.Address(ctx, quick)
	if err != nil {
		return answer, err
	}
	if settling(answer) && timeout > quick {
		// Only "no address, AddressNotAssigned" is an answer at the short deadline;
		// anything else gets the rest of the whole wait.
		r.Detail(fmt.Sprintf("the Gateway is still settling (%s); waiting up to another %s", reasonOr(answer.Reason), timeout-quick))
		answer, err = p.Address(ctx, timeout-quick)
		if err != nil {
			return answer, err
		}
	} else {
		timeout = quick
	}
	switch {
	case answer.Address != "" && answer.Ready() && mode == bootstrap.ModeExternal:
		r.Detail("the Gateway has an address from the external LoadBalancer: " + answer.Address + readinessNote(answer))
	case answer.Address != "" && answer.Ready():
		r.Detail("the Gateway already has an address: " + answer.Address + "; MetalLB and its address pool are not installed" + readinessNote(answer))
	case answer.Address != "" || !deferredReason(answer.Reason):
		// An address the Gateway will not call Programmed, or no address for a reason
		// an address layer cannot answer: installing MetalLB over either hides it.
		return answer, gatewayFailure(answer, timeout)
	case mode == bootstrap.ModeExternal:
		return answer, fmt.Errorf("platform.loadbalancer.mode is external, but Gateway %s/%s got no address within %s (%s): something else has to assign one (MetalLB, k3s servicelb or a cloud provider). Install it and run `box bootstrap` again, or set platform.loadbalancer.mode=auto to let box install MetalLB",
			GatewayNamespace, GatewayName, timeout, reasonOr(answer.Reason))
	default:
		r.Detail(fmt.Sprintf("the Gateway has no address (%s) after waiting up to %s; installing MetalLB", reasonOr(answer.Reason), timeout))
	}
	return answer, nil
}

// reachable is the last check on every path: the Gateway's address must answer HTTP
// from this host, not only in the API server's opinion.
func (d *Decision) reachable(ctx context.Context) (string, error) {
	p, err := d.probe()
	if err != nil {
		return "", err
	}
	timeout := d.ProbeTimeout
	if timeout <= 0 {
		timeout = ProbeTimeout
	}
	// MetalLB and its pool are in place by now, so a second AddressNotAssigned is the
	// end of what box can do.
	r := d.report()
	r.Detail(fmt.Sprintf("waiting up to %s for Gateway %s/%s to be Programmed with its address", timeout, GatewayNamespace, GatewayName))
	answer, err := p.Address(ctx, timeout)
	if err != nil {
		return "", err
	}
	switch {
	case answer.Address == "" && deferredReason(answer.Reason):
		return "", fmt.Errorf("Gateway %s/%s still has no address after another %s (%s): its Service got no LoadBalancer address and box has nothing left to install",
			GatewayNamespace, GatewayName, timeout, reasonOr(answer.Reason))
	case answer.Address == "" || !answer.Ready():
		return "", gatewayFailure(answer, timeout)
	}
	retry := d.ReachTimeout
	if retry <= 0 {
		retry = ReachTimeout
	}
	r.Detail(fmt.Sprintf("checking that the Gateway answers on %s:80 from this host", answer.Address))
	code, err := p.Reachable(ctx, answer.Address, retry)
	if err != nil {
		return "", fmt.Errorf("the Gateway has address %s, but nothing answers on %s:80 from this host: %w", answer.Address, answer.Address, err)
	}
	r.Detail(fmt.Sprintf("the Gateway answers on %s:80 (HTTP %d)", answer.Address, code))
	return answer.Address, nil
}

// probe builds the Gateway probe, or says the binary has none.
func (d *Decision) probe() (GatewayProbe, error) {
	if d.Probe == nil {
		return nil, errNoProbe
	}
	p, err := d.Probe()
	if err != nil {
		return nil, fmt.Errorf("Gateway probe: %w", err)
	}
	return p, nil
}

// gatewayFailure is the refusal when an address layer will not fix the Gateway: it has
// an address but is not ready, or none and a reason MetalLB cannot answer.
func gatewayFailure(answer GatewayAnswer, timeout time.Duration) error {
	what := "has no address and is not Programmed"
	if answer.Address != "" {
		what = "has address " + answer.Address + " but is not Programmed"
		if answer.Programmed() {
			what = "has address " + answer.Address + " but its Envoy proxy rollout is not complete"
		}
	}
	reason := reasonOr(answer.Reason)
	if answer.Message != "" {
		reason += ": " + answer.Message
	}
	if answer.ProxyState != "" {
		reason += "; " + answer.ProxyState
	}
	return fmt.Errorf("Gateway %s/%s %s after %s (%s)", GatewayNamespace, GatewayName, what, timeout, reason)
}

// settling says a short-deadline answer is not one to act on: the Gateway exists,
// is neither Programmed nor plainly unassigned. Envoy reports NoResources with its
// address assigned while the proxy rolls out, the common case where a LoadBalancer
// already exists.
func settling(a GatewayAnswer) bool {
	if a.missing {
		return false
	}
	if a.Address != "" && a.Ready() {
		return false
	}
	return a.Address != "" || a.Reason != gatewayAddressNotAssigned
}

// deferredReason is a reason about the address layer still arriving, not the data
// plane: anything else (NoResources, AddressNotUsable) makes box stop rather than
// installing MetalLB over it.
func deferredReason(reason string) bool {
	return reason == "" || reason == gatewayAddressNotAssigned
}

// readinessNote names the proxy fallback in a detail line when the controller's
// Programmed condition still says NoResources.
func readinessNote(a GatewayAnswer) string {
	if source := a.ReadySource(); source != "" {
		return " (" + source + ")"
	}
	return ""
}

// reasonOr is the Gateway's own word, or "not reconciled yet" when it has none.
func reasonOr(reason string) string {
	if reason == "" {
		return "not reconciled yet"
	}
	return reason
}

func (d *Decision) await(ctx context.Context, cl Cluster, w Wait) error {
	r := d.report()
	label := w.String()
	if w.Kind == WaitDNS {
		label = "cluster DNS (" + w.Namespace + "/" + w.Name + ")"
	}
	r.Detail("waiting for " + label)
	if err := cl.Await(ctx, w); err != nil {
		return fmt.Errorf("%s: %w", label, err)
	}
	if w.Kind == WaitDNS {
		r.Detail("cluster DNS is ready")
	} else {
		r.Detail(w.String() + ": rolled out")
	}
	return nil
}

// retryApply applies docs until the API server accepts them or the bound expires.
// Both webhooks -- MetalLB's pool and cert-manager's issuers -- are served by pods
// Ready before they can accept a connection, and the chart's wait only proves
// Readiness. The last refusal is returned: it is the operator's to fix.
func (d *Decision) retryApply(ctx context.Context, cl Cluster, docs []map[string]any, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 2 * time.Minute
	}
	poll := d.Poll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	var last error
	waited, err := wait.Until(ctx, timeout, poll, func(ctx context.Context) (bool, error) {
		if applyErr := cl.Apply(ctx, docs); applyErr != nil {
			last = applyErr
			return false, nil
		}
		return true, nil
	})
	if err != nil {
		return err
	}
	if !waited.Done {
		return last
	}
	return nil
}

// applyPool writes MetalLB's pool and advertisement, retried until the webhook answers.
func (d *Decision) applyPool(ctx context.Context, cl Cluster) error {
	r := d.report()
	r.Detail("applying the MetalLB address pool")
	addresses, err := d.nodeAddresses(ctx, cl)
	if err != nil {
		return fmt.Errorf("MetalLB address pool: %w", err)
	}
	prefixes := hostPrefixes(addresses)
	if len(addresses) == 1 {
		kept, err := poolIPv6(ctx, cl)
		if err != nil {
			return fmt.Errorf("MetalLB address pool: %w", err)
		}
		prefixes = append(prefixes, kept...)
	}
	docs, err := poolObjects(prefixes)
	if err != nil {
		return fmt.Errorf("MetalLB address pool: %w", err)
	}
	wait := d.PoolTimeout
	if wait <= 0 {
		wait = 2 * time.Minute
	}
	if err := d.retryApply(ctx, cl, docs, wait); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("MetalLB refused its address pool for %s: %w (the chart is installed; fix the cause and run `box bootstrap` again)", wait, err)
	}
	r.Detail(fmt.Sprintf("applied IPAddressPool %s (%s) and L2Advertisement %s", MetalLBPoolName, strings.Join(prefixes, ", "), MetalLBL2Name))
	return nil
}

// MetalLB clears a RequireDualStack Service's IPv4 address too when its pool has no IPv6 one:
// https://github.com/metallb/metallb/blob/v0.16.2/controller/service.go#L127
func poolIPv6(ctx context.Context, cl Cluster) ([]string, error) {
	pool, ok, err := cl.Get(ctx, "metallb.io", "v1beta1", "IPAddressPool", MetalLBNamespace, MetalLBPoolName)
	if err != nil || !ok {
		return nil, err
	}
	addresses, _, err := unstructured.NestedStringSlice(pool, "spec", "addresses")
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(addresses, func(a string) bool { return !strings.Contains(a, ":") }), nil
}

func (d *Decision) nodeAddresses(ctx context.Context, cl Cluster) ([]string, error) {
	v4, err := cl.PrimaryInternalIP(ctx)
	if err != nil {
		return nil, err
	}
	v6, err := cl.NodeIPv6(ctx)
	if err != nil {
		return nil, err
	}
	if v6 == "" {
		return []string{v4}, nil
	}
	host := d.Net
	if host == nil {
		host = bootstrap.LinuxNet{}
	}
	if _, here := host.InterfaceFor(v4); here {
		if _, held := host.InterfaceFor(v6); !held {
			if up, err := host.Uplink(); err == nil && up.Address6 != "" {
				d.report().Detail(fmt.Sprintf("this host's IPv6 address is %s now, not the node's %s", up.Address6, v6))
				v6 = up.Address6
			}
		}
	}
	return []string{v4, v6}, nil
}

func (d *Decision) gatewayIPv6(ctx context.Context, cl Cluster) (string, error) {
	addresses, err := d.nodeAddresses(ctx, cl)
	if err != nil {
		return "", fmt.Errorf("the Gateway's IPv6 address: %w", err)
	}
	if len(addresses) < 2 {
		return "", nil
	}
	for _, release := range [][2]string{{MetalLBRelease, MetalLBNamespace}, {EnvoyGatewayRelease, EnvoyGatewayNamespace}} {
		_, owned, exists, err := d.Releases.Version(ctx, release[0], release[1])
		if err != nil {
			return "", fmt.Errorf("the Gateway's IPv6 address: %w", err)
		}
		if !exists || !owned {
			d.report().Detail(release[0] + " is not box's, so the Gateway keeps its own addresses")
			return "", nil
		}
	}
	if err := d.applyPool(ctx, cl); err != nil {
		return "", err
	}
	docs, err := dualStackGateway()
	if err != nil {
		return "", fmt.Errorf("the Gateway's IPv6 address: %w", err)
	}
	if err := cl.ApplyWith(ctx, kube.IPv6Manager, docs); err != nil {
		return "", fmt.Errorf("the Gateway's IPv6 address: %w", err)
	}
	return addresses[1], nil
}

func (d *Decision) reachableIPv6(ctx context.Context, address string) {
	retry := d.ProbeTimeout
	if retry <= 0 {
		retry = ProbeTimeout
	}
	p, err := d.probe()
	if err == nil {
		_, err = p.Reachable(ctx, address, retry)
	}
	if err != nil {
		d.report().Warn(fmt.Sprintf("nothing answers on %s, so your apps only open over IPv4: %v", address, err))
		return
	}
	d.report().Detail(fmt.Sprintf("the Gateway answers on [%s]:80", address))
}

func (d *Decision) applyIssuers(ctx context.Context, cl Cluster, s Step) error {
	r := d.report()
	step := r.Start(say.Op{Label: "applying the cert-manager ClusterIssuers and box's root"})
	wait := d.WebhookTimeout
	if wait <= 0 {
		wait = 2 * time.Minute
	}
	waves, err := splitIssuers(s.Documents)
	if err != nil {
		step.Failed(err)
		return err
	}
	if err := d.retryApply(ctx, cl, waves.beforeRoot, wait); err != nil {
		step.Failed(err)
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("cert-manager's webhook refused its ClusterIssuers for %s: %w (cert-manager is installed; fix the cause and run `box bootstrap` again)", wait, err)
	}
	// A root on another key is replaced now, after the Certificate's new size is
	// applied: cert-manager generates the key from the spec it finds, so a delete
	// before this apply would make a key on the old curve.
	if s.Rekey {
		if d.Root == nil {
			step.Failed(ErrNoRootKey)
			return ErrNoRootKey
		}
		replaced, err := d.Root.Replace(ctx)
		if err != nil {
			step.Failed(err)
			return err
		}
		if replaced {
			if err := d.Root.Await(ctx); err != nil {
				step.Failed(err)
				return err
			}
		}
	}
	// The root's Certificate is issued by the bootstrap issuer applied above, and the
	// CA issuer below signs with its Secret: applied first, it would point at a Secret
	// that does not exist, and every host's Certificate would wait on the wrong
	// failure. So: root Ready, then the issuer that uses it.
	if err := d.awaitRoot(ctx, cl); err != nil {
		return err
	}
	if err := d.retryApply(ctx, cl, waves.ca, wait); err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("cert-manager's webhook refused its ClusterIssuers for %s: %w (cert-manager is installed; fix the cause and run `box bootstrap` again)", wait, err)
	}
	r.Detail(fmt.Sprintf("applied ClusterIssuers %s and %s, and the root they sign with", LetsEncryptIssuer, SelfSignedIssuer))
	return nil
}

// RootTimeout is how long box's root Certificate gets to be Ready: a local signing
// operation, so the bound is a webhook and a controller catching up, not DNS.
const RootTimeout = 2 * time.Minute

// awaitRoot waits for box's root Certificate, polling to the deadline and reporting
// cert-manager's own reason: the root is the one thing a self-signed box can never
// re-derive, so a guess wastes a run that could have said what is wrong.
func (d *Decision) awaitRoot(ctx context.Context, cl Cluster) error {
	timeout := d.RootTimeout
	if timeout <= 0 {
		timeout = RootTimeout
	}
	poll := d.Poll
	if poll <= 0 {
		poll = 2 * time.Second
	}
	r := d.report()
	r.Detail(fmt.Sprintf("waiting up to %s for Certificate %s/%s to be Ready", timeout, CertManagerNamespace, RootCertificateName))
	reason := ""
	waited, err := wait.Until(ctx, timeout, poll, func(ctx context.Context) (bool, error) {
		ready, why, err := cl.CertificateReady(ctx, CertManagerNamespace, RootCertificateName)
		if err != nil {
			// A failed read is not a slow Certificate: stop rather than spending the
			// budget on a broken client.
			return false, err
		}
		if !ready {
			reason = why
		}
		return ready, nil
	})
	if err != nil {
		if ctx.Err() != nil {
			return ctx.Err()
		}
		return fmt.Errorf("box's root Certificate %s/%s: %w", CertManagerNamespace, RootCertificateName, err)
	}
	if !waited.Done {
		if reason == "" {
			reason = certNotReadyReason
		}
		return fmt.Errorf("box's root Certificate %s/%s is not Ready after %s (%s): every self-signed host's certificate is issued by it, so box stopped before the CA issuer; run `box bootstrap` again once cert-manager has issued it",
			CertManagerNamespace, RootCertificateName, timeout, reason)
	}
	r.Detail(fmt.Sprintf("Certificate %s/%s: Ready", CertManagerNamespace, RootCertificateName))
	return nil
}

// envoyGatewayRelease is the one chart box installs for the Gateway, with its Lua
// extension on: the login's filter needs it, and a box that installs the controller
// owes the page the flag. Lua stays off for a class box did not install.
func envoyGatewayRelease(version string) Release {
	return Release{
		Name:      EnvoyGatewayRelease,
		Namespace: EnvoyGatewayNamespace,
		Ref:       EnvoyGatewayRef,
		Chart:     EnvoyGatewayChart,
		Version:   version,
		Values: map[string]any{
			"config": map[string]any{
				"envoyGateway": map[string]any{
					"extensionApis": map[string]any{"enableLua": true},
				},
			},
			// The chart carries no checksum of its configuration on the pod, so the flag
			// alone would reach the running controller only when the kubelet syncs the
			// mount. Changing the pod template makes Helm roll the controller and wait,
			// so nothing writes the filter into a controller that still has Lua off.
			// Helm merges this with the chart's own pod annotations.
			"deployment": map[string]any{
				"pod": map[string]any{
					"annotations": map[string]any{LuaAnnotation: "on"},
				},
			},
		},
	}
}

// LuaAnnotation marks the Envoy Gateway controller's pod as started with the Lua
// extension on.
const LuaAnnotation = "s5n.io/lua"

// Preview is the plan for a cluster whose layer is not applied yet, shown before a
// flow's one question: what Apply builds, plus the firewall line. It does not resolve
// against the cluster, since every step is an install on nothing.
func Preview(pins release.Versions, components []bootstrap.ComponentResult, class, acmeServer string, firewall bootstrap.FirewallState) (Plan, error) {
	plan, err := BuildPlan(pins, components, class, acmeServer)
	if err != nil {
		return plan, err
	}
	return withFirewall(plan, firewall), nil
}

// BuildPlan turns the component results into the ordered list of writes. Pure: no
// cluster, no clock. Only `install` produces a release; `use` and `verify` leave an
// implementation alone and `stop` refuses the run. Every version is the release's.
//
// The Gateway box owns is written on every run on the chosen class, because the
// chart's routes attach to it. The GatewayClass itself is written only when box
// installs Envoy Gateway: a class someone else's controller serves is not box's.
func BuildPlan(pins release.Versions, components []bootstrap.ComponentResult, gatewayClass, acmeServer string) (Plan, error) {
	var plan Plan
	byComponent := make(map[bootstrap.PlatformComponent]bootstrap.ComponentResult, len(components))
	for _, c := range components {
		if c.Action == actionStop {
			return Plan{}, fmt.Errorf("platform conflict: %s: %s", c.Component, c.Reason)
		}
		byComponent[c.Component] = c
	}
	if gatewayClass == "" {
		return Plan{}, errors.New("no GatewayClass: box bootstrap chooses one before planning the Gateway")
	}

	gwAPI := byComponent[bootstrap.ComponentGatewayAPI]
	gw := byComponent[bootstrap.ComponentGateway]
	lb := byComponent[bootstrap.ComponentLoadBalancer]
	cm := byComponent[bootstrap.ComponentCertManager]

	// Envoy Gateway is both the CRDs and the controller: an install of either is one
	// release, and the case where box also creates the GatewayClass.
	installEnvoy := gwAPI.Action == actionInstall || gw.Action == actionInstall
	if installEnvoy {
		plan.Steps = append(plan.Steps, Step{
			Component: bootstrap.ComponentGatewayAPI,
			Kind:      StepRelease,
			Release:   envoyGatewayRelease(pins.EnvoyGateway),
			Wait:      []Wait{{Kind: WaitDeployment, Namespace: EnvoyGatewayNamespace, Name: EnvoyGatewayRelease}},
		})
	}

	// cert-manager is the TLS half, installed only when the decision says so (an
	// existing usable install is verified). Its CRDs ship with the chart, and
	// config.gatewayAPI.enabled is what makes the HTTP-01 solver work.
	if cm.Action == actionInstall {
		plan.Steps = append(plan.Steps, Step{
			Component: bootstrap.ComponentCertManager,
			Kind:      StepRelease,
			Release: Release{
				Name:      CertManagerRelease,
				Namespace: CertManagerNamespace,
				Ref:       CertManagerRef,
				Chart:     CertManagerChart,
				Version:   pins.CertManager,
				Values: map[string]any{
					"crds": map[string]any{"enabled": true},
					"config": map[string]any{
						"gatewayAPI": map[string]any{"enabled": true},
					},
				},
			},
			Wait: []Wait{
				{Kind: WaitDeployment, Namespace: CertManagerNamespace, Name: CertManagerRelease},
				{Kind: WaitDeployment, Namespace: CertManagerNamespace, Name: CertManagerRelease + "-webhook"},
				{Kind: WaitDeployment, Namespace: CertManagerNamespace, Name: CertManagerRelease + "-cainjector"},
			},
		})
	}

	// MetalLB is the address layer, which only the Gateway needs: the torrent port is a
	// NodePort, so a LoadBalancer Service exists only because the Gateway implementation
	// creates one -- which makes the Gateway's own status the probe.
	//
	// managed installs it first and asks nothing; auto applies the Gateway and installs
	// MetalLB only if it got no address; external owns nothing and only verifies.
	managedLB := lb.Action == actionInstall
	if managedLB {
		plan.Steps = append(plan.Steps, metalLBSteps(pins, "")...)
	}

	// Box's Gateway on every path: on `use` it is still box's object, since the chart's
	// HTTPRoutes name it.
	objects, err := gatewayObjects(gatewayClass, installEnvoy)
	if err != nil {
		return Plan{}, err
	}
	plan.Steps = append(plan.Steps, Step{
		Component: bootstrap.ComponentGateway,
		Kind:      StepManifests,
		What:      gatewayStepName(gatewayClass, installEnvoy),
		Plan:      "s5n Gateway and path policy",
		Documents: objects,
		// Envoy gets its readiness listener over xDS and resolves the controller by
		// name: on a cluster still settling, wait for DNS before creating the Gateway.
		Before: []Wait{{Kind: WaitDNS, Namespace: kubeDNSNamespace, Name: kubeDNSService}},
	})

	// The issuers are root's and every seedbox's Certificate names one: applied after
	// the Gateway they solve through, on every run, which is what repairs a cluster
	// whose issuers were removed.
	issuers, err := issuerObjects(acmeServer)
	if err != nil {
		return Plan{}, err
	}
	plan.Steps = append(plan.Steps, Step{
		Component: bootstrap.ComponentCertManager,
		Kind:      StepIssuers,
		What:      fmt.Sprintf("ClusterIssuers %s and %s", LetsEncryptIssuer, SelfSignedIssuer),
		Plan:      "ClusterIssuers: Let's Encrypt, self-signed",
		Documents: issuers,
	})

	switch lb.Action {
	case actionProbe:
		// auto: the Gateway's status decides. Asked every run -- a re-run asks the
		// Gateway already there, and a cluster with none answers at once.
		plan.Steps = append(plan.Steps, Step{
			Component: bootstrap.ComponentLoadBalancer,
			Kind:      StepGatewayAddress,
			Mode:      lb.Mode,
			What:      fmt.Sprintf("Gateway %s/%s getting an address", GatewayNamespace, GatewayName),
		})
		plan.Steps = append(plan.Steps, metalLBSteps(pins, UnlessGatewayAddress)...)
	case actionVerify:
		// external: no MetalLB ever; the question verifies the operator's layer.
		plan.Steps = append(plan.Steps, Step{
			Component: bootstrap.ComponentLoadBalancer,
			Kind:      StepGatewayAddress,
			Mode:      lb.Mode,
			What:      fmt.Sprintf("Gateway %s/%s getting an address", GatewayNamespace, GatewayName),
		})
	}

	// Every path ends the same way: the Gateway's address must answer HTTP from this
	// host, whoever assigned it.
	plan.Steps = append(plan.Steps, Step{
		Component: bootstrap.ComponentLoadBalancer,
		Kind:      StepReachable,
		What:      "the Gateway answering HTTP on 80",
		Plan:      "HTTP on :80",
	})

	// The admission policy is the tenancy contract: root installs it once and
	// `box adduser` binds it per namespace. Re-applying the same bytes is safe, and is
	// what repairs a policy that was removed.
	policy, err := ParseManifests(admissionPolicy)
	if err != nil {
		return Plan{}, fmt.Errorf("the admission policy manifest: %w", err)
	}
	plan.Steps = append(plan.Steps, Step{
		Component: bootstrap.ComponentGatewayAPI,
		Kind:      StepManifests,
		What:      "ValidatingAdmissionPolicies in s5n-system (the grant, enforced by the cluster)",
		Plan:      "admission policies",
		Documents: policy,
	})

	return plan, nil
}

// markManifests says which manifest steps box finds already there. Every run re-applies
// them, because that is what repairs a policy an operator removed; a plan that calls
// objects box can read "install" reads as a first install.
func (d *Decision) markManifests(ctx context.Context, plan *Plan) {
	var cl Cluster
	for i := range plan.Steps {
		s := &plan.Steps[i]
		if s.Kind != StepManifests || len(s.Documents) == 0 {
			continue
		}
		if cl == nil {
			opened, err := d.Open()
			if err != nil {
				// Nothing here is a refusal: the apply reads the cluster again.
				return
			}
			cl = opened
		}
		s.Already = allPresent(ctx, cl, s.Documents)
	}
}

// allPresent reports whether every document is in the cluster already. A read that
// fails says no, so the plan claims no check it did not make.
func allPresent(ctx context.Context, cl Cluster, docs []map[string]any) bool {
	for _, doc := range docs {
		obj := &unstructured.Unstructured{Object: doc}
		gvk := obj.GroupVersionKind()
		if gvk.Kind == "" || obj.GetName() == "" {
			return false
		}
		_, ok, err := cl.Get(ctx, gvk.Group, gvk.Version, gvk.Kind, obj.GetNamespace(), obj.GetName())
		if err != nil || !ok {
			return false
		}
	}
	return true
}

// withFirewall is the plan's line about the packet filter, its first step because
// everything box installs is reached through the host: kube-router routes pod-to-pod
// traffic through it, so a firewall that does not know the cluster's networks refuses
// Envoy's dial and every request behind the login fails.
//
// Only a host where box installed k0s has networks box may trust; elsewhere the plan
// carries the warning with the two commands.
func withFirewall(plan Plan, fw bootstrap.FirewallState) Plan {
	if !fw.Active {
		return plan
	}
	if len(fw.CIDRs) > 0 {
		// The plan names the zone and its networks; the screen row is the zone alone.
		line := "firewalld trusted zone: " + strings.Join(fw.CIDRs, " and ")
		plan.Steps = append([]Step{{
			Kind:    StepFirewall,
			Already: fw.Trusted,
			What:    line,
			Plan:    "firewalld trusted zone",
			CIDRs:   append([]string(nil), fw.CIDRs...),
		}}, plan.Steps...)
	}
	if fw.Warning != "" {
		plan.Warnings = append(plan.Warnings, fw.Warning)
	}
	return plan
}

// gatewayStepName names the Gateway step by the class box creates or found.
func gatewayStepName(class string, withClass bool) string {
	if withClass {
		return fmt.Sprintf("GatewayClass %s and Gateway %s/%s", class, GatewayNamespace, GatewayName)
	}
	return fmt.Sprintf("Gateway %s/%s on GatewayClass %s", GatewayNamespace, GatewayName, class)
}

// metalLBSteps are the address layer's two writes; the condition is empty when box
// owns the layer and set when the Gateway may get an address without it.
func metalLBSteps(pins release.Versions, unless Condition) []Step {
	return []Step{
		{
			Component: bootstrap.ComponentLoadBalancer,
			Kind:      StepRelease,
			Unless:    unless,
			Release: Release{
				Name:      MetalLBRelease,
				Namespace: MetalLBNamespace,
				Ref:       MetalLBRef,
				Chart:     MetalLBChart,
				Version:   pins.MetalLB,
				// box announces over L2 and never peers over BGP. frr-k8s, on by
				// default since 0.15, is BGP's: a DaemonSet, a webhook and a status
				// cleaner the install would wait on for nothing.
				Values: map[string]any{
					"frrk8s": map[string]any{"enabled": false},
					// one speaker has no peer to coordinate with, and memberlist
					// listens on the node's address (7946 tcp and udp).
					"speaker": map[string]any{"memberlist": map[string]any{"enabled": false}},
				},
			},
			Wait: []Wait{
				{Kind: WaitDeployment, Namespace: MetalLBNamespace, Name: MetalLBRelease + "-controller"},
				{Kind: WaitDaemonSet, Namespace: MetalLBNamespace, Name: MetalLBRelease + "-speaker"},
			},
		},
		{
			Component: bootstrap.ComponentLoadBalancer,
			Kind:      StepPool,
			Unless:    unless,
			What:      fmt.Sprintf("IPAddressPool %s (the node's InternalIP as a /32) and L2Advertisement %s", MetalLBPoolName, MetalLBL2Name),
			Plan:      "IPAddressPool: node IP /32, L2",
		},
	}
}

// preflightAccess is the RBAC the plan needs, a fixed list rather than every chart
// object: any identity with these is cluster-admin enough for the platform.
//
// Writes are an apply, not a create: the API server authorizes an apply as create for
// a new object and patch for an existing one, and asking only for create passed an
// identity that could not patch and failed after the confirm. The Gateway probe also
// lists the Envoy Gateway release Secrets, on every plan that waits on the Gateway.
func preflightAccess(plan Plan) []Access {
	access := []Access{
		{Verb: kube.VerbApply, Resource: "namespaces", What: "namespaces"},
		{Verb: kube.VerbApply, Group: "apiextensions.k8s.io", Resource: "customresourcedefinitions", What: "custom resource definitions"},
		{Verb: kube.VerbApply, Group: "rbac.authorization.k8s.io", Resource: "clusterroles", What: "cluster roles"},
		{Verb: kube.VerbApply, Group: "rbac.authorization.k8s.io", Resource: "clusterrolebindings", What: "cluster role bindings"},
		{Verb: kube.VerbApply, Group: "admissionregistration.k8s.io", Resource: "validatingadmissionpolicies", What: "validating admission policies"},
		{Verb: kube.VerbApply, Group: "gateway.networking.k8s.io", Resource: "gatewayclasses", What: "gateway classes"},
		{Verb: kube.VerbApply, Group: "gateway.networking.k8s.io", Resource: "gateways", Namespace: GatewayNamespace, What: "gateways"},
		{Verb: kube.VerbApply, Group: envoyGatewayGroup, Resource: "clienttrafficpolicies", Namespace: GatewayNamespace, What: "the edge's path policy"},
		{Verb: kube.VerbApply, Group: envoyGatewayGroup, Resource: "envoyproxies", Namespace: GatewayNamespace, What: "the edge's addresses"},
		{Verb: kube.VerbApply, Group: "metallb.io", Resource: "ipaddresspools", Namespace: MetalLBNamespace, What: "MetalLB address pools"},
		{Verb: kube.VerbApply, Group: "metallb.io", Resource: "l2advertisements", Namespace: MetalLBNamespace, What: "MetalLB L2 advertisements"},
		{Verb: kube.VerbApply, Group: "cert-manager.io", Resource: "clusterissuers", What: "cert-manager ClusterIssuers"},
	}
	for _, s := range plan.Steps {
		if s.Kind == StepIssuers && s.Rekey {
			access = append(access, Access{Verb: kube.VerbDelete, Resource: "secrets", Namespace: CertManagerNamespace, What: "box's root Secret in " + CertManagerNamespace})
		}
	}
	seen := map[string]bool{}
	namespaces := []string{}
	waitsGateway := false
	for _, s := range plan.Steps {
		if s.Kind == StepGatewayAddress || s.Kind == StepReachable {
			waitsGateway = true
		}
		if s.Kind != StepRelease {
			continue
		}
		if !seen[s.Release.Namespace] {
			seen[s.Release.Namespace] = true
			namespaces = append(namespaces, s.Release.Namespace)
		}
	}
	if waitsGateway {
		access = append(access, Access{Verb: kube.VerbList, Resource: "secrets", Namespace: EnvoyGatewayNamespace, What: "Envoy Gateway release Secrets in " + EnvoyGatewayNamespace})
	}
	for _, ns := range namespaces {
		for _, r := range []string{"deployments", "daemonsets", "services", "secrets", "configmaps", "serviceaccounts"} {
			access = append(access, Access{Verb: kube.VerbApply, Resource: r, Namespace: ns, What: r + " in " + ns})
		}
	}
	return access
}

// preflight is the gate before the confirm and the first write; the question, the
// verbs and the refusal live in internal/kube.
func preflight(ctx context.Context, cl Cluster, access []Access) error {
	return kube.Preflight(ctx, cl, access)
}
