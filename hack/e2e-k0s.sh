#!/usr/bin/env bash
# The guard and the cluster on a real host, not kind: a CI runner that is thrown away.
#
# `box bootstrap --yes` installs k0s from the pinned, checksummed release, the platform
# and three apps; this script then proves what a person gets on such a host: the host
# guard's table in the runner's own netns and its boot unit, a restart that puts the
# table back, the login and an app route over the box's address, a clean `box status`,
# and `box update` against the same tree as a no-op.
#
# It refuses to run anywhere but CI, because the packet filter and the systemd units it
# writes and asserts are the runner's own. Usage: sudo GITHUB_ACTIONS=true hack/e2e-k0s.sh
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
# The version this tree packages, which box is built as and asks for.
CHART_VERSION=$(awk '$1 == "version:" { print $2; exit }' charts/s5n/Chart.yaml)
[ -n "$CHART_VERSION" ] || {
  echo "e2e-k0s: charts/s5n/Chart.yaml declares no version" >&2
  exit 1
}

WORK=$(mktemp -d)
REGISTRY="s5n-e2e-k0s-$$"
RELEASES_PID=""
fail=0

log() { printf '\n==> %s  [+%ss]\n' "$*" "$SECONDS"; }
fatal() {
  echo "e2e-k0s: $*" >&2
  exit 1
}

# k is the cluster's client: k0s carries kubectl, so the runner installs no second one.
k() { k0s kubectl --kubeconfig "$K0S_KUBECONFIG" "$@"; }

# boxlog is the newest run log the command named by the prefix wrote: box's Detail
# lines (the guard's proof among them) go only there.
boxlog() {
  # shellcheck disable=SC2012 # box's own log names: no spaces or glob characters
  ls -t /var/log/box/"$1"*.log 2>/dev/null | head -1 || true
}

# shellcheck disable=SC2329 # called from the EXIT trap, which shellcheck cannot see
dump() {
  echo "==> failure: box status"
  if [ -x "$BOX" ]; then "$BOX" status 2>&1 || true; fi
  echo "==> failure: the newest box run log"
  newest=$(boxlog "")
  [ -z "$newest" ] || tail -n 200 "$newest"
  echo "==> failure: k0scontroller journal"
  journalctl -u k0scontroller --no-pager -n 300 2>&1 || true
  if command -v k0s >/dev/null 2>&1 && [ -r "$K0S_KUBECONFIG" ]; then
    echo "==> failure: pods"
    k get pods -A -o wide 2>&1 || true
    echo "==> failure: recent events"
    k get events -A --sort-by=.lastTimestamp 2>&1 | tail -n 40 || true
  fi
}

# shellcheck disable=SC2329 # called from the EXIT trap, which shellcheck cannot see
cleanup() {
  code=$?
  if [ "$code" -ne 0 ]; then dump; fi
  if [ -n "$RELEASES_PID" ]; then kill "$RELEASES_PID" >/dev/null 2>&1 || true; fi
  docker rm -fv "$REGISTRY" >/dev/null 2>&1 || true
  printf '\nE2E EXIT: %s\n' "$code"
}
trap cleanup EXIT

# ---- the chart a user would get ---------------------------------------------
# box installs only a chart whose manifest digest a signature covers, so this run
# publishes the tree's chart to a registry on 127.0.0.1, signs it into a release page of
# its own, and compiles a throwaway key into box. The runner's disk is thrown away with
# the key, and nothing in the tree is written.
log "the chart: helm package ${CHART_VERSION}, push to a registry on 127.0.0.1, sign it"
docker info >/dev/null 2>&1 || fatal "docker is not usable on this runner: the chart's registry runs on it"
REGISTRY_IMAGE=registry:3@sha256:82f6ff4a7f982960c8aa51617fea3aabc485df6e55cce80d22deb1de36f1bc3c  # renovate: datasource=docker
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

RELEASES="$WORK/releases"
mkdir -p "$WORK/charts" "$RELEASES/releases/download/s5n-v${CHART_VERSION}"
helm package charts/s5n --destination "$WORK/charts" >/dev/null
helm push "$WORK/charts/s5n-${CHART_VERSION}.tgz" "oci://127.0.0.1:${REGISTRY_PORT}/charts" --plain-http >/dev/null
chart_digest=$(curl -fsSI -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
  "http://127.0.0.1:${REGISTRY_PORT}/v2/charts/s5n/manifests/${CHART_VERSION}" 2>/dev/null |
  tr -d '\r' | sed -n 's/^[Dd]ocker-[Cc]ontent-[Dd]igest:[[:space:]]*//p' | head -1) || true
[ -n "$chart_digest" ] || fatal "the registry serves no manifest digest for s5n ${CHART_VERSION}"
(cd "$SIGN_DIR" && BOX_SIGNING_KEY=$(cat "$SIGN_DIR/box-signing.key") \
  "$SIGN_DIR/sign" sign-chart "$CHART_VERSION" "$chart_digest" "$RELEASES/releases/download/s5n-v${CHART_VERSION}" >/dev/null) ||
  fatal "could not sign s5n ${CHART_VERSION} (${chart_digest})"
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
printf 'tls:\n  issuer: selfsigned\n' >/root/.config/box/values.yaml

openssl rand -hex 16 >"$WORK/password"
chmod 600 "$WORK/password"

# The roots an operator makes after mounting the disk: an unattended run refuses a
# missing data path, because an unmounted disk leaves an empty directory on /. The
# categories under them stay the wiring Job's.
log "the data and config roots, owned by the box's user"
mkdir -p "$DATA_PATH" "$CONFIG_PATH"
chown -R 1000:1000 "$DATA_PATH" "$CONFIG_PATH"

# ---- the install -------------------------------------------------------------
# A fresh host: box installs k0s, the platform (Envoy Gateway, MetalLB, cert-manager,
# the login, the admission policy) and the guard, then hands over to configure, which
# writes the grant and values and applies the three apps. No plan-only switch: the table
# and the boot unit are this job's subject.
log "box bootstrap --yes: k0s, the platform, and qbittorrent, sonarr, filebrowser"
if ! "$WORK/box" bootstrap --yes \
  --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
  --domain "$DOMAIN" --namespace "$NS" \
  --data-path "$DATA_PATH" --config-path "$CONFIG_PATH" \
  --apps qbittorrent,sonarr,filebrowser \
  --puid 1000 --pgid 1000 \
  --login "$LOGIN" --password-file "$WORK/password" \
  2>&1 | tee "$WORK/bootstrap.txt"; then
  fatal "box bootstrap failed"
fi
grep -m1 -i 'k0s v' "$WORK/bootstrap.txt" || true
[ -x "$BOX" ] || fatal "bootstrap did not install box at ${BOX}"
installed=$("$BOX" version)
[ "$installed" = "$CHART_VERSION" ] || fatal "${BOX} reports '${installed}', want ${CHART_VERSION}"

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
for app in qbittorrent sonarr filebrowser; do
  grep -Eq "${app} +.*ready" "$WORK/status.txt" || {
    echo "box status has no ready row for ${app}"
    fail=1
  }
done
kubelet=$(k get nodes -o jsonpath='{.items[0].status.nodeInfo.kubeletVersion}' 2>/dev/null || true)
echo "  node kubelet ${kubelet}"
case "$kubelet" in
  *"+k0s."*) : ;;
  *)
    echo "the node is not a k0s node"
    fail=1
    ;;
esac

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

if [ "$fail" = 0 ]; then log "PASS (k0s, $(uname -m))"; else log "FAIL (k0s, $(uname -m))"; fi
echo "wall time (k0s, $(uname -m)): ${SECONDS}s"
exit "$fail"
