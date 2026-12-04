package seedbox

import (
	"fmt"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Volume is one of a seedbox's two volumes: the host directory the grant
// records, and the claim box creates for it. Kind is the chart's name for the
// volume, which is also the values key under `storage`.
type Volume struct {
	Kind  string
	Path  string
	Claim string
}

// VolumeKinds is the chart's two storage keys, in creation order: data first,
// because a box whose data claim is missing has something to lose.
var VolumeKinds = []string{"data", "config"}

// ClaimName is the claim box creates for one volume of one seedbox, named per
// namespace: a PersistentVolume is cluster-scoped, so a fixed name would collide
// between two boxes on one host.
func ClaimName(namespace, kind string) string {
	return namespace + "-s5n-" + kind
}

// Login is the account root's login admits, the grant's box-only record of who
// this box belongs to. An apply with a host to serve needs it: that host's
// access_control rule admits exactly this account.
func (s *Seedbox) Login() (string, error) {
	name, _ := s.Grant.data["login"].(string)
	if strings.TrimSpace(name) == "" {
		return "", fmt.Errorf("%s: login is missing; it is the account root's login admits, and an app host cannot be served without its rule: run `box configure` as root", s.Grant.Path)
	}
	return name, nil
}

// Namespace is the grant's `namespace` key: it names the release namespace and
// every object box creates beside the release, so it is read before Helm.
func (s *Seedbox) Namespace() (string, error) {
	ns, _ := s.Grant.data["namespace"].(string)
	if strings.TrimSpace(ns) == "" {
		return "", fmt.Errorf("%s: namespace is missing or is not a name; the grant is what names the release namespace", s.Grant.Path)
	}
	return ns, nil
}

// Owner is the grant's global.puid: the account every file of this box belongs to,
// and so the one a config root box opens is trusted to belong to.
func (s *Seedbox) Owner() (int, bool) {
	ids, _ := s.Grant.data["global"].(map[string]any)
	switch v := ids["puid"].(type) {
	case int:
		return v, true
	case int64:
		return int(v), true
	case uint64:
		return int(v), true
	case float64:
		return int(v), true
	}
	return 0, false
}

// Storage reads the grant's two host paths and derives the claims box creates: the
// one place that names a volume, so the PV, the claim and the chart cannot
// disagree.
//
// The path is required and absolute: a relative one resolves against whatever
// directory box ran in, which is how a box mounts an empty volume beside its data.
func (s *Seedbox) Storage() ([]Volume, error) {
	ns, err := s.Namespace()
	if err != nil {
		return nil, err
	}
	out := make([]Volume, 0, len(VolumeKinds))
	for _, kind := range VolumeKinds {
		path, err := s.hostPath(kind)
		if err != nil {
			return nil, err
		}
		out = append(out, Volume{Kind: kind, Path: path, Claim: ClaimName(ns, kind)})
	}
	return out, nil
}

// hostPath is one storage.<kind>.path, with the line the operator can fix.
func (s *Seedbox) hostPath(kind string) (string, error) {
	key := "storage." + kind + ".path"
	n, ok, err := s.Grant.lookup(key)
	if err != nil {
		return "", err
	}
	missing := fmt.Errorf("%s: %s is missing; box needs the host directory that backs this box's %s volume", s.Grant.Path, key, kind)
	if !ok || n.Kind != yaml.ScalarNode || (n.Tag != "!!str" && n.Tag != "") {
		return "", missing
	}
	path := strings.TrimSpace(n.Value)
	if path == "" {
		return "", missing
	}
	if !strings.HasPrefix(path, "/") {
		return "", fmt.Errorf("%s:%d: %s = %q: a host path must be absolute", s.Grant.Path, n.Line, key, path)
	}
	return path, nil
}

// claims is the storage block box writes into the effective values: the claim
// names it creates. No file carries them, so it is applied last.
func claims(vols []Volume) map[string]any {
	storage := make(map[string]any, len(vols))
	for _, v := range vols {
		storage[v.Kind] = map[string]any{"existingClaim": v.Claim}
	}
	return map[string]any{"storage": storage}
}
