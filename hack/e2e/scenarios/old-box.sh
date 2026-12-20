# shellcheck shell=bash
# Sourced by hack/e2e-k0s.sh in its old-box mode; see that script's header.
# ---- scenario: old box ------------------------------------------------------
# A fresh host installed by the published box-v0.6.0 binary and chart 0.6.0, moved
# by this tree's box through the published box-v0.8.32 stone to this tree's chart.
# The release-safety proof for the install-floor raise: the old state a 0.6.0 box
# wrote on a real k0s host must survive the stone and the tree's move.
#
# The published box and charts come from ghcr and github, like a person's host:
# the charts are mirrored to the run registry without rewriting their manifest
# digests, because the 0.8.32 stone verifies the original GitHub chart.sig. The
# run's release page carries signatures made with the run's throwaway key for
# this tree's box, and the same verified 0.8.32 bytes on a run-local box page.

# The oldest release this scenario installs (Chart.yaml's upgrade-from, hack/release/floors.go).
UPGRADE_FROM=0.6.0
OLD_BOX_STONE=0.8.32
OLD_BOX_APPS="qbittorrent,sonarr,radarr,prowlarr"
OLD_BOX_NAMING_FORMAT='{Series Title} - S{season:00}E{episode:00} - s5n-e2e-old-box'
OLD_BOX_TORRENT=s5n-e2e-old-box.bin
PUBLISHED_CHARTS_REPO=oci://ghcr.io/swizzin/charts/s5n
BOX_RELEASES_URL=https://github.com/swizzin/s5n/releases/download

GRANT_FILE=/etc/s5n/seedboxes/root.yaml
VALUES_FILE=/root/.config/box/values.yaml
RECORD_FILE=/etc/s5n/cluster.yaml
HELM_KUBECONFIG=$K0S_KUBECONFIG
OCIMIRROR=$WORK/ocimirror
BOX_RELEASES=$WORK/box-releases
BOX_RELEASES_PID=""
OB_PF_PID=""
OB_PF_PORT=""
OB_CHART_PROXY_PID=""
OB_CHART_PROXY_PORT=""
BOX_CHART_REPO=""

old_box_tree_release() { # old_box_tree_release <chart version>
  local chart=$1 token tags
  token=$(curl -fsS --max-time 30 "https://ghcr.io/token?scope=repository:swizzin/charts/s5n:pull" |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])') || return 1
  tags=$(curl -fsS --max-time 30 -H "Authorization: Bearer ${token}" \
    "https://ghcr.io/v2/swizzin/charts/s5n/tags/list" |
    python3 -c 'import json, re, sys
tags = [t for t in json.load(sys.stdin)["tags"] if re.fullmatch(r"[0-9]+(\.[0-9]+)*", t)]
print("\n".join(tags))') || return 1
  python3 - "$chart" "$tags" <<'PY'
import sys
chart = sys.argv[1]
published = [v for v in sys.argv[2].split() if v]
def key(v):
    return tuple(int(p) for p in v.split("."))
if chart not in published:
    print(chart)
else:
    parts = list(key(max([chart] + published, key=key)))
    parts[-1] += 1
    print(".".join(str(p) for p in parts))
PY
}

# old_box_published_chart_versions: every chart version ghcr publishes, oldest first.
old_box_published_chart_versions() {
  local token
  token=$(curl -fsS --max-time 30 "https://ghcr.io/token?scope=repository:swizzin/charts/s5n:pull" |
    python3 -c 'import json,sys; print(json.load(sys.stdin)["token"])') || return 1
  curl -fsS --max-time 30 -H "Authorization: Bearer ${token}" \
    "https://ghcr.io/v2/swizzin/charts/s5n/tags/list" |
    python3 -c 'import json, re, sys
tags = [t for t in json.load(sys.stdin)["tags"] if re.fullmatch(r"[0-9]+(\.[0-9]+)*", t)]
tags.sort(key=lambda t: [int(p) for p in t.split(".")])
print("\n".join(tags))'
}

old_box_chart_annotations() { # old_box_chart_annotations <chart .tgz>
  python3 - "$1" <<'PY'
import sys, tarfile
import yaml

with tarfile.open(sys.argv[1]) as tf:
    name = next(n for n in tf.getnames() if n.endswith("/Chart.yaml"))
    doc = yaml.safe_load(tf.extractfile(name)) or {}
ann = doc.get("annotations") or {}
for key in ("min-box", "upgrade-from"):
    print("%s=%s" % (key, ann.get("box.s5n/" + key, "")))
PY
}

old_box_chart_digest() { # old_box_chart_digest <version>
  curl -fsSI -H 'Accept: application/vnd.oci.image.manifest.v1+json' \
    "http://127.0.0.1:${REGISTRY_PORT}/v2/charts/s5n/manifests/$1" 2>/dev/null |
    tr -d '\r' | sed -n 's/^[Dd]ocker-[Cc]ontent-[Dd]igest:[[:space:]]*//p' | head -1 || true
}

old_box_sign_chart() { # old_box_sign_chart <version>
  local version=$1 digest dir
  digest=$(old_box_chart_digest "$version")
  [ -n "$digest" ] || { echo "the registry serves no manifest digest for s5n ${version}"; return 1; }
  dir="$RELEASES/releases/download/s5n-v${version}"
  mkdir -p "$dir"
  (cd "$SIGN_DIR" && BOX_SIGNING_KEY=$(cat "$SIGN_DIR/box-signing.key") \
    "$SIGN_DIR/sign" sign-chart "$version" "$digest" "$dir" >/dev/null) ||
    { echo "could not sign s5n ${version} (${digest})"; return 1; }
  echo "  signed s5n ${version} (${digest})"
}

old_box_mirror_published_charts() {
  local versions v
  local -a tags=()
  versions=$(old_box_published_chart_versions) || return 1
  while IFS= read -r v; do
    [ -n "$v" ] && tags+=("$v")
  done <<<"$versions"
  mkdir -p "$WORK/published-charts"
  for v in "${tags[@]}"; do
    helm pull "$PUBLISHED_CHARTS_REPO" --version "$v" --destination "$WORK/published-charts" >/dev/null ||
      { echo "could not pull published chart ${v}"; return 1; }
  done
  "$OCIMIRROR" "$PUBLISHED_CHARTS_REPO" "$CHART_REPO" "${tags[@]}" >"$WORK/mirrored.txt" || return 1
  for v in "${tags[@]}"; do
    old_box_sign_chart "$v" || return 1
    echo "  mirrored s5n ${v} ($(old_box_chart_annotations "$WORK/published-charts/s5n-${v}.tgz" | tr '\n' ' '))"
  done
}

old_box_expected_reach() { # old_box_expected_reach <tree chart version>
  local tree=$1
  python3 - "$WORK/published-charts" "$WORK/charts/s5n-${tree}.tgz" "$UPGRADE_FROM" "$OLD_BOX_STONE" "$tree" <<'PY'
import glob, os, sys, tarfile
import yaml

published_dir, tree_tgz, installed, stone, tree_version = sys.argv[1:6]
def key(v):
    return tuple(int(p) for p in v.split("."))
def annotations(path):
    with tarfile.open(path) as tf:
        name = next(n for n in tf.getnames() if n.endswith("/Chart.yaml"))
        doc = yaml.safe_load(tf.extractfile(name)) or {}
    ann = doc.get("annotations") or {}
    return str(ann.get("box.s5n/min-box", "")).strip(), str(ann.get("box.s5n/upgrade-from", "")).strip()

charts = {}
for path in sorted(glob.glob(os.path.join(published_dir, "*.tgz"))):
    version = os.path.basename(path)[len("s5n-"):-len(".tgz")]
    charts[version] = annotations(path)
charts[tree_version] = annotations(tree_tgz)

if not charts or not charts.get(tree_version):
    sys.exit("no chart annotations to compute the stone's reach from")
tree_min, _ = charts[tree_version]
if tree_min != "0.9.0":
    sys.exit("the tree chart's min-box is %q, want 0.9.0 so box 0.8.32 cannot install it" % tree_min)
if key(stone) >= key(tree_min):
    sys.exit("the stone box %s meets the tree chart's min-box %s" % (stone, tree_min))

best = None
for version, (min_box, _) in charts.items():
    if key(version) <= key(installed) or key(version) < key(stone):
        continue
    if min_box and key(stone) < key(min_box):
        continue
    if best is None or key(version) > key(best):
        best = version
if best is None:
    sys.exit("no published chart a stone %s meets" % stone)
if key(best) >= key("0.9.0"):
    sys.exit("the stone reaches %s, not below 0.9.0" % best)
print(best)
PY
}

old_box_fetch_published_box() { # old_box_fetch_published_box <version> <dir>
  local version=$1 dir=$2
  mkdir -p "$dir"
  curl -fsSL --retry 3 --max-time 300 -o "${dir}/box-linux-amd64" \
    "${BOX_RELEASES_URL}/box-v${version}/box-linux-amd64" ||
    { echo "could not fetch box-v${version} box-linux-amd64"; return 1; }
  curl -fsSL --retry 3 --max-time 60 -o "${dir}/sha256sums.txt" \
    "${BOX_RELEASES_URL}/box-v${version}/sha256sums.txt" ||
    { echo "could not fetch box-v${version} sha256sums.txt"; return 1; }
  curl -fsSL --retry 3 --max-time 60 -o "${dir}/sha256sums.txt.sig" \
    "${BOX_RELEASES_URL}/box-v${version}/sha256sums.txt.sig" ||
    { echo "could not fetch box-v${version} sha256sums.txt.sig"; return 1; }
  go run ./hack/sign verify "$version" "${dir}/sha256sums.txt" internal/selfupdate/signing.pub ||
    { echo "box-v${version} sha256sums.txt does not verify against the committed key"; return 1; }
  grep -q " box-linux-amd64\$" "${dir}/sha256sums.txt" ||
    { echo "box-v${version}'s sha256sums.txt does not name box-linux-amd64"; return 1; }
  (cd "$dir" && grep " box-linux-amd64\$" sha256sums.txt | sha256sum -c -) ||
    { echo "box-v${version}'s box-linux-amd64 does not match its sha256sums.txt"; return 1; }
  echo "  box-v${version} box-linux-amd64: signature and sha256 verified"
}

# old_box_start_chart_proxy: the box chart-repo view for the install and update.
# The tree chart is unpublished in this run's local registry but the published
# box 0.8.32 stone lists every tag above its installed release and verifies each
# signature against its committed key; an unpublished tree tag would fail that
# verification before it could be skipped by its min-box. Hide only this tree's
# target tag from tags/list, exactly as an unpublished release is absent there,
# and name it explicitly for the tree box's final move. Manifests, blobs and all
# published tags pass through unchanged.
old_box_start_chart_proxy() {
  local port
  port=$(python3 -c 'import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
  OB_CHART_PROXY_PORT=$port
  python3 - "$REGISTRY_PORT" "$port" "$TREE_RELEASE" >"$WORK/chart-proxy.log" 2>&1 <<'PY' &
import http.client
import http.server
import json
import sys

upstream, listen, hidden = int(sys.argv[1]), int(sys.argv[2]), sys.argv[3]

class Proxy(http.server.BaseHTTPRequestHandler):
    protocol_version = "HTTP/1.1"

    def proxy(self):
        length = int(self.headers.get("Content-Length", "0") or "0")
        body = self.rfile.read(length) if length else None
        headers = {k: v for k, v in self.headers.items()
                   if k.lower() not in ("host", "connection", "proxy-connection", "accept-encoding")}
        headers["Accept-Encoding"] = "identity"
        conn = http.client.HTTPConnection("127.0.0.1", upstream, timeout=60)
        try:
            conn.request(self.command, self.path, body=body, headers=headers)
            resp = conn.getresponse()
            data = resp.read()
        finally:
            conn.close()
        path = self.path.split("?", 1)[0].rstrip("/")
        if self.command == "GET" and path == "/v2/charts/s5n/tags/list":
            doc = json.loads(data.decode())
            doc["tags"] = [t for t in doc.get("tags", []) if t != hidden]
            data = json.dumps(doc).encode()
        self.send_response(resp.status, resp.reason)
        for k, v in resp.getheaders():
            if k.lower() in ("transfer-encoding", "connection", "content-length", "content-encoding"):
                continue
            self.send_header(k, v)
        if self.command == "HEAD":
            length = resp.getheader("Content-Length")
            if length is None:
                length = "0"
            self.send_header("Content-Length", length)
        else:
            self.send_header("Content-Length", str(len(data)))
        self.end_headers()
        if self.command != "HEAD":
            self.wfile.write(data)

    do_GET = proxy
    do_HEAD = proxy

    def log_message(self, fmt, *args):
        pass

http.server.ThreadingHTTPServer(("127.0.0.1", listen), Proxy).serve_forever()
PY
  # shellcheck disable=SC2034 # read by hack/e2e-k0s.sh's cleanup
  OB_CHART_PROXY_PID=$!
  BOX_CHART_REPO="oci://127.0.0.1:${OB_CHART_PROXY_PORT}/charts/s5n"
  for i in $(seq 1 100); do
    if curl -fsS -o /dev/null "http://127.0.0.1:${OB_CHART_PROXY_PORT}/v2/" 2>/dev/null; then return 0; fi
    sleep 0.1
  done
  echo "the chart registry proxy never answered on 127.0.0.1:${OB_CHART_PROXY_PORT}"
  return 1
}

old_box_start_box_releases() {
  local port
  mkdir -p "$BOX_RELEASES/releases/download/box-v${OLD_BOX_STONE}"
  port=$(python3 -c 'import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
  BOX_RELEASES_PORT=$port
  python3 - "$BOX_RELEASES" "$BOX_RELEASES_PORT" "$OLD_BOX_STONE" >"$WORK/box-releases.log" 2>&1 <<'PY' &
import http.server, os, sys

root, port, stone = sys.argv[1], int(sys.argv[2]), sys.argv[3]

class Handler(http.server.SimpleHTTPRequestHandler):
    def __init__(self, *args, **kwargs):
        super().__init__(*args, directory=root, **kwargs)

    def do_GET(self):
        if self.path.rstrip("/") == "/releases/latest":
            self.send_response(302)
            self.send_header("Location", "/releases/download/box-v" + stone)
            self.end_headers()
            return
        super().do_GET()

    def log_message(self, fmt, *args):
        print(fmt % args, flush=True)

http.server.ThreadingHTTPServer(("127.0.0.1", port), Handler).serve_forever()
PY
  # shellcheck disable=SC2034 # read by hack/e2e-k0s.sh's cleanup
  BOX_RELEASES_PID=$!
  BOX_RELEASES_URL_LOCAL="http://127.0.0.1:${BOX_RELEASES_PORT}"
  for i in $(seq 1 100); do
    if curl -sS -o /dev/null "${BOX_RELEASES_URL_LOCAL}/releases/latest" 2>/dev/null; then break; fi
    [ "$i" = 100 ] && fatal "the box release page never answered on ${BOX_RELEASES_URL_LOCAL}"
    sleep 0.1
  done
}

old_box_port_forward() { # old_box_port_forward <pod> <container-port>
  local pod=$1 port=$2 i
  OB_PF_PORT=$(python3 -c 'import socket
s = socket.socket(); s.bind(("127.0.0.1", 0)); print(s.getsockname()[1]); s.close()')
  k -n "$NS" port-forward "pod/${pod}" "${OB_PF_PORT}:${port}" >"$WORK/old-box-pf-${pod}.log" 2>&1 &
  OB_PF_PID=$!
  for i in $(seq 1 30); do
    if curl -sS -o /dev/null --max-time 2 "http://127.0.0.1:${OB_PF_PORT}/" 2>/dev/null; then
      return 0
    fi
    sleep 1
  done
  echo "port-forward to ${pod}:${port} never answered"
  sed 's/^/    /' "$WORK/old-box-pf-${pod}.log" 2>/dev/null || true
  return 1
}

old_box_port_forward_stop() {
  if [ -n "$OB_PF_PID" ]; then
    kill "$OB_PF_PID" 2>/dev/null || true
    wait "$OB_PF_PID" 2>/dev/null || true
    OB_PF_PID=""
  fi
}

old_box_helm_chart_version() {
  helm --kubeconfig "$HELM_KUBECONFIG" list -n "$NS" -o json |
    python3 -c 'import json,sys
r = json.load(sys.stdin)
print(r[0]["chart"].split("-", 1)[1] if r else "")' 2>/dev/null || true
}

old_box_helm_revision() {
  helm --kubeconfig "$HELM_KUBECONFIG" list -n "$NS" -o json |
    python3 -c 'import json,sys
r = json.load(sys.stdin)
print(r[0]["revision"] if r else 0)' 2>/dev/null || true
}

old_box_apps_ready() { # old_box_apps_ready <label>
  if ! k -n "$NS" wait --for=condition=Ready pod \
    -l 'app.kubernetes.io/instance=s5n,s5n.io/app' --timeout=420s >"$WORK/old-box-ready-$1.txt" 2>&1; then
    echo "  ${1}: not every app is Ready:"
    sed 's/^/    /' "$WORK/old-box-ready-$1.txt"
    k -n "$NS" get pods
    fail=1
    return 1
  fi
  echo "  ${1}: every app Ready"
}

old_box_wiring_status() {
  k -n "$NS" get cm s5n-wiring -o jsonpath='{.data.status\.json}' 2>/dev/null |
    python3 -c 'import json,sys
try:
    print(json.load(sys.stdin).get("status") or "")
except Exception:
    print("")' 2>/dev/null || true
}

old_box_pin() { # old_box_pin <key>
  printf '%s\n' "$OLD_BOX_PINS" | sed -n "s/^$1=//p"
}

old_box_platform_pins() { # old_box_platform_pins <when> <slug>
  local when=$1 slug=$2 login_image
  if ! helm --kubeconfig "$HELM_KUBECONFIG" list -A -o json >"$WORK/old-box-platform-${slug}.json" \
    2>"$WORK/old-box-platform-${slug}.err"; then
    echo "could not list the platform's releases ${when}:"
    sed 's/^/    /' "$WORK/old-box-platform-${slug}.err"
    fail=1
    return 1
  fi
  python3 - "$WORK/old-box-platform-${slug}.json" "$ENVOY_GATEWAY_VERSION" "$METALLB_CHART_VERSION" \
    "$CERT_MANAGER_VERSION" "$when" <<'PY' || fail=1
import json, sys
path, envoy, metallb, certmanager, when = sys.argv[1:6]
want = {"gateway-helm": envoy, "metallb": metallb, "cert-manager": certmanager}
releases = json.load(open(path))
got = {}
for release in releases:
    chart = release.get("chart", "")
    for name in want:
        if chart.startswith(name + "-"):
            got[name] = chart[len(name) + 1:]
bad = []
for name, pin in want.items():
    if name not in got:
        bad.append("%s: no release, want %s" % (name, pin))
    elif got[name] != pin:
        bad.append("%s: %s, want %s" % (name, got[name], pin))
if bad:
    sys.exit("the platform is not this tree's pin %s:\n  %s" % (when, "\n  ".join(bad)))
print("  platform %s: %s" % (when, ", ".join("%s %s" % (name, want[name]) for name in sorted(want))))
PY
  login_image=$(k -n s5n-system get deploy authelia -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null || true)
  if [ "$login_image" != "$AUTHELIA_IMAGE" ]; then
    echo "the login runs '${login_image}', want this tree's pin ${AUTHELIA_IMAGE} ${when}"
    fail=1
  else
    echo "  login ${when}: ${AUTHELIA_IMAGE}"
  fi
}

old_box_cert_fingerprint() { # old_box_cert_fingerprint <pem>
  openssl x509 -in "$1" -noout -fingerprint -sha256 2>/dev/null | sed 's/^.*=//' || true
}

old_box_same_cert() { # old_box_same_cert <pem-a> <pem-b>
  local a b
  a=$(printf '%s' "$1" | openssl x509 -noout -fingerprint -sha256 2>/dev/null | sed 's/^.*=//' || true)
  b=$(printf '%s' "$2" | openssl x509 -noout -fingerprint -sha256 2>/dev/null | sed 's/^.*=//' || true)
  [ -n "$a" ] && [ "$a" = "$b" ]
}

old_box_cert_curve() { # old_box_cert_curve <pem>
  openssl x509 -in "$1" -noout -text 2>/dev/null |
    awk '/ASN1 OID:/ { print $3; exit } /NIST CURVE:/ { print $3; exit }' || true
}

old_box_root_cert() { # old_box_root_cert <out.pem>
  k -n cert-manager get secret s5n-root-ca -o jsonpath='{.data.tls\.crt}' 2>/dev/null |
    base64 -d >"$1" || true
  grep -q "BEGIN CERTIFICATE" "$1"
}

old_box_host_cert_name() {
  local name
  name="s5n-tls-$(printf '%s' "$DOMAIN" | tr '.' '-')"
  if k -n s5n-gateway get certificate "$name" >/dev/null 2>&1; then
    printf '%s' "$name"
    return 0
  fi
  k -n s5n-gateway get certificates -o json 2>/dev/null | python3 -c 'import json, sys
domain = sys.argv[1]
for c in json.load(sys.stdin).get("items", []):
    if domain in ((c.get("spec") or {}).get("dnsNames") or []):
        print(c["metadata"]["name"])
        break' "$DOMAIN"
}

old_box_host_ca() { # old_box_host_ca <cert name> <ca out>
  k -n s5n-gateway get secret "$1" -o jsonpath='{.data.ca\.crt}' 2>/dev/null |
    base64 -d >"$2" || true
  grep -q "BEGIN CERTIFICATE" "$2"
}

old_box_login() { # old_box_login <label> <root-ca-file>
  local label=$1 root=$2 gw code location body
  local jar="$WORK/old-box-login-${label}.jar" hdrs="$WORK/old-box-login-${label}.hdrs"
  gw=$(k -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}' 2>/dev/null || true)
  [ -n "$gw" ] || { echo "the Gateway has no address for the login ${label}"; fail=1; return 0; }
  rm -f "$jar"
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' --max-time 30 \
    --resolve "${DOMAIN}:443:${gw}" --cacert "$root" "https://${DOMAIN}/sonarr/" 2>/dev/null || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  login ${label}: GET /sonarr/ with no cookie: ${code} -> ${location%%\?*}"
  [ "$code" = 302 ] ||
    { echo "an app path answered ${code} with no session ${label}: the login is not in front of it"; fail=1; return 0; }
  case "$location" in
    "https://${DOMAIN}/auth/"*) : ;;
    *)
      echo "an app path sent the browser to ${location} ${label}, not the portal"
      fail=1
      return 0
      ;;
  esac
  body=$(python3 - "$LOGIN" "$(cat "$WORK/password")" "https://${DOMAIN}/sonarr/" <<'PY'
import json, sys
print(json.dumps({"username": sys.argv[1], "password": sys.argv[2], "targetURL": sys.argv[3]}))
PY
)
  code=$(curl -sS -o "$WORK/old-box-login-${label}.json" -w '%{http_code}' --max-time 30 \
    -b "$jar" -c "$jar" -X POST --resolve "${DOMAIN}:443:${gw}" --cacert "$root" \
    -H 'Content-Type: application/json' --data "$body" \
    "https://${DOMAIN}/auth/api/firstfactor" 2>/dev/null || true)
  echo "  login ${label}: POST /auth/api/firstfactor: ${code}"
  if [ "$code" != 200 ] ||
    ! python3 -c 'import json, sys
sys.exit(0 if json.load(open(sys.argv[1])).get("status") == "OK" else 1)' \
      "$WORK/old-box-login-${label}.json" 2>/dev/null; then
    echo "the portal refused the box's own account ${label}"
    fail=1
    return 0
  fi
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' --max-time 30 -b "$jar" \
    --resolve "${DOMAIN}:443:${gw}" --cacert "$root" "https://${DOMAIN}/sonarr/" 2>/dev/null || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  login ${label}: GET /sonarr/ with that session: ${code} -> ${location%%\?*}"
  case "$code" in
    2??) ;;
    30*)
      case "$location" in
        "https://${DOMAIN}/auth/"*)
          echo "an app path sent the signed-in browser back to the portal ${label}"
          fail=1
          ;;
      esac
      ;;
    *)
      echo "an app path answered ${code} to the session the portal issued ${label}"
      fail=1
      ;;
  esac
}

old_box_sonarr_naming() { # old_box_sonarr_naming <set|check>
  local mode=$1 key code
  key=$(k -n "$NS" get secret s5n-keys -o jsonpath='{.data.sonarr-apikey}' 2>/dev/null | base64 -d || true)
  [ -n "$key" ] || { echo "the release Secret holds no sonarr API key"; fail=1; return 0; }
  old_box_port_forward sonarr-0 8989 || { fail=1; return 0; }
  if [ "$mode" = set ]; then
    code=$(curl -sS -o "$WORK/old-box-naming.json" -w '%{http_code}' --max-time 30 \
      "http://127.0.0.1:${OB_PF_PORT}/sonarr/api/v3/config/naming?apikey=${key}" || true)
    case "$code" in
      2??) ;;
      *)
        echo "sonarr answered ${code:-nothing} to its own API key"
        old_box_port_forward_stop
        fail=1
        return 0
        ;;
    esac
    python3 - "$WORK/old-box-naming.json" "$WORK/old-box-naming-put.json" "$OLD_BOX_NAMING_FORMAT" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
doc["standardEpisodeFormat"] = sys.argv[3]
json.dump(doc, open(sys.argv[2], "w"))
PY
    code=$(curl -sS -o "$WORK/old-box-naming-put.out" -w '%{http_code}' --max-time 30 -X PUT \
      -H 'Content-Type: application/json' --data @"$WORK/old-box-naming-put.json" \
      "http://127.0.0.1:${OB_PF_PORT}/sonarr/api/v3/config/naming?apikey=${key}" || true)
    case "$code" in
      2??) ;;
      *)
        echo "sonarr answered ${code:-nothing} to the naming settings it was sent: $(head -c 300 "$WORK/old-box-naming-put.out" 2>/dev/null)"
        old_box_port_forward_stop
        fail=1
        return 0
        ;;
    esac
  fi
  curl -sS -o "$WORK/old-box-naming.json" --max-time 30 \
    "http://127.0.0.1:${OB_PF_PORT}/sonarr/api/v3/config/naming?apikey=${key}" 2>/dev/null || true
  old_box_port_forward_stop
  local value
  value=$(python3 -c 'import json, sys
try:
    print(json.load(open(sys.argv[1])).get("standardEpisodeFormat", ""))
except Exception:
    print("")' "$WORK/old-box-naming.json" 2>/dev/null || true)
  echo "  sonarr naming (${mode}): standardEpisodeFormat=${value:-unreadable}"
  [ "$value" = "$OLD_BOX_NAMING_FORMAT" ] ||
    { echo "sonarr's standardEpisodeFormat is '${value}', not '${OLD_BOX_NAMING_FORMAT}'"; fail=1; }
}

old_box_qbt_login() { # old_box_qbt_login <jar>
  local jar=$1 password code
  password=$(k -n "$NS" get secret s5n-keys -o jsonpath='{.data.qbittorrent-password}' 2>/dev/null | base64 -d || true)
  [ -n "$password" ] || { echo "the release Secret holds no qBittorrent password"; return 1; }
  code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 30 -c "$jar" \
    --data-urlencode "username=admin" --data-urlencode "password=${password}" \
    "http://127.0.0.1:${OB_PF_PORT}/api/v2/auth/login" 2>/dev/null || true)
  case "$code" in
    2??) return 0 ;;
    *)
      echo "qBittorrent's API answered ${code:-nothing} to its own password"
      return 1
      ;;
  esac
}

old_box_torrent_add() {
  local name=$OLD_BOX_TORRENT jar="$WORK/old-box-qbt-add.jar" code
  mkdir -p "$WORK/old-box-payload"
  printf 's5n old-box e2e: a payload the update has to keep\n' >"$WORK/old-box-payload/${name}"
  python3 hack/make-torrent.py --file "$WORK/old-box-payload/${name}" --name "$name" \
    --announce http://tracker.example.invalid/announce \
    --out "$WORK/old-box-payload/${name}.torrent" --meta "$WORK/old-box-payload/${name}.json" >/dev/null ||
    { echo "could not build the old-box test torrent"; fail=1; return 0; }
  old_box_port_forward qbittorrent-0 8080 || { fail=1; return 0; }
  old_box_qbt_login "$jar" || { old_box_port_forward_stop; fail=1; return 0; }
  code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 60 -b "$jar" \
    -F "torrents=@$WORK/old-box-payload/${name}.torrent" \
    -F "savepath=/data/downloads/movies" -F "category=movies" -F "paused=true" \
    "http://127.0.0.1:${OB_PF_PORT}/api/v2/torrents/add" 2>/dev/null || true)
  old_box_port_forward_stop
  case "$code" in
    2??) echo "  torrent ${name}: added to the movies category" ;;
    *)
      echo "qBittorrent answered ${code:-nothing} when the old-box torrent was added"
      fail=1
      ;;
  esac
}

old_box_restart_qbt() {
  local old_uid new_uid="" i
  old_uid=$(k -n "$NS" get pod qbittorrent-0 -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
  [ -n "$old_uid" ] || { echo "no qbittorrent pod before its restart"; fail=1; return 0; }
  k -n "$NS" delete pod qbittorrent-0 --wait=true --timeout=180s >/dev/null ||
    { echo "could not restart qbittorrent-0"; fail=1; return 0; }
  for i in $(seq 1 90); do
    new_uid=$(k -n "$NS" get pod qbittorrent-0 -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
    [ -n "$new_uid" ] && [ "$new_uid" != "$old_uid" ] && break
    sleep 2
  done
  if [ -z "$new_uid" ] || [ "$new_uid" = "$old_uid" ] ||
    ! k -n "$NS" wait --for=condition=Ready pod/qbittorrent-0 --timeout=300s >/dev/null 2>&1; then
    echo "qbittorrent-0 did not come back Ready after its restart"
    fail=1
    return 0
  fi
  echo "  qbittorrent-0 restarted once (${old_uid} -> ${new_uid})"
}

old_box_torrent_check() { # old_box_torrent_check <when>
  local when=$1 name=$OLD_BOX_TORRENT jar="$WORK/old-box-qbt-read.jar" state="" i
  old_box_port_forward qbittorrent-0 8080 || { fail=1; return 0; }
  old_box_qbt_login "$jar" || { old_box_port_forward_stop; fail=1; return 0; }
  for i in $(seq 1 30); do
    state=$(curl -sS --max-time 30 -b "$jar" "http://127.0.0.1:${OB_PF_PORT}/api/v2/torrents/info" 2>/dev/null |
      OB_NAME="$name" python3 -c 'import json, os, sys
try:
    torrents = json.load(sys.stdin)
except Exception:
    sys.exit(0)
mine = [t for t in torrents if t.get("name") == os.environ["OB_NAME"]]
if len(mine) != 1:
    sys.exit(0)
t = mine[0]
print("%s %s %s" % (t.get("category", ""), t.get("state", ""), t.get("total_size", "")))' || true)
    [ -n "$state" ] && break
    sleep 2
  done
  old_box_port_forward_stop
  echo "  torrent ${when}: ${name}: ${state:-missing} (category state bytes)"
  [ -n "$state" ] || { echo "qBittorrent does not hold ${name} ${when}"; fail=1; return 0; }
  case "$state" in
    "movies "*) ;;
    *) echo "${name} is not in the movies category ${when}: ${state}"; fail=1 ;;
  esac
}

old_box_peers_port() { # old_box_peers_port <when> <want>
  local when=$1 want=$2 port nodeport
  port=$(k -n "$NS" get service qbittorrent-peers \
    -o jsonpath='{.spec.ports[?(@.name=="bt-tcp")].port}' 2>/dev/null || true)
  nodeport=$(k -n "$NS" get service qbittorrent-peers \
    -o jsonpath='{.spec.ports[?(@.name=="bt-tcp")].nodePort}' 2>/dev/null || true)
  echo "  peers Service ${when}: port=${port:-none} nodePort=${nodeport:-none} (want ${want})"
  if [ "$port" != "$want" ] || [ "$nodeport" != "$want" ]; then
    echo "the peers Service is not on ${want} ${when}"
    fail=1
  fi
}

old_box_grant_old_shape() {
  OLD_PEERS_PORT=$(python3 - "$GRANT_FILE" <<'PY'
import sys, yaml
g = yaml.safe_load(open(sys.argv[1])) or {}
bad = []
if "allow" in g:
    bad.append("grant already has allow:")
apps = g.get("apps")
if not isinstance(apps, dict) or not apps:
    bad.append("grant has no apps mapping")
for app in ("qbittorrent", "sonarr", "radarr", "prowlarr"):
    entry = apps.get(app) if isinstance(apps, dict) else None
    if not isinstance(entry, dict) or entry.get("enabled") is not True:
        bad.append("apps.%s.enabled is not true" % app)
port = ""
if isinstance(apps, dict):
    qbit = apps.get("qbittorrent") or {}
    torrent = qbit.get("torrent") if isinstance(qbit, dict) else None
    if isinstance(torrent, dict) and "port" in torrent:
        port = str(torrent["port"])
if bad:
    sys.exit("old grant shape: " + "; ".join(bad))
print(port)
PY
) || { fail=1; return 1; }
  # box-v0.6.0 picks the peer port from the static band (internal/setup/port.go)
  # and records it; a chart that never declared the key keeps its default 31111.
  if [ -n "$OLD_PEERS_PORT" ]; then
    echo "  old grant: apps.<app>.enabled present, no allow:, peer port ${OLD_PEERS_PORT}"
    case "$OLD_PEERS_PORT" in
      3[0-2][0-9][0-9][0-9]) ;;
      *)
        echo "the old grant's recorded peer port '${OLD_PEERS_PORT}' is outside the NodePort range"
        fail=1
        ;;
    esac
  else
    OLD_PEERS_PORT=31111
    echo "  old grant: apps.<app>.enabled present, no allow:, no recorded peer port (chart default 31111)"
  fi
}

old_box_grant_new_shape() {
  python3 - "$GRANT_FILE" "$OLD_PEERS_PORT" <<'PY'
import sys, yaml
g = yaml.safe_load(open(sys.argv[1])) or {}
old_port = sys.argv[2]
bad = []
if "allow" not in g or not g.get("allow"):
    bad.append("grant has no allow:")
apps = g.get("apps")
if isinstance(apps, dict):
    for app, entry in apps.items():
        if isinstance(entry, dict) and "enabled" in entry:
            bad.append("grant still has apps.%s.enabled" % app)
elif apps is not None:
    bad.append("grant apps is not a mapping")
if isinstance(apps, dict):
    qbit = apps.get("qbittorrent") or {}
    torrent = qbit.get("torrent") if isinstance(qbit, dict) else None
    if isinstance(torrent, dict) and "port" in torrent and str(torrent["port"]) != old_port:
        bad.append("grant peer port is %s, want the old %s" % (torrent["port"], old_port))
if bad:
    sys.exit("final grant shape: " + "; ".join(bad))
print("  final grant: allow: %s; no old apps.*.enabled" % g.get("allow"))
PY
}

old_box_values_new_shape() {
  python3 - "$VALUES_FILE" <<'PY'
import sys, yaml
v = yaml.safe_load(open(sys.argv[1])) or {}
apps = v.get("apps") or {}
bad = []
for app in ("qbittorrent", "sonarr", "radarr", "prowlarr"):
    entry = apps.get(app) if isinstance(apps, dict) else None
    if not isinstance(entry, dict) or entry.get("enabled") is not True:
        bad.append("apps.%s.enabled is not true" % app)
if bad:
    sys.exit("final values: " + "; ".join(bad))
print("  final values: apps.<app>.enabled true for the installed apps")
PY
}

old_box_release_state() {
  local rev secrets pods
  rev=$(old_box_helm_revision)
  secrets=$(k -n "$NS" get secret -l owner=helm,name=s5n \
    -o jsonpath='{range .items[*]}{.metadata.name}={.metadata.resourceVersion} {end}' 2>/dev/null || true)
  pods=$(app_pods) || true
  printf 'rev=%s\nsecrets=%s\npods=%s\n' "$rev" "$secrets" "$pods"
}

old_box_find_stone_dirs() {
  find /var/lib/s5n -maxdepth 1 -name 'box-stone-*' 2>/dev/null | sort || true
}

old_box_line() { # old_box_line <file> <fixed string>
  grep -nF -- "$2" "$1" 2>/dev/null | head -1 | cut -d: -f1 || true
}

old_box_line_re() { # old_box_line_re <file> <ERE>
  grep -nE -- "$2" "$1" 2>/dev/null | head -1 | cut -d: -f1 || true
}

old_box_assert_order() { # old_box_assert_order <file> <label> <line:pattern>...
  local file=$1 label=$2 spec pat line last=0
  shift 2
  for spec in "$@"; do
    case "$spec" in
      re:*) pat=${spec#re:}; line=$(old_box_line_re "$file" "$pat") ;;
      *) pat=$spec; line=$(old_box_line "$file" "$pat") ;;
    esac
    if [ -z "$line" ]; then
      echo "  ${label} is missing: ${pat}"
      fail=1
      return 0
    fi
    if [ "$line" -le "$last" ]; then
      echo "  ${label} is out of order at line ${line}: ${pat}"
      fail=1
      return 0
    fi
    last=$line
  done
  echo "  ${label}: the named lines are present in order"
}

old_box_assert_guard() {
  local qbt_pod qbt_ip qbt_port target root_code nobody_code
  grep -q "guard on" "$WORK/old-box-status.txt" ||
    { echo "box status does not report the host guard on after the update"; fail=1; }
  nft list table inet "$GUARD_TABLE" >"$WORK/old-box-nft.txt" 2>&1 || {
    echo "the host guard's table inet ${GUARD_TABLE} is not there after the update"
    fail=1
    return 0
  }
  grep -q "chain output" "$WORK/old-box-nft.txt" ||
    { echo "the host guard's table has no output chain"; fail=1; }
  systemctl is-enabled "$GUARD_UNIT" >/dev/null 2>&1 ||
    { echo "${GUARD_UNIT} is not enabled after the update"; fail=1; }
  grep -qF "ExecStart=${BOX} host-guard load --record ${RECORD_FILE}" "/etc/systemd/system/${GUARD_UNIT}" ||
    { echo "${GUARD_UNIT} does not load the record with the installed box"; fail=1; }
  qbt_pod=$(k -n "$NS" get pod -l app.kubernetes.io/name=qbittorrent -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  qbt_ip=$(k -n "$NS" get pod "$qbt_pod" -o jsonpath='{.status.podIP}' 2>/dev/null || true)
  qbt_port=$(k -n "$NS" get pod "$qbt_pod" -o jsonpath='{.spec.containers[0].ports[?(@.name=="http")].containerPort}' 2>/dev/null || true)
  [ -n "$qbt_pod" ] && [ -n "$qbt_ip" ] && [ -n "$qbt_port" ] ||
    { echo "cannot find the qBittorrent pod's address for the guard probe"; fail=1; return 0; }
  target="${qbt_ip}:${qbt_port}"
  root_code=0
  "$BOX" host-guard probe --address "$target" --timeout 5s || root_code=$?
  echo "  host guard root -> ${target}: exit ${root_code}"
  [ "$root_code" = 0 ] || { echo "root could not reach a pod through the guard"; fail=1; }
  nobody_code=0
  setpriv --reuid=65534 --regid=65534 --clear-groups \
    "$BOX" host-guard probe --address "$target" --timeout 5s || nobody_code=$?
  echo "  host guard uid 65534 -> ${target}: exit ${nobody_code}"
  [ "$nobody_code" = 3 ] || { echo "uid 65534 was not refused by the guard (exit ${nobody_code})"; fail=1; }
}

old_box() {
  local old_root old_leaf old_leaf_ca old_root_fp old_leaf_fp new_root new_leaf new_leaf_ca new_root_fp new_leaf_fp
  local check_before update_started update_code old_box_dir version_dir box_dir
  local cert_name old_status_code job_start job_done job_image

  case "$(uname -m)" in
    x86_64 | amd64) : ;;
    *) fatal "e2e-k0s old-box runs on amd64 only: $(uname -m) has no published old-box proof" ;;
  esac
  echo "  tree release ${TREE_RELEASE}, old box ${UPGRADE_FROM}, stone ${OLD_BOX_STONE}"

  log "the platform pins this tree installs"
  OLD_BOX_PINS=$(go run ./hack/versions)
  ENVOY_GATEWAY_VERSION=$(old_box_pin envoyGateway)
  METALLB_CHART_VERSION=$(old_box_pin metallb)
  CERT_MANAGER_VERSION=$(old_box_pin certManager)
  AUTHELIA_IMAGE=$(old_box_pin authelia)
  [ -n "$ENVOY_GATEWAY_VERSION" ] && [ -n "$METALLB_CHART_VERSION" ] &&
    [ -n "$CERT_MANAGER_VERSION" ] && [ -n "$AUTHELIA_IMAGE" ] ||
    fatal "could not read the tree's platform pins from hack/versions"

  log "the published box and charts: box ${UPGRADE_FROM}, stone box ${OLD_BOX_STONE}"
  go build -o "$OCIMIRROR" ./hack/e2e/ocimirror || fatal "could not build hack/e2e/ocimirror"
  old_box_mirror_published_charts || fatal "could not mirror every published chart into ${CHART_REPO}"
  old_box_start_chart_proxy || fatal "could not start the box chart registry view"
  echo "  box chart repo view ${BOX_CHART_REPO} (hides unpublished ${TREE_RELEASE} from tags/list)"
  if ! [ -f "$WORK/published-charts/s5n-${UPGRADE_FROM}.tgz" ]; then
    fatal "ghcr holds no chart ${UPGRADE_FROM}, the release this scenario installs"
  fi
  REACH=$(old_box_expected_reach "$TREE_RELEASE") ||
    fatal "could not work out the stone's reach from the mirrored chart annotations"
  echo "  the stone ${OLD_BOX_STONE} reaches s5n ${REACH} (expected reach from the mirrored charts)"

  old_box_dir="$WORK/published-box-${UPGRADE_FROM}"
  old_box_fetch_published_box "$UPGRADE_FROM" "$old_box_dir" ||
    fatal "could not fetch and verify box-v${UPGRADE_FROM}"
  install -m 0755 "$old_box_dir/box-linux-amd64" "$BOX" ||
    fatal "could not install box-v${UPGRADE_FROM} at ${BOX}"
  installed=$("$BOX" version)
  [ "$installed" = "$UPGRADE_FROM" ] ||
    fatal "${BOX} reports '${installed}', want ${UPGRADE_FROM}"

  version_dir="$WORK/published-box-${OLD_BOX_STONE}"
  old_box_fetch_published_box "$OLD_BOX_STONE" "$version_dir" ||
    fatal "could not fetch and verify box-v${OLD_BOX_STONE}"
  box_dir="$BOX_RELEASES/releases/download/box-v${OLD_BOX_STONE}"
  mkdir -p "$box_dir"
  cp "$version_dir/box-linux-amd64" "$box_dir/box-linux-amd64" ||
    fatal "could not stage box-v${OLD_BOX_STONE} on the run box release page"
  cp "$version_dir/sha256sums.txt" "$box_dir/sha256sums.txt" ||
    fatal "could not stage box-v${OLD_BOX_STONE} sha256sums.txt"
  (cd "$SIGN_DIR" && BOX_SIGNING_KEY=$(cat "$SIGN_DIR/box-signing.key") \
    "$SIGN_DIR/sign" sign "$OLD_BOX_STONE" "$box_dir/sha256sums.txt" >/dev/null) ||
    fatal "could not sign the run box release page's sha256sums.txt with the run key"
  old_box_start_box_releases

  # ---- the old install ------------------------------------------------------
  log "box bootstrap: published box ${UPGRADE_FROM} installs k0s, the platform and ${OLD_BOX_APPS}"
  printf 'tls:\n  issuer: selfsigned\n' >"$VALUES_FILE"
  foreign_cni=""
  for candidate in /etc/cni/net.d/*; do
    [ -f "$candidate" ] || continue
    case "${candidate##*/}" in
      10-kuberouter.conflist) : ;;
      *) foreign_cni="$candidate" ;;
    esac
  done
  if [ -n "$foreign_cni" ]; then
    echo "  moving ${foreign_cni} aside so k0s's CNI owns the first config"
    mkdir -p "$WORK/cni-aside"
    mv "$foreign_cni" "$WORK/cni-aside/" || fatal "could not move ${foreign_cni} aside"
  fi
  # The long-lived box was installed before the AppArmor runtime bridge: withhold
  # the unprivileged-unconfined restriction during its first k0s start (the same
  # switch the k0s existing-box leg uses), then restore it before the tree box
  # update installs the bridge and restarts k0s under the s5n-runtime profile.
  [ -r "$RESTRICTION_FILE" ] ||
    fatal "the runner has no ${RESTRICTION_FILE}: the old-box AppArmor check needs it"
  RESTRICTION_SAVED=$(tr -d '[:space:]' < "$RESTRICTION_FILE")
  [ "$RESTRICTION_SAVED" = 1 ] ||
    fatal "the AppArmor unprivileged-unconfined restriction is '${RESTRICTION_SAVED}', want 1: the runner image changed"
  printf '0\n' > "$RESTRICTION_FILE" ||
    fatal "cannot withhold the AppArmor restriction for the old-box install"
  old_bootstrap_code=0
  timeout --kill-after=30 600 "$BOX" bootstrap --yes \
    --chart-repo "$BOX_CHART_REPO" --chart-version "$UPGRADE_FROM" \
    --domain "$DOMAIN" --namespace "$NS" \
    --data-path "$DATA_PATH" --config-path "$CONFIG_PATH" \
    --apps "$OLD_BOX_APPS" --puid 1000 --pgid 1000 \
    --login "$LOGIN" --password-file "$WORK/password" \
    >"$WORK/old-box-bootstrap.txt" 2>&1 || old_bootstrap_code=$?
  cat "$WORK/old-box-bootstrap.txt"
  if [ "$old_bootstrap_code" != 0 ]; then
    echo "box ${UPGRADE_FROM} bootstrap exited ${old_bootstrap_code}"
    fail=1
    return 0
  fi
  installed=$("$BOX" version)
  [ "$installed" = "$UPGRADE_FROM" ] ||
    { echo "${BOX} reports '${installed}' after the old bootstrap, want ${UPGRADE_FROM}"; fail=1; return 0; }
  chart=$(old_box_helm_chart_version || true)
  [ "$chart" = "$UPGRADE_FROM" ] ||
    { echo "the old install is on chart '${chart}', want ${UPGRADE_FROM}"; fail=1; return 0; }
  old_box_apps_ready installed || return 0
  wiring_status=$(old_box_wiring_status)
  [ "$wiring_status" = ok ] ||
    { echo "the old install's wiring receipt says '${wiring_status}', want ok"; fail=1; return 0; }
  old_status_code=0
  "$BOX" status >"$WORK/old-box-status-before.txt" 2>&1 || old_status_code=$?
  cat "$WORK/old-box-status-before.txt"
  [ "$old_status_code" = 0 ] ||
    { echo "box ${UPGRADE_FROM} status exited ${old_status_code}"; fail=1; return 0; }
  echo "  old install: box ${installed}, chart ${chart}, every app Ready, wiring ok"

  # ---- the state the update has to keep ------------------------------------
  log "old state: grant shape, peers port, Sonarr naming, a torrent, the login and TLS"
  old_box_grant_old_shape || { fail=1; return 0; }
  old_box_peers_port before "$OLD_PEERS_PORT" || { fail=1; return 0; }
  old_box_sonarr_naming set
  old_box_torrent_add
  old_box_restart_qbt
  old_box_torrent_check "before the update"
  [ "$fail" = 0 ] || return 0

  old_root="$WORK/old-box-root.pem"
  old_leaf="$WORK/old-box-leaf.pem"
  old_leaf_ca="$WORK/old-box-leaf-ca.pem"
  old_box_root_cert "$old_root" ||
    { echo "the old box wrote no cert-manager/s5n-root-ca certificate"; fail=1; return 0; }
  old_root_fp=$(old_box_cert_fingerprint "$old_root")
  curve=$(old_box_cert_curve "$old_root")
  echo "  old root: curve ${curve:-unreadable} fingerprint ${old_root_fp}"
  case "$curve" in
    prime256v1 | secp256r1 | P-256) ;;
    *)
      echo "the old root's curve is '${curve}', want P-256"
      fail=1
      ;;
  esac
  cert_name=$(old_box_host_cert_name)
  [ -n "$cert_name" ] ||
    { echo "no host Certificate for ${DOMAIN} in s5n-gateway after the old install"; fail=1; return 0; }
  k -n s5n-gateway get secret "$cert_name" -o jsonpath='{.data.tls\.crt}' 2>/dev/null |
    base64 -d >"$old_leaf" || true
  grep -q "BEGIN CERTIFICATE" "$old_leaf" ||
    { echo "the old host Certificate Secret ${cert_name} has no tls.crt"; fail=1; return 0; }
  old_leaf_fp=$(old_box_cert_fingerprint "$old_leaf")
  if old_box_host_ca "$cert_name" "$old_leaf_ca"; then
    old_leaf_ca_fp=$(old_box_cert_fingerprint "$old_leaf_ca")
    if [ "$old_leaf_ca_fp" = "$old_root_fp" ]; then
      echo "  old host leaf ${old_leaf_fp}: chains to the P-256 root"
    elif [ "$old_leaf_ca_fp" = "$old_leaf_fp" ]; then
      echo "  old host leaf ${old_leaf_fp}: bare self-signed issuer"
    else
      echo "the old host leaf's ca.crt matches neither the old root nor the leaf"
      fail=1
    fi
    if k -n "$NS" get configmap s5n-host-ca >/dev/null 2>&1; then
      k -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' 2>/dev/null >"$WORK/old-box-host-ca.pem" || true
      if ! old_box_same_cert "$(cat "$WORK/old-box-host-ca.pem")" "$(cat "$old_leaf_ca")"; then
        echo "the old s5n-host-ca ConfigMap does not carry the old leaf's CA"
        fail=1
      fi
    fi
  else
    old_leaf_ca_fp=""
    echo "  old host leaf ${old_leaf_fp}: no ca.crt (bare self-signed)"
  fi
  issuer_shape=$(k get clusterissuer s5n-selfsigned -o jsonpath='{.spec.ca.secretName}/{.spec.selfSigned}' 2>/dev/null || true)
  echo "  old s5n-selfsigned: ${issuer_shape}"
  old_box_login before "$old_root"
  [ "$fail" = 0 ] || return 0
  printf '%s\n' "$RESTRICTION_SAVED" > "$RESTRICTION_FILE" ||
    fatal "could not restore the AppArmor restriction before the update"
  RESTRICTION_SAVED=""
  echo "  restored the AppArmor unprivileged-unconfined restriction before the tree box update"

  # ---- the tree's box, --check, then the real update -----------------------
  log "installing tree box ${CHART_VERSION} at ${BOX}"
  install -m 0755 "$WORK/box" "$BOX" || { echo "could not install the tree box at ${BOX}"; fail=1; return 0; }
  installed=$("$BOX" version)
  [ "$installed" = "$CHART_VERSION" ] ||
    { echo "${BOX} reports '${installed}', want this tree's ${CHART_VERSION}"; fail=1; return 0; }
  if grep -q '^dashboard:' "$VALUES_FILE"; then
    echo "the old values file already names the dashboard: the default would prove nothing"; fail=1; return 0
  fi
  cat >>"$VALUES_FILE" <<EOF

wiring:
  image:
    tag: ${IMAGE_TAG}
EOF

  log "tree box update --check: the stone ${OLD_BOX_STONE} and the reach ${REACH}, nothing written"
  check_before=$(old_box_release_state)
  values_before=$(sha256sum "$VALUES_FILE" | awk '{print $1}')
  grant_before=$(sha256sum "$GRANT_FILE" | awk '{print $1}')
  check_code=0
  timeout --kill-after=30 180 "$BOX" update --check \
    --chart-repo "$BOX_CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --chart-version "$TREE_RELEASE" \
    --box-releases "$BOX_RELEASES_URL_LOCAL" >"$WORK/old-box-check.txt" 2>&1 || check_code=$?
  cat "$WORK/old-box-check.txt"
  [ "$check_code" = 0 ] || { echo "box update --check exited ${check_code}"; fail=1; return 0; }
  grep -qF "release ${UPGRADE_FROM} is below the install floor 0.8.32" "$WORK/old-box-check.txt" ||
    { echo "update --check did not print the floor line"; fail=1; }
  grep -qF "updating to ${REACH} with box ${OLD_BOX_STONE}" "$WORK/old-box-check.txt" ||
    { echo "update --check did not print the stone and reach line"; fail=1; }
  if grep -qF "updated to ${REACH} with box ${OLD_BOX_STONE}" "$WORK/old-box-check.txt"; then
    echo "update --check ran the stone"; fail=1
  fi
  case "$REACH" in
    "" | 0.9.0)
      echo "the computed stone reach is '${REACH}', want below 0.9.0"; fail=1 ;;
  esac
  check_after=$(old_box_release_state)
  [ "$check_before" = "$check_after" ] ||
    { echo "box update --check moved the release or its pods:"; diff <(printf '%s\n' "$check_before") <(printf '%s\n' "$check_after") | sed 's/^/    /' || true; fail=1; }
  [ "$(old_box_helm_chart_version)" = "$UPGRADE_FROM" ] ||
    { echo "box update --check moved the chart off ${UPGRADE_FROM}"; fail=1; }
  [ "$(sha256sum "$VALUES_FILE" | awk '{print $1}')" = "$values_before" ] ||
    { echo "box update --check wrote the values file"; fail=1; }
  [ "$(sha256sum "$GRANT_FILE" | awk '{print $1}')" = "$grant_before" ] ||
    { echo "box update --check wrote the grant file"; fail=1; }
  [ -z "$(old_box_find_stone_dirs)" ] ||
    { echo "box update --check left a stone directory: $(old_box_find_stone_dirs)"; fail=1; }
  [ "$fail" = 0 ] || return 0

  log "tree box update --yes: ${UPGRADE_FROM} -> box ${OLD_BOX_STONE} -> ${REACH} -> ${TREE_RELEASE}"
  update_started=$(date -u +%Y-%m-%dT%H:%M:%SZ)
  update_code=0
  timeout --kill-after=30 900 "$BOX" update --yes \
    --chart-repo "$BOX_CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --chart-version "$TREE_RELEASE" \
    --box-releases "$BOX_RELEASES_URL_LOCAL" >"$WORK/old-box-update.txt" 2>&1 || update_code=$?
  cat "$WORK/old-box-update.txt"
  [ "$update_code" = 0 ] || { echo "tree box update --yes exited ${update_code}"; fail=1; return 0; }
  old_box_assert_order "$WORK/old-box-update.txt" "update output" \
    "release ${UPGRADE_FROM} is below the install floor 0.8.32" \
    "updating to ${REACH} with box ${OLD_BOX_STONE}" \
    "s5n ${UPGRADE_FROM} → ${REACH} · 1 step" \
    "updated to ${REACH} with box ${OLD_BOX_STONE}" \
    "s5n ${REACH} → ${TREE_RELEASE} · 1 step" \
    "re:^✓ ${REACH} → ${TREE_RELEASE}  "
  if grep -qF "s5n ${UPGRADE_FROM} → ${TREE_RELEASE}" "$WORK/old-box-update.txt"; then
    echo "the tree box moved ${UPGRADE_FROM} straight to ${TREE_RELEASE}, skipping the stone"
    fail=1
  fi
  [ "$fail" = 0 ] || return 0

  # ---- the final state ------------------------------------------------------
  log "after the update: chart, box, platform pins, wiring and the node"
  chart=$(old_box_helm_chart_version)
  [ "$chart" = "$TREE_RELEASE" ] ||
    { echo "the final chart is '${chart}', want the tree's ${TREE_RELEASE}"; fail=1; }
  installed=$("$BOX" version)
  [ "$installed" = "$CHART_VERSION" ] ||
    { echo "installed box reports '${installed}', want the tree's ${CHART_VERSION}"; fail=1; }
  old_box_platform_pins "after the update" updated
  old_box_apps_ready updated || return 0
  wiring_status=$(old_box_wiring_status)
  [ "$wiring_status" = ok ] ||
    { echo "the final wiring receipt says '${wiring_status}', want ok"; fail=1; }
  job_start=$(k -n "$NS" get job s5n-wiring -o jsonpath='{.status.startTime}' 2>/dev/null || true)
  job_done=$(k -n "$NS" get job s5n-wiring -o jsonpath='{.status.completionTime}' 2>/dev/null || true)
  job_image=$(k -n "$NS" get job s5n-wiring -o jsonpath='{.spec.template.spec.containers[0].image}' 2>/dev/null || true)
  if [ -z "$job_start" ] || [ -z "$job_done" ]; then
    echo "the final step left no completed wiring Job (start '${job_start}', completion '${job_done}')"
    fail=1
  fi
  python3 - "$job_start" "$job_done" "$update_started" <<'PY' || fail=1
import sys
from datetime import datetime
job_start, job_done, step = sys.argv[1:4]
def parse(s):
    return datetime.fromisoformat(s.replace("Z", "+00:00"))
if parse(job_start) < parse(step):
    sys.exit("the wiring Job started %s, before this update began at %s: it is the old install's run" % (job_start, step))
print("  final wiring Job %s -> %s" % (job_start, job_done))
PY
  [ "$job_image" = "$WIRING_IMAGE" ] ||
    { echo "the final wiring Job runs '${job_image}', want this tree's ${WIRING_IMAGE}"; fail=1; }
  kubelet=$(kubelet_version)
  echo "  node kubelet ${kubelet:-unreadable} (tree pin ${CUR_K0S})"
  case "$kubelet" in
    *"+k0s"*) ;;
    *) echo "the node is not a k0s node after the update"; fail=1 ;;
  esac
  case "$kubelet" in
    "${CUR_K0S%%+*}"*) ;;
    *) echo "the node runs ${kubelet}, not the tree's pin ${CUR_K0S}"; fail=1 ;;
  esac

  log "final state: state, grant, values, TLS, login and the guard"
  old_box_grant_new_shape || fail=1
  old_box_values_new_shape || fail=1
  old_box_peers_port after "$OLD_PEERS_PORT" || fail=1
  old_box_sonarr_naming check
  old_box_torrent_check "after the update"

  new_root="$WORK/old-box-new-root.pem"
  new_leaf="$WORK/old-box-new-leaf.pem"
  new_leaf_ca="$WORK/old-box-new-leaf-ca.pem"
  old_box_root_cert "$new_root" ||
    { echo "the final box wrote no cert-manager/s5n-root-ca certificate"; fail=1; return 0; }
  new_root_fp=$(old_box_cert_fingerprint "$new_root")
  curve=$(old_box_cert_curve "$new_root")
  echo "  final root: curve ${curve:-unreadable} fingerprint ${new_root_fp}"
  case "$curve" in
    secp384r1 | P-384) ;;
    *)
      echo "the final root's curve is '${curve}', want P-384"
      fail=1
      ;;
  esac
  [ "$new_root_fp" != "$old_root_fp" ] ||
    { echo "the final root is still the old P-256 root"; fail=1; }
  cert_name=$(old_box_host_cert_name)
  [ -n "$cert_name" ] ||
    { echo "no host Certificate for ${DOMAIN} after the update"; fail=1; return 0; }
  k -n s5n-gateway get secret "$cert_name" -o jsonpath='{.data.tls\.crt}' 2>/dev/null |
    base64 -d >"$new_leaf" || true
  grep -q "BEGIN CERTIFICATE" "$new_leaf" ||
    { echo "the final host Certificate Secret ${cert_name} has no tls.crt"; fail=1; return 0; }
  new_leaf_fp=$(old_box_cert_fingerprint "$new_leaf")
  [ "$new_leaf_fp" != "$old_leaf_fp" ] ||
    { echo "the host leaf was not re-issued after the update"; fail=1; }
  old_box_host_ca "$cert_name" "$new_leaf_ca" ||
    { echo "the final host Secret ${cert_name} has no ca.crt"; fail=1; return 0; }
  new_leaf_ca_fp=$(old_box_cert_fingerprint "$new_leaf_ca")
  [ "$new_leaf_ca_fp" = "$new_root_fp" ] ||
    { echo "the final host leaf's ca.crt is not the final P-384 root"; fail=1; }
  [ "$new_leaf_ca_fp" != "$new_leaf_fp" ] ||
    { echo "the final host leaf is still a bare self-signed certificate"; fail=1; }
  openssl verify -CAfile "$new_root" "$new_leaf" >/dev/null 2>&1 ||
    { echo "the final host leaf does not verify against the final root"; fail=1; }
  echo "  final host leaf ${new_leaf_fp}: chains to the P-384 root"
  k -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' 2>/dev/null >"$WORK/old-box-host-ca-final.pem"
  grep -q "BEGIN CERTIFICATE" "$WORK/old-box-host-ca-final.pem" ||
    { echo "the final seedbox namespace has no s5n-host-ca ConfigMap"; fail=1; }
  old_box_same_cert "$(cat "$WORK/old-box-host-ca-final.pem")" "$(cat "$new_root")" ||
    { echo "s5n-host-ca does not match the final root"; fail=1; }
  issuer_shape=$(k get clusterissuer s5n-selfsigned -o jsonpath='{.spec.ca.secretName}/{.spec.selfSigned}' 2>/dev/null || true)
  echo "  final s5n-selfsigned: ${issuer_shape}"
  [ "$issuer_shape" = "s5n-root-ca/" ] ||
    { echo "s5n-selfsigned is not a CA issuer over s5n-root-ca"; fail=1; }

  old_box_login after "$new_root"

  old_status_code=0
  "$BOX" status >"$WORK/old-box-status.txt" 2>&1 || old_status_code=$?
  cat "$WORK/old-box-status.txt"
  [ "$old_status_code" = 0 ] ||
    { echo "final box status exited ${old_status_code}"; fail=1; }
  grep -qF "s5n ${TREE_RELEASE}" "$WORK/old-box-status.txt" ||
    { echo "box status does not report release ${TREE_RELEASE}"; fail=1; }
  IFS=, read -r -a app_list <<<"$OLD_BOX_APPS"
  for app in "${app_list[@]}"; do
    grep -Eq "${app} +.*ready" "$WORK/old-box-status.txt" ||
      { echo "box status has no ready row for ${app}"; fail=1; }
  done
  old_box_assert_guard || fail=1

  [ -z "$(old_box_find_stone_dirs)" ] ||
    { echo "the update left a stone directory under /var/lib/s5n: $(old_box_find_stone_dirs)"; fail=1; }
  echo "  old-box leg complete"
}
