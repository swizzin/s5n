package bootstrap

// A host can arrive with another tool's CNI configuration: containerd's example network,
// a podman bridge. CNI takes the first file by name, k0s writes its own only when it is
// absent, so a cluster box installs can start its first pods outside the podCIDR -- the
// network the host guard covers.

import (
	"os"
	"path/filepath"
	"sort"
	"strings"
)

// CNIDir is where the kubelet reads the network configurations it hands a new pod.
const CNIDir = "/etc/cni/net.d"

// kubeRouterCNIConfig is the one file k0s's CNI installer writes there, and only when
// it is missing (k0sproject/k0s pkg/component/controller/kuberouter.go:287-293 at
// v1.37.2+k0s.1).
const kubeRouterCNIConfig = "10-kuberouter.conflist"

// foreignCNIConfigs is every network configuration in dir that is not k0s's own, in
// name order: the ones CNI can pick before kube-router's.
func foreignCNIConfigs(dir string) ([]string, error) {
	entries, err := os.ReadDir(dir)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, nil
		}
		return nil, err
	}
	var out []string
	for _, e := range entries {
		if e.IsDir() || e.Name() == kubeRouterCNIConfig {
			continue
		}
		switch filepath.Ext(e.Name()) {
		case ".conf", ".conflist", ".json":
		default:
			continue
		}
		out = append(out, e.Name())
	}
	sort.Strings(out)
	return out, nil
}

// cniRefusal is why box will not install k0s beside another network config: each file
// by its path, and the one thing to do. Empty when the directory holds nothing else.
func cniRefusal(dir string) string {
	foreign, err := foreignCNIConfigs(dir)
	if err != nil {
		return ""
	}
	lines := make([]string, 0, len(foreign))
	for _, name := range foreign {
		lines = append(lines, filepath.Join(dir, name)+": another network config; move it aside, then run box bootstrap again")
	}
	return strings.Join(lines, "\n")
}
