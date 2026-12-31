package platform

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/wait"
)

// The Gateway probe. MetalLB exists only to give the Gateway's Service an address (the
// torrent port is a NodePort), so the capability to probe is the Gateway's own: an
// address or not. It can only be asked after the Gateway is applied, which is why the
// plan defers it past the confirm.
const (
	// AddressTimeout is how long the Gateway gets to say it has no address before
	// MetalLB is installed: the answer comes within seconds, so a longer wait is only
	// a pause with a known ending. Decision.AddressTimeout overrides it.
	AddressTimeout = 15 * time.Second
	// ProbeTimeout is the whole wait for the Gateway to be Programmed with an address:
	// anything but AddressNotAssigned at AddressTimeout gets the rest of it, those
	// reasons being transient until the deadline. Also the wait after MetalLB.
	// Decision.ProbeTimeout overrides it.
	ProbeTimeout = 60 * time.Second
	// ReachTimeout is how long the address gets to answer HTTP; Decision.ReachTimeout
	// overrides it.
	ReachTimeout = 30 * time.Second
	// probePoll is how often the Gateway's status is re-read.
	probePoll = 2 * time.Second
	// reachPoll is how often the HTTP check is retried.
	reachPoll = time.Second
	// reachRequestTimeout bounds one HTTP attempt.
	reachRequestTimeout = 3 * time.Second

	// gatewayAddressNotAssigned is the standard Programmed reason for an unassigned
	// address: the one condition MetalLB fixes. Any other reason is a failure.
	gatewayAddressNotAssigned = "AddressNotAssigned"
	// gatewayNoResources is the Programmed reason while Envoy's replicas roll out.
	gatewayNoResources = "NoResources"
	// envoyProxyLabels selects the Gateway's Envoy proxy Deployment, DaemonSet and pods.
	envoyProxyLabels = "app.kubernetes.io/name=envoy,gateway.envoyproxy.io/owning-gateway-name=" + GatewayName +
		",gateway.envoyproxy.io/owning-gateway-namespace=" + GatewayNamespace
	// diagnosticTimeout bounds the post-deadline proxy diagnosis when the wait timeout
	// itself is longer, so a stalled API or log stream cannot hold the failure open.
	diagnosticTimeout = 2 * time.Second
)

// GatewayAnswer is what the Gateway says about its address at the last read. Every
// field is evidence for the deadline decision: Programmed reasons are transient while
// the data plane rolls out, so box acts only on the answer at the deadline.
type GatewayAnswer struct {
	// Address is the first address the Gateway reports, or empty.
	Address string
	// Reason, Status and Message are the Programmed condition: AddressNotAssigned when
	// the Service has no address, else a reason about the data plane.
	Reason  string
	Status  string
	Message string
	// ProxyState is the proxy pods' state and latest warning when the wait fails.
	ProxyState string
	// ProxyReady says box verified the Envoy proxy Deployment or DaemonSet completed
	// its rollout. The controller's Status, Reason and Message stay exactly as read.
	ProxyReady bool
	// ClassInstalled says box did not install Envoy Gateway, so its proxy workload
	// layout is the operator's: readiness is the controller's Programmed condition and
	// the HTTP reachability check, without the box-installed proxy rollout gate.
	ClassInstalled bool
	// missing says there is no Gateway to ask, so the probe answers at once.
	missing bool
}

// Programmed reports whether the controller's own Programmed condition is True.
func (a GatewayAnswer) Programmed() bool { return a.Status == conditionTrue }

// Ready reports whether box can proceed. For a class-installed Gateway it is the
// controller's Programmed condition. For a Gateway on box's Envoy Gateway the
// controller must report Programmed (or still NoResources while its status lags) and
// box must verify the proxy rollout completed: the controller's Programmed test alone
// passes while an old ReplicaSet is still available or a DaemonSet rollout is partial.
func (a GatewayAnswer) Ready() bool {
	if a.ClassInstalled {
		return a.Programmed()
	}
	return a.ProxyReady && (a.Programmed() || a.Reason == gatewayNoResources)
}

// ReadySource names the proxy-rollout fallback and the controller condition it saw,
// or "" when the controller itself says Programmed or the Gateway is class-installed.
func (a GatewayAnswer) ReadySource() string {
	if a.ClassInstalled || !a.ProxyReady || a.Programmed() {
		return ""
	}
	return "Envoy proxy rollout complete; controller status still " + reasonOr(a.Reason)
}

// ReasonNoGateway is the answer's reason when there is no Gateway at all.
const ReasonNoGateway = "the Gateway does not exist"

// GatewayProbe answers the two questions about the Gateway box applies: has it an
// address, and does that address answer HTTP from this host.
type GatewayProbe interface {
	// Address waits up to timeout for an address and Programmed, returning the last
	// answer either way: NoResources and friends are normal while Envoy rolls out.
	Address(ctx context.Context, timeout time.Duration) (GatewayAnswer, error)
	// Reachable asks address for HTTP on 80, retrying: any status is an answer (an
	// empty Envoy answers 404), a refused or timed-out connection is not.
	Reachable(ctx context.Context, address string, retry time.Duration) (int, error)
}

// Gateway is the real GatewayProbe: the Gateway API object through the same
// client box applies it with, and a plain HTTP GET from this host.
type Gateway struct {
	k *Kubernetes
	// Client is the reachability client; nil means a direct one that follows no
	// redirects.
	Client *http.Client
	// Poll is how often the status is re-read; zero means two seconds.
	Poll time.Duration

	// reader replaces the cluster read in tests.
	reader gatewayReader
	// envoyOwned reports whether box owns the Envoy Gateway release it installed;
	// nil in tests means box's own layout. A class-installed Gateway is not gated on
	// the box-installed proxy layout.
	envoyOwned func(context.Context) (bool, error)
	// proxyCheck and diagnose replace the cluster reads in tests.
	proxyCheck func(context.Context) (bool, error)
	diagnose   func(context.Context) string
}

// gatewayReader is the one read Address polls.
type gatewayReader interface {
	read(ctx context.Context) (GatewayAnswer, error)
}

// NewGatewayProbe builds the probe over box's cluster client; the client is lazy.
func NewGatewayProbe(kubeconfig string) (*Gateway, error) {
	k, err := NewCluster(kubeconfig)
	if err != nil {
		return nil, err
	}
	return &Gateway{
		k: k,
		envoyOwned: func(ctx context.Context) (bool, error) {
			return k.envoyGatewayOwnedByBox(ctx)
		},
	}, nil
}

// envoyGatewayOwnedByBox reads the Helm release record for Envoy Gateway through the
// context-aware cluster client: the deployed release secret carries box's managed-by
// label when box installed the release. An unowned or absent release is class-installed.
func (k *Kubernetes) envoyGatewayOwnedByBox(ctx context.Context) (bool, error) {
	if k == nil || k.cs == nil {
		return false, nil
	}
	secrets, err := k.cs.CoreV1().Secrets(EnvoyGatewayNamespace).List(ctx, metav1.ListOptions{
		LabelSelector: "owner=helm,status=deployed,name=" + EnvoyGatewayRelease,
	})
	if err != nil {
		return false, err
	}
	for i := range secrets.Items {
		if secrets.Items[i].Labels[kube.ManagedByLabel] == kube.ManagedBy {
			return true, nil
		}
	}
	return false, nil
}

// Address waits up to timeout for an address *and* Programmed: Envoy has the address
// before its proxy is ready and reports NoResources until it is, which is no reason to
// install anything.
func (g *Gateway) Address(ctx context.Context, timeout time.Duration) (GatewayAnswer, error) {
	if timeout <= 0 {
		timeout = ProbeTimeout
	}
	var answer GatewayAnswer
	var readErr error
	readOK := false
	waitCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	classInstalled := false
	if g.envoyOwned != nil {
		owned, ownerErr := g.envoyOwned(waitCtx)
		if ownerErr != nil {
			return answer, fmt.Errorf("check whether box installed Envoy Gateway: %w", ownerErr)
		}
		classInstalled = !owned
	}
	_, err := wait.Until(waitCtx, timeout, g.poll(), func(attemptCtx context.Context) (bool, error) {
		current, err := g.current(attemptCtx, classInstalled)
		if err != nil {
			readErr = err
			return false, err
		}
		readOK = true
		readErr = nil
		answer = current
		return (current.Address != "" && current.Ready()) || current.missing, nil
	})
	if err != nil {
		if ctx.Err() != nil || waitCtx.Err() == nil {
			// The caller's context or a real read error, with the last answer.
			return answer, err
		}
		if !readOK {
			// The wait's own deadline cancelled the first read: keep that read error
			// instead of turning an unread Gateway into "not reconciled yet".
			if readErr != nil {
				return answer, readErr
			}
			return answer, err
		}
		// An earlier read succeeded; the deadline cancelled only a later read.
	}
	// A Gateway never Programmed is the last answer, not an error: the deadline
	// decides. The proxy's own state says why it did not get there, on box's own
	// Envoy Gateway where the proxy layout is known.
	if !answer.ClassInstalled && !answer.Ready() && !answer.missing && answer.Reason != gatewayAddressNotAssigned && answer.Reason != "" {
		budget := diagnosticTimeout
		if timeout < budget {
			budget = timeout
		}
		diagCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), budget)
		answer.ProxyState = g.proxyDiagnosis(diagCtx)
		cancel()
	}
	return answer, nil
}

// Reachable asks address for HTTP on port 80, retrying until retry expires.
func (g *Gateway) Reachable(ctx context.Context, address string, retry time.Duration) (int, error) {
	if retry <= 0 {
		retry = ReachTimeout
	}
	url := "http://" + net.JoinHostPort(address, "80") + "/"
	// A refused connection is no answer: it is remembered and the wait keeps asking.
	var code int
	var lastErr error
	waited, err := wait.Until(ctx, retry, reachPoll, func(ctx context.Context) (bool, error) {
		c, err := g.get(ctx, url)
		if err != nil {
			lastErr = err
			return false, nil
		}
		code = c
		return true, nil
	})
	if err != nil {
		return 0, err
	}
	// A later answer is the answer; an earlier refusal matters only if none came.
	if !waited.Done {
		return 0, lastErr
	}
	return code, nil
}

func (g *Gateway) current(ctx context.Context, classInstalled bool) (GatewayAnswer, error) {
	var answer GatewayAnswer
	var err error
	if g.reader != nil {
		answer, err = g.reader.read(ctx)
	} else {
		answer, err = g.read(ctx)
	}
	if err != nil {
		return answer, err
	}
	answer.ClassInstalled = classInstalled
	if classInstalled {
		// The operator installed Envoy Gateway: its proxy workload layout is not
		// box's to assume, so readiness is the controller's Programmed condition and
		// the HTTP reachability check, as before the box-installed proxy gate.
		return answer, nil
	}
	// Envoy Gateway's Programmed condition passes as soon as one old replica is
	// available, and can also lag a ready Deployment with NoResources: verify the
	// proxy rollout whenever the controller reports Programmed or NoResources. Keep
	// the controller's Status, Reason and Message as read.
	if answer.Address != "" && (answer.Programmed() || answer.Reason == gatewayNoResources) {
		if ready, readyErr := g.proxyAvailable(ctx); readyErr == nil && ready {
			answer.ProxyReady = true
		}
	}
	return answer, nil
}

// proxyAvailable reports whether the Envoy proxy workload has completed its rollout.
//
// Envoy Gateway v1.10.1 marks a Gateway Programmed when its proxy Deployment has
// AvailableReplicas > 0, or its proxy DaemonSet has NumberAvailable > 0
// (internal/gatewayapi/status/gateway.go:220-233). Those tests also pass while an old
// ReplicaSet stays available during a rollout, so box requires the rollout-complete
// shape kubectl rollout status waits for instead, via proxyRolledOut and
// proxyDaemonSetRolledOut; a terminating workload does not count.
//
// A pod that passes readiness has fetched an xDS snapshot carrying this Gateway's valid
// listeners: the readiness probe is :19003/ready
// (internal/infrastructure/kubernetes/proxy/resource.go:168-179,
// internal/xds/bootstrap/bootstrap.go:51-52). Envoy Gateway v1.10.1 adds the ready
// listener to the Gateway's xDS IR unconditionally and its valid Gateway listeners
// beside it (internal/gatewayapi/listener.go:310-325,746-765); invalid listeners are
// skipped from IR. The xDS translator puts the ready listener and the Gateway's HTTP
// listeners in one ResourceVersionTable (internal/xds/translator/translator.go:252,266-277,494-505),
// and the runner publishes that table as one snapshot only when translation returns no
// error (internal/xds/runner/runner.go:394-401). The pod bootstrap uses dynamic LDS
// only (internal/xds/bootstrap/bootstrap.yaml.tpl:66-67) and has no static 19003
// listener, so readiness cannot pass before the snapshot arrives; a skipped or failed
// listener cannot silently pass because box still checks HTTP on :80 in reachable.
func (g *Gateway) proxyAvailable(ctx context.Context) (bool, error) {
	if g.proxyCheck != nil {
		return g.proxyCheck(ctx)
	}
	if g.k == nil || g.k.cs == nil {
		return false, nil
	}
	deployments, err := g.k.cs.AppsV1().Deployments(EnvoyGatewayNamespace).List(ctx, metav1.ListOptions{LabelSelector: envoyProxyLabels})
	if err != nil {
		return false, err
	}
	found, complete := false, true
	for i := range deployments.Items {
		d := &deployments.Items[i]
		if d.DeletionTimestamp != nil {
			continue
		}
		found = true
		if !proxyRolledOut(d) {
			complete = false
		}
	}
	daemonSets, err := g.k.cs.AppsV1().DaemonSets(EnvoyGatewayNamespace).List(ctx, metav1.ListOptions{LabelSelector: envoyProxyLabels})
	if err != nil {
		return false, err
	}
	for i := range daemonSets.Items {
		ds := &daemonSets.Items[i]
		if ds.DeletionTimestamp != nil {
			continue
		}
		found = true
		if !proxyDaemonSetRolledOut(ds) {
			complete = false
		}
	}
	return found && complete, nil
}

// proxyRolledOut is kubectl rollout status's test for a Deployment: the controller
// has observed the current spec, and the desired replicas are all updated, present
// and available. A nil spec.replicas defaults to one, as the API server does.
func proxyRolledOut(d *appsv1.Deployment) bool {
	if d.DeletionTimestamp != nil || d.Status.ObservedGeneration < d.Generation {
		return false
	}
	want := int32(1)
	if d.Spec.Replicas != nil {
		want = *d.Spec.Replicas
	}
	if want <= 0 {
		return false
	}
	return d.Status.UpdatedReplicas == want && d.Status.Replicas == want && d.Status.AvailableReplicas == want
}

// proxyDaemonSetRolledOut is kubectl rollout status's test for a DaemonSet: the
// controller has observed the current spec, and every desired node has an updated,
// available pod.
func proxyDaemonSetRolledOut(d *appsv1.DaemonSet) bool {
	if d.DeletionTimestamp != nil || d.Status.ObservedGeneration < d.Generation {
		return false
	}
	want := d.Status.DesiredNumberScheduled
	if want <= 0 {
		return false
	}
	return d.Status.UpdatedNumberScheduled == want && d.Status.NumberAvailable == want && d.Status.NumberUnavailable == 0
}

// proxyDiagnosis is the proxy pods' state, latest warning and last log lines, so a
// failed wait says what held the data plane back.
func (g *Gateway) proxyDiagnosis(ctx context.Context) string {
	if g.diagnose != nil {
		return g.diagnose(ctx)
	}
	if g.k == nil || g.k.cs == nil {
		return ""
	}
	ctx, cancel := context.WithTimeout(ctx, diagnosticTimeout)
	defer cancel()
	pods, err := g.k.cs.CoreV1().Pods(EnvoyGatewayNamespace).List(ctx, metav1.ListOptions{LabelSelector: envoyProxyLabels})
	if err != nil {
		return "envoy proxy pods unreadable: " + err.Error()
	}
	if len(pods.Items) == 0 {
		base := "envoy proxy: no pods in " + EnvoyGatewayNamespace + " for Gateway " + GatewayNamespace + "/" + GatewayName
		if warning := g.proxyInfraWarning(ctx); warning != "" {
			return base + ": " + warning
		}
		return base
	}
	parts := make([]string, 0, len(pods.Items))
	for i := range pods.Items {
		pod := &pods.Items[i]
		state := fmt.Sprintf("pod %s %s", pod.Name, pod.Status.Phase)
		var containers []string
		for _, c := range pod.Status.ContainerStatuses {
			desc := fmt.Sprintf("%s ready=%t restarts=%d", c.Name, c.Ready, c.RestartCount)
			switch {
			case c.State.Waiting != nil && c.State.Waiting.Reason != "":
				desc += " waiting=" + c.State.Waiting.Reason
			case c.State.Terminated != nil && c.State.Terminated.Reason != "":
				desc += " terminated=" + c.State.Terminated.Reason
			}
			if last := c.LastTerminationState.Terminated; last != nil && last.Reason != "" {
				desc += " last=" + last.Reason
			}
			containers = append(containers, desc)
		}
		if len(containers) > 0 {
			state += " (" + strings.Join(containers, ", ") + ")"
		}
		if warning := g.lastProxyWarning(ctx, pod.Name); warning != "" {
			state += ": " + warning
		}
		if log := g.proxyLog(ctx, pod.Name); log != "" {
			state += "; log: " + log
		}
		parts = append(parts, state)
	}
	return "envoy proxy " + strings.Join(parts, "; ")
}

// proxyInfraWarning is the newest warning carried by the proxy's Deployment,
// ReplicaSet or DaemonSet, for a failure that never got a pod to read events from.
// When the proxy workloads exist, events for other workloads (the controller, a
// previous Gateway) are ignored.
func (g *Gateway) proxyInfraWarning(ctx context.Context) string {
	names, uids := g.proxyWorkloads(ctx)
	events, err := g.k.cs.CoreV1().Events(EnvoyGatewayNamespace).List(ctx, metav1.ListOptions{})
	if err != nil {
		return ""
	}
	best := -1
	var newest time.Time
	for i := range events.Items {
		e := &events.Items[i]
		if e.Type != corev1.EventTypeWarning || e.Message == "" {
			continue
		}
		switch e.InvolvedObject.Kind {
		case "Deployment", "ReplicaSet", "DaemonSet":
		default:
			continue
		}
		if len(names) > 0 || len(uids) > 0 {
			if _, ok := uids[string(e.InvolvedObject.UID)]; !ok && !relatedName(names, e.InvolvedObject.Name) {
				continue
			}
		}
		if at := eventTime(e); best < 0 || at.After(newest) {
			best, newest = i, at
		}
	}
	if best < 0 {
		return ""
	}
	return events.Items[best].Message
}

// proxyWorkloads collects the names and UIDs of this Gateway's proxy Deployments,
// DaemonSets and ReplicaSets.
func (g *Gateway) proxyWorkloads(ctx context.Context) (map[string]struct{}, map[string]struct{}) {
	names := map[string]struct{}{}
	uids := map[string]struct{}{}
	selector := metav1.ListOptions{LabelSelector: envoyProxyLabels}
	note := func(name string, uid types.UID) {
		if name != "" {
			names[name] = struct{}{}
		}
		if uid != "" {
			uids[string(uid)] = struct{}{}
		}
	}
	if deployments, err := g.k.cs.AppsV1().Deployments(EnvoyGatewayNamespace).List(ctx, selector); err == nil {
		for i := range deployments.Items {
			note(deployments.Items[i].Name, deployments.Items[i].UID)
		}
	}
	if daemonSets, err := g.k.cs.AppsV1().DaemonSets(EnvoyGatewayNamespace).List(ctx, selector); err == nil {
		for i := range daemonSets.Items {
			note(daemonSets.Items[i].Name, daemonSets.Items[i].UID)
		}
	}
	if replicaSets, err := g.k.cs.AppsV1().ReplicaSets(EnvoyGatewayNamespace).List(ctx, selector); err == nil {
		for i := range replicaSets.Items {
			note(replicaSets.Items[i].Name, replicaSets.Items[i].UID)
		}
	}
	return names, uids
}

// relatedName reports whether a workload event names one of the proxy objects or a
// ReplicaSet generated from a proxy Deployment ("<deployment>-<hash>").
func relatedName(names map[string]struct{}, name string) bool {
	if _, ok := names[name]; ok {
		return true
	}
	for workload := range names {
		if strings.HasPrefix(name, workload+"-") {
			return true
		}
	}
	return false
}

func eventTime(e *corev1.Event) time.Time {
	if !e.LastTimestamp.Time.IsZero() {
		return e.LastTimestamp.Time
	}
	return e.CreationTimestamp.Time
}

func (g *Gateway) lastProxyWarning(ctx context.Context, pod string) string {
	events, err := g.k.cs.CoreV1().Events(EnvoyGatewayNamespace).List(ctx, metav1.ListOptions{FieldSelector: "involvedObject.name=" + pod})
	if err != nil {
		return ""
	}
	best := -1
	var newest time.Time
	for i := range events.Items {
		e := &events.Items[i]
		if e.Type != corev1.EventTypeWarning || e.Message == "" {
			continue
		}
		at := e.LastTimestamp.Time
		if at.IsZero() {
			at = e.CreationTimestamp.Time
		}
		if best < 0 || at.After(newest) {
			best, newest = i, at
		}
	}
	if best < 0 {
		return ""
	}
	return events.Items[best].Message
}

func (g *Gateway) proxyLog(ctx context.Context, pod string) string {
	lines := int64(3)
	stream, err := g.k.cs.CoreV1().Pods(EnvoyGatewayNamespace).GetLogs(pod, &corev1.PodLogOptions{
		Container: "envoy",
		TailLines: &lines,
	}).Stream(ctx)
	if err != nil {
		return ""
	}
	defer func() { _ = stream.Close() }()
	raw, _ := io.ReadAll(io.LimitReader(stream, 1024))
	text := strings.TrimSpace(string(raw))
	text = strings.Join(strings.Split(text, "\n"), " | ")
	if len(text) > 400 {
		text = text[len(text)-400:]
	}
	return text
}

// read is the Gateway's address and Programmed condition, whatever they say.
func (g *Gateway) read(ctx context.Context) (GatewayAnswer, error) {
	gvr, err := g.k.mapping(schema.GroupVersionKind{Group: "gateway.networking.k8s.io", Version: "v1", Kind: "Gateway"})
	if err != nil {
		return GatewayAnswer{}, err
	}
	obj, err := g.k.dyn.Resource(gvr.Resource).Namespace(GatewayNamespace).Get(ctx, GatewayName, metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		// Not applied by this run and not there earlier: nothing to wait for.
		return GatewayAnswer{Reason: ReasonNoGateway, missing: true}, nil
	}
	if err != nil {
		return GatewayAnswer{}, fmt.Errorf("read Gateway %s/%s: %w", GatewayNamespace, GatewayName, err)
	}
	return answerOf(obj), nil
}

// answerOf is what one Gateway object says about its address, separate from the read
// so the deadline decision is testable without a cluster.
func answerOf(obj *unstructured.Unstructured) GatewayAnswer {
	reason, status, message := programmed(obj)
	return GatewayAnswer{
		Address: firstAddress(obj),
		Reason:  reason,
		Status:  status,
		Message: message,
	}
}

// programmed is the Gateway's Programmed condition as (reason, status, message).
func programmed(gw *unstructured.Unstructured) (reason, status, message string) {
	conditions, _, _ := unstructured.NestedSlice(gw.Object, "status", "conditions")
	for _, c := range conditions {
		cond, _ := c.(map[string]any)
		if cond["type"] != "Programmed" {
			continue
		}
		reason, _ = cond["reason"].(string)
		status, _ = cond["status"].(string)
		message, _ = cond["message"].(string)
	}
	return reason, status, message
}

// firstAddress is the first IPv4 address the Gateway reports, or else its first address: Envoy
// copies its proxy Service's LoadBalancer addresses into status.addresses.
func firstAddress(gw *unstructured.Unstructured) string {
	addresses, _, _ := unstructured.NestedSlice(gw.Object, "status", "addresses")
	first := ""
	for _, a := range addresses {
		entry, _ := a.(map[string]any)
		value, _ := entry["value"].(string)
		if value != "" && !strings.Contains(value, ":") {
			return value
		}
		if first == "" {
			first = value
		}
	}
	return first
}

// get is one HTTP attempt. Any status code is an answer.
func (g *Gateway) get(ctx context.Context, url string) (int, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := g.client().Do(req)
	if err != nil {
		return 0, err
	}
	defer func() { _ = resp.Body.Close() }()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	return resp.StatusCode, nil
}

func (g *Gateway) client() *http.Client {
	if g.Client != nil {
		return g.Client
	}
	return &http.Client{
		// Direct, never through a proxy: the question is whether this host reaches the
		// address, and a proxy would answer instead. A redirect is already an answer.
		Transport: &http.Transport{
			Proxy:                 nil,
			DialContext:           (&net.Dialer{Timeout: reachRequestTimeout}).DialContext,
			ResponseHeaderTimeout: reachRequestTimeout,
		},
		Timeout:       reachRequestTimeout,
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
}

func (g *Gateway) poll() time.Duration {
	if g.Poll > 0 {
		return g.Poll
	}
	return probePoll
}

// interface check: the real probe is what cmd/box hands the platform decision.
var _ GatewayProbe = (*Gateway)(nil)

// errNoProbe is what a Decision without a probe answers: a programming mistake, not a
// cluster state.
var errNoProbe = errors.New("the Gateway probe is not available in this build")
