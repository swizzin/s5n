package update

import (
	"context"
	"fmt"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/util/retry"

	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/procid"
	"github.com/swizzin/s5n/internal/snapshot"
)

const (
	// instanceLabel is the chart's release label (s5n.labels in _helpers.tpl).
	instanceLabel = "app.kubernetes.io/instance"
	// nameLabel is the chart's object name label: the instance on a StatefulSet,
	// which is why the app comes from the pod template instead.
	nameLabel = "app.kubernetes.io/name"
	// appLabel is the app key on the pod template, the same for every instance.
	appLabel = "s5n.io/app"
)

// Workloads is Cluster over client-go: one release's StatefulSets in a
// namespace, named after the grant.
type Workloads struct {
	namespace string
	release   string
	cs        kubernetes.Interface
}

// NewWorkloads builds the client for one seedbox's release.
func NewWorkloads(kubeconfig, namespace, releaseName string) (*Workloads, error) {
	if namespace == "" {
		return nil, fmt.Errorf("no namespace: the grant names the release namespace")
	}
	cs, err := kube.Clientset(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("workload client for %s: %w", namespace, err)
	}
	return NewWorkloadsFor(namespace, releaseName, cs), nil
}

// NewWorkloadsFor is NewWorkloads over an existing clientset, which is what the
// tests drive.
func NewWorkloadsFor(namespace, releaseName string, cs kubernetes.Interface) *Workloads {
	return &Workloads{namespace: namespace, release: releaseName, cs: cs}
}

// Scale sets one app's replicas on every StatefulSet whose pod template names
// it. An app with none is not an error: the apply that follows creates it.
func (w *Workloads) Scale(ctx context.Context, app string, replicas int32) error {
	return w.scale(ctx, app, replicas, false)
}

func (w *Workloads) scale(ctx context.Context, app string, replicas int32, toCopy bool) error {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return err
	}
	for i := range sets {
		if appOf(&sets[i]) != app {
			continue
		}
		if toCopy {
			if err := w.stopSet(ctx, sets[i].Name); err != nil {
				return err
			}
			continue
		}
		if replicas == 0 {
			if err := w.mark(ctx, &sets[i], "", ""); err != nil {
				return err
			}
		}
		if err := w.scaleSet(ctx, sets[i].Name, replicas); err != nil {
			return err
		}
	}
	return nil
}

func (w *Workloads) scaleSet(ctx context.Context, name string, replicas int32) error {
	scale, err := w.cs.AppsV1().StatefulSets(w.namespace).GetScale(ctx, name, metav1.GetOptions{})
	if err != nil {
		return fmt.Errorf("read scale of %s: %w", name, err)
	}
	scale.Spec.Replicas = replicas
	if _, err := w.cs.AppsV1().StatefulSets(w.namespace).UpdateScale(ctx, name, scale, metav1.UpdateOptions{}); err != nil {
		return fmt.Errorf("scale %s to %d: %w", name, replicas, err)
	}
	return nil
}

// stoppedMark is on a StatefulSet box stopped to copy its config. It holds the generation
// that stop makes, so any later change to the app makes it void. An app whose restore has
// begun has restoringMark instead: its config may be half written.
const stoppedMark = "box.s5n/stopped-to-copy"

// stoppedByMark is beside stoppedMark and names the box process that stopped the app, so
// status can tell a copy that is running from one a killed run left (#557).
const stoppedByMark = "box.s5n/stopped-by"

func stoppedToCopy(set *appsv1.StatefulSet) bool {
	return replicasOf(set) == 0 && set.Annotations[stoppedMark] == strconv.FormatInt(set.Generation, 10)
}

// StopToCopy is Scale to zero for a copy, which StartStopped undoes after a killed run.
func (w *Workloads) StopToCopy(ctx context.Context, app string) error {
	return w.scale(ctx, app, 0, true)
}

// StartStopped starts every app a killed run left stopped for a copy, and names them.
func (w *Workloads) StartStopped(ctx context.Context) ([]string, error) {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return nil, err
	}
	unfinished := restoringApps(sets)
	var apps []string
	for i := range sets {
		if unfinished[appOf(&sets[i])] {
			continue
		}
		if stoppedToCopy(&sets[i]) {
			if err := w.scaleSet(ctx, sets[i].Name, 1); err != nil {
				return nil, err
			}
			apps = append(apps, appOf(&sets[i]))
			continue
		}
		if err := w.mark(ctx, &sets[i], "", ""); err != nil {
			return nil, err
		}
	}
	return sortedUnique(apps), nil
}

func (w *Workloads) LeftStopped(ctx context.Context) ([]string, error) {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return nil, err
	}
	unfinished := restoringApps(sets)
	var apps []string
	for i := range sets {
		app := appOf(&sets[i])
		if !unfinished[app] && stoppedToCopy(&sets[i]) && !procid.Running(sets[i].Annotations[stoppedByMark]) {
			apps = append(apps, app)
		}
	}
	return sortedUnique(apps), nil
}

func marks(stopped, restoring, by string) string {
	value := func(s string) string {
		if s == "" {
			return "null"
		}
		return strconv.Quote(s)
	}
	return fmt.Sprintf(`{%q:%s,%q:%s,%q:%s}`,
		stoppedMark, value(stopped), restoringMark, value(restoring), stoppedByMark, value(by))
}

func (w *Workloads) stopSet(ctx context.Context, name string) error {
	err := retry.RetryOnConflict(retry.DefaultRetry, func() error {
		set, err := w.cs.AppsV1().StatefulSets(w.namespace).Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("read %s: %w", name, err)
		}
		if stoppedToCopy(set) {
			return w.mark(ctx, set, set.Annotations[stoppedMark], "")
		}
		if replicasOf(set) == 0 {
			return w.mark(ctx, set, "", "")
		}
		if err := w.mark(ctx, set, strconv.FormatInt(set.Generation+1, 10), ""); err != nil {
			return err
		}
		return w.scaleSet(ctx, name, 0)
	})
	if err != nil {
		w.unmarkRunning(ctx, name)
	}
	return err
}

func (w *Workloads) unmarkRunning(ctx context.Context, name string) {
	cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer cancel()
	_ = retry.OnError(retry.DefaultBackoff, func(error) bool { return true }, func() error {
		set, err := w.cs.AppsV1().StatefulSets(w.namespace).Get(cctx, name, metav1.GetOptions{})
		if err != nil || replicasOf(set) == 0 {
			return err
		}
		patch := fmt.Sprintf(`{"metadata":{"resourceVersion":%q,"annotations":%s}}`, set.ResourceVersion, marks("", "", ""))
		_, err = w.cs.AppsV1().StatefulSets(w.namespace).Patch(cctx, name, types.MergePatchType, []byte(patch), metav1.PatchOptions{})
		return err
	})
}

// mark writes stoppedMark or restoringMark and removes the empty one; a set already as
// asked is not written.
func (w *Workloads) mark(ctx context.Context, set *appsv1.StatefulSet, stopped, restoring string) error {
	by := ""
	if stopped != "" || restoring != "" {
		by = procid.This()
	}
	if set.Annotations[stoppedMark] == stopped && set.Annotations[restoringMark] == restoring && set.Annotations[stoppedByMark] == by {
		return nil
	}
	patch := fmt.Sprintf(`{"metadata":{"annotations":%s}}`, marks(stopped, restoring, by))
	if _, err := w.cs.AppsV1().StatefulSets(w.namespace).Patch(ctx, set.Name, types.MergePatchType, []byte(patch), metav1.PatchOptions{}); err != nil {
		return fmt.Errorf("mark %s: %w", set.Name, err)
	}
	return nil
}

// Gone reports whether no pod of the app is left, instances included.
func (w *Workloads) Gone(ctx context.Context, app string) (bool, error) {
	selector := labels.SelectorFromSet(labels.Set{
		instanceLabel: w.release,
		appLabel:      app,
	}).String()
	pods, err := w.cs.CoreV1().Pods(w.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return false, fmt.Errorf("list pods of %s: %w", app, err)
	}
	return len(pods.Items) == 0, nil
}

// crashloopRestarts is when a moved app counts as crashlooping rather than
// starting (docs/box.md, "An app that crashloops or cannot pull its new image is
// rolled back by box"): three exits leaves one that restarts once or twice alone,
// and names a broken image long before the startup budget would.
const crashloopRestarts int32 = 3

// DefaultPullWait is how long a moved app may wait on an image the kubelet cannot
// pull before the gate rolls it back: long enough that a registry blip does not
// trigger it, short enough that a wrong tag is not the gate's whole budget.
const DefaultPullWait = 5 * time.Minute

// Health is one health-gate reading: whether the release is ready, and which
// moved apps keep exiting or wait on an image that cannot be pulled.
type Health struct {
	// Ready is every StatefulSet rolled out with all replicas ready.
	Ready bool
	// Exiting is the moved apps that keep exiting; waiting only adds restarts.
	Exiting []Exiting
	// Waiting is the moved apps whose container waits on an image the kubelet
	// cannot pull: the container never ran, so the step's snapshot is exact.
	Waiting []Waiting
	// NotReady is the moved apps whose StatefulSet has not rolled out every
	// replica ready: the ones a failure names a rollback for.
	NotReady []string
	// Restarts is each moved app's highest restart count. box reads it once after
	// a failed apply: an app that restarted at all deserves the health gate.
	Restarts map[string]int32
}

// Exiting is one moved app whose container keeps exiting, with the count that
// says so.
type Exiting struct {
	App      string
	Restarts int32
}

// Waiting is one moved app whose image the kubelet cannot pull, with the
// kubelet's own reason.
type Waiting struct {
	App    string
	Reason string
}

// pulled is the kubelet's reason when a container waits on its image rather than
// starting; a pull that is retried alternates ErrImagePull and ImagePullBackOff,
// and a name no registry can resolve never retries at all.
func pulled(reason string) bool {
	switch reason {
	case "ErrImagePull", "ImagePullBackOff", "InvalidImageName":
		return true
	}
	return false
}

// Health reads the release once: every StatefulSet ready, and any moved app
// exiting rather than slow or waiting on an image it cannot pull. Only moved apps
// are asked: an untouched app's restarts are history, not this step's fault.
func (w *Workloads) Health(ctx context.Context, moving []string) (Health, error) {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return Health{}, err
	}
	health := Health{Ready: rolledOut(sets)}
	if len(moving) == 0 {
		return health, nil
	}
	perApp := make(map[string][]appsv1.StatefulSet, len(sets))
	for i := range sets {
		app := appOf(&sets[i])
		perApp[app] = append(perApp[app], sets[i])
	}
	pods, err := w.pods(ctx)
	if err != nil {
		return Health{}, err
	}
	moved := make(map[string]bool, len(moving))
	for _, app := range moving {
		moved[app] = true
	}
	// One instance crashlooping is the app crashlooping.
	restarts := make(map[string]int32, len(moving))
	waiting := make(map[string]string, len(moving))
	for i := range pods {
		app := pods[i].Labels[appLabel]
		if !moved[app] {
			continue
		}
		if n := appRestarts(&pods[i]); n > restarts[app] {
			restarts[app] = n
		}
		if reason := pullReason(&pods[i]); reason != "" {
			waiting[app] = reason
		}
	}
	for app, n := range restarts {
		if n >= crashloopRestarts {
			health.Exiting = append(health.Exiting, Exiting{App: app, Restarts: n})
		}
	}
	sort.Slice(health.Exiting, func(i, j int) bool { return health.Exiting[i].App < health.Exiting[j].App })
	for app, reason := range waiting {
		health.Waiting = append(health.Waiting, Waiting{App: app, Reason: reason})
	}
	sort.Slice(health.Waiting, func(i, j int) bool { return health.Waiting[i].App < health.Waiting[j].App })
	for _, app := range moving {
		if len(perApp[app]) == 0 || !rolledOut(perApp[app]) {
			health.NotReady = append(health.NotReady, app)
		}
	}
	health.Restarts = restarts
	return health, nil
}

// ReplaceStuck deletes each StatefulSet pod that is still on an old revision and
// whose container the runtime refused to create. Kubernetes leaves such a pod in
// place for good ("Forced rollback" in its StatefulSet docs). Nothing is running in
// it, so nothing is interrupted.
func (w *Workloads) ReplaceStuck(ctx context.Context) error {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return err
	}
	want := make(map[types.UID]string, len(sets))
	for i := range sets {
		if sets[i].Status.ObservedGeneration >= sets[i].Generation {
			want[sets[i].UID] = sets[i].Status.UpdateRevision
		}
	}
	pods, err := w.pods(ctx)
	if err != nil {
		return err
	}
	for i := range pods {
		pod := &pods[i]
		owner := metav1.GetControllerOf(pod)
		if owner == nil || want[owner.UID] == "" || pod.DeletionTimestamp != nil ||
			pod.Labels[appsv1.ControllerRevisionHashLabelKey] == want[owner.UID] || !refusedByRuntime(pod) {
			continue
		}
		uid := pod.UID
		err := w.cs.CoreV1().Pods(w.namespace).Delete(ctx, pod.Name, metav1.DeleteOptions{
			Preconditions: &metav1.Preconditions{UID: &uid},
		})
		if err != nil && !apierrors.IsNotFound(err) && !apierrors.IsConflict(err) {
			return fmt.Errorf("delete the stuck pod %s in %s: %w", pod.Name, w.namespace, err)
		}
	}
	return nil
}

// refusedByRuntime reports whether the runtime refused to create one of the pod's
// containers and none of them is running.
func refusedByRuntime(pod *corev1.Pod) bool {
	refused := false
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for _, s := range statuses {
			if s.State.Running != nil {
				return false
			}
			if s.State.Waiting != nil && (s.State.Waiting.Reason == "CreateContainerError" || s.State.Waiting.Reason == "CreateContainerConfigError") {
				refused = true
			}
		}
	}
	return refused
}

// rolledOut: every StatefulSet has rolled out its generation with all replicas
// ready. No StatefulSets at all is ready.
func rolledOut(sets []appsv1.StatefulSet) bool {
	for i := range sets {
		set := &sets[i]
		if set.Status.ObservedGeneration < set.Generation {
			return false
		}
		want := replicasOf(set)
		if set.Status.ReadyReplicas != want || set.Status.UpdatedReplicas != want {
			return false
		}
	}
	return true
}

// replicasOf is one StatefulSet's replicas, one when unset.
func replicasOf(set *appsv1.StatefulSet) int32 {
	if set.Spec.Replicas != nil {
		return *set.Spec.Replicas
	}
	return 1
}

// Readiness reads every app for the timer: all pods ready, or a short reason. booted is
// when the host last booted, zero when unknown: the exits a reboot caused are not the app
// restarting. This asks "is anything wrong now", so every app is asked, not only moved ones.
func (w *Workloads) Readiness(ctx context.Context, booted time.Time) (map[string]AppHealth, error) {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return nil, err
	}
	want := make(map[string]int32, len(sets))
	perApp := make(map[string][]appsv1.StatefulSet, len(sets))
	for i := range sets {
		app := appOf(&sets[i])
		if app == "" {
			continue
		}
		want[app] += replicasOf(&sets[i])
		perApp[app] = append(perApp[app], sets[i])
	}
	out := make(map[string]AppHealth, len(want))
	if len(want) == 0 {
		return out, nil
	}
	pods, err := w.pods(ctx)
	if err != nil {
		return nil, err
	}
	ready := make(map[string]int, len(want))
	restarts := make(map[string]int32, len(want))
	rebooted := make(map[string]bool, len(want))
	for i := range pods {
		app := pods[i].Labels[appLabel]
		if _, ok := want[app]; !ok {
			continue
		}
		isReady := podReady(&pods[i])
		if isReady {
			ready[app]++
		}
		inst := Instance{App: app}
		inst.setExits(&pods[i])
		// The host's reboot ended this run, so its exits are not the app restarting.
		if inst.RestartedByReboot(booted) {
			rebooted[app] = rebooted[app] || !isReady
			continue
		}
		if inst.Restarts > restarts[app] {
			restarts[app] = inst.Restarts
		}
	}
	unfinished := restoringApps(sets)
	for app, n := range want {
		h := AppHealth{}
		switch {
		case unfinished[app]:
			h.Reason = "rollback interrupted"
		case n == 0:
			// Nothing should be running: not a fault.
			h.Ready = true
		case rolledOut(perApp[app]) && int32(ready[app]) >= n:
			h.Ready = true
		case restarts[app] > 0:
			h.Reason = fmt.Sprintf("restarting, %s", plural(int(restarts[app]), "restart", "restarts"))
		case rebooted[app]:
			h.Reason = "starting"
		}
		out[app] = h
	}
	return out, nil
}

// Instance is one app instance as a status screen lists it: its StatefulSet, its
// pod's readiness, and the app container's exits. Name is the instance, which is
// also its StatefulSet's name and its pod's instance label.
type Instance struct {
	App  string
	Name string
	// Image is what the app container runs, or the image its StatefulSet asks
	// for while no pod is there: the tag a status row shows.
	Image snapshot.ImageRef
	// Ready is the pod ready, or nothing asked for (Scaled).
	Ready bool
	// Scaled says the StatefulSet asks for no replicas: nothing should run.
	Scaled bool
	// StoppedToCopy is the current generation mark StartStopped reads (#550).
	StoppedToCopy bool
	Restoring     bool
	// Updating is from the stop for a copy until the new pod is ready, while the box process
	// that stopped it is running (#557, #578).
	Updating bool
	Starting bool
	// NoPod says no pod of the instance is there yet.
	NoPod bool
	// Since is when the pod's Ready condition became true; zero when it is not
	// ready or carries no condition.
	Since time.Time
	// Reason is the app container's own waiting reason (CrashLoopBackOff,
	// ImagePullBackOff); empty while the container runs.
	Reason string
	// Restarts is the app container's exits and when the last one ended.
	Restarts    int32
	LastRestart time.Time
	// InitRestarts is the exits of the init container that failed most, and Pull is why an image
	// can't be pulled: either keeps the app from starting (#546).
	InitRestarts int32
	Pull         string
	// LastRunStarted is when the run that ended last had started. It dates a reboot: the
	// runtime records the end of a run a reboot cut off only once the host is back.
	LastRunStarted time.Time
	// LoginWait is what the pod's wait-for-login init container says: that it is still
	// waiting for the box's login, or the line it left when it stopped waiting. Empty
	// when the pod is ready or had no such container.
	LoginWait string
	// LoginWaiting is that container still running: the app has not started in this pod,
	// so its restarts are all from before it.
	LoginWaiting bool
}

// Instances reads every StatefulSet of the release with its pod: status lists all
// of them, ready ones included, so this is one list each and not Readiness's answer
// per app.
func (w *Workloads) Instances(ctx context.Context) ([]Instance, error) {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return nil, err
	}
	if len(sets) == 0 {
		return nil, nil
	}
	pods, err := w.pods(ctx)
	if err != nil {
		return nil, err
	}
	newest := newestPods(pods)
	out := make([]Instance, 0, len(sets))
	for i := range sets {
		set := &sets[i]
		inst := Instance{
			App: appOf(set), Name: set.Name, Scaled: replicasOf(set) == 0, StoppedToCopy: stoppedToCopy(set),
		}
		_, _, inst.Restoring = restoring(set)
		pod := newest[set.Name]
		inst.Image = parseImage(appImage(pod, set, inst.App))
		if pod == nil {
			inst.NoPod = true
		} else {
			inst.Ready = podReady(pod)
			inst.Since = readySince(pod)
			inst.setExits(pod)
			inst.Pull = pullReason(pod)
			for _, status := range pod.Status.InitContainerStatuses {
				inst.InitRestarts = max(inst.InitRestarts, status.RestartCount)
			}
			if !inst.Ready {
				inst.LoginWait, inst.LoginWaiting = loginWait(pod)
			}
		}
		inst.Updating = (inst.StoppedToCopy || inst.Restoring || !inst.Ready && !inst.Scaled) && procid.Running(set.Annotations[stoppedByMark])
		inst.Starting = !inst.Ready && !inst.Scaled && !inst.Updating && rollingOut(set) && startingNormally(inst, pod, pods, time.Now())
		if inst.Scaled {
			inst.Ready = true
		}
		out = append(out, inst)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out, nil
}

func rollingOut(set *appsv1.StatefulSet) bool {
	return set.Status.ObservedGeneration < set.Generation || set.Status.CurrentRevision != set.Status.UpdateRevision
}

func startingNormally(inst Instance, pod *corev1.Pod, pods []corev1.Pod, now time.Time) bool {
	if pod == nil {
		return slices.ContainsFunc(pods, func(p corev1.Pod) bool {
			return p.Labels[nameLabel] == inst.Name && p.DeletionTimestamp != nil && now.Before(p.DeletionTimestamp.Add(time.Minute))
		})
	}
	if inst.Restarts > 0 || inst.InitRestarts > 0 || inst.LoginWait != "" || !now.Before(pod.CreationTimestamp.Add(DefaultHealthWait)) {
		return false
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodScheduled && c.Status == corev1.ConditionFalse {
			return false
		}
	}
	for _, status := range slices.Concat(pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses) {
		if w := status.State.Waiting; w != nil && w.Reason != "" && w.Reason != "ContainerCreating" && w.Reason != "PodInitializing" {
			return false
		}
		if t := status.State.Terminated; t != nil && t.ExitCode != 0 {
			return false
		}
	}
	return true
}

// newestPods is each instance's newest pod. A StatefulSet's pod carries the instance as its
// name label; the wiring Job's pod carries the release and no instance, so it is not an app.
func newestPods(pods []corev1.Pod) map[string]*corev1.Pod {
	newest := make(map[string]*corev1.Pod, len(pods))
	for i := range pods {
		pod := &pods[i]
		if pod.DeletionTimestamp != nil {
			continue
		}
		name := pod.Labels[nameLabel]
		if name == "" {
			continue
		}
		if old, ok := newest[name]; !ok || pod.CreationTimestamp.After(old.CreationTimestamp.Time) {
			newest[name] = pod
		}
	}
	return newest
}

// loginWaitContainer is the chart's init container for an app whose start is fatal when the
// box's login is unreachable (workloads.yaml, filebrowser).
const loginWaitContainer = "wait-for-login"

// loginWait is that container's sentence: still waiting, or the line it left when it stopped
// waiting so the app starts anyway. Its message is one line (cmd/s5n's wait-login).
func loginWait(pod *corev1.Pod) (line string, waiting bool) {
	for _, status := range pod.Status.InitContainerStatuses {
		if status.Name != loginWaitContainer {
			continue
		}
		switch {
		case status.State.Running != nil:
			return "waiting for the login", true
		case status.State.Terminated != nil:
			return firstLine(status.State.Terminated.Message), false
		}
	}
	return "", false
}

// firstLine is a termination message as the one trimmed line a status row prints.
func firstLine(message string) string {
	if nl := strings.IndexByte(message, '\n'); nl >= 0 {
		message = message[:nl]
	}
	return strings.TrimSpace(message)
}

// readySince is when a pod's Ready condition became true; a pod that is not ready
// has no such moment.
func readySince(pod *corev1.Pod) time.Time {
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady && c.Status == corev1.ConditionTrue {
			return c.LastTransitionTime.Time
		}
	}
	return time.Time{}
}

// setExits reads the app container's restart count, the run that ended last, and its
// own waiting reason.
func (inst *Instance) setExits(pod *corev1.Pod) {
	name := appContainer(pod, inst.App)
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name != name {
			continue
		}
		inst.Restarts = status.RestartCount
		if ended := status.LastTerminationState.Terminated; ended != nil {
			inst.LastRestart, inst.LastRunStarted = ended.FinishedAt.Time, ended.StartedAt.Time
		}
		if status.State.Waiting != nil {
			inst.Reason = status.State.Waiting.Reason
		}
		return
	}
}

// RestartedByReboot says the app's exits are the host's reboot alone: the run that ended
// last started before the boot, so nothing has restarted since. A container in
// CrashLoopBackOff is restarting whatever its history, and a zero time is unknown.
func (inst Instance) RestartedByReboot(booted time.Time) bool {
	return inst.Restarts > 0 && inst.Reason != "CrashLoopBackOff" &&
		!inst.LastRunStarted.IsZero() && !booted.IsZero() && inst.LastRunStarted.Before(booted)
}

// podReady is a pod's Ready condition.
func podReady(pod *corev1.Pod) bool {
	if pod.DeletionTimestamp != nil {
		return false
	}
	for _, c := range pod.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

// pullReason is the reason a container of the app's pod waits on an image the
// kubelet cannot pull; empty when none does. Every container counts, init and
// sidecar as well as the app's own: a step moves their images too, and any one of
// them unpulled keeps the pod from running. An init container that never pulled ran
// nothing, so the step's copy is as exact as it is for the app's own image.
func pullReason(pod *corev1.Pod) string {
	for _, statuses := range [][]corev1.ContainerStatus{pod.Status.InitContainerStatuses, pod.Status.ContainerStatuses} {
		for _, status := range statuses {
			if status.State.Waiting == nil {
				continue
			}
			if reason := status.State.Waiting.Reason; pulled(reason) {
				return reason
			}
		}
	}
	return ""
}

// appRestarts is one pod's app-container exits. Init containers are the chart's
// and never the app, so their restarts do not count.
func appRestarts(pod *corev1.Pod) int32 {
	name := appContainer(pod, pod.Labels[appLabel])
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name == name {
			return status.RestartCount
		}
	}
	return 0
}

// appContainer is the container named for the app, else the first; init
// containers are never the app.
func appContainer(pod *corev1.Pod, app string) string {
	if len(pod.Spec.Containers) == 0 {
		return ""
	}
	for _, container := range pod.Spec.Containers {
		if container.Name == app {
			return container.Name
		}
	}
	return pod.Spec.Containers[0].Name
}

// Running is one app as the cluster runs it: each instance's asked-for image,
// and the digests its pods report. Both are needed because a tag-only pin names
// no bytes; the pods' imageID is what the kubelet pulled.
type Running struct {
	// Images is each instance's image as its StatefulSet asks for it.
	Images map[string]snapshot.ImageRef
	// Digests is each instance's reported digests; an instance with no started
	// pod has no entry, and the caller decides whether that is answerable.
	Digests   map[string][]string
	Restoring bool
}

// Running reads each StatefulSet's asked-for image and its pods' digests: what
// runs, never what values or Helm asked for.
func (w *Workloads) Running(ctx context.Context) (map[string]Running, error) {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return nil, err
	}
	unfinished := restoringApps(sets)
	out := make(map[string]Running, len(sets))
	for i := range sets {
		app := appOf(&sets[i])
		if app == "" {
			continue
		}
		run := out[app]
		if run.Images == nil {
			run.Images = make(map[string]snapshot.ImageRef, 1)
		}
		run.Images[sets[i].Name] = parseImage(containerImage(&sets[i], app))
		run.Restoring = unfinished[app]
		out[app] = run
	}
	if len(out) == 0 {
		return out, nil
	}
	pods, err := w.pods(ctx)
	if err != nil {
		return nil, err
	}
	for i := range pods {
		// The wiring Job and init pods carry no app key; a gone StatefulSet
		// is not this release's app. Neither has an image to report.
		app := pods[i].Labels[appLabel]
		run, ok := out[app]
		if !ok {
			continue
		}
		digest := podDigest(&pods[i], app)
		if digest == "" {
			continue
		}
		if run.Digests == nil {
			run.Digests = make(map[string][]string, 1)
		}
		instance := pods[i].Labels[nameLabel]
		run.Digests[instance] = append(run.Digests[instance], digest)
		out[app] = run
	}
	for app, run := range out {
		for instance, digests := range run.Digests {
			run.Digests[instance] = sortedUnique(digests)
		}
		out[app] = run
	}
	return out, nil
}

// containerImage is the image one StatefulSet's app container asks for.
func containerImage(set *appsv1.StatefulSet, app string) string {
	containers := set.Spec.Template.Spec.Containers
	if len(containers) == 0 {
		return ""
	}
	for _, container := range containers {
		if container.Name == app {
			return container.Image
		}
	}
	return containers[0].Image
}

// appImage is the image the app container runs: the pod's own spec, and the
// StatefulSet's asked-for image while no pod is there. The pod's status is not read:
// containerd reports an image pulled by digest as its bare config ID, which names
// neither the tag nor the repository.
func appImage(pod *corev1.Pod, set *appsv1.StatefulSet, app string) string {
	if pod != nil {
		name := appContainer(pod, app)
		for _, container := range pod.Spec.Containers {
			if container.Name == name && container.Image != "" {
				return container.Image
			}
		}
	}
	return containerImage(set, app)
}

// podDigest is the part after `@` in imageID; the repository and an older
// `docker-pullable://` scheme are in front of it.
func podDigest(pod *corev1.Pod, app string) string {
	name := appContainer(pod, app)
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name != name {
			continue
		}
		if at := strings.LastIndex(status.ImageID, "@"); at >= 0 {
			return status.ImageID[at+1:]
		}
	}
	return ""
}

// parseImage splits [registry[:port]/]repository[:tag][@digest]. The tag is the
// colon after the last slash, because the registry's port is before it.
func parseImage(ref string) snapshot.ImageRef {
	out := snapshot.ImageRef{}
	if at := strings.Index(ref, "@"); at >= 0 {
		out.Digest = ref[at+1:]
		ref = ref[:at]
	}
	if colon := strings.LastIndex(ref, ":"); colon > strings.LastIndex(ref, "/") {
		out.Tag = ref[colon+1:]
		ref = ref[:colon]
	}
	out.Repository = ref
	return out
}

// sortedUnique sorts and dedups an instance's digests: a restarted pod can
// report the same one twice.
func sortedUnique(in []string) []string {
	sort.Strings(in)
	out := make([]string, 0, len(in))
	for _, s := range in {
		if len(out) == 0 || out[len(out)-1] != s {
			out = append(out, s)
		}
	}
	return out
}

func (w *Workloads) statefulSets(ctx context.Context) ([]appsv1.StatefulSet, error) {
	selector := labels.SelectorFromSet(labels.Set{instanceLabel: w.release}).String()
	list, err := w.cs.AppsV1().StatefulSets(w.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("list StatefulSets in %s: %w", w.namespace, err)
	}
	return list.Items, nil
}

// pods is every pod of the release, instances included.
func (w *Workloads) pods(ctx context.Context) ([]corev1.Pod, error) {
	selector := labels.SelectorFromSet(labels.Set{instanceLabel: w.release}).String()
	list, err := w.cs.CoreV1().Pods(w.namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
	if err != nil {
		return nil, fmt.Errorf("list pods in %s: %w", w.namespace, err)
	}
	return list.Items, nil
}

// appOf is the app key from the pod template; without it, the name label.
func appOf(set *appsv1.StatefulSet) string {
	if app := set.Spec.Template.Labels[appLabel]; app != "" {
		return app
	}
	return set.Labels[nameLabel]
}
