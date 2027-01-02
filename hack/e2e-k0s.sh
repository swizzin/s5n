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
    old-box) MODE="old-box" ;;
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

expect_box_files() {
  local label=$1 grant=$2 values=$3 absent_grant=$4 absent_values=$5 found
  if [ -f "$grant" ] && [ -f "$values" ] &&
    [ ! -e "$absent_grant" ] && [ ! -L "$absent_grant" ] &&
    [ ! -e "$absent_values" ] && [ ! -L "$absent_values" ]; then
    echo "  ${label}: grant ${grant}, values ${values}"
    return 0
  fi
  if [ ! -f "$grant" ]; then
    found=$(find "$(dirname "$grant")" -mindepth 1 -maxdepth 1 -printf '%M %u:%g %f;' 2>&1 || true)
    echo "  ${label}: the grant is not at ${grant}; $(dirname "$grant") holds: ${found}"
  fi
  if [ ! -f "$values" ]; then
    found=$(find "$(dirname "$values")" -mindepth 1 -maxdepth 1 -printf '%M %u:%g %f;' 2>&1 || true)
    echo "  ${label}: the values file is not at ${values}; $(dirname "$values") holds: ${found}"
  fi
  if [ -e "$absent_grant" ] || [ -L "$absent_grant" ]; then
    found=$(stat -c '%A %u:%g %s bytes %N' -- "$absent_grant" 2>&1 || true)
    echo "  ${label}: the grant is still at ${absent_grant}: ${found}"
  fi
  if [ -e "$absent_values" ] || [ -L "$absent_values" ]; then
    found=$(stat -c '%A %u:%g %s bytes %N' -- "$absent_values" 2>&1 || true)
    echo "  ${label}: the values file is still at ${absent_values}: ${found}"
  fi
  fail=1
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
    echo "==> failure: kube-router's network file and logs (previous, current)"
    cat /etc/cni/net.d/10-kuberouter.conflist 2>&1 || true
    k -n kube-system logs -l k8s-app=kube-router --previous --tail=60 2>&1 || true
    k -n kube-system logs -l k8s-app=kube-router --tail=60 2>&1 || true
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
REGISTRY_IMAGE=registry:3@sha256:b16f50434f3fc0f545c4b340b166b0d80f229c027859729bff1407396d006586  # renovate: datasource=docker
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
MOVED_GRANT_FILE=/etc/s5n/seedboxes/${LOGIN}.yaml
MOVED_VALUES_FILE=${box_home}/.config/s5n/values.yaml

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
# daemon under the runner's loaded path profile, and arm64 runs none of it. Navidrome and
# Calibre-Web are for box chpasswd, which reaches both the same way on arm64.
APPS="qbittorrent,sonarr,filebrowser"
APPS_LOG="qbittorrent, sonarr, filebrowser"
if [ "$(uname -m)" = x86_64 ]; then
  APPS="${APPS},transmission,navidrome,calibre-web"
  APPS_LOG="${APPS_LOG}, transmission, navidrome, calibre-web"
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

# The arm64 leg gives the runner IPv6 first, so box installs a dual-stack cluster; amd64
# installs IPv4 only and enables IPv6 later. The peer is a network namespace, and the
# runner has no real IPv6, so anything else is rejected at once.
DUAL=0
ADDRESS6=2001:db8:1::10
PEER6=2001:db8:2::2
give_ipv6() {
  log "IPv6 for this runner: ${ADDRESS6}, with a peer at ${PEER6}"
  uplink=$(ip -4 -o addr show to "$ADDRESS" | awk '{ print $2; exit }')
  [ -n "$uplink" ] || fatal "no link holds ${ADDRESS}"
  sysctl -qw "net.ipv6.conf.${uplink}.disable_ipv6=0"
  ip netns add peer
  ip link add up0 type veth peer name eth0 netns peer
  sysctl -qw net.ipv6.conf.up0.disable_ipv6=0
  ip -6 addr add 2001:db8:2::1/64 dev up0 nodad
  ip link set up0 up
  ip -n peer -6 addr add "$PEER6/64" dev eth0 nodad
  ip -n peer link set lo up
  ip -n peer link set eth0 up
  ip -n peer -6 route add default via 2001:db8:2::1
  ip -6 addr add "$ADDRESS6/64" dev "$uplink" nodad
  ip -6 route replace default dev "$uplink"
  ip6tables -I OUTPUT -o "$uplink" -d 2000::/3 -j REJECT
  ip6tables -I FORWARD -o "$uplink" -d 2000::/3 -j REJECT
  cat >"$WORK/peer.py" <<'PY'
import socket
s = socket.create_server(("::", 7000), family=socket.AF_INET6)
while True:
    c, a = s.accept()
    c.recv(999)
    c.sendall(b"HTTP/1.0 200 OK\r\n\r\n" + a[0].encode())
    c.close()
PY
  systemd-run -q --unit=e2e-ipv6-peer ip netns exec peer python3 "$WORK/peer.py"
}
if [ "$(uname -m)" != x86_64 ]; then
  DUAL=1
  give_ipv6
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
    grep -n 'appArmor' /etc/s5n/seedboxes/*.yaml 2>&1 || true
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
  grep -qF "restarted with the s5n-runtime profile · recreated transmission" "$update_existing" ||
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

# ---- IPv6 on a box installed without it ---------------------------------------
if [ "$DUAL" = 0 ]; then
  give_ipv6
  enable_ipv6=("$BOX" enable-ipv6 --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES")
  unit=/etc/systemd/system/k0scontroller.service
  got_to() {
    case "$1" in
      files) grep -q "$ADDRESS6" "$unit" ;;
      node) [[ "$(k get node -o jsonpath='{.items[*].status.addresses[*].address}' 2>/dev/null)" == *"$ADDRESS6"* ]] ;;
    esac
  }
  # stop_ipv6 files|node: starts the command, stops it once it got there, and checks the box is on IPv4 only.
  stop_ipv6() {
    "${enable_ipv6[@]}" >"$WORK/ipv6-stopped.txt" 2>&1 &
    enable_pid=$!
    for _ in $(seq 1 900); do
      if got_to "$1" || ! kill -0 "$enable_pid" 2>/dev/null; then break; fi
      sleep 0.1
    done
    got_to "$1" || { cat "$WORK/ipv6-stopped.txt"; fatal "box enable-ipv6 never got to the ${1}"; }
    "$BOX" status >"$WORK/ipv6-running.txt" 2>&1 || true
    kill -TERM "$enable_pid"
    stopped_code=0
    wait "$enable_pid" || stopped_code=$?
    cat "$WORK/ipv6-stopped.txt"
    [ "$stopped_code" = 1 ] || { echo "the stopped run exited ${stopped_code}, want 1"; fail=1; }
    grep -q "remains IPv4 only" "$WORK/ipv6-stopped.txt" ||
      fatal "box did not say it remains IPv4 only"
    grep -q "IPv6 .*enabling" "$WORK/ipv6-running.txt" ||
      { echo "box status does not say IPv6 is being enabled:"; cat "$WORK/ipv6-running.txt"; fail=1; }
    [ "$(k get node -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')" = "$ADDRESS" ] ||
      { echo "the node is not back on ${ADDRESS} alone"; fail=1; }
    if grep -rl "$ADDRESS6\|fd5a:" "$unit" /etc/k0s/k0s.yaml /etc/cni/net.d /etc/s5n/*guard*; then
      echo "these files still name IPv6"
      fail=1
    fi
    if k get pod -A -o jsonpath='{range .items[*]}{.metadata.name} {.status.podIPs}{"\n"}{end}' | grep fd5a; then
      echo "these pods still have an IPv6 address"
      fail=1
    fi
  }
  log "box enable-ipv6, stopped before k0s restarts, stays on IPv4 only"
  k0s_pid=$(systemctl show k0scontroller -p MainPID --value)
  stop_ipv6 files
  [ "$(systemctl show k0scontroller -p MainPID --value)" = "$k0s_pid" ] ||
    { echo "k0s restarted, though nothing had changed in it"; fail=1; }
  log "box enable-ipv6, stopped halfway, goes back to IPv4 only"
  stop_ipv6 node

  log "box enable-ipv6"
  enable_started=$SECONDS
  "${enable_ipv6[@]}" >"$WORK/ipv6-on.txt" 2>&1 || { cat "$WORK/ipv6-on.txt"; fatal "box enable-ipv6 failed"; }
  tail -n 15 "$WORK/ipv6-on.txt"
  echo "  box enable-ipv6 took $((SECONDS - enable_started))s"
  grep -qF "Add an AAAA record for ${DOMAIN} with ${ADDRESS6}" "$WORK/ipv6-on.txt" ||
    { echo "box does not name the AAAA record"; fail=1; }
  "${enable_ipv6[@]}" >"$WORK/ipv6-again.txt" 2>&1 || { echo "a second run failed"; fail=1; }
  grep -q "IPv6 .*already enabled" "$WORK/ipv6-again.txt" ||
    { echo "a second run does not say IPv6 is enabled:"; cat "$WORK/ipv6-again.txt"; fail=1; }
  DUAL=1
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

if [ "$DUAL" = 1 ]; then
  log "dual-stack: the node, the guard and a pod over IPv6"
  node_ips=$(k get node -o jsonpath='{.items[0].status.addresses[?(@.type=="InternalIP")].address}')
  [ "$node_ips" = "$ADDRESS $ADDRESS6" ] ||
    { echo "the node's addresses are '${node_ips}', want '${ADDRESS} ${ADDRESS6}'"; fail=1; }
  grep -q "set cluster6" < <(nft list table inet "$GUARD_TABLE") ||
    { echo "the guard's table has no cluster6 set"; fail=1; }
  [ "$(grep -c "fd5a:" "$MOVED_GRANT_FILE")" -ge 3 ] ||
    { echo "the grant at ${MOVED_GRANT_FILE} does not name the IPv6 pod network for Jellyfin, Navidrome and NZBGet"; fail=1; }
  qbt_ip6=$(k -n "$NS" get pod "$qbt_pod" -o jsonpath='{.status.podIPs[1].ip}')
  echo "  ${qbt_pod} is at ${qbt_ip} and ${qbt_ip6}"
  root_code=0
  nobody_code=0
  "$BOX" host-guard probe --address "[${qbt_ip6}]:${qbt_port}" --timeout 5s || root_code=$?
  setpriv --reuid=65534 --regid=65534 --clear-groups \
    "$BOX" host-guard probe --address "[${qbt_ip6}]:${qbt_port}" --timeout 5s || nobody_code=$?
  [ "$root_code/$nobody_code" = 0/3 ] ||
    { echo "over IPv6 root exits ${root_code} and uid 65534 ${nobody_code}, want 0 and 3"; fail=1; }
  qbt_container=$(k -n "$NS" get pod "$qbt_pod" -o jsonpath='{.status.containerStatuses[?(@.name=="qbittorrent")].containerID}')
  qbt_pid=$(/usr/local/bin/k0s ctr -n k8s.io task ls | awk -v c="${qbt_container##*/}" '$1 == c { print $2 }')
  seen=$(nsenter -t "$qbt_pid" -n curl -s -m 5 "http://[${PEER6}]:7000/" || true)
  [ "$seen" = 2001:db8:2::1 ] ||
    { echo "the peer saw qBittorrent's pod as '${seen}', want this runner's 2001:db8:2::1"; fail=1; }
  peer_port=$(k -n "$NS" get svc qbittorrent-peers -o jsonpath='{.spec.ports[0].nodePort}')
  ip netns exec peer python3 -c 'import socket, sys
socket.create_connection((sys.argv[1], int(sys.argv[2])), 5)' "$ADDRESS6" "$peer_port" ||
    { echo "a peer could not connect to qBittorrent at [${ADDRESS6}]:${peer_port}"; fail=1; }
fi

# ---- the box a person reaches -------------------------------------------------
log "the login and an app route over the box's address"
gw=$(k -n s5n-gateway get gateway s5n -o jsonpath='{range .status.addresses[*]}{.value}{"\n"}{end}' 2>/dev/null | sed '/:/d;q' || true)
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

if [ "$DUAL" = 1 ]; then
  # front6 <address> asks the peer outside the box for an app page at that address.
  front6() {
    ip netns exec peer curl -sS --max-time 10 --resolve "${DOMAIN}:443:[$1]" --cacert "$WORK/root-ca.pem" \
      -o /dev/null -w '%{http_code}' "https://${DOMAIN}/sonarr/" 2>&1 || true
  }
  log "the login over IPv6, then again after the server's address changes"
  code=$(front6 "$ADDRESS6")
  [ "$code" = 302 ] || { echo "at ${ADDRESS6} an app page answers '${code}', want 302"; fail=1; }
  moved=2001:db8:1::99
  ip -6 addr add "$moved/64" dev "$uplink" nodad
  ip -6 addr del "$ADDRESS6/64" dev "$uplink"
  ip -6 route replace default dev "$uplink"
  code=$(front6 "$moved")
  [ "$code" != 302 ] || { echo "${moved} answers before box bootstrap, so this proves nothing"; fail=1; }
  moved_started=$SECONDS
  "$BOX" bootstrap --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" >"$WORK/moved.txt" 2>&1 ||
    { echo "box bootstrap failed after the address changed:"; tail -n 20 "$WORK/moved.txt"; fail=1; }
  echo "  box bootstrap took $((SECONDS - moved_started))s"
  grep -F "this host's IPv6 address is ${moved} now" "$(boxlog bootstrap)" ||
    { echo "box bootstrap did not see the new address"; fail=1; }
  code=$(front6 "$moved")
  [ "$code" = 302 ] || { echo "at the new address ${moved} an app page answers '${code}', want 302"; fail=1; }
  code=$(curl_gw -o /dev/null -w '%{http_code}' "https://${DOMAIN}/sonarr/" || true)
  [ "$code" = 302 ] || { echo "over IPv4 an app page answers '${code}' after the IPv6 change, want 302"; fail=1; }
  echo "  302 at ${ADDRESS6}, at ${moved} and over IPv4"
fi

# ---- box chpasswd -------------------------------------------------------------
# login_answers <password>: what the login page's API answers for the box's own account.
login_answers() {
  local body
  body=$(python3 -c 'import json, sys
print(json.dumps({"username": sys.argv[1], "password": sys.argv[2]}))' "$LOGIN" "$1")
  curl_gw -o /dev/null -w '%{http_code}' -X POST -H 'Content-Type: application/json' \
    --data "$body" "${@:2}" "https://${DOMAIN}/auth/api/firstfactor" 2>/dev/null || true
}
# session_answers: 200 while the browser that signed in first is still signed in.
session_answers() {
  curl_gw -o /dev/null -w '%{http_code}' -b "$WORK/browser" "https://${DOMAIN}/sonarr/" 2>/dev/null || true
}
log "box chpasswd: the new login works, the old one doesn't, and the browser stays signed in"
login_answers "$(cat "$WORK/password")" -c "$WORK/browser" >/dev/null
[ "$(session_answers)" = 200 ] || { echo "the browser never signed in, so the checks below prove nothing"; fail=1; }
openssl rand -hex 16 >"$WORK/password-new"
"$BOX" chpasswd --yes --password-file "$WORK/password-new" >"$WORK/chpasswd.txt" 2>&1 ||
  { echo "box chpasswd failed:"; fail=1; }
cat "$WORK/chpasswd.txt"
if grep -qF "$(cat "$WORK/password-new")" "$WORK/chpasswd.txt"; then
  echo "box printed a password it was given"; fail=1
fi
# One try: Authelia bans an account after three wrong passwords, and the ban would hide the answer.
sleep 3
code=$(login_answers "$(cat "$WORK/password-new")")
[ "$code" = 200 ] || { echo "the new password answers ${code}"; fail=1; }
code=$(login_answers "$(cat "$WORK/password")")
[ "$code" = 401 ] || { echo "the old password answers ${code}, want 401"; fail=1; }
code=$(session_answers)
[ "$code" = 200 ] || { echo "the browser was signed out (${code})"; fail=1; }

log "box chpasswd --sign-out: box makes the password, and the browser is signed out"
"$BOX" chpasswd --yes --sign-out >"$WORK/chpasswd-out.txt" 2>&1 ||
  { echo "box chpasswd --sign-out failed"; fail=1; }
sed -n 's/^password: \([^ ]*\)  (shown once.*/\1/p' "$WORK/chpasswd-out.txt" >"$WORK/password"
[ -s "$WORK/password" ] || { echo "box printed no password:"; cat "$WORK/chpasswd-out.txt"; fail=1; }
code=""
for _ in $(seq 1 30); do
  code=$(session_answers)
  [ "$code" = 302 ] && break
  sleep 1
done
[ "$code" = 302 ] || { echo "the browser is still signed in (${code})"; fail=1; }
code=$(login_answers "$(cat "$WORK/password")")
[ "$code" = 200 ] || { echo "the password box made answers ${code}"; fail=1; }

if [[ ",$APPS," == *,navidrome,* ]]; then
  # app_answers navidrome|calibre-web <password>: a phone app's or an e-reader's sign-in, without the login.
  app_answers() {
    case "$1" in
      navidrome) curl_gw "https://${DOMAIN}/navidrome/rest/ping?u=${LOGIN}&p=$2&v=1.16.1&c=e2e&f=json" 2>/dev/null |
        grep -oE '"status":"(ok|failed)"' | cut -d'"' -f4 || true ;;
      calibre-web) curl_gw -o /dev/null -w '%{http_code}' -u "${LOGIN}:$2" "https://${DOMAIN}/calibre-web/opds" 2>/dev/null |
        sed 's/^200$/ok/' || true ;;
    esac
  }
  app_key() { k -n "$NS" get secret s5n-keys -o jsonpath="{.data.$1}" | base64 -d; }
  log "box chpasswd --apps: one new password in Navidrome and Calibre-Web"
  for app in navidrome calibre-web; do
    app_key "${app}-user-password" >"$WORK/old-${app}"
    [ "$(app_answers "$app" "$(cat "$WORK/old-${app}")")" = ok ] ||
      { echo "${app} doesn't take the password in the Secret, so the checks below prove nothing"; fail=1; }
  done
  "$BOX" chpasswd --apps --yes >"$WORK/chpasswd-apps.txt" 2>&1 ||
    { echo "box chpasswd --apps failed"; fail=1; }
  app_pw=$(sed -n 's/^app password: \([^ ]*\)  (shown once.*/\1/p' "$WORK/chpasswd-apps.txt")
  sed "s/${app_pw:-no password}/<password>/" "$WORK/chpasswd-apps.txt"
  [ -n "$app_pw" ] && [ "$(app_key app-password)" = "$app_pw" ] ||
    { echo "box printed no app password, or the Secret has another"; fail=1; }
  [ -z "$(app_key app-password-next)" ] || { echo "a finished run left app-password-next"; fail=1; }
  for app in navidrome calibre-web; do
    answer=$(app_answers "$app" "$app_pw")
    [ "$answer" = ok ] || { echo "${app} answers '${answer}' to the new password"; fail=1; }
    answer=$(app_answers "$app" "$(cat "$WORK/old-${app}")")
    [ "$answer" != ok ] || { echo "${app} still takes the old password"; fail=1; }
  done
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

# ---- who the guard trusts -----------------------------------------------------
trusted_uids() { nft -j list set inet "$GUARD_TABLE" trusted | jq -r '[.nftables[].set.elem // empty | .[]] | sort | join(" ")'; }
# calls_webhooks: cert-manager's own webhook refuses an empty Certificate, so a refusal in its name is an answer.
calls_webhooks() {
  local said
  said=$(k create --dry-run=server -f - 2>&1 <<'YAML' || true
apiVersion: cert-manager.io/v1
kind: Certificate
metadata: {name: e2e-webhook, namespace: default}
spec: {secretName: e2e-webhook, issuerRef: {name: none}}
YAML
  )
  grep -q 'admission webhook "webhook.cert-manager.io" denied' <<<"$said" ||
    { echo "the API server did not get cert-manager's answer: ${said}"; fail=1; }
}
log "the host guard trusts root and k0s's own users"
apiserver_pid=$(pgrep -xo kube-apiserver)
echo "  kube-apiserver is in $(cat "/proc/${apiserver_pid}/cgroup")"
want_uids=$(ps -o uid= -p "$(paste -sd, /sys/fs/cgroup/system.slice/k0scontroller.service/cgroup.procs)" | sort -nu | xargs)
[[ " $want_uids " == *" $(id -u kube-apiserver) "* ]] ||
  { echo "k0s's service runs as '${want_uids}', without kube-apiserver's uid"; fail=1; }
[ "$(trusted_uids)" = "$want_uids" ] ||
  { echo "the guard trusts '$(trusted_uids)', want '${want_uids}'"; fail=1; }
calls_webhooks
setpriv --reuid=1999 --regid=1999 --clear-groups \
  python3 -c 'import time
open("/proc/self/comm", "w").write("etcd")
time.sleep(600)' &
other_pid=$!
for _ in $(seq 50); do
  [ "$(cat "/proc/${other_pid}/comm")" != etcd ] || break
  sleep 0.1
done
[ "$(cat "/proc/${other_pid}/comm")" = etcd ] || fatal "uid 1999 has no process named etcd"
sed -i 's/^trusted:.*/& 1999/' /etc/s5n/guard.conf
systemctl restart "$GUARD_UNIT"
[[ " $(trusted_uids) " == *" 1999 "* ]] || { echo "the saved list was not loaded: '$(trusted_uids)'"; fail=1; }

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
kill "$other_pid" || { echo "uid 1999's process ended before box update did"; fail=1; }
[ "$(trusted_uids)" = "$want_uids" ] ||
  { echo "after box update the guard trusts '$(trusted_uids)', want '${want_uids}'"; fail=1; }
if grep -q "^trusted:.* 1999" /etc/s5n/guard.conf; then echo "guard.conf still names uid 1999"; fail=1; fi
calls_webhooks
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
expect_box_files "after the timer's update (box ${CHART_VERSION})" \
  "$MOVED_GRANT_FILE" "$MOVED_VALUES_FILE" \
  /etc/s5n/seedboxes/root.yaml /root/.config/box/values.yaml

log "box update --rollback-box: the box before the update is back"
rollback_code=0
"$BOX" update --rollback-box || rollback_code=$?
[ "$rollback_code" = 0 ] ||
  { echo "box update --rollback-box exited ${rollback_code}"; fail=1; }
installed=$("$BOX" version)
[ "$installed" = "$OLDER_BOX" ] ||
  { echo "${BOX} is '${installed}' after --rollback-box, want ${OLDER_BOX}"; fail=1; }
rollback_layout=$(python3 - "$OLDER_BOX" <<'PY' || true
import sys
base, sep, _ = sys.argv[1].partition("-")
parts = tuple(int(p) for p in base.split("."))
before = parts < (0, 10, 0) or (parts == (0, 10, 0) and sep != "")
print("old" if before else "new")
PY
)
if [ "$rollback_layout" = old ]; then
  expect_box_files "after --rollback-box (box ${OLDER_BOX})" \
    /etc/s5n/seedboxes/root.yaml /root/.config/box/values.yaml \
    "$MOVED_GRANT_FILE" "$MOVED_VALUES_FILE"
else
  expect_box_files "after --rollback-box (box ${OLDER_BOX})" \
    "$MOVED_GRANT_FILE" "$MOVED_VALUES_FILE" \
    /etc/s5n/seedboxes/root.yaml /root/.config/box/values.yaml
fi
install -m 0755 "$WORK/box" "$BOX"
rm -r "$UNITS/box-update.service.d"
systemctl daemon-reload

# ---- the hop that fails ------------------------------------------------------
# A k0s release whose bytes are verified and will not run. The fixture is a script that
# exits 1, the chart pins its sum, and box downloads it from a server of its own
# (--k0s-release-base, a dev switch). What a person gets is the version they had: the
# archive, the row with the log, the chart where it was, and the apps still serving.
log "the failure hop: a k0s minor that downloads, verifies and never starts, so box restores its backup"
BROKEN_K0S=$(python3 - "$CUR_K0S" <<'PY'
import sys
base, _, _ = sys.argv[1].partition("+")
nums = base.lstrip("v").split(".")
nums[1:] = [str(int(nums[1]) + 1), "0"]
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
cat >"$fixture" <<'SH'
#!/bin/sh
if [ "$1" = controller ]; then
  trap 'exit 1' TERM
  touch /run/e2e-broken-k0s
  while :; do sleep 1; done
fi
if [ "$1" = start ]; then
  echo broken >/var/lib/k0s/db/state.db
  echo broken >/var/lib/k0s/db/state.db-wal
  mkdir -p /var/lib/k0s/manifests/broken
  echo broken >/var/lib/k0s/manifests/broken/broken.yaml
  systemctl start k0scontroller
  for _ in $(seq 30); do [ -e /run/e2e-broken-k0s ] && break; sleep 1; done
fi
echo "k0s: a test fixture, and it never starts" >&2
exit 1
SH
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
broken_since=$(date '+%Y-%m-%d %H:%M:%S')
broken_code=0
"$BOX" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
  --k0s-release-base "http://127.0.0.1:${FIXTURE_PORT}" >"$WORK/update-broken.txt" 2>&1 || broken_code=$?
cat "$WORK/update-broken.txt"
journalctl -u k0scontroller --since "$broken_since" --no-pager | grep -F "Failed with result 'exit-code'" >/dev/null ||
  { echo "systemd never marked the broken k0s as failed, so this does not prove the old one starts after that"; fail=1; }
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
service_code=000
for _ in $(seq 30); do
  service_code=$(curl -sk --max-time 5 -o /dev/null -w '%{http_code}' https://10.96.0.1/readyz || true)
  [ "$service_code" = 000 ] || break
  sleep 1
done
echo "  the API answers ${service_code} through its Service"
[ "$service_code" != 000 ] ||
  { echo "nothing in the cluster can reach the API after a failed hop"; fail=1; }
nft list table inet "$GUARD_TABLE" >/dev/null 2>&1 ||
  { echo "the host guard's table is gone after a failed hop"; fail=1; }
backups=$(find /var/lib/s5n/k0s-backups -maxdepth 1 -name 'k0s_backup_*.tar.gz' 2>/dev/null | grep -c . || true)
[ "${backups:-0}" -ge 1 ] ||
  { echo "a hop that failed left no archive to restore"; fail=1; }
[ ! -e /var/lib/k0s/manifests/broken ] ||
  { echo "the manifests a failed k0s wrote are still there"; fail=1; }
kill "$FIXTURE_PID" >/dev/null 2>&1 || true
FIXTURE_PID=""

if [ "$fail" = 0 ]; then log "PASS (k0s, $(uname -m))"; else log "FAIL (k0s, $(uname -m))"; fi
echo "wall time (k0s, $(uname -m)): ${SECONDS}s"
exit "$fail"
