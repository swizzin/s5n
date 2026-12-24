package update

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"sort"
	"strings"

	"go.yaml.in/yaml/v3"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/snapshot"
)

// PodRollKind classifies whether a chart move restarts one app's pod.
type PodRollKind string

const (
	// PodRollNone: the app's rendered pod template is identical, so it does not roll.
	PodRollNone PodRollKind = "none"
	// PodRollImageOnly: the template differs only in the app's image, proven by
	// rendering the target with a one-run image overlay and getting the current template.
	PodRollImageOnly PodRollKind = "image-only"
	// PodRollBeyondImage: anything else differs (env, probes, mounts, resources,
	// pod labels or annotations, init/prep image, the app's image plus another
	// field), so only holding the whole release keeps the pod from restarting.
	PodRollBeyondImage PodRollKind = "beyond-image"
)

// PodRoll is one app's rendered pod-template comparison between two releases.
type PodRoll struct {
	// App is the app key compared.
	App string
	// Kind is the classification.
	Kind PodRollKind
	// Image is the image the current release renders for the app; set on PodRollImageOnly.
	Image snapshot.ImageRef
	// Overlay is the one-run values overlay holding the app on Image
	// (apps.<app>.image with its tag and digest); set on PodRollImageOnly. It is
	// empty otherwise, and a user pin on the app is never overridden by it.
	Overlay map[string]any
}

// ComparePodRoll renders one app's StatefulSet pod template from the current
// release and the target release using Helm's own chart renderer and compares
// them. currentValues are the installed release's values; targetValues are the
// target's effective values (user pins included); holds are rollback holds
// overlaid on the target with HoldValues. It touches no cluster.
//
// A target values pin on the app (apps.<app>.image tag or digest) wins: an image
// difference the pin causes is reported as PodRollBeyondImage, never an overlay
// that would replace the pin.
func ComparePodRoll(current, target release.Chart, currentValues, targetValues map[string]any, holds []snapshot.Hold, app string) (PodRoll, error) {
	if strings.TrimSpace(app) == "" {
		return PodRoll{}, errors.New("pod roll: no app named")
	}
	currentSets, err := renderAppSets(current, currentValues, app)
	if err != nil {
		return PodRoll{}, fmt.Errorf("current release: %w", err)
	}
	if len(currentSets) == 0 {
		return PodRoll{}, fmt.Errorf("current release: chart renders no StatefulSet for %s", app)
	}
	targetValuesNow, err := valuesWithHolds(target, targetValues, holds)
	if err != nil {
		return PodRoll{}, fmt.Errorf("target release: %w", err)
	}
	targetSets, err := renderAppSets(target, targetValuesNow, app)
	if err != nil {
		return PodRoll{}, fmt.Errorf("target release: %w", err)
	}
	if len(targetSets) == 0 {
		return PodRoll{App: app, Kind: PodRollBeyondImage}, nil
	}
	if samePodTemplates(currentSets, targetSets) {
		return PodRoll{App: app, Kind: PodRollNone}, nil
	}
	// A user pin is the operator's explicit choice; an image overlay must not replace it.
	if tag, digest := pinOf(targetValues, app); tag != "" || digest != "" {
		return PodRoll{App: app, Kind: PodRollBeyondImage}, nil
	}
	image, ok := appImageOf(currentSets, app)
	if !ok {
		return PodRoll{App: app, Kind: PodRollBeyondImage}, nil
	}
	overlay := map[string]any{}
	addHold(overlay, snapshot.Hold{App: app, At: image})
	if len(overlay) == 0 {
		return PodRoll{App: app, Kind: PodRollBeyondImage}, nil
	}
	heldValues := cloneValues(targetValuesNow)
	overlayValues(heldValues, overlay)
	heldSets, err := renderAppSets(target, heldValues, app)
	if err != nil {
		return PodRoll{}, fmt.Errorf("target release with image overlay: %w", err)
	}
	if len(heldSets) > 0 && samePodTemplates(currentSets, heldSets) {
		return PodRoll{App: app, Kind: PodRollImageOnly, Image: image, Overlay: overlay}, nil
	}
	return PodRoll{App: app, Kind: PodRollBeyondImage}, nil
}

func valuesWithHolds(chart release.Chart, values map[string]any, holds []snapshot.Hold) (map[string]any, error) {
	out := cloneValues(values)
	if len(holds) == 0 {
		return out, nil
	}
	overlay, _, err := HoldValues(chart, values, holds)
	if err != nil {
		return nil, err
	}
	overlayValues(out, overlay)
	return out, nil
}

// renderedPodTemplate is the normalized part of a StatefulSet pod template: its
// labels, annotations and whole pod spec.
type renderedPodTemplate struct {
	Labels      map[string]string `json:"labels,omitempty"`
	Annotations map[string]string `json:"annotations,omitempty"`
	Spec        corev1.PodSpec    `json:"spec"`
}

// renderAppSets renders one chart and returns the canonical pod template of each
// StatefulSet whose pod template carries s5n.io/app == app, keyed by StatefulSet name.
func renderAppSets(chart release.Chart, values map[string]any, app string) (map[string]string, error) {
	sets, err := renderSets(chart, values)
	if err != nil {
		return nil, err
	}
	return sets[app], nil
}

func renderSets(chart release.Chart, values map[string]any) (map[string]map[string]string, error) {
	rendered, err := chart.Render(values)
	if err != nil {
		return nil, err
	}
	out := map[string]map[string]string{}
	for _, name := range sortedRenderedNames(rendered) {
		// Helm renders NOTES.txt with the templates and removes it before the
		// release manifest; it is text, not a Kubernetes resource.
		if strings.HasSuffix(name, "NOTES.txt") {
			continue
		}
		docs, err := appStatefulSets(name, rendered[name])
		if err != nil {
			return nil, err
		}
		for _, set := range docs {
			app := set.Spec.Template.Labels[appLabel]
			if _, dup := out[app][set.Name]; dup {
				return nil, fmt.Errorf("rendered template %s: StatefulSet %s rendered twice for %s", name, set.Name, app)
			}
			template, err := json.Marshal(renderedPodTemplate{
				Labels:      set.Spec.Template.Labels,
				Annotations: set.Spec.Template.Annotations,
				Spec:        set.Spec.Template.Spec,
			})
			if err != nil {
				return nil, fmt.Errorf("StatefulSet %s pod template: %w", set.Name, err)
			}
			if out[app] == nil {
				out[app] = map[string]string{}
			}
			out[app][set.Name] = string(template)
		}
	}
	return out, nil
}

func sortedRenderedNames(rendered map[string]string) []string {
	names := make([]string, 0, len(rendered))
	for name := range rendered {
		names = append(names, name)
	}
	sort.Strings(names)
	return names
}

// appStatefulSets decodes one rendered template's documents and keeps the
// StatefulSets whose pod template carries s5n.io/app.
func appStatefulSets(template, body string) ([]*appsv1.StatefulSet, error) {
	dec := yaml.NewDecoder(strings.NewReader(body))
	var out []*appsv1.StatefulSet
	for {
		var doc any
		err := dec.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err != nil {
			return nil, fmt.Errorf("rendered template %s: %w", template, err)
		}
		if doc == nil {
			continue
		}
		set, ok, err := statefulSetDoc(doc, template)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		app := set.Spec.Template.Labels[appLabel]
		if app == "" {
			continue
		}
		if set.Name == "" {
			return nil, fmt.Errorf("rendered template %s: StatefulSet for %s has no metadata.name", template, app)
		}
		out = append(out, set)
	}
}

func statefulSetDoc(doc any, template string) (*appsv1.StatefulSet, bool, error) {
	raw, ok := doc.(map[string]any)
	if !ok {
		return nil, false, fmt.Errorf("rendered template %s: document is not a mapping", template)
	}
	if kind, _ := raw["kind"].(string); kind != "StatefulSet" {
		return nil, false, nil
	}
	data, err := json.Marshal(raw)
	if err != nil {
		return nil, false, fmt.Errorf("rendered template %s: %w", template, err)
	}
	var set appsv1.StatefulSet
	if err := json.Unmarshal(data, &set); err != nil {
		return nil, false, fmt.Errorf("rendered template %s: StatefulSet: %w", template, err)
	}
	return &set, true, nil
}

// appImageOf is the image the current release renders for the app's container.
func appImageOf(templates map[string]string, app string) (snapshot.ImageRef, bool) {
	names := make([]string, 0, len(templates))
	for name := range templates {
		names = append(names, name)
	}
	sort.Strings(names)
	for _, name := range names {
		var view renderedPodTemplate
		if err := json.Unmarshal([]byte(templates[name]), &view); err != nil {
			continue
		}
		set := &appsv1.StatefulSet{Spec: appsv1.StatefulSetSpec{Template: corev1.PodTemplateSpec{Spec: view.Spec}}}
		ref := containerImage(set, app)
		if ref == "" {
			continue
		}
		return parseImage(ref), true
	}
	return snapshot.ImageRef{}, false
}

func samePodTemplates(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for name, template := range a {
		if b[name] != template {
			return false
		}
	}
	return true
}

// overlayValues merges a values overlay into dst, keeping sibling keys and
// replacing scalars and lists; the same shape release's overlayTree uses.
func overlayValues(dst, src map[string]any) {
	for k, v := range src {
		if sm, ok := v.(map[string]any); ok {
			if dm, ok := dst[k].(map[string]any); ok {
				overlayValues(dm, sm)
				continue
			}
		}
		dst[k] = cloneValue(v)
	}
}

func cloneValues(values map[string]any) map[string]any {
	out := make(map[string]any, len(values))
	for k, v := range values {
		out[k] = cloneValue(v)
	}
	return out
}

func cloneValue(v any) any {
	switch t := v.(type) {
	case map[string]any:
		return cloneValues(t)
	case []any:
		out := make([]any, len(t))
		for i := range t {
			out[i] = cloneValue(t[i])
		}
		return out
	default:
		return v
	}
}
