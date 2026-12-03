package update

// appscale.go is the read-and-prove half of a scale: what a stopped app's StatefulSet asks
// for, and the checks that run before anything is scaled to zero.

import (
	"context"
	"fmt"
	"sort"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/swizzin/s5n/internal/snapshot"
)

// AppWorkload is one app as a scale reads it.
type AppWorkload struct {
	// Replicas is what the app's StatefulSets ask for together, instances included.
	Replicas int32
	// Image is the app container's reference on the first StatefulSet, which every
	// instance of an app shares.
	Image snapshot.ImageRef
}

// Workload reads one app's StatefulSet: the replicas it asks for and the image it runs. An
// app with none is a refusal, because a scale over nothing would report a change it never
// made.
func (w *Workloads) Workload(ctx context.Context, app string) (AppWorkload, error) {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return AppWorkload{}, err
	}
	out := AppWorkload{}
	found := false
	for i := range sets {
		if appOf(&sets[i]) != app {
			continue
		}
		if !found {
			out.Image = parseImage(containerImage(&sets[i], app))
			found = true
		}
		out.Replicas += replicasOf(&sets[i])
	}
	if !found {
		return AppWorkload{}, fmt.Errorf("%s has no StatefulSet in this release: run box apply first", app)
	}
	return out, nil
}

// AppPods lists one app's pods by name: a preflight read that proves the app's own pods
// answer before anything is stopped.
func (w *Workloads) AppPods(ctx context.Context, app string) ([]string, error) {
	pods, err := w.pods(ctx)
	if err != nil {
		return nil, err
	}
	var names []string
	for i := range pods {
		if pods[i].Labels[appLabel] == app {
			names = append(names, pods[i].Name)
		}
	}
	sort.Strings(names)
	return names, nil
}

// DryRunScale is Scale as a server-side dry run: the API server answers whether the scale
// subresource would accept the change, and nothing is written.
func (w *Workloads) DryRunScale(ctx context.Context, app string, replicas int32) error {
	sets, err := w.statefulSets(ctx)
	if err != nil {
		return err
	}
	for i := range sets {
		if appOf(&sets[i]) != app {
			continue
		}
		scale, err := w.cs.AppsV1().StatefulSets(w.namespace).GetScale(ctx, sets[i].Name, metav1.GetOptions{})
		if err != nil {
			return fmt.Errorf("read scale of %s: %w", sets[i].Name, err)
		}
		scale.Spec.Replicas = replicas
		opts := metav1.UpdateOptions{DryRun: []string{metav1.DryRunAll}}
		if _, err := w.cs.AppsV1().StatefulSets(w.namespace).UpdateScale(ctx, sets[i].Name, scale, opts); err != nil {
			return fmt.Errorf("scale %s to %d: %w", sets[i].Name, replicas, err)
		}
	}
	return nil
}
