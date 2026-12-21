package release

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"helm.sh/helm/v4/pkg/action"
	chartcommon "helm.sh/helm/v4/pkg/chart/common"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	kubefake "helm.sh/helm/v4/pkg/kube/fake"
	"helm.sh/helm/v4/pkg/release/common"
	v1release "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"
	k8sfake "k8s.io/client-go/kubernetes/fake"

	"github.com/swizzin/s5n/internal/say"
)

// helmWithReleases is a client over the real accessor and storage, in memory.
func helmWithReleases(t *testing.T) *Helm {
	t.Helper()
	cs := k8sfake.NewClientset()
	cfg := new(action.Configuration)
	cfg.Releases = storage.Init(driver.NewSecrets(cs.CoreV1().Secrets("testbox")))
	cfg.SetLogger(slog.DiscardHandler)
	return &Helm{Namespace: "testbox", Release: ReleaseName, cfg: cfg, cs: cs}
}

// storedRelease writes one record at a revision with a status.
func storedRelease(t *testing.T, h *Helm, revision int, status common.Status, chartVersion string) {
	t.Helper()
	rel := &v1release.Release{
		Name:      h.Release,
		Namespace: h.Namespace,
		Version:   revision,
		Info:      &v1release.Info{Status: status},
		Chart: &chartv2.Chart{Metadata: &chartv2.Metadata{
			Name:       "s5n",
			Version:    chartVersion,
			APIVersion: "v2",
		}},
	}
	if err := h.cfg.Releases.Create(rel); err != nil {
		t.Fatalf("store release: %v", err)
	}
}

func TestHelmStateNamesTheInstalledChart(t *testing.T) {
	h := helmWithReleases(t)

	state, err := h.State(context.Background())
	if err != nil {
		t.Fatalf("State on an empty store: %v", err)
	}
	if state.Exists {
		t.Fatalf("State = %+v, want no deployed release", state)
	}

	storedRelease(t, h, 3, common.StatusDeployed, "0.4.0")
	state, err = h.State(context.Background())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	if !state.Exists || state.ChartVersion != "0.4.0" || state.Revision != 3 || state.Status != string(common.StatusDeployed) {
		t.Fatalf("State = %+v, want 0.4.0 at revision 3, deployed", state)
	}
}

func TestHelmStateCarriesTheRecordedChart(t *testing.T) {
	h := helmWithReleases(t)
	variants := []byte("sonarr:\n  default:\n    repository: example/sonarr\n")
	rel := &v1release.Release{
		Name:      h.Release,
		Namespace: h.Namespace,
		Version:   2,
		Info:      &v1release.Info{Status: common.StatusDeployed},
		Chart: &chartv2.Chart{
			Metadata: &chartv2.Metadata{Name: "s5n", Version: "0.8.2", AppVersion: "0.8.2", APIVersion: "v2",
				Annotations: map[string]string{UpgradeFromAnnotation: "0.8.0"}},
			Files: []*chartcommon.File{{Name: "README.md", Data: []byte("x")}, {Name: "variants.yaml", Data: variants}},
		},
	}
	if err := h.cfg.Releases.Create(rel); err != nil {
		t.Fatalf("store release: %v", err)
	}
	state, err := h.State(context.Background())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	c := state.Chart
	if c.Name != "s5n" || c.Version != "0.8.2" || c.Annotations[UpgradeFromAnnotation] != "0.8.0" || !bytes.Equal(c.Variants, variants) {
		t.Fatalf("Chart = %+v, want s5n 0.8.2 with its annotations and variants.yaml from the record", c)
	}
}

func TestHelmStateRefusesAFailedRelease(t *testing.T) {
	h := helmWithReleases(t)
	storedRelease(t, h, 2, common.StatusFailed, "0.4.0")

	_, err := h.State(context.Background())
	if err == nil || !strings.Contains(err.Error(), "is not deployed") {
		t.Fatalf("State = %v, want a refusal naming the failed release", err)
	}
}

func TestNoEarlierRevisionOnlyMatchesAFailedFirstInstall(t *testing.T) {
	first := helmWithReleases(t)
	storedRelease(t, first, 1, common.StatusFailed, "0.4.0")
	if _, err := first.State(context.Background()); !NoEarlierRevision(err) {
		t.Fatalf("State = %v, want the first-install refusal matched", err)
	}

	upgrade := helmWithReleases(t)
	storedRelease(t, upgrade, 1, common.StatusSuperseded, "0.4.0")
	storedRelease(t, upgrade, 2, common.StatusFailed, "0.4.1")
	if _, err := upgrade.State(context.Background()); NoEarlierRevision(err) {
		t.Fatalf("State = %v, want the rollback refusal matched as having a good revision", err)
	}
}

// TestHelmExistsSeesAReleaseInAnyState: undo asks this, so a failed install must
// answer yes where Deployed answers an error.
func TestHelmExistsSeesAReleaseInAnyState(t *testing.T) {
	h := helmWithReleases(t)

	exists, err := h.Exists(context.Background())
	if err != nil || exists {
		t.Fatalf("Exists on an empty store = %v, %v, want false and no error", exists, err)
	}

	storedRelease(t, h, 1, common.StatusFailed, "0.4.0")
	exists, err = h.Exists(context.Background())
	if err != nil || !exists {
		t.Fatalf("Exists with a failed release = %v, %v, want true and no error", exists, err)
	}
	if _, _, err := h.Deployed(context.Background()); err == nil {
		t.Fatal("Deployed accepted a failed release")
	}
}

func TestHelmRollbackRefusesARevisionItCannotTrust(t *testing.T) {
	h := helmWithReleases(t)
	if err := h.Rollback(context.Background(), 0); err == nil || !strings.Contains(err.Error(), "not a revision") {
		t.Fatalf("Rollback(revision 0) = %v, want a refusal", err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if err := h.Rollback(ctx, 2); err == nil || !strings.Contains(err.Error(), "context canceled") {
		t.Fatalf("Rollback on a cancelled run = %v, want the cancellation", err)
	}
}

func TestNewHelmWithTimeoutBoundsEveryRequest(t *testing.T) {
	path := filepath.Join(t.TempDir(), "kubeconfig")
	kubeconfig := `apiVersion: v1
kind: Config
current-context: test
clusters:
- name: test
  cluster:
    server: https://127.0.0.1:6443
contexts:
- name: test
  context:
    cluster: test
    user: test
users:
- name: test
  user:
    token: not-a-real-token
`
	if err := os.WriteFile(path, []byte(kubeconfig), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		name    string
		timeout time.Duration
		want    time.Duration
	}{
		{"status's bounded read", 10 * time.Second, 10 * time.Second},
		{"a run with a wait of its own", 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			h, err := NewHelmWithTimeout(path, "testbox", ReleaseName, c.timeout)
			if err != nil {
				t.Fatal(err)
			}
			cfg, err := h.cfg.RESTClientGetter.ToRESTConfig()
			if err != nil {
				t.Fatal(err)
			}
			if cfg.Timeout != c.want {
				t.Fatalf("request timeout = %v, want %v", cfg.Timeout, c.want)
			}
		})
	}
}

// The refusal is the one place a person learns the way out of a failed release,
// and the way out differs by history: a first install has no revision to roll
// back to. It is a ✗ row with its command under it (docs/output.md).
func TestAFailedReleaseSaysHowToRecover(t *testing.T) {
	h := helmWithReleases(t)
	storedRelease(t, h, 1, common.StatusFailed, "0.4.0")

	_, _, err := h.Deployed(context.Background())
	if err == nil {
		t.Fatal("a failed release was read as deployed")
	}
	var screen bytes.Buffer
	(&say.Plain{W: &screen}).Error(err)
	want := strings.Join([]string{
		"✗ s5n            revision 1 · failed",
		"                 there is no earlier revision to roll back to",
		"                 $ sudo box bootstrap",
		"",
	}, "\n")
	if got := screen.String(); got != want {
		t.Fatalf("refusal:\n%s\nwant:\n%s", got, want)
	}
}

// A failed upgrade does have one: the revision Helm last ran, which is what the
// rollback names.
func TestTheRefusalNamesTheRevisionToRollBackTo(t *testing.T) {
	h := helmWithReleases(t)
	storedRelease(t, h, 1, common.StatusSuperseded, "0.4.0")
	storedRelease(t, h, 2, common.StatusFailed, "0.4.1")

	for name, read := range map[string]func() error{
		"Deployed": func() error { _, _, err := h.Deployed(context.Background()); return err },
		"State":    func() error { _, err := h.State(context.Background()); return err },
	} {
		err := read()
		if err == nil {
			t.Fatalf("%s: a failed release was read as deployed", name)
		}
		subject, ok := say.SubjectOf(err)
		if !ok {
			t.Fatalf("%s = %v, want a refusal row", name, err)
		}
		if want := "helm rollback s5n 1 -n testbox --server-side=false && box apply"; subject.Command != want {
			t.Fatalf("%s names %q, want %q", name, subject.Command, want)
		}
	}

	// The newest revision Helm failed is the one the row names.
	storedRelease(t, h, 3, common.StatusFailed, "0.4.2")
	_, err := h.State(context.Background())
	subject, ok := say.SubjectOf(err)
	if !ok {
		t.Fatalf("State = %v, want a refusal row", err)
	}
	if got := strings.Join(subject.Facts, " "); !strings.Contains(got, "3") {
		t.Fatalf("the row names %q, want revision 3", got)
	}
	if want := "helm rollback s5n 1 -n testbox --server-side=false && box apply"; subject.Command != want {
		t.Fatalf("the row names %q, want %q", subject.Command, want)
	}
}

// A revision Helm left pending (an apply killed mid-write) has no deployed
// revision to go back to either, so bootstrap is the way out.
func TestAPendingRevisionWithNothingDeployedNamesBootstrap(t *testing.T) {
	h := helmWithReleases(t)
	storedRelease(t, h, 1, common.StatusPendingUpgrade, "0.4.0")

	_, _, err := h.Deployed(context.Background())
	if err == nil {
		t.Fatal("a pending release was read as deployed")
	}
	subject, ok := say.SubjectOf(err)
	if !ok {
		t.Fatalf("Deployed = %v, want a refusal row", err)
	}
	if want := "sudo box bootstrap"; subject.Command != want {
		t.Fatalf("the row names %q, want %q", subject.Command, want)
	}
}

func TestClearFailedInstallRemovesOnlyWhatNeverRan(t *testing.T) {
	for name, tc := range map[string]struct {
		statuses []common.Status
		age      time.Duration
		want     string
	}{
		"failed first install":    {statuses: []common.Status{common.StatusFailed}},
		"interrupted long ago":    {statuses: []common.Status{common.StatusPendingInstall}, age: 2 * time.Hour},
		"may still be running":    {statuses: []common.Status{common.StatusPendingInstall}, want: "may still be installing"},
		"a revision ran":          {statuses: []common.Status{common.StatusSuperseded, common.StatusFailed}, want: "roll back to revision 1"},
		"deployed":                {statuses: []common.Status{common.StatusDeployed}, want: "not a failed first install"},
		"nothing to clear at all": {want: "not a failed first install"},
	} {
		t.Run(name, func(t *testing.T) {
			h := helmWithReleases(t)
			h.cfg.KubeClient = &kubefake.PrintingKubeClient{Out: io.Discard}
			for i, status := range tc.statuses {
				rel := &v1release.Release{
					Name: h.Release, Namespace: h.Namespace, Version: i + 1,
					Info:  &v1release.Info{Status: status, LastDeployed: time.Now().Add(-tc.age)},
					Chart: &chartv2.Chart{Metadata: &chartv2.Metadata{Name: "s5n", Version: "0.4.0", APIVersion: "v2"}},
				}
				if err := h.cfg.Releases.Create(rel); err != nil {
					t.Fatal(err)
				}
			}
			err := h.ClearFailedInstall(context.Background())
			hist, _ := h.cfg.Releases.History(h.Release)
			if tc.want == "" {
				if err != nil || len(hist) != 0 {
					t.Fatalf("err = %v, %d revisions left, want it gone", err, len(hist))
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) || len(hist) != len(tc.statuses) {
				t.Fatalf("err = %v, %d revisions left, want %q and nothing removed", err, len(hist), tc.want)
			}
		})
	}
}
