package main

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

func TestParseImageRefCanonicalizesDockerHub(t *testing.T) {
	cases := []struct {
		in   string
		want string
		host string
		repo string
	}{
		{
			in:   "busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec",
			want: "docker.io/library/busybox:1.37.0@sha256:a7dbc319b1438115a207e11930dc4bb3e643dcb3ec0bdd694bb36cd8fad289ec",
			host: "docker.io", repo: "library/busybox",
		},
		{
			in:   "ghostchu/peerbanhelper:v7.3.0@sha256:53b3daccaa9e1dfb929540a4ad5026963a054b8af51099fa84860a8a1989e58b",
			want: "docker.io/ghostchu/peerbanhelper:v7.3.0@sha256:53b3daccaa9e1dfb929540a4ad5026963a054b8af51099fa84860a8a1989e58b",
			host: "docker.io", repo: "ghostchu/peerbanhelper",
		},
		{
			in:   "ghcr.io/home-operations/sonarr:5.0.0.3190@sha256:fe7ae20ae8230a13bf1cc6998cc322fbbc7c58b1fb898bf73e8beda7c98f8843",
			want: "ghcr.io/home-operations/sonarr:5.0.0.3190@sha256:fe7ae20ae8230a13bf1cc6998cc322fbbc7c58b1fb898bf73e8beda7c98f8843",
			host: "ghcr.io", repo: "home-operations/sonarr",
		},
		{
			in:   "ghcr.io/nginx/nginx-gateway-fabric:2.8.1",
			want: "ghcr.io/nginx/nginx-gateway-fabric:2.8.1",
			host: "ghcr.io", repo: "nginx/nginx-gateway-fabric",
		},
	}
	for _, tc := range cases {
		got, err := parseImageRef(tc.in)
		if err != nil {
			t.Errorf("parseImageRef(%q): %v", tc.in, err)
			continue
		}
		if got.Ref != tc.want || got.Host != tc.host || got.Repo != tc.repo {
			t.Errorf("parseImageRef(%q) = %+v, want ref %q host %q repo %q", tc.in, got, tc.want, tc.host, tc.repo)
		}
	}
	for _, bad := range []string{"", "no-tag", "ghcr.io/x/y@sha256:abc", "ghcr.io/x/y:tag@md5:abc", "ghcr.io//x:tag"} {
		if _, err := parseImageRef(bad); err == nil {
			t.Errorf("parseImageRef(%q) succeeded, want an error", bad)
		}
	}
}

func TestInventoryCoversPinsAndScopes(t *testing.T) {
	root, err := repoRoot()
	if err != nil {
		t.Fatal(err)
	}
	all, err := inventory(root, "all")
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, img := range all {
		if seen[img.Ref] {
			t.Errorf("duplicate image %s", img.Ref)
		}
		seen[img.Ref] = true
	}
	// By repository, not by pin: Renovate moves the pins on main, and a pin named here
	// would fail develop at the next back-merge. A count is how many versions the e2e runs.
	pins, err := readPlatformPins(root)
	if err != nil {
		t.Fatal(err)
	}
	unmapped := map[string]bool{}
	if _, ok := envoyGatewayDefaults[strings.TrimPrefix(pins.EnvoyGateway, "v")]; !ok {
		unmapped["docker.io/envoyproxy/envoy"] = true
	}
	if _, ok := k0sImages[pins.K0s]; !ok {
		for _, repo := range []string{"kube-proxy", "pause", "coredns"} {
			unmapped["quay.io/k0sproject/"+repo] = true
		}
	}
	versions := repoVersions(all)
	for repo, count := range map[string]int{
		"docker.io/jellyfin/jellyfin":              1,
		"docker.io/ghostchu/peerbanhelper":         2,
		"docker.io/nginxinc/nginx-unprivileged":    1,
		"docker.io/syncthing/syncthing":            1,
		"docker.io/authelia/authelia":              1,
		"docker.io/envoyproxy/gateway":             1,
		"docker.io/envoyproxy/envoy":               1,
		"quay.io/jetstack/cert-manager-controller": 1,
		"quay.io/metallb/speaker":                  1,
		"quay.io/k0sproject/kube-proxy":            2,
		"quay.io/k0sproject/pause":                 1,
		"docker.io/curlimages/curl":                1,
		"docker.io/library/busybox":                2,
		"ghcr.io/letsencrypt/pebble":               1,
		"ghcr.io/nginx/nginx-gateway-fabric":       1,
		"ghcr.io/home-operations/prowlarr":         1,
	} {
		if !unmapped[repo] && versions[repo] < count {
			t.Errorf("inventory all has %d versions of %s, want at least %d", versions[repo], repo, count)
		}
	}
	for _, gone := range []string{
		"ghcr.io/swizzin/s5n:0.6.0@sha256:cb8eeca0234e3e0e131d1bfd7fa71ecd9d44c451331b591de0be47196ae947e9",
		"ghcr.io/swizzin/s5n:0.8.32@sha256:c492b6f84a797558df3e12d23c0c1100431db22a8448ed1247bd8907b6ce6c33",
		"ghcr.io/swizzin/s5n-prep:c-8821bd032eac1ad8",
		"docker.io/envoyproxy/gateway:v1.9.3",
		"quay.io/jetstack/cert-manager-controller:v1.21.3",
		"quay.io/metallb/controller:v0.16.1",
	} {
		if seen[gone] {
			t.Errorf("inventory all still carries published release image %s", gone)
		}
	}
	for _, repo := range []string{"ghcr.io/home-operations/emby", "ghcr.io/swizzin/qbittorrent"} {
		if versions[repo] != 0 {
			t.Errorf("inventory all still caches ghcr app image %s", repo)
		}
	}
	for ref := range seen {
		if strings.Contains(ref, "kindest/node") || strings.Contains(ref, "registry:3") {
			t.Errorf("host Docker image %s belongs to the host daemon, not the cluster registry cache", ref)
		}
	}

	k0s, err := inventory(root, "k0s")
	if err != nil {
		t.Fatal(err)
	}
	k0sVersions := repoVersions(k0s)
	for repo, count := range map[string]int{
		"docker.io/authelia/authelia":   1,
		"quay.io/k0sproject/kube-proxy": 2,
		"quay.io/k0sproject/coredns":    1,
	} {
		if !unmapped[repo] && k0sVersions[repo] < count {
			t.Errorf("inventory k0s has %d versions of %s, want at least %d", k0sVersions[repo], repo, count)
		}
	}
	for _, repo := range []string{"ghcr.io/autobrr/autobrr", "ghcr.io/letsencrypt/pebble", "ghcr.io/swizzin/qbittorrent"} {
		if k0sVersions[repo] != 0 {
			t.Errorf("inventory k0s carries %s, which the k0s job does not warm", repo)
		}
	}
	ngf, err := inventory(root, "ngf")
	if err != nil {
		t.Fatal(err)
	}
	if len(ngf) != 1 || repoVersions(ngf)["ghcr.io/nginx/nginx-gateway-fabric"] != 1 {
		t.Errorf("inventory ngf = %+v, want only the NGINX Gateway Fabric image", ngf)
	}
	if _, err := inventory(root, "bogus"); err == nil {
		t.Error("inventory accepted an unknown scope")
	}
}

func TestAnUnmappedVersionIsLeftOutOfTheCache(t *testing.T) {
	refs, err := platformImageRefs("99.0.0", "0.16.2", "v1.22.0", "docker.io/authelia/authelia:4.39.28")
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Contains(refs, "docker.io/envoyproxy/gateway:v99.0.0") {
		t.Errorf("the gateway image the chart names is missing: %v", refs)
	}
	if k0s, err := k0sControlPlaneRefs("v99.0.0+k0s.0"); err != nil || len(k0s) != 0 {
		t.Errorf("k0sControlPlaneRefs = %v, %v, want no refs and no error", k0s, err)
	}
}

// repoVersions counts the versions of each repository in an inventory.
func repoVersions(images []Image) map[string]int {
	versions := map[string]int{}
	for _, img := range images {
		name, _, _ := strings.Cut(img.Ref, "@")
		versions[name[:strings.LastIndex(name, ":")]]++
	}
	return versions
}

func TestVerifyCacheClearsCorruptBlob(t *testing.T) {
	root := t.TempDir()
	writeBlob := func(digest string, data []byte) {
		hexPart := strings.TrimPrefix(digest, "sha256:")
		path := filepath.Join(root, "registry", "ghcr-io", "docker", "registry", "v2", "blobs", "sha256", hexPart[:2], hexPart, "data")
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, data, 0o644); err != nil {
			t.Fatal(err)
		}
	}
	good := sha256.Sum256([]byte("good blob"))
	goodDigest := "sha256:" + hex.EncodeToString(good[:])
	writeBlob(goodDigest, []byte("good blob"))
	if err := os.WriteFile(filepath.Join(root, "tags.json"), []byte(`{"ghcr.io/a/b:1":"`+goodDigest+`"}`), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := verifyCache(root); err != nil {
		t.Fatalf("verify good cache: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "registry")); err != nil {
		t.Fatalf("good cache was removed: %v", err)
	}

	writeBlob("sha256:"+strings.Repeat("0", 64), []byte("not the digest"))
	if err := verifyCache(root); err != nil {
		t.Fatalf("verify corrupt cache: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "registry")); !os.IsNotExist(err) {
		t.Errorf("corrupt registry was not cleared: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, "tags.json")); !os.IsNotExist(err) {
		t.Errorf("tag locks survived clearing the cache: %v", err)
	}
}

func TestKindAndK0sMirrorFiles(t *testing.T) {
	state := cacheState{
		Root:        t.TempDir(),
		KindGateway: "172.18.0.1",
		Hosts: map[string]proxyServer{
			"docker.io": {Container: "c1", Port: 5001},
			"ghcr.io":   {Container: "c2", Port: 5002},
			"quay.io":   {Container: "c3", Port: 5003},
		},
	}
	statePath := filepath.Join(t.TempDir(), "state.json")
	raw, err := json.Marshal(state)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statePath, raw, 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("S5N_E2E_IMAGE_MIRROR_STATE", statePath)

	base := filepath.Join(t.TempDir(), "kind.yaml")
	if err := os.WriteFile(base, []byte("kind: Cluster\nname: s5n\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	out := filepath.Join(t.TempDir(), "kind-mirror.yaml")
	if err := cmdKindConfig([]string{base, out}); err != nil {
		t.Fatalf("kind-config: %v", err)
	}
	got, err := os.ReadFile(out)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"containerdConfigPatches:",
		`[plugins."io.containerd.grpc.v1.cri".registry.mirrors."docker.io"]`,
		`endpoint = ["http://172.18.0.1:5001"]`,
		`[plugins."io.containerd.grpc.v1.cri".registry.mirrors."ghcr.io"]`,
		`endpoint = ["http://172.18.0.1:5002"]`,
		`endpoint = ["http://172.18.0.1:5003"]`,
	} {
		if !strings.Contains(string(got), want) {
			t.Errorf("kind config lacks %q:\n%s", want, got)
		}
	}

	dir := t.TempDir()
	if err := cmdK0sConfig([]string{dir}); err != nil {
		t.Fatalf("k0s-config: %v", err)
	}
	dropin, err := os.ReadFile(filepath.Join(dir, "90-s5n-image-mirrors.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(dropin), "version = 3") ||
		!strings.Contains(string(dropin), `config_path = "`+filepath.Join(dir, "certs.d")+`"`) {
		t.Errorf("unexpected drop-in:\n%s", dropin)
	}
	hosts, err := os.ReadFile(filepath.Join(dir, "certs.d", "ghcr.io", "hosts.toml"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(hosts)) != "server = \"http://127.0.0.1:5002\"\ncapabilities = [\"pull\", \"resolve\"]" {
		t.Errorf("unexpected hosts.toml:\n%s", hosts)
	}
}

func TestChooseManifestPrefersArm64V8(t *testing.T) {
	manifests := []descriptor{
		{Digest: "sha256:amd64", Platform: &plat{OS: "linux", Architecture: "amd64"}},
		{Digest: "sha256:v9", Platform: &plat{OS: "linux", Architecture: "arm64", Variant: "v9"}},
		{Digest: "sha256:v8", Platform: &plat{OS: "linux", Architecture: "arm64", Variant: "v8"}},
	}
	got, err := chooseManifest(manifests, "arm64")
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != "sha256:v8" {
		t.Errorf("chooseManifest arm64 = %s, want v8", got.Digest)
	}
	got, err = chooseManifest(manifests, "amd64")
	if err != nil {
		t.Fatal(err)
	}
	if got.Digest != "sha256:amd64" {
		t.Errorf("chooseManifest amd64 = %s", got.Digest)
	}
	if _, err := chooseManifest(manifests, "riscv64"); err == nil {
		t.Error("chooseManifest accepted a missing platform")
	}
}
