package release

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	authv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/kubernetes/fake"
	k8stesting "k8s.io/client-go/testing"

	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/seedbox"
)

var testVolumes = []seedbox.Volume{
	{Kind: "data", Path: "/srv/s5n/data", Claim: "testbox-s5n-data"},
	{Kind: "config", Path: "/srv/s5n/config", Claim: "testbox-s5n-config"},
}

func TestKubeStoragePlansAndWritesTheStaticVolume(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	s := NewStorageFor("testbox", cs)

	plan, err := s.Plan(ctx, "testbox", testVolumes)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if len(plan) != 4 {
		t.Fatalf("plan = %+v, want two PVs and two claims", plan)
	}
	for _, obj := range plan {
		if err := s.Apply(ctx, obj); err != nil {
			t.Fatalf("Apply %s %s: %v", obj.Kind, obj.Name, err)
		}
	}

	pv, err := cs.CoreV1().PersistentVolumes().Get(ctx, "testbox-s5n-data", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get PV: %v", err)
	}
	if pv.Spec.HostPath == nil || pv.Spec.HostPath.Path != "/srv/s5n/data" {
		t.Errorf("hostPath = %+v, want /srv/s5n/data", pv.Spec.HostPath)
	}
	if pv.Spec.HostPath != nil && (pv.Spec.HostPath.Type == nil || *pv.Spec.HostPath.Type != corev1.HostPathDirectory) {
		t.Errorf("hostPath type = %v, want Directory", pv.Spec.HostPath.Type)
	}
	if pv.Spec.PersistentVolumeReclaimPolicy != corev1.PersistentVolumeReclaimRetain {
		t.Errorf("reclaim = %q, want Retain", pv.Spec.PersistentVolumeReclaimPolicy)
	}
	if pv.Spec.StorageClassName != "" {
		t.Errorf("storageClassName = %q, want empty", pv.Spec.StorageClassName)
	}
	if len(pv.Spec.AccessModes) != 1 || pv.Spec.AccessModes[0] != corev1.ReadWriteMany {
		t.Errorf("accessModes = %v, want ReadWriteMany", pv.Spec.AccessModes)
	}
	if pv.Spec.ClaimRef == nil || pv.Spec.ClaimRef.Namespace != "testbox" || pv.Spec.ClaimRef.Name != "testbox-s5n-data" {
		t.Errorf("claimRef = %+v, want testbox/testbox-s5n-data", pv.Spec.ClaimRef)
	}
	if got := pv.Labels[kube.ManagedByLabel]; got != "box" {
		t.Errorf("label %s = %q, want box", kube.ManagedByLabel, got)
	}
	if pv.Spec.Capacity.Storage().String() != NominalCapacity {
		t.Errorf("capacity = %s, want the nominal %s", pv.Spec.Capacity.Storage(), NominalCapacity)
	}

	pvc, err := cs.CoreV1().PersistentVolumeClaims("testbox").Get(ctx, "testbox-s5n-data", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get PVC: %v", err)
	}
	if pvc.Spec.VolumeName != "testbox-s5n-data" {
		t.Errorf("volumeName = %q, want the PV's name", pvc.Spec.VolumeName)
	}
	if pvc.Spec.StorageClassName == nil || *pvc.Spec.StorageClassName != "" {
		t.Errorf("storageClassName = %v, want an explicit empty string", pvc.Spec.StorageClassName)
	}
	if pvc.Spec.Resources.Requests.Storage().String() != NominalCapacity {
		t.Errorf("request = %s, want the nominal %s", pvc.Spec.Resources.Requests.Storage(), NominalCapacity)
	}
	if got := pvc.Labels[kube.ManagedByLabel]; got != "box" {
		t.Errorf("label %s = %q, want box", kube.ManagedByLabel, got)
	}

	// A second Plan over what box just wrote is empty: a re-apply is no writes.
	again, err := s.Plan(ctx, "testbox", testVolumes)
	if err != nil {
		t.Fatalf("second Plan: %v", err)
	}
	if len(again) != 0 {
		t.Fatalf("second plan = %+v, want nothing to do", again)
	}
}

func TestKubeStorageRefusesAnotherPath(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	existing := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "testbox-s5n-data"},
		Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/srv/old/data", Type: ptr(corev1.HostPathDirectory)},
			},
			ClaimRef: &corev1.ObjectReference{Namespace: "testbox", Name: "testbox-s5n-data"},
		},
	}
	if _, err := cs.CoreV1().PersistentVolumes().Create(ctx, existing, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	_, err := NewStorageFor("testbox", cs).Plan(ctx, "testbox", testVolumes)
	if err == nil {
		t.Fatal("Plan accepted a PV that backs another path")
	}
	if !strings.Contains(err.Error(), "/srv/old/data") || !strings.Contains(err.Error(), "/srv/s5n/data") {
		t.Fatalf("error does not name both paths: %v", err)
	}
	claims, err := cs.CoreV1().PersistentVolumeClaims("testbox").List(ctx, metav1.ListOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if len(claims.Items) != 0 {
		t.Fatalf("a refused plan wrote %d claims", len(claims.Items))
	}
}

func TestKubeStorageRefusesAnotherClaim(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	existing := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "testbox-s5n-data"},
		Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/srv/s5n/data", Type: ptr(corev1.HostPathDirectory)},
			},
			ClaimRef: &corev1.ObjectReference{Namespace: "other", Name: "other-data"},
		},
	}
	if _, err := cs.CoreV1().PersistentVolumes().Create(ctx, existing, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	_, err := NewStorageFor("testbox", cs).Plan(ctx, "testbox", testVolumes)
	if err == nil {
		t.Fatal("Plan accepted a PV bound to another claim")
	}
	for _, want := range []string{"other/other-data", "testbox/testbox-s5n-data"} {
		if !strings.Contains(err.Error(), want) {
			t.Errorf("error does not name %q: %v", want, err)
		}
	}
}

func TestKubeStorageRefusesABoundClaim(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	claim := &corev1.PersistentVolumeClaim{
		ObjectMeta: metav1.ObjectMeta{Name: "testbox-s5n-data", Namespace: "testbox"},
		Spec:       corev1.PersistentVolumeClaimSpec{VolumeName: "someone-elses-pv"},
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims("testbox").Create(ctx, claim, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	_, err := NewStorageFor("testbox", cs).Plan(ctx, "testbox", testVolumes)
	if err == nil {
		t.Fatal("Plan accepted a claim bound to another volume")
	}
	if !strings.Contains(err.Error(), "someone-elses-pv") || !strings.Contains(err.Error(), "testbox-s5n-data") {
		t.Fatalf("error does not name both volumes: %v", err)
	}
}

// A granted mount that is a link points the kubelet somewhere root did not grant, so
// apply refuses it; the two roots keep their own semantics.
func TestCheckHostPathsRefusesALinkedMount(t *testing.T) {
	dir := t.TempDir()
	realDir := filepath.Join(dir, "real")
	if err := os.Mkdir(realDir, 0o700); err != nil {
		t.Fatal(err)
	}
	link := filepath.Join(dir, "link")
	if err := os.Symlink(realDir, link); err != nil {
		t.Fatal(err)
	}

	vols := []seedbox.Volume{{Kind: "mount-real", Path: realDir, Claim: "testbox-s5n-mount-real", Mount: "real"}}
	if err := checkHostPaths(vols); err != nil {
		t.Fatalf("checkHostPaths on a real directory: %v", err)
	}

	vols = []seedbox.Volume{{Kind: "mount-link", Path: link, Claim: "testbox-s5n-mount-link", Mount: "link"}}
	err := checkHostPaths(vols)
	if err == nil || !strings.Contains(err.Error(), "is a symlink") || !strings.Contains(err.Error(), "storage.mounts.link.path") {
		t.Fatalf("error = %v, want a refusal naming the grant's key", err)
	}
}

// A mount the grant drops is found by the name box derives and the label box writes,
// and Remove deletes its claim and its volume; the claim and volume of a grant that
// still names it are not candidates.
func TestKubeStoragePlansAndRemovesADroppedMount(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	keep := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "testbox-s5n-mount-keep", Labels: map[string]string{kube.ManagedByLabel: "box"}},
		Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/mnt/keep", Type: ptr(corev1.HostPathDirectory)},
			},
			ClaimRef: &corev1.ObjectReference{Namespace: "testbox", Name: "testbox-s5n-mount-keep"},
		},
	}
	drop := &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "testbox-s5n-mount-drop", Labels: map[string]string{kube.ManagedByLabel: "box"}},
		Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/mnt/drop", Type: ptr(corev1.HostPathDirectory)},
			},
			ClaimRef: &corev1.ObjectReference{Namespace: "testbox", Name: "testbox-s5n-mount-drop"},
		},
	}
	for _, pv := range []*corev1.PersistentVolume{keep, drop} {
		if _, err := cs.CoreV1().PersistentVolumes().Create(ctx, pv, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
		if _, err := cs.CoreV1().PersistentVolumeClaims("testbox").Create(ctx, &corev1.PersistentVolumeClaim{
			ObjectMeta: metav1.ObjectMeta{Name: pv.Name, Namespace: "testbox", Labels: map[string]string{kube.ManagedByLabel: "box"}},
		}, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}

	s := NewStorageFor("testbox", cs)
	vols := append(testVolumes, seedbox.Volume{Kind: "mount-keep", Path: "/mnt/keep", Claim: "testbox-s5n-mount-keep", Mount: "keep"})
	removals, err := s.PlanRemovals(ctx, "testbox", vols)
	if err != nil {
		t.Fatalf("PlanRemovals: %v", err)
	}
	if len(removals) != 1 || removals[0].Mount != "drop" || removals[0].Path != "/mnt/drop" {
		t.Fatalf("removals = %+v, want the dropped mount only, with its host path", removals)
	}
	if err := s.Remove(ctx, removals[0]); err != nil {
		t.Fatalf("Remove: %v", err)
	}
	if _, err := cs.CoreV1().PersistentVolumeClaims("testbox").Get(ctx, "testbox-s5n-mount-drop", metav1.GetOptions{}); err == nil {
		t.Error("the dropped mount's claim is still there")
	}
	if _, err := cs.CoreV1().PersistentVolumes().Get(ctx, "testbox-s5n-mount-drop", metav1.GetOptions{}); err == nil {
		t.Error("the dropped mount's volume is still there")
	}
	if _, err := cs.CoreV1().PersistentVolumes().Get(ctx, "testbox-s5n-mount-keep", metav1.GetOptions{}); err != nil {
		t.Errorf("the granted mount's volume went: %v", err)
	}
}

// Only box's label and this box's own name make a candidate: a hand-made claim under a
// mounts-like name, and another box's, are left alone.
func TestKubeStorageLeavesAVolumeItDidNotWrite(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	for _, pv := range []*corev1.PersistentVolume{
		{ObjectMeta: metav1.ObjectMeta{Name: "testbox-s5n-mount-handmade"}},
		{ObjectMeta: metav1.ObjectMeta{Name: "other-s5n-mount-theirs", Labels: map[string]string{kube.ManagedByLabel: "box"}}},
	} {
		if _, err := cs.CoreV1().PersistentVolumes().Create(ctx, pv, metav1.CreateOptions{}); err != nil {
			t.Fatal(err)
		}
	}
	removals, err := NewStorageFor("testbox", cs).PlanRemovals(ctx, "testbox", testVolumes)
	if err != nil {
		t.Fatalf("PlanRemovals: %v", err)
	}
	if len(removals) != 0 {
		t.Fatalf("removals = %+v, want nothing box did not write", removals)
	}
}

// A labeled volume whose claim is someone else's is a conflict, not a removal.
func TestKubeStorageRefusesToRemoveAVolumeBoundElsewhere(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	if _, err := cs.CoreV1().PersistentVolumes().Create(ctx, &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "testbox-s5n-mount-drop", Labels: map[string]string{kube.ManagedByLabel: "box"}},
		Spec: corev1.PersistentVolumeSpec{
			PersistentVolumeSource: corev1.PersistentVolumeSource{
				HostPath: &corev1.HostPathVolumeSource{Path: "/mnt/drop", Type: ptr(corev1.HostPathDirectory)},
			},
			ClaimRef: &corev1.ObjectReference{Namespace: "other", Name: "other-data"},
		},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	_, err := NewStorageFor("testbox", cs).PlanRemovals(ctx, "testbox", testVolumes)
	if err == nil || !strings.Contains(err.Error(), "testbox/testbox-s5n-mount-drop") {
		t.Fatalf("error = %v, want a refusal naming the claim box would have bound", err)
	}
}

func TestKubeStorageDeletesOnlyAVolumeItWouldRemove(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	s := NewStorageFor("testbox", cs)
	if _, err := cs.CoreV1().PersistentVolumes().Create(ctx, &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "testbox-s5n-data"},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	if err := s.Delete(ctx, StorageObject{Kind: KindPersistentVolumeClaim, Name: "testbox-s5n-data"}); err == nil {
		t.Fatal("Delete accepted a claim")
	}
	if _, err := cs.CoreV1().PersistentVolumes().Get(ctx, "testbox-s5n-data", metav1.GetOptions{}); err != nil {
		t.Fatalf("a refused delete removed the volume: %v", err)
	}

	if err := s.Delete(ctx, StorageObject{Kind: KindPersistentVolume, Name: "testbox-s5n-data"}); err != nil {
		t.Fatalf("Delete: %v", err)
	}
	if _, err := cs.CoreV1().PersistentVolumes().Get(ctx, "testbox-s5n-data", metav1.GetOptions{}); err == nil {
		t.Fatal("the volume is still there")
	}
}

func TestKubeStorageDeletingAGoneVolumeIsNotAnError(t *testing.T) {
	ctx := context.Background()
	if err := NewStorageFor("testbox", fake.NewClientset()).Delete(ctx,
		StorageObject{Kind: KindPersistentVolume, Name: "testbox-s5n-data"}); err != nil {
		t.Fatalf("Delete of a missing volume: %v", err)
	}
}

// A volume under this box's name is a path that can no longer move; a fresh
// cluster has none, which is what configure asks before it offers the question.
func TestKubeStorageReportsWhetherItsVolumeExists(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	s := NewStorageFor("testbox", cs)

	backed, err := s.Backed(ctx, testVolumes)
	if err != nil {
		t.Fatalf("Backed on a fresh cluster: %v", err)
	}
	if backed {
		t.Fatal("a fresh cluster reported a volume")
	}
	if _, err := cs.CoreV1().PersistentVolumes().Create(ctx, &corev1.PersistentVolume{
		ObjectMeta: metav1.ObjectMeta{Name: "testbox-s5n-config"},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}
	if backed, err = s.Backed(ctx, testVolumes); err != nil || !backed {
		t.Fatalf("Backed with the config volume there = %v, %v, want true", backed, err)
	}
}

func ptr[T any](v T) *T { return &v }

// reviewAnswers answers the access review; the tracker needs the TypeMeta.
func reviewAnswers(cs *fake.Clientset, allowed bool) {
	cs.PrependReactor("create", "selfsubjectaccessreviews", func(k8stesting.Action) (bool, runtime.Object, error) {
		return true, &authv1.SelfSubjectAccessReview{
			TypeMeta: metav1.TypeMeta{APIVersion: "authorization.k8s.io/v1", Kind: "SelfSubjectAccessReview"},
			Status:   authv1.SubjectAccessReviewStatus{Allowed: allowed},
		}, nil
	})
}

// allowNamespaceCreate answers as root's kubeconfig does.
func allowNamespaceCreate(cs *fake.Clientset) { reviewAnswers(cs, true) }

func TestKubeStorageCreatesTheNamespaceItNeeds(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	allowNamespaceCreate(cs)
	s := NewStorageFor("testbox", cs)

	plan, err := s.PlanNamespace(ctx)
	if err != nil {
		t.Fatalf("PlanNamespace: %v", err)
	}
	if plan.Exists || !plan.CanCreate {
		t.Fatalf("plan = %+v, want a missing namespace this identity may create", plan)
	}
	if _, err := cs.CoreV1().Namespaces().Get(ctx, "testbox", metav1.GetOptions{}); err == nil {
		t.Fatal("planning the namespace created it")
	}

	if err := s.CreateNamespace(ctx); err != nil {
		t.Fatalf("CreateNamespace: %v", err)
	}
	ns, err := cs.CoreV1().Namespaces().Get(ctx, "testbox", metav1.GetOptions{})
	if err != nil {
		t.Fatalf("get namespace: %v", err)
	}
	for label, want := range map[string]string{
		podSecurityEnforce:  "restricted",
		podSecurityAudit:    "restricted",
		podSecurityWarn:     "restricted",
		kube.ManagedByLabel: kube.FieldManager,
	} {
		if got := ns.Labels[label]; got != want {
			t.Errorf("label %s = %q, want %q", label, got, want)
		}
	}

	plan, err = s.PlanNamespace(ctx)
	if err != nil {
		t.Fatalf("second PlanNamespace: %v", err)
	}
	if !plan.Exists || plan.Enforce != podSecurityRestricted {
		t.Fatalf("plan = %+v, want an existing namespace at restricted", plan)
	}
}

func TestKubeStorageWillNotCreateANamespaceWithoutPermission(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	reviewAnswers(cs, false)
	s := NewStorageFor("testbox", cs)

	plan, err := s.PlanNamespace(ctx)
	if err != nil {
		t.Fatalf("PlanNamespace: %v", err)
	}
	if plan.Exists || plan.CanCreate {
		t.Fatalf("plan = %+v, want a missing namespace this identity may not create", plan)
	}
	if _, err := cs.CoreV1().Namespaces().Get(ctx, "testbox", metav1.GetOptions{}); err == nil {
		t.Fatal("a refused plan created the namespace")
	}
}

func TestKubeStorageReportsAWeakNamespaceAndLeavesItAlone(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	existing := &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{
			Name:   "testbox",
			Labels: map[string]string{podSecurityEnforce: "baseline"},
		},
	}
	if _, err := cs.CoreV1().Namespaces().Create(ctx, existing, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	plan, err := NewStorageFor("testbox", cs).PlanNamespace(ctx)
	if err != nil {
		t.Fatalf("PlanNamespace: %v", err)
	}
	if !plan.Exists || plan.Enforce != "baseline" {
		t.Fatalf("plan = %+v, want an existing namespace enforcing baseline", plan)
	}
	ns, err := cs.CoreV1().Namespaces().Get(ctx, "testbox", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	if got := len(ns.Labels); got != 1 || ns.Labels[podSecurityEnforce] != "baseline" {
		t.Fatalf("labels = %v, want the admin's one label untouched", ns.Labels)
	}
}

func TestKubeStorageReportsANamespaceWithNoEnforceLabel(t *testing.T) {
	ctx := context.Background()
	cs := fake.NewClientset()
	if _, err := cs.CoreV1().Namespaces().Create(ctx, &corev1.Namespace{
		ObjectMeta: metav1.ObjectMeta{Name: "testbox"},
	}, metav1.CreateOptions{}); err != nil {
		t.Fatal(err)
	}

	plan, err := NewStorageFor("testbox", cs).PlanNamespace(ctx)
	if err != nil {
		t.Fatalf("PlanNamespace: %v", err)
	}
	if !plan.Exists || plan.Enforce != "" {
		t.Fatalf("plan = %+v, want an existing namespace with no enforce label", plan)
	}
}
