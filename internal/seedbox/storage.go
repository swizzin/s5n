package seedbox

import (
	"errors"
	"fmt"
	"path/filepath"
	"strings"

	"go.yaml.in/yaml/v3"
)

// Volume is one of a seedbox's volumes: the host directory the grant records, and
// the claim box creates for it. Kind is the chart's name for the volume, which is
// also the values key under `storage`; Mount is the grant's name for a mount, empty
// for data and config.
type Volume struct {
	Kind  string
	Path  string
	Claim string
	Mount string
}

// Key is the grant key that holds this volume's host path.
func (v Volume) Key() string {
	if v.Mount != "" {
		return "storage.mounts." + v.Mount + ".path"
	}
	return "storage." + v.Kind + ".path"
}

// VolumeKinds is the chart's two storage keys, in creation order: data first,
// because a box whose data claim is missing has something to lose. Mounts follow.
var VolumeKinds = []string{"data", "config"}

// strTag is how the YAML parser tags a plain string, the only scalar a host path may be.
const strTag = "!!str"

// MountPrefix is the chart's name for a granted mount's volume: storage.mounts.<name>
// is volume mount-<name>, mounted at /data/<name>.
const MountPrefix = "mount-"

// ContractDirs are the directories the data contract owns under /data, which no mount
// may shadow: a mount at one of these would hide a qBittorrent category, an Arr root
// folder or Syncthing's default folder. values.yaml names the same three for people.
var ContractDirs = []string{"downloads", "media", "sync"}

// MaxMountName bounds a mount's name, which becomes a directory name and half a claim
// name.
const MaxMountName = 40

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
	return s.id("puid")
}

func (s *Seedbox) Group() (int, bool) {
	return s.id("pgid")
}

func (s *Seedbox) id(key string) (int, bool) {
	ids, _ := s.Grant.data["global"].(map[string]any)
	switch v := ids[key].(type) {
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

// Storage reads the grant's host paths and derives the claims box creates: the one
// place that names a volume, so the PV, the claim and the chart cannot disagree.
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
	mounts, err := s.mounts(ns)
	if err != nil {
		return nil, err
	}
	return append(out, mounts...), nil
}

// mounts reads storage.mounts.<name>.path, in name order, after data and config. A
// mount lands under the data root in the pod, so its host directory may not overlap
// either root, and two mounts may not name one directory.
func (s *Seedbox) mounts(namespace string) ([]Volume, error) {
	sec, _ := s.Grant.data["storage"].(map[string]any)
	entry, ok := sec["mounts"]
	if !ok || entry == nil {
		return nil, nil
	}
	table, ok := entry.(map[string]any)
	if !ok {
		return nil, fmt.Errorf("%s: storage.mounts must be a mapping of names to host directories", s.Grant.Path)
	}
	var out []Volume
	paths := make(map[string]string, len(table))
	for _, name := range sortedKeys(table) {
		key := "storage.mounts." + name + ".path"
		if err := ValidMountName(name); err != nil {
			return nil, fmt.Errorf("%s: storage.mounts.%s: %w", s.Grant.Path, name, err)
		}
		path, err := s.mountPath(name)
		if err != nil {
			return nil, err
		}
		if other, ok := paths[filepath.Clean(path)]; ok {
			return nil, fmt.Errorf("%s: %s and %s are both %s: one host directory is one mount", s.Grant.Path, other, key, path)
		}
		paths[filepath.Clean(path)] = key
		out = append(out, Volume{Kind: MountPrefix + name, Path: path, Claim: ClaimName(namespace, MountPrefix+name), Mount: name})
	}
	for _, mount := range out {
		for _, root := range VolumeKinds {
			rootPath, err := s.hostPath(root)
			if err != nil {
				return nil, err
			}
			if overlaps(mount.Path, rootPath) {
				return nil, fmt.Errorf("%s: %s = %s overlaps storage.%s.path %s, and a mount is served inside that tree: grant a directory outside it",
					s.Grant.Path, mount.Key(), mount.Path, root, rootPath)
			}
		}
	}
	return out, nil
}

// mountPath is one mount's host directory, with the line the operator can fix.
func (s *Seedbox) mountPath(name string) (string, error) {
	key := "storage.mounts." + name + ".path"
	n, ok, err := s.Grant.lookup(key)
	if err != nil {
		return "", err
	}
	missing := fmt.Errorf("%s: %s is missing; box needs the host directory this mount serves", s.Grant.Path, key)
	if !ok || n.Kind != yaml.ScalarNode || (n.Tag != strTag && n.Tag != "") {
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

// ValidMountName refuses a name the pod cannot carry: it is a directory under /data, a
// DNS label's characters, and the claim always begins with "<namespace>-s5n-mount-".
func ValidMountName(name string) error {
	if name == "" {
		return errors.New("a mount needs a name")
	}
	if len(name) > MaxMountName {
		return fmt.Errorf("a mount name is at most %d characters, and this one is %d", MaxMountName, len(name))
	}
	for i, r := range name {
		lower := r >= 'a' && r <= 'z'
		digit := r >= '0' && r <= '9'
		dash := r == '-'
		if !lower && !digit && !dash {
			return errors.New("a mount name is lowercase letters, digits and dashes")
		}
		if dash && (i == 0 || i == len(name)-1) {
			return errors.New("a mount name cannot start or end with a dash")
		}
	}
	for _, dir := range ContractDirs {
		if name == dir {
			return fmt.Errorf("%q is one of the data contract's directories, and a mount there would hide it: pick another name", name)
		}
	}
	return nil
}

// overlaps reports whether two cleaned host paths are one directory or one inside the
// other.
func overlaps(a, b string) bool {
	a, b = filepath.Clean(a), filepath.Clean(b)
	if a == b {
		return true
	}
	return strings.HasPrefix(a, strings.TrimSuffix(b, "/")+"/") || strings.HasPrefix(b, strings.TrimSuffix(a, "/")+"/")
}

// hostPath is one storage.<kind>.path, with the line the operator can fix.
func (s *Seedbox) hostPath(kind string) (string, error) {
	key := "storage." + kind + ".path"
	n, ok, err := s.Grant.lookup(key)
	if err != nil {
		return "", err
	}
	missing := fmt.Errorf("%s: %s is missing; box needs the host directory that backs this box's %s volume", s.Grant.Path, key, kind)
	if !ok || n.Kind != yaml.ScalarNode || (n.Tag != strTag && n.Tag != "") {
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
		if v.Mount != "" {
			mounts, _ := storage["mounts"].(map[string]any)
			if mounts == nil {
				mounts = make(map[string]any)
				storage["mounts"] = mounts
			}
			mounts[v.Mount] = map[string]any{"existingClaim": v.Claim}
			continue
		}
		storage[v.Kind] = map[string]any{"existingClaim": v.Claim}
	}
	return map[string]any{"storage": storage}
}
