#!/usr/bin/env bash
# The guard and the cluster on a real host, not kind: a CI runner that is thrown away.
#
# `box bootstrap --yes` installs k0s from the pinned, checksummed release, the platform
# and the bootstrap apps (Transmission on amd64 too); this script then proves what a
# person gets on such a host: the host
# guard's table in the runner's own netns and its boot unit, a restart that puts the
# table back, a k0s hop to the tree's pin with every app container left running, the
# release's own s5n image running its wiring Job, the login and an app route over the
# box's address, a clean `box status`, and `box update` against the same tree as a no-op.
#
# It refuses to run anywhere but CI, because the packet filter and the systemd units it
# writes and asserts are the runner's own. `old-box` runs the published 0.6.0 install
# through the 0.8.32 stone to this tree's chart; see hack/e2e/scenarios/old-box.sh.
# Usage: sudo GITHUB_ACTIONS=true hack/e2e-k0s.sh [old-box]
set -euo pipefail
cd "$(dirname "$0")/.."

if [ "${GITHUB_ACTIONS:-}" != "true" ]; then
  echo "e2e-k0s: this writes the host's packet filter and systemd units; it runs on a CI runner (GITHUB_ACTIONS=true), never on a machine anyone keeps" >&2
  exit 2
fi
if [ "$(id -u)" != "0" ]; then
  echo "e2e-k0s: run it as root: box writes the host's packet filter" >&2
  exit 2
fi

# shellcheck source=hack/e2e/lib/charts.sh
. hack/e2e/lib/charts.sh
# shellcheck source=hack/e2e/lib/fetch.sh
. hack/e2e/lib/fetch.sh

MODE=""
if [ "$#" -gt 0 ]; then
  case "$1" in
    old-box) MODE=old-box ;;
    *)
      echo "e2e-k0s: unknown argument: $1 (want old-box)" >&2
      exit 2
      ;;
  esac
fi

NS=seedbox
# A reserved TLD, in /etc/hosts below: the runner has no public name, so the box's own
# certificate is self-signed (the values file) and box's root CA is what curl trusts.
DOMAIN=box.example.test
LOGIN=alice
DATA_PATH=/srv/s5n/data
CONFIG_PATH=/srv/s5n/config
# The box a host runs: bootstrap installs the running binary here, and the units name it.
BOX=/usr/local/bin/box
K0S_KUBECONFIG=/var/lib/k0s/pki/admin.conf
# internal/hostconf/units.go:27 (GuardFile) and internal/hostguard/spec.go (TableName).
GUARD_UNIT=box-host-guard.service
GUARD_TABLE=s5n-host
RESTRICTION_FILE=/proc/sys/kernel/apparmor_restrict_unprivileged_unconfined
# The version this tree packages, which box is built as and asks for.
CHART_VERSION=$(awk '$1 == "version:" { print $2; exit }' charts/s5n/Chart.yaml)
[ -n "$CHART_VERSION" ] || {
  echo "e2e-k0s: charts/s5n/Chart.yaml declares no version" >&2
  exit 1
}
# The release runs s5n itself -- the wiring Job, the dashboard API, the network-policy proof
# pods and, with the content-tagged s5n-prep, the app pods' init containers -- so it runs
# this tree's builds, named by the values file below the way every other e2e names its own.
# The s5n tag is one no registry serves, so a pod that starts before the import cannot pull
# a published image in its place.
IMAGE_TAG="e2e-${CHART_VERSION}"
WIRING_IMAGE="ghcr.io/swizzin/s5n:${IMAGE_TAG}"
PREP_TAG=$(go run ./hack/release prep-tag)
PREP_IMAGE="ghcr.io/swizzin/s5n-prep:${PREP_TAG}"

WORK=$(mktemp -d)
REGISTRY="s5n-e2e-k0s-$$"
RELEASES_PID=""
BOX_RELEASES="$WORK/box-releases"
BOX_RELEASES_PID=""
FIXTURE_PID=""
IMAGE_IMPORT_PID=""
RESTRICTION_SAVED=""
fail=0

log() { printf '\n==> %s  [+%ss]\n' "$*" "$SECONDS"; }
fatal() {
  echo "e2e-k0s: $*" >&2
  exit 1
}

# k is the cluster's client: k0s carries kubectl, so the runner installs no second one.
k() { k0s kubectl --kubeconfig "$K0S_KUBECONFIG" "$@"; }

start_box_releases() { # start_box_releases <version>
  local version=$1 port
  (cd "$SIGN_DIR" && BOX_SIGNING_KEY=$(cat "$SIGN_DIR/box-signing.key") \
    "$SIGN_DIR/sign" sign "$version" "$BOX_RELEASES/releases/download/box-v${version}/sha256sums.txt" >/dev/null) ||
    fatal "could not sign the box release page's sha256sums.txt with the run key"
  port=$(python3 -c 'import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
  BOX_RELEASES_PORT=$port
  python3 - "$BOX_RELEASES" "$BOX_RELEASES_PORT" "$version" >"$WORK/box-releases.log" 2>&1 <<'PY' &
import http.server, os, sys

root, port, version = sys.argv[1], int(sys.argv[2]), sys.argv[3]

class Handler(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *args, **kwargs):
        super().__init__(*args, directory=root, **kwargs)

    def do_GET(self):
        if self.path.rstrip("/") == "/releases/latest":
            self.send_response(302)
            self.send_header("Location", "/releases/download/box-v" + version)
            self.end_headers()
            return
        super().do_GET()

    def log_message(self, fmt, *args):
        print(fmt % args, flush=True)

http.server.ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()
PY
  BOX_RELEASES_PID=$!
  BOX_RELEASES_URL_LOCAL="http://127.0.0.1:${BOX_RELEASES_PORT}"
  for i in $(seq 1 100); do
    if curl -sS -o /dev/null "${BOX_RELEASES_URL_LOCAL}/releases/latest" 2>/dev/null; then break; fi
    [ "$i" = 100 ] && fatal "the box release page never answered on ${BOX_RELEASES_URL_LOCAL}"
    sleep 0.1
  done
}

# boxlog is the newest run log the command named by the prefix wrote: box's Detail
# lines (the guard's proof among them) go only there.
boxlog() {
  # shellcheck disable=SC2012 # box's own log names: no spaces or glob characters
  ls -t /var/log/box/"$1"*.log 2>/dev/null | head -1 || true
}

# shellcheck disable=SC2317,SC2329 # called from the EXIT trap, which shellcheck cannot see
dump() {
  echo "==> failure: box status"
  if [ -x "$BOX" ]; then "$BOX" status 2>&1 || true; fi
  echo "==> failure: the newest box run log"
  newest=$(boxlog "")
  [ -z "$newest" ] || tail -n 200 "$newest"
  echo "==> failure: k0scontroller status"
  systemctl status --no-pager --full k0scontroller.service 2>&1 || true
  echo "==> failure: k0s process AppArmor label"
  k0s_pid=$(systemctl show -p MainPID --value k0scontroller.service 2>/dev/null || true)
  if [ -n "$k0s_pid" ] && [ "$k0s_pid" != "0" ]; then
    echo "MainPID ${k0s_pid}"
    k0s_attr=""
    for attr in "/proc/$k0s_pid/attr/apparmor/current" "/proc/$k0s_pid/attr/current"; do
      if [ -r "$attr" ]; then k0s_attr=$attr; break; fi
    done
    if [ -n "$k0s_attr" ]; then
      echo "${k0s_attr}: $(cat "$k0s_attr" 2>&1 || true)"
    else
      echo "no readable AppArmor label under /proc/${k0s_pid}/attr"
    fi
  else
    echo "no k0scontroller MainPID"
  fi
  echo "==> failure: k0scontroller journal"
  journalctl -u k0scontroller --no-pager -n 200 2>&1 || true
  echo "==> failure: node /etc/resolv.conf"
  ls -l /etc/resolv.conf 2>&1 || true
  cat /etc/resolv.conf 2>&1 || true
  if command -v k0s >/dev/null 2>&1 && [ -r "$K0S_KUBECONFIG" ]; then
    echo "==> failure: CoreDNS logs (previous)"
    k -n kube-system logs -l k8s-app=kube-dns --previous --tail=200 2>&1 || true
    echo "==> failure: CoreDNS logs (current)"
    k -n kube-system logs -l k8s-app=kube-dns --tail=200 2>&1 || true
    echo "==> failure: pods"
    k get pods -A -o wide 2>&1 || true
    echo "==> failure: recent ${NS} events"
    k -n "$NS" get events --sort-by=.lastTimestamp 2>&1 | tail -n 80 || true
    echo "==> failure: recent events in all namespaces"
    k get events -A --sort-by=.lastTimestamp 2>&1 | tail -n 40 || true
  fi
}

# shellcheck disable=SC2317,SC2329 # called from the EXIT trap, which shellcheck cannot see
cleanup() {
  code=$?
  if [ "$code" -ne 0 ]; then dump; fi
  if [ -n "$RELEASES_PID" ]; then kill "$RELEASES_PID" >/dev/null 2>&1 || true; fi
  if [ -n "$BOX_RELEASES_PID" ]; then kill "$BOX_RELEASES_PID" >/dev/null 2>&1 || true; fi
  if [ -n "${OB_PF_PID:-}" ]; then kill "$OB_PF_PID" >/dev/null 2>&1 || true; fi
  if [ -n "${OB_CHART_PROXY_PID:-}" ]; then kill "$OB_CHART_PROXY_PID" >/dev/null 2>&1 || true; fi
  if [ -n "$FIXTURE_PID" ]; then kill "$FIXTURE_PID" >/dev/null 2>&1 || true; fi
  if [ -n "$IMAGE_IMPORT_PID" ]; then kill "$IMAGE_IMPORT_PID" >/dev/null 2>&1 || true; fi
  if [ -n "$RESTRICTION_SAVED" ]; then
    printf '%s\n' "$RESTRICTION_SAVED" > "$RESTRICTION_FILE" 2>/dev/null || true
  fi
  docker rm -fv "$REGISTRY" >/dev/null 2>&1 || true
  printf '\nE2E EXIT: %s\n' "$code"
}
trap cleanup EXIT

TREE_RELEASE=$CHART_VERSION
if [ "$MODE" = old-box ]; then
  # shellcheck source=hack/e2e/scenarios/old-box.sh
  . hack/e2e/scenarios/old-box.sh
  TREE_RELEASE=$(old_box_tree_release "$CHART_VERSION") ||
    fatal "could not choose the tree chart target against ghcr's published tags"
fi

# ---- the chart a user would get ---------------------------------------------
# box installs only a chart whose manifest digest a signature covers, so this run
# publishes the tree's chart to a registry on 127.0.0.1, signs it into a release page of
# its own, and compiles a throwaway key into box. The runner's disk is thrown away with
# the key, and nothing in the tree is written.
log "the chart: helm package ${TREE_RELEASE}, push to a registry on 127.0.0.1, sign it"
docker info >/dev/null 2>&1 || fatal "docker is not usable on this runner: the chart's registry runs on it"
REGISTRY_IMAGE=registry:3@sha256:5632e29d4a6e320ed59c1a137df0eb5180f5902d27f737f7ff0e337b5c4efa04  # renovate: datasource=docker
docker rm -fv "$REGISTRY" >/dev/null 2>&1 || true
docker run -d --rm --name "$REGISTRY" -p 127.0.0.1::5000 "$REGISTRY_IMAGE" >/dev/null
REGISTRY_PORT=$(docker port "$REGISTRY" 5000/tcp | head -1 | sed 's/.*://' || true)
[ -n "$REGISTRY_PORT" ] || fatal "the local registry published no port"
for i in $(seq 1 30); do
  if curl -fsS "http://127.0.0.1:${REGISTRY_PORT}/v2/" >/dev/null 2>&1; then break; fi
  [ "$i" = 30 ] && fatal "the local registry never answered on 127.0.0.1:${REGISTRY_PORT}"
  sleep 1
done
CHART_REPO="oci://127.0.0.1:${REGISTRY_PORT}/charts/s5n"

# The key box checks a chart against: compiled in with -overlay, so the committed public
# key is untouched. hack/sign reads internal/selfupdate/signing.pub under its working
# directory, so the signer runs from the directory holding this run's key.
SIGN_DIR="$WORK/signing"
mkdir -p "$SIGN_DIR/internal/selfupdate"
go run ./hack/sign keygen "$SIGN_DIR/box-signing.key" >/dev/null
go run ./hack/sign public "$SIGN_DIR/box-signing.key" >"$SIGN_DIR/internal/selfupdate/signing.pub"
python3 - "$PWD/internal/selfupdate/signing.pub" "$SIGN_DIR/internal/selfupdate/signing.pub" "$SIGN_DIR/overlay.json" <<'PY'
import json, sys
json.dump({"Replace": {sys.argv[1]: sys.argv[2]}}, open(sys.argv[3], "w"))
PY
go build -o "$SIGN_DIR/sign" ./hack/sign

PROFILE=cri-containerd.apparmor.d

RELEASES="$WORK/releases"
mkdir -p "$WORK/charts" "$RELEASES/releases/download/s5n-v${TREE_RELEASE}"
tree_chart_dir=charts/s5n
if [ "$TREE_RELEASE" != "$CHART_VERSION" ]; then
  rm -rf "$WORK/chart-tree"
  cp -a charts/s5n "$WORK/chart-tree"
  sed -i "s/^version: .*/version: ${TREE_RELEASE}/" "$WORK/chart-tree/Chart.yaml"
  tree_chart_dir="$WORK/chart-tree"
fi
helm package "$tree_chart_dir" --destination "$WORK/charts" >/dev/null
helm push "$WORK/charts/s5n-${TREE_RELEASE}.tgz" "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null
sign_chart "$TREE_RELEASE" || fatal "could not sign s5n ${TREE_RELEASE}"

# ---- the s5n images this run installs ---------------------------------------
# The Dockerfile's VERSION is the binary's, the same build flag a release passes, so the
# image's `s5n version` names this tag. The prep image's tag is its content hash, the same
# tag the chart's variants.yaml names. `docker save` then holds both artifacts k0s's
# containerd is given; nothing publishes them.
log "the s5n and s5n-prep images: docker build ${WIRING_IMAGE} and ${PREP_IMAGE}, then save them for the node's containerd"
docker build -q --build-arg "VERSION=${IMAGE_TAG}" -t "$WIRING_IMAGE" . >/dev/null ||
  fatal "could not build ${WIRING_IMAGE}"
docker build -q -f Dockerfile.prep -t "$PREP_IMAGE" . >/dev/null ||
  fatal "could not build ${PREP_IMAGE}"
docker save "$WIRING_IMAGE" "$PREP_IMAGE" -o "$WORK/s5n-image.tar" ||
  fatal "could not save the s5n images"
chmod 0644 "$WORK/s5n-image.tar"

# ---- the k0s a hop starts from ----------------------------------------------
# A hop is only proven from a release that runs another k0s, so this run installs a release
# built from this tree with one pin moved back, then updates to the tree: the same images,
# one k0s. Which pin is moved back depends on the tree:
#   - a new Kubernetes minor here (the Renovate minor pull request): the previous published
#     release's own k0s pin, read from that release's platform.yaml on ghcr;
#   - otherwise the k0s patch below this tree's patch, in the same minor, whose sums come
#     from the k0s release's own sha256sums.txt. The published releases pin the k0s this
#     tree still pins, so that patch is the only other release a patch hop can start from.
CUR_K0S=$(go run ./hack/versions | sed -n 's/^k0s=//p')
[ -n "$CUR_K0S" ] || fatal "the tree pins no k0s"
PREHOP_VERSION="${CHART_VERSION}-k0sprev"
INSTALL_CHART="$CHART_VERSION"
HOP=0

# k0s_minor <tag>: the Kubernetes minor a k0s release tag names.
k0s_minor() {
  python3 -c 'import sys
v = sys.argv[1].split("+")[0].lstrip("v").split(".")
print(v[1])' "$1"
}

# k0s_sums <tag> <arch>: the sha256 the k0s release publishes for that asset, which is what
# box's downloader will hash. One line, empty when the release has no such asset.
k0s_sums() {
  local tag=$1 arch=$2 sums
  sums=$(fetch_url "https://github.com/k0sproject/k0s/releases/download/${tag}/sha256sums.txt") || return 1
  printf '%s\n' "$sums" | awk -v want="*k0s-${tag}-${arch}" '$2 == want { print $1; exit }'
}

# published_k0s: the newest published chart's k0s pin, read from its platform.yaml. It is
# the release the minor pull request's tree follows.
published_k0s() {
  local token newest
  token=$(curl -fsS --max-time 30 "https://ghcr.io/token?scope=repository:swizzin/charts/s5n:pull" |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])') || return 1
  newest=$(curl -fsS --max-time 30 -H "Authorization: Bearer ${token}" \
    "https://ghcr.io/v2/swizzin/charts/s5n/tags/list" |
    python3 -c 'import json, re, sys
tags = [t for t in json.load(sys.stdin)["tags"] if re.fullmatch(r"[0-9]+(\.[0-9]+)*", t)]
tags.sort(key=lambda t: [int(p) for p in t.split(".")])
print(tags[-1] if tags else "")') || return 1
  [ -n "$newest" ] || return 1
  mkdir -p "$WORK/published-charts"
  helm pull oci://ghcr.io/swizzin/charts/s5n --version "$newest" \
    --destination "$WORK/published-charts" >/dev/null || return 1
  tar -xzOf "$WORK/published-charts/s5n-${newest}.tgz" s5n/platform.yaml |
    go run ./hack/versions /dev/stdin | sed -n 's/^k0s=//p'
}

# app_pods: one line per app pod, the three things a k0s restart would change.
app_pods() {
  k -n "$NS" get pods -l 'app.kubernetes.io/instance=s5n,s5n.io/app' -o json |
    python3 -c 'import json,sys
rows = []
for p in json.load(sys.stdin)["items"]:
    containers = (p.get("status") or {}).get("containerStatuses") or []
    rows.append("%s %s %s %d" % (p["metadata"]["name"], p["metadata"]["uid"],
        ",".join(c.get("containerID", "") for c in containers),
        sum(c.get("restartCount", 0) for c in containers)))
print("\n".join(sorted(rows)))'
}

# kubelet_version: what the node reports, which is the Kubernetes a hop moved.
kubelet_version() {
  k get nodes -o jsonpath='{.items[0].status.nodeInfo.kubeletVersion}' 2>/dev/null || true
}

if [ "$MODE" != old-box ]; then
START_K0S=""
LEG="patch hop"
if published=$(published_k0s 2>/dev/null) && [ -n "$published" ]; then
  echo "  the newest published release pins k0s ${published}"
  if [ "$(k0s_minor "$published")" -lt "$(k0s_minor "$CUR_K0S")" ]; then
    LEG="minor hop"
    START_K0S=$published
  fi
else
  echo "  the newest published chart could not be read: the start pin comes from this tree alone"
fi
if [ -z "$START_K0S" ]; then
  START_K0S=$(python3 - "$CUR_K0S" <<'PY'
import sys
base, _, _ = sys.argv[1].partition("+")
nums = base.lstrip("v").split(".")
if int(nums[2]) == 0:
    sys.exit(0)  # no patch below this one: the start is the previous minor, if any
nums[2] = str(int(nums[2]) - 1)
print("v" + ".".join(nums) + "+k0s.0")
PY
  ) || true
fi

if [ -n "$START_K0S" ]; then
  amd_sum=$(k0s_sums "$START_K0S" amd64 || true)
  arm_sum=$(k0s_sums "$START_K0S" arm64 || true)
  if [ -z "$amd_sum" ] || [ -z "$arm_sum" ]; then
    echo "  k0s ${START_K0S} publishes an asset for neither architecture box verifies: no hop leg this run"
    START_K0S=""
  fi
fi

if [ -n "$START_K0S" ]; then
  log "the ${LEG}: install on k0s ${START_K0S}, then box update to ${CUR_K0S}"
  cp -a charts/s5n "$WORK/prehop"
  sed -i "s/^version: .*/version: ${PREHOP_VERSION}/" "$WORK/prehop/Chart.yaml"
  python3 - "$WORK/prehop/platform.yaml" "$START_K0S" "$amd_sum" "$arm_sum" <<'PY'
import re, sys
path, version, amd, arm = sys.argv[1:5]
text = open(path).read()
text = re.sub(r"(?m)^k0s: .*$", 'k0s: "%s"' % version, text)
text = re.sub(r"(?m)^k0sSHA256amd64: .*$", 'k0sSHA256amd64: "%s"' % amd, text)
text = re.sub(r"(?m)^k0sSHA256arm64: .*$", 'k0sSHA256arm64: "%s"' % arm, text)
open(path, "w").write(text)
PY
  helm package "$WORK/prehop" --destination "$WORK/charts" >/dev/null ||
    fatal "could not package the pre-hop chart"
  helm push "$WORK/charts/s5n-${PREHOP_VERSION}.tgz" \
    "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null ||
    fatal "could not push the pre-hop chart"
  sign_chart "$PREHOP_VERSION" || fatal "could not sign s5n ${PREHOP_VERSION}"
  INSTALL_CHART="$PREHOP_VERSION"
  HOP=1
fi
fi
RELEASES_PORT=$(python3 -c 'import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
python3 -m http.server "$RELEASES_PORT" --bind 127.0.0.1 --directory "$RELEASES" >"$WORK/releases.log" 2>&1 &
RELEASES_PID=$!
CHART_RELEASES="http://127.0.0.1:${RELEASES_PORT}"
for i in $(seq 1 100); do
  if curl -fsS -o /dev/null "${CHART_RELEASES}/" 2>/dev/null; then break; fi
  [ "$i" = 100 ] && fatal "the release page never answered on ${CHART_RELEASES}"
  sleep 0.1
done

log "box ${CHART_VERSION} for $(uname -m)"
CGO_ENABLED=0 go build -overlay "$SIGN_DIR/overlay.json" \
  -ldflags "-X main.version=${CHART_VERSION}" -o "$WORK/box" ./cmd/box
built=$("$WORK/box" version)
[ "$built" = "$CHART_VERSION" ] || fatal "box reports version '${built}', want the chart's ${CHART_VERSION}"

# ---- the name the box answers on --------------------------------------------
# box decides the certificate from what its own DNS answers, and the apps that sign in
# through the login reach the box by that name: /etc/hosts is the record, pointing at
# the address k0s will pin as the node's. The values file forces the self-signed issuer
# so a runner with a public address does not wait on an ACME validation it cannot pass.
log "the box's name: ${DOMAIN} resolves to this runner"
ADDRESS=$(ip -4 route get 1.1.1.1 | awk '{ for (i = 1; i < NF; i++) if ($i == "src") { print $(i + 1); exit } }')
[ -n "$ADDRESS" ] || fatal "cannot read the address the default route sources"
if ! grep -qE "^[^#]*[[:space:]]${DOMAIN}([[:space:]]|$)" /etc/hosts; then
  printf '%s %s\n' "$ADDRESS" "$DOMAIN" >>/etc/hosts
fi
getent hosts "$DOMAIN" >/dev/null || fatal "${DOMAIN} does not resolve after the /etc/hosts entry"
echo "  $(getent hosts "$DOMAIN" | head -1)"
mkdir -p /root/.config/box
# The operator's own values file: the issuer, and the version-tagged image this run built.
# The wiring Job, the dashboard API and the network-policy proof read the second key; the
# app pods' init containers run the chart's s5n-prep content tag, imported under that tag.
printf 'tls:\n  issuer: selfsigned\nwiring:\n  image:\n    tag: %s\n' "$IMAGE_TAG" >/root/.config/box/values.yaml

openssl rand -hex 16 >"$WORK/password"
chmod 600 "$WORK/password"

# The roots an operator makes after mounting the disk: an unattended run refuses a
# missing data path, because an unmounted disk leaves an empty directory on /. The
# categories under them stay the wiring Job's.
log "the data and config roots, owned by the box's user"
mkdir -p "$DATA_PATH" "$CONFIG_PATH"
chown -R 1000:1000 "$DATA_PATH" "$CONFIG_PATH"
getent passwd 1000 >/dev/null || useradd --uid 1000 --create-home --shell /bin/bash seedbox
box_home=$(getent passwd 1000 | cut -d: -f6)

# A CI job whose image cache was restored points containerd at the local
# pull-through registries. The drop-in sits beside the k0s config box writes, so
# it is in force before k0s starts and stays through an update.
if [ -n "${S5N_E2E_IMAGE_MIRROR_STATE:-}" ] && [ -f "$S5N_E2E_IMAGE_MIRROR_STATE" ]; then
  log "containerd registry mirrors for the cached images"
  e2e-images k0s-config /etc/k0s/containerd.d ||
    fatal "could not write the containerd mirror config"
fi

# There is no containerd until box's k0s install has started it, and box applies the
# release straight after the node is Ready. So the import retries until k0s's containerd
# answers, and it lands long before the platform layer is done. A pod that starts first
# waits in ImagePullBackOff: the tag is one no registry serves, so nothing else can be
# pulled in its place.
log "importing ${WIRING_IMAGE} and ${PREP_IMAGE} into k0s's containerd as soon as k0s starts it"
( until /usr/local/bin/k0s ctr -n k8s.io images import "$WORK/s5n-image.tar" >/dev/null 2>&1; do sleep 5; done ) &
IMAGE_IMPORT_PID=$!

if [ "$MODE" = old-box ]; then
  old_box
  [ "$fail" = 0 ] || exit 1
  exit 0
fi

# ---- the install -------------------------------------------------------------
# A fresh host: box installs k0s, the platform (Envoy Gateway, MetalLB, cert-manager,
# the login, the admission policy) and the guard, then hands over to configure, which
# writes the grant and values and applies the bootstrap apps. No plan-only switch: the
# table and the boot unit are this job's subject.
# Transmission is added on amd64 only: the check below proves containerd confines its
# daemon under the runner's loaded path profile, and arm64 runs none of it.
APPS="qbittorrent,sonarr,filebrowser"
APPS_LOG="qbittorrent, sonarr, filebrowser"
if [ "$(uname -m)" = x86_64 ]; then
  APPS="${APPS},transmission"
  APPS_LOG="${APPS_LOG}, transmission"
fi
bootstrap_args=(bootstrap --yes
  --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$INSTALL_CHART"
  --domain "$DOMAIN" --namespace "$NS"
  --data-path "$DATA_PATH" --config-path "$CONFIG_PATH"
  --apps "$APPS"
  --puid 1000 --pgid 1000
  --login "$LOGIN" --password-file "$WORK/password")

# Another tool's network config on the runner is what a fresh install refuses: CNI
# takes the first file by name, so the first pods would join that network. The move box
# asks an operator for is this script's, after the refusal is asserted.
foreign_cni=""
for candidate in /etc/cni/net.d/*; do
  [ -f "$candidate" ] || continue
  case "${candidate##*/}" in
    10-kuberouter.conflist) : ;;
    *) foreign_cni="$candidate" ;;
  esac
done
if [ -n "$foreign_cni" ]; then
  log "box bootstrap refuses ${foreign_cni}: another network config"
  refusal_code=0
  "$WORK/box" "${bootstrap_args[@]}" >"$WORK/cni-refusal.txt" 2>&1 || refusal_code=$?
  [ "$refusal_code" != 0 ] || {
    echo "box bootstrap installed k0s beside ${foreign_cni}"
    fail=1
  }
  grep -qF "${foreign_cni}: another network config; move it aside, then run box bootstrap again" "$WORK/cni-refusal.txt" || {
    echo "the refusal does not name ${foreign_cni} and the move:"
    tail -n 5 "$WORK/cni-refusal.txt" | sed 's/^/    /'
    fail=1
  }
  mkdir -p "$WORK/cni-aside"
  mv "$foreign_cni" "$WORK/cni-aside/" || {
    echo "could not move ${foreign_cni} aside"
    fail=1
  }
fi

# Test-only switch: withhold the restriction during bootstrap so the fresh host
# comes up as an existing unbridged box; the existing-box check restores it below.
if [ "$(uname -m)" = x86_64 ]; then
  [ -r "$RESTRICTION_FILE" ] ||
    fatal "the runner has no ${RESTRICTION_FILE}: the existing-box AppArmor check needs it"
  RESTRICTION_SAVED=$(tr -d '[:space:]' < "$RESTRICTION_FILE")
  [ "$RESTRICTION_SAVED" = 1 ] ||
    fatal "the AppArmor unprivileged-unconfined restriction is '${RESTRICTION_SAVED}', want 1: the runner image changed"
  printf '0\n' > "$RESTRICTION_FILE" ||
    fatal "cannot withhold the AppArmor restriction for the existing-box check"
fi

log "box bootstrap --yes: k0s, the platform, and ${APPS_LOG}"
# The chart wait allows fifteen minutes, as long as this job: a pod that never
# becomes Ready would be cancelled with no verdict. A first install here takes under
# a minute, so stop it well short and print what the pods and the kernel say.
bootstrap_code=0
timeout --kill-after=30 300 "$WORK/box" "${bootstrap_args[@]}" 2>&1 |
  tee "$WORK/bootstrap.txt" || bootstrap_code=$?
if [ "$bootstrap_code" != 0 ]; then
  if [ "$bootstrap_code" = 124 ] || [ "$bootstrap_code" = 137 ]; then
    echo "box bootstrap did not finish in 5 minutes"
    echo "the runner's transmission AppArmor profile:"
    grep -i '^transmission' /sys/kernel/security/apparmor/profiles 2>/dev/null || true
    echo "box's AppArmor inputs:"
    ls -ld /sys/kernel/security/apparmor /sys/module/apparmor/parameters/enabled 2>&1 || true
    grep -n 'appArmor' /etc/s5n/seedboxes/root.yaml 2>&1 || true
    echo "the containerd process and apparmor_parser:"
    pgrep -a -x containerd 2>/dev/null || true
    pgrep -a -x k0s 2>/dev/null || true
    command -v apparmor_parser || echo "apparmor_parser is not on PATH"
    ls -l /usr/sbin/apparmor_parser /sbin/apparmor_parser /usr/bin/apparmor_parser 2>&1 || true
    echo "containerd configuration files:"
    grep -n -i -E 'apparmor|containerd' /etc/k0s/k0s.yaml 2>/dev/null | head -40 || true
    find /etc/k0s /etc/containerd /var/lib/k0s -maxdepth 3 -type f \
      \( -name '*containerd*.toml' -o -name 'config.toml' \) -print 2>/dev/null |
      while IFS= read -r f; do
        echo "containerd config ${f}:"
        grep -n -i -E 'apparmor|disable_plugins|disabled_plugins|io.containerd.cri|imports|default_runtime' "$f" | head -80 || true
      done
    echo "the runner's cri-containerd AppArmor profile:"
    grep -i 'cri-containerd' /sys/kernel/security/apparmor/profiles 2>/dev/null || true
    for dir in /sys/kernel/security/apparmor/policy/profiles/*cri-containerd*; do
      [ -d "$dir" ] || continue
      echo "loaded profile ${dir}:"
      cat "${dir}/name" 2>/dev/null || true
      echo
    done
    for pod in transmission-0 qbittorrent-0; do
      pod_uid=$(k -n "$NS" get pod "$pod" -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
      [ -n "$pod_uid" ] || continue
      echo "process labels in ${pod} (${pod_uid}):"
      for proc in /proc/[0-9]*; do
        proc_cgroup=$(cat "$proc/cgroup" 2>/dev/null || true)
        case "$proc_cgroup" in
          *"$pod_uid"* | *"${pod_uid//-/_}"*) ;;
          *) continue ;;
        esac
        proc_pid=${proc#/proc/}
        proc_comm=$(cat "$proc/comm" 2>/dev/null || true)
        proc_nspid=$(sed -n 's/^NSpid:[[:space:]]*//p' "$proc/status" 2>/dev/null || true)
        proc_label=""
        for attr in "$proc/attr/apparmor/current" "$proc/attr/current"; do
          if [ -r "$attr" ]; then proc_label=$(cat "$attr" 2>/dev/null || true); break; fi
        done
        echo "  pid ${proc_pid} comm=${proc_comm} nspid=[${proc_nspid}] label=${proc_label}"
      done
    done
    tx_pod=$(k -n "$NS" get pod -l app.kubernetes.io/name=transmission -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
    if [ -n "$tx_pod" ]; then
      echo "the Transmission pod:"
      k -n "$NS" get pod "$tx_pod" -o wide 2>&1 || true
      echo "the Transmission pod's security context:"
      k -n "$NS" get pod "$tx_pod" -o jsonpath='{.spec.securityContext}{"\n"}' 2>&1 || true
      echo "the Transmission pod's output:"
      k -n "$NS" logs "$tx_pod" --all-containers --tail=80 2>&1 || true
    fi
    echo "AppArmor denials in the kernel log:"
    dmesg 2>/dev/null | grep -i 'apparmor="DENIED"' | tail -20 || true
  fi
  fatal "box bootstrap failed"
fi
grep -m1 -i 'k0s v' "$WORK/bootstrap.txt" || true
[ -x "$BOX" ] || fatal "bootstrap did not install box at ${BOX}"
installed=$("$BOX" version)
[ "$installed" = "$CHART_VERSION" ] || fatal "${BOX} reports '${installed}', want ${CHART_VERSION}"
if [ "$(uname -m)" = x86_64 ]; then
  # The switch withheld the restriction, so this bootstrap is an existing unbridged
  # box: no runtime profile and no drop-in yet. The box update below installs them.
  [ ! -e /etc/apparmor.d/s5n-runtime ] ||
    { echo "bootstrap wrote /etc/apparmor.d/s5n-runtime while the AppArmor restriction was withheld"; fail=1; }
  [ ! -e /etc/systemd/system/k0scontroller.service.d/10-s5n-apparmor.conf ] ||
    { echo "bootstrap wrote the k0scontroller AppArmor drop-in while the restriction was withheld"; fail=1; }
fi
if [ "$HOP" = 1 ]; then
  # The release this run installs and the k0s it pinned, from the run log's own statement
  # of the chart it pulled: the screen pads a column, the log is the record.
  boot_log=$(boxlog bootstrap)
  [ -n "$boot_log" ] || fatal "box wrote no bootstrap run log under /var/log/box"
  grep -qF "chart s5n ${INSTALL_CHART} (" "$boot_log" ||
    fatal "bootstrap did not install ${INSTALL_CHART}: ${boot_log} has no chart line for it"
  bootstrapped_k0s=$(/usr/local/bin/k0s version 2>/dev/null | head -1 || true)
  [ "$bootstrapped_k0s" = "$START_K0S" ] ||
    fatal "the host runs k0s '${bootstrapped_k0s}', want the pre-hop ${START_K0S}"
  echo "  the box is on chart ${INSTALL_CHART}, k0s ${bootstrapped_k0s}"
fi

# ---- the tree's own s5n image -----------------------------------------------
# The wiring Job is the release's only s5n container, so its pod is where the image shows.
# The values file named this run's tag, the import put that build in the node's containerd,
# and the pod ran it: the tag names no registry, so nothing else could have been pulled.
if [ "$INSTALL_CHART" = "$CHART_VERSION" ]; then
  log "a first install links ~/data and ~/config"
  for want in "data $DATA_PATH" "config $CONFIG_PATH"; do
    link="$box_home/${want%% *}"
    [ "$(readlink "$link")" = "${want#* }" ] || { echo "${link} does not link to ${want#* }"; fail=1; }
    [ "$(stat -c %u "$link")" = 1000 ] || { echo "${link} does not belong to uid 1000"; fail=1; }
  done
fi

log "the wiring Job runs this tree's s5n image"
images=$(/usr/local/bin/k0s ctr -n k8s.io images ls 2>/dev/null || true)
printf '%s\n' "$images" | awk -v ref="$WIRING_IMAGE" '$1 == ref { found = 1 } END { exit !found }' ||
  fatal "k0s's containerd has no ${WIRING_IMAGE}: the import did not land"
imported=$(printf '%s\n' "$images" | awk -v ref="$WIRING_IMAGE" '$1 == ref { print $3; exit }')
wire_pod=$(k -n "$NS" get pods -l s5n.io/role=wiring \
  -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
[ -n "$wire_pod" ] || fatal "the wiring Job left no pod to read the image from"
wire_image=$(k -n "$NS" get pod "$wire_pod" -o jsonpath='{.spec.containers[0].image}')
wire_image_id=$(k -n "$NS" get pod "$wire_pod" \
  -o jsonpath='{.status.containerStatuses[0].imageID}' 2>/dev/null || true)
echo "  ${wire_pod} ran ${wire_image} (${wire_image_id}); containerd lists ${imported:-no digest} for it"
[ "$wire_image" = "$WIRING_IMAGE" ] || {
  echo "the wiring Job does not name this run's image: the values file's tag did not reach the release"
  fail=1
}
# A pod the kubelet could not resolve waits in ImagePullBackOff, so the pod's own end is
# the proof it ran the tag: three tools name one imported archive under three digests
# (containerd's, the container's imageID and the node's), so no comparison of them holds.
wire_phase=$(k -n "$NS" get pod "$wire_pod" -o jsonpath='{.status.phase}' 2>/dev/null || true)
[ "$wire_phase" = "Succeeded" ] || {
  echo "the wiring pod ended ${wire_phase:-unknown}, not Succeeded: the image was not in the node"
  fail=1
}

# ---- the existing-box path: withheld bridge, broken app, then box update -----
# The host now restricts unprivileged unconfined tasks, while k0s is still running
# under the old unconfined profile and no bridge is on disk. A new Transmission pod
# starts with the host path profile stacked inside containerd's profile and breaks;
# box update must confine the runtime, recreate the workloads and fix it.
if [ "$(uname -m)" = x86_64 ]; then
  log "the existing-box path: box update confines the runtime and recreates the apps"
  printf '%s\n' "$RESTRICTION_SAVED" > "$RESTRICTION_FILE" ||
    fatal "could not restore the AppArmor restriction"
  RESTRICTION_SAVED=""
  old_tx_uid=$(k -n "$NS" get pod transmission-0 -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
  [ -n "$old_tx_uid" ] || fatal "no transmission pod before the existing-box update"
  k -n "$NS" delete pod transmission-0 --wait=true >/dev/null ||
    fatal "could not delete the transmission pod for the existing-box check"
  broken_pod=""
  broken_uid=""
  broken_pid=""
  broken_label=""
  broken_ready=""
  for i in $(seq 1 90); do
    broken_pod=$(k -n "$NS" get pod -l app.kubernetes.io/name=transmission -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
    if [ -n "$broken_pod" ]; then
      broken_uid=$(k -n "$NS" get pod "$broken_pod" -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
      if [ -n "$broken_uid" ] && [ "$broken_uid" != "$old_tx_uid" ]; then
        broken_ready=$(k -n "$NS" get pod "$broken_pod" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || true)
        broken_uid_cgroup=${broken_uid//-/_}
        broken_pid=""
        for proc in /proc/[0-9]*; do
          [ "$(cat "$proc/comm" 2>/dev/null || true)" = "transmission-da" ] || continue
          proc_cgroup=$(cat "$proc/cgroup" 2>/dev/null || true)
          case "$proc_cgroup" in
            *"$broken_uid"* | *"$broken_uid_cgroup"*) broken_pid=${proc#/proc/}; break ;;
          esac
        done
        if [ -n "$broken_pid" ]; then
          for attr in "/proc/$broken_pid/attr/apparmor/current" "/proc/$broken_pid/attr/current"; do
            if [ -r "$attr" ]; then broken_label=$(cat "$attr" 2>/dev/null || true); break; fi
          done
          case "$broken_label" in
            *"//&transmission-daemon"*) break ;;
          esac
        fi
      fi
    fi
    sleep 2
  done
  echo "  before box update: ${broken_pod:-no pod} label ${broken_label:-none} ready ${broken_ready:-none}"
  case "$broken_label" in
    *"//&transmission-daemon"*) : ;;
    *)
      echo "the existing box's Transmission did not come up stacked after the restriction was restored"
      fail=1
      ;;
  esac
  [ "$broken_ready" != "True" ] ||
    { echo "the stacked Transmission pod is Ready, want it broken before the update"; fail=1; }
  before_update=$(app_pods) || fatal "could not read app pods before the existing-box update"
  before_qbt=$(k -n "$NS" get pod qbittorrent-0 -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
  [ -n "$before_qbt" ] || fatal "no qbittorrent pod before the existing-box update"

  update_existing="$WORK/update-existing.txt"
  update_code=0
  timeout --kill-after=30 480 "$BOX" update --yes --chart-version "$INSTALL_CHART" \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" 2>&1 |
    tee "$update_existing" || update_code=$?
  if [ "$update_code" -ne 0 ]; then
    echo "box update in the existing-box path exited ${update_code} (124 is the 480s timeout)"
    exit "$update_code"
  fi
  grep -qF "restarted under the s5n-runtime profile; recreated transmission" "$update_existing" ||
    { echo "box update did not report the confinement restart and recreated transmission"; fail=1; }
  [ -f /etc/apparmor.d/s5n-runtime ] ||
    { echo "box update did not write /etc/apparmor.d/s5n-runtime"; fail=1; }
  grep -qF "profile s5n-runtime flags=(unconfined) {" /etc/apparmor.d/s5n-runtime 2>/dev/null ||
    { echo "the installed s5n-runtime profile has the wrong shape"; fail=1; }
  grep -qF "AppArmorProfile=s5n-runtime" /etc/systemd/system/k0scontroller.service.d/10-s5n-apparmor.conf 2>/dev/null ||
    { echo "box update did not write the k0scontroller AppArmor drop-in"; fail=1; }
  after_qbt=$(k -n "$NS" get pod qbittorrent-0 -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
  [ -n "$after_qbt" ] && [ "$after_qbt" = "$before_qbt" ] ||
    { echo "box update recreated qbittorrent (UID ${before_qbt} -> ${after_qbt:-gone}) although it was not stacked"; fail=1; }
  after_tx_uid=""
  after_tx_pid=""
  after_tx_label=""
  after_tx_ready=""
  for i in $(seq 1 60); do
    after_tx_uid=$(k -n "$NS" get pod transmission-0 -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
    after_tx_ready=$(k -n "$NS" get pod transmission-0 -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || true)
    if [ -n "$after_tx_uid" ] && [ "$after_tx_uid" != "$broken_uid" ]; then
      after_tx_label=""
      after_tx_uid_cgroup=${after_tx_uid//-/_}
      after_tx_pid=""
      for proc in /proc/[0-9]*; do
        [ "$(cat "$proc/comm" 2>/dev/null || true)" = "transmission-da" ] || continue
        proc_cgroup=$(cat "$proc/cgroup" 2>/dev/null || true)
        case "$proc_cgroup" in
          *"$after_tx_uid"* | *"$after_tx_uid_cgroup"*) after_tx_pid=${proc#/proc/}; break ;;
        esac
      done
      if [ -n "$after_tx_pid" ]; then
        for attr in "/proc/$after_tx_pid/attr/apparmor/current" "/proc/$after_tx_pid/attr/current"; do
          if [ -r "$attr" ]; then after_tx_label=$(cat "$attr" 2>/dev/null || true); break; fi
        done
      fi
      if [ "$after_tx_ready" = "True" ] && [ "$after_tx_label" = "${PROFILE} (enforce)" ]; then break; fi
    fi
    sleep 2
  done
  echo "  after box update: transmission pod label ${after_tx_label:-none} ready ${after_tx_ready:-none}"
  [ "$after_tx_label" = "${PROFILE} (enforce)" ] ||
    { echo "the updated daemon label is '${after_tx_label}', not ${PROFILE} (enforce)"; fail=1; }
  [ "$after_tx_ready" = "True" ] ||
    { echo "the updated Transmission pod is not Ready"; fail=1; }
  after_update=$(app_pods) || fatal "could not read app pods after the existing-box update"
  [ "$after_update" != "$before_update" ] ||
    { echo "the stacked app pods were not recreated by box update"; fail=1; }
fi

# ---- Transmission and hostname under containerd's AppArmor profile ----------
# Ubuntu's path profiles (transmission-daemon, hostname, ...) stack inside a pod's
# runtime default profile and keep denying the paths they refuse. The proof: with
# the k0s runtime confined out of the special unconfined profile, #208's
# RuntimeDefault is a single profile, Transmission becomes Ready under it, and
# neither its daemon nor hostname carries a `//&` stack.
if [ "$(uname -m)" = x86_64 ]; then
  log "Transmission's daemon runs under containerd's AppArmor profile"
  k0s_label=""
  while IFS= read -r pid; do
    for attr in "/proc/$pid/attr/apparmor/current" "/proc/$pid/attr/current"; do
      if [ -r "$attr" ]; then k0s_label=$(cat "$attr" 2>/dev/null || true); break; fi
    done
    [ -n "$k0s_label" ] && break
  done < <(pgrep -x k0s 2>/dev/null || true)
  echo "  k0s runtime label: ${k0s_label:-not read}"
  case "$k0s_label" in
    "s5n-runtime (unconfined)") : ;;
    *)
      echo "the k0s runtime label is '${k0s_label}', not s5n-runtime (unconfined)"
      fail=1
      ;;
  esac
  # A pass proves nothing if the runner image dropped the profile a path exec would take.
  apparmor_profiles=/sys/kernel/security/apparmor/profiles
  runner_profile=$(grep -m1 '^transmission-daemon ' "$apparmor_profiles" 2>/dev/null || true)
  if [ -n "$runner_profile" ]; then
    echo "  runner profile: ${runner_profile}"
  else
    echo "  runner profile: none loaded in ${apparmor_profiles}"
    echo "the runner has no transmission-daemon AppArmor profile loaded: the check proves nothing without it (the runner image changed)"
    fail=1
  fi
  tx_pod=""
  tx_ready=""
  for i in $(seq 1 60); do
    tx_pod=$(k -n "$NS" get pod -l app.kubernetes.io/name=transmission -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
    tx_ready=$(k -n "$NS" get pod "$tx_pod" -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || true)
    if [ -n "$tx_pod" ] && [ "$tx_ready" = "True" ]; then break; fi
    [ "$i" = 60 ] && fatal "the transmission pod never became Ready"
    sleep 2
  done
  tx_uid=$(k -n "$NS" get pod "$tx_pod" -o jsonpath='{.metadata.uid}')
  [ -n "$tx_uid" ] || fatal "the transmission pod reports no UID"
  tx_uid_cgroup=${tx_uid//-/_}
  # The daemon's comm is its name truncated to 15 characters; its cgroup ties the host
  # process to this pod's container rather than to any other transmission-daemon.
  tx_pid=""
  for proc in /proc/[0-9]*; do
    [ "$(cat "$proc/comm" 2>/dev/null || true)" = "transmission-da" ] || continue
    proc_cgroup=$(cat "$proc/cgroup" 2>/dev/null || true)
    case "$proc_cgroup" in
      *"$tx_uid"* | *"$tx_uid_cgroup"*)
        tx_pid=${proc#/proc/}
        break
        ;;
    esac
  done
  if [ -z "$tx_pid" ]; then
    echo "no transmission-daemon process belongs to pod ${tx_pod} (${tx_uid})"
    fail=1
  else
    label_file=""
    for candidate in /proc/"$tx_pid"/attr/apparmor/current /proc/"$tx_pid"/attr/current; do
      if [ -r "$candidate" ]; then label_file=$candidate; break; fi
    done
    if [ -z "$label_file" ]; then
      echo "cannot read an AppArmor label for pid ${tx_pid}"
      fail=1
    else
      label=$(cat "$label_file" 2>/dev/null || true)
      echo "  pid ${tx_pid} in ${tx_pod}: ${label} (${label_file})"
      case "$label" in
        "${PROFILE} (enforce)") : ;;
        *"//&"*)
          echo "the Transmission daemon is under a stacked AppArmor profile: ${label}"
          fail=1
          ;;
        *)
          echo "the Transmission daemon label is '${label}', not ${PROFILE} (enforce)"
          fail=1
          ;;
      esac
    fi
  fi
  # The denial surfaced as a daemon that could not write its config; the chart mounts the
  # instance's /config at $CONFIG_PATH/transmission, where Transmission saves settings.json.
  tx_settings="$CONFIG_PATH/transmission/settings.json"
  if [ -f "$tx_settings" ]; then
    echo "  Transmission wrote ${tx_settings}"
  else
    echo "the Transmission daemon did not write ${tx_settings}:"
    find "$CONFIG_PATH/transmission" -maxdepth 1 -ls 2>&1 | sed 's/^/    /' || true
    fail=1
  fi
  hostname_bin=$(k -n "$NS" exec "$tx_pod" -c transmission -- sh -c '
    h=/usr/bin/hostname
    [ -x "$h" ] || h=$(command -v hostname)
    printf "%s\n" "$h"
  ' 2>/dev/null || true)
  [ -n "$hostname_bin" ] || { echo "the transmission pod has no hostname binary"; fail=1; }
  if [ -n "$hostname_bin" ]; then
    echo "  hostname binary: ${hostname_bin}"
    hn_out=""
    if hn_out=$(k -n "$NS" exec "$tx_pod" -c transmission -- sh -c '
      h=$1
      echo "binary ${h}"
      "$h" || exit 1
      echo "label $(cat /proc/self/attr/apparmor/current 2>/dev/null || cat /proc/self/attr/current)"
    ' sh "$hostname_bin" 2>&1); then
      printf '%s\n' "$hn_out" | sed 's/^/  hostname: /'
    else
      echo "the hostname probe failed:"
      printf '%s\n' "$hn_out" | sed 's/^/    /'
      fail=1
    fi
    case "$hn_out" in
      *"label ${PROFILE} (enforce)"*) : ;;
      *)
        echo "the hostname probe did not report ${PROFILE} (enforce)"
        fail=1
        ;;
    esac
    hn_fifo=/tmp/s5n-hostname-fifo
    k -n "$NS" exec "$tx_pod" -c transmission -- sh -c "
      rm -f ${hn_fifo}
      mkfifo ${hn_fifo}
      exec ${hostname_bin} -F ${hn_fifo}
    " >/dev/null 2>&1 &
    hn_job=$!
    hn_pid=""
    for i in $(seq 1 200); do
      while IFS= read -r pid; do
        pc=$(cat "/proc/$pid/cgroup" 2>/dev/null || true)
        case "$pc" in
          *"$tx_uid"* | *"$tx_uid_cgroup"*) hn_pid=$pid; break ;;
        esac
      done < <(pgrep -x hostname 2>/dev/null || true)
      [ -n "$hn_pid" ] && break
      kill -0 "$hn_job" 2>/dev/null || break
      sleep 0.1
    done
    hn_label=""
    if [ -n "$hn_pid" ]; then
      for attr in "/proc/$hn_pid/attr/apparmor/current" "/proc/$hn_pid/attr/current"; do
        if [ -r "$attr" ]; then hn_label=$(cat "$attr" 2>/dev/null || true); break; fi
      done
      kill -9 "$hn_pid" >/dev/null 2>&1 || true
    fi
    wait "$hn_job" 2>/dev/null || true
    echo "  hostname process label: ${hn_label:-not observed}"
    case "$hn_label" in
      "${PROFILE} (enforce)") : ;;
      "")
        echo "no hostname process label was read"
        fail=1
        ;;
      *"//&"*)
        echo "hostname stacked a host path profile: ${hn_label}"
        fail=1
        ;;
      *)
        echo "the hostname label is '${hn_label}', not ${PROFILE} (enforce)"
        fail=1
        ;;
    esac
  fi
fi

# ---- the guard in this runner's netns ---------------------------------------
log "the host guard: the proof box ran, and the table it wrote"
guard_log=$(boxlog bootstrap)
[ -n "$guard_log" ] || fatal "box wrote no bootstrap run log under /var/log/box"
guard_line=$(grep -h "the host guard answers: root reaches" "$guard_log" | tail -1 || true)
if [ -z "$guard_line" ]; then
  echo "no host-guard proof line in ${guard_log}"
  fail=1
else
  echo "  ${guard_line}"
  case "$guard_line" in
    *"uid 65534 is refused"*) : ;;
    *) echo "the guard's proof line does not say uid 65534 is refused"; fail=1 ;;
  esac
fi
if grep -Eq "host guard not written|the host guard is not scheduled|the host guard is written but not proven|an unprivileged process still reached" "$guard_log"; then
  echo "bootstrap carried a host-guard warning:"
  grep -E "host guard not written|the host guard is not scheduled|the host guard is written but not proven|an unprivileged process still reached" "$guard_log"
  fail=1
fi

if nft list table inet "$GUARD_TABLE" >"$WORK/nft.txt" 2>&1; then
  sed -n '1,40p' "$WORK/nft.txt"
  for want in "set cluster4" "set trusted" "chain output"; do
    grep -q "$want" "$WORK/nft.txt" || {
      echo "the guard's table has no '${want}'"
      fail=1
    }
  done
  grep -q "reject" "$WORK/nft.txt" || {
    echo "the guard's chain rejects nothing"
    fail=1
  }
else
  echo "nft has no inet ${GUARD_TABLE} table"
  fail=1
fi

# Every live pod's address is inside the networks the table was written for: a set
# that misses one address refuses nothing for it. hostNetwork pods are the host.
guard_networks=$(sed -n 's/.*elements = { \(.*\) }/\1/p' "$WORK/nft.txt" 2>/dev/null | grep / | head -1 | tr ',' ' ')
read -r -a networks <<<"$guard_networks"
pod_addresses=0
outside_pods=0
while read -r pod ip; do
  [ -n "$ip" ] || continue
  pod_addresses=$((pod_addresses + 1))
  if ! python3 -c 'import ipaddress, sys
ip = ipaddress.ip_address(sys.argv[1])
nets = [ipaddress.ip_network(n) for n in sys.argv[2:]]
sys.exit(0 if any(ip in n for n in nets) else 1)' "$ip" "${networks[@]}"; then
    echo "  ${pod} is at ${ip}, outside ${guard_networks}"
    outside_pods=$((outside_pods + 1))
  fi
done <<<"$(k get pods -A -o 'custom-columns=NS:.metadata.namespace,P:.metadata.name,HOSTNET:.spec.hostNetwork,IP:.status.podIP,PHASE:.status.phase' --no-headers 2>/dev/null |
  awk '$3 != "true" && $4 != "<none>" && $5 == "Running" { print $1 "/" $2 " " $4 }' || true)"
[ "$pod_addresses" != 0 ] || {
  echo "no live pod reports an address, so the table's coverage is not proven"
  fail=1
}
[ "$outside_pods" = 0 ] || {
  echo "${outside_pods} live pod address(es) are outside the table"
  fail=1
}
[ "$outside_pods" -gt 0 ] || [ "$pod_addresses" = 0 ] ||
  echo "  all ${pod_addresses} live pod addresses are inside ${guard_networks}"

log "the boot unit and a restart, the stand-in for a reboot"
if ! systemctl is-enabled "$GUARD_UNIT" >/dev/null 2>&1; then
  echo "${GUARD_UNIT} is not enabled: the table will not survive a reboot"
  fail=1
fi
grep -qF "ExecStart=${BOX} host-guard load --record /etc/s5n/cluster.yaml" "/etc/systemd/system/${GUARD_UNIT}" || {
  echo "${GUARD_UNIT} does not run the installed box to load the record"
  fail=1
}
nft delete table inet "$GUARD_TABLE" || {
  echo "could not delete the guard's table"
  fail=1
}
if nft list table inet "$GUARD_TABLE" >/dev/null 2>&1; then
  echo "the table is still there after nft delete"
  fail=1
fi
systemctl restart "$GUARD_UNIT"
for i in $(seq 1 30); do
  if nft list table inet "$GUARD_TABLE" >/dev/null 2>&1; then break; fi
  [ "$i" = 30 ] && {
    echo "${GUARD_UNIT} did not put the table back"
    fail=1
  }
  sleep 1
done
if nft list table inet "$GUARD_TABLE" >"$WORK/nft-after-restart.txt" 2>&1 &&
  grep -q "chain output" "$WORK/nft-after-restart.txt"; then
  echo "  the table is back after the restart"
else
  echo "the reloaded table has no output chain"
  fail=1
fi

# ---- the k0s hop -------------------------------------------------------------
# A k0s restart does not take the containers down: containerd's shims keep them running
# while k0s and the kubelet restart. That is asserted, not assumed -- every app pod must
# keep its UID, its container IDs and its restart count -- and so is the way back, the
# backup, the guard and the chart.
if [ "$HOP" = 1 ]; then
  log "the ${LEG}: k0s ${START_K0S} -> ${CUR_K0S}, and the box it was serving"
  before_pods=$(app_pods) || fatal "could not read the app pods before the hop"
  before_kubelet=$(kubelet_version)
  [ -n "$before_pods" ] || fatal "no app pod to prove continuity with"
  echo "  before: node kubelet ${before_kubelet}, $(printf '%s\n' "$before_pods" | grep -c .) app pods"

  hop_check=$("$BOX" update --check --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" 2>&1) || true
  if ! grep -Fq "${START_K0S} → ${CUR_K0S}" <<<"$hop_check"; then
    echo "box update --check does not plan the k0s move:"
    printf '%s\n' "$hop_check" | sed 's/^/    /'
    fail=1
  fi

  hop_started=$SECONDS
  hop_out="$WORK/update-hop.txt"
  if "$BOX" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" >"$hop_out" 2>&1; then
    cat "$hop_out"
  else
    cat "$hop_out"
    fail=1
  fi
  hop_time=$((SECONDS - hop_started))
  echo "  the hop took ${hop_time}s"

  after_kubelet=$(kubelet_version)
  echo "  after: node kubelet ${after_kubelet}"
  case "$after_kubelet" in
    *"+k0s"*) : ;;
    *)
      echo "the node is not a k0s node after the hop"
      fail=1
      ;;
  esac
  [ "$after_kubelet" != "$before_kubelet" ] ||
    { echo "the node's kubelet did not move from ${before_kubelet}"; fail=1; }
  want_kubelet=${CUR_K0S%%+*}
  case "$after_kubelet" in
    "${want_kubelet}"*) : ;;
    *)
      echo "the node runs ${after_kubelet}, not ${want_kubelet}, the release's pin"
      fail=1
      ;;
  esac

  after_pods=$(app_pods) || fatal "could not read the app pods after the hop"
  if [ "$before_pods" = "$after_pods" ]; then
    echo "  every app pod kept its UID, its container IDs and its restart count"
  else
    echo "a container restarted on the k0s hop:"
    diff <(printf '%s\n' "$before_pods") <(printf '%s\n' "$after_pods") | sed 's/^/    /' || true
    fail=1
  fi

  backups=$(find /var/lib/s5n/k0s-backups -maxdepth 1 -name 'k0s_backup_*.tar.gz' 2>/dev/null | grep -c . || true)
  [ "${backups:-0}" -ge 1 ] ||
    { echo "the hop left no k0s backup under /var/lib/s5n/k0s-backups"; fail=1; }
  echo "  ${backups:-0} k0s backup(s) under /var/lib/s5n/k0s-backups"
  nft list table inet "$GUARD_TABLE" >/dev/null 2>&1 ||
    { echo "the host guard's table is gone after the hop"; fail=1; }
  if ! grep -qF "k0s" "$hop_out" || ! grep -qF "${START_K0S} → ${CUR_K0S}" "$hop_out"; then
    echo "the update has no row for the k0s move"; fail=1
  fi
  grep -qF "✓ ${INSTALL_CHART} → ${CHART_VERSION}" "$hop_out" ||
    { echo "the update did not move the release to ${CHART_VERSION}"; fail=1; }
else
  log "the k0s hop: skipped, this tree has no earlier k0s release to hop from"
fi

# ---- the two dials -----------------------------------------------------------
# One pod's own address, port read from the pod: root connects and uid 65534 is refused.
log "box host-guard probe as root, then as uid 65534"
qbt_pod=""
qbt_ip=""
qbt_port=""
for i in $(seq 1 60); do
  qbt_pod=$(k -n "$NS" get pod -l app.kubernetes.io/name=qbittorrent -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  qbt_ip=$(k -n "$NS" get pod "$qbt_pod" -o jsonpath='{.status.podIP}' 2>/dev/null || true)
  qbt_port=$(k -n "$NS" get pod "$qbt_pod" -o jsonpath='{.spec.containers[0].ports[?(@.name=="http")].containerPort}' 2>/dev/null || true)
  if [ -n "$qbt_ip" ] && [ -n "$qbt_port" ]; then break; fi
  [ "$i" = 60 ] && fatal "the qbittorrent pod reports no address and port"
  sleep 2
done
target="${qbt_ip}:${qbt_port}"
root_code=0
"$BOX" host-guard probe --address "$target" --timeout 5s || root_code=$?
echo "  root -> ${target}: exit ${root_code} (0 is connected)"
[ "$root_code" = 0 ] || {
  echo "root could not reach a pod, so the guard is refusing more than it should"
  fail=1
}
nobody_code=0
setpriv --reuid=65534 --regid=65534 --clear-groups \
  "$BOX" host-guard probe --address "$target" --timeout 5s || nobody_code=$?
echo "  uid 65534 -> ${target}: exit ${nobody_code} (3 is refused)"
[ "$nobody_code" = 3 ] || {
  echo "uid 65534 was not refused: exit ${nobody_code}"
  fail=1
}

# ---- the box a person reaches -------------------------------------------------
log "the login and an app route over the box's address"
gw=$(k -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}' 2>/dev/null || true)
[ -n "$gw" ] || fatal "the Gateway reports no address"
echo "  ${DOMAIN} is ${ADDRESS} in /etc/hosts; the Gateway serves ${gw}"
k -n cert-manager get secret s5n-root-ca -o jsonpath='{.data.tls\.crt}' 2>/dev/null |
  base64 -d >"$WORK/root-ca.pem" || true
grep -q "BEGIN CERTIFICATE" "$WORK/root-ca.pem" || fatal "cert-manager/s5n-root-ca carries no certificate"

curl_gw() { curl -sS --max-time 15 --resolve "${DOMAIN}:443:${gw}" --cacert "$WORK/root-ca.pem" "$@"; }
# Sonarr's page, not /sonarr/ping: the login bypasses an Arr's ping and api so integrations
# reach it, so the page is what proves the edge asks for a person.
code=$(curl_gw -o /dev/null -D "$WORK/app.hdrs" -w '%{http_code}' "https://${DOMAIN}/sonarr/" 2>"$WORK/app.err" || true)
location=$(sed -n 's/^[Ll]ocation: *//p' "$WORK/app.hdrs" 2>/dev/null | tr -d '\r' | head -1) || true
echo "  GET https://${DOMAIN}/sonarr/: ${code} -> ${location}"
[ "$code" = 302 ] || {
  echo "an unauthenticated app route did not answer 302"
  cat "$WORK/app.err" 2>/dev/null || true
  fail=1
}
case "$location" in
  "https://${DOMAIN}/auth/"*) : ;;
  *)
    echo "the app route does not send the browser to the box's login"
    fail=1
    ;;
esac
code=$(curl_gw -o "$WORK/portal.html" -w '%{http_code}' "https://${DOMAIN}/auth/" 2>"$WORK/portal.err" || true)
echo "  GET https://${DOMAIN}/auth/: ${code}"
[ "$code" = 200 ] || {
  echo "the login page did not answer 200"
  cat "$WORK/portal.err" 2>/dev/null || true
  fail=1
}
body=$(python3 -c 'import json, sys
print(json.dumps({"username": sys.argv[1], "password": sys.argv[2]}))' "$LOGIN" "$(cat "$WORK/password")")
code=$(curl_gw -o "$WORK/firstfactor.json" -w '%{http_code}' -X POST \
  -H 'Content-Type: application/json' --data "$body" "https://${DOMAIN}/auth/api/firstfactor" 2>"$WORK/firstfactor.err" || true)
echo "  POST https://${DOMAIN}/auth/api/firstfactor: ${code}"
if [ "$code" != 200 ] ||
  ! python3 -c 'import json, sys
sys.exit(0 if json.load(open(sys.argv[1])).get("status") == "OK" else 1)' "$WORK/firstfactor.json" 2>/dev/null; then
  echo "the login refused the box's own account"
  fail=1
fi

log "box status"
status_code=0
"$BOX" status >"$WORK/status.txt" 2>&1 || status_code=$?
cat "$WORK/status.txt"
[ "$status_code" = 0 ] || {
  echo "box status exited ${status_code}"
  fail=1
}
grep -q "guard on" "$WORK/status.txt" || {
  echo "box status does not report the guard on"
  fail=1
}
grep -qF "s5n ${CHART_VERSION}" "$WORK/status.txt" || {
  echo "box status does not report release ${CHART_VERSION}"
  fail=1
}
IFS=, read -r -a app_list <<<"$APPS"
for app in "${app_list[@]}"; do
  grep -Eq "${app} +.*ready" "$WORK/status.txt" || {
    echo "box status has no ready row for ${app}"
    fail=1
  }
done
kubelet=$(k get nodes -o jsonpath='{.items[0].status.nodeInfo.kubeletVersion}' 2>/dev/null || true)
echo "  node kubelet ${kubelet}"
case "$kubelet" in
  *"+k0s"*) : ;;
  *)
    echo "the node is not a k0s node"
    fail=1
    ;;
esac

# ---- the dual-stack spike: throwaway, never for main --------------------------
[ "$fail" = 0 ] || fatal "the box failed its own checks before the spike"
DS_V6=2001:db8:1::10
DS_PEER=2001:db8:1::1
# The pod's network namespace with the runner's resolv.conf: names are resolved out here.
ds_gh=$(getent ahostsv4 github.com | awk '{ print $1; exit }')
DS_UNIT=/etc/systemd/system/k0scontroller.service

ds_check() { # ds_check <what> <want> <got>
  # shellcheck disable=SC2254 # want is a pattern
  case "$3" in
    $2) echo "  ok: $1: $3" ;;
    *) echo "  NO: $1: got [$3], want [$2]"; fail=1 ;;
  esac
}
ds_wait() { # ds_wait <seconds> <command...>
  local n=$1; shift
  for _ in $(seq "$n"); do if "$@" >/dev/null 2>&1; then return 0; fi; sleep 1; done
  echo "  NO: not true after ${n}s: $*"; fail=1
}
# shellcheck disable=SC2329 # these five are called by name, through ds_wait
ds_node_has_v6() { grep -q fd5a < <(k get node -o jsonpath='{.items[0].spec.podCIDRs}'); }
# shellcheck disable=SC2329
ds_services_v6() { grep -q fd5a < <(k get servicecidr -o jsonpath='{.items[*].spec.cidrs}'); }
# shellcheck disable=SC2329
ds_router() {
  grep -q fd5a /etc/cni/net.d/10-kuberouter.conflist &&
    k -n kube-system wait pod -l k8s-app=kube-router --for=condition=Ready --timeout=1s
}
# shellcheck disable=SC2329
ds_api() { k get --raw /readyz; }
# shellcheck disable=SC2329
ds_ready() {
  [ -z "$(k get pod -A -o json | python3 -c 'import json, sys
for p in json.load(sys.stdin)["items"]:
    s = p["status"]
    if s.get("phase") == "Succeeded" or any(o["kind"] == "Job" for o in p["metadata"].get("ownerReferences", [])): continue
    if not any(c["type"] == "Ready" and c["status"] == "True" for c in s.get("conditions", [])): print(p["metadata"]["name"])')" ]
}

ds_probe() { # ds_probe <label> <want-in> <want-out>
  local pod pid port got
  pod=$(k -n "$NS" get pod -l app.kubernetes.io/name=qbittorrent -o jsonpath='{.items[0].metadata.name}')
  port=$(k -n "$NS" get svc qbittorrent-peers -o jsonpath='{.spec.ports[0].nodePort}')
  pid=$(k0s ctr -n k8s.io task ls | awk -v c="$(k -n "$NS" get pod "$pod" -o jsonpath='{.status.containerStatuses[?(@.name=="qbittorrent")].containerID}' | sed 's#.*//##')" '$1 == c { print $2 }')
  echo "  $1: pod $(k -n "$NS" get pod "$pod" -o jsonpath='{.status.podIPs[*].ip}'), port ${port}"
  echo "  qBittorrent listens on:"; nsenter -t "$pid" -n ss -Hlntu "sport = :${port}" | sed 's/^/    /'
  got=no; ip netns exec peer python3 -c "import socket; socket.create_connection(('${DS_V6}', ${port}), 5)" 2>/dev/null && got=yes
  ds_check "$1: a peer connects in over IPv6" "$2" "$got"
  got=$(nsenter -t "$pid" -n curl -s -m 5 "http://[${DS_PEER}]:7000/" || echo no)
  ds_check "$1: qBittorrent's pod connects out over IPv6" "$3" "$got"
  got=$(nsenter -t "$pid" -n curl -s -m 10 --resolve "github.com:443:${ds_gh}" -o /dev/null -w '%{http_code}' https://github.com/ || true)
  ds_check "$1: qBittorrent's pod connects out over IPv4" "[23]*" "$got"
}

log "dual-stack: an IPv6 peer outside the box"
ip netns add peer
ip link add up0 type veth peer name eth0 netns peer
sysctl -qw net.ipv6.conf.up0.disable_ipv6=0
ip -6 addr add "$DS_V6/64" dev up0 nodad; ip link set up0 up
ip -n peer -6 addr add "$DS_PEER/64" dev eth0 nodad
ip -n peer link set lo up; ip -n peer link set eth0 up
ip -6 route replace default via "$DS_PEER" dev up0
cat >"$WORK/echo.py" <<'PY'
import socket
s = socket.create_server(("::", 7000), family=socket.AF_INET6)
while True:
    c, a = s.accept()
    c.recv(999); c.sendall(b"HTTP/1.0 200 OK\r\n\r\n" + a[0].encode()); c.close()
PY
systemd-run -q --unit=ds-peer ip netns exec peer python3 "$WORK/echo.py"
sleep 1
ds_probe "before" no no

log "dual-stack: convert the box in place"
ds_started=$SECONDS
ds_v4=$(k get node -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
k get node -o json >"$WORK/node-before.json"
python3 - /etc/k0s/k0s.yaml <<'PY'
import sys
p = sys.argv[1]; s = open(p).read()
anchor = "    kuberouter:\n"
assert s.count(anchor) == 1
open(p, "w").write(s.replace(anchor, """    dualStack:
      enabled: true
      IPv6podCIDR: fd5a:5a5a:0::/108
      IPv6serviceCIDR: fd5a:5a5a:1::/108
""" + anchor))
PY
sed -i "s/--node-ip=${ds_v4}/--node-ip=${ds_v4},${DS_V6}/" "$DS_UNIT"
grep -q -- "--node-ip=${ds_v4},${DS_V6}" "$DS_UNIT" || fatal "the unit's node-ip was not changed"
systemctl daemon-reload; systemctl restart k0scontroller
ds_wait 90 ds_api; ds_wait 60 ds_services_v6
k delete node --all
systemctl restart k0scontroller
ds_wait 90 ds_api; ds_wait 90 ds_node_has_v6
k -n kube-system delete pod -l k8s-app=kube-router; ds_wait 90 ds_router
k delete pod -A -l k8s-app!=kube-router --wait=false >/dev/null
sleep 5; ds_wait 240 ds_ready
k -n "$NS" patch svc qbittorrent-peers -p '{"spec":{"ipFamilyPolicy":"PreferDualStack"}}'
sleep 3
echo "  converted in $((SECONDS - ds_started))s"
k get node -o json >"$WORK/node-after.json"
python3 - "$WORK/node-before.json" "$WORK/node-after.json" <<'PY'
import json, sys
a, b = (json.load(open(p))["items"][0]["metadata"] for p in sys.argv[1:])
for kind in ("labels", "annotations"):
    lost = {k: v for k, v in a.get(kind, {}).items() if k not in b.get(kind, {})}
    print(f"  node {kind} lost with the old Node: {lost or 'none'}")
PY

ds_probe "after" yes "$DS_V6"

log "dual-stack: the rest of the box"
ds_pod6=$(k -n "$NS" get pod -l app.kubernetes.io/name=qbittorrent -o jsonpath='{.items[0].status.podIPs[1].ip}')
ds_http=$(k -n "$NS" get pod -l app.kubernetes.io/name=qbittorrent -o jsonpath='{.items[0].spec.containers[0].ports[?(@.name=="http")].containerPort}')
echo "  guard, before box is told: $(nft list table inet "$GUARD_TABLE" | tr '\n' ' ' | cut -c1-600)"
ds_code=0; setpriv --reuid=65534 --regid=65534 --clear-groups "$BOX" host-guard probe --address "[${ds_pod6}]:${ds_http}" --timeout 5s || ds_code=$?
echo "  uid 65534 -> [${ds_pod6}]:${ds_http}: exit ${ds_code} (3 is refused)"
systemctl restart "$GUARD_UNIT" || true
ds_code=0; setpriv --reuid=65534 --regid=65534 --clear-groups "$BOX" host-guard probe --address "[${ds_pod6}]:${ds_http}" --timeout 5s || ds_code=$?
echo "  the same after the guard's unit restarts: exit ${ds_code}"
ds_check "the login still answers over IPv4" 302 "$(curl_gw -o /dev/null -w '%{http_code}' "https://${DOMAIN}/sonarr/" || true)"
ds_code=0; "$BOX" status || ds_code=$?
echo "  box status exited ${ds_code}"
ds_code=0; "$BOX" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" || ds_code=$?
echo "  box update exited ${ds_code}"
echo "  the peers Service after box update: $(k -n "$NS" get svc qbittorrent-peers -o jsonpath='{.spec.ipFamilyPolicy} {.spec.clusterIPs}')"
ds_code=0; setpriv --reuid=65534 --regid=65534 --clear-groups "$BOX" host-guard probe --address "[${ds_pod6}]:${ds_http}" --timeout 5s || ds_code=$?
echo "  uid 65534 -> the pod over IPv6 after box update: exit ${ds_code}"

log "dual-stack: box bootstrap on the converted box, for the guard"
ds_code=0
"$BOX" bootstrap --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" || ds_code=$?
echo "  box bootstrap exited ${ds_code}"
nft list table inet "$GUARD_TABLE" | sed 's/^/    /'
ds_pod6=$(k -n "$NS" get pod -l app.kubernetes.io/name=qbittorrent -o jsonpath='{.items[0].status.podIPs[1].ip}')
ds_code=0; setpriv --reuid=65534 --regid=65534 --clear-groups "$BOX" host-guard probe --address "[${ds_pod6}]:${ds_http}" --timeout 5s || ds_code=$?
ds_check "uid 65534 is refused over IPv6 after box bootstrap" 3 "$ds_code"
ds_code=0; "$BOX" host-guard probe --address "[${ds_pod6}]:${ds_http}" --timeout 5s || ds_code=$?
ds_check "root still connects over IPv6" 0 "$ds_code"
ds_check "the unit still has both addresses" "*${DS_V6}*" "$(grep -o 'node-ip=[^ ]*' "$DS_UNIT")"
ds_probe "after bootstrap" yes "$DS_V6"

log "dual-stack: the login over IPv6, from outside the box"
ds_front() {
  ip netns exec peer curl -sS --max-time 10 --resolve "${DOMAIN}:443:[${DS_V6}]" --cacert "$WORK/root-ca.pem" \
    -o /dev/null -w '%{http_code}' "https://${DOMAIN}/sonarr/" 2>&1 || true
}
echo "  before: $(ds_front)"
ds_pool=$(k -n metallb-system get ipaddresspool -o jsonpath='{.items[0].metadata.name}')
k -n metallb-system patch ipaddresspool "$ds_pool" --type=json -p '[{"op":"add","path":"/spec/addresses/-","value":"'"$DS_V6"'/128"}]'
k apply -f - <<Y
apiVersion: gateway.envoyproxy.io/v1alpha1
kind: EnvoyProxy
metadata: {name: ds-dual, namespace: s5n-gateway}
spec: {ipFamily: DualStack}
Y
k -n s5n-gateway patch gateway s5n --type=merge -p '{"spec":{"infrastructure":{"parametersRef":{"group":"gateway.envoyproxy.io","kind":"EnvoyProxy","name":"ds-dual"}}}}'
for _ in $(seq 60); do [ "$(ds_front)" != 302 ] || break; sleep 2; done
k -n envoy-gateway-system get svc -o wide
echo "  Gateway addresses: $(k -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[*].value}')"
ds_check "an app route over IPv6 asks for the login" 302 "$(ds_front)"
ds_check "the login still answers over IPv4" 302 "$(curl_gw -o /dev/null -w '%{http_code}' "https://${DOMAIN}/sonarr/" || true)"
"$BOX" status || true
[ "$MODE" = old-box ] || exit "$fail"

# ---- the update path, once on k0s -------------------------------------------
log "box update --yes against the same tree: current, so nothing moves"
release_secrets_before=$(k -n "$NS" get secret -l owner=helm,name=s5n -o name | sort)
update_code=0
"$BOX" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
  >"$WORK/update.txt" 2>&1 || update_code=$?
cat "$WORK/update.txt"
[ "$update_code" = 0 ] || {
  echo "box update exited ${update_code}"
  fail=1
}
grep -qF "s5n ${CHART_VERSION} is current" "$WORK/update.txt" || {
  echo "box update did not report ${CHART_VERSION} current"
  fail=1
}
release_secrets_after=$(k -n "$NS" get secret -l owner=helm,name=s5n -o name | sort)
[ "$release_secrets_before" = "$release_secrets_after" ] || {
  echo "box update wrote a Helm revision for a box that was already current"
  fail=1
}

log "the update timer: systemd starts an older box, which replaces itself"
UNITS=/etc/systemd/system
for want in is-enabled is-active; do
  systemctl "$want" --quiet box-update.timer ||
    { echo "systemctl ${want} box-update.timer says no after bootstrap"; fail=1; }
done
systemctl stop box-update.timer

OLDER_BOX="${CHART_VERSION%%-*}-0"
CGO_ENABLED=0 go build -overlay "$SIGN_DIR/overlay.json" \
  -ldflags "-X main.version=${OLDER_BOX}" -o "$WORK/box-older" ./cmd/box ||
  fatal "could not build box ${OLDER_BOX}"
box_asset="box-linux-$(go env GOARCH)"
box_page="$BOX_RELEASES/releases/download/box-v${CHART_VERSION}"
mkdir -p "$box_page"
cp "$WORK/box" "$box_page/$box_asset"
(cd "$box_page" && sha256sum "$box_asset" >sha256sums.txt)
start_box_releases "$CHART_VERSION"

mkdir -p "$UNITS/box-update.service.d"
printf '[Service]\nExecStart=\nExecStart=%s --chart-repo %s --chart-releases %s --box-releases %s\n' \
  "$(sed -n 's/^ExecStart=//p' "$UNITS/box-update.service")" \
  "$CHART_REPO" "$CHART_RELEASES" "$BOX_RELEASES_URL_LOCAL" >"$UNITS/box-update.service.d/e2e.conf"
systemctl daemon-reload
python3 - /etc/s5n/update.json <<'PY'
import json, sys
state = json.load(open(sys.argv[1]))
state["lastCheck"] = "2020-01-01T00:00:00Z"
json.dump(state, open(sys.argv[1], "w"))
PY
install -m 0755 "$WORK/box-older" "$BOX"

timer_code=0
timer_started=$(date '+%Y-%m-%d %H:%M:%S')
timeout 180 systemctl start box-update.service || timer_code=$?
journalctl --sync
journalctl -u box-update.service --since "$timer_started" --no-pager -o cat >"$WORK/update-timer.txt" 2>&1 || true
cat "$WORK/update-timer.txt"
[ "$timer_code" = 0 ] ||
  { echo "systemctl start box-update.service exited ${timer_code}"; fail=1; }
installed=$("$BOX" version)
[ "$installed" = "$CHART_VERSION" ] ||
  { echo "${BOX} is '${installed}' after the timer's update, want ${CHART_VERSION}"; fail=1; }
grep -qF "${OLDER_BOX} → ${CHART_VERSION}" "$WORK/update-timer.txt" ||
  { echo "the timer's update does not say box moved from ${OLDER_BOX} to ${CHART_VERSION}"; fail=1; }
grep -qF "s5n ${CHART_VERSION} is current" "$WORK/update-timer.txt" ||
  { echo "the new box did not go on to check the seedbox"; fail=1; }
last_check=$(python3 -c 'import json; print(json.load(open("/etc/s5n/update.json"))["lastCheck"])')
case "$last_check" in
  2020-*) echo "the timer's update recorded no check"; fail=1 ;;
esac

log "box update --rollback-box: the box before the update is back"
rollback_code=0
"$BOX" update --rollback-box || rollback_code=$?
[ "$rollback_code" = 0 ] ||
  { echo "box update --rollback-box exited ${rollback_code}"; fail=1; }
installed=$("$BOX" version)
[ "$installed" = "$OLDER_BOX" ] ||
  { echo "${BOX} is '${installed}' after --rollback-box, want ${OLDER_BOX}"; fail=1; }
install -m 0755 "$WORK/box" "$BOX"
rm -r "$UNITS/box-update.service.d"
systemctl daemon-reload

# ---- the hop that fails ------------------------------------------------------
# A k0s release whose bytes are verified and will not run. The fixture is a script that
# exits 1, the chart pins its sum, and box downloads it from a server of its own
# (--k0s-release-base, a dev switch). What a person gets is the version they had: the
# archive, the row with the log, the chart where it was, and the apps still serving.
log "the failure hop: a k0s that downloads, verifies and never starts"
BROKEN_K0S=$(python3 - "$CUR_K0S" <<'PY'
import sys
base, _, _ = sys.argv[1].partition("+")
nums = base.lstrip("v").split(".")
nums[2] = str(int(nums[2]) + 1)
print("v" + ".".join(nums) + "+k0s.0")
PY
)
BROKEN_CHART=$(python3 - "$CHART_VERSION" <<'PY'
import sys
parts = sys.argv[1].split(".")
parts[2] = str(int(parts[2]) + 1)
print(".".join(parts))
PY
)
fixture_arch=$(uname -m)
case "$fixture_arch" in
  x86_64 | amd64) fixture_arch=amd64 ;;
  aarch64 | arm64) fixture_arch=arm64 ;;
esac
mkdir -p "$WORK/fixture/${BROKEN_K0S}"
fixture="$WORK/fixture/${BROKEN_K0S}/k0s-${BROKEN_K0S}-${fixture_arch}"
printf '#!/bin/sh\necho "k0s: a test fixture, and it never starts" >&2\nexit 1\n' >"$fixture"
chmod 755 "$fixture"
broken_sum=$(sha256sum "$fixture" | awk '{ print $1 }')

FIXTURE_PORT=$(python3 -c 'import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
python3 -m http.server "$FIXTURE_PORT" --bind 127.0.0.1 --directory "$WORK/fixture" >"$WORK/fixture.log" 2>&1 &
FIXTURE_PID=$!
for i in $(seq 1 100); do
  if curl -fsS -o /dev/null "http://127.0.0.1:${FIXTURE_PORT}/" 2>/dev/null; then break; fi
  [ "$i" = 100 ] && fatal "the fixture server never answered on 127.0.0.1:${FIXTURE_PORT}"
  sleep 0.1
done

cp -a charts/s5n "$WORK/broken"
sed -i "s/^version: .*/version: ${BROKEN_CHART}/" "$WORK/broken/Chart.yaml"
python3 - "$WORK/broken/platform.yaml" "$BROKEN_K0S" "$broken_sum" <<'PY'
import re, sys
path, version, sum = sys.argv[1:4]
text = open(path).read()
text = re.sub(r"(?m)^k0s: .*$", 'k0s: "%s"' % version, text)
text = re.sub(r"(?m)^k0sSHA256amd64: .*$", 'k0sSHA256amd64: "%s"' % sum, text)
text = re.sub(r"(?m)^k0sSHA256arm64: .*$", 'k0sSHA256arm64: "%s"' % sum, text)
open(path, "w").write(text)
PY
helm package "$WORK/broken" --destination "$WORK/charts" >/dev/null ||
  fatal "could not package the failure-hop chart"
helm push "$WORK/charts/s5n-${BROKEN_CHART}.tgz" \
  "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null ||
  fatal "could not push the failure-hop chart"
sign_chart "$BROKEN_CHART" || fatal "could not sign s5n ${BROKEN_CHART}"

broken_pods=$(app_pods) || fatal "could not read the app pods before the failure hop"
broken_kubelet=$(kubelet_version)
broken_code=0
"$BOX" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
  --k0s-release-base "http://127.0.0.1:${FIXTURE_PORT}" >"$WORK/update-broken.txt" 2>&1 || broken_code=$?
cat "$WORK/update-broken.txt"
[ "$broken_code" != 0 ] ||
  { echo "the update reported success over a k0s that never started"; fail=1; }
grep -qF "back on ${CUR_K0S}" "$WORK/update-broken.txt" ||
  { echo "the failed hop does not name the version it is back on"; fail=1; }
grep -qF "the log is " "$WORK/update-broken.txt" ||
  { echo "the failed hop does not name the log a person reads"; fail=1; }
# What the box is on, from status's own line: the failure note wraps, and the
# release is data.
"$BOX" status >"$WORK/status-after-broken.txt" 2>&1 || true
grep -qF "s5n ${CHART_VERSION}" "$WORK/status-after-broken.txt" ||
  {
    echo "the release moved over a k0s that never started:"
    head -3 "$WORK/status-after-broken.txt"
    fail=1
  }
broken_version=$(/usr/local/bin/k0s version 2>/dev/null | head -1 || true)
[ "$broken_version" = "$CUR_K0S" ] ||
  { echo "the host runs k0s '${broken_version}' after a failed hop, want ${CUR_K0S}"; fail=1; }
[ "$(kubelet_version)" = "$broken_kubelet" ] ||
  { echo "the node's kubelet moved on a hop that failed"; fail=1; }
broken_after=$(app_pods) || fatal "could not read the app pods after the failure hop"
if [ "$broken_after" = "$broken_pods" ]; then
  echo "  the apps kept running through the failed hop"
else
  echo "a container restarted on a hop that failed:"
  diff <(printf '%s\n' "$broken_pods") <(printf '%s\n' "$broken_after") | sed 's/^/    /' || true
  fail=1
fi
nft list table inet "$GUARD_TABLE" >/dev/null 2>&1 ||
  { echo "the host guard's table is gone after a failed hop"; fail=1; }
backups=$(find /var/lib/s5n/k0s-backups -maxdepth 1 -name 'k0s_backup_*.tar.gz' 2>/dev/null | grep -c . || true)
[ "${backups:-0}" -ge 1 ] ||
  { echo "a hop that failed left no archive to restore"; fail=1; }
kill "$FIXTURE_PID" >/dev/null 2>&1 || true
FIXTURE_PID=""

if [ "$fail" = 0 ]; then log "PASS (k0s, $(uname -m))"; else log "FAIL (k0s, $(uname -m))"; fi
echo "wall time (k0s, $(uname -m)): ${SECONDS}s"
exit "$fail"
