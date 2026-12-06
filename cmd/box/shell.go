package main

// shell.go is `box shell`: one throwaway pod of the chart's toolbox image in the release's
// namespace, a command exec'd in it, and the pod gone when the session ends. Nothing it
// brings survives a run; what a person writes under /data is the box's own tree.

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/signal"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"golang.org/x/term"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/remotecommand"
	kubexec "k8s.io/client-go/util/exec"
	"k8s.io/utils/ptr"

	"github.com/swizzin/s5n/internal/admission"
	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/seedbox"
	"github.com/swizzin/s5n/internal/wait"
)

// The names one shell pod carries. The chart's toolbox NetworkPolicy selects the same role
// pair, and `box status` lists what a stale run left behind (charts/s5n/templates/networkpolicy.yaml).
const (
	shellCommand   = "shell"
	shellContainer = "shell"
	shellPrefix    = "box-shell-"
	shellNameLabel = "app.kubernetes.io/name"
	shellName      = "toolbox"
	shellInstance  = "app.kubernetes.io/instance"
	shellRoleLabel = "s5n.io/role"
	shellRole      = "shell"
	// shellCreatedAnnotation is when the run made the pod: the orphan sweep reads it rather
	// than the API server's clock, so a pod's age is box's own record.
	shellCreatedAnnotation = "s5n.io/shell-created"
)

// What one session is bounded by. A shell is a person at a terminal, so the waits are
// generous; the deletion outlives a cancelled run, because a pod left behind is one nobody
// can see.
const (
	shellStartWait   = 3 * time.Minute
	shellPoll        = time.Second
	shellOrphanAge   = 12 * time.Hour
	shellDeleteWait  = 30 * time.Second
	shellReadTimeout = 10 * time.Second
)

// The pod's share of the node: a shell is interactive, so it asks for little and is given
// one of the processors. The memory limit keeps a runaway command off the apps beside it.
var (
	shellCPURequest    = "100m"
	shellMemoryRequest = "256Mi"
	shellMemoryLimit   = "2Gi"
)

// shellFlags are `box shell`'s flags. There is no --values: the shell reads the release's
// deployed values, which is what the box runs rather than what a file says it should.
type shellFlags struct {
	grantPath  *string
	kubeconfig *string
	repo       *string
}

func addShellFlags(fs *flag.FlagSet) *shellFlags {
	return &shellFlags{
		grantPath:  fs.String("grant", seedbox.GrantPath("root"), "the grant file (default: "+seedbox.GrantPath("root")+")"),
		kubeconfig: fs.String("kubeconfig", "", "use this kubeconfig and no other"),
		repo:       fs.String("chart-repo", release.DefaultChartRepo, "the chart's OCI repository (default: "+release.DefaultChartRepo+")"),
	}
}

// shellArgv parses the flags and answers the command to run, empty for a shell. Go's
// parser stops at the first argument that is not a flag, so everything after the command
// is the command's own, `--` or not.
func shellArgv(fs *flag.FlagSet, args []string) ([]string, error) {
	if err := fs.Parse(args); err != nil {
		return nil, err
	}
	return fs.Args(), nil
}

// runShell is `box shell`: the pod, the terminal and the exit code.
func runShell(ctx context.Context, args []string) {
	fs := flag.NewFlagSet(shellCommand, flag.ExitOnError)
	usageFor(fs, shellHelp)
	o := addShellFlags(fs)
	argv, err := shellArgv(fs, args)
	if err != nil {
		fmt.Fprintf(os.Stderr, "box: %v\n", err)
		os.Exit(2)
	}
	// The command's own bytes are the only thing on stdout, so a person can pipe them:
	// every line box says about the pod goes to stderr.
	out := &say.Plain{W: os.Stderr, Err: os.Stderr}
	tty := isTerminal(os.Stdin) && isTerminal(os.Stdout)
	if len(argv) == 0 && !tty {
		out.Error(errors.New("box shell attaches a terminal: run it from one, or name a command after --"))
		os.Exit(2)
	}
	kc, err := release.ResolveKubeconfig(*o.kubeconfig, os.Getenv("KUBECONFIG"), bootstrap.FilesystemRecords{Path: bootstrap.RecordPath})
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	session, err := newShellSession(ctx, kc, o, out)
	if err != nil {
		out.Error(err)
		os.Exit(1)
	}
	streams := shellStreams{In: os.Stdin, Out: os.Stdout, Err: os.Stderr, TTY: tty}
	if tty {
		streams.Size = watchSize(os.Stdout, ctx)
		session.Raw = rawTerminal(os.Stdin)
	}
	code, err := session.Run(ctx, argv, streams)
	if err != nil {
		if errors.Is(err, context.Canceled) {
			// A signal ended the session: its pod is already gone, and nothing else is
			// left to say.
			os.Exit(130)
		}
		out.Error(err)
		os.Exit(1)
	}
	os.Exit(code)
}

// newShellSession reads what one shell is built from, before anything is created: the
// grant's namespace, the release deployed there, the chart it runs and the values it was
// installed with. Every refusal a person can act on is here.
func newShellSession(ctx context.Context, kubeconfig string, o *shellFlags, out say.Reporter) (*shellSession, error) {
	sb, err := seedbox.Load(*o.grantPath, "")
	if err != nil {
		return nil, err
	}
	namespace, err := sb.Namespace()
	if err != nil {
		return nil, err
	}
	helm, err := release.NewHelmWithTimeout(kubeconfig, namespace, release.ReleaseName, shellReadTimeout)
	if err != nil {
		return nil, err
	}
	state, err := helm.State(ctx)
	if err != nil {
		return nil, err
	}
	if !state.Exists {
		return nil, shellNoRelease(namespace)
	}
	deployed, ok, err := helm.Deployed(ctx)
	if err != nil {
		return nil, fmt.Errorf("read the %s release's values: %w", release.ReleaseName, err)
	}
	if !ok {
		return nil, fmt.Errorf("the %s release in %s carries no values: run box apply", release.ReleaseName, namespace)
	}
	chart, err := chartSource(out).Load(ctx, release.ChartRef{Repo: *o.repo, Version: state.ChartVersion})
	if err != nil {
		return nil, fmt.Errorf("the box is on chart %s, which cannot be read: %w", state.ChartVersion, err)
	}
	plan, err := shellPlanFor(chart, deployed, namespace, time.Now())
	if err != nil {
		return nil, err
	}
	cfg, err := kube.Config(kubeconfig)
	if err != nil {
		return nil, fmt.Errorf("kubeconfig %s: %w", kubeconfig, err)
	}
	cs, err := kubernetes.NewForConfig(cfg)
	if err != nil {
		return nil, fmt.Errorf("cluster client for %s: %w", namespace, err)
	}
	return &shellSession{
		Pods: shellPods{cs: cs},
		Exec: shellExecFor(cs, cfg),
		Plan: plan,
		Say:  out,
		Now:  time.Now,
	}, nil
}

// shellNoRelease is the refusal a box that runs nothing gets: one line, naming what is
// missing rather than a cluster read.
func shellNoRelease(namespace string) error {
	return fmt.Errorf("no %s release is deployed in %s: box shell runs inside a box, so install one first", release.ReleaseName, namespace)
}

// shellPlan is what one pod is built from, read before the pod exists.
type shellPlan struct {
	// Namespace is the grant's release namespace.
	Namespace string
	// Image is the chart's toolbox variant, repository:tag@digest.
	Image string
	// UID and GID are the seedbox's own, so what a shell writes under /data belongs where
	// every app expects it.
	UID int64
	GID int64
	// DataClaim is the claim every app mounts at /data; Mounts are the granted mounts
	// beside it, under /data/<name>.
	DataClaim string
	Mounts    []shellMount
	// Env is the shell's own environment: where its home is, and the clients' addresses.
	Env []corev1.EnvVar
	// Created is both the annotation's value and the age the orphan sweep reads.
	Created time.Time
}

// shellMount is one granted mount: the data contract's own name, and the claim box made
// for it.
type shellMount struct {
	Name  string
	Claim string
}

// shellPlanFor reads the deployed release's chart and values into one pod's shape.
func shellPlanFor(chart release.Chart, deployed map[string]any, namespace string, now time.Time) (shellPlan, error) {
	plan := shellPlan{Namespace: namespace, Created: now}
	image, err := shellImage(chart)
	if err != nil {
		return shellPlan{}, err
	}
	plan.Image = image
	if plan.UID, err = shellID(deployed, "puid"); err != nil {
		return shellPlan{}, err
	}
	if plan.GID, err = shellID(deployed, "pgid"); err != nil {
		return shellPlan{}, err
	}
	claim := shellString(deployed, "storage", "data", "existingClaim")
	if claim == "" {
		return shellPlan{}, errors.New("the release names no storage.data.existingClaim, so there is no /data to mount: run box apply")
	}
	plan.DataClaim = claim
	if plan.Mounts, err = shellMounts(deployed); err != nil {
		return shellPlan{}, err
	}
	plan.Env = shellEnv(deployed)
	return plan, nil
}

// shellImage is the one image a shell may run: the chart's blessed toolbox, by tag and
// digest, so `box shell` runs what the deployed chart pins and the namespace's image policy
// admits it.
func shellImage(chart release.Chart) (string, error) {
	images, err := admission.Images(chart.Variants)
	if err != nil {
		return "", fmt.Errorf("chart %s: %w", chart.Version, err)
	}
	image, ok := images[shellName]["default"]
	if !ok {
		return "", fmt.Errorf("chart %s carries no %s image: run box update", chart.Version, shellName)
	}
	if image.Repository == "" || image.Tag == "" {
		return "", fmt.Errorf("chart %s: the %s variant names no repository and tag", chart.Version, shellName)
	}
	if image.Digest == "" {
		return "", fmt.Errorf("chart %s: the %s variant has no digest, and box runs no image it cannot pin", chart.Version, shellName)
	}
	return image.Repository + ":" + image.Tag + "@" + image.Digest, nil
}

// shellID is one id the namespace's admission policy holds every pod to.
func shellID(deployed map[string]any, key string) (int64, error) {
	id, err := number(deployed, "global", key)
	if err != nil || id <= 0 {
		return 0, fmt.Errorf("the release names no global.%s, so a pod of the seedbox's own user cannot be created: run box apply", key)
	}
	return int64(id), nil
}

// shellMounts is the data contract's granted mounts, in name order.
func shellMounts(deployed map[string]any) ([]shellMount, error) {
	raw, _ := shellValue(deployed, "storage", "mounts")
	if raw == nil {
		return nil, nil
	}
	byName, ok := raw.(map[string]any)
	if !ok {
		return nil, errors.New("the release's storage.mounts is not a mapping: run box apply")
	}
	names := make([]string, 0, len(byName))
	for name := range byName {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]shellMount, 0, len(names))
	for _, name := range names {
		claim := shellString(deployed, "storage", "mounts", name, "existingClaim")
		if claim == "" {
			return nil, fmt.Errorf("the release's storage.mounts.%s names no claim: run box apply", name)
		}
		out = append(out, shellMount{Name: name, Claim: claim})
	}
	return out, nil
}

// shellEnv is the environment the toolbox's own tools read: the two empty directories the
// root filesystem forces, and pyrosimple's connection, which it takes from
// RTORRENT_RPC_URL alone (apps/toolbox/README.md, "Configuration").
func shellEnv(deployed map[string]any) []corev1.EnvVar {
	env := []corev1.EnvVar{
		{Name: "HOME", Value: shellHome},
		{Name: "TMPDIR", Value: "/tmp"},
	}
	if on, _ := shellBool(deployed, "apps", "rtorrent", "enabled"); on {
		// The RPC path is the app's own (/RPC2); the port is what the chart gives the
		// Service, and 5001 is what an rtorrent that names none listens on.
		port := int64(5001)
		if p, err := number(deployed, "apps", "rtorrent", "port"); err == nil && p > 0 {
			port = int64(p)
		}
		env = append(env, corev1.EnvVar{
			Name:  "RTORRENT_RPC_URL",
			Value: "http://" + rtorrentApp + ":" + strconv.FormatInt(port, 10) + "/RPC2",
		})
	}
	return env
}

// rtorrentApp is the rtorrent app's key, which is also the name of its one instance.
const rtorrentApp = "rtorrent"

// shellHome is the toolbox's home inside the image, mounted over an emptyDir so a shell can
// write its history and its tools' settings.
const shellHome = "/home/toolbox"

// pod is the throwaway shell pod: the chart's toolbox, the seedbox's own uid, the data
// claim and every granted mount, and no token, no ingress and no writable root.
func (p shellPlan) pod() *corev1.Pod {
	hostToContainer := ptr.To(corev1.MountPropagationHostToContainer)
	mounts := []corev1.VolumeMount{
		// The data contract, read-write: a shell is where a person fixes what the apps
		// cannot reach.
		{Name: volumeData, MountPath: "/data", MountPropagation: hostToContainer},
	}
	volumes := []corev1.Volume{{
		Name: volumeData,
		VolumeSource: corev1.VolumeSource{
			PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: p.DataClaim},
		},
	}}
	for _, m := range p.Mounts {
		name := "mount-" + m.Name
		mounts = append(mounts, corev1.VolumeMount{Name: name, MountPath: "/data/" + m.Name, MountPropagation: hostToContainer})
		volumes = append(volumes, corev1.Volume{
			Name: name,
			VolumeSource: corev1.VolumeSource{
				PersistentVolumeClaim: &corev1.PersistentVolumeClaimVolumeSource{ClaimName: m.Claim},
			},
		})
	}
	for _, scratch := range []struct{ name, path string }{
		{"home", shellHome},
		{"tmp", "/tmp"},
	} {
		mounts = append(mounts, corev1.VolumeMount{Name: scratch.name, MountPath: scratch.path})
		volumes = append(volumes, corev1.Volume{Name: scratch.name, VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}})
	}
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: shellPrefix,
			Namespace:    p.Namespace,
			Labels: map[string]string{
				shellNameLabel:      shellName,
				shellInstance:       release.ReleaseName,
				kube.ManagedByLabel: kube.ManagedBy,
				shellRoleLabel:      shellRole,
			},
			Annotations: map[string]string{shellCreatedAnnotation: p.Created.UTC().Format(time.RFC3339)},
		},
		Spec: corev1.PodSpec{
			RestartPolicy:                corev1.RestartPolicyNever,
			AutomountServiceAccountToken: ptr.To(false),
			EnableServiceLinks:           ptr.To(false),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsUser:           ptr.To(p.UID),
				RunAsGroup:          ptr.To(p.GID),
				FSGroup:             ptr.To(p.GID),
				FSGroupChangePolicy: ptr.To(corev1.FSGroupChangeOnRootMismatch),
				RunAsNonRoot:        ptr.To(true),
				SeccompProfile:      &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Volumes: volumes,
			Containers: []corev1.Container{{
				Name:            shellContainer,
				Image:           p.Image,
				ImagePullPolicy: corev1.PullIfNotPresent,
				// The image's entrypoint (tini) stays PID 1 and reaps what the shell leaves;
				// its command is a login shell, so this replaces it with one that outlives
				// the session (apps/toolbox/README.md, "Running it").
				Args: []string{"sleep", "infinity"},
				Env:  p.Env,
				SecurityContext: &corev1.SecurityContext{
					RunAsNonRoot:             ptr.To(true),
					AllowPrivilegeEscalation: ptr.To(false),
					ReadOnlyRootFilesystem:   ptr.To(true),
					Capabilities:             &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
					SeccompProfile:           &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
				},
				VolumeMounts: mounts,
				Resources: corev1.ResourceRequirements{
					Requests: corev1.ResourceList{
						corev1.ResourceCPU:    resourceQuantity(shellCPURequest),
						corev1.ResourceMemory: resourceQuantity(shellMemoryRequest),
					},
					// No CPU limit: an interactive command should not be throttled, and the
					// requests already tell the scheduler what it takes.
					Limits: corev1.ResourceList{corev1.ResourceMemory: resourceQuantity(shellMemoryLimit)},
				},
			}},
		},
	}
}

// shellStreams are what one exec carries.
type shellStreams struct {
	In   io.Reader
	Out  io.Writer
	Err  io.Writer
	TTY  bool
	Size remotecommand.TerminalSizeQueue
}

// shellExec runs one command in a pod and answers its exit code.
type shellExec func(ctx context.Context, namespace, pod string, argv []string, streams shellStreams) (int, error)

// shellExecFor is the real exec: the pods/exec subresource over SPDY, whose error stream
// carries the command's exit status -- which is what lets one pod serve both an interactive
// shell and a one-shot command.
func shellExecFor(cs kubernetes.Interface, cfg *rest.Config) shellExec {
	return func(ctx context.Context, namespace, pod string, argv []string, streams shellStreams) (int, error) {
		req := cs.CoreV1().RESTClient().Post().
			Resource("pods").Name(pod).Namespace(namespace).SubResource("exec").
			VersionedParams(&corev1.PodExecOptions{
				Container: shellContainer,
				Command:   argv,
				Stdin:     streams.In != nil,
				Stdout:    streams.Out != nil,
				// A TTY carries stderr on stdout, and SPDY refuses both.
				Stderr: streams.Err != nil && !streams.TTY,
				TTY:    streams.TTY,
			}, scheme.ParameterCodec)
		executor, err := remotecommand.NewSPDYExecutor(cfg, http.MethodPost, req.URL())
		if err != nil {
			return 1, fmt.Errorf("attach to the shell pod %s: %w", pod, err)
		}
		err = executor.StreamWithContext(ctx, remotecommand.StreamOptions{
			Stdin:             streams.In,
			Stdout:            streams.Out,
			Stderr:            streams.Err,
			Tty:               streams.TTY,
			TerminalSizeQueue: streams.Size,
		})
		code, err := shellExit(err)
		if err != nil {
			return code, fmt.Errorf("run %s in %s: %w", strings.Join(argv, " "), pod, err)
		}
		return code, nil
	}
}

// shellExit is an exec's answer: a command that ended answers its own status, whatever it
// was, and anything else is box failing to run it at all.
func shellExit(err error) (int, error) {
	var exit kubexec.ExitError
	if errors.As(err, &exit) {
		return exit.ExitStatus(), nil
	}
	if err != nil {
		return 1, err
	}
	return 0, nil
}

// podClient is the namespace side of one session: the pod it creates, the pods an earlier
// run left and the one `box status` lists. A fake drives every path without a cluster.
type podClient interface {
	Create(ctx context.Context, pod *corev1.Pod) (*corev1.Pod, error)
	Get(ctx context.Context, namespace, name string) (*corev1.Pod, error)
	Delete(ctx context.Context, namespace, name string) error
	List(ctx context.Context, namespace string, selector string) (*corev1.PodList, error)
}

// shellPods is podClient over a clientset.
type shellPods struct{ cs kubernetes.Interface }

func (s shellPods) Create(ctx context.Context, pod *corev1.Pod) (*corev1.Pod, error) {
	return s.cs.CoreV1().Pods(pod.Namespace).Create(ctx, pod, metav1.CreateOptions{})
}

func (s shellPods) Get(ctx context.Context, namespace, name string) (*corev1.Pod, error) {
	return s.cs.CoreV1().Pods(namespace).Get(ctx, name, metav1.GetOptions{})
}

func (s shellPods) Delete(ctx context.Context, namespace, name string) error {
	grace := int64(0)
	return s.cs.CoreV1().Pods(namespace).Delete(ctx, name, metav1.DeleteOptions{GracePeriodSeconds: &grace})
}

func (s shellPods) List(ctx context.Context, namespace, selector string) (*corev1.PodList, error) {
	return s.cs.CoreV1().Pods(namespace).List(ctx, metav1.ListOptions{LabelSelector: selector})
}

// shellSession is one `box shell` without its process.
type shellSession struct {
	Pods podClient
	Exec shellExec
	Plan shellPlan
	Say  say.Reporter
	Now  func() time.Time
	// Raw puts the terminal in raw mode and answers what puts it back; nil for a session
	// with no terminal.
	Raw func() (func(), error)
}

func (s *shellSession) report() say.Reporter { return say.Or(s.Say, nil) }

func (s *shellSession) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

// Run creates the pod, attaches the streams to one command in it, and deletes the pod on
// every way out. It answers the command's exit code: a refused exec or a failed deletion is
// the error, and the code is what the command answered.
func (s *shellSession) Run(ctx context.Context, argv []string, streams shellStreams) (int, error) {
	// An earlier run whose box died left its pod behind: the next one removes it, and a
	// pod box cannot remove is reported rather than refused.
	s.sweep(ctx)
	pod, err := s.Pods.Create(ctx, s.Plan.pod())
	if err != nil {
		return 1, fmt.Errorf("create the shell pod in %s: %w", s.Plan.Namespace, err)
	}
	restore := func() {}
	// One way out: the terminal comes back before anything else, then the pod goes, on a
	// context of its own because a signal has cancelled this run's.
	defer func() {
		restore()
		s.remove(ctx, pod.Name)
	}()
	if err := s.running(ctx, pod.Name); err != nil {
		return 1, err
	}
	// Only the command sees a raw terminal: what box printed to start the pod is written
	// before it, and the deletion after it.
	if streams.TTY && s.Raw != nil {
		back, err := s.Raw()
		if err != nil {
			return 1, fmt.Errorf("put the terminal in raw mode: %w", err)
		}
		restore = back
	}
	return s.Exec(ctx, s.Plan.Namespace, pod.Name, argv, streams)
}

// sweep removes the shell pods an earlier run left behind: the label selects them, the
// annotation says how old they are.
func (s *shellSession) sweep(ctx context.Context) {
	list, err := s.Pods.List(ctx, s.Plan.Namespace, shellRoleLabel+"="+shellRole)
	if err != nil {
		s.report().Warn("could not look for shell pods an earlier run left: " + err.Error())
		return
	}
	for _, pod := range shellOrphans(list.Items, s.now(), shellOrphanAge) {
		if err := s.Pods.Delete(ctx, pod.Namespace, pod.Name); err != nil {
			s.report().Warn("the shell pod " + pod.Name + " is still there: " + err.Error())
			continue
		}
		s.report().Note("deleted " + pod.Name + ", a shell pod an earlier run left behind")
	}
}

// running waits for the pod to hold a container the exec can enter. It is a wait like every
// other: one step that says what it is doing, and the pod's own reason in the log while it
// does.
func (s *shellSession) running(ctx context.Context, name string) error {
	var mu sync.Mutex
	reason := "the pod has not been scheduled"
	note := func(text string) {
		mu.Lock()
		reason = text
		mu.Unlock()
	}
	handle := s.report().Start(say.Op{
		Label:  "starting the toolbox pod",
		Name:   shellName,
		Budget: shellStartWait,
		Source: func() string {
			mu.Lock()
			defer mu.Unlock()
			return reason
		},
	})
	waited, err := wait.Until(ctx, shellStartWait, shellPoll, func(ctx context.Context) (bool, error) {
		pod, err := s.Pods.Get(ctx, s.Plan.Namespace, name)
		if err != nil {
			return false, fmt.Errorf("read the shell pod %s: %w", name, err)
		}
		if pod.Status.Phase == corev1.PodRunning {
			return true, nil
		}
		note(shellNotRunning(pod))
		switch pod.Status.Phase {
		case corev1.PodFailed, corev1.PodSucceeded:
			// Nothing will change a pod that has ended.
			return false, fmt.Errorf("the shell pod %s ended: %s", name, strings.ToLower(string(pod.Status.Phase)))
		}
		return false, nil
	})
	if err != nil {
		handle.Failed(err)
		return err
	}
	if !waited.Done {
		mu.Lock()
		got := reason
		mu.Unlock()
		err := fmt.Errorf("the shell pod %s did not start within %s: %s", name, shellStartWait, got)
		handle.Failed(err)
		return err
	}
	handle.Done("")
	return nil
}

// shellNotRunning is the one clause a pod that is not up yet says: the container's waiting
// reason names an image it cannot pull or a mount it cannot make.
func shellNotRunning(pod *corev1.Pod) string {
	for _, status := range pod.Status.ContainerStatuses {
		if status.Name != shellContainer {
			continue
		}
		if waiting := status.State.Waiting; waiting != nil {
			detail := "the toolbox container is waiting: " + waiting.Reason
			if waiting.Message != "" {
				detail += " (" + waiting.Message + ")"
			}
			return detail
		}
		if terminated := status.State.Terminated; terminated != nil {
			return "the toolbox container ended: " + terminated.Reason
		}
	}
	if pod.Status.Phase == "" {
		return "the pod has no status yet"
	}
	return "the pod is " + strings.ToLower(string(pod.Status.Phase))
}

// remove deletes the pod on a context of its own: a run that was cancelled must still take
// its pod with it.
func (s *shellSession) remove(ctx context.Context, name string) {
	cleanup, cancel := context.WithTimeout(context.WithoutCancel(ctx), shellDeleteWait)
	defer cancel()
	if err := s.Pods.Delete(cleanup, s.Plan.Namespace, name); err != nil {
		s.report().Warn("the shell pod " + name + " is still there: " + err.Error())
	}
}

// shellOrphans is the shell pods older than age, in name order: the annotation box writes,
// else the API server's creation time for a pod box did not make.
func shellOrphans(pods []corev1.Pod, now time.Time, age time.Duration) []corev1.Pod {
	var old []corev1.Pod
	for _, pod := range pods {
		if now.Sub(shellCreatedAt(pod)) <= age {
			continue
		}
		old = append(old, pod)
	}
	sort.Slice(old, func(i, j int) bool { return old[i].Name < old[j].Name })
	return old
}

// shellCreatedAt is when a pod was made, as box records it.
func shellCreatedAt(pod corev1.Pod) time.Time {
	if raw := pod.Annotations[shellCreatedAnnotation]; raw != "" {
		if at, err := time.Parse(time.RFC3339, raw); err == nil {
			return at
		}
	}
	return pod.CreationTimestamp.Time
}

// shellValue is one value of a deployed values document, as helm stores it.
func shellValue(values map[string]any, path ...string) (any, bool) {
	var node any = values
	for _, key := range path {
		m, ok := node.(map[string]any)
		if !ok {
			return nil, false
		}
		node, ok = m[key]
		if !ok {
			return nil, false
		}
	}
	return node, true
}

// shellString is one string value; "" when it is absent or another kind.
func shellString(values map[string]any, path ...string) string {
	raw, _ := shellValue(values, path...)
	s, _ := raw.(string)
	return s
}

// shellBool is one boolean value.
func shellBool(values map[string]any, path ...string) (bool, bool) {
	raw, ok := shellValue(values, path...)
	if !ok {
		return false, false
	}
	b, ok := raw.(bool)
	return b, ok
}

// resourceQuantity is one of the pod's sizes as the API takes it.
func resourceQuantity(s string) resource.Quantity { return resource.MustParse(s) }

// rawTerminal puts box's terminal in raw mode and answers what puts it back: every key
// reaches the shell, so Ctrl-C and Ctrl-Z are the shell's own, and the restore runs on every
// way out of a session.
func rawTerminal(f *os.File) func() (func(), error) {
	return func() (func(), error) {
		state, err := term.MakeRaw(int(f.Fd()))
		if err != nil {
			return nil, err
		}
		return func() { _ = term.Restore(int(f.Fd()), state) }, nil
	}
}

// sizeQueue is the terminal sizes one exec carries: the size before the first key, then one
// per SIGWINCH, and nil once the session ends, which is how remotecommand stops asking.
type sizeQueue struct {
	sizes chan remotecommand.TerminalSize
	done  chan struct{}
}

// Next is the exec's only way to ask for a size; a nil answer ends the resizes.
func (q *sizeQueue) Next() *remotecommand.TerminalSize {
	select {
	case size := <-q.sizes:
		return &size
	case <-q.done:
		return nil
	}
}

// watchSize reports the terminal's size to an exec until the session's context ends. A
// resize reaches the shell as SIGWINCH on box's side, and the new size goes down the same
// stream the keys do.
func watchSize(f *os.File, ctx context.Context) *sizeQueue {
	q := &sizeQueue{sizes: make(chan remotecommand.TerminalSize, 1), done: make(chan struct{})}
	resized := make(chan os.Signal, 1)
	signal.Notify(resized, syscall.SIGWINCH)
	go func() {
		defer signal.Stop(resized)
		q.send(f)
		for {
			select {
			case <-ctx.Done():
				close(q.done)
				return
			case <-resized:
				q.send(f)
			}
		}
	}()
	return q
}

// send reports the terminal's size, dropping it when the exec is not asking: a resize older
// than the current one is no loss.
func (q *sizeQueue) send(f *os.File) {
	width, height, err := term.GetSize(int(f.Fd()))
	if err != nil || width <= 0 || height <= 0 {
		return
	}
	select {
	case q.sizes <- remotecommand.TerminalSize{Width: uint16(width), Height: uint16(height)}:
	default:
	}
}
