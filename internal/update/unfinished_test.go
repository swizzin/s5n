package update

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/snapshot"
)

type killedRollback struct {
	root    string
	step    string
	grant   string
	values  string
	cluster *Workloads
	cs      *k8sfake.Clientset
}

var (
	ranImage   = snapshot.ImageRef{Repository: sonarrRepo, Tag: "5.0.0", Digest: digestA}
	movedImage = snapshot.ImageRef{Repository: sonarrRepo, Tag: "5.1.0", Digest: digestB}
)

func newKilledRollback(t *testing.T, by string, instances ...string) *killedRollback {
	t.Helper()
	ctx := context.Background()
	k := &killedRollback{root: t.TempDir()}
	dir := t.TempDir()
	k.grant, k.values = filepath.Join(dir, "grant.yaml"), filepath.Join(dir, "values.yaml")
	grant, err := os.ReadFile("testdata/grant.yaml")
	if err != nil {
		t.Fatal(err)
	}
	values, err := os.ReadFile("testdata/values.yaml")
	if err != nil {
		t.Fatal(err)
	}
	k.write(t, k.grant, string(bytes.Replace(grant, []byte("/srv/s5n/config"), []byte(k.root), 1)))
	k.write(t, k.values, string(values))

	k.cs = k8sfake.NewClientset()
	scaleReactor(t, k.cs)
	k.cluster = NewWorkloadsFor("testbox", "s5n", k.cs)
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	globs := []string{"sonarr.db", "sonarr.db-wal", "config.xml"}
	for _, name := range instances {
		if _, err := k.cs.AppsV1().StatefulSets("testbox").Create(ctx, appSet(name, "sonarr", 1, movedImage.String()), metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		k.settings(t, name, "old", "old")
		dest, err := snapshot.Dir(k.root, "0.4.0", "0.5.0", at, name)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := snapshot.Take(filepath.Join(k.root, name), globs, dest, snapshot.Images{Ran: ranImage, MovedTo: movedImage}); err != nil {
			t.Fatal(err)
		}
		k.step = snapshot.StepName(dest)
	}
	if err := k.cluster.StopToCopy(ctx, "sonarr"); err != nil {
		t.Fatal(err)
	}
	if err := k.cluster.MarkRestoring(ctx, "sonarr", k.step, by); err != nil {
		t.Fatal(err)
	}
	for _, name := range instances {
		k.settings(t, name, "old", "new")
		k.write(t, filepath.Join(k.root, name, "sonarr.db-wal"), "new")
	}
	return k
}

func (k *killedRollback) write(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (k *killedRollback) settings(t *testing.T, instance, db, config string) {
	t.Helper()
	dir := filepath.Join(k.root, instance)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	k.write(t, filepath.Join(dir, "sonarr.db"), db)
	k.write(t, filepath.Join(dir, "config.xml"), config)
}

func (k *killedRollback) assertOld(t *testing.T, instance string) {
	t.Helper()
	dir := filepath.Join(k.root, instance)
	for _, name := range []string{"sonarr.db", "config.xml"} {
		if got, err := os.ReadFile(filepath.Join(dir, name)); err != nil || string(got) != "old" {
			t.Errorf("%s/%s = %q, %v, want the copy's", instance, name, got, err)
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "sonarr.db-wal")); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("%s kept the new image's sonarr.db-wal: %v", instance, err)
	}
}

func (k *killedRollback) unfinished(t *testing.T) []Unfinished {
	t.Helper()
	got, err := k.cluster.Unfinished(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func (k *killedRollback) finish(t *testing.T) error {
	t.Helper()
	got := k.unfinished(t)
	if len(got) != 1 {
		t.Fatalf("Unfinished = %+v, want one app", got)
	}
	r := &Rollback{Holds: FileHolds{}, SettleWait: time.Second, Poll: time.Millisecond}
	return r.Finish(context.Background(), k.cluster, release.Options{GrantPath: k.grant, ValuesPath: k.values}, got[0])
}

func (k *killedRollback) replicas(t *testing.T, name string) int32 {
	t.Helper()
	set, err := k.cs.AppsV1().StatefulSets("testbox").Get(context.Background(), name, metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	return *set.Spec.Replicas
}

func TestAKilledRollbackIsFinishedFromItsOwnCopy(t *testing.T) {
	for _, by := range []string{snapshot.ByRollback, snapshot.ByUpdate} {
		t.Run(by, func(t *testing.T) {
			k := newKilledRollback(t, by, "sonarr", "sonarr-4k")
			want := []Unfinished{{App: "sonarr", Step: k.step, By: by, Instances: []string{"sonarr", "sonarr-4k"}}}
			if got := k.unfinished(t); !reflect.DeepEqual(got, want) {
				t.Fatalf("Unfinished = %+v, want %+v", got, want)
			}
			for range 2 {
				if err := k.finish(t); err != nil {
					t.Fatal(err)
				}
				k.assertOld(t, "sonarr")
				k.assertOld(t, "sonarr-4k")
			}
			holds, err := snapshot.LoadHolds(k.root)
			if err != nil || len(holds) != 1 {
				t.Fatalf("holds = %+v, %v, want sonarr's", holds, err)
			}
			if h := holds[0]; h.App != "sonarr" || h.At != ranImage || h.Avoiding != movedImage || h.Snapshot != k.step || h.By != by {
				t.Errorf("hold = %+v", h)
			}
			if started, err := k.cluster.StartStopped(context.Background()); err != nil || len(started) != 0 {
				t.Errorf("StartStopped = %v, %v, want nothing before the apply", started, err)
			}
			if err := k.cluster.Scale(context.Background(), "sonarr", 1); err != nil {
				t.Fatal(err)
			}
			if got := k.unfinished(t); len(got) != 0 {
				t.Errorf("Unfinished = %+v once the app is started", got)
			}
		})
	}
}

func TestAKilledRollbackWithPinEndsInAPin(t *testing.T) {
	k := newKilledRollback(t, byPin, "sonarr")
	if err := k.finish(t); err != nil {
		t.Fatal(err)
	}
	k.assertOld(t, "sonarr")
	values, err := os.ReadFile(k.values)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(values), digestA) || !strings.Contains(string(values), "5.0.0") {
		t.Errorf("values do not pin the old image:\n%s", values)
	}
	if holds, err := snapshot.LoadHolds(k.root); err != nil || len(holds) != 0 {
		t.Errorf("holds = %+v, %v, want none beside a pin", holds, err)
	}
}

func TestAKilledRollbackWithADamagedCopyStaysStopped(t *testing.T) {
	k := newKilledRollback(t, snapshot.ByRollback, "sonarr")
	k.write(t, filepath.Join(snapshot.Root(k.root), k.step, "sonarr", "sonarr.db"), "bad")
	if err := k.finish(t); err == nil {
		t.Fatal("finished from a damaged copy")
	}
	if started, err := k.cluster.StartStopped(context.Background()); err != nil || len(started) != 0 || k.replicas(t, "sonarr") != 0 {
		t.Errorf("StartStopped = %v, %v, want the app left stopped", started, err)
	}
	if got := k.unfinished(t); len(got) != 1 {
		t.Errorf("Unfinished = %+v, want it still there", got)
	}
}

func TestARollbackKilledBetweenItsMarksCoversEveryInstance(t *testing.T) {
	ctx := context.Background()
	k := newKilledRollback(t, snapshot.ByRollback, "sonarr", "sonarr-4k")
	set, err := k.cs.AppsV1().StatefulSets("testbox").Get(ctx, "sonarr-4k", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	delete(set.Annotations, restoringMark)
	set.Annotations[stoppedMark] = "1"
	if _, err := k.cs.AppsV1().StatefulSets("testbox").Update(ctx, set, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	if started, err := k.cluster.StartStopped(ctx); err != nil || len(started) != 0 {
		t.Fatalf("StartStopped = %v, %v, want sonarr-4k left for the rollback", started, err)
	}
	if err := k.finish(t); err != nil {
		t.Fatal(err)
	}
	k.assertOld(t, "sonarr")
	k.assertOld(t, "sonarr-4k")
}

func TestAnUnfinishedRollbackIsAProblem(t *testing.T) {
	ctx := context.Background()
	k := newKilledRollback(t, snapshot.ByRollback, "sonarr")
	ready, err := k.cluster.Readiness(ctx, time.Time{})
	if err != nil || ready["sonarr"].Ready || ready["sonarr"].Reason != "its rollback didn't finish" {
		t.Errorf("Readiness = %+v, %v", ready, err)
	}
	check := func(when string, restoring, updating bool) {
		t.Helper()
		got, err := k.cluster.Instances(ctx)
		if err != nil || len(got) != 1 || got[0].Restoring != restoring || got[0].Updating != updating {
			t.Errorf("%s: %+v, %v, want restoring %v and updating %v", when, got, err, restoring, updating)
		}
	}
	check("while box restores it", true, true)
	set, err := k.cs.AppsV1().StatefulSets("testbox").Get(ctx, "sonarr", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	set.Annotations[stoppedByMark] = "boot.1.1"
	if _, err := k.cs.AppsV1().StatefulSets("testbox").Update(ctx, set, metav1.UpdateOptions{}); err != nil {
		t.Fatal(err)
	}
	check("after box was killed", true, false)
}

func TestApplyDoesNotCopyAnAppItIsRestoring(t *testing.T) {
	h := newSnapshotHarness(t)
	h.cluster.running = map[string]Running{"qbittorrent": runningQBT()}
	h.cluster.running["sonarr"] = Running{Restoring: true, Images: map[string]snapshot.ImageRef{"sonarr": ranImage}}
	work, err := h.hook.Pending(context.Background(), h.plan(applyValues(nil)))
	if err != nil || len(work.Moves) != 0 {
		t.Errorf("moves = %+v, %v, want none", work.Moves, err)
	}
	h.cluster.running["sonarr"] = Running{Images: map[string]snapshot.ImageRef{"sonarr": ranImage}}
	if work, err = h.hook.Pending(context.Background(), h.plan(applyValues(nil))); err != nil || len(work.Moves) != 1 {
		t.Errorf("moves = %+v, %v, want sonarr's", work.Moves, err)
	}
}

func TestRollbackMarksTheAppBeforeItsSettingsChange(t *testing.T) {
	for pin, by := range map[bool]string{false: snapshot.ByRollback, true: byPin} {
		h := newRollbackHarness(t)
		if pin {
			values := filepath.Join(t.TempDir(), "values.yaml")
			data, err := os.ReadFile(h.values)
			if err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(values, data, 0o644); err != nil {
				t.Fatal(err)
			}
			h.values = values
		}
		if _, err := h.run(t, pin); err != nil {
			t.Fatal(err)
		}
		h.assertOrder(t, "scale sonarr=0", "gone sonarr", "restoring sonarr from "+rollbackStep+" by "+by, "restore sonarr")
	}
}

func TestRollbackStartsTheAppAgainWhenItCannotMarkIt(t *testing.T) {
	h := newRollbackHarness(t)
	h.cluster.markErr = errors.New("the API server did not answer")
	if _, err := h.run(t, false); err == nil {
		t.Fatal("rolled back without the mark")
	}
	if got := h.scales(); !slices.Equal(got, []string{"sonarr=0", "sonarr=1"}) || h.snaps.restores != 0 {
		t.Errorf("scales = %v, restores = %d", got, h.snaps.restores)
	}
}

func TestFinishLeavesAnInstanceTheKilledApplyStarted(t *testing.T) {
	for _, stoppedSince := range []bool{false, true} {
		ctx := context.Background()
		k := newKilledRollback(t, snapshot.ByRollback, "sonarr", "sonarr-4k")
		if err := k.finish(t); err != nil {
			t.Fatal(err)
		}
		want := int32(1)
		if err := k.cluster.scaleSet(ctx, "sonarr", 1); err != nil {
			t.Fatal(err)
		}
		k.settings(t, "sonarr", "written since", "written since")
		if stoppedSince {
			want = 0
			if err := k.cluster.scaleSet(ctx, "sonarr", 0); err != nil {
				t.Fatal(err)
			}
		}
		if err := k.finish(t); err != nil {
			t.Fatal(err)
		}
		if got, err := os.ReadFile(filepath.Join(k.root, "sonarr", "sonarr.db")); err != nil || string(got) != "written since" {
			t.Errorf("stopped since %v: sonarr.db = %q, %v, want what sonarr wrote after it started", stoppedSince, got, err)
		}
		if got := k.replicas(t, "sonarr"); got != want {
			t.Errorf("stopped since %v: sonarr has %d replicas, want %d", stoppedSince, got, want)
		}
		k.assertOld(t, "sonarr-4k")
	}
}
