package discover

// source.go is the source-neutral observation seam: what a platform reader gives
// discovery and what shared discovery consumes, independent of Kubernetes objects.
// A Source is read once, so the plan, report and refusals come from one consistent
// observation. ConfigTree is the app's config as box's rewriters see it; every
// read of an app's config goes through that view, never through a host path guessed
// separately by discovery, apply or the snapshot.

import (
	"context"
	"fmt"
	"path"
	"sort"
	"strings"

	"github.com/swizzin/s5n/internal/homeguard"
	"github.com/swizzin/s5n/internal/migrate/plan"
)

// Source is one platform reader: Kubernetes today, swizzin classic and Docker later.
type Source interface {
	// Kind is the platform name a plan records (plan.Kubernetes, plan.Swizzin,
	// plan.Docker).
	Kind() string
	// Observe reads the source once and returns the source-neutral observation
	// discovery analyses.
	Observe(ctx context.Context) (Inventory, error)
	// Raw is the evidence the source read, for the plan directory and report,
	// never credentials.
	Raw(ctx context.Context) (map[string][]byte, error)
}

// Probe is one source's detection and construction for source selection. A new
// source adds one Probe to the list rather than changing the selection logic.
type Probe struct {
	// Name is the --source value that picks this source.
	Name string
	// Found is how a multi-source refusal names what detection saw.
	Found string
	// Detect reports whether the source's evidence is on the host. An error
	// means evidence was found but could not be read.
	Detect func() (bool, error)
	// Build constructs the source when it is selected.
	Build func() (Source, error)
}

// Detected is one probe that found evidence, with any detection error.
type Detected struct {
	Probe
	Err error
}

// DetectProbes runs every probe once and returns the ones that found evidence.
func DetectProbes(probes []Probe) []Detected {
	var out []Detected
	for _, p := range probes {
		ok, err := p.Detect()
		if !ok {
			continue
		}
		out = append(out, Detected{Probe: p, Err: err})
	}
	return out
}

// MultiSourceError refuses a host with more than one source, naming what was
// found and the --source flags that pick one.
func MultiSourceError(found []Detected) error {
	phrases := make([]string, len(found))
	picks := make([]string, len(found))
	for i, f := range found {
		phrases[i] = f.Found
		picks[i] = "--source " + f.Name
	}
	return fmt.Errorf("this host has %s: pass %s", joinWords(phrases, "and"), joinWords(picks, "or"))
}

// joinWords joins names with and or or, keeping the separator before the last.
func joinWords(items []string, conj string) string {
	switch len(items) {
	case 0:
		return ""
	case 1:
		return items[0]
	case 2:
		return items[0] + " " + conj + " " + items[1]
	}
	return strings.Join(items[:len(items)-1], ", ") + " " + conj + " " + items[len(items)-1]
}

// Inventory is one observation of a source: what discovery consumes, with no
// platform object shapes in it.
type Inventory struct {
	Host      HostFacts
	Apps      []App
	Trees     []DataTree
	Endpoints []Endpoint
	Activity  Activity
	// Layout is the seedbox tree a source with a single login home chose through
	// the shared chooser; nil for sources that adopt mounts as they are.
	Layout *SeedLayout
	// Skipped are source apps the source itself reports it cannot map, outside
	// the catalog; they join the plan's Outside list.
	Skipped []Skipped
	// Notes are source-level notes for the report that stop nothing.
	Notes []string
	// kube holds Kubernetes-only facts used by the Kubernetes adapter and its
	// platform-specific classification and route resolution. Other sources leave
	// it nil.
	kube *kubeInventory
}

// SeedLayout is the chosen data and config tree for a source that migrates one
// login home into root's own seedbox.
type SeedLayout struct {
	// User is the single swizzin login that owns the apps and data.
	User string
	// Home is that user's passwd home, as the source spells it.
	Home string
	// DataRoot and ConfigRoot are the chosen <root>/data and <root>/config paths.
	DataRoot, ConfigRoot string
	// Reason is the chooser's one-line reason for the chosen filesystem.
	Reason string
	// Users are the passwd accounts the source read, so discovery can tell a
	// login home from an ordinary directory when it checks stored paths.
	Users []homeguard.User
}

// HostFacts is what the source says about the host it ran on.
type HostFacts struct {
	// Name is the source's host name when it has one, else empty.
	Name string
	// MachineID is the host identity the read belongs to, when known.
	MachineID string
	// Scope is what the read was limited to (Kubernetes namespaces, a host root).
	Scope []string
	// Owners are the owners the source observed, when it can name them.
	Owners []Owner
	// Root is the directory the source host is mounted at: "/" on a live host,
	// or the fixture root a reader was pointed at.
	Root string
}

// App is one app instance as the source observed it.
type App struct {
	// Name is box's instance key, and Catalog the chart's app name.
	Name, Catalog string
	// Source is the source's own name for the instance and Kind the platform.
	Source, Kind string
	// Owner is the account the app ran as.
	Owner Owner
	// Image is the source image evidence; empty on a source without images.
	Image   string
	Version string
	// Config is the app's config as box's rewriters see it.
	Config ConfigTree
	// Paths maps app-visible roots onto host roots.
	Paths []PathMap
	// Home and HomeHost are the app-visible and host home directories.
	Home, HomeHost string
	// StoredPaths are host data paths the source's own metadata named outside
	// the app's config tree, such as a swizdb library path.
	StoredPaths []string
	// Ports are the ports the app listened on.
	Ports []int
	// Routes are the source's address rules for the app.
	Routes []Route
	// kube is the Kubernetes adapter's platform facts for this app.
	kube *kubeApp
}

// Owner is the login name and uid:gid an app ran as. Known is false when the
// source named neither.
type Owner struct {
	Name     string
	UID, GID int
	Known    bool
}

// ConfigTree is the app's config as box's rewriters see it, read from one or
// more source paths. Entries map a host file or directory to a relative path
// inside the app's config root; a normal mount is one entry {From: dir, To: "."}.
type ConfigTree struct {
	// Visible is the directory path the source app sees as its config root.
	Visible string
	// Entries map host paths (From) onto slash-relative paths under the app's
	// config root (To). A normal mount is one directory entry mapped to ".".
	Entries []ConfigEntry
}

// ConfigEntry maps one host file or directory into an app's config layout.
type ConfigEntry struct {
	// From is the host path, absolute as the source host names it.
	From string
	// To is a slash-relative path inside the app's config root, "." for the root.
	To string
	// Dir says From is a directory rather than one file.
	Dir bool
}

// SingleDirConfig is the common config tree: one host directory is the app's
// whole config root.
func SingleDirConfig(dir string) ConfigTree {
	return ConfigTree{Entries: []ConfigEntry{{From: dir, To: ".", Dir: true}}}
}

// PathMap maps an app-visible root onto the host root that holds it.
type PathMap struct {
	Visible, Host string
}

// DataTree is one host data tree the source observed.
type DataTree struct {
	Host, Visible string
	Owner         Owner
	Device        uint64
	Children      []string
}

// Endpoint is one address the source observed.
type Endpoint struct {
	Host, Path string
	Port       int
	App        string
	Public     bool
	Named      bool
}

// Route is one address rule an app's source declared.
type Route struct {
	Host, Path string
	Port       int
	Public     bool
}

// Activity state names.
const (
	ActivityStopped = "stopped"
	ActivityRunning = "running"
	ActivityUnknown = "unknown"
)

// Activity is whether the source is stopped and how an operator stops it. Box
// never runs the stop recipe.
type Activity struct {
	// State is stopped, running or unknown.
	State string
	// Stop is the operator's stop recipe.
	Stop StopRecipe
	// Why says why a non-Kubernetes source's stop state could not be read, for
	// unknown.
	Why string
	// kube carries the Kubernetes workloads and pods for cutover's per-app proof.
	kube *kubeActivity
}

// StopRecipe is the commands and notes that stop a source.
type StopRecipe struct {
	Commands []string
	Notes    []string
}

// App returns the observed app with this box instance name.
func (inv Inventory) App(name string) (App, bool) {
	for _, app := range inv.Apps {
		if app.Name == name {
			return app, true
		}
	}
	return App{}, false
}

// Nodes is the Kubernetes adapter's node list, empty for other sources.
func (inv Inventory) Nodes() []Node {
	if inv.kube == nil {
		return nil
	}
	return inv.kube.nodes
}

// kubeInventory is what the Kubernetes adapter keeps from one read: the existing
// Cluster/Directory shapes discovery's Kubernetes classification, mount and route
// resolution consume.
type kubeInventory struct {
	wls     []Workload
	svcs    []Service
	ings    []Ingress
	pods    []Pod
	nodes   []Node
	nodeErr error
	// appsByWorkload maps a workload index to the App the adapter observed for
	// it, when its image is one catalog app with a valid instance name.
	appsByWorkload map[int]App
}

// kubeApp is the Kubernetes platform fact behind one observed app.
type kubeApp struct {
	wl        Workload
	container Container
	info      appInfo
	cm        configMount
	cmOK      bool
}

// kubeActivity is the Kubernetes workloads and pods behind Activity.
type kubeActivity struct {
	wls  []Workload
	pods []Pod
}

// observeKubernetes is the Kubernetes adapter: it wraps the existing Cluster or
// Directory reader, reads the same objects once, and builds the neutral Inventory
// alongside the platform facts its classification and route resolution still need.
func observeKubernetes(ctx context.Context, r interface {
	Workloads(context.Context) ([]Workload, error)
	Services(context.Context) ([]Service, error)
	Ingresses(context.Context) ([]Ingress, error)
	Pods(context.Context) ([]Pod, error)
	Nodes(context.Context) ([]Node, error)
}) (Inventory, error) {
	wls, err := r.Workloads(ctx)
	if err != nil {
		return Inventory{}, fmtReadError("workloads", err)
	}
	svcs, err := r.Services(ctx)
	if err != nil {
		return Inventory{}, fmtReadError("services", err)
	}
	ings, err := r.Ingresses(ctx)
	if err != nil {
		return Inventory{}, fmtReadError("ingress rules", err)
	}
	pods, err := r.Pods(ctx)
	if err != nil {
		return Inventory{}, fmtReadError("pods", err)
	}
	nodes, nodeErr := r.Nodes(ctx)
	if nodeErr != nil {
		nodes = nil
	}
	inv := Inventory{
		Host: HostFacts{Name: singleNodeName(nodes)},
		kube: &kubeInventory{
			wls: wls, svcs: svcs, ings: ings, pods: pods, nodes: nodes, nodeErr: nodeErr,
			appsByWorkload: map[int]App{},
		},
		Activity: kubeActivityOf(wls, pods),
	}
	for i, wl := range wls {
		app, ka, ok := appFromWorkload(wl)
		if !ok {
			continue
		}
		app.kube = ka
		inv.Apps = append(inv.Apps, app)
		inv.kube.appsByWorkload[i] = app
	}
	inv.Trees = kubeDataTrees(wls)
	inv.Endpoints = kubeEndpoints(wls, svcs, ings, pods)
	return inv, nil
}

// fmtReadError wraps a source read failure the way discovery always named it.
func fmtReadError(what string, err error) error {
	return &readError{what: what, err: err}
}

type readError struct {
	what string
	err  error
}

func (e *readError) Error() string { return "read the source's " + e.what + ": " + e.err.Error() }
func (e *readError) Unwrap() error { return e.err }

// singleNodeName is the source host when the source is one node, else empty.
func singleNodeName(nodes []Node) string {
	if len(nodes) == 1 {
		return nodes[0].Name
	}
	return ""
}

// appFromWorkload maps one workload onto the neutral App observation, or says it
// is not one catalog app discovery reads.
func appFromWorkload(wl Workload) (App, *kubeApp, bool) {
	in, _, err := classifyWorkload(wl)
	if err != nil || in == nil {
		return App{}, nil, false
	}
	cm, cmOK := in.findConfigMount()
	owner := Owner{}
	if uid, gid, ok := appIDs(in); ok {
		owner = Owner{UID: uid, GID: gid, Known: true}
	}
	app := App{
		Name: in.name, Catalog: in.app, Source: wl.Name, Kind: plan.Kubernetes,
		Owner: owner, Image: in.container.Image,
		Paths: kubePathMaps(in),
		Ports: dedupe(in.container.Ports),
	}
	if cmOK && cm.volume.HostPath != "" {
		app.Config = ConfigTree{
			Visible: cm.dir,
			Entries: []ConfigEntry{{From: path.Clean(cm.host), To: ".", Dir: true}},
		}
	} else if cmOK {
		app.Config = ConfigTree{Visible: cm.dir}
	}
	if in.app == appSyncthing {
		if home := syncthingHome(in); home != "" {
			app.Home = home
			if host, ok := wl.hostDirOf(in.container, home); ok {
				app.HomeHost = host
			}
		}
	}
	return app, &kubeApp{wl: wl, container: in.container, info: in.info, cm: cm, cmOK: cmOK}, true
}

// kubePathMaps maps every host-backed mount's container path onto its host path.
func kubePathMaps(in *instance) []PathMap {
	var out []PathMap
	for _, m := range in.container.Mounts {
		vol, ok := in.wl.Volumes[m.Volume]
		if !ok || vol.HostPath == "" {
			continue
		}
		out = append(out, PathMap{Visible: path.Clean(m.Path), Host: path.Clean(vol.HostPath)})
	}
	return out
}

// kubeDataTrees lists the host-backed mount trees the source observed.
func kubeDataTrees(wls []Workload) []DataTree {
	seen := map[string]bool{}
	var out []DataTree
	for _, wl := range wls {
		for _, c := range wl.Containers {
			for _, m := range c.Mounts {
				vol, ok := wl.Volumes[m.Volume]
				if !ok || vol.HostPath == "" {
					continue
				}
				visible := path.Clean(m.Path)
				host := canonicalPath(path.Clean(vol.HostPath))
				key := visible + "\x00" + host
				if seen[key] {
					continue
				}
				seen[key] = true
				out = append(out, DataTree{Host: host, Visible: visible})
			}
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Host != out[j].Host {
			return out[i].Host < out[j].Host
		}
		return out[i].Visible < out[j].Visible
	})
	return out
}

// kubeEndpoints turns Services, Ingresses and pods into the neutral endpoints the
// source answers on. The plan's host rules still come from the Kubernetes facts;
// this is the observation's own record of the same addresses.
func kubeEndpoints(wls []Workload, svcs []Service, ings []Ingress, pods []Pod) []Endpoint {
	catalog := kubeCatalogWorkloads(wls)
	appFor := func(selector map[string]string) string {
		var names []string
		for _, o := range catalog {
			if o.ok && selects(selector, o.wl.Labels) {
				names = append(names, o.name)
			}
		}
		if len(names) == 1 {
			return names[0]
		}
		return ""
	}
	var out []Endpoint
	out = append(out, kubeServiceEndpoints(svcs, appFor)...)
	out = append(out, kubeIngressEndpoints(svcs, ings, appFor)...)
	out = append(out, kubePodEndpoints(catalog, pods)...)
	return out
}

// kubeCatalogWorkload is one observed workload and the catalog app it is, when it
// is one.
type kubeCatalogWorkload struct {
	wl   Workload
	app  string
	name string
	ok   bool
}

// kubeCatalogWorkloads classifies the observed workloads for endpoint mapping.
func kubeCatalogWorkloads(wls []Workload) []kubeCatalogWorkload {
	out := make([]kubeCatalogWorkload, 0, len(wls))
	for _, wl := range wls {
		in, _, err := classifyWorkload(wl)
		if err != nil || in == nil {
			out = append(out, kubeCatalogWorkload{wl: wl})
			continue
		}
		out = append(out, kubeCatalogWorkload{wl: wl, app: in.app, name: in.name, ok: true})
	}
	return out
}

// kubeServiceEndpoints is each Service port as a named endpoint.
func kubeServiceEndpoints(svcs []Service, appFor func(map[string]string) string) []Endpoint {
	var out []Endpoint
	for _, svc := range svcs {
		app := appFor(svc.Selector)
		for _, p := range svc.Ports {
			out = append(out, Endpoint{Host: svc.Name + "." + svc.Namespace, Port: p.Port, App: app, Named: true})
		}
	}
	return out
}

// kubeIngressEndpoints is each public Ingress rule as an endpoint.
func kubeIngressEndpoints(svcs []Service, ings []Ingress, appFor func(map[string]string) string) []Endpoint {
	var out []Endpoint
	for _, ing := range ings {
		for _, rule := range ing.Rules {
			var svc *Service
			for i := range svcs {
				if svcs[i].Namespace == ing.Namespace && svcs[i].Name == rule.Service {
					svc = &svcs[i]
					break
				}
			}
			app := ""
			if svc != nil {
				app = appFor(svc.Selector)
			}
			out = append(out, Endpoint{
				Host: rule.Host, Path: rule.Path, Port: kubeIngressPort(svc, rule), App: app, Public: true,
			})
		}
	}
	return out
}

// kubeIngressPort is the Service port an Ingress rule's backend names.
func kubeIngressPort(svc *Service, rule IngressRule) int {
	if rule.Port != 0 || svc == nil || rule.PortName == "" {
		return rule.Port
	}
	for _, p := range svc.Ports {
		if p.Name == rule.PortName {
			return p.Port
		}
	}
	return 0
}

// kubePodEndpoints is each observed pod address as an endpoint.
func kubePodEndpoints(catalog []kubeCatalogWorkload, pods []Pod) []Endpoint {
	var out []Endpoint
	for _, pod := range pods {
		var picked *kubeCatalogWorkload
		for i := range catalog {
			o := &catalog[i]
			if !o.ok || !o.wl.Owns(pod) {
				continue
			}
			if picked != nil {
				picked = nil
				break
			}
			picked = o
		}
		if picked == nil {
			continue
		}
		for _, ip := range pod.IPs {
			for _, port := range dedupe(picked.wl.portList()) {
				out = append(out, Endpoint{Host: ip, Port: port, App: picked.name})
			}
		}
	}
	return out
}

// portList is every container port of a workload, for the observation's pod
// endpoints.
func (wl Workload) portList() []int {
	var out []int
	for _, c := range wl.Containers {
		out = append(out, c.Ports...)
	}
	return out
}

// kubeActivityOf reports whether any observed workload is still running and the
// commands that would stop it, from the same workloads and pods cutover proves.
func kubeActivityOf(wls []Workload, pods []Pod) Activity {
	var running []Running
	for _, wl := range wls {
		r := Running{App: wl.Name, Kind: wl.Kind, Namespace: wl.Namespace, Name: wl.Name, Replicas: wl.Replicas}
		for _, pod := range pods {
			if wl.Owns(pod) {
				r.Pods = append(r.Pods, pod.Name)
			}
		}
		sort.Strings(r.Pods)
		if r.Replicas > 0 || len(r.Pods) > 0 {
			running = append(running, r)
		}
	}
	act := Activity{State: ActivityStopped, kube: &kubeActivity{wls: wls, pods: pods}}
	if len(running) > 0 {
		act.State = ActivityRunning
		for _, s := range Stops(running) {
			act.Stop.Commands = append(act.Stop.Commands, s.Command("kubectl"))
		}
	}
	return act
}
