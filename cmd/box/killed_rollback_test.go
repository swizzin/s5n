package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/kubernetes/fake"

	"github.com/swizzin/s5n/internal/snapshot"
	"github.com/swizzin/s5n/internal/update"
)

func TestApplyFinishesAKilledRollback(t *testing.T) {
	b := newApplyBox(t)
	if err := b.apply(t, "apps: {plex: {enabled: true}}\n"); err != nil {
		t.Fatalf("install: %v\n%s", err, b.out)
	}

	root := filepath.Join(filepath.Dir(*b.flags.grantPath), "config")
	db := filepath.Join(root, "plex", "plex.db")
	at := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	dest, err := snapshot.Dir(root, "0.8.0", "0.9.0", at, "plex")
	if err != nil {
		t.Fatal(err)
	}
	repo, moved, _ := strings.Cut(b.plexImage(t), ":")
	tag, digest, _ := strings.Cut(moved, "@")
	if _, err := snapshot.Take(filepath.Join(root, "plex"), []string{"plex.db"}, dest, snapshot.Images{
		Ran:     snapshot.ImageRef{Repository: repo, Tag: "1.0.0", Digest: holdDigestA},
		MovedTo: snapshot.ImageRef{Repository: repo, Tag: tag, Digest: digest},
	}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(db, []byte("half"), 0o600); err != nil {
		t.Fatal(err)
	}
	const path = "/apis/apps/v1/namespaces/testbox/statefulsets/plex"
	b.api.mu.Lock()
	set := b.api.objects[path]
	set["spec"].(object)["replicas"] = 0
	set["metadata"].(object)["labels"] = object{"app.kubernetes.io/instance": "s5n", "app.kubernetes.io/name": "plex"}
	set["metadata"].(object)["annotations"] = object{"box.s5n/restoring": "1 " + snapshot.StepName(dest) + " rollback"}
	b.api.put(path, set)
	b.api.mu.Unlock()

	if err := b.apply(t, "apps: {plex: {enabled: true}}\n"); err == nil || !strings.Contains(err.Error(), "plex's rollback may still be running") {
		t.Fatalf("apply beside a rollback = %v, want a refusal", err)
	}
	if got, _ := os.ReadFile(db); string(got) != "half" {
		t.Fatalf("the refused apply wrote the settings: %q", got)
	}

	noLockWait(t)
	lock, _, _, err := takeCommandLock(t.Context(), "apply", []string{"--grant", *b.flags.grantPath})
	if err != nil {
		t.Fatal(err)
	}
	heldLock = lock
	t.Cleanup(func() { heldLock.Close(); heldLock = nil })
	if err := b.apply(t, "apps: {plex: {enabled: true}}\n"); err != nil {
		t.Fatalf("box apply: %v\n%s", err, b.out)
	}
	if got, err := os.ReadFile(db); err != nil || string(got) != "library" {
		t.Errorf("plex.db = %q, %v, want the copy's", got, err)
	}
	if got := b.plexImage(t); got != repo+":1.0.0@"+holdDigestA {
		t.Errorf("plex runs %s, want the image it ran before", got)
	}
	if !strings.Contains(b.out.String(), "settings restored to finish the rollback") {
		t.Errorf("apply did not say what it finished:\n%s", b.out)
	}
	b.api.mu.Lock()
	defer b.api.mu.Unlock()
	if got := b.api.objects[path]["spec"].(object)["replicas"]; got != 1.0 && got != 1 {
		t.Errorf("replicas = %v, want plex started", got)
	}
}

func TestPresetRefusesWhileARollbackIsUnfinished(t *testing.T) {
	stopped := int32(0)
	set := &appsv1.StatefulSet{
		ObjectMeta: metav1.ObjectMeta{
			Name: "qbittorrent", Namespace: "testbox", Generation: 9,
			Labels:      map[string]string{"app.kubernetes.io/instance": "s5n", "app.kubernetes.io/name": "qbittorrent"},
			Annotations: map[string]string{"box.s5n/restoring": "9 0.8.0-0.9.0-20260102T030405Z rollback"},
		},
		Spec: appsv1.StatefulSetSpec{Replicas: &stopped, Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"s5n.io/app": "qbittorrent"}},
		}},
	}
	c := presetCluster{w: update.NewWorkloadsFor("testbox", "s5n", fake.NewClientset(set))}
	if _, err := c.Workload(t.Context(), "qbittorrent"); err == nil || !strings.Contains(err.Error(), "qbittorrent's rollback didn't finish") {
		t.Fatalf("preset beside an unfinished rollback = %v, want a refusal", err)
	}
	set.Annotations["box.s5n/restoring"] = "8 0.8.0-0.9.0-20260102T030405Z rollback"
	c.w = update.NewWorkloadsFor("testbox", "s5n", fake.NewClientset(set))
	if _, err := c.Workload(t.Context(), "qbittorrent"); err != nil {
		t.Fatalf("preset with a finished rollback = %v", err)
	}
}

func TestApplyNamesTheAppItLeavesStoppedWithoutTheLock(t *testing.T) {
	const same, edited = "apps: {plex: {enabled: true}}\n", "wiring: {timeoutSeconds: 301}\napps: {plex: {enabled: true}}\n"
	for name, tc := range map[string]struct {
		values string
		named  bool
	}{
		"nothing to change":     {values: same, named: true},
		"the apply starts plex": {values: edited},
	} {
		t.Run(name, func(t *testing.T) {
			b := newApplyBox(t)
			if err := b.apply(t, same); err != nil {
				t.Fatalf("install: %v\n%s", err, b.out)
			}
			const path = "/apis/apps/v1/namespaces/testbox/statefulsets/plex"
			b.api.mu.Lock()
			set := b.api.objects[path]
			set["spec"].(object)["replicas"] = 0
			set["metadata"].(object)["labels"] = object{"app.kubernetes.io/instance": "s5n", "app.kubernetes.io/name": "plex"}
			set["metadata"].(object)["annotations"] = object{"box.s5n/stopped-to-copy": "1", "box.s5n/stopped-by": "boot.1.1"}
			b.api.put(path, set)
			b.api.mu.Unlock()

			if err := b.apply(t, tc.values); err != nil {
				t.Fatalf("box apply: %v\n%s", err, b.out)
			}
			out := b.out.String()
			if named := strings.Contains(out, "stopped: the update didn't finish") && strings.Contains(out, "$ sudo box apply"); named != tc.named {
				t.Errorf("named = %v, want %v:\n%s", named, tc.named, out)
			}
			b.api.mu.Lock()
			defer b.api.mu.Unlock()
			replicas := b.api.objects[path]["spec"].(object)["replicas"]
			if stopped := replicas == 0.0 || replicas == 0; stopped != tc.named {
				t.Errorf("replicas = %v, and the row says stopped = %v", replicas, tc.named)
			}
		})
	}
}
