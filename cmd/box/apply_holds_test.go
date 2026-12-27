package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"go.yaml.in/yaml/v3"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	chartutil "helm.sh/helm/v4/pkg/chart/v2/util"
	"k8s.io/client-go/kubernetes/scheme"

	"github.com/swizzin/s5n/internal/authelia"
	"k8s.io/apimachinery/pkg/types"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/platform"
	"github.com/swizzin/s5n/internal/release"
	"github.com/swizzin/s5n/internal/say"
	"github.com/swizzin/s5n/internal/setup"
	"github.com/swizzin/s5n/internal/snapshot"
	"github.com/swizzin/s5n/internal/update"
)

type object = map[string]any

const applyHost = "box.example.com"

type memoryAPI struct {
	mu      sync.Mutex
	objects map[string]object
	version int
}

var memoryKinds = map[string][]object{
	"v1": {
		{"name": "namespaces", "kind": "Namespace"},
		{"name": "nodes", "kind": "Node"},
		{"name": "persistentvolumes", "kind": "PersistentVolume"},
		{"name": "persistentvolumeclaims", "kind": "PersistentVolumeClaim", "namespaced": true},
		{"name": "secrets", "kind": "Secret", "namespaced": true},
		{"name": "services", "kind": "Service", "namespaced": true},
		{"name": "configmaps", "kind": "ConfigMap", "namespaced": true},
		{"name": "pods", "kind": "Pod", "namespaced": true},
	},
	"apps/v1":                      {{"name": "statefulsets", "kind": "StatefulSet", "namespaced": true}},
	"cert-manager.io/v1":           {{"name": "certificates", "kind": "Certificate", "namespaced": true}},
	"gateway.networking.k8s.io/v1": {{"name": "gateways", "kind": "Gateway", "namespaced": true}},
}

func (m *memoryAPI) put(path string, obj object) object {
	m.version++
	meta, _ := obj["metadata"].(object)
	if meta == nil {
		meta = object{}
		obj["metadata"] = meta
	}
	meta["resourceVersion"] = fmt.Sprint(m.version)
	meta["uid"] = path
	if _, after, ok := strings.Cut(path, "/namespaces/"); ok {
		if namespace, _, ok := strings.Cut(after, "/"); ok {
			meta["namespace"] = namespace
		}
	}
	if strings.Contains(path, "/statefulsets/") {
		meta["generation"] = 1
		obj["status"] = object{"observedGeneration": 1, "replicas": 1, "readyReplicas": 1, "updatedReplicas": 1, "currentReplicas": 1, "availableReplicas": 1}
	}
	m.objects[path] = obj
	return obj
}

func sendWatch(w http.ResponseWriter, items []object, list, apiVersion string, version int) {
	w.Header().Set("Content-Type", "application/json")
	events := json.NewEncoder(w)
	for _, obj := range items {
		_ = events.Encode(object{"type": "ADDED", "object": obj})
	}
	_ = events.Encode(object{"type": "BOOKMARK", "object": object{"kind": list, "apiVersion": apiVersion, "metadata": object{
		"resourceVersion": fmt.Sprint(version), "annotations": object{"k8s.io/initial-events-end": "true"},
	}}})
	w.(http.Flusher).Flush()
}

func discovery(path string) (int, object) {
	switch path {
	case "/version":
		return 200, object{"major": "1", "minor": "34", "gitVersion": "v1.34.0"}
	case "/openapi/v3":
		return 200, object{"paths": object{"apis/apps/v1": object{"serverRelativeURL": "/openapi/v3/apis/apps/v1"}}}
	case "/openapi/v3/apis/apps/v1":
		return 200, object{"openapi": "3.0.0", "info": object{"title": "memory", "version": "1"}, "paths": object{
			"/apis/apps/v1/namespaces/{namespace}/statefulsets/{name}": object{"patch": object{
				"parameters":                      []object{{"name": "fieldValidation", "in": "query"}},
				"responses":                       object{},
				"x-kubernetes-group-version-kind": object{"group": "apps", "version": "v1", "kind": "StatefulSet"},
			}},
		}}
	case "/api":
		return 200, object{"kind": "APIVersions", "versions": []string{"v1"}}
	case "/apis":
		var groups []object
		for gv := range memoryKinds {
			if group, version, ok := strings.Cut(gv, "/"); ok {
				v := object{"groupVersion": gv, "version": version}
				groups = append(groups, object{"name": group, "versions": []object{v}, "preferredVersion": v})
			}
		}
		return 200, object{"kind": "APIGroupList", "apiVersion": "v1", "groups": groups}
	}
	if kinds, ok := memoryKinds[strings.TrimPrefix(strings.TrimPrefix(path, "/apis/"), "/api/")]; ok {
		return 200, object{"kind": "APIResourceList", "groupVersion": strings.TrimPrefix(strings.TrimPrefix(path, "/apis/"), "/api/"), "resources": kinds}
	}
	if strings.HasSuffix(path, "/selfsubjectaccessreviews") {
		return http.StatusCreated, object{"kind": "SelfSubjectAccessReview", "apiVersion": "authorization.k8s.io/v1", "status": object{"allowed": false}}
	}
	return 0, nil
}

func (m *memoryAPI) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	m.mu.Lock()
	defer m.mu.Unlock()
	answer := func(code int, body any) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(body)
	}
	missing := func() {
		answer(http.StatusNotFound, object{"kind": "Status", "apiVersion": "v1", "status": "Failure", "reason": "NotFound", "code": 404})
	}
	path := strings.TrimSuffix(r.URL.Path, "/")
	if code, body := discovery(path); code != 0 {
		answer(code, body)
		return
	}
	last := path[strings.LastIndex(path, "/")+1:]
	list, apiVersion := "", ""
	for gv, kinds := range memoryKinds {
		for _, kind := range kinds {
			if kind["name"] == last {
				list, apiVersion = kind["kind"].(string), gv
			}
		}
	}
	var body object
	if r.Method != http.MethodGet {
		var err error
		if body, err = requestObject(r); err != nil {
			answer(http.StatusBadRequest, object{"kind": "Status", "status": "Failure", "message": err.Error(), "code": 400})
			return
		}
	}
	scale := strings.HasSuffix(path, "/scale")
	path = strings.TrimSuffix(path, "/scale")
	have, found := m.objects[path]
	switch {
	case list != "" && r.Method == http.MethodGet:
		selector := r.URL.Query().Get("labelSelector")
		all := !strings.Contains(path, "/namespaces/")
		items := []object{}
		for at, obj := range m.objects {
			under := strings.HasPrefix(at, path+"/") || (all && strings.HasSuffix(at[:strings.LastIndex(at, "/")], "/"+last))
			if under && labelled(obj, selector) {
				items = append(items, obj)
			}
		}
		if r.URL.Query().Get("watch") != "" {
			sendWatch(w, items, list, apiVersion, m.version)
			m.mu.Unlock()
			<-r.Context().Done()
			m.mu.Lock()
			return
		}
		answer(200, object{"kind": list + "List", "apiVersion": apiVersion, "metadata": object{"resourceVersion": fmt.Sprint(m.version)}, "items": items})
	case list != "" && r.Method == http.MethodPost:
		name, _ := body["metadata"].(object)["name"].(string)
		answer(http.StatusCreated, m.put(path+"/"+name, body))
	case scale && found:
		if r.Method == http.MethodPut {
			have["spec"].(object)["replicas"] = body["spec"].(object)["replicas"]
			m.put(path, have)
		}
		answer(200, object{"kind": "Scale", "apiVersion": "autoscaling/v1", "metadata": have["metadata"], "spec": object{"replicas": have["spec"].(object)["replicas"]}})
	case r.Method == http.MethodGet && found:
		answer(200, have)
	case r.Method == http.MethodPatch && found && r.Header.Get("Content-Type") == string(types.MergePatchType):
		mergePatch(have, body)
		answer(200, m.put(path, have))
	case r.Method == http.MethodPatch, r.Method == http.MethodPut:
		answer(200, m.put(path, body))
	case r.Method == http.MethodDelete && found:
		delete(m.objects, path)
		answer(200, object{"kind": "Status", "apiVersion": "v1", "status": "Success"})
	default:
		missing()
	}
}

func mergePatch(into, patch object) {
	for key, value := range patch {
		child, isObject := value.(object)
		old, _ := into[key].(object)
		switch {
		case value == nil:
			delete(into, key)
		case isObject && old != nil:
			mergePatch(old, child)
		default:
			into[key] = value
		}
	}
}

func requestObject(r *http.Request) (object, error) {
	data, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	if strings.Contains(r.Header.Get("Content-Type"), "protobuf") {
		obj, _, err := scheme.Codecs.UniversalDeserializer().Decode(data, nil, nil)
		if err != nil {
			return nil, err
		}
		if data, err = json.Marshal(obj); err != nil {
			return nil, err
		}
	}
	var body object
	err = yaml.Unmarshal(data, &body)
	return body, err
}

func labelled(obj object, selector string) bool {
	labels, _ := obj["metadata"].(object)["labels"].(object)
	for want := range strings.SplitSeq(selector, ",") {
		key, value, ok := strings.Cut(want, "=")
		if ok && fmt.Sprint(labels[key]) != value {
			return false
		}
	}
	return true
}

type applyBox struct {
	api    *memoryAPI
	chart  release.Chart
	flags  *applyFlags
	values string
	record string
	state  update.FileState
	out    *strings.Builder
}

func newApplyBox(t *testing.T) *applyBox {
	t.Helper()
	dir := t.TempDir()
	api := &memoryAPI{objects: map[string]object{}}
	server := httptest.NewServer(api)
	t.Cleanup(func() { server.CloseClientConnections(); server.Close() })
	write := func(name, text string) string {
		path := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
			t.Fatal(err)
		}
		return path
	}
	kubeconfig := write("kubeconfig", fmt.Sprintf(`apiVersion: v1
kind: Config
current-context: memory
clusters: [{name: memory, cluster: {server: "%s"}}]
contexts: [{name: memory, context: {cluster: memory, user: memory}}]
users: [{name: memory, user: {}}]
`, server.URL))
	grant := write("grant.yaml", fmt.Sprintf(`namespace: testbox
login: alice
global: {puid: %d, pgid: %d}
storage:
  data: {path: %s/data}
  config: {path: %s/config}
gateway:
  host: box.example.com
  parentRef: {name: s5n, namespace: s5n-gateway}
networkPolicy: {enabled: true}
allow: [all]
`, os.Getuid(), os.Getgid(), dir, dir))
	write("data/media/keep", "")
	write("config/plex/plex.db", "library")
	api.put("/api/v1/namespaces/testbox", object{"kind": "Namespace", "apiVersion": "v1", "metadata": object{"name": "testbox"}})
	api.put("/apis/gateway.networking.k8s.io/v1/namespaces/s5n-gateway/gateways/s5n", object{
		"kind": "Gateway", "apiVersion": "gateway.networking.k8s.io/v1", "metadata": object{"name": "s5n", "namespace": "s5n-gateway"},
		"spec":   object{"listeners": []object{{"name": platform.ListenerName(applyHost), "protocol": "HTTPS"}}},
		"status": object{"addresses": []object{{"value": "192.0.2.1"}}},
	})
	api.put("/api/v1/namespaces/envoy/services/proxy", object{
		"kind": "Service", "apiVersion": "v1", "metadata": object{"name": "proxy", "namespace": "envoy"},
		"spec": object{"type": "LoadBalancer"}, "status": object{"loadBalancer": object{"ingress": []object{{"ip": "192.0.2.1"}}}},
	})

	api.put("/apis/cert-manager.io/v1/namespaces/s5n-gateway/certificates/"+platform.CertificateName(applyHost), object{
		"kind": "Certificate", "apiVersion": "cert-manager.io/v1", "metadata": object{"name": platform.CertificateName(applyHost), "namespace": "s5n-gateway"},
	})
	api.put("/api/v1/namespaces/"+authelia.SystemNamespace+"/configmaps/"+authelia.ConfigMapName, object{
		"kind": "ConfigMap", "apiVersion": "v1", "metadata": object{"name": authelia.ConfigMapName, "namespace": authelia.SystemNamespace},
		"data": object{authelia.ConfigFile: "access_control:\n  rules:\n    - domain: " + applyHost + "\n      policy: one_factor\n"},
	})

	api.put("/api/v1/namespaces/testbox/configmaps/s5n-wiring", object{
		"kind": "ConfigMap", "apiVersion": "v1", "metadata": object{"name": "s5n-wiring", "namespace": "testbox"},
		"data": object{"status.json": `{"status": "ok", "startedAt": "2999-01-01T00:00:00Z"}`},
	})

	b := &applyBox{api: api, values: filepath.Join(dir, "values.yaml"), record: filepath.Join(dir, "cluster.json"), out: &strings.Builder{}}
	b.state = update.FileState{Path: update.FilePath(b.record)}
	if err := (bootstrap.FilesystemRecords{Path: b.record}).Save(&bootstrap.Record{
		Source: bootstrap.SourceExternal, NetworkPolicyProved: true,
		Platform: bootstrap.PlatformConfig{GatewayAPI: bootstrap.ModeExternal, LoadBalancer: bootstrap.ModeExternal, Gateway: bootstrap.ModeExternal, CertManager: bootstrap.ModeExternal},
	}); err != nil {
		t.Fatal(err)
	}
	b.chart = heldAppChart(t)
	fs := flag.NewFlagSet("apply", flag.ContinueOnError)
	b.flags = addApplyFlags(fs)
	if err := fs.Parse([]string{"--grant", grant, "--values", b.values, "--kubeconfig", kubeconfig}); err != nil {
		t.Fatal(err)
	}
	b.flags.pathsInNode = true
	return b
}

func heldAppChart(t *testing.T) release.Chart {
	t.Helper()
	ch, err := loader.LoadDir("../../internal/update/testdata/playback-chart")
	if err != nil {
		t.Fatal(err)
	}
	ch.Metadata.Version = "0.9.0"
	out := release.Chart{Ref: "test", Name: ch.Metadata.Name, Version: "0.9.0", AppVersion: "0.9.0", Schema: ch.Schema}
	for _, f := range ch.Raw {
		if f.Name == "values.yaml" {
			out.Values = f.Data
		}
	}
	for _, f := range ch.Files {
		switch f.Name {
		case "variants.yaml":
			f.Data = []byte(strings.Replace(string(f.Data), "tag: 1.0.0", "tag: 2.0.0", 1))
			out.Variants = f.Data
		case "catalog.yaml":
			out.Catalog = f.Data
		}
	}
	for _, f := range ch.Templates {
		f.Data = []byte(strings.Replace(string(f.Data), "spec:\n", "spec:\n  replicas: 1\n  selector: {matchLabels: {s5n.io/app: {{ $name }}}}\n", 1))
	}
	path, err := chartutil.Save(ch, t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out.Archive, err = os.ReadFile(path); err != nil {
		t.Fatal(err)
	}
	return out
}

func (b *applyBox) apply(t *testing.T, values string) error {
	t.Helper()
	if err := os.WriteFile(b.values, []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	b.out.Reset()
	_, err := applyRoot(ctx, b.flags, b.record, setup.NetResolver{}, true, &say.Plain{W: b.out}, &b.chart)
	return err
}

func (b *applyBox) plexImage(t *testing.T) string {
	t.Helper()
	b.api.mu.Lock()
	defer b.api.mu.Unlock()
	set, ok := b.api.objects["/apis/apps/v1/namespaces/testbox/statefulsets/plex"]
	if !ok {
		t.Fatal("plex has no StatefulSet")
	}
	pod := set["spec"].(object)["template"].(object)["spec"].(object)
	return pod["containers"].([]any)[0].(object)["image"].(string)
}

func TestApplyEndsThePlaybackHoldOfTheAppItMoves(t *testing.T) {
	held := snapshot.ImageRef{Repository: "registry.example.com/seedbox/plex", Tag: "1.0.0", Digest: holdDigestA}
	b := newApplyBox(t)
	if err := b.apply(t, "apps: {plex: {enabled: true, image: {tag: 1.0.0, digest: \""+holdDigestA+"\"}}}\n"); err != nil {
		t.Fatalf("install: %v\n%s", err, b.out)
	}
	first := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	record := update.State{Playback: []update.PlaybackHold{
		{App: "plex", FirstHeld: first, Target: "0.9.0", Image: held},
		{App: "jellyfin", FirstHeld: first, Target: "0.9.1", Whole: true},
	}}
	if err := b.state.Save(record); err != nil {
		t.Fatal(err)
	}
	if got := b.plexImage(t); !strings.Contains(got, ":1.0.0@") {
		t.Fatalf("plex runs %s before the apply, want the held 1.0.0", got)
	}

	if err := b.apply(t, "apps: {plex: {enabled: true}}\n"); err != nil {
		t.Fatalf("box apply: %v\n%s", err, b.out)
	}
	if got := b.plexImage(t); !strings.Contains(got, ":2.0.0@") {
		t.Fatalf("plex runs %s after the apply, want the release's 2.0.0", got)
	}
	got, err := b.state.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Playback) != 1 || got.Playback[0].App != "jellyfin" || !got.Playback[0].FirstHeld.Equal(first) {
		t.Fatalf("Playback = %+v, want only jellyfin's hold on the next release", got.Playback)
	}
}

func TestAFailedWiringRunStillEndsThePlaybackHold(t *testing.T) {
	broken := errors.New("wiring failed")
	for name, tc := range map[string]struct {
		res  release.Result
		left int
	}{
		"the apps moved":        {release.Result{ChartVersion: "0.9.0"}, 0},
		"nothing was installed": {release.Result{}, 1},
	} {
		t.Run(name, func(t *testing.T) {
			record := filepath.Join(t.TempDir(), "cluster.json")
			state := update.FileState{Path: update.FilePath(record)}
			if err := state.Save(update.State{Playback: []update.PlaybackHold{{App: "plex", Target: "0.9.0"}}}); err != nil {
				t.Fatal(err)
			}
			apply := playbackSettler{&say.Plain{W: io.Discard}, record}.wrap(func(context.Context, release.Options) (release.Result, error) { return tc.res, broken })
			if _, err := apply(t.Context(), release.Options{}); !errors.Is(err, broken) {
				t.Fatalf("err = %v, want the apply's own", err)
			}
			got, err := state.Load()
			if err != nil || len(got.Playback) != tc.left {
				t.Fatalf("Playback = %+v, err %v; want %d left", got.Playback, err, tc.left)
			}
		})
	}
}
