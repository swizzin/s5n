// Command e2eimages maintains the image cache the e2e jobs pull from: it lists
// the pinned images, verifies cached blobs, starts the local pull-through
// registries and writes the containerd mirror files.
//
// Usage:
//
//	e2eimages key [all|k0s|ngf]
//	e2eimages list [all|k0s|ngf]
//	e2eimages verify
//	e2eimages start [all|k0s|ngf]
//	e2eimages stop
//	e2eimages kind-config <base.yaml> <out.yaml>
//	e2eimages k0s-config <containerd.d dir>
package main

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"go.yaml.in/yaml/v3"
)

const (
	registryImage = "registry:3@sha256:41d26afe8fcc6a4207477775043700b6a3af939268b9d5b44b8af9bd6aeef2c0"
	cacheFormat   = "s5n-e2e-images-v3"
	scopeAll      = "all"
	scopeK0s      = "k0s"
	scopeNGF      = "ngf"
	hostDocker    = "docker.io"
)

// envoyGatewayDefaults are the images Envoy Gateway's controller creates
// besides the gateway image the chart names. The proxy image is the controller's
// own default (envoyproxy/gateway api/v1alpha1/shared_types.go at the tagged
// release), and the ratelimit image comes from the gateway-helm values.
// A version with no entry here is pulled on demand, uncached.
type envoyGatewayDefault struct {
	ratelimit string
	proxy     string
}

var envoyGatewayDefaults = map[string]envoyGatewayDefault{
	"1.10.1": {
		ratelimit: "docker.io/envoyproxy/ratelimit:a7a61514",
		proxy:     "docker.io/envoyproxy/envoy:distroless-v1.40.2@sha256:09ca6f2140a61ad8df11779a4a30d52b48433d444466328494f9188c9c35eded",
	},
	"1.9.3": {
		ratelimit: "docker.io/envoyproxy/ratelimit:5ae0682e",
		proxy:     "docker.io/envoyproxy/envoy:distroless-v1.39.5@sha256:9d84a586119a27b50437dbb01eccd4722832741539b1ed53c8e9d6da6067a6e0",
	},
}

// k0sImages are the control-plane images a k0s release pulls from quay.io.
// The e2e starts one patch behind the tree's pin and updates to it, so both
// versions' images are cached. A version with no entry here is pulled on demand, uncached.
var k0sImages = map[string][]string{
	"v1.37.4+k0s.0": {
		"quay.io/k0sproject/apiserver-network-proxy-agent:v0.37.2-k0s.1",
		"quay.io/k0sproject/pause:3.10.2-0",
		"quay.io/k0sproject/kube-proxy:v1.37.4-k0s.0",
		"quay.io/k0sproject/coredns:1.14.7-k0s.3",
		"quay.io/k0sproject/kube-router:v2.11.2-iptables1.8.13-k0s.1",
		"quay.io/k0sproject/cni-node:v1.9.1-k0s.3",
	},
	"v1.37.3+k0s.0": {
		"quay.io/k0sproject/apiserver-network-proxy-agent:v0.37.2-k0s.0",
		"quay.io/k0sproject/pause:3.10.2-0",
		"quay.io/k0sproject/kube-proxy:v1.37.3",
		"quay.io/k0sproject/coredns:1.14.7-k0s.2",
		"quay.io/k0sproject/kube-router:v2.11.2-iptables1.8.13-k0s.0",
		"quay.io/k0sproject/cni-node:v1.9.1-k0s.3",
	},
}

var k0sPrehop = map[string]string{
	"v1.37.4+k0s.0": "v1.37.3+k0s.0",
}

// fixtureRefs reads the test fixtures pinned by digest in the e2e scripts.
// Published releases older than this tree (old-box and upgrade install them
// before moving to this chart) are not cached: their images are fetched on
// demand through the same local registries, and keeping them would push the
// repository cache past its 10 GB limit.
type Image struct {
	Ref    string
	Host   string
	Repo   string
	Tag    string
	Digest string
}

type variant struct {
	Repository string `yaml:"repository"`
	Tag        string `yaml:"tag"`
	Digest     string `yaml:"digest"`
}

type platformPin struct {
	Authelia     string
	EnvoyGateway string
	MetalLB      string
	CertManager  string
	K0s          string
}

func main() {
	if len(os.Args) < 2 {
		usage()
	}
	var err error
	switch os.Args[1] {
	case "key":
		err = cmdKey(os.Args[2:])
	case "list":
		err = cmdList(os.Args[2:])
	case "verify":
		err = cmdVerify(os.Args[2:])
	case "start":
		err = cmdStart(os.Args[2:])
	case "stop":
		err = cmdStop()
	case "kind-config":
		err = cmdKindConfig(os.Args[2:])
	case "k0s-config":
		err = cmdK0sConfig(os.Args[2:])
	default:
		usage()
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "e2eimages:", err)
		os.Exit(1)
	}
}

func usage() {
	fmt.Fprintln(os.Stderr, "usage: e2eimages key|list|start [all|k0s|ngf] | verify | stop | kind-config <base> <out> | k0s-config <dir>")
	os.Exit(2)
}

func repoRoot() (string, error) {
	dir, err := os.Getwd()
	if err != nil {
		return "", err
	}
	for {
		if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
			return dir, nil
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			return "", errors.New("no go.mod above the working directory")
		}
		dir = parent
	}
}

func inventory(root, scope string) ([]Image, error) {
	switch scope {
	case "", scopeAll:
		scope = scopeAll
	case scopeK0s, scopeNGF:
	default:
		return nil, fmt.Errorf("unknown scope %q (want all, k0s or ngf)", scope)
	}
	if scope == scopeNGF {
		ngf, err := ngfRef(root)
		if err != nil {
			return nil, err
		}
		img, err := parseImageRef(ngf)
		if err != nil {
			return nil, err
		}
		return []Image{img}, nil
	}
	variants, err := readVariants(root)
	if err != nil {
		return nil, err
	}
	pins, err := readPlatformPins(root)
	if err != nil {
		return nil, err
	}
	platformRefs, err := platformImageRefs(pins.EnvoyGateway, pins.MetalLB, pins.CertManager, pins.Authelia)
	if err != nil {
		return nil, err
	}
	k0sRefs, err := k0sControlPlaneRefs(pins.K0s)
	if err != nil {
		return nil, err
	}
	var refs []string
	if scope == scopeK0s {
		refs = append(refs, platformRefs...)
		refs = append(refs, k0sRefs...)
	} else {
		allRefs, err := allInventoryRefs(root, variants, platformRefs, k0sRefs)
		if err != nil {
			return nil, err
		}
		refs = allRefs
	}
	seen := map[string]Image{}
	for _, ref := range refs {
		if strings.TrimSpace(ref) == "" {
			continue
		}
		img, err := parseImageRef(ref)
		if err != nil {
			return nil, err
		}
		seen[img.Ref] = img
	}
	imgs := make([]Image, 0, len(seen))
	for _, img := range seen {
		imgs = append(imgs, img)
	}
	sort.Slice(imgs, func(i, j int) bool { return imgs[i].Ref < imgs[j].Ref })
	return imgs, nil
}

func warnUnmapped(table, version string) {
	fmt.Fprintf(os.Stderr, "::warning file=hack/e2eimages/main.go::the image cache leaves out some of %s's images: add it to %s\n", version, table)
}

func k0sControlPlaneRefs(pin string) ([]string, error) {
	if _, ok := k0sImages[pin]; !ok {
		warnUnmapped("k0sImages", pin)
	}
	seen := map[string]bool{}
	var refs []string
	for _, version := range []string{pin, k0sPrehop[pin]} {
		for _, ref := range k0sImages[version] {
			if ref == "" || seen[ref] {
				continue
			}
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	return refs, nil
}

func allInventoryRefs(root string, variants map[string]map[string]variant, platformRefs, k0sRefs []string) ([]string, error) {
	var refs []string
	for _, entries := range variants {
		for _, v := range entries {
			if v.Digest == "" || v.Tag == "" || v.Repository == "" {
				continue
			}
			ref := fmt.Sprintf("%s:%s@%s", v.Repository, v.Tag, v.Digest)
			img, err := parseImageRef(ref)
			if err != nil {
				return nil, err
			}
			// Docker Hub is the registry that rate-limits the e2e. The ghcr.io
			// app images stay on the local pull-through proxy without a saved
			// entry, which keeps the repository cache under its quota.
			if img.Host != hostDocker {
				continue
			}
			refs = append(refs, img.Ref)
		}
	}
	refs = append(refs, platformRefs...)
	refs = append(refs, k0sRefs...)
	fixtures, err := fixtureRefs(root)
	if err != nil {
		return nil, err
	}
	refs = append(refs, fixtures...)
	return refs, nil
}

func readVariants(root string) (map[string]map[string]variant, error) {
	raw, err := os.ReadFile(filepath.Join(root, "charts/s5n/variants.yaml"))
	if err != nil {
		return nil, err
	}
	var out map[string]map[string]variant
	if err := yaml.Unmarshal(raw, &out); err != nil {
		return nil, fmt.Errorf("charts/s5n/variants.yaml: %w", err)
	}
	return out, nil
}

func readPlatformPins(root string) (platformPin, error) {
	raw, err := os.ReadFile(filepath.Join(root, "charts/s5n/platform.yaml"))
	if err != nil {
		return platformPin{}, err
	}
	var doc map[string]any
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return platformPin{}, fmt.Errorf("charts/s5n/platform.yaml: %w", err)
	}
	get := func(key string) (string, error) {
		v, ok := doc[key]
		if !ok {
			return "", fmt.Errorf("charts/s5n/platform.yaml has no %s pin", key)
		}
		s, ok := v.(string)
		if !ok || strings.TrimSpace(s) == "" {
			return "", fmt.Errorf("charts/s5n/platform.yaml: %s is not a string", key)
		}
		return s, nil
	}
	var p platformPin
	var errs []error
	for _, x := range []struct {
		key string
		dst *string
	}{
		{"authelia", &p.Authelia},
		{"envoyGateway", &p.EnvoyGateway},
		{"metallb", &p.MetalLB},
		{"certManager", &p.CertManager},
		{"k0s", &p.K0s},
	} {
		v, err := get(x.key)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		*x.dst = v
	}
	if err := errors.Join(errs...); err != nil {
		return platformPin{}, err
	}
	return p, nil
}

func vTag(v string) string {
	if strings.HasPrefix(v, "v") {
		return v
	}
	return "v" + v
}

func platformImageRefs(envoyGateway, metalb, certManager, authelia string) ([]string, error) {
	version := strings.TrimPrefix(envoyGateway, "v")
	defaults, ok := envoyGatewayDefaults[version]
	if !ok {
		warnUnmapped("envoyGatewayDefaults", version)
	}
	return []string{
		authelia,
		"docker.io/envoyproxy/gateway:" + vTag(envoyGateway),
		defaults.ratelimit,
		defaults.proxy,
		"quay.io/jetstack/cert-manager-controller:" + vTag(certManager),
		"quay.io/jetstack/cert-manager-webhook:" + vTag(certManager),
		"quay.io/jetstack/cert-manager-cainjector:" + vTag(certManager),
		"quay.io/jetstack/cert-manager-startupapicheck:" + vTag(certManager),
		"quay.io/metallb/controller:" + vTag(metalb),
		"quay.io/metallb/speaker:" + vTag(metalb),
	}, nil
}

func fixtureRefs(root string) ([]string, error) {
	files := []string{
		"hack/e2e-kind.sh",
		"hack/e2e/lib/source.sh",
		"hack/e2e/scenarios/migrate.sh",
		"hack/e2e/scenarios/update.sh",
	}
	refRe := regexp.MustCompile(`[A-Za-z0-9][A-Za-z0-9._/-]*:[A-Za-z0-9._-]+@sha256:[0-9a-f]{64}`)
	seen := map[string]bool{}
	var refs []string
	for _, rel := range files {
		raw, err := os.ReadFile(filepath.Join(root, rel))
		if err != nil {
			return nil, err
		}
		for _, ref := range refRe.FindAllString(string(raw), -1) {
			if !seen[ref] {
				seen[ref] = true
				refs = append(refs, ref)
			}
		}
	}
	ngf, err := ngfRef(root)
	if err != nil {
		return nil, err
	}
	refs = append(refs, ngf)
	update, err := os.ReadFile(filepath.Join(root, "hack/e2e/scenarios/update.sh"))
	if err != nil {
		return nil, err
	}
	busy := "1.37.0"
	if m := regexp.MustCompile(`BUSYBOX_VERSION=([0-9][0-9.]*)`).FindSubmatch(update); len(m) == 2 {
		busy = string(m[1])
	}
	if m := regexp.MustCompile(`busybox:\$\{BUSYBOX_VERSION\}@(sha256:[0-9a-f]{64})`).FindSubmatch(update); len(m) == 2 {
		refs = append(refs, "busybox:"+busy+"@"+string(m[1]))
	}
	return refs, nil
}

func ngfRef(root string) (string, error) {
	raw, err := os.ReadFile(filepath.Join(root, "hack/e2e-box.sh"))
	if err != nil {
		return "", err
	}
	version := "2.8.1"
	if m := regexp.MustCompile(`NGF_VERSION=\$\{NGF_VERSION:-([^}]+)\}`).FindSubmatch(raw); len(m) == 2 {
		version = string(m[1])
	}
	return "ghcr.io/nginx/nginx-gateway-fabric:" + version, nil
}

func parseImageRef(ref string) (Image, error) {
	raw := strings.TrimSpace(ref)
	if raw == "" || strings.ContainsAny(raw, " \t\r\n") {
		return Image{}, fmt.Errorf("invalid image reference %q", ref)
	}
	digest := ""
	if at := strings.Index(raw, "@"); at >= 0 {
		digest = raw[at+1:]
		raw = raw[:at]
		if !strings.HasPrefix(digest, "sha256:") || len(digest) != len("sha256:")+64 {
			return Image{}, fmt.Errorf("invalid image digest in %q", ref)
		}
		if _, err := hex.DecodeString(strings.TrimPrefix(digest, "sha256:")); err != nil {
			return Image{}, fmt.Errorf("invalid image digest in %q: %w", ref, err)
		}
	}
	slash := strings.LastIndex(raw, "/")
	colon := strings.LastIndex(raw, ":")
	if colon <= slash || colon == len(raw)-1 {
		return Image{}, fmt.Errorf("image reference %q has no tag", ref)
	}
	name, tag := raw[:colon], raw[colon+1:]
	first, rest := name, ""
	if i := strings.Index(name, "/"); i >= 0 {
		first, rest = name[:i], name[i+1:]
	}
	host := hostDocker
	repo := name
	if strings.ContainsAny(first, ".:") || first == "localhost" {
		host = first
		repo = rest
		if host == "index.docker.io" {
			host = hostDocker
		}
	}
	if repo == "" || strings.HasPrefix(repo, "/") || strings.HasSuffix(repo, "/") || strings.Contains(repo, "//") {
		return Image{}, fmt.Errorf("invalid repository in image reference %q", ref)
	}
	if host == hostDocker && !strings.Contains(repo, "/") {
		repo = "library/" + repo
	}
	canon := host + "/" + repo + ":" + tag
	if digest != "" {
		canon += "@" + digest
	}
	return Image{Ref: canon, Host: host, Repo: repo, Tag: tag, Digest: digest}, nil
}

func cacheRoot() string {
	if v := os.Getenv("S5N_E2E_IMAGE_CACHE"); v != "" {
		return v
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return filepath.Join(os.TempDir(), "s5n-ci-images-cache")
	}
	return filepath.Join(home, ".cache", "s5n-ci-images")
}

func statePath() string {
	if v := os.Getenv("S5N_E2E_IMAGE_MIRROR_STATE"); v != "" {
		return v
	}
	return ""
}

func cmdKey(args []string) error {
	root, err := repoRoot()
	if err != nil {
		return err
	}
	scope := scopeAll
	if len(args) > 1 {
		return errors.New("usage: e2eimages key [all|k0s|ngf]")
	}
	if len(args) == 1 {
		scope = args[0]
	}
	imgs, err := inventory(root, scope)
	if err != nil {
		return err
	}
	h := sha256.New()
	if _, err := io.WriteString(h, cacheFormat+"\n"); err != nil {
		return err
	}
	for _, img := range imgs {
		if _, err := io.WriteString(h, img.Ref+"\n"); err != nil {
			return err
		}
	}
	fmt.Println(hex.EncodeToString(h.Sum(nil)))
	return nil
}

func cmdList(args []string) error {
	root, err := repoRoot()
	if err != nil {
		return err
	}
	scope := scopeAll
	if len(args) > 1 {
		return errors.New("usage: e2eimages list [all|k0s|ngf]")
	}
	if len(args) == 1 {
		scope = args[0]
	}
	imgs, err := inventory(root, scope)
	if err != nil {
		return err
	}
	for _, img := range imgs {
		fmt.Println(img.Ref)
	}
	return nil
}

func sha256File(path string) (string, int64, error) {
	f, err := os.Open(path)
	if err != nil {
		return "", 0, err
	}
	defer f.Close()
	h := sha256.New()
	n, err := io.Copy(h, f)
	if err != nil {
		return "", n, err
	}
	return hex.EncodeToString(h.Sum(nil)), n, nil
}

func cmdVerify(args []string) error {
	if len(args) != 0 {
		return errors.New("usage: e2eimages verify")
	}
	root := cacheRoot()
	return verifyCache(root)
}

func verifyCache(root string) error {
	registryRoot := filepath.Join(root, "registry")
	if _, err := os.Stat(registryRoot); errors.Is(err, os.ErrNotExist) {
		fmt.Printf("e2eimages: no cached blobs at %s\n", root)
		return nil
	}
	var blobs int
	var bytesTotal int64
	var bad []string
	err := filepath.WalkDir(registryRoot, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || d.Name() != "data" {
			return nil
		}
		parent := filepath.Base(filepath.Dir(path))
		prefix := filepath.Base(filepath.Dir(filepath.Dir(path)))
		if len(parent) != 64 || prefix != parent[:2] {
			return nil
		}
		sum, n, err := sha256File(path)
		if err != nil {
			bad = append(bad, path+": "+err.Error())
			return nil
		}
		if sum != parent {
			bad = append(bad, fmt.Sprintf("%s: sha256 %s, want %s", path, sum, parent))
			return nil
		}
		blobs++
		bytesTotal += n
		return nil
	})
	if err != nil {
		return err
	}
	tagsPath := filepath.Join(root, "tags.json")
	if raw, err := os.ReadFile(tagsPath); err == nil {
		var locks map[string]string
		if err := json.Unmarshal(raw, &locks); err != nil {
			bad = append(bad, tagsPath+": "+err.Error())
		}
	} else if !errors.Is(err, os.ErrNotExist) {
		bad = append(bad, tagsPath+": "+err.Error())
	}
	if len(bad) > 0 {
		fmt.Printf("e2eimages: cache failed its digest check (%d bad):\n", len(bad))
		for i, line := range bad {
			if i == 5 {
				fmt.Printf("  ... and %d more\n", len(bad)-5)
				break
			}
			fmt.Println("  " + line)
		}
		if err := os.RemoveAll(registryRoot); err != nil {
			return fmt.Errorf("clear corrupt cache %s: %w", registryRoot, err)
		}
		_ = os.Remove(tagsPath)
		fmt.Println("e2eimages: cleared the cache; the warm step will fetch the images again")
		return nil
	}
	fmt.Printf("e2eimages: verified %d blobs (%.1f MB) at %s\n", blobs, float64(bytesTotal)/1e6, root)
	return nil
}

type cacheState struct {
	Root        string                 `json:"root"`
	KindGateway string                 `json:"kind_gateway"`
	Hosts       map[string]proxyServer `json:"hosts"`
}

type proxyServer struct {
	Container string `json:"container"`
	Port      int    `json:"port"`
}

type tagLocks struct {
	mu   sync.Mutex
	path string
	data map[string]string
}

func loadTagLocks(root string) (*tagLocks, error) {
	l := &tagLocks{path: filepath.Join(root, "tags.json"), data: map[string]string{}}
	raw, err := os.ReadFile(l.path)
	if errors.Is(err, os.ErrNotExist) {
		return l, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(raw, &l.data); err != nil {
		return nil, fmt.Errorf("%s: %w", l.path, err)
	}
	if l.data == nil {
		l.data = map[string]string{}
	}
	return l, nil
}

func (l *tagLocks) get(key string) string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.data[key]
}

func (l *tagLocks) set(key, digest string) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.data[key] == digest {
		return nil
	}
	l.data[key] = digest
	raw, err := json.MarshalIndent(l.data, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(l.path), 0o755); err != nil {
		return err
	}
	tmp := l.path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, l.path)
}

func hostKey(host string) string {
	return strings.NewReplacer(".", "-", ":", "-").Replace(host)
}

func remoteURL(host string) string {
	switch host {
	case hostDocker:
		return "https://mirror.gcr.io"
	default:
		return "https://" + host
	}
}

func docker(args ...string) ([]byte, error) {
	cmd := exec.Command("docker", args...)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return out, fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(string(out)))
	}
	return out, nil
}

func kindGateway() (string, error) {
	if _, err := docker("network", "inspect", "kind"); err != nil {
		if _, err := docker("network", "create", "kind"); err != nil {
			return "", err
		}
	}
	out, err := docker("network", "inspect", "kind", "--format", "{{range .IPAM.Config}}{{.Gateway}} {{end}}")
	if err != nil {
		return "", err
	}
	for _, field := range strings.Fields(string(out)) {
		if strings.Contains(field, ":") {
			continue
		}
		if ip := strings.Split(field, "/")[0]; ip != "" {
			return ip, nil
		}
	}
	return "", fmt.Errorf("kind network reports no IPv4 gateway: %q", strings.TrimSpace(string(out)))
}

func startProxy(stateDir, root, host string) (proxyServer, error) {
	hk := hostKey(host)
	name := fmt.Sprintf("s5n-e2e-images-%s-%d", hk, os.Getpid())
	_, _ = docker("rm", "-fv", name)
	hostRoot := filepath.Join(root, "registry", hk)
	if err := os.MkdirAll(hostRoot, 0o755); err != nil {
		return proxyServer{}, err
	}
	cfgPath := filepath.Join(stateDir, "registry-"+hk+".yml")
	cfg := fmt.Sprintf(`version: 0.1
log:
  level: error
proxy:
  remoteurl: %s
  ttl: 168h
storage:
  filesystem:
    rootdirectory: /var/lib/registry
http:
  addr: :5000
`, remoteURL(host))
	if err := os.WriteFile(cfgPath, []byte(cfg), 0o644); err != nil {
		return proxyServer{}, err
	}
	uid, gid := os.Getuid(), os.Getgid()
	args := []string{
		"run", "-d", "--rm",
		"--user", fmt.Sprintf("%d:%d", uid, gid),
		"--name", name,
		"-p", "0.0.0.0::5000",
		"-v", hostRoot + ":/var/lib/registry",
		"-v", cfgPath + ":/etc/distribution/config.yml:ro",
		registryImage,
	}
	var lastErr error
	for attempt := 1; attempt <= 5; attempt++ {
		if _, err := docker(args...); err == nil {
			lastErr = nil
			break
		} else {
			lastErr = err
			_, _ = docker("rm", "-fv", name)
			time.Sleep(time.Duration(attempt) * time.Second)
		}
	}
	if lastErr != nil {
		return proxyServer{}, lastErr
	}
	out, err := docker("inspect", "-f", `{{(index (index .NetworkSettings.Ports "5000/tcp") 0).HostPort}}`, name)
	if err != nil {
		return proxyServer{}, err
	}
	port, err := strconv.Atoi(strings.TrimSpace(string(out)))
	if err != nil || port == 0 {
		return proxyServer{}, fmt.Errorf("proxy for %s reported port %q", host, strings.TrimSpace(string(out)))
	}
	url := fmt.Sprintf("http://127.0.0.1:%d/v2/", port)
	deadline := time.Now().Add(15 * time.Second)
	for {
		resp, err := http.Get(url)
		if err == nil {
			_, _ = io.Copy(io.Discard, resp.Body)
			resp.Body.Close()
			if resp.StatusCode == http.StatusOK {
				break
			}
		}
		if time.Now().After(deadline) {
			logs, _ := docker("logs", name)
			return proxyServer{}, fmt.Errorf("registry proxy for %s never answered on port %d: %s", host, port, strings.TrimSpace(string(logs)))
		}
		time.Sleep(100 * time.Millisecond)
	}
	return proxyServer{Container: name, Port: port}, nil
}

func writeState(path string, st cacheState) error {
	raw, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	tmp := path + ".tmp"
	if err := os.WriteFile(tmp, append(raw, '\n'), 0o644); err != nil {
		return err
	}
	return os.Rename(tmp, path)
}

func readState() (cacheState, error) {
	path := statePath()
	if path == "" {
		return cacheState{}, errors.New("S5N_E2E_IMAGE_MIRROR_STATE is not set")
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return cacheState{}, err
	}
	var st cacheState
	if err := json.Unmarshal(raw, &st); err != nil {
		return cacheState{}, err
	}
	return st, nil
}

func cmdStart(args []string) error {
	root, err := repoRoot()
	if err != nil {
		return err
	}
	scope := scopeAll
	if len(args) > 1 {
		return errors.New("usage: e2eimages start [all|k0s|ngf]")
	}
	if len(args) == 1 {
		scope = args[0]
	}
	imgs, err := inventory(root, scope)
	if err != nil {
		return err
	}
	sPath := statePath()
	if sPath == "" {
		return errors.New("S5N_E2E_IMAGE_MIRROR_STATE must name the state file")
	}
	stateDir := filepath.Dir(sPath)
	if err := os.MkdirAll(stateDir, 0o755); err != nil {
		return err
	}
	cache := cacheRoot()
	if err := os.MkdirAll(cache, 0o755); err != nil {
		return err
	}
	locks, err := loadTagLocks(cache)
	if err != nil {
		return err
	}
	gateway, err := kindGateway()
	if err != nil {
		return err
	}
	hosts := map[string]bool{}
	for _, img := range imgs {
		hosts[img.Host] = true
	}
	hostNames := make([]string, 0, len(hosts))
	for h := range hosts {
		hostNames = append(hostNames, h)
	}
	sort.Strings(hostNames)
	st := cacheState{Root: cache, KindGateway: gateway, Hosts: map[string]proxyServer{}}
	for _, host := range hostNames {
		proxy, err := startProxy(stateDir, cache, host)
		if err != nil {
			return err
		}
		st.Hosts[host] = proxy
		fmt.Printf("e2eimages: %s pull-through registry on 127.0.0.1:%d\n", host, proxy.Port)
	}
	if err := writeState(sPath, st); err != nil {
		return err
	}
	arch := runtime.GOARCH
	results, err := warmAll(context.Background(), cache, st, imgs, arch, locks)
	if err != nil {
		return err
	}
	var fetchedBlobs, cachedBlobs int
	var fetchedBytes int64
	for _, r := range results {
		if r.fetchedBlobs > 0 {
			fmt.Printf("e2eimages: fetched %s (%d blobs, %.1f MB, %s)\n",
				r.ref, r.fetchedBlobs, float64(r.fetchedBytes)/1e6, r.duration.Round(time.Millisecond))
		}
		fetchedBlobs += r.fetchedBlobs
		cachedBlobs += r.cachedBlobs
		fetchedBytes += r.fetchedBytes
	}
	cacheBytes, cacheBlobs, err := cacheStats(cache)
	if err != nil {
		return err
	}
	fmt.Printf("e2eimages: %s %s: %d images, %d blobs (%d cached, %d fetched, %.1f MB fetched); cache %d blobs, %.1f MB\n",
		scope, arch, len(imgs), fetchedBlobs+cachedBlobs, cachedBlobs, fetchedBlobs,
		float64(fetchedBytes)/1e6, cacheBlobs, float64(cacheBytes)/1e6)
	return nil
}

func cacheStats(root string) (int64, int, error) {
	var bytesTotal int64
	var count int
	err := filepath.WalkDir(filepath.Join(root, "registry"), func(path string, d os.DirEntry, err error) error {
		if err != nil {
			if errors.Is(err, os.ErrNotExist) {
				return nil
			}
			return err
		}
		if d.IsDir() || d.Name() != "data" {
			return nil
		}
		parent := filepath.Base(filepath.Dir(path))
		prefix := filepath.Base(filepath.Dir(filepath.Dir(path)))
		if len(parent) != 64 || prefix != parent[:2] {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		bytesTotal += info.Size()
		count++
		return nil
	})
	return bytesTotal, count, err
}

func blobPath(root, host, digest string) string {
	hexPart := strings.TrimPrefix(digest, "sha256:")
	return filepath.Join(root, "registry", hostKey(host), "docker", "registry", "v2", "blobs", "sha256", hexPart[:2], hexPart, "data")
}

func cmdStop() error {
	st, err := readState()
	if err != nil {
		return err
	}
	for _, proxy := range st.Hosts {
		_, _ = docker("rm", "-fv", proxy.Container)
	}
	return nil
}

func cmdKindConfig(args []string) error {
	if len(args) != 2 {
		return errors.New("usage: e2eimages kind-config <base.yaml> <out.yaml>")
	}
	st, err := readState()
	if err != nil {
		return err
	}
	raw, err := os.ReadFile(args[0])
	if err != nil {
		return err
	}
	var b bytes.Buffer
	b.Write(raw)
	if len(raw) > 0 && raw[len(raw)-1] != '\n' {
		b.WriteByte('\n')
	}
	var hosts []string
	for h := range st.Hosts {
		hosts = append(hosts, h)
	}
	sort.Strings(hosts)
	b.WriteString("containerdConfigPatches:\n")
	for _, h := range hosts {
		fmt.Fprintf(&b, "  - |-\n")
		fmt.Fprintf(&b, "    [plugins.\"io.containerd.grpc.v1.cri\".registry.mirrors.%q]\n", h)
		fmt.Fprintf(&b, "      endpoint = [\"http://%s:%d\"]\n", st.KindGateway, st.Hosts[h].Port)
	}
	if err := os.MkdirAll(filepath.Dir(args[1]), 0o755); err != nil {
		return err
	}
	return os.WriteFile(args[1], b.Bytes(), 0o644)
}

func cmdK0sConfig(args []string) error {
	if len(args) != 1 {
		return errors.New("usage: e2eimages k0s-config <containerd.d dir>")
	}
	st, err := readState()
	if err != nil {
		return err
	}
	dir, err := filepath.Abs(args[0])
	if err != nil {
		return err
	}
	certs := filepath.Join(dir, "certs.d")
	if err := os.MkdirAll(certs, 0o755); err != nil {
		return err
	}
	for host, proxy := range st.Hosts {
		hd := filepath.Join(certs, host)
		if err := os.MkdirAll(hd, 0o755); err != nil {
			return err
		}
		content := fmt.Sprintf("server = \"http://127.0.0.1:%d\"\ncapabilities = [\"pull\", \"resolve\"]\n", proxy.Port)
		if err := os.WriteFile(filepath.Join(hd, "hosts.toml"), []byte(content), 0o644); err != nil {
			return err
		}
	}
	dropin := fmt.Sprintf(`version = 3

[plugins."io.containerd.cri.v1.images".registry]
  config_path = %q
`, certs)
	return os.WriteFile(filepath.Join(dir, "90-s5n-image-mirrors.toml"), []byte(dropin), 0o644)
}
