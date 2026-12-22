package main

// migrate_source.go selects the migration source and resolves logical source
// host paths under --root for the swizzin reader.

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"syscall"

	"github.com/swizzin/s5n/internal/bootstrap"
	"github.com/swizzin/s5n/internal/migrate/discover"
	"github.com/swizzin/s5n/internal/migrate/discover/swizzin"
)

// Source names as --source spells them.
const (
	sourceSwizzin    = "swizzin"
	sourceKubernetes = "kubernetes"
)

// sourceRecordPath is the cluster record source detection reads; tests point
// it at an empty path.
var sourceRecordPath = bootstrap.RecordPath

// sourceProbes is the one list of sources detection and --source know about:
// a new source adds one entry here.
func sourceProbes(o discoverOptions) []discover.Probe {
	root := o.Root
	if root == "" {
		root = "/"
	}
	return []discover.Probe{
		{
			Name:   sourceSwizzin,
			Found:  "a swizzin install",
			Detect: func() (bool, error) { return swizzin.Detect(root), nil },
			Build:  func() (discover.Source, error) { return buildSwizzinSource(o, root) },
		},
		{
			Name:   sourceKubernetes,
			Found:  "a Kubernetes cluster to read",
			Detect: func() (bool, error) { return detectKubernetesSource(o, root) },
			Build:  func() (discover.Source, error) { return buildKubernetesSource(o) },
		},
	}
}

// buildSwizzinSource builds the swizzin reader, refusing Kubernetes-only flags.
func buildSwizzinSource(o discoverOptions, root string) (discover.Source, error) {
	if o.FromDir != "" {
		return nil, errors.New("--source swizzin reads a host root, not saved Kubernetes manifests: leave --from-dir out")
	}
	if o.Kubeconfig != "" {
		return nil, errors.New("--source swizzin reads a host root, not a Kubernetes cluster: leave --kubeconfig out")
	}
	return swizzin.New(root), nil
}

// detectKubernetesSource reports whether a Kubernetes source is named or
// recorded, returning its unreadable-kubeconfig error when it is present.
func detectKubernetesSource(o discoverOptions, root string) (bool, error) {
	if o.FromDir != "" {
		return true, nil
	}
	if !kubeconfigNamed(o) {
		return false, nil
	}
	if boxsOwnCluster(o) && swizzin.Detect(root) {
		return false, nil
	}
	_, err := resolveKubeconfig(o.Kubeconfig, sourceRecordPath)
	return true, err
}

func boxsOwnCluster(o discoverOptions) bool {
	if o.Kubeconfig != "" || os.Getenv("KUBECONFIG") != "" {
		return false
	}
	rec, err := bootstrap.FilesystemRecords{Path: sourceRecordPath}.Load()
	return err == nil && rec != nil && rec.Source == bootstrap.SourceK0sManaged
}

// kubeconfigNamed reports whether any Kubernetes source is named or recorded.
func kubeconfigNamed(o discoverOptions) bool {
	if o.Kubeconfig != "" {
		return true
	}
	for _, p := range filepath.SplitList(os.Getenv("KUBECONFIG")) {
		if p != "" {
			return true
		}
	}
	_, found, err := bootstrap.FilesystemRecords{Path: sourceRecordPath}.RecordedKubeconfig()
	return found || err != nil
}

// buildKubernetesSource builds the saved-manifest or live-cluster source.
func buildKubernetesSource(o discoverOptions) (discover.Source, error) {
	if o.FromDir != "" {
		return discover.NewDirectory(os.DirFS(o.FromDir)), nil
	}
	kc, err := resolveKubeconfig(o.Kubeconfig, sourceRecordPath)
	if err != nil {
		return nil, err
	}
	return discover.NewCluster(kc, o.Namespaces)
}

// findSourceProbe finds the probe named by --source.
func findSourceProbe(probes []discover.Probe, name string) (discover.Probe, bool) {
	for _, p := range probes {
		if p.Name == name {
			return p, true
		}
	}
	return discover.Probe{}, false
}

// sourceNames lists the probe names in a stable order for an error.
func sourceNames(probes []discover.Probe) string {
	names := make([]string, len(probes))
	for i, p := range probes {
		names[i] = p.Name
	}
	sort.Strings(names)
	if len(names) == 1 {
		return names[0]
	}
	return strings.Join(names[:len(names)-1], ", ") + " or " + names[len(names)-1]
}

// selectedSourceName is the source --source picks, or auto-detection's single
// answer. More than one source on the host is refused before any write.
func (o discoverOptions) selectedSourceName() (string, error) {
	probes := sourceProbes(o)
	name := strings.ToLower(strings.TrimSpace(o.Source))
	if name != "" && name != "auto" {
		if _, ok := findSourceProbe(probes, name); !ok {
			return "", fmt.Errorf("--source %q is not a source: name %s", o.Source, sourceNames(probes))
		}
		return name, nil
	}
	found := discover.DetectProbes(probes)
	switch len(found) {
	case 0:
		return "", nil
	case 1:
		if found[0].Err != nil {
			return "", found[0].Err
		}
		return found[0].Name, nil
	default:
		return "", discover.MultiSourceError(found)
	}
}

// rootDevice is discovery's Options.Device resolvable under root.
func rootDevice(root string) func(string) (uint64, error) {
	root = filepath.Clean(root)
	return func(p string) (uint64, error) {
		logical := path.Clean(p)
		for {
			full := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(logical, "/")))
			var st syscall.Stat_t
			err := syscall.Stat(full, &st)
			if err == nil {
				return uint64(st.Dev), nil
			}
			if !errors.Is(err, fs.ErrNotExist) {
				return 0, err
			}
			parent := path.Dir(logical)
			if parent == logical {
				return 0, err
			}
			logical = parent
		}
	}
}

// rootDir is discovery's Options.RootDir for a fixture root: the nearest
// existing directory above a logical path, still spelled logically.
func rootDir(root string) func(string) string {
	root = filepath.Clean(root)
	return func(p string) string {
		logical := path.Clean(p)
		for {
			full := filepath.Join(root, filepath.FromSlash(strings.TrimPrefix(logical, "/")))
			if info, err := os.Stat(full); err == nil && info.IsDir() {
				return logical
			}
			parent := path.Dir(logical)
			if parent == logical {
				return logical
			}
			logical = parent
		}
	}
}
