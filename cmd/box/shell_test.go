package main

import (
	"context"
	"errors"
	"io"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	kubexec "k8s.io/client-go/util/exec"

	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
)

// shellDigest is the toolbox digest a chart in these tests pins.
const shellDigest = "sha256:204ba3d2ee85f92c5a35e0d9b866b7fc2bc60ccb7f5f583b7f5ed8fe7a417e48"

// shellTestChart is a chart whose variants carry the toolbox: the only file a shell reads
// its image from.
func shellTestChart() release.Chart {
	return release.Chart{Version: "0.8.0", Variants: []byte(`toolbox:
  default:
    repository: ghcr.io/swizzin/toolbox
    tag: "1.0.0"
    digest: ` + shellDigest + "\n")}
}

// shellTestValues is a release's deployed values as Helm stores them -- JSON, so every
// number arrives as a float64 -- with two granted mounts and both torrent clients on.
func shellTestValues() map[string]any {
	return map[string]any{
		"global": map[string]any{"puid": float64(1001), "pgid": float64(1002)},
		"storage": map[string]any{
			"data":   map[string]any{"existingClaim": "seedbox-s5n-data"},
			"config": map[string]any{"existingClaim": "seedbox-s5n-config"},
			"mounts": map[string]any{
				"media":  map[string]any{"existingClaim": "seedbox-s5n-media"},
				"backup": map[string]any{"existingClaim": "seedbox-s5n-backup"},
			},
		},
		"apps": map[string]any{
			"qbittorrent":  map[string]any{"enabled": true, "port": float64(8080)},
			"rtorrent":     map[string]any{"enabled": true, "port": float64(5001)},
			"transmission": map[string]any{"enabled": false, "port": float64(9091)},
		},
	}
}

func shellTestPlan(t *testing.T) shellPlan {
	t.Helper()
	plan, err := shellPlanFor(shellTestChart(), shellTestValues(), "seedbox", time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC))
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	return plan
}

// A shell pod is admitted by Pod Security restricted and runs as the seedbox's own user:
// what it writes under /data is the box's, and nothing in it is root.
func TestTheShellPodIsRestricted(t *testing.T) {
	pod := shellTestPlan(t).pod()

	for key, want := range map[string]string{
		shellNameLabel:      shellName,
		shellInstance:       release.ReleaseName,
		kube.ManagedByLabel: kube.ManagedBy,
		shellRoleLabel:      shellRole,
	} {
		if got := pod.Labels[key]; got != want {
			t.Errorf("label %s = %q, want %q", key, got, want)
		}
	}
	if got := pod.Annotations[shellCreatedAnnotation]; got != "2026-12-06T12:00:00Z" {
		t.Errorf("the creation annotation is %q, want the plan's UTC second", got)
	}
	if pod.GenerateName != shellPrefix || pod.Namespace != "seedbox" {
		t.Errorf("pod %q in %q, want a generated %s name in the release's namespace", pod.GenerateName, pod.Namespace, shellPrefix)
	}

	// The pod's own security context: the seedbox's uid and gid, no root anywhere.
	sc := pod.Spec.SecurityContext
	if sc == nil {
		t.Fatal("the pod has no security context: restricted refuses it")
	}
	if *sc.RunAsUser != 1001 || *sc.RunAsGroup != 1002 || *sc.FSGroup != 1002 {
		t.Errorf("runAs/fsGroup = %d/%d/%d, want the release's 1001/1002/1002", *sc.RunAsUser, *sc.RunAsGroup, *sc.FSGroup)
	}
	if !*sc.RunAsNonRoot || sc.SeccompProfile == nil || sc.SeccompProfile.Type != corev1.SeccompProfileTypeRuntimeDefault {
		t.Errorf("the pod's security context is %+v: restricted needs a non-root user and the runtime's seccomp profile", sc)
	}
	if pod.Spec.AutomountServiceAccountToken == nil || *pod.Spec.AutomountServiceAccountToken {
		t.Error("the pod carries a service account token: a shell needs none")
	}
	if pod.Spec.HostNetwork || pod.Spec.HostPID || pod.Spec.HostIPC {
		t.Error("the pod shares a host namespace: restricted refuses it")
	}

	c := pod.Spec.Containers[0]
	if c.Name != shellContainer {
		t.Fatalf("container %q, want %q", c.Name, shellContainer)
	}
	if c.Image != "ghcr.io/swizzin/toolbox:1.0.0@"+shellDigest {
		t.Errorf("image = %q, want the chart's toolbox by tag and digest", c.Image)
	}
	if !reflect.DeepEqual(c.Args, []string{"sleep", "infinity"}) || len(c.Command) != 0 {
		t.Errorf("command and args = %v %v, want the image's own entrypoint over a sleep that outlives the session", c.Command, c.Args)
	}
	csc := c.SecurityContext
	if csc == nil || !*csc.ReadOnlyRootFilesystem || *csc.AllowPrivilegeEscalation || csc.RunAsNonRoot == nil || !*csc.RunAsNonRoot {
		t.Errorf("the container's security context is %+v: a shell needs a read-only root and no privilege escalation", csc)
	}
	if len(csc.Capabilities.Drop) != 1 || csc.Capabilities.Drop[0] != "ALL" {
		t.Errorf("capabilities dropped %v, want ALL", csc.Capabilities.Drop)
	}

	// Modest requests, no CPU limit.
	if _, ok := c.Resources.Limits[corev1.ResourceCPU]; ok {
		t.Error("the container has a CPU limit: an interactive command must not be throttled")
	}
	if _, ok := c.Resources.Requests[corev1.ResourceCPU]; !ok {
		t.Error("the container asks for no CPU")
	}
	if _, ok := c.Resources.Limits[corev1.ResourceMemory]; !ok {
		t.Error("the container has no memory limit: a runaway command would take the node's memory")
	}
}

// The pod reads the data contract and nothing else: the claim at /data, the granted mounts
// under it, an empty home and /tmp, and no config claim, Secret or hostPath.
func TestTheShellPodMountsTheDataContract(t *testing.T) {
	pod := shellTestPlan(t).pod()
	mounts := map[string]corev1.VolumeMount{}
	for _, m := range pod.Spec.Containers[0].VolumeMounts {
		mounts[m.MountPath] = m
	}
	wantMounts := map[string]string{"/data": "data", "/data/backup": "mount-backup", "/data/media": "mount-media", "/home/toolbox": "home", "/tmp": "tmp"}
	if len(mounts) != len(wantMounts) {
		t.Errorf("the pod mounts %v, want exactly %v", mounts, wantMounts)
	}
	for path, volume := range wantMounts {
		if got := mounts[path].Name; got != volume {
			t.Errorf("%s is the volume %q, want %q", path, got, volume)
		}
	}
	for _, path := range []string{"/data", "/data/backup", "/data/media"} {
		if got := mounts[path].MountPropagation; got == nil || *got != corev1.MountPropagationHostToContainer {
			t.Errorf("%s has mountPropagation %v, want HostToContainer: a disk mounted later must reach the shell", path, got)
		}
	}
	volumes := map[string]corev1.Volume{}
	for _, v := range pod.Spec.Volumes {
		volumes[v.Name] = v
	}
	for name, claim := range map[string]string{"data": "seedbox-s5n-data", "mount-backup": "seedbox-s5n-backup", "mount-media": "seedbox-s5n-media"} {
		volume, ok := volumes[name]
		if !ok || volume.PersistentVolumeClaim == nil || volume.PersistentVolumeClaim.ClaimName != claim {
			t.Errorf("volume %s is %+v, want the claim %s", name, volume, claim)
		}
	}
	if strings.Contains(strings.Join(volumeNames(pod), " "), "config") {
		t.Errorf("the pod mounts a config volume: %v", volumeNames(pod))
	}
	for _, v := range pod.Spec.Volumes {
		if v.HostPath != nil || v.Secret != nil || v.ConfigMap != nil {
			t.Errorf("volume %s is %+v: a shell reads the claim and nothing else", v.Name, v.VolumeSource)
		}
	}
}

// volumeNames is every volume's name, in the pod's order.
func volumeNames(pod *corev1.Pod) []string {
	names := make([]string, 0, len(pod.Spec.Volumes))
	for _, v := range pod.Spec.Volumes {
		names = append(names, v.Name)
	}
	return names
}

// The environment is the image's home and temp directory, plus rTorrent's RPC address only
// when the release runs rTorrent: nothing else in the image reads an address.
func TestTheShellGetsRtorrentOnlyWhenTheReleaseRunsIt(t *testing.T) {
	env := map[string]string{}
	for _, e := range shellTestPlan(t).Env {
		env[e.Name] = e.Value
	}
	if env["HOME"] != shellHome || env["TMPDIR"] != "/tmp" {
		t.Errorf("HOME and TMPDIR are %q and %q, want the empty directories the pod mounts", env["HOME"], env["TMPDIR"])
	}
	if got := env["RTORRENT_RPC_URL"]; got != "http://rtorrent:5001/RPC2" {
		t.Errorf("RTORRENT_RPC_URL = %q, want the release's RPC path", got)
	}

	values := shellTestValues()
	values["apps"].(map[string]any)["rtorrent"].(map[string]any)["enabled"] = false
	plan, err := shellPlanFor(shellTestChart(), values, "seedbox", time.Now())
	if err != nil {
		t.Fatalf("plan: %v", err)
	}
	for _, e := range plan.Env {
		if e.Name == "RTORRENT_RPC_URL" {
			t.Error("a box that runs no rTorrent hands the shell its address")
		}
	}
}

// A box with no release deployed is one line, before anything is read or created: there is
// nothing for a shell to attach to.
func TestAShellRefusesABoxWithNoRelease(t *testing.T) {
	err := shellNoRelease("seedbox")
	if err == nil || !strings.Contains(err.Error(), "no s5n release is deployed in seedbox") {
		t.Fatalf("the refusal is %v, want one line naming the missing release", err)
	}
}

// A chart without a toolbox the shell can pin is a refusal, not an empty image: the pod
// would be refused by the namespace's image policy after the person waited.
func TestAShellNeedsAToolboxTheChartPins(t *testing.T) {
	cases := []struct {
		name     string
		variants string
		want     string
	}{
		{"no toolbox", "qbittorrent:\n  default:\n    repository: ghcr.io/example/qbittorrent\n    tag: \"1\"\n    digest: " + shellDigest + "\n", "carries no toolbox image"},
		{"no digest", "toolbox:\n  default:\n    repository: ghcr.io/swizzin/toolbox\n    tag: \"1.0.0\"\n", "has no digest"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			chart := release.Chart{Version: "0.7.3", Variants: []byte(tc.variants)}
			_, err := shellPlanFor(chart, shellTestValues(), "seedbox", time.Now())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("plan = %v, want a refusal naming %q", err, tc.want)
			}
		})
	}
	// A release that names no data claim has no /data to mount.
	values := shellTestValues()
	delete(values["storage"].(map[string]any), "data")
	if _, err := shellPlanFor(shellTestChart(), values, "seedbox", time.Now()); err == nil {
		t.Fatal("a release with no data claim made a plan: there is nothing to mount at /data")
	}
}

// A shell pod is deleted by age, not by whose run it was: what a killed box left is gone
// after twelve hours, and a session started a minute ago is left alone.
func TestTheOrphanSweepTakesOnlyWhatIsOlderThanTwelveHours(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	shell := func(name string, annotations map[string]string) corev1.Pod {
		return corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: annotations}}
	}
	old := map[string]string{shellCreatedAnnotation: now.Add(-13 * time.Hour).Format(time.RFC3339)}
	fresh := map[string]string{shellCreatedAnnotation: now.Add(-time.Minute).Format(time.RFC3339)}
	pods := []corev1.Pod{
		shell("box-shell-fresh", fresh),
		shell("box-shell-old-b", old),
		shell("box-shell-old-a", old),
		// A pod box did not annotate, whose age is the API server's.
		{ObjectMeta: metav1.ObjectMeta{Name: "box-shell-api", CreationTimestamp: metav1.NewTime(now.Add(-14 * time.Hour))}},
	}
	got := []string{}
	for _, pod := range shellOrphans(pods, now, shellOrphanAge) {
		got = append(got, pod.Name)
	}
	want := []string{"box-shell-api", "box-shell-old-a", "box-shell-old-b"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("the sweep takes %v, want %v", got, want)
	}
	// Exactly twelve hours old is not older than twelve hours.
	edge := []corev1.Pod{shell("box-shell-edge", map[string]string{shellCreatedAnnotation: now.Add(-12 * time.Hour).Format(time.RFC3339)})}
	if len(shellOrphans(edge, now, shellOrphanAge)) != 0 {
		t.Error("a pod exactly twelve hours old was swept")
	}
}

// fakeShellPods is one namespace's pods without a cluster: the created pod is held by its
// generated name, and the fake answers as a node that starts it at once.
type fakeShellPods struct {
	pods    []corev1.Pod
	created *corev1.Pod
	deleted []string
	listErr error
}

func (f *fakeShellPods) Create(_ context.Context, pod *corev1.Pod) (*corev1.Pod, error) {
	out := pod.DeepCopy()
	if out.Name == "" {
		out.Name = shellPrefix + "abcde"
	}
	f.created = out
	f.pods = append(f.pods, *out)
	running := out.DeepCopy()
	running.Status.Phase = corev1.PodRunning
	return running, nil
}

func (f *fakeShellPods) Get(_ context.Context, _, name string) (*corev1.Pod, error) {
	for i := range f.pods {
		if f.pods[i].Name == name {
			out := f.pods[i].DeepCopy()
			out.Status.Phase = corev1.PodRunning
			return out, nil
		}
	}
	return nil, errors.New("not found")
}

func (f *fakeShellPods) Delete(_ context.Context, _, name string) error {
	f.deleted = append(f.deleted, name)
	return nil
}

func (f *fakeShellPods) List(context.Context, string, string) (*corev1.PodList, error) {
	if f.listErr != nil {
		return nil, f.listErr
	}
	return &corev1.PodList{Items: f.pods}, nil
}

func shellTestSession(pods *fakeShellPods, exec shellExec) *shellSession {
	return &shellSession{
		Pods: pods,
		Exec: exec,
		Plan: shellPlan{Namespace: "seedbox", DataClaim: "seedbox-s5n-data", UID: 1001, GID: 1002},
		Say:  &say.Plain{W: io.Discard},
		Now:  time.Now,
	}
}

// `box shell -- <cmd>` answers with the command's own exit code, and leaves no pod behind.
func TestTheShellAnswersWithItsCommandsExitCode(t *testing.T) {
	pods := &fakeShellPods{}
	var ran []string
	session := shellTestSession(pods, func(_ context.Context, namespace, pod string, argv []string, _ shellStreams) (int, error) {
		if namespace != "seedbox" || pod != shellPrefix+"abcde" {
			t.Errorf("exec ran in %s/%s, want the pod the session created", namespace, pod)
		}
		ran = argv
		return 42, nil
	})
	code, err := session.Run(context.Background(), []string{"mkbrr", "version"}, shellStreams{Out: io.Discard, Err: io.Discard})
	if err != nil {
		t.Fatalf("run: %v", err)
	}
	if code != 42 {
		t.Errorf("exit code %d, want the command's 42", code)
	}
	if !reflect.DeepEqual(ran, []string{"mkbrr", "version"}) {
		t.Errorf("exec ran %v, want the command as given", ran)
	}
	if !reflect.DeepEqual(pods.deleted, []string{shellPrefix + "abcde"}) {
		t.Errorf("deleted %v, want the one pod the session made", pods.deleted)
	}
}

// The terminal comes back on every way out, including a command that failed: an interactive
// session that leaves the person in raw mode leaves their ssh terminal unusable.
func TestTheTerminalComesBackWhenTheCommandFails(t *testing.T) {
	pods := &fakeShellPods{}
	restored := 0
	session := shellTestSession(pods, func(context.Context, string, string, []string, shellStreams) (int, error) {
		return 1, errors.New("the connection to the API server dropped")
	})
	session.Raw = func() (func(), error) {
		return func() { restored++ }, nil
	}
	if _, err := session.Run(context.Background(), nil, shellStreams{In: strings.NewReader(""), TTY: true}); err == nil {
		t.Fatal("a dropped connection answered with no error")
	}
	if restored != 1 {
		t.Errorf("the terminal was put back %d times, want once", restored)
	}
	if len(pods.deleted) != 1 {
		t.Errorf("deleted %v: the pod must go whether the command succeeded or not", pods.deleted)
	}
}

// A terminal that cannot be made raw refuses before anything is created, so no pod waits
// for a session that never started.
func TestAShellThatCannotTakeTheTerminalCreatesNoPod(t *testing.T) {
	pods := &fakeShellPods{}
	session := shellTestSession(pods, func(context.Context, string, string, []string, shellStreams) (int, error) {
		t.Error("exec ran without a terminal")
		return 0, nil
	})
	session.Raw = func() (func(), error) { return nil, errors.New("not a terminal") }
	if _, err := session.Run(context.Background(), nil, shellStreams{TTY: true}); err == nil {
		t.Fatal("a terminal that cannot be made raw answered with no error")
	}
	if len(pods.deleted) != 1 || pods.deleted[0] != shellPrefix+"abcde" {
		t.Errorf("deleted %v, want the created pod: it must not outlive the refusal", pods.deleted)
	}
}

// An exec's error is the command's own exit status, not a failure of box: a script that
// runs `box shell -- test -e f` must see 1 from test, not from box.
func TestAnExecErrorCarriesTheCommandsExitStatus(t *testing.T) {
	cases := []struct {
		name    string
		err     error
		want    int
		wantErr bool
	}{
		{"a command that answered 3", kubexec.CodeExitError{Err: errors.New("exit status 3"), Code: 3}, 3, false},
		{"a command that answered 0", nil, 0, false},
		{"a connection box never made", errors.New("unable to upgrade connection"), 1, true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			code, err := shellExit(tc.err)
			if code != tc.want || (err != nil) != tc.wantErr {
				t.Fatalf("shellExit = %d, %v; want %d, error=%v", code, err, tc.want, tc.wantErr)
			}
		})
	}
}

// A pod that never starts says why, and says it plain: the container's waiting reason is
// the one thing a person can act on.
func TestAPodThatIsNotRunningSaysWhy(t *testing.T) {
	pod := &corev1.Pod{
		Status: corev1.PodStatus{
			Phase: corev1.PodPending,
			ContainerStatuses: []corev1.ContainerStatus{{
				Name:  shellContainer,
				State: corev1.ContainerState{Waiting: &corev1.ContainerStateWaiting{Reason: "ImagePullBackOff", Message: "Back-off pulling image"}},
			}},
		},
	}
	got := shellNotRunning(pod)
	if !strings.Contains(got, "ImagePullBackOff") || !strings.Contains(got, "Back-off pulling image") {
		t.Errorf("the pod's reason is %q, want the image pull's own words", got)
	}
}

// A shell an earlier run left behind is reported, not fatal: a person still gets their
// session, and the pod is named so it can be looked at.
func TestAnUnreadableOrphanListStillRunsTheShell(t *testing.T) {
	pods := &fakeShellPods{listErr: errors.New("forbidden")}
	session := shellTestSession(pods, func(context.Context, string, string, []string, shellStreams) (int, error) {
		return 0, nil
	})
	if code, err := session.Run(context.Background(), []string{"true"}, shellStreams{Out: io.Discard}); err != nil || code != 0 {
		t.Fatalf("run = %d, %v; a cleanup that could not look must not stop the shell", code, err)
	}
}

// `box status` is where a shell someone left open is found: one line each, and no problem
// counted for it.
func TestBoxStatusListsAnOpenShell(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	facts := statusFacts{Name: release.ReleaseName, BoxVersion: "0.8.0", Now: now, Guard: true, GuardSet: true,
		Shells: []shellRunning{{Name: "box-shell-abcde", Since: now.Add(-3 * time.Minute)}}}
	var out strings.Builder
	statusScreen(facts, &say.Plain{W: &out})
	if !strings.Contains(out.String(), "box-shell-abcde") || !strings.Contains(out.String(), "shell pod, up 3m") {
		t.Errorf("the apps block does not name the open shell:\n%s", out.String())
	}
	if got := statusCode(facts); got != 0 {
		t.Errorf("status exit code %d, want 0: an open shell is not a problem", got)
	}
}

// The status read lists only shells that are still there: a pod that ended is not one.
func TestBoxStatusReadsOnlyLiveShellPods(t *testing.T) {
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	shell := func(name string, phase corev1.PodPhase) *corev1.Pod {
		return &corev1.Pod{
			ObjectMeta: metav1.ObjectMeta{
				Name: name, Namespace: "seedbox",
				Labels:      map[string]string{shellRoleLabel: shellRole},
				Annotations: map[string]string{shellCreatedAnnotation: now.Add(-time.Minute).Format(time.RFC3339)},
			},
			Status: corev1.PodStatus{Phase: phase},
		}
	}
	cs := k8sfake.NewClientset(
		shell("box-shell-live", corev1.PodRunning),
		shell("box-shell-gone", corev1.PodSucceeded),
		&corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: "sonarr-0", Namespace: "seedbox"}},
	)
	got := readShells(context.Background(), cs, "seedbox")
	if len(got) != 1 || got[0].Name != "box-shell-live" {
		t.Fatalf("readShells = %v, want the one pod that is still running", got)
	}
	if !got[0].Since.Equal(now.Add(-time.Minute)) {
		t.Errorf("the shell's age is read from %v, want box's annotation", got[0].Since)
	}
}
