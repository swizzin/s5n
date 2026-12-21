package update

import (
	"fmt"
	"os"
	"reflect"
	"strings"
	"testing"

	chartcommon "helm.sh/helm/v4/pkg/chart/common"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"

	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/snapshot"
)

const (
	podrollDigestA = "sha256:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	podrollDigestB = "sha256:bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// podrollArchive packages the fixture chart, after mutate, into a chart archive.
func podrollArchive(t *testing.T, mutate func(*chartv2.Chart)) []byte {
	t.Helper()
	ch, err := loader.LoadDir("testdata/podroll-chart")
	if err != nil {
		t.Fatalf("load fixture chart: %v", err)
	}
	if mutate != nil {
		mutate(ch)
	}
	path, err := chartutil.Save(ch, t.TempDir())
	if err != nil {
		t.Fatalf("package fixture chart: %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read fixture archive: %v", err)
	}
	return data
}

func podrollChart(t *testing.T, mutate func(*chartv2.Chart)) release.Chart {
	t.Helper()
	return release.Chart{Ref: "podroll", Name: "podroll", Version: "0.1.0", Archive: podrollArchive(t, mutate)}
}

func setPodrollVariant(tag, digest string) func(*chartv2.Chart) {
	return func(ch *chartv2.Chart) {
		for _, f := range ch.Files {
			if f.Name != "variants.yaml" {
				continue
			}
			f.Data = []byte(fmt.Sprintf("jellyfin:\n  default:\n    repository: registry.example.com/seedbox/jellyfin\n    tag: %s\n    digest: %s\n", tag, digest))
		}
	}
}

func setPodrollTemplate(template string) func(*chartv2.Chart) {
	return func(ch *chartv2.Chart) {
		for _, f := range ch.Templates {
			if f.Name == "templates/statefulset.yaml" {
				f.Data = []byte(template)
			}
		}
	}
}

func podrollValues(mutate func(map[string]any)) map[string]any {
	values := map[string]any{
		"app":       "jellyfin",
		"instances": []any{"jellyfin"},
		"apps": map[string]any{
			"jellyfin": map[string]any{
				"enabled": true,
				"image":   map[string]any{},
			},
		},
	}
	if mutate != nil {
		mutate(values)
	}
	return values
}

func TestComparePodRollIdenticalTemplateDoesNotRoll(t *testing.T) {
	chart := podrollChart(t, nil)
	got, err := ComparePodRoll(chart, podrollChart(t, nil), podrollValues(nil), podrollValues(nil), nil, "jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != PodRollNone || got.Overlay != nil || got.Image != (snapshot.ImageRef{}) {
		t.Fatalf("PodRoll = %+v, want none with no overlay", got)
	}
}

func TestComparePodRollIgnoresNotesTemplate(t *testing.T) {
	withNotes := func(ch *chartv2.Chart) {
		ch.Templates = append(ch.Templates, &chartcommon.File{
			Name: "templates/NOTES.txt",
			Data: []byte("Welcome to {{ .Chart.Name }}!\nVisit the dashboard when it is ready.\n"),
		})
	}
	current := podrollChart(t, withNotes)
	target := podrollChart(t, withNotes)
	got, err := ComparePodRoll(current, target, podrollValues(nil), podrollValues(nil), nil, "jellyfin")
	if err != nil {
		t.Fatalf("ComparePodRoll with NOTES.txt: %v", err)
	}
	if got.Kind != PodRollNone {
		t.Fatalf("Kind = %q, want %q", got.Kind, PodRollNone)
	}
}

func TestComparePodRollImageOnlyReturnsWorkingOverlay(t *testing.T) {
	current := podrollChart(t, setPodrollVariant("1.0.0", podrollDigestA))
	target := podrollChart(t, setPodrollVariant("2.0.0", podrollDigestB))
	currentValues := podrollValues(nil)
	targetValues := podrollValues(nil)
	got, err := ComparePodRoll(current, target, currentValues, targetValues, nil, "jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != PodRollImageOnly {
		t.Fatalf("Kind = %q, want image-only", got.Kind)
	}
	wantImage := snapshot.ImageRef{
		Repository: "registry.example.com/seedbox/jellyfin",
		Tag:        "1.0.0",
		Digest:     podrollDigestA,
	}
	if got.Image != wantImage {
		t.Fatalf("Image = %+v, want %+v", got.Image, wantImage)
	}
	wantOverlay := map[string]any{"apps": map[string]any{"jellyfin": map[string]any{"image": map[string]any{
		"tag":    "1.0.0",
		"digest": podrollDigestA,
	}}}}
	if !reflect.DeepEqual(got.Overlay, wantOverlay) {
		t.Fatalf("Overlay = %#v, want %#v", got.Overlay, wantOverlay)
	}
	// The returned overlay makes the target render the current pod template.
	held := cloneValues(targetValues)
	overlayValues(held, got.Overlay)
	heldSets, err := renderAppSets(target, held, "jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	currentSets, err := renderAppSets(current, currentValues, "jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	if !samePodTemplates(currentSets, heldSets) {
		t.Fatalf("target with Overlay does not match current:\ncurrent %v\nheld %v", currentSets, heldSets)
	}
}

func TestComparePodRollBeyondImageChanges(t *testing.T) {
	current := podrollChart(t, nil)
	cases := []struct {
		name   string
		target func(*testing.T) release.Chart
		values func(map[string]any)
	}{
		{name: "env", target: func(*testing.T) release.Chart { return podrollChart(t, nil) }, values: func(v map[string]any) {
			v["env"] = map[string]any{"LOG_LEVEL": "debug"}
		}},
		{name: "probe", target: func(*testing.T) release.Chart { return podrollChart(t, nil) }, values: func(v map[string]any) {
			v["probePath"] = "/ready"
		}},
		{name: "mount", target: func(*testing.T) release.Chart { return podrollChart(t, nil) }, values: func(v map[string]any) {
			v["mountPath"] = "/data"
		}},
		{name: "resources", target: func(*testing.T) release.Chart { return podrollChart(t, nil) }, values: func(v map[string]any) {
			v["resources"] = map[string]any{"limits": map[string]any{"cpu": "500m"}}
		}},
		{name: "pod label", target: func(*testing.T) release.Chart { return podrollChart(t, nil) }, values: func(v map[string]any) {
			v["podLabels"] = map[string]any{"team": "media"}
		}},
		{name: "pod annotation", target: func(*testing.T) release.Chart { return podrollChart(t, nil) }, values: func(v map[string]any) {
			v["podAnnotations"] = map[string]any{"s5n.io/changed": "yes"}
		}},
		{name: "init image", target: func(*testing.T) release.Chart { return podrollChart(t, nil) }, values: func(v map[string]any) {
			v["initImage"] = "registry.example.com/seedbox/s5n-prep:2.0.0"
		}},
		{name: "image plus other", target: func(*testing.T) release.Chart {
			return podrollChart(t, setPodrollVariant("2.0.0", podrollDigestB))
		}, values: func(v map[string]any) {
			v["env"] = map[string]any{"LOG_LEVEL": "debug"}
		}},
		{name: "instance added", target: func(*testing.T) release.Chart { return podrollChart(t, nil) }, values: func(v map[string]any) {
			v["instances"] = []any{"jellyfin", "jellyfin-2"}
		}},
		{name: "pinned image", target: func(*testing.T) release.Chart {
			return podrollChart(t, setPodrollVariant("2.0.0", podrollDigestB))
		}, values: func(v map[string]any) {
			apps := v["apps"].(map[string]any)
			entry := apps["jellyfin"].(map[string]any)
			entry["image"] = map[string]any{"tag": "2.0.0", "digest": podrollDigestB}
		}},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ComparePodRoll(current, tc.target(t), podrollValues(nil), podrollValues(tc.values), nil, "jellyfin")
			if err != nil {
				t.Fatal(err)
			}
			if got.Kind != PodRollBeyondImage || got.Overlay != nil {
				t.Fatalf("PodRoll = %+v, want beyond-image with no overlay", got)
			}
		})
	}
}

func TestComparePodRollMultipleInstancesImageOnly(t *testing.T) {
	current := podrollChart(t, setPodrollVariant("1.0.0", podrollDigestA))
	target := podrollChart(t, setPodrollVariant("2.0.0", podrollDigestB))
	values := func() map[string]any {
		return podrollValues(func(v map[string]any) {
			v["instances"] = []any{"jellyfin", "jellyfin-2"}
		})
	}
	got, err := ComparePodRoll(current, target, values(), values(), nil, "jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != PodRollImageOnly {
		t.Fatalf("Kind = %q, want image-only", got.Kind)
	}
	held := cloneValues(values())
	overlayValues(held, got.Overlay)
	heldSets, err := renderAppSets(target, held, "jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	currentSets, err := renderAppSets(current, values(), "jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	if len(currentSets) != 2 || !samePodTemplates(currentSets, heldSets) {
		t.Fatalf("overlay did not hold both instances: current %v held %v", currentSets, heldSets)
	}
}

func TestComparePodRollAppliesRollbackHold(t *testing.T) {
	current := podrollChart(t, setPodrollVariant("1.0.0", podrollDigestA))
	target := podrollChart(t, setPodrollVariant("2.0.0", podrollDigestB))
	hold := snapshot.Hold{
		App: "jellyfin",
		At: snapshot.ImageRef{
			Repository: "registry.example.com/seedbox/jellyfin",
			Tag:        "1.0.0",
			Digest:     podrollDigestA,
		},
		Avoiding: snapshot.ImageRef{
			Repository: "registry.example.com/seedbox/jellyfin",
			Tag:        "2.0.0",
			Digest:     podrollDigestB,
		},
		Snapshot: "0.1.0-0.2.0-20260102T030405Z",
		By:       snapshot.ByUpdate,
	}
	got, err := ComparePodRoll(current, target, podrollValues(nil), podrollValues(nil), []snapshot.Hold{hold}, "jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != PodRollNone {
		t.Fatalf("Kind = %q, want none: the rollback hold renders the current image", got.Kind)
	}
}

func TestComparePodRollRenderErrors(t *testing.T) {
	good := podrollChart(t, nil)
	cases := []struct {
		name    string
		current release.Chart
		target  release.Chart
		want    string
	}{
		{name: "missing target archive", current: good, target: release.Chart{Ref: "empty"}, want: "no chart to render"},
		{name: "missing current archive", current: release.Chart{Ref: "empty"}, target: good, want: "no chart to render"},
		{name: "malformed template", current: good, target: podrollChart(t, setPodrollTemplate(`{{ fail "broken template" }}`)), want: "broken template"},
		{name: "missing target StatefulSet", current: good, target: good, want: ""},
	}
	// The last case uses a different app on both sides: no StatefulSet is an error.
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			app := "jellyfin"
			if tc.want == "" {
				app = "plex"
				tc.want = "renders no StatefulSet"
			}
			_, err := ComparePodRoll(tc.current, tc.target, podrollValues(nil), podrollValues(nil), nil, app)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want containing %q", err, tc.want)
			}
		})
	}
}

func TestComparePodRollDoesNotMutateValues(t *testing.T) {
	current := podrollChart(t, setPodrollVariant("1.0.0", podrollDigestA))
	target := podrollChart(t, setPodrollVariant("2.0.0", podrollDigestB))
	targetValues := podrollValues(nil)
	before := cloneValues(targetValues)
	got, err := ComparePodRoll(current, target, podrollValues(nil), targetValues, nil, "jellyfin")
	if err != nil {
		t.Fatal(err)
	}
	if got.Kind != PodRollImageOnly {
		t.Fatalf("Kind = %q, want image-only", got.Kind)
	}
	if !reflect.DeepEqual(targetValues, before) {
		t.Fatalf("targetValues = %#v, want unchanged %#v", targetValues, before)
	}
}
