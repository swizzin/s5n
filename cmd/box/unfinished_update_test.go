package main

import (
	"context"
	"strings"
	"testing"

	"helm.sh/helm/v4/pkg/release/common"
	v1release "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"

	"github.com/swizzin/s5n/internal/kube"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/setup"
)

func (b *applyBox) killedUpdate(t *testing.T, version string, labels map[string]string) {
	t.Helper()
	cs, err := kube.Clientset(*b.flags.kubeconfig)
	if err != nil {
		t.Fatal(err)
	}
	releases := storage.Init(driver.NewSecrets(cs.CoreV1().Secrets("testbox")))
	last, err := releases.Last(release.ReleaseName)
	if err != nil {
		t.Fatal(err)
	}
	rel := last.(*v1release.Release)
	rel.Version++
	rel.Info.Status = common.StatusPendingUpgrade
	rel.Labels = labels
	if version != "" {
		rel.Chart.Metadata.Version = version
	}
	if err := releases.Create(rel); err != nil {
		t.Fatal(err)
	}
}

func (b *applyBox) installed(ctx context.Context) (release.ReleaseState, error) {
	h, err := newHelm(*b.flags.kubeconfig, "testbox")
	if err != nil {
		return release.ReleaseState{}, err
	}
	return h.State(ctx)
}

func (b *applyBox) lock(t *testing.T) {
	t.Helper()
	noLockWait(t)
	lock, _, _, err := takeCommandLock(t.Context(), "apply", []string{"--grant", *b.flags.grantPath})
	if err != nil {
		t.Fatal(err)
	}
	heldLock = lock
	t.Cleanup(func() { heldLock.Close(); heldLock = nil })
}

func TestApplyRefusesWhileAnUpdateIsUnfinished(t *testing.T) {
	const same, edited = "apps: {plex: {enabled: true}}\n", "wiring: {timeoutSeconds: 301}\napps: {plex: {enabled: true}}\n"
	for name, tc := range map[string]struct {
		version string
		labels  map[string]string
		refused bool
	}{
		"a killed update":          {version: "99.0.0", refused: true},
		"a killed update of a pin": {labels: map[string]string{"box.s5n/update": "true"}, refused: true},
		"a killed apply":           {},
	} {
		t.Run(name, func(t *testing.T) {
			b := newApplyBox(t)
			if err := b.apply(t, same); err != nil {
				t.Fatalf("install: %v\n%s", err, b.out)
			}
			b.killedUpdate(t, tc.version, tc.labels)
			b.lock(t)

			err := b.apply(t, edited)
			if !tc.refused {
				if err != nil {
					t.Fatalf("apply after a killed apply: %v\n%s", err, b.out)
				}
				return
			}
			if err == nil || err.Error() != "box update was interrupted. Run `sudo box update` to finish it" {
				t.Fatalf("apply after a killed update = %v, want a refusal", err)
			}
			if strings.Contains(b.out.String(), "installing") {
				t.Errorf("the refused apply installed something:\n%s", b.out)
			}
			if err := keepInstalled(t.Context(), configureCmd, b.flags.chart, b.installed); err == nil {
				t.Error("configure kept the installed release while an update is unfinished")
			}
			finishing := *b.flags
			finishing.finishing = true
			if _, err := applyRoot(t.Context(), &finishing, b.record, setup.NetResolver{}, true, &say.Plain{W: b.out}, &b.chart); err != nil {
				t.Errorf("the update couldn't finish a rollback first: %v", err)
			}
		})
	}
}

func TestOnlyAnUpdateLabelsItsRelease(t *testing.T) {
	b := newApplyBox(t)
	if err := b.apply(t, "apps: {plex: {enabled: true}}\n"); err != nil {
		t.Fatal(err)
	}
	labels := func() string {
		cs, err := kube.Clientset(*b.flags.kubeconfig)
		if err != nil {
			t.Fatal(err)
		}
		last, err := storage.Init(driver.NewSecrets(cs.CoreV1().Secrets("testbox"))).Last(release.ReleaseName)
		if err != nil {
			t.Fatal(err)
		}
		return last.(*v1release.Release).Labels["box.s5n/update"]
	}
	for i, updating := range []bool{true, false} {
		h, err := updateHelm(*b.flags.kubeconfig, "testbox")
		if err != nil {
			t.Fatal(err)
		}
		h.SkipHooks, h.Updating = true, updating
		values, _, err := h.Deployed(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		if _, err := h.Upgrade(t.Context(), b.chart, values); err != nil {
			t.Fatalf("upgrade %d: %v", i, err)
		}
		if got := labels() == "true"; got != updating {
			t.Errorf("updating %v, labelled %v", updating, got)
		}
	}
	app := applierFor(nil, &say.Plain{W: b.out}, *b.flags.kubeconfig, true)
	client, err := app.Open("testbox")
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := client.(*release.Helm); !ok || !h.Updating {
		t.Error("box update's own apply doesn't label its release")
	}
}
