package release

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"helm.sh/helm/v4/pkg/action"
	chartcommon "helm.sh/helm/v4/pkg/chart/common"
	chartv2 "helm.sh/helm/v4/pkg/chart/v2"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	helmkube "helm.sh/helm/v4/pkg/kube"
	kubefake "helm.sh/helm/v4/pkg/kube/fake"
	"helm.sh/helm/v4/pkg/release/common"
	v1release "helm.sh/helm/v4/pkg/release/v1"
	"helm.sh/helm/v4/pkg/storage"
	"helm.sh/helm/v4/pkg/storage/driver"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/cli-runtime/pkg/resource"
	k8sfake "k8s.io/client-go/kubernetes/fake"
	k8sscheme "k8s.io/client-go/kubernetes/scheme"
	restfake "k8s.io/client-go/rest/fake"

	"github.com/swizzin/s5n/internal/procid"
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

func TestHelmStateCarriesTheDeployedValues(t *testing.T) {
	h := helmWithReleases(t)
	config := map[string]any{
		"auth": map[string]any{"edge": true},
		"apps": map[string]any{"plex": map[string]any{"enabled": true, "port": 32400}},
	}
	rel := &v1release.Release{
		Name:      h.Release,
		Namespace: h.Namespace,
		Version:   2,
		Info:      &v1release.Info{Status: common.StatusDeployed},
		Chart: &chartv2.Chart{
			Metadata: &chartv2.Metadata{Name: "s5n", Version: "0.8.2", AppVersion: "0.8.2", APIVersion: "v2"},
		},
		Config: config,
	}
	if err := h.cfg.Releases.Create(rel); err != nil {
		t.Fatalf("store release: %v", err)
	}
	state, err := h.State(context.Background())
	if err != nil {
		t.Fatalf("State: %v", err)
	}
	got, _ := state.Values["apps"].(map[string]any)["plex"].(map[string]any)
	auth, _ := state.Values["auth"].(map[string]any)
	if got == nil || got["enabled"] != true || auth["edge"] != true ||
		(got["port"] != 32400 && got["port"] != float64(32400)) {
		t.Fatalf("State.Values = %#v, want the deployed release's own values", state.Values)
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

// TestHelmReceiptReadsMissingZeroAndPositiveDuration: a missing duration is accepted
// with HasDuration false, a present zero keeps HasDuration true and displays 0s, and
// a positive current receipt reads its duration.
func TestHelmReceiptReadsDurationShapes(t *testing.T) {
	cases := []struct {
		name        string
		body        string
		hasDuration bool
		duration    time.Duration
	}{
		{
			"missing",
			`{"status":"ok","startedAt":"2026-01-01T00:00:00Z","steps":[{"name":"publish","result":"ok"}]}`,
			false, 0,
		},
		{
			"zero",
			`{"status":"ok","startedAt":"2026-01-01T00:00:00Z","durationSeconds":0,"steps":[{"name":"publish","result":"ok"}]}`,
			true, 0,
		},
		{
			"positive",
			`{"status":"ok","startedAt":"2026-01-01T00:00:00Z","durationSeconds":12,"steps":[{"name":"publish","result":"ok"}]}`,
			true, 12 * time.Second,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h := helmWithReleases(t)
			cm := &corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: h.Release + "-wiring", Namespace: h.Namespace},
				Data:       map[string]string{"status.json": tc.body},
			}
			if _, err := h.cs.CoreV1().ConfigMaps(h.Namespace).Create(context.Background(), cm, metav1.CreateOptions{}); err != nil {
				t.Fatal(err)
			}
			rec, err := h.Receipt(context.Background())
			if err != nil {
				t.Fatalf("Receipt: %v", err)
			}
			if rec.HasDuration != tc.hasDuration || rec.Duration != tc.duration || rec.Status != "ok" || len(rec.Steps) != 1 {
				t.Fatalf("Receipt = %+v, want HasDuration %v, Duration %s, ok and one step", rec, tc.hasDuration, tc.duration)
			}
		})
	}
}

func TestClearFailedInstallRemovesOnlyWhatNeverRan(t *testing.T) {
	for name, tc := range map[string]struct {
		statuses []common.Status
		age      time.Duration
		alone    bool
		want     string
	}{
		"failed first install":    {statuses: []common.Status{common.StatusFailed}},
		"interrupted long ago":    {statuses: []common.Status{common.StatusPendingInstall}, age: 2 * time.Hour},
		"may still be running":    {statuses: []common.Status{common.StatusPendingInstall}, want: "may still be installing"},
		"no other run":            {statuses: []common.Status{common.StatusPendingInstall}, alone: true},
		"a revision ran":          {statuses: []common.Status{common.StatusSuperseded, common.StatusFailed}, want: "roll back to revision 1"},
		"deployed":                {statuses: []common.Status{common.StatusDeployed}, want: "not a failed first install"},
		"nothing to clear at all": {want: "not a failed first install"},
	} {
		t.Run(name, func(t *testing.T) {
			h := helmWithReleases(t)
			h.cfg.KubeClient = &kubefake.PrintingKubeClient{Out: io.Discard}
			h.Alone = tc.alone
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

func TestUpgradeAfterAKilledRun(t *testing.T) {
	chart := &chartv2.Chart{Metadata: &chartv2.Metadata{Name: "s5n", Version: "0.4.0", APIVersion: "v2"}}
	path, err := chartutil.Save(chart, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	archive, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, status := range []common.Status{common.StatusPendingUpgrade, common.StatusPendingRollback} {
		t.Run(string(status), func(t *testing.T) {
			h := helmLeftPending(t, chart, status)
			upgrade := func() (int, error) {
				return h.Upgrade(context.Background(), Chart{Ref: "test", Archive: archive}, map[string]any{})
			}
			if _, err := upgrade(); err == nil || !strings.Contains(err.Error(), "in progress") {
				t.Fatalf("Upgrade beside another run = %v, want Helm's refusal", err)
			}
			h.Alone = true
			if rev, err := upgrade(); err != nil || rev != 3 {
				t.Fatalf("Upgrade = %d, %v, want revision 3", rev, err)
			}
			state, err := h.State(context.Background())
			if err != nil || state.Revision != 3 || !state.Deployed() {
				t.Fatalf("State = %+v, %v", state, err)
			}
		})
	}
}

// helmLeftPending is a deployed release whose next revision a run never finished.
func helmLeftPending(t *testing.T, chart *chartv2.Chart, status common.Status) *Helm {
	t.Helper()
	h := helmWithReleases(t)
	h.cfg.KubeClient = &kubefake.PrintingKubeClient{Out: io.Discard}
	h.cfg.Capabilities = chartcommon.DefaultCapabilities
	h.SkipHooks = true
	for i, s := range []common.Status{common.StatusDeployed, status} {
		if err := h.cfg.Releases.Create(&v1release.Release{
			Name: h.Release, Namespace: h.Namespace, Version: i + 1,
			Info: &v1release.Info{Status: s, LastDeployed: time.Now()}, Chart: chart,
		}); err != nil {
			t.Fatal(err)
		}
	}
	return h
}

type leftoverKube struct {
	kubefake.PrintingKubeClient
	live    map[string]map[string]string
	deleted []string
}

func (k *leftoverKube) Build(r io.Reader, _ bool) (helmkube.ResourceList, error) {
	raw, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	var out helmkube.ResourceList
	for _, name := range strings.Fields(string(raw)) {
		if name == "unserved" {
			return nil, fmt.Errorf("build: %w", &meta.NoKindMatchError{GroupKind: schema.GroupKind{Kind: "HTTPRoute"}})
		}
		gvk := schema.GroupVersionKind{Version: "v1", Kind: "ConfigMap"}
		out = append(out, &resource.Info{Name: name, Namespace: "testbox", Mapping: &meta.RESTMapping{
			Resource: gvk.GroupVersion().WithResource("configmaps"), GroupVersionKind: gvk, Scope: meta.RESTScopeNamespace},
			Client: &restfake.RESTClient{
				NegotiatedSerializer: k8sscheme.Codecs.WithoutConversion(), GroupVersion: gvk.GroupVersion(), VersionedAPIPath: "/api/v1",
				Client: restfake.CreateHTTPClient(k.get(name)),
			}})
	}
	return out, nil
}

func (k *leftoverKube) get(name string) func(*http.Request) (*http.Response, error) {
	return func(*http.Request) (*http.Response, error) {
		var body any = &corev1.ConfigMap{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "ConfigMap"}, ObjectMeta: metav1.ObjectMeta{Name: name, Annotations: k.live[name]}}
		code := http.StatusOK
		if name == "unread" {
			return nil, errors.New("no answer")
		}
		if _, ok := k.live[name]; !ok {
			body, code = &metav1.Status{TypeMeta: metav1.TypeMeta{APIVersion: "v1", Kind: "Status"}, Status: metav1.StatusFailure, Reason: metav1.StatusReasonNotFound, Code: http.StatusNotFound}, http.StatusNotFound
		}
		raw, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		return &http.Response{StatusCode: code, Header: http.Header{"Content-Type": {"application/json"}}, Body: io.NopCloser(bytes.NewReader(raw))}, nil
	}
}

func (k *leftoverKube) Delete(list helmkube.ResourceList, _ metav1.DeletionPropagation) (*helmkube.Result, []error) {
	for _, info := range list {
		k.deleted = append(k.deleted, info.Name)
	}
	return &helmkube.Result{}, nil
}

func TestAnInstallRemovesWhatAFailedOneLeft(t *testing.T) {
	ours := map[string]string{"meta.helm.sh/release-name": ReleaseName, "meta.helm.sh/release-namespace": "testbox"}
	kept := map[string]string{"meta.helm.sh/release-name": ReleaseName, "meta.helm.sh/release-namespace": "testbox", helmkube.ResourcePolicyAnno: helmkube.KeepPolicy}
	kc := &leftoverKube{PrintingKubeClient: kubefake.PrintingKubeClient{Out: io.Discard}, live: map[string]map[string]string{
		"sonarr": ours, "navidrome": ours, "keys": kept, "theirs": {}, "old": ours}}
	h := helmWithReleases(t)
	h.cfg.KubeClient = kc
	for i, r := range []struct {
		status   common.Status
		manifest string
	}{
		{common.StatusSuperseded, "sonarr old"},
		{common.StatusFailed, "unserved\n---\nsonarr unread navidrome keys theirs gone"},
		{common.StatusDeployed, "sonarr"},
	} {
		if err := h.cfg.Releases.Create(&v1release.Release{Name: h.Release, Namespace: h.Namespace, Version: i + 1,
			Info: &v1release.Info{Status: r.status}, Manifest: r.manifest}); err != nil {
			t.Fatal(err)
		}
	}
	if err := h.removeLeftovers("sonarr"); err == nil || !strings.Contains(err.Error(), "unread") || strings.Contains(err.Error(), "HTTPRoute") {
		t.Errorf("the problems are %v, want the object that can't be read alone", err)
	}
	if len(kc.deleted) != 1 || kc.deleted[0] != "navidrome" {
		t.Errorf("deleted %v, want navidrome alone: not what is installed, kept, somebody else's or gone", kc.deleted)
	}
}

func TestStateNamesAnUpdateThatDidNotFinish(t *testing.T) {
	for name, tc := range map[string]struct {
		status common.Status
		chart  string
		label  string
		want   string
	}{
		"a killed update":              {status: common.StatusPendingUpgrade, chart: "0.5.0", label: "true", want: "0.5.0"},
		"one an older box started":     {status: common.StatusPendingUpgrade, chart: "0.5.0", want: "0.5.0"},
		"a killed update of a pin":     {status: common.StatusPendingUpgrade, chart: "0.4.0", label: "true", want: "0.4.0"},
		"a killed apply":               {status: common.StatusPendingUpgrade, chart: "0.4.0"},
		"an update that failed":        {status: common.StatusFailed, chart: "0.5.0", label: "true"},
		"a rollback Helm did not end":  {status: common.StatusPendingRollback, chart: "0.3.0"},
		"nothing after the deployment": {},
	} {
		t.Run(name, func(t *testing.T) {
			h := helmWithReleases(t)
			storedRelease(t, h, 1, common.StatusDeployed, "0.4.0")
			if tc.chart != "" {
				storedRelease(t, h, 2, tc.status, tc.chart)
			}
			if tc.label != "" {
				last, err := h.cfg.Releases.Last(h.Release)
				if err != nil {
					t.Fatal(err)
				}
				rel := last.(*v1release.Release)
				rel.Labels = map[string]string{updateLabel: tc.label}
				if err := h.cfg.Releases.Update(rel); err != nil {
					t.Fatal(err)
				}
			}
			state, err := h.State(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if state.UnfinishedUpdate != tc.want || state.ChartVersion != "0.4.0" {
				t.Fatalf("UnfinishedUpdate = %q on %s, want %q on 0.4.0", state.UnfinishedUpdate, state.ChartVersion, tc.want)
			}
		})
	}
}

func TestStateNamesTheCommandThatDidNotFinish(t *testing.T) {
	for name, tc := range map[string]struct {
		status   common.Status
		labels   map[string]string
		updating bool
		age      time.Duration
		alone    bool
		want     Unfinished
	}{
		"a killed apply":                  {status: common.StatusPendingUpgrade, labels: map[string]string{processLabel: "boot.1.1"}, want: Unfinished{Command: CommandApply, Resume: true}},
		"a killed update":                 {status: common.StatusPendingUpgrade, labels: map[string]string{updateLabel: "true", processLabel: "boot.1.1"}, want: Unfinished{Command: CommandUpdate}},
		"a killed update, in box update":  {status: common.StatusPendingUpgrade, labels: map[string]string{updateLabel: "true", processLabel: "boot.1.1"}, updating: true, want: Unfinished{Command: CommandUpdate, Resume: true}},
		"an apply that is still going":    {status: common.StatusPendingUpgrade, labels: map[string]string{processLabel: procid.This()}, want: Unfinished{Command: CommandApply, Running: true}},
		"one an older box is still at":    {status: common.StatusPendingUpgrade, want: Unfinished{Command: CommandApply, Running: true}},
		"one an older box left":           {status: common.StatusPendingUpgrade, age: 2 * time.Hour, want: Unfinished{Command: CommandApply}},
		"one an older box left, alone":    {status: common.StatusPendingUpgrade, age: 2 * time.Hour, alone: true, want: Unfinished{Command: CommandApply, Resume: true}},
		"an apply that failed":            {status: common.StatusFailed},
		"a rollback Helm may still be at": {status: common.StatusPendingRollback},
	} {
		t.Run(name, func(t *testing.T) {
			h := helmWithReleases(t)
			h.Updating, h.Alone = tc.updating, tc.alone
			storedRelease(t, h, 1, common.StatusDeployed, "0.4.0")
			storedRelease(t, h, 2, tc.status, "0.4.0")
			last, err := h.cfg.Releases.Last(h.Release)
			if err != nil {
				t.Fatal(err)
			}
			rel := last.(*v1release.Release)
			rel.Labels = tc.labels
			rel.Info.LastDeployed = time.Now().Add(-tc.age)
			if err := h.cfg.Releases.Update(rel); err != nil {
				t.Fatal(err)
			}
			state, err := h.State(t.Context())
			if err != nil {
				t.Fatal(err)
			}
			if state.Unfinished != tc.want {
				t.Errorf("Unfinished = %+v, want %+v", state.Unfinished, tc.want)
			}
		})
	}
}

func TestUpgradeBesideAnotherRunClearsOnlyADeadOne(t *testing.T) {
	for name, tc := range map[string]struct {
		status  common.Status
		process string
		cleared bool
	}{
		"a killed apply":                         {status: common.StatusPendingUpgrade, process: "boot.1.1", cleared: true},
		"an apply that is still going":           {status: common.StatusPendingUpgrade, process: procid.This()},
		"a rollback with a label Helm copied":    {status: common.StatusPendingRollback, process: "boot.1.1"},
		"an apply by a box that left no process": {status: common.StatusPendingUpgrade},
	} {
		t.Run(name, func(t *testing.T) {
			h := helmWithReleases(t)
			storedRelease(t, h, 1, common.StatusDeployed, "0.4.0")
			storedRelease(t, h, 2, tc.status, "0.4.0")
			last, err := h.cfg.Releases.Last(h.Release)
			if err != nil {
				t.Fatal(err)
			}
			rel := last.(*v1release.Release)
			rel.Labels = map[string]string{processLabel: tc.process}
			if err := h.cfg.Releases.Update(rel); err != nil {
				t.Fatal(err)
			}
			if err := h.failUnfinished(); err != nil {
				t.Fatal(err)
			}
			if last, err = h.cfg.Releases.Last(h.Release); err != nil {
				t.Fatal(err)
			}
			if got := last.(*v1release.Release).Info.Status == common.StatusFailed; got != tc.cleared {
				t.Errorf("cleared %v, want %v", got, tc.cleared)
			}
		})
	}
}
