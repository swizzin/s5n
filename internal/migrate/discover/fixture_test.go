package discover

import (
	"context"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"sort"
	"strings"
	"testing"
	"testing/fstest"
	"time"

	"go.yaml.in/yaml/v3"

	"github.com/swizzin/s5n/internal/admission"
	"github.com/swizzin/s5n/internal/migrate/plan"
	"github.com/swizzin/s5n/internal/migrate/sqlitedb"
)

type fixture struct {
	manifests fstest.MapFS
	files     fstest.MapFS
	next      int
	// variants is the chart's blessed image list, handed to discovery as a
	// caller with a chart hands it over. Nil is a box given no chart.
	variants []byte
	// categories is the chart's directory for each instance, handed over with
	// the variants. Nil is a read that could not ask the chart what box would
	// call a library directory.
	categories map[string]string
	// dataPath is --data-path: the root the person named for a source with no
	// download client to name it.
	dataPath string
	// askDataRoot answers that question; nil is a run with no terminal to ask.
	askDataRoot func(defaultRoot string) (string, error)
	// device says which paths share a filesystem; nil puts every fixture path on
	// one filesystem.
	device func(path string) (uint64, error)
	// rootDir resolves computed roots against the host's filesystem; nil keeps
	// fixture paths as written, since the fixture's hosts do not exist.
	rootDir func(path string) string
}

func newFixture(t *testing.T) *fixture {
	t.Helper()
	return &fixture{manifests: fstest.MapFS{}, files: fstest.MapFS{}}
}

type mount struct {
	volume, path, host string
}

type appSpec struct {
	name      string
	namespace string
	// kind is the object discovery reads it from: a StatefulSet when empty, or
	// a Deployment, a DaemonSet, an ownerless ReplicaSet or a bare Pod.
	kind  string
	image string
	port  int
	// mounts are host-backed volumes; emptyDirs are the ones that hold nothing
	// worth migrating.
	mounts    []mount
	emptyDirs []mount
	// podLabels is what a Service selects by; nil means app.kubernetes.io/name.
	podLabels map[string]string
	// replicas is the count the workload asks for, nil for what the API server
	// defaults (one).
	replicas *int
	// owner makes the object a pod template something above it owns, which is
	// never a workload of its own.
	owner *ownerRef
	// podIP is the address the object answered on, written into a pod's status.
	// A workload's own pods are separate objects (fixture.pod).
	podIP string
	// env is the container's literal environment, where a linuxserver image
	// takes the account it runs as (PUID, PGID).
	env map[string]string
	// user is the pod's securityContext, nil when it names none.
	user *podUser
}

// podUser is the uid:gid a fixture pod's securityContext pins.
type podUser struct{ uid, gid int }

// ownerRef is the object above a fixture workload.
type ownerRef struct {
	kind, name string
}

func (f *fixture) app(t *testing.T, spec appSpec) {
	t.Helper()
	if spec.namespace == "" {
		spec.namespace = "media"
	}
	kind := spec.kind
	if kind == "" {
		kind = "StatefulSet"
	}
	labels := spec.podLabels
	if labels == nil {
		labels = map[string]string{"app.kubernetes.io/name": spec.name}
	}
	var b strings.Builder
	fmt.Fprintf(&b, "apiVersion: %s\nkind: %s\nmetadata:\n  name: %s\n  namespace: %s\n",
		groupOf(kind), kind, spec.name, spec.namespace)
	if spec.owner != nil {
		fmt.Fprintf(&b, "  ownerReferences:\n    - apiVersion: apps/v1\n      kind: %s\n      name: %s\n",
			spec.owner.kind, spec.owner.name)
	}
	// A bare Pod is its own template: its labels and its spec are the object's.
	if kind == "Pod" {
		fmt.Fprintf(&b, "  labels:\n%s\n", labelsYAML(labels, "    "))
		b.WriteString("spec:\n")
		f.writePod(&b, "  ", spec)
	} else {
		b.WriteString("spec:\n")
		if kind == "StatefulSet" {
			fmt.Fprintf(&b, "  serviceName: %s\n", spec.name)
		}
		fmt.Fprintf(&b, "  selector:\n    matchLabels:\n%s\n", labelsYAML(labels, "      "))
		if spec.replicas != nil {
			fmt.Fprintf(&b, "  replicas: %d\n", *spec.replicas)
		}
		fmt.Fprintf(&b, "  template:\n    metadata:\n      labels:\n%s\n    spec:\n",
			labelsYAML(labels, "        "))
		f.writePod(&b, "      ", spec)
	}
	if spec.podIP != "" {
		fmt.Fprintf(&b, "status:\n  podIP: %s\n", spec.podIP)
	}
	f.object(t, spec.name, b.String())
}

// writePod writes the containers and volumes of one pod spec at an indentation.
func (f *fixture) writePod(b *strings.Builder, indent string, spec appSpec) {
	if spec.user != nil {
		fmt.Fprintf(b, "%ssecurityContext:\n%s  runAsUser: %d\n%s  runAsGroup: %d\n", indent, indent, spec.user.uid, indent, spec.user.gid)
	}
	fmt.Fprintf(b, "%scontainers:\n%s  - name: %s\n%s    image: %s\n%s    ports:\n%s      - name: http\n%s        containerPort: %d\n",
		indent, indent, spec.name, indent, spec.image, indent, indent, indent, spec.port)
	if len(spec.env) > 0 {
		fmt.Fprintf(b, "%s    env:\n", indent)
		for _, name := range sortedStringKeys(spec.env) {
			fmt.Fprintf(b, "%s      - name: %s\n%s        value: %q\n", indent, name, indent, spec.env[name])
		}
	}
	fmt.Fprintf(b, "%s    volumeMounts:\n", indent)
	for _, m := range spec.mounts {
		fmt.Fprintf(b, "%s      - name: %s\n%s        mountPath: %s\n", indent, m.volume, indent, m.path)
	}
	for _, m := range spec.emptyDirs {
		fmt.Fprintf(b, "%s      - name: %s\n%s        mountPath: %s\n", indent, m.volume, indent, m.path)
	}
	fmt.Fprintf(b, "%svolumes:\n", indent)
	for _, m := range spec.mounts {
		fmt.Fprintf(b, "%s  - name: %s\n%s    hostPath:\n%s      path: %s\n%s      type: Directory\n",
			indent, m.volume, indent, indent, m.host, indent)
	}
	for _, m := range spec.emptyDirs {
		fmt.Fprintf(b, "%s  - name: %s\n%s    emptyDir: {}\n", indent, m.volume, indent)
	}
}

// groupOf is the API group an object's kind is in, as a manifest names it.
func groupOf(kind string) string {
	switch kind {
	case "Pod", "Service", "Node":
		return "v1"
	case "Ingress":
		return "networking.k8s.io/v1"
	}
	return "apps/v1"
}

// pod adds one pod the fixture source holds, owned by the workload at owner
// unless owner is nil: an owned pod is never a workload of its own, but its
// address is one discovery reads.
func (f *fixture) pod(t *testing.T, name string, labels map[string]string, ip string, owner *ownerRef) {
	namespace := "media"
	t.Helper()
	var b strings.Builder
	fmt.Fprintf(&b, `apiVersion: v1
kind: Pod
metadata:
  name: %s
  namespace: %s
  labels:
%s
`, name, namespace, labelsYAML(labels, "    "))
	if owner != nil {
		fmt.Fprintf(&b, "  ownerReferences:\n    - apiVersion: apps/v1\n      kind: %s\n      name: %s\n", owner.kind, owner.name)
	}
	fmt.Fprintf(&b, `spec:
  containers:
    - name: %s
      image: example.com/nothing:1
status:
  podIP: %s
`, name, ip)
	f.object(t, name, b.String())
}

// ingress adds one Ingress serving a host and path through a Service.
func (f *fixture) ingress(t *testing.T, name, host, path, service string) {
	namespace := "media"
	t.Helper()
	f.object(t, "ingress-"+name, fmt.Sprintf(`apiVersion: networking.k8s.io/v1
kind: Ingress
metadata:
  name: %s
  namespace: %s
spec:
  rules:
    - host: %s
      http:
        paths:
          - path: %s
            pathType: Prefix
            backend:
              service:
                name: %s
                port:
                  number: 80
`, name, namespace, host, path, service))
}

// node adds one Node, which is how a single-node source names its host.
func (f *fixture) node(t *testing.T, name string) {
	t.Helper()
	f.object(t, "node-"+name, fmt.Sprintf(`apiVersion: v1
kind: Node
metadata:
  name: %s
`, name))
}

// object files one manifest under its own name, so a refusal can name the file
// it came from.
func (f *fixture) object(t *testing.T, name, doc string) {
	t.Helper()
	f.next++
	f.manifests[fmt.Sprintf("manifests/%02d-%s.yaml", f.next, name)] = &fstest.MapFile{Data: []byte(doc)}
}

type servicePort struct {
	port   int
	target string
}

func (f *fixture) service(t *testing.T, name, namespace, app string) {
	t.Helper()
	f.servicePorts(t, name, namespace, app, servicePort{port: 80, target: "http"})
}

// servicePorts adds one Service selecting a fixture app, on the ports given.
func (f *fixture) servicePorts(t *testing.T, name, namespace, app string, ports ...servicePort) {
	t.Helper()
	var b strings.Builder
	for _, p := range ports {
		fmt.Fprintf(&b, "    - port: %d\n      targetPort: %s\n", p.port, p.target)
	}
	f.object(t, "service-"+name, fmt.Sprintf(`apiVersion: v1
kind: Service
metadata:
  name: %s
  namespace: %s
spec:
  selector:
    app.kubernetes.io/name: %s
  ports:
%s`, name, namespace, app, b.String()))
}

// file puts one file on the host, where discovery reads it through its app's
// directory.
func (f *fixture) file(t *testing.T, hostPath, content string) {
	t.Helper()
	f.bytes(t, hostPath, []byte(content))
}

func (f *fixture) bytes(t *testing.T, hostPath string, content []byte) {
	t.Helper()
	f.files[strings.TrimPrefix(hostPath, "/")] = &fstest.MapFile{Data: content}
}

// discover runs discovery over the fixture and requires it to succeed.
func (f *fixture) discover(t *testing.T) (*plan.Plan, Report) {
	t.Helper()
	p, rep, err := f.tryDiscover(t)
	if err != nil {
		t.Fatalf("Discover: %v", err)
	}
	return p, rep
}

// discoverErr runs discovery over the fixture and returns its refusal.
func (f *fixture) discoverErr(t *testing.T) error {
	t.Helper()
	_, _, err := f.tryDiscover(t)
	if err == nil {
		t.Fatal("Discover accepted a source it should have refused")
	}
	return err
}

func (f *fixture) tryDiscover(t *testing.T) (*plan.Plan, Report, error) {
	t.Helper()
	device := f.device
	if device == nil {
		device = func(string) (uint64, error) { return 0, nil }
	}
	rootDir := f.rootDir
	if rootDir == nil {
		rootDir = func(p string) string { return p }
	}
	return Discover(context.Background(), NewDirectory(f.manifests), Options{
		Variants:    f.variants,
		Categories:  f.categories,
		Config:      f.host(),
		TempDir:     t.TempDir(),
		DataPath:    f.dataPath,
		AskDataRoot: f.askDataRoot,
		Device:      device,
		RootDir:     rootDir,
		// The plan records when the source was read; a whole-plan comparison
		// needs the clock to be the test's, not the wall's.
		Now: func() time.Time { return readAt },
	})
}

// host is the fixture's source host: the files it filed, read per app directory
// the way a real host's tree is.
func (f *fixture) host() ConfigHost { return mapHost(f.files) }

// mapHost is a source host whose files are a MapFS: each app's directory is a
// subtree of it, and no link exists, so nothing leads outside one.
type mapHost fstest.MapFS

func (h mapHost) Open(dir string) (ConfigReader, error) {
	return mapConfig{files: fstest.MapFS(h), dir: dir}, nil
}

// mapConfig is one app's directory of a mapHost.
type mapConfig struct {
	files fstest.MapFS
	dir   string
}

func (c mapConfig) ReadFile(name string) ([]byte, error) {
	return fs.ReadFile(c.files, c.name(name))
}

func (c mapConfig) ReadTo(name string, w io.Writer) error {
	f, err := c.files.Open(c.name(name))
	if err != nil {
		return err
	}
	defer f.Close()
	_, err = io.Copy(w, f)
	return err
}

func (c mapConfig) Close() error { return nil }

// ReadDir lists one directory of the app's, as the MapFS holds it.
func (c mapConfig) ReadDir(name string) ([]fs.DirEntry, error) {
	return fs.ReadDir(c.files, c.name(name))
}

// name is one file of the directory as the MapFS holds it.
func (c mapConfig) name(name string) string {
	return strings.TrimPrefix(path.Join(c.dir, name), "/")
}

// mapFiles is the appConfig the port readers are tested with: the files a test
// names, read as the app's own directory.
func mapFiles(files map[string]string) appConfig {
	return appConfig{d: &discovery{opt: Options{Config: mapHost(mapFS(files))}}, dir: "."}
}

// readAt is the time every fixture discovery says it read its source: the plan
// is a file, so the one field that would otherwise change every run is fixed.
var readAt = time.Date(2026, time.November, 16, 12, 0, 0, 0, time.UTC)

// arrDB is an Arr database holding only the table discovery reads: a real SQLite
// file, because discovery copies it, checks it and queries it.
func arrDB(t *testing.T, folders ...string) []byte {
	t.Helper()
	return arrDBWith(t, folders, nil)
}

// calibreWebDB is one app.db with the settings row the port reader queries: a real
// SQLite file, because discovery copies it and opens the copy.
func calibreWebDB(t *testing.T, port int) []byte {
	t.Helper()
	name := filepath.Join(t.TempDir(), "app.db")
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatalf("create database: %v", err)
	}
	ctx := context.Background()
	db, err := sqlitedb.OpenReadWrite(ctx, name)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE settings (id INTEGER PRIMARY KEY, config_port INTEGER)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	if _, err := db.ExecContext(ctx, `INSERT INTO settings (id, config_port) VALUES (1, ?)`, port); err != nil {
		t.Fatalf("insert settings: %v", err)
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
	raw, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read database: %v", err)
	}
	return raw
}

func arrDBWith(t *testing.T, folders []string, clients []clientRow) []byte {
	t.Helper()
	name := filepath.Join(t.TempDir(), "app.db")
	if err := os.WriteFile(name, nil, 0o600); err != nil {
		t.Fatalf("create database: %v", err)
	}
	ctx := context.Background()
	db, err := sqlitedb.OpenReadWrite(ctx, name)
	if err != nil {
		t.Fatalf("open database: %v", err)
	}
	if _, err := db.ExecContext(ctx, `CREATE TABLE "RootFolders" ("Id" INTEGER PRIMARY KEY, "Path" TEXT NOT NULL)`); err != nil {
		t.Fatalf("create table: %v", err)
	}
	for _, folder := range folders {
		if _, err := db.ExecContext(ctx, `INSERT INTO "RootFolders" ("Path") VALUES (?)`, folder); err != nil {
			t.Fatalf("insert root folder: %v", err)
		}
	}
	if clients != nil {
		// The shape a real Arr writes: the settings are a JSON text column,
		// and the category's key is the implementation's own.
		if _, err := db.ExecContext(ctx, `CREATE TABLE "DownloadClients" ("Id" INTEGER PRIMARY KEY, "Enable" INTEGER NOT NULL, "Name" TEXT NOT NULL, "Implementation" TEXT NOT NULL, "Settings" TEXT NOT NULL)`); err != nil {
			t.Fatalf("create download clients: %v", err)
		}
		for i, c := range clients {
			enabled := 0
			if c.enabled {
				enabled = 1
			}
			settings := fmt.Sprintf(`{"host":"qbittorrent","port":8080,"tvCategory":"%s","movieCategory":"%s"}`, c.category, c.category)
			if _, err := db.ExecContext(ctx,
				`INSERT INTO "DownloadClients" ("Id", "Enable", "Name", "Implementation", "Settings") VALUES (?, ?, ?, ?, ?)`,
				i+1, enabled, "the operator's own name", c.implementation, settings); err != nil {
				t.Fatalf("insert download client: %v", err)
			}
		}
	}
	if err := db.Close(); err != nil {
		t.Fatalf("close database: %v", err)
	}
	data, err := os.ReadFile(name)
	if err != nil {
		t.Fatalf("read database: %v", err)
	}
	return data
}

// labelsYAML renders a pod's labels at an indentation.
func labelsYAML(labels map[string]string, indent string) string {
	keys := make([]string, 0, len(labels))
	for k := range labels {
		keys = append(keys, k)
	}
	for i := 1; i < len(keys); i++ {
		for j := i; j > 0 && keys[j] < keys[j-1]; j-- {
			keys[j], keys[j-1] = keys[j-1], keys[j]
		}
	}
	var b strings.Builder
	for i, k := range keys {
		if i > 0 {
			b.WriteByte('\n')
		}
		fmt.Fprintf(&b, "%s%s: %s", indent, k, labels[k])
	}
	return b.String()
}

// roundTrip writes the plan as the plan file and reads it back, which is what
// apply does with it: a plan discovery cannot write and plan.Parse cannot read
// is not a plan.
func roundTrip(t *testing.T, p *plan.Plan) *plan.Plan {
	t.Helper()
	raw, err := yaml.Marshal(p)
	if err != nil {
		t.Fatalf("marshal plan: %v", err)
	}
	parsed, err := plan.Parse(raw)
	if err != nil {
		t.Fatalf("parse the plan back:\n%s\n%v", raw, err)
	}
	if !reflect.DeepEqual(*p, *parsed) {
		t.Fatalf("the plan changed on the way through the file:\nwrote:\n%s\ngot: %#v", raw, *parsed)
	}
	return parsed
}

// notesWithoutDefaults is a report's notes without the three every fixture
// earns: its pods name no account, so the plan names no owner; it is handed no
// chart, so no source image is mapped to a variant; and with no chart it has no
// categories either, so no library directory is renamed. A test that cares about the
// other notes asks through this, so a note nothing should need still fails it.
func notesWithoutDefaults(t *testing.T, rep Report) []string {
	t.Helper()
	var out []string
	for _, n := range rep.Notes {
		if strings.Contains(n, "names no owner") || strings.Contains(n, "no chart variants") ||
			strings.Contains(n, "no chart categories") {
			continue
		}
		out = append(out, n)
	}
	return out
}

func chartVariants(t *testing.T) []byte {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "charts", "s5n", "variants.yaml"))
	if err != nil {
		t.Fatalf("read the chart's variants: %v", err)
	}
	return raw
}

// chartImages is the chart's blessed images as the image table, read the one way
// internal/admission reads it. A test that names a source image reads the tag the
// chart pins rather than copying it, so a version bump is one line in the chart
// and not a test edit.
func chartImages(t *testing.T) map[string]map[string]admission.Image {
	t.Helper()
	images, err := admission.Images(chartVariants(t))
	if err != nil {
		t.Fatalf("read the chart's variants: %v", err)
	}
	return images
}

func qbittorrentImage(t *testing.T, variant string) admission.Image {
	t.Helper()
	image, ok := chartImages(t)["qbittorrent"][variant]
	if !ok {
		t.Fatalf("the chart blesses no qbittorrent variant %q", variant)
	}
	return image
}

// chartVariantsOf is every variant the chart ships for an app, in name order.
func chartVariantsOf(t *testing.T, app string) []admission.Image {
	t.Helper()
	byVariant := chartImages(t)[app]
	names := make([]string, 0, len(byVariant))
	for name := range byVariant {
		names = append(names, name)
	}
	sort.Strings(names)
	out := make([]admission.Image, len(names))
	for i, name := range names {
		out[i] = byVariant[name]
	}
	return out
}

// chartRef is one of the chart's variants as a source pod would name it: its
// repository, its tag and its digest.
func chartRef(image admission.Image) string {
	return image.Repository + ":" + image.Tag + "@" + image.Digest
}

func sortedStringKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func planYAML(t *testing.T, p *plan.Plan) string {
	t.Helper()
	raw, err := yaml.Marshal(p)
	if err != nil {
		t.Fatalf("marshal the plan: %v", err)
	}
	return string(raw)
}
