// Package discover reads an install box did not make and works out the plan
// `box migrate` applies. It changes nothing: the cluster is only got and listed,
// each app's config is read through a handle on that app's directory, and a database
// is copied before it is opened. Its output is a plan.Plan -- apps and box's names for
// them, config origins, namespaces and ports, per-app path tables, the Services the
// apps reached each other by -- and a Report of everything else, so the operator reads
// one page before apply writes a byte (docs/box.md, "migrate"). App-specific rewrites
// are the rewriters' job; discovery owns where things were.
package discover

import (
	"context"
	"errors"
	"fmt"
	"path"
	"sort"
	"strings"
	"time"

	"github.com/swizzin/s5n/internal/admission"
	"github.com/swizzin/s5n/internal/migrate/plan"
)

// The workload kinds discovery reads; the kind decides only which pods are the
// workload's own.
const (
	kindDeployment  = "Deployment"
	kindStatefulSet = "StatefulSet"
	kindDaemonSet   = "DaemonSet"
	kindReplicaSet  = "ReplicaSet"
	kindPod         = "Pod"
)

// Workload is one pod template nothing above it owns, or a bare Pod, flattened to
// what discovery reads: labels, containers and volumes.
type Workload struct {
	Namespace string
	Name      string
	// Kind is kindDeployment, kindStatefulSet, kindDaemonSet, kindReplicaSet or
	// kindPod.
	Kind   string
	Labels map[string]string
	// Selector is what its pods carry, which says a pod is a replica; a bare Pod's
	// selector is its own labels.
	Selector map[string]string
	// Replicas is what the workload asks for, -1 for a kind without a count; with
	// Owns it says whether the workload is stopped.
	Replicas int
	// RunAsUser and RunAsGroup are the pod's securityContext, -1 when unpinned;
	// the group falls back to fsGroup, since that is what it writes files as.
	RunAsUser  int
	RunAsGroup int
	Containers []Container
	Volumes    map[string]Volume
}

// Owns reports whether a pod is a replica of this workload, or the bare Pod
// itself. A terminating pod still counts: the kubelet has it until it is gone.
func (wl Workload) Owns(p Pod) bool {
	if p.Namespace != wl.Namespace {
		return false
	}
	if wl.Kind == kindPod {
		return p.Name == wl.Name
	}
	return selects(wl.Selector, p.Labels)
}

// Container is one container of a workload's pod template.
type Container struct {
	Name  string
	Image string
	Env   map[string]string
	Ports []int
	// PortNames are the ports declared with a name, what a targetPort resolves.
	PortNames map[string]int
	Mounts    []Mount
	// RunAsUser and RunAsGroup are the container's own, -1 when the pod's applies.
	RunAsUser  int
	RunAsGroup int
}

// Mount is one of a container's volumeMounts: the volume it reads and where that
// volume appears inside the container.
type Mount struct {
	Volume string
	Path   string
}

// Volume is where one of a workload's volumes keeps its bytes.
type Volume struct {
	// Kind is what the report prints: "hostPath", "claim", "emptyDir", "configMap",
	// "secret", "csi" and so on.
	Kind string
	// HostPath is the host directory, "" when the volume has none.
	HostPath string
	// Claim is the claim the mount went through, when it did.
	Claim string
	// Persistent says the contents outlive the pod, so a persistent volume with no
	// host path is data box cannot adopt.
	Persistent bool
}

// String describes the volume the way a report reads it.
func (v Volume) String() string {
	if v.Claim != "" {
		return "claim " + v.Claim
	}
	return v.Kind
}

// Service is one Service of the source cluster, flattened to what a host rule
// needs: where it is, what it selects, the ports it answers on and the addresses
// it answers at.
type Service struct {
	Namespace string
	Name      string
	Selector  map[string]string
	// Ports are the Service's ports; only one that reaches the app gets a rule,
	// since a metrics sidecar is not an address of the app.
	Ports []ServicePort
	// ClusterIPs are the addresses it answers at: a stored one resolves outright.
	ClusterIPs []string
}

// ServicePort is one port of a Service: the port it answers on, which is what a
// stored address carries, and the container port it forwards to.
type ServicePort struct {
	// Name is what the Service calls this port, which is how an Ingress rule's
	// backend names it. Empty for an unnamed port.
	Name string
	// Port is the number another app stored in an address.
	Port int
	// TargetPort or TargetName: the container port, or the name it is declared
	// under. Exactly one is set.
	TargetPort int
	TargetName string
}

// target is the container port this forwards to. A name no container declares
// forwards to nothing, as the kubelet finds it (k8s.io/api@v0.37.1:core/v1/
// types.go:6553).
func (p ServicePort) target(wl Workload) (int, bool) {
	if p.TargetName != "" {
		return wl.portNamed(p.TargetName)
	}
	return p.TargetPort, p.TargetPort > 0
}

// String renders a Service port the way a note says it: what it answers on, and
// what it forwards to.
func (p ServicePort) String() string {
	if p.TargetName != "" {
		return fmt.Sprintf("%d->%s", p.Port, p.TargetName)
	}
	return fmt.Sprintf("%d->%d", p.Port, p.TargetPort)
}

// Ingress is one Ingress: its public names and paths, and the Service behind each.
type Ingress struct {
	Namespace string
	Name      string
	Rules     []IngressRule
}

// IngressRule is one public address of the source: a host and path an Ingress
// serves, and the Service it hands that path to. An app that stored the address
// reached that Service's app, whatever port it named, because an Ingress is
// reached the way a browser reaches it.
type IngressRule struct {
	Host string
	// Path is the path the rule matches, as the Ingress writes it: "/" for the
	// whole host, "/qbittorrent" for a prefix.
	Path string
	// Service is the name of the backend Service, in the Ingress's namespace.
	Service string
	// Port is the backend port's number, and PortName is the name the Service's
	Port     int
	PortName string
}

// Pod is one pod the source still holds, flattened to the three questions
// discovery asks it: which addresses it answered on -- an address an app stored
// may be one of them -- whether it is on its way out, and, with
// Workload.Owns, whether a workload is stopped.
type Pod struct {
	Namespace string
	Name      string
	Labels    map[string]string
	// IPs are the addresses the pod held, empty for a pod that never ran.
	IPs []string
	// Terminating is a pod with a deletion timestamp. It has not exited yet,
	// so a stop proof counts it as running: the process is still writing.
	Terminating bool
}

// Node is one node of the source cluster, as far as discovery reads it: its
// name, which is the host a single-node source ran on, and the kubelet version,
// which is how a cluster says what installed it (`v1.30.4+k0s.0`,
// `v1.30.4+k3s1`). The version is what makes `box migrate cutover
// --replace-cluster` able to print a teardown for the cluster that is actually
// there instead of one for a distribution it guessed.
type Node struct {
	Name string
	// KubeletVersion is status.nodeInfo.kubeletVersion as the node reports it,
	// build metadata and all. Empty for a node a saved manifest left it out of.
	KubeletVersion string
}

// Options is what discovery is told that the source cannot say.
type Options struct {
	// Namespaces limits discovery to these source namespaces; empty means
	Namespaces []string
	// Variants is the chart's variants.yaml: the blessed image list a source
	// hand over, which maps nothing and says so.
	Variants []byte
	// Categories is the directory box's values lay each instance's library out
	Categories map[string]string
	// Config is where each app's config directory is read: one handle on that
	// directory, so a link inside it that leads out is refused rather than
	// followed.
	Config ConfigHost
	// TempDir is where a database is copied before it is opened; empty uses
	// the system's temporary directory. The source's own file is never opened,
	// because a read of a running Arr's database can leave a -shm beside it.
	TempDir string
	// Now is the clock the plan's `source.taken` comes from. Empty means
	// time.Now: a test that compares whole plans hands it one.
	Now func() time.Time
	// MachineID is this host's machine-id, which the plan records beside the
	// directories it read: a run that leaves a tree here is only copied from it
	// on the host that names itself the same. Empty is a host without one.
	MachineID string
	// DataPath is the source's data root, for a source that runs no download
	// client and so has nothing to anchor it on: box adopts it as the seedbox's
	// data path. Empty asks AskDataRoot, or refuses and names the flag.
	DataPath string
	// AskDataRoot asks the person for that root, offered the directory discovery
	// found beside the source's library. Nil is a run with no terminal to ask.
	AskDataRoot func(defaultRoot string) (string, error)
	// Device returns the filesystem id of a host path, so discovery can group
	// stored paths by filesystem. Nil means st_dev on this host.
	Device func(path string) (uint64, error)
	// RootDir turns a data root into the directory box can serve: the path
	// itself when it is a directory, else the nearest existing directory
	// ancestor (a file's parent counts). Nil means this host's filesystem; a
	// test with paths that do not exist keeps them as written.
	RootDir func(path string) string
}

// Report is everything the operator should see that the plan does not hold.
type Report struct {
	// Skipped are the source's workloads that are not in the plan, with the
	// apply prints; the reason is why discovery refused them.
	Skipped []Skipped
	// Ignored are the mounts discovery did not turn into a path rule.
	Ignored []Ignored
	// Notes are the decisions and fallbacks that stop nothing: a port read
	// from the pod because the app's config did not say, a Service that
	Notes []string
	// Raw is the source's manifests as Source.Raw returned them, for the
	// caller to write into the plan directory.
	Raw map[string][]byte
}

// Skipped is one source workload that is not migrated, or one container of a
// migrated app's pod that the chart's pod does not carry.
type Skipped struct {
	Workload string // <namespace>/<name>, or <namespace>/<name>/<container>
	Why      string
}

// Ignored is one mount that is not in the plan: its host directory is not under
// the data root, or a volume backs it that is not a host directory at all.
type Ignored struct {
	App    string // box instance name
	Mount  string // the container directory
	Volume string // the volume, as Volume.String says
	Host   string // the host directory, empty when the volume has none
	Why    string
}

// discovery is one run's state. The port of every method is that the plan, the
// report and the refusals are built from the same read of one source.
type discovery struct {
	opt Options
	rep Report
	// inv is the source's observation: the apps and their config trees, and the
	// facts the report and the snapshot carry from one read.
	inv Inventory
	// sourceKind is the platform name the plan records.
	sourceKind string
	// svcs is the source's Services, kept for the fallback that needs them (an
	svcs []Service
	// ings are the source's Ingress rules, which turn a public address into an
	// app and give the plan its domain default.
	ings []Ingress
	// pods are the pods the source still holds: their addresses are hints, and
	// a workload's pods are what says it is stopped.
	pods []Pod
	// nodes are the source cluster's nodes, and nodeErr why there are none:
	nodes   []Node
	nodeErr error
	// served are the Ingress hosts that reach a planned app, which the plan's
	// domain default is read from.
	served []string
	// variants is the chart's blessed image list, and variantsRead says the
	// question has been answered once (nil when there is no chart to read).
	variants     map[string]map[string]admission.Image
	variantsRead bool

	instances []*instance
	// children is a data root's own directories, by root: a source whose app
	// mounts the root itself names what it keeps there no other way.
	children map[string][]string
	// homeMoves are the plan's same-filesystem renames out of a swizzin owner's
	// home into the chosen data root.
	homeMoves []plan.HomeMove
	// swizzinInside are stored paths already under the chosen data root.
	swizzinInside []string
}

// Result is one read: the plan, the report, and the observation the plan was
// built from, with each app's ConfigTree and the source's activity.
type Result struct {
	Plan      *plan.Plan
	Report    Report
	Inventory Inventory
}

// Discover reads a source and returns the plan that migrates it, with what it
// could not settle in the report. Nothing is written anywhere, here or by the
// caller: the plan is a value and the source is only got and listed.
func Discover(ctx context.Context, src Source, opt Options) (*plan.Plan, Report, error) {
	res, err := Read(ctx, src, opt)
	return res.Plan, res.Report, err
}

// Read is Discover with the observation kept: the plan, the report and the
// source-neutral Inventory the plan was built from, whose apps hold the
// ConfigTree every later read of the configs uses.
func Read(ctx context.Context, src Source, opt Options) (Result, error) {
	d := &discovery{opt: opt, children: map[string][]string{}}
	if src == nil {
		return Result{Report: d.rep}, errors.New("discover: no source to read")
	}
	// Config is where every app's config directory is read from; without it
	// nothing can be planned, since a port and a library are both in it.
	if opt.Config == nil {
		return Result{Report: d.rep}, errors.New("discover: no config filesystem: each app's config directory and database is read through a handle on that directory")
	}
	d.sourceKind = src.Kind()
	inv, err := src.Observe(ctx)
	if err != nil {
		return Result{Report: d.rep}, err
	}
	d.inv = inv
	d.rep.Notes = append(d.rep.Notes, inv.Notes...)
	d.rep.Skipped = append(d.rep.Skipped, inv.Skipped...)
	if inv.kube != nil {
		d.svcs = inv.kube.svcs
		d.ings = inv.kube.ings
		d.pods = inv.kube.pods
		d.nodes = inv.kube.nodes
		d.nodeErr = inv.kube.nodeErr
	}
	if err := d.classify(inv); err != nil {
		return Result{Report: d.rep}, err
	}
	if len(d.instances) == 0 {
		if d.sourceKind == plan.Swizzin {
			return Result{Report: d.rep}, errors.New("no swizzin app found: none of the installed apps is one box migrates into its catalog")
		}
		return Result{Report: d.rep}, errors.New("no catalog app runs in the source: discovery found no workload whose image is one of the apps box installs")
	}
	for _, in := range d.instances {
		if err := d.readApp(ctx, in); err != nil {
			return Result{Report: d.rep}, err
		}
	}
	data, err := d.findData(ctx)
	if err != nil {
		return Result{Report: d.rep}, err
	}
	p := d.plan(data)
	raw, err := src.Raw(ctx)
	if err != nil {
		return Result{Report: d.rep}, fmt.Errorf("read the source's manifests: %w", err)
	}
	d.rep.Raw = raw
	d.syncInventory()
	return Result{Plan: p, Report: d.rep, Inventory: d.inv}, nil
}

// note records something the operator should know that stops nothing.
func (d *discovery) note(format string, args ...any) {
	d.rep.Notes = append(d.rep.Notes, fmt.Sprintf(format, args...))
}

// now is when the plan says the source was read.
func (d *discovery) now() time.Time {
	if d.opt.Now != nil {
		return d.opt.Now()
	}
	return time.Now()
}

// inScope says whether a workload is part of this migration: an operator who
// named namespaces meant the rest of the cluster is not this seedbox. It filters
// what a saved directory holds, because a directory is every namespace it was
// saved from; the cluster source also lists only what those namespaces allow.
func (d *discovery) inScope(wl Workload) bool {
	if len(d.opt.Namespaces) == 0 {
		return true
	}
	for _, ns := range d.opt.Namespaces {
		if ns == wl.Namespace {
			return true
		}
	}
	return false
}

// instance is one catalog app as the source ran it.
type instance struct {
	// name is box's instance name: the key in the plan, and what every
	// rewriter is handed.
	name string
	// app is the catalog app it is an instance of.
	app string
	// info is that app's entry in the catalog.
	info appInfo
	// kind, sourceName and image are the observation's platform identity.
	kind, sourceName, image, version string
	// config is the app's config as its rewriters see it.
	config         ConfigTree
	storesOwnPaths bool
	// paths maps app-visible roots onto host roots.
	paths []PathMap
	// owner is the account the source observed.
	owner Owner
	// routes are the source's address rules for the app.
	routes []Route
	// wl is the source workload; container is the workload's container that runs
	// the app. Both are Kubernetes facts; another source leaves them zero.
	wl        Workload
	container Container
	// kube is the Kubernetes adapter's platform facts for this app.
	kube *kubeApp
	// configMount is the container directory the app's config is mounted at,
	// and configDir the host directory behind it. configVolume is the volume,
	// which a mount of the same volume elsewhere must not count as data.
	configMount  string
	configDir    string
	configVolume string
	// ports are the ports the app listened on in the source.
	ports []int
	// downloadCategory is the qBittorrent category this app's own download
	downloadCategory string
	// mediaServer is the server a Seerr signs in to, plex or jellyfin, read
	// from its settings; empty for every other app.
	mediaServer string
	// musicFolder is the directory a Navidrome library scans, as its pod saw it;
	// empty for every other app and for one that never started.
	musicFolder string
	// home is where the source image keeps its own files, as the container saw
	// it, and homeHost the same directory on the host. Both are empty for an app
	// whose files are all in its config, and for a home not on a host mount.
	home, homeHost string
	// storedPaths are host data paths the source's own metadata named outside
	// its config tree.
	storedPaths []string
}

// applyApp fills an instance's neutral fields from the observation.
func (in *instance) applyApp(app App) {
	in.config = app.Config
	in.paths = app.Paths
	in.owner = app.Owner
	in.kind = app.Kind
	in.sourceName = app.Source
	in.image = app.Image
	in.version = app.Version
	in.routes = app.Routes
	in.home, in.homeHost = app.Home, app.HomeHost
	in.storedPaths = append([]string(nil), app.StoredPaths...)
	if len(app.Ports) > 0 {
		in.ports = append([]int(nil), app.Ports...)
	}
	if app.kube != nil {
		in.kube = app.kube
		in.configMount = app.kube.cm.dir
		in.configDir = app.kube.cm.host
		in.configVolume = app.kube.cm.mount.Volume
	} else {
		in.configMount = app.Config.Visible
		if dir, ok := app.Config.IdentityDir(); ok {
			in.configDir = dir
		} else if len(app.Config.Entries) > 0 {
			in.configDir = app.Config.Entries[0].From
		}
	}
}

// classify decides which source apps are catalog apps, and what box will call
// each one. Workloads it does not migrate go to the report and the plan's
// Outside list: an install commonly runs something box has no app for, and
// migrating half of it silently is the failure this list exists to prevent. The
// containers of a migrated app's own pod that the chart's pod cannot carry are
// listed there too, for the same reason.
func (d *discovery) classify(inv Inventory) error {
	byName := make(map[string]*instance, len(inv.Apps))
	if inv.kube != nil {
		for i, wl := range inv.kube.wls {
			if !d.inScope(wl) {
				continue
			}
			in, why, err := classifyWorkload(wl)
			if err != nil {
				return err
			}
			if in == nil {
				d.rep.Skipped = append(d.rep.Skipped, Skipped{Workload: workloadID(wl), Why: why})
				continue
			}
			if app, ok := inv.kube.appsByWorkload[i]; ok {
				in.applyApp(app)
			}
			if prev, dup := byName[in.name]; dup {
				return fmt.Errorf("two workloads are both box's %s instance: %s and %s; migrate one seedbox, so the second has to be removed or renamed",
					in.name, workloadID(prev.wl), workloadID(wl))
			}
			byName[in.name] = in
			d.sidecars(wl, in)
		}
	} else {
		for _, app := range inv.Apps {
			in := &instance{name: app.Name, app: app.Catalog, info: catalogApps[app.Catalog]}
			in.applyApp(app)
			if prev, dup := byName[in.name]; dup {
				return fmt.Errorf("two source apps are both box's %s instance: %s and %s; migrate one seedbox, so the second has to be removed or renamed",
					in.name, prev.sourceName, app.Source)
			}
			byName[in.name] = in
		}
	}
	for _, in := range byName {
		d.instances = append(d.instances, in)
	}
	sort.Slice(d.instances, func(i, j int) bool { return d.instances[i].name < d.instances[j].name })
	sort.Slice(d.rep.Skipped, func(i, j int) bool { return d.rep.Skipped[i].Workload < d.rep.Skipped[j].Workload })
	return nil
}

// syncInventory writes each planned instance's final fields back into the
// observation, so callers get the ConfigTree and ports discovery actually used.
func (d *discovery) syncInventory() {
	d.inv.Host.MachineID = d.opt.MachineID
	if len(d.opt.Namespaces) > 0 {
		d.inv.Host.Scope = sortedNamespaces(d.opt.Namespaces)
	}
	apps := make([]App, 0, len(d.instances))
	for _, in := range d.instances {
		app := App{
			Name: in.name, Catalog: in.app, Source: in.sourceName, Kind: in.kind,
			Owner: in.owner, Image: in.image, Version: in.version, Config: in.config, Paths: in.paths,
			Home: in.home, HomeHost: in.homeHost, StoredPaths: append([]string(nil), in.storedPaths...),
			Ports:  append([]int(nil), in.ports...),
			Routes: in.routes, kube: in.kube,
		}
		if app.Source == "" {
			app.Source = in.wl.Name
		}
		if app.Kind == "" {
			app.Kind = d.sourceKind
		}
		if app.Image == "" && in.kube != nil {
			app.Image = in.container.Image
		}
		apps = append(apps, app)
	}
	d.inv.Apps = apps
}

// classifyWorkload maps one workload onto a catalog app and box's instance
// name, or says why it is not one. An error is two apps in one pod, which no
func classifyWorkload(wl Workload) (*instance, string, error) {
	app, container, other, ok := wl.catalogContainer()
	if !ok {
		return nil, fmt.Sprintf("no container runs an image the catalog knows: %s", strings.Join(wl.images(), ", ")), nil
	}
	if other != "" {
		return nil, "", fmt.Errorf("workload %s runs two catalog apps (%s and %s): one workload is one app, so split it first", workloadID(wl), app, other)
	}
	info := catalogApps[app]
	name, ok := instanceName(app, info, wl.Name)
	if !ok {
		return nil, fmt.Sprintf("%s takes no second instance, and %q is not its name", app, wl.Name), nil
	}
	return &instance{name: name, app: app, info: info, wl: wl, container: container}, "", nil
}

// catalogContainer is the container whose image is a catalog app, and the other
// app a container of the same workload runs if there is one.
func (wl Workload) catalogContainer() (app string, c Container, other string, ok bool) {
	for _, ct := range wl.Containers {
		name, found := imageApp(ct.Image)
		if !found {
			continue
		}
		if !ok {
			app, c, ok = name, ct, true
			continue
		}
		if name != app {
			return app, c, name, true
		}
	}
	return app, c, "", ok
}

// sidecars records the pod's other containers. The chart writes one pod spec and
// it carries the app alone, so a second container -- a real source ran a metrics
// exporter beside Plex -- has no home after the migration. It is listed as
// <namespace>/<workload>/<container> so the operator can find what has to come
// back by hand, and the reason names the image discovery dropped.
func (d *discovery) sidecars(wl Workload, in *instance) {
	for _, c := range wl.Containers {
		if c.Name == in.container.Name {
			continue
		}
		d.rep.Skipped = append(d.rep.Skipped, Skipped{
			Workload: workloadID(wl) + "/" + c.Name,
			Why: fmt.Sprintf("its pod's %s container (image %s) is not the app, and the chart's pod carries only %s",
				c.Name, c.Image, in.app),
		})
	}
}

// workloadID is a workload as a message names it.
func workloadID(wl Workload) string { return wl.Namespace + "/" + wl.Name }

// images is the workload's container images, for a report that has to say what
// it did not recognise.
func (wl Workload) images() []string {
	out := make([]string, 0, len(wl.Containers))
	for _, c := range wl.Containers {
		out = append(out, c.Image)
	}
	return out
}

// trimDir returns what p has after dir when dir covers it whole at a segment
// under /downloads, and mapping it as though it were would point an app at a
func trimDir(p, dir string) (string, bool) {
	p, dir = path.Clean(p), path.Clean(dir)
	if dir == "/" {
		if p == "/" {
			return "", true
		}
		return p, true
	}
	if p == dir {
		return "", true
	}
	if rest, ok := strings.CutPrefix(p, dir+"/"); ok {
		return rest, true
	}
	return "", false
}

// mountAt returns the container's mount whose path is dir, cleaned.
func (c Container) mountAt(dir string) (Mount, bool) {
	for _, m := range c.Mounts {
		if path.Clean(m.Path) == path.Clean(dir) {
			return m, true
		}
	}
	return Mount{}, false
}

// mountOf is the deepest of the container's mounts that covers dir. The volume
// behind a mount may name no host directory at all: the caller says what that
// means.
func (c Container) mountOf(dir string) (Mount, bool) {
	best := -1
	var found Mount
	for _, m := range c.Mounts {
		if _, ok := trimDir(dir, m.Path); !ok || len(path.Clean(m.Path)) <= best {
			continue
		}
		best, found = len(path.Clean(m.Path)), m
	}
	return found, best >= 0
}

// isConfigMount says a mount is the app's config claim: the same container path,
// or the volume behind the config directory when it is mounted above it.
func (in *instance) isConfigMount(m Mount) bool {
	return path.Clean(m.Path) == in.configMount || (m.Volume == in.configVolume && covers(m.Path, in.configMount))
}

// appConfig is one app's config as the readers take it.
func (d *discovery) appConfig(in *instance) appConfig {
	return appConfig{d: d, tree: in.config, dir: in.configDir}
}

// onConfig says a container path is on the app's config claim, which is a claim
// and never data.
func (in *instance) onConfig(containerPath string) bool {
	if in.kube == nil {
		return false
	}
	m, ok := in.container.mountOf(containerPath)
	return ok && in.isConfigMount(m)
}

func (in *instance) ownRules() []plan.PathRule {
	var out []plan.PathRule
	for _, e := range in.config.Entries {
		if e.Dir && (strings.HasPrefix(e.From, "/var/lib/") || strings.HasPrefix(e.From, "/etc/")) {
			out = append(out, plan.PathRule{From: e.From, To: path.Join(configPath, e.To)})
		}
	}
	return out
}

func (in *instance) ownsPath(stored string) bool {
	for _, r := range in.ownRules() {
		if _, ok := trimDir(stored, r.From); ok {
			return true
		}
	}
	return false
}

// mountHost is the host directory of the mount a container path came from: the
// whole tree the operator mounted there, not the path inside it. False when that
// mount is the config claim or names no host directory.
func (in *instance) mountHost(containerPath string) (string, bool) {
	if in.kube == nil {
		host, ok := in.pathMapHost(containerPath)
		return host, ok
	}
	m, ok := in.container.mountOf(containerPath)
	if !ok || in.isConfigMount(m) {
		return "", false
	}
	vol, ok := in.wl.Volumes[m.Volume]
	if !ok || vol.HostPath == "" {
		return "", false
	}
	return path.Clean(vol.HostPath), true
}

// hostDirOf maps an app-visible path onto the host directory that holds it: the
// deepest PathMap covering it, and whatever the path adds below that root.
func (in *instance) hostDirOf(visible string) (string, bool) {
	if len(in.paths) == 0 && in.kube != nil {
		return in.hostDirOf(visible)
	}
	best := -1
	host := ""
	for _, pm := range in.paths {
		rest, ok := trimDir(visible, pm.Visible)
		if !ok || len(path.Clean(pm.Visible)) <= best {
			continue
		}
		best = len(path.Clean(pm.Visible))
		host = path.Join(pm.Host, rest)
	}
	if best < 0 {
		return "", false
	}
	return canonicalPath(host), true
}

// pathMapHost is the whole host root of the deepest PathMap covering visible.
func (in *instance) pathMapHost(visible string) (string, bool) {
	best := -1
	host := ""
	for _, pm := range in.paths {
		if _, ok := trimDir(visible, pm.Visible); !ok || len(path.Clean(pm.Visible)) <= best {
			continue
		}
		best = len(path.Clean(pm.Visible))
		host = path.Clean(pm.Host)
	}
	if best < 0 {
		return "", false
	}
	return host, true
}

// portNamed is a port of the workload's pod by the name its container declares
// it under. Every container is searched and not just the app's, because a
// Service's targetPort may name a sidecar's port: that Service then forwards to
// the sidecar, which is exactly what a rule must not call the app's address.
func (wl Workload) portNamed(name string) (int, bool) {
	for _, c := range wl.Containers {
		if p, ok := c.PortNames[name]; ok {
			return p, true
		}
	}
	return 0, false
}

// hostDirOf maps a path inside the container onto the host directory that holds
// it: the deepest mount covering it, and whatever the path adds below that
// mount. A path no host-backed mount covers has no host directory, which is the
// answer the callers refuse on.
func (wl Workload) hostDirOf(c Container, containerPath string) (string, bool) {
	best := -1
	host := ""
	for _, m := range c.Mounts {
		vol, ok := wl.Volumes[m.Volume]
		if !ok || vol.HostPath == "" {
			continue
		}
		rest, ok := trimDir(containerPath, m.Path)
		if !ok || len(path.Clean(m.Path)) <= best {
			continue
		}
		best = len(path.Clean(m.Path))
		host = path.Join(vol.HostPath, rest)
	}
	if best < 0 {
		return "", false
	}
	return canonicalPath(host), true
}
