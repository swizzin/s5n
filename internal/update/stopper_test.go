package update

import (
	"os/exec"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"
)

func TestStillRunningIsOneProcess(t *testing.T) {
	cmd := exec.Command("sleep", "60")
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	pid := strconv.Itoa(cmd.Process.Pid)
	id := processID(pid)
	if id == "" || !stillRunning(id) || !stillRunning(thisProcess()) {
		t.Fatalf("a running process %q reads as ended", id)
	}
	parts := strings.Split(id, ".")
	for name, other := range map[string]string{
		"another boot":     "0." + parts[1] + "." + parts[2],
		"a reused pid":     parts[0] + "." + parts[1] + ".1",
		"no id":            "",
		"a path for a pid": parts[0] + ".../self." + parts[2],
	} {
		if stillRunning(other) {
			t.Errorf("%s: %q reads as running", name, other)
		}
	}
	if err := cmd.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	_ = cmd.Wait()
	if stillRunning(id) {
		t.Error("a killed process reads as running")
	}
}

func TestInstancesTellsACopyFromAKilledRun(t *testing.T) {
	ctx := t.Context()
	cs := k8sfake.NewClientset(appSet("sonarr", "sonarr", 1, "x:1"))
	scaleReactor(t, cs)
	w := NewWorkloadsFor("testbox", "s5n", cs)
	check := func(when string, stopped, copying bool) {
		t.Helper()
		got, err := w.Instances(ctx)
		if err != nil || len(got) != 1 {
			t.Fatalf("Instances = %v, %v", got, err)
		}
		if got[0].StoppedToCopy != stopped || got[0].Updating != copying {
			t.Errorf("%s: stopped %v copying %v, want %v and %v", when, got[0].StoppedToCopy, got[0].Updating, stopped, copying)
		}
	}
	by := func(id string) {
		t.Helper()
		set, err := cs.AppsV1().StatefulSets("testbox").Get(ctx, "sonarr", metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		set.Annotations[stoppedByMark] = id
		if _, err := cs.AppsV1().StatefulSets("testbox").Update(ctx, set, metav1.UpdateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	if err := w.StopToCopy(ctx, "sonarr"); err != nil {
		t.Fatal(err)
	}
	check("during the copy", true, true)
	by("boot.1.1")
	check("after the run was killed", true, false)
	by("")
	check("stopped by an older box", true, false)
	if err := w.Scale(ctx, "sonarr", 1); err != nil {
		t.Fatal(err)
	}
	by(thisProcess())
	check("started again, before its pod is ready", false, true)
	pod := instancePod("sonarr", "sonarr", true, time.Now(), 0, time.Time{}, "")
	if _, err := cs.CoreV1().Pods("testbox").Create(ctx, pod, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	check("its new pod is ready", false, false)
	pod.Status.Conditions[0].Status = corev1.ConditionFalse
	if _, err := cs.CoreV1().Pods("testbox").Update(ctx, pod, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	check("its new pod isn't ready yet", false, true)
	by("boot.1.1")
	check("the update ended without a ready pod", false, false)

	// A run killed between its mark and its stop leaves the generation the next one marks (#557).
	set, err := cs.AppsV1().StatefulSets("testbox").Get(ctx, "sonarr", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if err := w.markStopped(ctx, set, strconv.FormatInt(set.Generation+1, 10)); err != nil {
		t.Fatal(err)
	}
	by("boot.1.1")
	if err := w.StopToCopy(ctx, "sonarr"); err != nil {
		t.Fatal(err)
	}
	check("a copy after a run killed before its stop", true, true)
}
