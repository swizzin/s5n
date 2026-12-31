package release

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/procid"
	"github.com/swizzin/s5n/internal/say"
	"helm.sh/helm/v4/pkg/action"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	helmkube "helm.sh/helm/v4/pkg/kube"
	helmrelease "helm.sh/helm/v4/pkg/release"
	"helm.sh/helm/v4/pkg/release/common"
	v1release "helm.sh/helm/v4/pkg/release/v1"
	releaseutil "helm.sh/helm/v4/pkg/release/v1/util"
	"helm.sh/helm/v4/pkg/storage/driver"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/cli-runtime/pkg/resource"
	"k8s.io/client-go/kubernetes"
)

// Helm is the release client: the Helm SDK over client-go, namespace-scoped,
// because one release is one namespace is one seedbox.
type Helm struct {
	Kubeconfig string
	Namespace  string
	Release    string
	// Timeout bounds install, upgrade and their wait. Zero means 15 minutes,
	// which is what hack/e2e-kind.sh gives the wiring Job.
	Timeout time.Duration
	// HooksOnly waits for hooks, not resources: `box update`'s health gate is
	// the only one that can tell a crashloop from a slow migration. Helm's wait
	// would spend the whole Timeout on a broken image before a rollback.
	HooksOnly bool
	// SkipHooks installs without the chart's hooks; `box update` sets it for its
	// first apply so its health gate judges the apps before the wiring Job.
	SkipHooks bool
	// Alone says no other box command is running, so a revision still pending belongs
	// to a run that was killed.
	Alone    bool
	Updating bool

	leftovers error

	cfg *action.Configuration
	cs  kubernetes.Interface
}

// waitStrategy is how this handle's install and upgrade wait: for hooks only,
// or for the release and its hooks.
func (h *Helm) waitStrategy() helmkube.WaitStrategy {
	if h.HooksOnly {
		return helmkube.HookOnlyStrategy
	}
	return helmkube.StatusWatcherStrategy
}

// NewHelm builds the client for one namespace. It does not contact the cluster:
// the Helm configuration is lazy, so constructing it is not a read or a write.
func NewHelm(kubeconfig, namespace, releaseName string) (*Helm, error) {
	return NewHelmWithTimeout(kubeconfig, namespace, releaseName, 0)
}

// NewHelmWithTimeout bounds every client-go request: a context deadline bounds
// nothing inside Helm, whose release storage calls with context.Background()
// (see kube.WithRequestTimeout).
func NewHelmWithTimeout(kubeconfig, namespace, releaseName string, timeout time.Duration) (*Helm, error) {
	if namespace == "" {
		return nil, errors.New("no namespace: the grant names the release namespace")
	}
	if releaseName == "" {
		releaseName = ReleaseName
	}
	// Helm builds its clients from this getter, so kube.Flags carries box's
	// warning policy: client-go deprecations would reach the run log.
	flags := kube.Flags(kubeconfig, namespace)
	if timeout > 0 {
		flags = kube.WithRequestTimeout(flags, timeout)
	}

	cfg := new(action.Configuration)
	if err := cfg.Init(flags, namespace, "secret"); err != nil {
		return nil, fmt.Errorf("release client for %s: %w", namespace, err)
	}
	// Helm's slog output and hook stdout would interrupt box's transcript; drop
	// them, but keep its errors.
	cfg.SetLogger(slog.DiscardHandler)
	cfg.HookOutputFunc = func(string, string, string) io.Writer { return io.Discard }
	restConfig, err := flags.ToRESTConfig()
	if err != nil {
		return nil, fmt.Errorf("kubeconfig %s: %w", kubeconfig, err)
	}
	cs, err := kubernetes.NewForConfig(restConfig)
	if err != nil {
		return nil, fmt.Errorf("release client for %s: %w", namespace, err)
	}
	return &Helm{Kubeconfig: kubeconfig, Namespace: namespace, Release: releaseName, cfg: cfg, cs: cs}, nil
}

// Deployed returns the installed values -- for a box release the whole
// effective document -- so a re-apply compares like with like.
func (h *Helm) Deployed(_ context.Context) (map[string]any, bool, error) {
	rel, err := h.deployedRelease()
	if err != nil || rel == nil {
		return nil, false, err
	}
	config, err := configOf(rel)
	if err != nil {
		return nil, false, err
	}
	if config == nil {
		config = map[string]any{}
	}
	return config, true, nil
}

// Exists reports whether Helm holds a record of the release in any state, which
// is not what Deployed answers: a failed first install is not deployed, and its
// claims are bound to the volumes apply wrote.
func (h *Helm) Exists(_ context.Context) (bool, error) {
	hist, err := h.cfg.Releases.History(h.Release)
	if errors.Is(err, driver.ErrReleaseNotFound) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("read the release history for %s in %s: %w", h.Release, h.Namespace, err)
	}
	return len(hist) > 0, nil
}

// ReleaseState is the deployed release as `box update` reads it: the chart
// version it is running, the revision a failed step rolls back to, and Helm's
// own status. Exists is false when no release of box's name is deployed.
type ReleaseState struct {
	Exists bool
	// ChartVersion is what an update compares against; Revision is what a failed
	// step returns to.
	ChartVersion string
	Revision     int
	Status       string
	// Chart is the deployed chart from Helm's own record: name, version,
	// annotations and variants.yaml. Variants is nil when the record has none.
	Chart Chart
	// Values is the deployed release's configuration: the effective document the
	// chart was rendered with, so a comparison renders what actually runs.
	Values           map[string]any
	UnfinishedUpdate string
	Unfinished       Unfinished
}

type Unfinished struct {
	Command string
	Running bool
	Resume  bool
}

// State reads the chart version, revision and status: what is running, which an
// update's target and rollback both start from.
func (h *Helm) State(_ context.Context) (ReleaseState, error) {
	rel, err := h.deployedRelease()
	if err != nil {
		return ReleaseState{}, err
	}
	if rel == nil {
		return ReleaseState{}, nil
	}
	acc, err := helmrelease.NewAccessor(rel)
	if err != nil {
		return ReleaseState{}, fmt.Errorf("read release %s in %s: %w", h.Release, h.Namespace, err)
	}
	state := ReleaseState{Exists: true, Revision: acc.Version(), Status: acc.Status()}
	if config, err := configOf(rel); err == nil {
		state.Values = config
	}
	var ch *chartv2.Chart
	switch c := acc.Chart().(type) {
	case *chartv2.Chart:
		ch = c
	case chartv2.Chart:
		ch = &c
	}
	if ch != nil && ch.Metadata != nil {
		state.ChartVersion = ch.Metadata.Version
		state.Chart = recordedChart(ch, acc.Manifest())
	}
	if state.ChartVersion == "" {
		// Without it an update cannot say what it moves from, and guessing would
		// step a current box.
		return ReleaseState{}, fmt.Errorf("release %s in %s: Helm does not record which chart version it was deployed with", h.Release, h.Namespace)
	}
	if state.Unfinished, state.UnfinishedUpdate, err = h.unfinished(state.ChartVersion); err != nil {
		return ReleaseState{}, err
	}
	return state, nil
}

func (u Unfinished) Fact() string { return "box " + u.Command + " interrupted" }

const (
	updateLabel  = "box.s5n/update"
	processLabel = "box.s5n/process"

	CommandApply  = "apply"
	CommandUpdate = "update"
)

func (h *Helm) unfinished(installed string) (run Unfinished, updateTo string, err error) {
	last, err := h.cfg.Releases.Last(h.Release)
	if err != nil {
		return run, "", fmt.Errorf("read release %s in %s: %w", h.Release, h.Namespace, err)
	}
	rel, ok := last.(*v1release.Release)
	if !ok || rel.Info == nil || rel.Info.Status != common.StatusPendingUpgrade || rel.Chart == nil || rel.Chart.Metadata == nil {
		return run, "", nil
	}
	run = Unfinished{Command: CommandApply, Running: procid.Running(rel.Labels[processLabel])}
	if rel.Labels[processLabel] == "" {
		run.Running = time.Now().Before(rel.Info.LastDeployed.Add(pendingInstallAge))
	}
	if version := rel.Chart.Metadata.Version; rel.Labels[updateLabel] == "true" || version != installed {
		run.Command, updateTo = CommandUpdate, version
	}
	run.Resume = h.mayClear(rel) && (h.Updating || run.Command == CommandApply)
	return run, updateTo, nil
}

func (h *Helm) mayClear(rel *v1release.Release) bool {
	by := rel.Labels[processLabel]
	return h.Alone || rel.Info.Status == common.StatusPendingUpgrade && by != "" && !procid.Running(by)
}

// recordedChart is the part of a stored chart update compares against. Helm
// keeps Files in its record but not Raw, so variants.yaml, values.yaml and its
// schema are read from the record's files when they are not fields.
func recordedChart(ch *chartv2.Chart, manifest string) Chart {
	c := Chart{
		Ref:         "deployed release",
		Name:        ch.Metadata.Name,
		Version:     ch.Metadata.Version,
		AppVersion:  ch.Metadata.AppVersion,
		Annotations: ch.Metadata.Annotations,
		loaded:      ch,
		manifest:    manifest,
	}
	if len(ch.Values) > 0 {
		if values, err := json.Marshal(ch.Values); err == nil {
			c.Values = values
		}
	}
	if len(ch.Schema) > 0 {
		c.Schema = ch.Schema
	}
	for _, f := range ch.Files {
		if f == nil || len(f.Data) > MaxChartFile {
			continue
		}
		switch f.Name {
		case "variants.yaml":
			c.Variants = f.Data
		case "values.yaml":
			if len(c.Values) == 0 {
				c.Values = f.Data
			}
		case "values.schema.json":
			if len(c.Schema) == 0 {
				c.Schema = f.Data
			}
		}
	}
	return c
}

// Deployed reports Helm's deployed status; a hook can fail a release after its
// upgrade.
func (s ReleaseState) Deployed() bool {
	return s.Status == string(common.StatusDeployed)
}

// deployedRelease is the deployed release, nil when none. A release in another
// state is an error: box will not unload it behind the operator.
func (h *Helm) deployedRelease() (helmrelease.Releaser, error) {
	rel, err := h.cfg.Releases.Deployed(h.Release)
	if err == nil {
		return rel, nil
	}
	if !errors.Is(err, driver.ErrNoDeployedReleases) && !errors.Is(err, driver.ErrReleaseNotFound) {
		return nil, fmt.Errorf("read release %s in %s: %w", h.Release, h.Namespace, err)
	}
	hist, herr := h.cfg.Releases.History(h.Release)
	if herr == nil && len(hist) > 0 {
		return nil, releaseHistory(hist).refusal(h.Release, h.Namespace)
	}
	return nil, nil
}

// notDeployed is Helm's history for a release it will not read as deployed. A
// failed first install has no revision to go back to, so its way out is the
// uninstall; anything else rolls back to the newest revision that ran.
type notDeployed struct {
	Revision int
	Status   string
	Back     int
}

// releaseHistory reads the newest revision and the newest one that ran.
func releaseHistory(hist []helmrelease.Releaser) notDeployed {
	var d notDeployed
	for _, r := range hist {
		acc, err := helmrelease.NewAccessor(r)
		if err != nil {
			continue
		}
		if acc.Version() > d.Revision {
			d.Revision, d.Status = acc.Version(), acc.Status()
		}
		switch acc.Status() {
		case string(common.StatusDeployed), string(common.StatusSuperseded):
			if acc.Version() > d.Back {
				d.Back = acc.Version()
			}
		}
	}
	return d
}

const noEarlierRevisionWhy = "there is no earlier revision to roll back to"

// NoEarlierRevision reports whether err is the refusal for a release with no
// deployed revision or earlier revision to roll back to; ClearFailedInstall clears it.
func NoEarlierRevision(err error) bool {
	subject, ok := say.SubjectOf(err)
	return ok && subject.Why == noEarlierRevisionWhy
}

// refusal is the row a person reads: the revision Helm left, and the one command
// that clears it. box never rolls back a release itself, and only bootstrap removes
// one, when no install ever succeeded (docs/box.md).
func (d notDeployed) refusal(release, namespace string) error {
	if d.Status == "" {
		d.Status = "unknown"
	}
	command := "sudo box bootstrap"
	why := noEarlierRevisionWhy
	if d.Back > 0 {
		// Server-side, Helm's rollback applies as its own field manager and
		// conflicts with every field box owns; --server-side=false is Helm's
		// three-way merge, which leaves box's ownership alone (docs/box.md).
		command = fmt.Sprintf("helm rollback %s %d -n %s --server-side=false && box apply", release, d.Back, namespace)
		why = fmt.Sprintf("roll back to revision %d, then apply again", d.Back)
	}
	return say.Subject{
		Name:    release,
		Facts:   []string{fmt.Sprintf("revision %d", d.Revision), d.Status},
		Why:     why,
		Command: command,
		Err: fmt.Errorf("a release named %s exists in %s but is not deployed (status %q); %s",
			release, namespace, d.Status, why),
	}
}

// ClearFailedInstall uninstalls a release no revision of which ever succeeded, and waits
// for its objects to go. The history is read again here, so a release that once
// succeeded is refused. The claims and volumes are box's and the chart keeps its Secret, so
// data, settings and generated passwords stay.
func (h *Helm) ClearFailedInstall(ctx context.Context) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err := h.deployedRelease()
	if err == nil {
		return fmt.Errorf("release %s in %s is not a failed first install", h.Release, h.Namespace)
	}
	if !NoEarlierRevision(err) {
		return err
	}
	if !h.Alone {
		if err := h.refuseRunningInstall(); err != nil {
			return err
		}
	}
	un := action.NewUninstall(h.cfg)
	un.DisableHooks = true
	un.IgnoreNotFound = true
	un.WaitStrategy = helmkube.StatusWatcherStrategy
	un.DeletionPropagation = "foreground"
	un.Timeout = clearTimeout
	if _, err := un.Run(h.Release); err != nil {
		return fmt.Errorf("remove the failed first install of %s in %s: %w", h.Release, h.Namespace, err)
	}
	return nil
}

// refuseRunningInstall refuses a pending revision young enough for another run to be
// installing it.
func (h *Helm) refuseRunningInstall() error {
	hist, err := h.cfg.Releases.History(h.Release)
	if err != nil {
		return fmt.Errorf("read release %s in %s: %w", h.Release, h.Namespace, err)
	}
	for _, r := range hist {
		acc, err := helmrelease.NewAccessor(r)
		if err != nil {
			return fmt.Errorf("read release %s in %s: %w", h.Release, h.Namespace, err)
		}
		until := acc.DeployedAt().Add(pendingInstallAge)
		if strings.HasPrefix(acc.Status(), "pending-") && time.Now().Before(until) {
			return fmt.Errorf("another run may still be installing %s. If none is, run `sudo box bootstrap` again after %s",
				h.Release, until.Local().Format("15:04"))
		}
	}
	return nil
}

// failUnfinished marks the revision a killed run left pending as failed. Helm refuses
// every upgrade after a pending one, and upgrades from the deployed one after a failed one:
// https://github.com/helm/helm/blob/v4.3.3/pkg/action/upgrade.go#L246
func (h *Helm) failUnfinished() error {
	last, err := h.cfg.Releases.Last(h.Release)
	if err != nil {
		return fmt.Errorf("read release %s in %s: %w", h.Release, h.Namespace, err)
	}
	rel, ok := last.(*v1release.Release)
	if !ok || rel.Info == nil || !rel.Info.Status.IsPending() || !h.mayClear(rel) {
		return nil
	}
	rel.SetStatus(common.StatusFailed, "box was stopped before this finished")
	if err := h.cfg.Releases.Update(rel); err != nil {
		return fmt.Errorf("clear the unfinished revision %d of %s in %s: %w", rel.Version, h.Release, h.Namespace, err)
	}
	return nil
}

// Leftovers is what the last Upgrade could not remove of a failed revision; the next one tries again (#546).
func (h *Helm) Leftovers() error { return h.leftovers }

// removeLeftovers deletes what a failed revision added and the installed one does not hold. Helm
// itself compares only with the last revision that was deployed:
// https://github.com/helm/helm/blob/v4.3.3/pkg/action/upgrade.go#L257
func (h *Helm) removeLeftovers(installed string) error {
	hist, err := h.cfg.Releases.History(h.Release)
	if err != nil {
		return fmt.Errorf("read release %s in %s: %w", h.Release, h.Namespace, err)
	}
	var target helmkube.ResourceList
	var problems []error
	for _, r := range hist {
		rel, ok := r.(*v1release.Release)
		if !ok || rel.Info == nil || rel.Info.Status != common.StatusFailed {
			continue
		}
		if target == nil {
			if target, err = h.cfg.KubeClient.Build(strings.NewReader(installed), false); err != nil {
				return fmt.Errorf("read what %s installed: %w", h.Release, err)
			}
		}
		for _, manifest := range releaseutil.SplitManifests(rel.Manifest) {
			had, err := h.cfg.KubeClient.Build(strings.NewReader(manifest), false)
			if meta.IsNoMatchError(err) {
				// The cluster has no such kind any more, so it has no such object (#546).
				continue
			}
			if err != nil {
				problems = append(problems, fmt.Errorf("read what revision %d of %s installed: %w", rel.Version, h.Release, err))
				continue
			}
			for _, info := range had.Difference(target) {
				if err := h.removeLeftover(info); err != nil {
					problems = append(problems, fmt.Errorf("remove %s: %w", info.ObjectName(), err))
				}
			}
		}
	}
	return errors.Join(problems...)
}

func (h *Helm) removeLeftover(info *resource.Info) error {
	if err := info.Get(); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return err
	}
	object, err := meta.Accessor(info.Object)
	if err != nil {
		return err
	}
	// https://github.com/helm/helm/blob/v4.3.3/pkg/action/validate.go#L37
	notes := object.GetAnnotations()
	if notes["meta.helm.sh/release-name"] != h.Release || notes["meta.helm.sh/release-namespace"] != h.Namespace ||
		notes[helmkube.ResourcePolicyAnno] == helmkube.KeepPolicy {
		return nil
	}
	_, errs := h.cfg.KubeClient.Delete(helmkube.ResourceList{info}, metav1.DeletePropagationBackground)
	return errors.Join(errs...)
}

// pendingInstallAge is past any install box still waits on (timeout).
const pendingInstallAge = time.Hour

// clearTimeout is how long the failed install's pods have to stop.
const clearTimeout = 5 * time.Minute

// Upgrade installs or upgrades and waits. The install path is Helm's Install
// action, so an existing release cannot be adopted by accident. SkipHooks
// leaves hooks for a later apply, whose gate must move the release first.
func (h *Helm) Upgrade(ctx context.Context, chart Chart, values map[string]any) (int, error) {
	chrt, err := chart.open()
	if err != nil {
		return 0, fmt.Errorf("load chart %s: %w", chart.Ref, err)
	}
	timeout := h.timeout()
	_, exists, err := h.Deployed(ctx)
	if err != nil {
		return 0, err
	}

	var rel helmrelease.Releaser
	if exists {
		if err := h.failUnfinished(); err != nil {
			return 0, err
		}
		up := action.NewUpgrade(h.cfg)
		up.Namespace = h.Namespace
		up.WaitStrategy = h.waitStrategy()
		up.WaitForJobs = true
		up.DisableHooks = h.SkipHooks
		up.Timeout = timeout
		up.Description = "box apply"
		up.Labels = map[string]string{updateLabel: "null", processLabel: procid.This()}
		if h.Updating {
			up.Labels[updateLabel] = "true"
		}
		rel, err = up.RunWithContext(ctx, h.Release, chrt, values)
		if done, ok := rel.(*v1release.Release); err == nil && ok {
			h.leftovers = h.removeLeftovers(done.Manifest)
		}
	} else {
		in := action.NewInstall(h.cfg)
		in.ReleaseName = h.Release
		in.Namespace = h.Namespace
		in.WaitStrategy = h.waitStrategy()
		in.WaitForJobs = true
		in.DisableHooks = h.SkipHooks
		in.Timeout = timeout
		in.Description = "box apply install"
		rel, err = in.RunWithContext(ctx, chrt, values)
	}
	if err != nil {
		return 0, fmt.Errorf("apply %s in %s: %w", h.Release, h.Namespace, err)
	}
	acc, err := helmrelease.NewAccessor(rel)
	if err != nil {
		return 0, fmt.Errorf("apply %s in %s: %w", h.Release, h.Namespace, err)
	}
	return acc.Version(), nil
}

// Rollback returns to the recorded revision and waits. It takes the step's own
// revision, never "one back", which could land between a retried apply's two.
// Helm v4.3.1's rollback takes no context, so box refuses a cancelled run and
// bounds it with Timeout.
func (h *Helm) Rollback(ctx context.Context, revision int) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	if revision <= 0 {
		return fmt.Errorf("roll back %s in %s: %d is not a revision box recorded", h.Release, h.Namespace, revision)
	}
	rb := action.NewRollback(h.cfg)
	rb.Version = revision
	rb.WaitStrategy = helmkube.StatusWatcherStrategy
	rb.WaitForJobs = true
	rb.Timeout = h.timeout()
	rb.Description = "box update rollback"
	if err := rb.Run(h.Release); err != nil {
		return fmt.Errorf("roll back %s in %s to revision %d: %w", h.Release, h.Namespace, revision, err)
	}
	return nil
}

// timeout is a Helm action's budget; zero is 15 minutes.
func (h *Helm) timeout() time.Duration {
	if h.Timeout > 0 {
		return h.Timeout
	}
	return 15 * time.Minute
}

// Receipt reads `<release>-wiring`'s status.json.
func (h *Helm) Receipt(ctx context.Context) (Receipt, error) {
	cm, err := h.cs.CoreV1().ConfigMaps(h.Namespace).Get(ctx, h.Release+"-wiring", metav1.GetOptions{})
	if apierrors.IsNotFound(err) {
		return Receipt{}, ErrNoReceipt
	}
	if err != nil {
		return Receipt{}, fmt.Errorf("read wiring receipt: %w", err)
	}
	raw, ok := cm.Data["status.json"]
	if !ok || strings.TrimSpace(raw) == "" {
		return Receipt{}, ErrNoReceipt
	}
	var doc struct {
		Status          string    `json:"status"`
		StartedAt       time.Time `json:"startedAt"`
		DurationSeconds *float64  `json:"durationSeconds"`
		Error           string    `json:"error"`
		Steps           []Step    `json:"steps"`
	}
	if err := json.Unmarshal([]byte(raw), &doc); err != nil {
		return Receipt{}, fmt.Errorf("wiring receipt: %w", err)
	}
	out := Receipt{
		Status:    doc.Status,
		StartedAt: doc.StartedAt,
		Error:     doc.Error,
		Steps:     doc.Steps,
	}
	if doc.DurationSeconds != nil {
		out.HasDuration = true
		out.Duration = time.Duration(*doc.DurationSeconds * float64(time.Second))
	}
	return out, nil
}

// JobLog reads the wiring Job's log, followed or once. The Job is a hook, not a
// release resource, so its newest pod is found by the controller's label; no pod
// yet is an error the wait retries.
func (h *Helm) JobLog(ctx context.Context, follow bool) (io.ReadCloser, error) {
	job := h.Release + "-wiring"
	pods, err := h.cs.CoreV1().Pods(h.Namespace).List(ctx, metav1.ListOptions{LabelSelector: "job-name=" + job})
	if err != nil {
		return nil, fmt.Errorf("read the %s pods: %w", job, err)
	}
	var pod *corev1.Pod
	for i := range pods.Items {
		p := &pods.Items[i]
		// A finished pod is kept; one being deleted belongs to the next run.
		if p.DeletionTimestamp != nil {
			continue
		}
		if pod == nil || p.CreationTimestamp.After(pod.CreationTimestamp.Time) {
			pod = p
		}
	}
	if pod == nil {
		return nil, fmt.Errorf("no %s pod yet", job)
	}
	stream, err := h.cs.CoreV1().Pods(h.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{
		Container: wiringName,
		Follow:    follow,
	}).Stream(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the log of %s: %w", pod.Name, err)
	}
	return stream, nil
}

// configOf reads a release's values; Helm v4 exposes them only on v1's type.
func configOf(rel helmrelease.Releaser) (map[string]any, error) {
	switch r := rel.(type) {
	case *v1release.Release:
		return r.Config, nil
	case v1release.Release:
		return r.Config, nil
	default:
		return nil, fmt.Errorf("unexpected release type %T", rel)
	}
}

// interface checks: Helm is what Applier opens from cmd/box, and the wait reads
// the wiring Job's log through it.
var (
	_ ReleaseClient = (*Helm)(nil)
	_ JobLogs       = (*Helm)(nil)
)
