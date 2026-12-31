#!/usr/bin/env bash
# Static chart validation: helm lint, then kubeconform for every values file in
# charts/s5n/ci/ against one Kubernetes version. A render that produces nothing is a
# failure, not a pass.
# Usage: hack/validate-chart.sh [kubernetes-version]   (default 1.37.0)
set -euo pipefail
KUBE=${1:-1.37.0}
CRDS='https://raw.githubusercontent.com/datreeio/CRDs-catalog/main/{{.Group}}/{{.ResourceKind}}_{{.ResourceAPIVersion}}.json'
SCHEMAS=${XDG_CACHE_HOME:-$HOME/.cache}/s5n-schemas
# A schema that didn't download is retried with a pause; an invalid object fails at once.
CONFORM_TRIES=${S5N_CONFORM_TRIES:-5}
CONFORM_PAUSE=${S5N_CONFORM_PAUSE:-10}
conform() { # conform <render-file>: kubeconform's summary; failure output always printed
  local out try
  for try in $(seq 1 "$CONFORM_TRIES"); do
    if out=$(kubeconform -strict -summary -kubernetes-version "$KUBE" -cache "$SCHEMAS" \
      -schema-location default -schema-location "$CRDS" - <"$1" 2>&1); then
      printf '%s\n' "$out"
      return 0
    fi
    # Only a schema download is tried again, and never beside an invalid object; on
    # failure the whole output goes to stderr so a caller's capture cannot hide it.
    if grep -qF ' is invalid:' <<<"$out" ||
      ! grep -qF 'failed downloading schema' <<<"$out"; then
      printf '%s\n' "$out" >&2
      return 1
    fi
    [ "$try" = "$CONFORM_TRIES" ] ||
      { echo "a schema did not download, trying again in $((try * CONFORM_PAUSE))s" >&2; sleep "$((try * CONFORM_PAUSE))"; }
  done
  printf '%s\n' "$out" >&2
  return 1
}

# Sourced by the release rehearsal's kubeconform retry cases: it defines conform only.
if [ "${BASH_SOURCE[0]}" != "$0" ]; then return 0; fi
cd "$(dirname "$0")/.."
mkdir -p "$SCHEMAS"

helm lint charts/s5n --set auth.edge=true --set gateway.host=box.example.com \
  --set apps.qbittorrent.torrent.port=30080

# auth.edge is the operator's statement that a login sits in front of the release. Both a
# missing key and a false one must fail naming the key and the fix: an open admin stack
# must never be the result of forgetting a value.
auth_message='auth.edge: set it to true to say a login is in front of this release; the chart ships no login, so false is refused too (box sets it)'
for mode in missing false; do
  err=$(mktemp)
  args=()
  [ "$mode" = false ] && args=(--set auth.edge=false)
  if helm template t charts/s5n -n seedbox --set apps.qbittorrent.torrent.port=30080 "${args[@]}" >/dev/null 2>"$err"; then
    echo "auth.edge $mode: rendered; the chart must refuse a release with no login in front"
    rm -f "$err"; exit 1
  fi
  if ! grep -qF "$auth_message" "$err"; then
    echo "auth.edge $mode: failed without the refusal message:"
    cat "$err"
    rm -f "$err"; exit 1
  fi
  rm -f "$err"
  echo "== auth.edge $mode: refused"
done

# The chart ships no peer port: a fixed one in the upper band is a port the API server can
# hand to another Service first, and the peers Service is then refused for the rest of the
# install. box records one; a helm install must set it.
port_message='apps.qbittorrent.torrent.port: set the peer port peers reach this box on'
err=$(mktemp)
if helm template t charts/s5n -n seedbox --set auth.edge=true \
     --set gateway.host=box.example.com >/dev/null 2>"$err"; then
  echo "the peer port missing: rendered; a box whose peers Service has no port cannot install"
  rm -f "$err"; exit 1
fi
if ! grep -qF "$port_message" "$err"; then
  echo "the peer port missing: failed without the refusal message:"
  cat "$err"
  rm -f "$err"; exit 1
fi
rm -f "$err"
echo "== wiring.image.tag: refused from another release line, taken from this one or a local build"
app_version=$(sed -n 's/^appVersion: "\(.*\)"$/\1/p' charts/s5n/Chart.yaml)
wiring_tag() { # wiring_tag <tag>: the wiring Job's image, or the render's error
  helm template t charts/s5n -n seedbox --set apps.qbittorrent.torrent.port=30080 --set auth.edge=true \
    --set gateway.host=box.example.com --set-string wiring.image.tag="$1" 2>&1
}
for tag in 0.6.3 v0.6.3 0.6.3-rc.1 99.0.0 "${app_version%%.*}.1${app_version#*.}"; do
  if out=$(wiring_tag "$tag"); then echo "wiring.image.tag $tag rendered"; exit 1; fi
  grep -qF "wiring.image.tag: s5n $tag can't run with chart" <<<"$out" ||
    { echo "wiring.image.tag $tag was refused without naming itself:"; echo "$out"; exit 1; }
done
for tag in "$app_version" "${app_version%.*}.99" "${app_version%.*}.99-rc.1" dev e2e-1a2b3c; do
  out=$(wiring_tag "$tag") || { echo "wiring.image.tag $tag was refused: $out"; exit 1; }
  grep -qF "ghcr.io/swizzin/s5n:$tag" <<<"$out" || { echo "wiring.image.tag $tag is not in the render"; exit 1; }
done

echo "== peer port missing: refused, naming the key and the band box picks from"

# Plex must never trust a network range by default: the Gateway's proxy dials from the pod
# CIDR, so a PLEX_NO_AUTH_NETWORKS covering it makes the internet look local -- an
# unauthenticated admin. The default render must not carry the env var at all.
if helm template t charts/s5n -n seedbox --set auth.edge=true --set gateway.host=box.example.com \
     --set apps.qbittorrent.torrent.port=30080 | grep -c 'PLEX_NO_AUTH_NETWORKS' >/dev/null; then
  echo "default render sets PLEX_NO_AUTH_NETWORKS: Plex would trust the pod network"
  exit 1
fi
echo "== default render: no PLEX_NO_AUTH_NETWORKS"

# A host that enforces AppArmor confines every pod at the runtime's default profile, so
# the chart names it there; a kubelet on a host without AppArmor refuses a pod that names
# one, so it is never a default.
all_apps() { # all_apps [helm argument]...: the whole catalog as a render
  helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
    --set gateway.host=box.example.com "$@"
}
plain=$(all_apps)
pods=$(grep -c '^  template:$' <<<"$plain" || true)
[ "$pods" -gt 10 ] || { echo "the all-apps render carries ${pods} pod templates: nothing was counted"; exit 1; }
grep -q '^ *appArmorProfile:' <<<"$plain" &&
  { echo "the default render names an AppArmor profile: a kubelet on a host without AppArmor refuses such a pod"; exit 1; }
confined=$(all_apps --set global.appArmor=true | grep -c '^ *appArmorProfile:' || true)
[ "$confined" = "$pods" ] ||
  { echo "global.appArmor=true names the runtime's profile in ${confined} of ${pods} pod templates"; exit 1; }
# The field is the API server's, not the chart's: a render that names it must still be a
# Pod every version this chart supports accepts.
on=$(mktemp)
all_apps --set global.appArmor=true --set 'networkPolicy.apiServerCIDRs[0]=10.0.0.1/32' >"$on"
if ! summary=$(conform "$on"); then
  echo "the AppArmor render is not valid on ${KUBE}:"
  rm -f "$on"
  exit 1
fi
rm -f "$on"
echo "== AppArmor: named on every pod only when the host's answer is true, never by default, and valid on ${KUBE}"

# A chart bump restarts only the pods that run the version-tagged s5n image: the wiring Job
# and dashboard Deployment. App pods' init containers and rpc-filter run the content-tagged
# s5n-prep image, so a version and appVersion bump leaves every app pod template identical.
# Secrets are re-minted by a render with no cluster (`lookup` answers nothing).
pods_of() { # pods_of <render> <all|apps>: pod templates, Secrets left out; apps drops the two that may roll
  awk -v mode="$2" '
    /^---$/ { kind = ""; name = ""; want = 0; meta = 0; next }
    /^kind: / { kind = $2 }
    /^metadata:$/ { meta = 1; next }
    meta && /^  name: / { name = $2; meta = 0; next }
    meta && !/^  / { meta = 0 }
    /^  template:$/ && kind != "Secret" {
      keep = 1
      if (mode == "apps" && ((kind == "Job" && name == "t-wiring") ||
                             (kind == "Deployment" && name == "t-dashboard-api"))) keep = 0
      if (keep) { want = 1; print } else { want = 0 }
      next
    }
    want { if ($0 ~ /^ ? ?[^ ]/) { want = 0; next } print }
  ' "$1"
}
pod_template_of() { # pod_template_of <render> <kind> <name>: one pod's template block
  awk -v want_kind="$2" -v want_name="$3" '
    /^---$/ { kind = ""; name = ""; want = 0; meta = 0 }
    /^kind: / { kind = $2 }
    /^metadata:$/ { meta = 1; next }
    meta && /^  name: / { name = $2; meta = 0; next }
    meta && !/^  / { meta = 0 }
    /^  template:$/ && kind == want_kind && name == want_name { want = 1; print; next }
    want { if ($0 ~ /^ ? ?[^ ]/) { want = 0; next } print }
  ' "$1"
}
tmp=$(mktemp -d)
cp -a charts/s5n "$tmp/chart"
sed -i -e 's/^version: .*/version: 999.999.999/' \
       -e 's/^appVersion: .*/appVersion: "999.999.999"/' "$tmp/chart/Chart.yaml"
helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
  --set gateway.host=box.example.com >"$tmp/now.yaml"
helm template t "$tmp/chart" -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
  --set gateway.host=box.example.com >"$tmp/bumped.yaml"
pods_of "$tmp/now.yaml" apps >"$tmp/now.pods"
pods_of "$tmp/bumped.yaml" apps >"$tmp/bumped.pods"
if [ "$(grep -c '^  template:$' "$tmp/now.pods")" -lt 10 ]; then
  echo "the version-bump render carries no app pod templates: nothing was compared"
  rm -rf "$tmp"; exit 1
fi
if ! diff "$tmp/now.pods" "$tmp/bumped.pods" >"$tmp/pods.diff"; then
  changed=$(grep -c '^[<>]' "$tmp/pods.diff" || true)
  echo "a chart version and appVersion bump changes ${changed} lines of an app pod template, other than the wiring Job and the dashboard Deployment: every app would restart, not only the ones it changed"
  rm -rf "$tmp"; exit 1
fi
for pair in "Job:t-wiring" "Deployment:t-dashboard-api"; do
  kind=${pair%%:*}; name=${pair#*:}
  [ -n "$(pod_template_of "$tmp/now.yaml" "$kind" "$name")" ] ||
    { echo "the render has no ${kind} ${name} pod template: the exception names a pod that is not there"; rm -rf "$tmp"; exit 1; }
done
rm -rf "$tmp"
echo "== a chart version and appVersion bump: every app pod template is byte-identical, only the wiring Job and the dashboard Deployment roll"

# A client path is exempt from the login (catalog.yaml's clientPaths), so the route must
# remove every header the login forwards on it: on a bypassed path the login adds none,
# and without the removal a client's own Remote-User reaches an app that trusts it.
# A portal path stays behind the login under a client path (catalog.yaml's portalPaths),
# so its route must not remove any forwarding header: the portal authenticates the
# request and the app reads the person it admitted.
all_render=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
  --set gateway.host=box.example.com)
client_rule() { # client_rule <app> <path>: one route rule, up to its backend
  # awk stops reading at its rule, so the render is not piped: SIGPIPE would end the writer with 141.
  awk -v app="$app" -v want="value: $2" '
    /^---$/ { buf = ""; kind = ""; name = "" }
    { buf = buf $0 "\n" }
    /^kind: / { kind = $2 }
    /^  name: / && kind == "HTTPRoute" { name = $2 }
    { line = $0; sub(/^[ \t]+/, "", line); sub(/[ \t]+$/, "", line) }
    !on && name == app && line == want { on = 1; out = buf; next }
    on { out = out $0 "\n"; if (/backendRefs:/) { print out; exit } }
  ' <<<"$all_render"
}
for pair in navidrome:/navidrome/rest calibre-web:/calibre-web/opds \
            jfa-go:/jfa-go/invite jfa-go:/jfa-go/user/invite jfa-go:/jfa-go/lang/form \
            jfa-go:/jfa-go/css jfa-go:/jfa-go/fonts \
            qui:/qui/api qui:/qui/proxy autobrr:/autobrr/api \
            tautulli:/tautulli/api bazarr:/bazarr/api bazarr-4k:/bazarr-4k/api sabnzbd:/sabnzbd/api \
            jackett:/jackett/api jackett:/jackett/dl nzbhydra2:/nzbhydra2/api \
            nzbhydra2:/nzbhydra2/torznab/api nzbhydra2:/nzbhydra2/getnzb/api \
            nzbhydra2:/nzbhydra2/gettorrent/api nzbhydra2:/nzbhydra2/externalapi \
            syncthing:/syncthing/rest; do
  app=${pair%%:*}
  rule=$(client_rule "$app" "${pair#*:}")
  case "$rule" in
    *"value: ${pair#*:}"*) : ;;
    *) echo "no HTTPRoute rule serves ${pair#*:}: a client app reaches the portal, not the app"; exit 1 ;;
  esac
  grep -q -- '- type: RequestHeaderModifier' <<<"$rule" ||
    { echo "${pair#*:} has no RequestHeaderModifier: a client's Remote-User would reach the app"; exit 1; }
  for header in remote-user remote-groups remote-email remote-name; do
    grep -q -- "- ${header}" <<<"$rule" ||
      { echo "${pair#*:} does not remove ${header}"; exit 1; }
  done
done
# Syncthing's route strips its prefix. Its client path must reach the app as /rest: a rewrite
# to / would serve the GUI, and the cookie it sets, without the login.
for path in /rest /rest/debug; do
  grep -q "replacePrefixMatch: ${path}\$" <<<"$(client_rule syncthing "/syncthing${path}")" ||
    { echo "/syncthing${path} does not reach the app as ${path}"; exit 1; }
done
for pair in qui:/qui/api/auth autobrr:/autobrr/api/auth syncthing:/syncthing/rest/debug; do
  app=${pair%%:*}
  rule=$(client_rule "$app" "${pair#*:}")
  case "$rule" in
    *"value: ${pair#*:}"*) : ;;
    *) echo "no HTTPRoute rule serves ${pair#*:}: the auth route falls to the client bypass, not the portal"; exit 1 ;;
  esac
  grep -q '^ *request: 0s$' <<<"$rule" ||
    { echo "${pair#*:} does not lift Envoy's 15s request timeout"; exit 1; }
  for header in remote-user remote-groups remote-email remote-name; do
    if grep -q -- "- ${header}" <<<"$rule"; then
      echo "${pair#*:} removes ${header}: the portal's forwarding header would not reach the app"
      exit 1
    fi
  done
done
# The chart renders routes only and never a login or its access-control rules. A chart
# user's own login still gates every path not listed as a bypass, so a login or rule
# object here would be one a chart user did not write.
python3 -c '
import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
bad_kinds = {"SecurityPolicy", "ExtAuth", "AuthorizationPolicy", "AuthenticationFilter"}
bad_keys = {"access_control", "extAuth", "forwardAuth"}
def keys(obj):
    if isinstance(obj, dict):
        for k, v in obj.items():
            yield str(k)
            yield from keys(v)
    elif isinstance(obj, list):
        for v in obj:
            yield from keys(v)
for d in docs:
    if d.get("kind") in bad_kinds:
        sys.exit("the chart render carries %s: the chart ships no login or its rules" % d.get("kind"))
    for key in keys(d):
        if key in bad_keys:
            sys.exit("the chart render carries %s: the chart ships no login or its rules" % key)
' <<<"$all_render" || exit 1
echo "== chart-only: the release renders routes, no login or access-control object"

no_oidc=$(python3 -c '
import sys, yaml
values = yaml.safe_load(open(sys.argv[1]))
del values["auth"]["oidc"]
yaml.safe_dump(values, sys.stdout)
' charts/s5n/ci/all-apps-values.yaml |
  helm template t charts/s5n -n seedbox -f - --set gateway.host=box.example.com)
for render in "$all_render" "$no_oidc"; do
  grep -q 'name: QUI__BASE_URL' <<<"$render" ||
    { echo "the render has no qui: its login was not checked"; exit 1; }
  if grep -qE 'QUI__AUTH_DISABLED|QUI__I_ACKNOWLEDGE_THIS_IS_A_BAD_IDEA' <<<"$render"; then
    echo "qui's login is off, and its API bypasses the edge's login: anyone could use it"; exit 1
  fi
done
echo "== qui: its login stays on, with and without auth.oidc.gatewayIP"

# An open path is safe only while the app checks its own credential. An app whose setup changes
# without auth.oidc.gatewayIP can lose that on a plain helm install, where the e2e cells never
# look: chart 0.9.0 to 0.9.3 did (GHSA-w7rj-c39x-pmv9).
{ printf '%s\n' "$all_render"; echo '=== without'; printf '%s\n' "$no_oidc"; } | python3 -c '
import sys, yaml
with_ip, without = sys.stdin.read().split("=== without\n")
def objects(text):
    docs = [d for d in yaml.safe_load_all(text) if d and d["kind"] != "Secret"]
    return {(d["kind"], d["metadata"]["name"]): d for d in docs}
a, b = objects(with_ip), objects(without)
apps = yaml.safe_load(open("charts/s5n/catalog.yaml", encoding="utf-8"))["apps"]
# Their own login stays on without it: the check above for qui, hack/e2e-kind.sh for both.
own_login = {"qui", "autobrr"}
bad = set()
for key in set(a) | set(b):
    if a.get(key) == b.get(key):
        continue
    name = ((a.get(key) or b.get(key))["metadata"].get("labels") or {}).get("app.kubernetes.io/name", key[1])
    app = max((n for n in apps if name == n or name.startswith(n + "-")), key=len, default="")
    if app not in own_login and (not app or apps[app].get("clientPaths")):
        bad.add("%s %s" % key)
if bad:
    sys.exit("these change without auth.oidc.gatewayIP, and their app has a path open without the login: " + ", ".join(sorted(bad)))
' || exit 1
echo "== open paths: only qui and autobrr are set up differently without auth.oidc.gatewayIP, and both keep their own login"

# jfa-go's admin page is its base without the slash, and the app answers "/jfa-go/" by
# redirecting back to "/jfa-go": an Exact redirect on the route would be a loop.
jfa_exact=$(awk '
  /^---$/ { kind = ""; name = "" }
  /^kind: / { kind = $2 }
  /^  name: / && kind == "HTTPRoute" { name = $2 }
  name == "jfa-go" && /type: Exact/ { print }
' <<<"$all_render")
[ -z "$jfa_exact" ] ||
  { echo "jfa-go's route has an Exact redirect, and the app redirects the slash back: a loop"; exit 1; }
echo "== client paths: the route removes every header the login forwards, portal paths remove none, and jfa-go's admin page has no redirect loop"

# jfa-go's image carries the binary as its entrypoint with `-data /config`, HOME and both
# XDG roots in /config and its cache in /tmp (github.com/swizzin/containers apps/jfa-go,
# "Running it"), so the pod names no command, args or writable path of its own.
jfa_pod() { # jfa_pod: the jfa-go StatefulSet from the all-apps render
  awk '
    /^---$/ { on = 0; kind = ""; name = "" }
    /^kind: / { kind = $2 }
    /^  name: / && kind == "StatefulSet" { name = $2; on = (name == "jfa-go") }
    on { print }
  ' <<<"$all_render"
}
jfa=$(jfa_pod | awk '/^      containers:/ { on = 1 } on { print } /^      volumes:/ { on = 0 }') # to the end: see wiring_json
grep -q 'image: ghcr.io/swizzin/jfa-go:' <<<"$jfa" ||
  { echo "jfa-go's pod does not run the project's own image"; exit 1; }
grep -q '/opt/jfa-go/jfa-go' <<<"$jfa" &&
  { echo "jfa-go's pod names the image's entrypoint: it must inherit it"; exit 1; }
grep -qE '^ +command:' <<<"$jfa" &&
  { echo "jfa-go's pod overrides the image's entrypoint"; exit 1; }
grep -qE '^ +args:' <<<"$jfa" &&
  { echo "jfa-go's pod overrides the image's default arguments"; exit 1; }
grep -q 'containerPort: 8056' <<<"$jfa" ||
  { echo "jfa-go's container does not listen on the image's port 8056"; exit 1; }
grep -q 'readOnlyRootFilesystem: true' <<<"$jfa" ||
  { echo "jfa-go's container has a writable root: the image writes only /config and /tmp"; exit 1; }
grep -q -- '- name: tmp' <<<"$jfa" ||
  { echo "jfa-go's pod has no /tmp emptyDir for the image's cache"; exit 1; }
echo "== jfa-go: the image's own entrypoint, arguments and read-only root, with /tmp"

# The default qBittorrent is the project's own build, and the image it named is still a
# variant a box can choose by name: a box already running it keeps that builder, and the
# admission policy admits both repositories (generated from variants.yaml).
qbt_default=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml)
grep -q 'image: ghcr.io/swizzin/qbittorrent:' <<<"$qbt_default" ||
  { echo "the default render's qBittorrent is not the project's own build"; exit 1; }
grep -q 'ghcr.io/home-operations/qbittorrent' <<<"$qbt_default" &&
  { echo "the default render names the home-operations qBittorrent image"; exit 1; }
if ! qbt_home=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml \
  --set apps.qbittorrent.image.variant=home-operations) ||
  ! grep -q 'image: ghcr.io/home-operations/qbittorrent:' <<<"$qbt_home"; then
  echo "the home-operations variant names no home-operations image: a box already on it cannot keep that builder"
  exit 1
fi
echo "== default qBittorrent: the project's own build, with home-operations still selectable"

# The two 10 Gbit libtorrent 2.1 builds are seeded with the disk queue they were measured
# at; every other variant keeps qBittorrent's own default, because there is no measurement
# behind a 1.2 number. The seed is internal/qbtconf's, and only where the file has none.
qbt_seed() { # qbt_seed <variant>: how many disk queue seeds that variant's init container carries
  helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml \
    --set apps.qbittorrent.image.variant="$1" |
    awk '/name: seed/,/securityContext/' | grep -cF -- '\"diskQueueSize\":536870912' || true
}
[ "$(qbt_seed lt2.1-10g)" = 1 ] ||
  { echo "the lt2.1-10g render does not seed a 512 MiB disk queue"; exit 1; }
for variant in default lt1.2 lt1.2-10g lt2.1; do
  [ "$(qbt_seed "$variant")" = 0 ] ||
    { echo "the ${variant} render seeds a disk queue, and its build runs qBittorrent's own"; exit 1; }
done
echo "== qBittorrent: the 10 Gbit libtorrent 2.1 variants seed a 512 MiB disk queue, no other does"

# A preset replaces that seed and names the libtorrent line its disk queue depends on. No
# preset adds none of the three settings, and a name outside the three is refused by the schema.
qbt_args() { # qbt_args [helm args...]: the qbt seed's preset, libtorrent and diskQueueSize settings
  helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml "$@" |
    awk '/name: seed/,/securityContext/' |
    python3 -c 'import json, sys, yaml
line = next((l.strip() for l in sys.stdin if "--settings=" in l), None)
if line is None:
    sys.exit("the qBittorrent render carries no seed settings")
item = yaml.safe_load(line)[0]
settings = json.loads(item[len("--settings="):])
print(" ".join("%s=%s" % (k, settings[k]) for k in ("preset", "libtorrent", "diskQueueSize") if k in settings))
'
}
qbt_preset() { # qbt_preset <want> [helm args...]
  local want="$1" got
  shift
  got=$(qbt_args "$@")
  [ "$got" = "$want" ] || { echo "qBittorrent's preset settings with '$*' are '${got}', want '${want}'"; exit 1; }
}
qbt_preset ''
for line in default:2.1 lt2.1:2.1 lt2.1-10g:2.1 home-operations:2.1 lt1.2:1.2 lt1.2-10g:1.2; do
  for preset in light 1g 10g+; do
    qbt_preset "preset=${preset} libtorrent=${line##*:}" \
      --set "apps.qbittorrent.image.variant=${line%%:*}" --set-string "apps.qbittorrent.preset=${preset}"
  done
done
qbt_preset 'preset=10g+ libtorrent=1.2' \
  --set apps.qbittorrent.image.tag=5.3.1-lt1.2-10g --set-string apps.qbittorrent.preset=10g+
helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml \
  --set-string apps.qbittorrent.preset=20g >/dev/null 2>&1 &&
  { echo "the chart accepted a preset it does not have"; exit 1; }
echo "== qBittorrent: a preset is one of three, names its libtorrent line, and none adds nothing"

# A rehearsal box keeps DNS and its own pods as its only egress: the public-internet
# ipBlocks go, and the policies render even when the grant switched networkPolicy.enabled
# off. A lock that renders nothing is a box with no policy at all.
plain=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml \
  --set 'networkPolicy.apiServerCIDRs[0]=10.0.0.1/32')
grep -q 'cidr: 0.0.0.0/0' <<<"$plain" ||
  { echo "the default render has no public-internet egress rule: a normal box cannot reach its indexers"; exit 1; }
locked=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/rehearsal-values.yaml \
  --set 'networkPolicy.apiServerCIDRs[0]=10.0.0.1/32')
grep -q 'cidr: 0.0.0.0/0' <<<"$locked" &&
  { echo "the rehearsal render keeps the public-internet egress rule: a copy would announce and query as the live box"; exit 1; }
grep -q 'cidr: ::/0' <<<"$locked" &&
  { echo "the rehearsal render keeps the IPv6 internet egress rule"; exit 1; }
# The lock is only a lock if the policy exists: this file sets networkPolicy.enabled false
# and the render must still carry it.
for want in 'name: t-egress' 'name: t-default-deny' 'k8s-app: kube-dns' \
            'name: t-wiring-egress'; do
  grep -qF -- "$want" <<<"$locked" ||
    { echo "the rehearsal render has no ${want}"; exit 1; }
done
echo "== rehearsal render: no internet egress, DNS and in-namespace only, policies on"

# Every app pod of a rehearsal box waits until its own egress is closed: a CNI programs a
# new pod's policy a moment after it starts, and an app that dials out then reaches the
# internet. A lock with no gate address does not render at all.
apps=$(grep -c '^kind: StatefulSet' <<<"$locked")
gates=$(grep -c -- '- name: rehearsal-gate' <<<"$locked")
if [ "$apps" -le 0 ] || [ "$gates" != "$apps" ]; then
  echo "the rehearsal render has ${gates} rehearsal gates for ${apps} app pods"
  exit 1
fi
first=$(awk '/^      initContainers:/ {want=1; next} want && /^        - name:/ {print $3; want=0}' <<<"$locked" | grep -c '^rehearsal-gate$')
[ "$first" = "$apps" ] ||
  { echo "the rehearsal gate is not the first init container of every app pod (${first} of ${apps})"; exit 1; }
grep -qF -- '--address=10.96.0.10:9153' <<<"$locked" ||
  { echo "the rehearsal gate does not dial the grant's address"; exit 1; }
grep -q 'rehearsal-gate' <<<"$plain" &&
  { echo "a box that is not a rehearsal renders a rehearsal gate"; exit 1; }
if helm template t charts/s5n -n seedbox -f charts/s5n/ci/rehearsal-values.yaml \
     --set 'networkPolicy.apiServerCIDRs[0]=10.0.0.1/32' --set rehearsalGate= >/dev/null 2>&1; then
  echo "a rehearsal box with no gate address rendered: its apps would start before their policy"; exit 1
fi
echo "== rehearsal render: every app pod gated first, on the grant's address; no gate, no render"

# The wiring Job is told it runs in a rehearsal by one key, and only there: every other
# release's wiring.json is the same bytes without it.
wiring_json() { # wiring_json <helm argument>...: the wiring.json a render carries
  # awk reads to the end rather than exiting at the block's end: an early exit closes the
  # pipe on helm while it still writes, and pipefail turns its SIGPIPE into exit 141.
  helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml "$@" \
    -s templates/wiring.yaml | awk '/^  wiring.json: \|/ {on=1; next} on && !/^    / {on=0} on'
}
wiring_plain=$(wiring_json)
wiring_locked=$(wiring_json --set rehearsal=true --set rehearsalGate=10.96.0.10:9153)
grep -q '"rehearsal"' <<<"$wiring_plain" &&
  { echo "a box that is not a rehearsal has a rehearsal key in its wiring.json"; exit 1; }
WIRING_PLAIN="$wiring_plain" WIRING_LOCKED="$wiring_locked" python3 - <<'PY' || exit 1
import json, os, sys
plain, locked = (json.loads(os.environ[k]) for k in ("WIRING_PLAIN", "WIRING_LOCKED"))
if locked.pop("rehearsal", None) is not True:
    sys.exit("the rehearsal render's wiring.json does not say rehearsal: true")
if locked != plain:
    sys.exit("a rehearsal changes more of wiring.json than its one key")
PY
echo "== rehearsal render: wiring.json gains the rehearsal key and nothing else"

for values in charts/s5n/ci/*-values.yaml; do
  out=$(mktemp)
  helm template t charts/s5n -n seedbox -f "$values" \
    --set 'networkPolicy.apiServerCIDRs[0]=10.0.0.1/32' --set gateway.host=box.example.com >"$out"
  count=$(grep -c '^kind: ' "$out" || true)
  echo "== ${values##*/} on ${KUBE}: ${count} objects"
  [ "$count" -gt 0 ] || { echo "render produced no objects"; exit 1; }
  # stdin, not the temp file: kubeconform skips paths without a .yaml extension and reports
  # "0 resources" as success.
  if ! summary=$(conform "$out"); then
    rm -f "$out"
    echo "the ${values##*/} render failed validation on ${KUBE}" >&2
    exit 1
  fi
  rm -f "$out"
  echo "$summary"
  valid=$(sed -n 's/.*Valid: \([0-9]*\).*/\1/p' <<<"$summary" | tail -1)
  [ "$valid" = "$count" ] || { echo "kubeconform validated ${valid:-0} of ${count} objects"; exit 1; }
done

# A catalog app that is switched off renders nothing at all: no workload, route, peer, Secret
# key or wiring config. Secret values are random base64 and 32 characters spell "pbh" about
# once in fifty renders, so values are blanked before the grep while keys stay.
redact_secret_values() {
  awk '/^---/ { secret = 0; data = 0 }
       /^kind: Secret$/ { secret = 1 }
       /^[^ ]/ { data = 0 }
       secret && /^(data|stringData):/ { data = 1; print; next }
       data && /^  [^ ]/ { sub(/:.*/, ": <value>") }
       { print }'
}
if helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml | redact_secret_values | grep -ci 'pbh' >/dev/null; then
  echo "the default render mentions pbh: an opt-in app must render nothing when it is off"
  exit 1
fi
echo "== default render: no pbh"

# With the opt-in app on, the difference against the same values with it off is exactly
# the objects it adds, so a leak into another app's objects fails here.
kinds_of() { # kinds_of <render file>
  awk '/^kind: /{kind=$2} /^  name: /{print kind "/" $2}' "$1" | sort
}
for values in charts/s5n/ci/*-values.yaml; do
  off=$(mktemp); on=$(mktemp); delta=$(mktemp)
  helm template t charts/s5n -n seedbox -f "$values" --set gateway.host=box.example.com \
    --set apps.pbh.enabled=false >"$off"
  helm template t charts/s5n -n seedbox -f "$values" --set gateway.host=box.example.com \
    --set apps.pbh.enabled=true >"$on"
  # diff answers 1 when the renders differ, which is the point; unguarded under pipefail it
  # would end the script with no message.
  diff <(kinds_of "$off") <(kinds_of "$on") >"$delta" || true
  added=$(sed -n 's/^> //p' "$delta" | sort | tr '\n' ' ')
  removed=$(sed -n 's/^< //p' "$delta" | sort | tr '\n' ' ')
  rm -f "$off" "$on" "$delta"
  want="HTTPRoute/pbh NetworkPolicy/pbh-ingress Service/pbh StatefulSet/pbh "
  if [ "$added" != "$want" ] || [ -n "$removed" ]; then
    echo "${values##*/}: switching pbh on added [${added}] and removed [${removed}], want only [${want}]"
    exit 1
  fi
  echo "== ${values##*/}: pbh adds exactly its own four objects"
done

# What the on-render carries: the host route, the memory limit the JVM sizes its heap from,
# the Secret key both the app and the Job read, and the wiring entry.
pbh=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml)
for want in 'hostnames: ["pbh.box.example.com"]' 'memory: 512Mi' 'pbh-token:' \
            '"pbh":{"tokenFile":"/etc/s5n/keys/pbh-token"' \
            '- name: PBH_WEB_REQUIRELOGIN' '- name: PBH_APITOKEN'; do
  grep -qF -- "$want" <<<"$pbh" || { echo "the pbh render has no ${want}"; exit 1; }
done
echo "== pbh render: host route, memory limit, Secret key, wiring entry, one-login switch"

# A Bazarr instance reads one Sonarr and one Radarr, its pair being the Arrs with the same
# suffix. A side this release does not run must be absent from the Job's config -- not an
# empty object (refused) and not an empty string (sprig's `get` answers one for a missing
# key, which the Job reads as wired). bazarr-half-pair-values.yaml has one side.
pair=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/bazarr-half-pair-values.yaml |
  sed -n 's/^    \({"bazarrs".*\)$/\1/p')
[ -n "$pair" ] || { echo "the half-pair render has no bazarrs in the Job's config"; exit 1; }
PAIR="$pair" python3 - <<'PY' || { echo "the Job's bazarrs block is wrong for a half pair"; exit 1; }
import json, os, sys
d = json.loads(os.environ["PAIR"])
by = {b["name"]: b for b in d["bazarrs"]}
problems = []
if sorted(by) != ["bazarr", "bazarr-4k"]:
    problems.append(f"instances = {sorted(by)}, want both")
hp = by.get("bazarr", {})
if not isinstance(hp.get("sonarr"), dict) or not isinstance(hp.get("radarr"), dict):
    problems.append("bazarr must read both Arrs")
k4 = by.get("bazarr-4k", {})
if "sonarr" in k4:
    problems.append(f"bazarr-4k has a sonarr entry ({k4['sonarr']!r}) while the 4K Sonarr is off")
if not isinstance(k4.get("radarr"), dict):
    problems.append("bazarr-4k must read the 4K Radarr")
elif k4["radarr"].get("host") != "radarr-4k":
    problems.append(f"bazarr-4k reads {k4['radarr'].get('host')!r}, want radarr-4k")
if problems:
    print("; ".join(problems))
    sys.exit(1)
PY
echo "== bazarr half pair: one side wired, the other absent from the Job's config"

# SABnzbd's 403 traps: url_base mounts its API, and forwarded headers through the Gateway
# are refused when verify_xff_header is off, so the route strips them. The render must carry
# the sealed settings, the minted key and the download paths.
sab=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml)
for want in '- sabnzbd' '\"urlBase\":\"/sabnzbd\"'             '\"completeDir\":\"/data/downloads\"' '\"downloadDir\":\"/data/downloads/incomplete\"'             '\"apiKeyFile\":\"/etc/s5n/keys/sabnzbd-apikey\"'             '- name: SABNZBD__API_KEY' '- name: SABNZBD__HOST_WHITELIST_ENTRIES'             'sabnzbd-apikey:' '"sabnzbd":{"apiKeyFile":"/etc/s5n/keys/sabnzbd-apikey"'             'path: /sabnzbd/api?mode=version&output=json'; do
  grep -qF -- "$want" <<<"$sab" || { echo "the sabnzbd render has no ${want}"; exit 1; }
done
printf '%s' "$sab" | python3 -c '
import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
routes = {d["metadata"]["name"]: d for d in docs if d["kind"] == "HTTPRoute"}
problems = []
sab = routes.get("sabnzbd")
if sab is None:
    problems.append("no sabnzbd HTTPRoute")
else:
    reaching = [r for r in sab["spec"]["rules"] if r.get("backendRefs")]
    if not reaching:
        problems.append("sabnzbd has no rule reaching its backend")
    for rule in reaching:
        removed = set()
        for f in rule.get("filters") or []:
            if f.get("type") == "RequestHeaderModifier":
                removed.update((f.get("requestHeaderModifier") or {}).get("remove") or [])
        for h in ("X-Forwarded-For", "Forwarded"):
            if h not in removed:
                problems.append("sabnzbd rule %r does not remove %s" % (rule.get("matches"), h))
peer = routes.get("nzbget")
if peer is None:
    problems.append("no nzbget HTTPRoute to compare")
else:
    for rule in peer["spec"]["rules"]:
        for f in rule.get("filters") or []:
            removed = (f.get("requestHeaderModifier") or {}).get("remove") or []
            for h in ("X-Forwarded-For", "Forwarded"):
                if h in removed:
                    problems.append("nzbget removes %s: only SABnzbd strips forwarded headers" % h)
if problems:
    print("; ".join(problems)); sys.exit(1)
' || exit 1
if helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml | grep -ci 'sabnzbd' >/dev/null; then
  echo "the default render mentions sabnzbd: an opt-in app must render nothing when it is off"
  exit 1
fi
echo "== sabnzbd render: sealed settings and key, host whitelist, readiness, stripped forwarded headers; nothing when off"

# The image an app's default variant pins, as the render prints it: a render check names the pin
# from variants.yaml rather than restating it, so an image bump does not fail the check.
variant_image() {
  python3 -c 'import sys, yaml
v = yaml.safe_load(open("charts/s5n/variants.yaml"))[sys.argv[1]]["default"]
print("image: %s:%s@%s" % (v["repository"], v["tag"], v["digest"]))' "$1"
}

# NZBGet's configuration is one flat file the image writes and the init containers seal: the
# downloads on /data, the login empty, the authorized addresses box wrote, and one category per
# Arr. Its readiness route is the JSON-RPC version a GET answers without a login.
nzb=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml)
for want in '- name: defaults' '- name: seed' '- nzbget' \
            '\"mainDir\":\"/config\"' '\"destDir\":\"/data/downloads\"' \
            '\"interDir\":\"/data/downloads/incomplete\"' '\"authorizedIp\":[\"10.244.0.0/16\"]' \
            '\"movies\"' '\"music\"' '\"tv\"' \
            '- name: NZBGET__PORT' 'path: /jsonrpc/version' \
            '"nzbget":{"url":"http://nzbget:6789"}' \
            "$(variant_image nzbget)"; do
  grep -qF -- "$want" <<<"$nzb" || { echo "the nzbget render has no ${want}"; exit 1; }
done
grep -qF 'cp /app/nzbget.conf /config/nzbget.conf' <<<"$nzb" ||
  { echo "the nzbget render does not copy the image's template before the app starts"; exit 1; }
if helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml | grep -ci 'nzbget' >/dev/null; then
  echo "the default render mentions nzbget: an opt-in app must render nothing when it is off"
  exit 1
fi
echo "== nzbget render: template copy, sealed paths and addresses, categories, readiness; nothing when off"

# Transmission's RPC is behind the route's prefix and asks for no login: the init container
# seals both, and the Job is given the same prefix so every Arr's client dials /transmission/rpc.
tr=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml)
for want in '- name: seed' '\"rpcUrl\":\"/transmission/\"' '\"downloadDir\":\"/data/downloads\"' \
            'path: /transmission/web/' \
            '"transmission":{"url":"http://transmission:9091","urlBase":"/transmission/"}' \
            "$(variant_image transmission)"; do
  grep -qF -- "$want" <<<"$tr" || { echo "the transmission render has no ${want}"; exit 1; }
done
if helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml | grep -ci 'transmission' >/dev/null; then
  echo "the default render mentions transmission: an opt-in app must render nothing when it is off"
  exit 1
fi
echo "== transmission render: sealed rpc-url and downloads, the Job's prefix, readiness; nothing when off"

# A Seerr talks to one media server, so the Job's config names one per instance and a box
# with both servers runs two Seerrs at names of their own. On a box with no Plex the server
# is Jellyfin: the Job signs its owner in with the person's own server account, so the entry
# carries the address people reach that server at.
seerr_wiring() { # seerr_wiring <values file> [helm args...]: this render's Job entries for Seerr
  local values=$1; shift
  helm template t charts/s5n -n seedbox -f "$values" --set gateway.host=box.example.com \
    --set apps.qbittorrent.torrent.port=30080 "$@" -s templates/wiring.yaml |
    python3 -c 'import json, sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
cm = [d for d in docs if d.get("kind") == "ConfigMap"][0]
print(json.dumps(json.loads(cm["data"]["wiring.json"])["seerrs"]))'
}
seerr_cfg=$(mktemp)
{ seerr_wiring charts/s5n/ci/default-values.yaml
  seerr_wiring charts/s5n/ci/jellyfin-values.yaml
  seerr_wiring charts/s5n/ci/seerr-both-servers-values.yaml; } >"$seerr_cfg"
seerr_problems=$(python3 - "$seerr_cfg" <<'PY'
import json, sys
lines = [line for line in open(sys.argv[1], encoding="utf-8") if line.strip()]
if len(lines) != 3:
    print(f"the render gave {len(lines)} Job configs, want three")
    sys.exit(0)
plex, jellyfin, both = (json.loads(line) for line in lines)
problems = []
if [e.get("mediaServer") for e in plex] != ["plex"] or "mediaServerUrl" in plex[0]:
    problems.append(f"a Plex box's Seerrs = {plex}")
if [e.get("name") for e in jellyfin] != ["seerr"] or jellyfin[0].get("mediaServer") != "jellyfin":
    problems.append(f"a Jellyfin-only box's Seerrs = {jellyfin}")
elif jellyfin[0].get("mediaServerUrl") != "https://jellyfin.box.example.com":
    problems.append(f"a Jellyfin-only box's Seerr names {jellyfin[0].get('mediaServerUrl')!r} as the server's address")
want = [("seerr", "plex", None), ("seerr-jellyfin", "jellyfin", "https://jellyfin.box.example.com")]
if [(e.get("name"), e.get("mediaServer"), e.get("mediaServerUrl")) for e in both] != want:
    problems.append(f"a box with both servers runs {[(e.get('name'), e.get('mediaServer')) for e in both]}")
if problems:
    print("; ".join(problems))
PY
)
rm -f "$seerr_cfg"
if [ -n "$seerr_problems" ]; then
  echo "the Job's Seerr entries are wrong for the server each one names: $seerr_problems"
  exit 1
fi
echo "== seerr render: Jellyfin mode on a box with no Plex, Plex mode with one, and one per server when it has both"

# A fresh box downloads into the directory its library lives in, named for the kind of
# media: Lidarr's own client defaults to a category named after the app, which puts an
# app name where a person reads the folder. A migrated box sets downloadCategory to where
# its torrents already are and keeps it; the chart's defaults never do.
all_wiring=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
  -s templates/wiring.yaml | python3 -c 'import json, sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
cm = [d for d in docs if d.get("kind") == "ConfigMap"][0]
print(json.dumps(json.loads(cm["data"]["wiring.json"])["instances"]))')
category_problems=$(python3 - "$all_wiring" <<'PY'
import json, sys
instances = json.loads(sys.argv[1])
if not {"sonarr", "radarr", "lidarr"} <= {i.get("kind") for i in instances}:
    print(f"the all-apps render names no instance for every Arr: {[i.get('kind') for i in instances]}")
    sys.exit(0)
problems = []
for inst in instances:
    category = inst.get("category", "")
    if inst.get("downloadCategory") != category:
        problems.append(f"{inst.get('name')} downloads into {inst.get('downloadCategory')!r}, not its library's {category!r}")
    if inst.get("savePath") != "/data/downloads/" + category:
        problems.append(f"{inst.get('name')} saves to {inst.get('savePath')!r}, not /data/downloads/{category}")
if problems:
    print("; ".join(problems))
PY
)
if [ -n "$category_problems" ]; then
  echo "a default instance is named for its app where a person reads the folder: $category_problems"
  exit 1
fi
echo "== default categories: every instance downloads into its library's own directory"

# The second Seerr is a workload of its own: its own StatefulSet, Service, route and name,
# because it is set up against the other server and its bundle would otherwise share a
# config directory with the first.
both_render=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/seerr-both-servers-values.yaml \
  --set gateway.host=box.example.com)
for want in 'name: seerr-jellyfin' 'hostnames: ["seerr-jellyfin.box.example.com"]' \
            'name: seerr-jellyfin' 'mountPath: /app/config' 'subPath: seerr-jellyfin'; do
  grep -qF -- "$want" <<<"$both_render" ||
    { echo "the both-servers render has no ${want}"; exit 1; }
done
echo "== a second Seerr: its own workload, name, route and config directory"

# A server this release does not run is refused, naming the app to switch on: Seerr has
# nothing to sign anyone in to otherwise.
for spec in "jellyfin:apps.jellyfin.enabled=false:switch jellyfin on" \
            "plex:apps.plex.enabled=false:switch plex on"; do
  media=${spec%%:*}; rest=${spec#*:}; flag=${rest%%:*}; want=${rest#*:}
  err=$(mktemp)
  if helm template t charts/s5n -n seedbox -f charts/s5n/ci/seerr-both-servers-values.yaml \
       --set "$flag" --set apps.tautulli.enabled=false >/dev/null 2>"$err"; then
    echo "a ${media}-mode Seerr rendered with ${media} off: it has no server to sign anyone in to"
    rm -f "$err"; exit 1
  fi
  grep -qF "$want" "$err" ||
    { echo "a ${media}-mode Seerr with ${media} off failed without naming the app to switch on:"; cat "$err"; rm -f "$err"; exit 1; }
  rm -f "$err"
done
echo "== a Seerr set up against a server this release does not run: refused, naming the app"

# Seerr with no media server at all is a request page nobody can sign in to: refused,
# naming the two apps that would make it work. The catalog's `requires` is the same rule,
# so the refusal is the one every app's unmet requirement gets.
err=$(mktemp)
if helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml \
     --set apps.plex.enabled=false --set apps.tautulli.enabled=false >/dev/null 2>"$err"; then
  echo "a release with Seerr and no media server rendered: nobody could sign in to it"
  rm -f "$err"; exit 1
fi
grep -qF 'apps.seerr.enabled: seerr needs plex or jellyfin: switch one on, or switch seerr off' "$err" ||
  { echo "Seerr with no media server failed without the refusal message:"; cat "$err"; rm -f "$err"; exit 1; }
rm -f "$err"
# A hosted instance's name is its `host` override, else <instance>.<domain>: the route, the
# Job's publicUrl and (for a Jellyfin-mode Seerr) the server's address all read the same
# answer.
override=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/jellyfin-values.yaml \
  --set gateway.host=box.example.com --set apps.jellyfin.host=media \
  --set-json 'apps.seerr.instances=[{"suffix":"","enabled":true,"mediaServer":"jellyfin","host":"requests"}]' \
  2>/dev/null)
for want in 'hostnames: ["requests.box.example.com"]' 'hostnames: ["media.box.example.com"]' \
            '"publicUrl":"requests.box.example.com"' '"mediaServerUrl":"https://media.box.example.com"'; do
  grep -qF -- "$want" <<<"$override" ||
    { echo "a host override did not reach everywhere: no ${want}"; exit 1; }
done
echo "== a host override: the route, the Job's publicUrl and the server's address agree"

# A name two instances share is two certificates for one name; the box's own name is its
# domain certificate; another domain is a name the login's cookie cannot cover; two labels
# before the domain is not one name under it. Each is refused naming the instance.
host_refused() { # host_refused <values file> <instance json> <expected error>
  local err
  err=$(mktemp)
  if helm template t charts/s5n -n seedbox -f "$1" --set gateway.host=box.example.com \
       --set-json "apps.seerr.instances=$2" >/dev/null 2>"$err"; then
    echo "a host the chart must refuse rendered: $2"
    rm -f "$err"; return 1
  fi
  grep -qE "$3" "$err" ||
    { echo "refusing $2 did not say why ($3):"; cat "$err"; rm -f "$err"; return 1; }
  rm -f "$err"
}
host_refused charts/s5n/ci/seerr-both-servers-values.yaml \
  '[{"suffix":"","enabled":true,"host":"requests"},{"suffix":"jellyfin","enabled":true,"mediaServer":"jellyfin","host":"requests"}]' \
  'which seerr already serves' || exit 1
host_refused charts/s5n/ci/default-values.yaml \
  '[{"suffix":"","enabled":true,"host":"box.example.com"}]' \
  'is the box.s own name' || exit 1
host_refused charts/s5n/ci/default-values.yaml \
  '[{"suffix":"","enabled":true,"host":"requests.example.com"}]' \
  'is not under box.example.com' || exit 1
host_refused charts/s5n/ci/default-values.yaml \
  '[{"suffix":"","enabled":true,"host":"a.b.box.example.com"}]' \
  'more than one label' || exit 1
echo "== a host name twice, the box's own name, another domain, two labels: each refused by name"

echo "== seerr with no media server: refused, naming what to switch on"

# catalog.yaml's `requires` is refused at render too: configure and apply read the same
# file, so a release they would refuse is one no helm install creates. The message names
# both apps, and a box the requirement allows renders.
requires_refused() { # requires_refused <values file> <expected message> [helm args...]
  local values=$1 want=$2 err
  shift 2
  err=$(mktemp)
  if helm template t charts/s5n -n seedbox -f "$values" \
       --set gateway.host=box.example.com "$@" >/dev/null 2>"$err"; then
    echo "a release with an app's requirement off rendered: $want"
    rm -f "$err"; return 1
  fi
  grep -qF "$want" "$err" ||
    { echo "a requirement off failed without saying why ($want):"; cat "$err"; rm -f "$err"; return 1; }
  rm -f "$err"
}
requires_refused charts/s5n/ci/default-values.yaml \
  'apps.tautulli.enabled: tautulli needs plex: switch plex on, or switch tautulli off' \
  --set apps.plex.enabled=false --set apps.seerr.enabled=false || exit 1
requires_refused charts/s5n/ci/default-values.yaml \
  'apps.maintainerr.enabled: maintainerr needs plex or jellyfin: switch one on, or switch maintainerr off' \
  --set apps.plex.enabled=false --set apps.tautulli.enabled=false --set apps.seerr.enabled=false \
  --set apps.maintainerr.enabled=true || exit 1
helm template t charts/s5n -n seedbox -f charts/s5n/ci/jellyfin-values.yaml \
  --set apps.maintainerr.enabled=true >/dev/null ||
  { echo "a Jellyfin box with Maintainerr did not render: one media server satisfies it"; exit 1; }
echo "== an app whose requirement is off: refused, naming both apps; Jellyfin satisfies Maintainerr"

# FileBrowser Quantum's configuration is one config.yaml the chart owns: the route's prefix,
# the login's provider, the data contract as its one source read-write, the database on the
# config claim, the cache on the emptyDir. The app cannot read a secret from a file, so the
# client secret is the one setting the file cannot carry: a chart that rendered it into the
# ConfigMap would be a secret in a ConfigMap.
fb=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml)
for want in 'name: filebrowser-config' 'config.yaml: |' 'baseURL: "/filebrowser"' \
            'trustProxyHeaders: true' 'disableWebDAV: true' 'path: /data' \
            'path: /config/database.sqlite' 'cacheDir: /cache' \
            'enabled: true' 'clientId: "seedbox-filebrowser"' \
            'issuerUrl: "https://box.example.com/auth"' \
            'password:' 'enabled: false' \
            '- name: FILEBROWSER_OIDC_CLIENT_SECRET' 'name: s5n-oidc-filebrowser' \
            'key: client-secret' \
            '- name: FILEBROWSER_CONFIG' 'mountPath: /config/config.yaml' \
            'sizeLimit: 5Gi' 'path: /filebrowser/health'; do
  grep -qF -- "$want" <<<"$fb" || { echo "the filebrowser render has no ${want}"; exit 1; }
done
# ... and not the other login: this render carries the Gateway's address, so noauth is out.
grep -qF 'noauth: true' <<<"$fb" &&
  { echo "the filebrowser render has both a provider and noauth: an app that overrides every method has no login"; exit 1; }
# The mounted file is the app's whole configuration, so it has to be YAML the app can read:
# a bad indent in a block scalar is a crash at start, and kubeconform sees one string.
fb_file=$(mktemp)
awk '/^  config.yaml: \|$/{want=1; next}
     want && /^[^ ]/{want=0}
     want{ sub(/^    /, ""); print }' <<<"$fb" >"$fb_file"
[ -s "$fb_file" ] || { echo "the filebrowser render has no config.yaml block"; rm -f "$fb_file"; exit 1; }
fb_problems=$(python3 - "$fb_file" <<'PY'
import sys, yaml
c = yaml.safe_load(open(sys.argv[1], encoding="utf-8"))
problems = []
http = c.get("http") or {}
if http.get("baseURL") != "/filebrowser":
    problems.append(f"http.baseURL = {http.get('baseURL')!r}")
if http.get("trustProxyHeaders") is not True:
    problems.append("http.trustProxyHeaders is off: the OIDC redirect_uri would be built from the pod's own http view")
methods = ((c.get("auth") or {}).get("methods") or {})
oidc = methods.get("oidc") or {}
if methods.get("noauth"):
    problems.append("auth.methods.noauth is set beside the provider")
if oidc.get("enabled") is not True:
    problems.append(f"auth.methods.oidc.enabled = {oidc.get('enabled')!r}")
if oidc.get("clientId") != "seedbox-filebrowser":
    problems.append(f"auth.methods.oidc.clientId = {oidc.get('clientId')!r}, want box's <namespace>-<app>")
if oidc.get("issuerUrl") != "https://box.example.com/auth":
    problems.append(f"auth.methods.oidc.issuerUrl = {oidc.get('issuerUrl')!r}")
if "clientSecret" in oidc:
    problems.append("auth.methods.oidc.clientSecret is in the ConfigMap: the secret belongs in the Secret the pod reads")
if ((methods.get("password") or {}).get("enabled")) is not False:
    problems.append("auth.methods.password is on: the form it shows has no account that can answer it")
server = c.get("server") or {}
if server.get("cacheDir") != "/cache":
    problems.append(f"server.cacheDir = {server.get('cacheDir')!r}, want the emptyDir")
sources = server.get("sources") or []
if [s.get("path") for s in sources] != ["/data"]:
    problems.append(f"server.sources = {[s.get('path') for s in sources]}, want the data contract's one source")
if problems:
    print("; ".join(problems))
PY
)
if [ -n "$fb_problems" ]; then
  rm -f "$fb_file"
  echo "the filebrowser render's config.yaml is not the configuration this chart means: $fb_problems"
  exit 1
fi
rm -f "$fb_file"
# The other branch: no Gateway address means not an OIDC client at all, and the edge's login
# is the only one -- the shape every other app has on such a box.
fb_plain=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml \
  --set apps.filebrowser.enabled=true)
grep -qF 'noauth: true' <<<"$fb_plain" ||
  { echo "the filebrowser render with no provider address has no noauth: nobody could sign in to it"; exit 1; }
grep -qF 'FILEBROWSER_OIDC_CLIENT_SECRET' <<<"$fb_plain" &&
  { echo "the filebrowser render with no provider address mounts a client secret nobody wrote"; exit 1; }
if helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml | grep -ci 'filebrowser' >/dev/null; then
  echo "the default render mentions filebrowser: an opt-in app must render nothing when it is off"
  exit 1
fi
echo "== filebrowser render: sealed config, the provider as its login, no secret in it, noauth without one; nothing when off"

# FileBrowser exits when its provider will not answer at start, and after a reboot the Gateway
# can take over a minute to answer. Its pod waits for the discovery document in an init
# container instead of crash-looping -- on that app only: qui and autobrr retry on their own.
fb_wait_render=$(mktemp)
helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml >"$fb_wait_render"
fb_wait_problems=$(python3 - "$fb_wait_render" <<'PY'
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1], encoding="utf-8")) if d]
sets = {d["metadata"]["name"]: d for d in docs if d.get("kind") == "StatefulSet"}


def inits(name):
    found = sets.get(name)
    if found is None:
        return None
    return found["spec"]["template"]["spec"].get("initContainers") or []


problems = []
fb = inits("filebrowser")
if fb is None:
    problems.append("the catalog render has no filebrowser StatefulSet")
else:
    waits = [c for c in fb if c.get("name") == "wait-for-login"]
    if len(waits) != 1:
        problems.append(f"filebrowser's init containers are {[c.get('name') for c in fb]}, "
                        "want exactly one wait-for-login")
    else:
        container = waits[0]
        args = container.get("args") or []
        if "--issuer=https://box.example.com/auth" not in args:
            problems.append(f"wait-for-login asks {args}, want --issuer=https://box.example.com/auth")
        env = {e.get("name"): e.get("value") for e in container.get("env") or []}
        if env.get("SSL_CERT_DIR") != "/etc/s5n-host-ca":
            problems.append("wait-for-login does not read the box's own root: "
                            f"SSL_CERT_DIR is {env.get('SSL_CERT_DIR')!r}")
        mounted = [m.get("name") for m in container.get("volumeMounts") or []]
        if "host-ca" not in mounted:
            problems.append(f"wait-for-login mounts {mounted} and not the host's root")
for app in ("qui", "autobrr"):
    names = [c.get("name") for c in (inits(app) or [])]
    if "wait-for-login" in names:
        problems.append(f"{app} waits for the login, and it retries on its own (init containers {names})")
print("; ".join(problems))
PY
)
rm -f "$fb_wait_render"
if [ -n "$fb_wait_problems" ]; then
  echo "the filebrowser render's wait for the login is wrong: $fb_wait_problems"
  exit 1
fi
# The other branch, as for the provider itself: with no Gateway address the app is not an
# OIDC client and has no issuer to ask.
fb_nowait=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml \
  --set apps.filebrowser.enabled=true)
grep -q 'wait-for-login' <<<"$fb_nowait" &&
  { echo "a filebrowser box with no provider address renders a wait for the login"; exit 1; }
echo "== filebrowser render: one wait-for-login on its own pod, none on qui or autobrr, none without a provider"

# No app route keeps Envoy's 15s request timeout: a long request (autobrr cleaning a large
# database, an Arr's bulk import) answered 504 by the gateway is cut off in the app too.
# Only the slash redirect, which has no backend, has none to set. The dashboard route is
# checked with its own block: its API rule lifts the timeout, its page rule serves files.
routes=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml |
  awk '/^---/{if(kind=="HTTPRoute" && name != "t-dashboard")print name, refs, zero; kind=""; name=""; refs=0; zero=0}
       /^kind: /{kind=$2} /^  name: /{if(name=="")name=$2}
       /^ *backendRefs:/{refs++} /^ *request: 0s$/{zero++}
       END{if(kind=="HTTPRoute" && name != "t-dashboard")print name, refs, zero}')
[ -n "$routes" ] || { echo "the catalog render has no HTTPRoute"; exit 1; }
while read -r name refs zero; do
  [ "$refs" -gt 0 ] || continue
  [ "$refs" = "$zero" ] ||
    { echo "HTTPRoute ${name}: ${refs} rules send to the app, ${zero} lift Envoy's 15s request timeout"; exit 1; }
done <<<"$routes"
echo "== every app route: no request timeout ($(grep -c . <<<"$routes") routes)"

# A category is a value inside wiring.json only: never an object name, label, port name or
# ConfigMap key. Upper case and "/" are legal in a category and illegal in a Kubernetes
# name, so two renders of the same instances -- old names, and nested mixed case -- must
# produce exactly the same objects. wiring.json still carries the nested paths.
render_objects() { # render_objects <values file>
  helm template t charts/s5n -n seedbox -f "$1" |
    awk '/^kind: /{kind=$2} /^  name: /{print kind "/" $2}'
}
default_objects=$(render_objects charts/s5n/ci/4k-values.yaml)
nested_objects=$(render_objects charts/s5n/ci/nested-values.yaml)
if [ "$default_objects" != "$nested_objects" ]; then
  echo "nested categories changed an object's kind or name:"
  diff <(echo "$default_objects") <(echo "$nested_objects") || true
  exit 1
fi
echo "== nested categories: $(grep -c . <<<"$nested_objects") objects, same kinds and names as the old names"
nested_render=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/nested-values.yaml)
grep -q '/data/downloads/4K/Movies' <<<"$nested_render" ||
  { echo "the nested render does not carry /data/downloads/4K/Movies"; exit 1; }
grep -q '/data/media/4K/TV' <<<"$nested_render" ||
  { echo "the nested render does not carry /data/media/4K/TV"; exit 1; }

# qui keeps an Arr instance per Sonarr and Radarr for ID lookups, and its own test is an Arr
# API call from its pod. The callee's ingress is inverted from the catalog's `calls`, so an
# entry naming neither Arr drops that call without a word -- and on a migrated box the rows
# are already pointed at the release. Every instance is checked.
qui_policy=$(mktemp)
helm template t charts/s5n -n seedbox -f charts/s5n/ci/4k-values.yaml \
  --set apps.qui.enabled=true --set gateway.host=box.example.com >"$qui_policy"
qui_problems=$(python3 - "$qui_policy" <<'PY'
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1], encoding="utf-8")) if d]
policies = {d["metadata"]["name"]: d for d in docs if d.get("kind") == "NetworkPolicy"}
want = ["sonarr-ingress", "sonarr-4k-ingress", "radarr-ingress", "radarr-4k-ingress"]
problems = []
for name in want:
    policy = policies.get(name)
    if policy is None:
        problems.append(f"no {name} in the render")
        continue
    peers = [peer for rule in policy["spec"].get("ingress", []) for peer in (rule.get("from") or [])]
    callers = {((peer.get("podSelector") or {}).get("matchLabels") or {}).get("s5n.io/app") for peer in peers}
    if "qui" not in callers:
        problems.append(f"{name} admits {sorted(c for c in callers if c)} and not qui")
if problems:
    print("; ".join(problems))
PY
)
rm -f "$qui_policy"
if [ -n "$qui_problems" ]; then
  echo "qui's Arr instances: $qui_problems"
  exit 1
fi
echo "== qui render: every Sonarr and Radarr instance admits qui"

# Every app on, both 4K pairs: each instance's ingress admits exactly the apps whose `calls`
# name it, except Flood, whose one client is apps.flood.client rather than a static list.
# The spot list is integrations an operator sets up by hand (an Arr's Connect, a
# second media server, autobrr's usenet action), which nothing in e2e dials.
calls_policy=$(mktemp)
helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
  --set gateway.host=box.example.com >"$calls_policy"
calls_problems=$(python3 - "$calls_policy" charts/s5n/catalog.yaml <<'PY'
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1], encoding="utf-8")) if d]
catalog = yaml.safe_load(open(sys.argv[2], encoding="utf-8"))["apps"]
spot = [("plex", "sonarr-4k"), ("jellyfin", "radarr"), ("qui", "lidarr"), ("jellyfin", "seerr"),
        ("jellyfin", "maintainerr"), ("jellyfin", "bazarr-4k"), ("tautulli", "seerr"),
        ("sabnzbd", "autobrr"), ("prowlarr", "qui"), ("qbittorrent", "prowlarr")]
admitted = {}
for d in docs:
    name = d["metadata"]["name"]
    if d.get("kind") != "NetworkPolicy" or not name.endswith("-ingress"):
        continue
    peers = [peer for rule in d["spec"].get("ingress", []) for peer in (rule.get("from") or [])]
    admitted[name[: -len("-ingress")]] = {
        ((peer.get("podSelector") or {}).get("matchLabels") or {}).get("s5n.io/app") for peer in peers} - {None}
problems = []
# Flood's catalog `calls` names every client it can drive; apps.flood.client admits it to
# the one it does. This render runs rtorrent, so that is the default client here.
flood_client = "rtorrent"
for inst, callers in sorted(admitted.items()):
    app = next((a for a in sorted(catalog, key=len, reverse=True) if inst == a or inst.startswith(a + "-")), None)
    want = {c for c, e in catalog.items() if app in (e.get("calls") or [])}
    want.discard("flood")
    if app == flood_client:
        if "flood" not in callers:
            problems.append(f"{inst} does not admit flood, and apps.flood.client names {flood_client}")
    elif "flood" in callers:
        problems.append(f"{inst} admits flood, and apps.flood.client names {flood_client}")
    if callers - {"flood"} != want:
        problems.append(f"{inst} admits {sorted(callers - {'flood'})}, the catalog says {sorted(want)}")
for callee, caller in spot:
    caller_app = caller.split("-")[0]
    if caller_app not in admitted.get(callee, set()):
        problems.append(f"{callee} does not admit {caller_app}")
if not admitted:
    problems.append("the render has no ingress policies")
print("; ".join(problems))
PY
)
rm -f "$calls_policy"
if [ -n "$calls_problems" ]; then
  echo "catalog calls: $calls_problems"
  exit 1
fi
echo "== all-apps render: every instance admits exactly the apps whose calls name it"

# `box shell` creates its pod at the time, so no catalog entry names it and no pod template
# carries its labels: the toolbox policy and the clients' ingress peers are the whole of what
# admits it. A shell whose policy is missing reaches the internet and no client's API.
shell_render=$(mktemp)
helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml \
  --set gateway.host=box.example.com >"$shell_render"
shell_problems=$(python3 - "$shell_render" <<'PY'
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1], encoding="utf-8")) if d]
policies = {d["metadata"]["name"]: d for d in docs if d.get("kind") == "NetworkPolicy"}
problems = []
toolbox = policies.get("t-toolbox")
shell = {"app.kubernetes.io/instance": "t", "s5n.io/role": "shell"}
if toolbox is None:
    problems.append("the render has no t-toolbox policy")
else:
    if (toolbox["spec"].get("podSelector") or {}).get("matchLabels") != shell:
        problems.append(f"t-toolbox selects {(toolbox['spec'].get('podSelector') or {}).get('matchLabels')}, want {shell}")
    types = set(toolbox["spec"].get("policyTypes") or [])
    if types != {"Ingress", "Egress"}:
        problems.append(f"t-toolbox has policyTypes {sorted(types)}")
    if toolbox["spec"].get("ingress"):
        problems.append("t-toolbox admits ingress rules: nothing may dial a shell")
    egress = toolbox["spec"].get("egress") or []
    if not any(peer.get("ipBlock", {}).get("cidr") == "0.0.0.0/0"
               for rule in egress for peer in (rule.get("to") or [])):
        problems.append("t-toolbox has no route to the internet: rclone and aria2 reach nothing")
    client_ports = {p.get("port") for rule in egress for p in (rule.get("ports") or [])}
    if "http" not in client_ports:
        problems.append(f"t-toolbox reaches no client's API port ({sorted(str(p) for p in client_ports)})")
for app in ("qbittorrent", "transmission"):
    policy = policies.get(f"{app}-ingress")
    if policy is None:
        problems.append(f"the render has no {app}-ingress policy")
        continue
    peers = [peer for rule in policy["spec"].get("ingress", []) for peer in (rule.get("from") or [])]
    if not any((peer.get("podSelector") or {}).get("matchLabels") == shell for peer in peers):
        problems.append(f"{app}-ingress does not admit the shell pod")
print("; ".join(problems))
PY
)
rm -f "$shell_render"
if [ -n "$shell_problems" ]; then
  echo "the shell pod's policies: $shell_problems"
  exit 1
fi
# A rehearsal keeps the lock: the policy is there, and its internet rule is gone.
rehearsal_render=$(mktemp)
helm template t charts/s5n -n seedbox -f charts/s5n/ci/rehearsal-values.yaml \
  --set 'networkPolicy.apiServerCIDRs[0]=10.0.0.1/32' >"$rehearsal_render"
rehearsal_problems=$(python3 - "$rehearsal_render" <<'PY'
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1], encoding="utf-8")) if d]
toolbox = next((d for d in docs if d.get("kind") == "NetworkPolicy"
                and d["metadata"]["name"] == "t-toolbox"), None)
problems = []
if toolbox is None:
    problems.append("a rehearsal render has no t-toolbox policy")
elif any(peer.get("ipBlock", {}).get("cidr") in ("0.0.0.0/0", "::/0")
         for rule in toolbox["spec"].get("egress") or [] for peer in (rule.get("to") or [])):
    problems.append("a rehearsal's shell reaches the internet")
print("; ".join(problems))
PY
)
rm -f "$rehearsal_render"
if [ -n "$rehearsal_problems" ]; then
  echo "the rehearsal shell pod: $rehearsal_problems"
  exit 1
fi
echo "== box shell: no ingress, DNS and the internet, the clients' API ports; a rehearsal keeps only DNS"

# The link-local range is a VPS provider's metadata service (169.254.169.254), so the public
# rule excepts it -- and NodeLocal DNS answers on a link-local address of its own
# (169.254.20.10, 169.254.25.10), which a DNS rule naming only the kube-dns pods would
# leave with no way in. Every egress rule that opens the internet excepts both link-local
# ranges, and every rule admitting kube-dns also admits the range on 53.
ll_render=$(mktemp)
helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
  --set gateway.host=box.example.com --set 'networkPolicy.apiServerCIDRs[0]=10.0.0.1/32' >"$ll_render"
ll_problems=$(python3 - "$ll_render" <<'PY'
import sys, yaml

docs = [d for d in yaml.safe_load_all(open(sys.argv[1], encoding="utf-8")) if d]
link4, link6 = "169.254.0.0/16", "fe80::/10"
dns_ports = {(53, "UDP"), (53, "TCP")}
problems, policies = [], 0
for d in docs:
    if d.get("kind") != "NetworkPolicy" or "Egress" not in (d["spec"].get("policyTypes") or []):
        continue
    policies += 1
    name = d["metadata"]["name"]
    for rule in d["spec"].get("egress") or []:
        peers = rule.get("to") or []
        ports = {(p.get("port"), p.get("protocol", "TCP")) for p in (rule.get("ports") or [])}
        if any(((p.get("podSelector") or {}).get("matchLabels") or {}).get("k8s-app") == "kube-dns"
               for p in peers):
            if not any((p.get("ipBlock") or {}).get("cidr") == link4 for p in peers):
                problems.append(f"{name}: the DNS rule does not admit {link4}, so a NodeLocal DNS answers nobody")
            if not dns_ports <= ports:
                problems.append(f"{name}: the DNS rule does not admit 53 udp and tcp")
        for peer in peers:
            block = peer.get("ipBlock") or {}
            if block.get("cidr") == "0.0.0.0/0" and link4 not in (block.get("except") or []):
                problems.append(f"{name}: the public rule does not except {link4}: a pod reaches the provider's metadata service")
            if block.get("cidr") == "::/0" and link6 not in (block.get("except") or []):
                problems.append(f"{name}: the IPv6 public rule does not except {link6}")
if policies < 2:
    problems.append(f"the render carries {policies} egress policies, want at least the release's and the wiring Job's")
print("; ".join(problems))
PY
)
rm -f "$ll_render"
if [ -n "$ll_problems" ]; then
  echo "egress rules: $ll_problems"
  exit 1
fi
echo "== all-apps render: no egress rule reaches link-local, and DNS still answers on it"

# Jellyfin's first-run window is closed inside its pod: an init container runs the app's own
# image, binds it to loopback and completes the wizard before the app starts, so the route
# carries no /Startup rule to be bypassed in another spelling. The password is mounted by
# that init container alone. The second init container owns the bind address, after the
# wizard on every start: a trap cannot be relied on (SIGKILL runs none), and a start that
# skips the wizard must still clear it, or the app binds loopback for good.
jf_render=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml)
jf=$(awk 'BEGIN{RS="\n---\n"} /kind: StatefulSet/ && /\n  name: jellyfin\n/ {print; exit}' <<<"$jf_render")
[ -n "$jf" ] || { echo "the catalog render has no jellyfin StatefulSet"; exit 1; }
grep -q 'name: startup-wizard' <<<"$jf" ||
  { echo "jellyfin's pod has no startup-wizard init container"; exit 1; }
grep -q '<LocalNetworkAddresses><string>127.0.0.1</string></LocalNetworkAddresses>' <<<"$jf" ||
  { echo "the wizard's server is not bound to loopback: a pod-network peer could reach the open wizard"; exit 1; }
jf_inits=$(awk '/^      initContainers:/{f=1; next} /^      containers:/{f=0} f && /^        - name: /{print $3}' <<<"$jf")
[ "$jf_inits" = "$(printf 'startup-wizard\nseed')" ] ||
  { echo "jellyfin's init containers are '$(tr '\n' ' ' <<<"$jf_inits")': the wizard runs first and seed, which owns the bind address, runs last"; exit 1; }
if grep -q 'value: /Startup' <<<"$jf_render" || grep -q 'value: /Library/VirtualFolders' <<<"$jf_render"; then
  echo "an HTTPRoute rule names a Jellyfin first-run prefix: the window is closed in the pod, not at the edge"
  exit 1
fi
jf_init_keys=$(awk '/^      initContainers:/{f=1} /^      containers:/{f=0} f && /^            - name: keys$/' <<<"$jf")
jf_main_keys=$(awk '/^      containers:/{f=1} f && /^            - name: keys$/' <<<"$jf")
[ -n "$jf_init_keys" ] ||
  { echo "the wizard's init container does not mount the person's password"; exit 1; }
[ -z "$jf_main_keys" ] ||
  { echo "the jellyfin app container mounts the person's password"; exit 1; }
# A box naming no proxy still gets the container that writes the bind address: it is the
# only writer of that element.
jf_noproxy_render=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml \
  --set-json 'apps.jellyfin.knownProxies=[]')
jf_noproxy=$(awk 'BEGIN{RS="\n---\n"} /kind: StatefulSet/ && /\n  name: jellyfin\n/ {print; exit}' <<<"$jf_noproxy_render")
[ -n "$jf_noproxy" ] || { echo "the render with no knownProxies has no jellyfin StatefulSet"; exit 1; }
grep -q 'name: seed' <<<"$jf_noproxy" ||
  { echo "a box with no knownProxies renders no seed container: nothing would clear the bind address"; exit 1; }
grep -qF '\"knownProxies\":[]' <<<"$jf_noproxy" ||
  { echo "a box with no knownProxies does not render an empty knownProxies list"; exit 1; }
echo "== jellyfin: the wizard runs in an init container on loopback, seed owns the bind address after it, the app container never sees its password"

# Netronome's configuration is one config.toml the chart owns, written by an init container as the
# app's user: a ConfigMap's mount point on the config claim is created root's, and a migrated tree
# belongs to the seedbox's user. The file's content is internal/netconf's test; this checks the
# values the chart passes it, that no ConfigMap is mounted over the claim, and the public readiness
# route that reads the database.
net=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml)
for want in '- name: seed' '--settings=' '\"port\":7575' '\"baseUrl\":\"/netronome\"' \
            '\"database\":\"/config/netronome.db\"' '--config=/config/config.toml' '- name: HOME' \
            'path: /netronome/api/auth/status'; do
  grep -qF -- "$want" <<<"$net" || { echo "the netronome render has no ${want}"; exit 1; }
done
if grep -qF 'name: netronome-config' <<<"$net"; then
  echo "the netronome render mounts a ConfigMap over the config claim: its mount point would be root's"
  exit 1
fi
grep -qF 'mountPath: /data' <<<"$net" ||
  { echo "the netronome render does not mount the data contract at /data"; exit 1; }
if helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml | grep -ci 'netronome' >/dev/null; then
  echo "the default render mentions netronome: an opt-in app must render nothing when it is off"
  exit 1
fi
echo "== netronome render: one init container writes the config claim's file, its own prefix, its own login off, the public readiness route; nothing when off"

# apps.<app>.route takes one app's web route off the Gateway: its workload, Service and
# callers inside the release stay, and nothing on the box opens its page. An absent key is
# on, and an app with instances takes the key once, for every instance it has.
route_objects() { # route_objects <values file> [helm args...]: kind/name of every object
  local values=$1
  shift
  helm template t charts/s5n -n seedbox -f "$values" "$@" |
    awk '/^kind: /{kind=$2} /^  name: /{print kind "/" $2}'
}
has_object() { # has_object <kind/name> <objects>
  grep -qxF -- "$1" <<<"$2"
}
routed=$(route_objects charts/s5n/ci/4k-values.yaml)
has_object HTTPRoute/qbittorrent "$routed" ||
  { echo "an app with no route key has no HTTPRoute: absent must mean on"; exit 1; }
has_object HTTPRoute/qbittorrent "$(route_objects charts/s5n/ci/4k-values.yaml --set apps.qbittorrent.route=true)" ||
  { echo "apps.qbittorrent.route=true rendered no HTTPRoute"; exit 1; }
unrouted=$(route_objects charts/s5n/ci/4k-values.yaml --set apps.qbittorrent.route=false)
has_object HTTPRoute/qbittorrent "$unrouted" &&
  { echo "apps.qbittorrent.route=false still renders its HTTPRoute"; exit 1; }
has_object StatefulSet/qbittorrent "$unrouted" ||
  { echo "apps.qbittorrent.route=false removed its workload: only the web route comes off"; exit 1; }
# An app with instances: one key, every instance. The workloads stay, every route goes.
instances=$(route_objects charts/s5n/ci/4k-values.yaml --set apps.sonarr.route=false)
for want in HTTPRoute/sonarr HTTPRoute/sonarr-4k; do
  has_object "$want" "$instances" &&
    { echo "apps.sonarr.route=false still renders ${want#*/}"; exit 1; }
done
for want in StatefulSet/sonarr StatefulSet/sonarr-4k; do
  has_object "$want" "$instances" ||
    { echo "apps.sonarr.route=false removed ${want#*/}: every instance keeps its workload"; exit 1; }
done
# A host of its own is a route's plumbing: unpublished, the name is claimed nowhere.
hosted=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml \
  --set apps.jellyfin.route=false)
case "$(route_objects charts/s5n/ci/catalog-values.yaml --set apps.jellyfin.route=false)" in
  *HTTPRoute/jellyfin*) echo "apps.jellyfin.route=false still renders its HTTPRoute"; exit 1 ;;
esac
grep -q 'jellyfin.box.example.com' <<<"$hosted" &&
  { echo "apps.jellyfin.route=false still names jellyfin.box.example.com: an unpublished app claims no host"; exit 1; }
# The Gateway is no longer admitted to that app's pod; its callers and the wiring Job are.
route_policy=$(mktemp)
helm template t charts/s5n -n seedbox -f charts/s5n/ci/4k-values.yaml \
  --set apps.qbittorrent.route=false >"$route_policy"
policy_problems=$(python3 - "$route_policy" <<'PY'
import sys, yaml
docs = [d for d in yaml.safe_load_all(open(sys.argv[1], encoding="utf-8")) if d]
policy = next((d for d in docs if d.get("kind") == "NetworkPolicy"
               and d["metadata"]["name"] == "qbittorrent-ingress"), None)
if policy is None:
    sys.exit("the unpublished qBittorrent render has no ingress policy")
peers = [peer for rule in policy["spec"].get("ingress", []) for peer in (rule.get("from") or [])]
problems = []
if any(peer.get("namespaceSelector") for peer in peers):
    problems.append("the Gateway's proxy is still admitted to a pod with no route")
if not any(((peer.get("podSelector") or {}).get("matchLabels") or {}).get("s5n.io/role") == "wiring"
           for peer in peers):
    problems.append("the wiring Job is no longer admitted: nothing could configure the app")
print("; ".join(problems))
PY
)
rm -f "$route_policy"
if [ -n "$policy_problems" ]; then
  echo "an unpublished app's NetworkPolicy is wrong: $policy_problems"
  exit 1
fi
# Nothing left to admit is an empty list: a `from` with no source, or a null, admits everyone.
lonely=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml \
  --set apps.netronome.enabled=true --set apps.netronome.route=false --set wiring.enabled=false \
  -s templates/networkpolicy.yaml | awk '/name: netronome-ingress/,/^---/')
if ! grep -qE '^  ingress:$' <<<"$lonely" || ! grep -qxE '^    \[\]$' <<<"$lonely"; then
  echo "an unpublished app with no caller renders no empty ingress list: its policy would admit everyone"
  exit 1
fi
echo "== apps.<app>.route: absent and true publish, false takes the route, the host and the Gateway's admission; workloads stay"
# Deluge is two processes from one image: the daemon holds the peer port and the web UI
# serves the Service, so the probes and the http port are on the web container. The daemon's
# RPC port is on the pod network whichever switch is set -- autobrr's downloader dials it --
# and the desktop client's node port and account exist only with the switch.
dl_on=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml)
dl_off=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml \
  --set apps.deluge.thinClient.enabled=false)
dl_no_autobrr=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/catalog-values.yaml \
  --set apps.autobrr.enabled=false)
# The init container's settings are one JSON object, rendered as a quoted YAML string.
for want in 'name: deluge-daemon' 'nodePort: 30084' '\"thinClient\":true' \
            '/etc/s5n/keys/deluge-thin-client-password' 'deluge-thin-client-password' \
            '\"thinUser\":' '\"autobrr\":true' '/etc/s5n/keys/deluge-autobrr-password'; do
  grep -qF -- "$want" <<<"$dl_on" || { echo "the deluge render with the thin client on has no ${want}"; exit 1; }
done
# The peer Service is the app's on either switch, on the granted port, both protocols.
for want in 'name: deluge-peers' 'nodePort: 30083' 'protocol: UDP'; do
  grep -qF -- "$want" <<<"$dl_off" || { echo "the deluge render has no ${want}"; exit 1; }
done
if grep -qF 'name: deluge-daemon' <<<"$dl_off"; then
  echo "the deluge render with the thin client off still exposes the daemon's port"
  exit 1
fi
for want in 'deluge-thin-client-password' '\"thinClient\":true'; do
  if grep -qF -- "$want" <<<"$dl_off"; then
    echo "the deluge render with the thin client off still names ${want}"
    exit 1
  fi
done
grep -qF -- '\"thinUser\":' <<<"$dl_off" ||
  { echo "the deluge render with the thin client off does not name the account any more: a line it left would stay in auth"; exit 1; }
# autobrr's account is autobrr's: neither it nor its password renders when autobrr is off.
for want in '\"autobrr\":true' '/etc/s5n/keys/deluge-autobrr-password'; do
  if grep -qF -- "$want" <<<"$dl_no_autobrr"; then
    echo "the deluge render with autobrr off still names ${want}"
    exit 1
  fi
done
dl_python=$(printf '%s' "$dl_on" | python3 -c 'import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
set_ = [d for d in docs if d.get("kind") == "StatefulSet" and d["metadata"]["name"] == "deluge"]
problems = []
if len(set_) != 1:
    problems.append("no deluge StatefulSet")
else:
    pod = set_[0]["spec"]["template"]["spec"]
    containers = {c["name"]: c for c in pod["containers"]}
    if set(containers) != {"deluge", "web"}:
        problems.append("containers are %s, want the daemon and the web UI" % sorted(containers))
    daemon = containers.get("deluge", {})
    web = containers.get("web", {})
    for probe in ("readinessProbe", "startupProbe", "livenessProbe"):
        if probe in daemon:
            problems.append("the daemon carries %s: it serves no HTTP" % probe)
        if probe not in web:
            problems.append("the web UI carries no %s" % probe)
    if any(p.get("name") == "http" for p in daemon.get("ports", [])):
        problems.append("the daemon declares the http port the web UI serves")
    if not any(p.get("name") == "daemon" and p.get("containerPort") == 58846 for p in daemon.get("ports", [])):
        problems.append("the daemon does not declare its RPC port on the pod network")
    if not any(p.get("name") == "http" and p.get("containerPort") == 8112 for p in web.get("ports", [])):
        problems.append("the web UI does not declare port 8112 as http")
    if web.get("command") != ["/usr/local/bin/deluge-web"]:
        problems.append("the web container command is %r" % (web.get("command"),))
svc = [d for d in docs if d.get("kind") == "Service" and d["metadata"]["name"] == "deluge"]
if len(svc) != 1:
    problems.append("no deluge Service")
elif not any(p.get("name") == "daemon" and p.get("port") == 58846 for p in svc[0]["spec"]["ports"]):
    problems.append("the deluge Service carries no daemon port: autobrr dials deluge:58846")
if problems:
    sys.exit("; ".join(["deluge:"] + problems))
')
[ -z "$dl_python" ] || { echo "$dl_python"; exit 1; }
# With the desktop switch off the daemon's RPC port admits autobrr's pods alone; with it on,
# the node port carries packets no podSelector matches, so the rule admits every source and
# the daemon account is the control.
dl_policy=$(printf '%s' "$dl_off" | python3 -c 'import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
policy = next((d for d in docs if d.get("kind") == "NetworkPolicy" and d["metadata"]["name"] == "deluge-ingress"), None)
if policy is None:
    sys.exit("the deluge render has no ingress policy")
rules = [rule for rule in policy["spec"].get("ingress", [])
         if any(p.get("port") == "daemon" for p in rule.get("ports") or [])]
if len(rules) != 1:
    sys.exit("the deluge policy has %d daemon rules, want one" % len(rules))
peers = rules[0].get("from") or []
if [((peer.get("podSelector") or {}).get("matchLabels") or {}).get("s5n.io/app") for peer in peers] != ["autobrr"]:
    sys.exit("the daemon rule admits %r, want autobrr alone" % (peers,))
')
[ -z "$dl_policy" ] || { echo "$dl_policy"; exit 1; }
dl_open=$(printf '%s' "$dl_on" | python3 -c 'import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
policy = next((d for d in docs if d.get("kind") == "NetworkPolicy" and d["metadata"]["name"] == "deluge-ingress"), None)
if policy is None:
    sys.exit("the deluge render has no ingress policy")
rules = [rule for rule in policy["spec"].get("ingress", [])
         if any(p.get("port") == "daemon" for p in rule.get("ports") or [])]
if len(rules) != 1:
    sys.exit("the deluge policy has %d daemon rules, want one" % len(rules))
if rules[0].get("from"):
    sys.exit("the daemon rule still names peers %r: a desktop packet matches none" % (rules[0]["from"],))
')
[ -z "$dl_open" ] || { echo "$dl_open"; exit 1; }
# Rendered first, then searched: grep -q in the pipe would close it on helm, and the if
# would read the SIGPIPE as "not found".
default_render=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml)
if grep -qi 'deluge' <<<"$default_render"; then
  echo "the default render mentions deluge: an opt-in app must render nothing when it is off"
  exit 1
fi
echo "== deluge render: the daemon's RPC port is the Service's, autobrr alone dials it until the desktop switch opens it; the web UI serves the route, and the switch's node port and account render only with it"
# A granted port is the grant's; whether it is a Service on the node is the user's
# (apps.<app>.<block>.enabled, open for every peer and sync port and closed for Deluge's
# daemon). Closed renders no Service for that block at all, so a box that never needed the
# port answers nothing there; the port stays the app's own, and the release's own ClusterIP
# path -- autobrr's daemon port on Deluge's Service -- is untouched.
port_defaults=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml \
  --set login=example --set apps.deluge.enabled=true --set apps.deluge.torrent.port=30079)
grep -qF 'name: deluge-peers' <<<"$port_defaults" ||
  { echo "a granted peer port renders no Service without a switch: the default must be open"; exit 1; }
if grep -qF 'name: deluge-daemon' <<<"$port_defaults"; then
  echo "Deluge's daemon Service renders without its switch: the desktop client's port starts closed"
  exit 1
fi
all_peers=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml)
for app in qbittorrent transmission rtorrent deluge; do
  closed=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
    --set apps."$app".torrent.enabled=false)
  grep -A12 -F "name: ${app}-peers" <<<"$all_peers" | grep -F 'ipFamilyPolicy: PreferDualStack' >/dev/null ||
    { echo "${app}-peers takes no IPv6 peers on a dual-stack cluster"; exit 1; }
  if grep -qF "name: ${app}-peers" <<<"$closed"; then
    echo "apps.${app}.torrent.enabled=false still renders ${app}-peers"
    exit 1
  fi
  for other in qbittorrent transmission rtorrent deluge; do
    [ "$other" = "$app" ] && continue
    grep -qF "name: ${other}-peers" <<<"$closed" ||
      { echo "closing ${app}'s port took ${other}'s Service with it"; exit 1; }
  done
done
# The number is the app's own on either switch: peers learn it from the tracker, so closing
# the Service must not move the port the client listens on.
closed_qbt=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml \
  --set apps.qbittorrent.torrent.enabled=false)
if ! grep -qF 'name: QBT_TORRENTING_PORT' <<<"$closed_qbt" ||
  ! grep -qF 'value: "30080"' <<<"$closed_qbt"; then
  echo "apps.qbittorrent.torrent.enabled=false moved the peer port the app listens on"
  exit 1
fi
# A closed port is closed to the cluster too: the rule that admits every source on the
# granted port exists while its node Service does, and a pod on another box is no less a
# stranger. Each template branch that writes such a rule is checked.
peer_rule_problem() { # peer_rule_problem <render> <policy> <port> <open|closed>
  printf '%s' "$1" | python3 -c 'import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
policy = next((d for d in docs if d.get("kind") == "NetworkPolicy" and d["metadata"]["name"] == sys.argv[1]), None)
if policy is None:
    sys.exit("no " + sys.argv[1])
rules = [rule for rule in policy["spec"].get("ingress") or []
         if any(p.get("port") == sys.argv[2] for p in rule.get("ports") or [])]
if sys.argv[3] == "open":
    if len(rules) != 1:
        sys.exit("%s has %d rules on %s, want the one that admits a peer from outside" % (sys.argv[1], len(rules), sys.argv[2]))
    if rules[0].get("from"):
        sys.exit("%s names sources on %s: a peer off this box matches none of them" % (sys.argv[1], sys.argv[2]))
elif rules:
    sys.exit("%s admits every source on %s while the port is closed" % (sys.argv[1], sys.argv[2]))
' "$2" "$3" "$4"
}
qbt_open=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml)
problem=$(peer_rule_problem "$qbt_open" qbittorrent-ingress bt-tcp open)
[ -z "$problem" ] || { echo "$problem"; exit 1; }
problem=$(peer_rule_problem "$closed_qbt" qbittorrent-ingress bt-tcp closed)
[ -z "$problem" ] || { echo "$problem: apps.qbittorrent.torrent.enabled=false"; exit 1; }
closed_rt=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
  --set apps.rtorrent.torrent.enabled=false)
problem=$(peer_rule_problem "$closed_rt" rtorrent-ingress bt-tcp closed)
[ -z "$problem" ] || { echo "$problem: apps.rtorrent.torrent.enabled=false"; exit 1; }

echo "== apps.rtorrent.dht: on by default, the peer port and the bootstrap routers; off is disable and nothing else"
# rtorrent_dht <render>: the rc's dht.* lines, in order, as one line each.
rtorrent_dht() {
  printf '%s' "$1" | python3 -c 'import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
cm = next(d for d in docs if d.get("kind") == "ConfigMap" and d["metadata"]["name"] == "rtorrent-rc")
for line in cm["data"]["rtorrent.rc"].splitlines():
    if line.strip().startswith("dht."):
        print(line.strip())
'
}
rt_port=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
  | python3 -c 'import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
svc = next(d for d in docs if d.get("kind") == "Service" and d["metadata"]["name"] == "rtorrent-peers")
print(next(p["port"] for p in svc["spec"]["ports"] if p["protocol"] == "UDP"))')
dht_on=$(rtorrent_dht "$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml)")
grep -qx 'dht.mode.set = auto' <<<"$dht_on" || { echo "DHT is not on by default: $dht_on"; exit 1; }
grep -qx "dht.override_port.set = $rt_port" <<<"$dht_on" \
  || { echo "DHT is not on the UDP peer port $rt_port: $dht_on"; exit 1; }
[ "$(printf '%s\n' "$dht_on" | grep -c '^dht.add_node = ')" -ge 1 ] || { echo "DHT has no bootstrap node: $dht_on"; exit 1; }
dht_off=$(rtorrent_dht "$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
  --set apps.rtorrent.dht=false)")
[ "$dht_off" = 'dht.mode.set = disable' ] || { echo "apps.rtorrent.dht=false renders: $dht_off"; exit 1; }

closed_sync=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
  --set apps.syncthing.sync.enabled=false)
problem=$(peer_rule_problem "$closed_sync" syncthing-ingress sync-tcp closed)
[ -z "$problem" ] || { echo "$problem: apps.syncthing.sync.enabled=false"; exit 1; }
closed_dl=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
  --set apps.deluge.thinClient.enabled=false)
if grep -qF 'name: deluge-daemon' <<<"$closed_dl"; then
  echo "apps.deluge.thinClient.enabled=false still renders the daemon's node Service"
  exit 1
fi
grep -qF 'name: deluge-peers' <<<"$closed_dl" ||
  { echo "the thin client's switch took Deluge's peer Service with it"; exit 1; }
dl_cluster=$(printf '%s' "$closed_dl" | python3 -c 'import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
svc = [d for d in docs if d.get("kind") == "Service" and d["metadata"]["name"] == "deluge"]
if len(svc) != 1:
    sys.exit("the deluge render with the thin client off carries %d deluge Services, want the ClusterIP one" % len(svc))
if svc[0]["spec"]["type"] != "ClusterIP":
    sys.exit("the deluge Service is a %s with the thin client off: only the node Service comes off" % svc[0]["spec"]["type"])
if not any(p.get("name") == "daemon" and p.get("port") == 58846 for p in svc[0]["spec"]["ports"]):
    sys.exit("the thin client off took the daemon port autobrr dials from the ClusterIP Service")
')
[ -z "$dl_cluster" ] || { echo "$dl_cluster"; exit 1; }
if grep -qF 'name: syncthing-sync' <<<"$closed_sync"; then
  echo "apps.syncthing.sync.enabled=false still renders syncthing-sync"
  exit 1
fi
grep -qF -- '\"syncPort\":30081' <<<"$closed_sync" ||
  { echo "apps.syncthing.sync.enabled=false took the sync port the app listens on"; exit 1; }
echo "== apps.<app>.<block>.enabled: a closed granted port renders no node Service, keeps the app's own port and the release's ClusterIP path; peer and sync ports start open, Deluge's daemon port closed"

# An app's web route is a fact the Job needs: apps.<app>.route=false means the Gateway
# publishes no address for it, so wiring.json says so and the Job hands out none. The
# addresses stay in the config, so turning the route back on needs no values change. A
# release that runs none of those apps carries no key at all: a released s5n image
# reads this config strictly, and one it did not ship would fail the Job.
routes_json() { # routes_json <values file> [helm args...]: this render's Job config
  local values=$1; shift
  helm template t charts/s5n -n seedbox -f "$values" \
    --set gateway.host=box.example.com "$@" -s templates/wiring.yaml |
    awk '/^  wiring.json: \|/ {on=1; next} on && !/^    / {on=0} on' # to the end: see wiring_json
}
routes_off=$(routes_json charts/s5n/ci/catalog-values.yaml --set apps.seerr.route=false \
  --set apps.jellyfin.route=false --set apps.sabnzbd.route=false)
ROUTES_OFF="$routes_off" python3 - <<'PY' || exit 1
import json, os, sys
cfg = json.loads(os.environ["ROUTES_OFF"])
routes = cfg.get("routes")
if not isinstance(routes, dict):
    sys.exit("wiring.json carries no routes, so the Job cannot know which apps it may name an address for")
if sorted(routes) != ["jellyfin", "sabnzbd", "seerr"]:
    sys.exit(f"wiring.json routes names {sorted(routes)}, want the apps whose address the Job prints")
for app in ("seerr", "jellyfin", "sabnzbd"):
    if routes[app] is not False:
        sys.exit(f"apps.{app}.route is off and wiring.json routes names it {routes[app]!r}")
if not cfg["seerrs"][0].get("publicUrl"):
    sys.exit("the unpublished render dropped Seerr's publicUrl: turning its route back on would need a values change")
if not cfg["jellyfin"].get("url") or not cfg["sabnzbd"].get("url"):
    sys.exit("the unpublished render dropped an app's address")
PY
routes_on=$(routes_json charts/s5n/ci/catalog-values.yaml)
ROUTES_ON="$routes_on" python3 - <<'PY' || exit 1
import json, os, sys
routes = json.loads(os.environ["ROUTES_ON"]).get("routes") or {}
unpublished = sorted(app for app, on in routes.items() if on is not True)
if unpublished:
    sys.exit(f"a render with no route off publishes {unpublished} as unpublished")
PY
routes_default=$(routes_json charts/s5n/ci/default-values.yaml --set apps.seerr.enabled=false)
ROUTES_DEFAULT="$routes_default" python3 - <<'PY' || exit 1
import json, os, sys
if "routes" in json.loads(os.environ["ROUTES_DEFAULT"]):
    sys.exit("a release that runs none of the apps names a routes key the shipped s5n image may not read")
PY
echo "== apps.<app>.route: wiring.json carries the printed apps' state, false only where the Gateway publishes none"

# The dashboard is on by default: the default render carries the ConfigMap, Deployment,
# Service, route, Role and NetworkPolicy, and a render that turns it off carries none of
# them. On, it is one pod serving the page and the API: a route whose API rule has no
# request timeout (the status stream is one connection) and whose page rule goes to the
# same Service, and the API's own policy. The API reads each app's status from its
# Service's EndpointSlices, so its Role is endpointslices get/list/watch and nothing else,
# no app's policy admits it, and its only egress is the API server. The page's files are
# in the s5n image, so the one pod serves them.
default_dashboard_objects=$(route_objects charts/s5n/ci/default-values.yaml)
for want in ConfigMap/t-dashboard Deployment/t-dashboard-api Service/t-dashboard-api \
            HTTPRoute/t-dashboard Role/t-dashboard-api NetworkPolicy/t-dashboard-api; do
  has_object "$want" "$default_dashboard_objects" ||
    { echo "the default render has no ${want}: the dashboard is on by default"; exit 1; }
done
if grep -qi dashboard <<<"$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/default-values.yaml \
  --set dashboard.enabled=false)"; then
  echo "dashboard.enabled=false still renders the dashboard"; exit 1
fi
dash=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/dashboard-values.yaml \
  --set 'networkPolicy.apiServerCIDRs[0]=10.0.0.1/32')
for want in 'name: t-dashboard-api' 'value: /api/box/' 'request: 0s' \
            's5n.io/role: dashboard-api' \
            'automountServiceAccountToken: true' 'serviceAccountName: t-dashboard-api' \
            'apiGroups: ["discovery.k8s.io"]' '"theme": "s5n"'; do
  grep -qF -- "$want" <<<"$dash" || { echo "the dashboard render has no ${want}"; exit 1; }
done
printf '%s' "$dash" | python3 -c '
import sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
problems = []
route = next((d for d in docs if d["kind"] == "HTTPRoute"
              and d["metadata"]["name"] == "t-dashboard"), None)
if route is None:
    problems.append("no dashboard route")
else:
    rules = route["spec"]["rules"]
    got = [((r["matches"][0]["path"])["value"], r["backendRefs"][0]["name"]) for r in rules]
    want = [("/api/box/", "t-dashboard-api"), ("/", "t-dashboard-api")]
    if got != want:
        problems.append("the route sends %r, want %r" % (got, want))
for d in docs:
    if d["kind"] in ("Deployment", "Service", "NetworkPolicy") and d["metadata"]["name"] == "t-dashboard":
        problems.append("the page has its own %s: one pod serves it" % d["kind"])
if problems:
    print("; ".join(problems)); sys.exit(1)
' || exit 1
dashboard_check() { # dashboard_check <label> [helm args...]: the list and the policies agree
  helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
    --set 'networkPolicy.apiServerCIDRs[0]=10.0.0.1/32' "${@:2}" | LABEL="$1" python3 -c '
import json, os, sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
cm = next(d for d in docs if d["kind"] == "ConfigMap" and d["metadata"]["name"] == "t-dashboard")
doc = json.loads(cm["data"]["apps.json"])
apps = doc["apps"]
problems = []
ids = [a["id"] for a in apps]
if len(ids) != len(set(ids)):
    problems.append("two rows share an id")
if not doc.get("theme"):
    problems.append("the list carries no theme")
services = {d["metadata"]["name"] for d in docs if d["kind"] == "Service"}
images = {}
for d in docs:
    if d["kind"] == "StatefulSet":
        c = d["spec"]["template"]["spec"]["containers"][0]
        images[d["metadata"]["name"]] = c["image"]
for d in docs:
    if d["kind"] != "NetworkPolicy":
        continue
    for rule in d["spec"].get("ingress") or []:
        for peer in rule.get("from") or []:
            if (peer.get("podSelector") or {}).get("matchLabels", {}).get("s5n.io/role") == "dashboard-api":
                problems.append("%s admits the API, which reads status from Kubernetes and dials no app" % d["metadata"]["name"])
api = next((d for d in docs if d["kind"] == "Deployment" and d["metadata"]["name"] == "t-dashboard-api"), None)
if api is None:
    problems.append("the API has no Deployment")
else:
    pod = api["spec"]["template"]["spec"]
    container = pod["containers"][0]
    mounts = {m["name"]: m for m in container.get("volumeMounts") or []}
    m = mounts.get("attention")
    if m is None:
        problems.append("the API does not mount the attention record")
    elif m.get("mountPath") != "/etc/s5n/dashboard/attention" or not m.get("readOnly"):
        problems.append("the attention mount is %r, want a read-only /etc/s5n/dashboard/attention" % m)
    volumes = {v["name"]: v for v in pod.get("volumes") or []}
    v = volumes.get("attention") or {}
    cm = v.get("configMap") or {}
    if cm.get("name") != "t-attention" or cm.get("optional") is not True:
        problems.append("the attention volume is %r, want t-attention optional: box creates it later" % v)
    if "--notices=/etc/s5n/dashboard/attention/notices.json" not in (container.get("args") or []):
        problems.append("the API is not pointed at the attention record")
role = next((d for d in docs if d["kind"] == "Role" and d["metadata"]["name"] == "t-dashboard-api"), None)
if role is None:
    problems.append("the API has no Role")
else:
    rules = role.get("rules") or []
    if len(rules) != 1:
        problems.append("the API Role has %d rules, want one" % len(rules))
    else:
        rule = rules[0]
        if (sorted(rule.get("apiGroups") or []) != ["discovery.k8s.io"]
                or sorted(rule.get("resources") or []) != ["endpointslices"]
                or sorted(rule.get("verbs") or []) != ["get", "list", "watch"]
                or set(rule) - {"apiGroups", "resources", "verbs"}):
            problems.append("the API Role is not endpointslices get/list/watch alone: %r" % rule)
policy = next((d for d in docs if d["kind"] == "NetworkPolicy" and d["metadata"]["name"] == "t-dashboard-api"), None)
if policy is None:
    problems.append("the API has no NetworkPolicy")
else:
    if not policy["spec"].get("ingress"):
        problems.append("the API policy admits no Gateway")
    egress = policy["spec"].get("egress") or []
    if not egress:
        problems.append("the API policy has no egress: it could not read the API server")
    for rule in egress:
        peers = rule.get("to") or []
        if not peers:
            problems.append("an egress rule of the API policy admits every destination")
        for peer in peers:
            if list(peer) != ["ipBlock"] or (peer.get("ipBlock") or {}).get("cidr") != "10.0.0.1/32":
                problems.append("the API egress reaches %r, want the API server alone" % peer)
        ports = {(p.get("port"), p.get("protocol")) for p in rule.get("ports") or []}
        if not ports or ports - {(443, "TCP"), (6443, "TCP")}:
            problems.append("the API egress opens %r, want the API server ports" % sorted(ports))
for a in apps:
    if a.get("service") not in services:
        problems.append("%s watches %r, which is no Service in the render" % (a["id"], a.get("service")))
    if "probe" in a:
        problems.append("%s carries a probe address, so the API would dial it" % a["id"])
    image = images.get(a["id"], "")
    tag = image.split("@")[0].rsplit(":", 1)[-1] if ":" in image.split("@")[0].rsplit("/", 1)[-1] else ""
    if image and tag and a.get("version") != tag:
        problems.append("%s says %r, its StatefulSet runs %r" % (a["id"], a.get("version"), tag))
if not {"sonarr-4k", "radarr-4k"} <= set(ids):
    problems.append("the second Arr instances are missing")
if problems:
    print("the dashboard (%s): %s" % (os.environ["LABEL"], "; ".join(problems))); sys.exit(1)
' || exit 1
}
dashboard_check "all apps"
dashboard_check "a tag pin" --set apps.sonarr.image.tag=9.9.9
digest_version=$(helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
    --set 'networkPolicy.apiServerCIDRs[0]=10.0.0.1/32' \
    --set apps.sonarr.image.digest=sha256:0000000000000000000000000000000000000000000000000000000000000000 |
  python3 -c '
import json, sys, yaml
docs = [d for d in yaml.safe_load_all(sys.stdin) if d]
cm = next(d for d in docs if d["kind"] == "ConfigMap" and d["metadata"]["name"] == "t-dashboard")
print(next(a.get("version", "-") for a in json.loads(cm["data"]["apps.json"])["apps"] if a["id"] == "sonarr"))')
[ "$digest_version" = - ] || { echo "a digest-only pin still names a version ($digest_version)"; exit 1; }
echo "== dashboard: on by default; one pod serves the page and the API, status comes from EndpointSlices under a get/list/watch Role, no app admits the API, its egress is the API server, the attention record is an optional read-only mount, and off renders none of it"

# Every config init container's settings are the chart's JSON, decoded strictly by the
# app's seeder at pod start. s5n seed --check decodes each rendered container's settings,
# with stand-in secrets: a template key the seeder does not know, a wrong type or a missing
# required setting fails here rather than in the pod. A secret path anywhere in
# the settings needs the keys mount, and every root the container names is one it mounts.
# The release validates a copy of the chart with no Go tree beside it; that copy differs
# from the tree only in s5n's image tag and digest, and the tree's chart job ran this.
if [ ! -f go.mod ]; then
  echo "== seed: not checked, no Go tree here (the release's chart copy)"
  exit 0
fi
seed_bin=$(mktemp -d)
trap 'rm -rf "$seed_bin"' EXIT
go build -o "$seed_bin/s5n" ./cmd/s5n
helm template t charts/s5n -n seedbox -f charts/s5n/ci/all-apps-values.yaml \
    --set gateway.host=box.example.com |
  SEED_BIN="$seed_bin/s5n" SEED_TMP="$seed_bin" python3 -c '
import json, os, subprocess, sys, yaml
KEYS = "/etc/s5n/keys/"
def strings(v):
    if isinstance(v, str): yield v
    elif isinstance(v, dict):
        for x in v.values(): yield from strings(x)
    elif isinstance(v, list):
        for x in v: yield from strings(x)
def swap(v, keys):
    if isinstance(v, str) and v.startswith(KEYS):
        p = os.path.join(keys, v[len(KEYS):].replace("/", "_"))
        with open(p, "w") as f: f.write("Standin-Secret-0123456789abcdef\n")
        return p
    if isinstance(v, dict): return {k: swap(x, keys) for k, x in v.items()}
    if isinstance(v, list): return [swap(x, keys) for x in v]
    return v
problems, seen = [], set()
for doc in yaml.safe_load_all(sys.stdin):
    if not doc or doc.get("kind") not in ("Deployment", "StatefulSet", "Job"): continue
    name = doc["metadata"]["name"]
    for c in doc["spec"]["template"]["spec"].get("initContainers") or []:
        if c["name"] != "seed": continue
        app, args = c["args"][1], c["args"][2:]
        where = "%s (%s)" % (name, app)
        seen.add(app)
        settings = json.loads(next(a for a in args if a.startswith("--settings="))[len("--settings="):])
        roots = dict(a[len("--root="):].split("=", 1) for a in args if a.startswith("--root="))
        roots.setdefault("config", "/config")
        mounts = {m["mountPath"] for m in c.get("volumeMounts") or []}
        if any(s.startswith(KEYS) for s in strings(settings)) and KEYS.rstrip("/") not in mounts:
            problems.append("%s: a setting names a key file, and the keys Secret is not mounted" % where)
        for root, path in roots.items():
            if path not in mounts:
                problems.append("%s: root %s=%s is not a mount" % (where, root, path))
        base = os.path.join(os.environ["SEED_TMP"], name)
        keys = os.path.join(base, "keys"); os.makedirs(keys)
        cmd = [os.environ["SEED_BIN"], "seed", app, "--check", "--settings=" + json.dumps(swap(settings, keys))]
        r = subprocess.run(cmd, capture_output=True, text=True)
        if r.returncode:
            problems.append("%s: s5n seed refused the rendered settings: %s" % (where, r.stderr.strip()))
if not seen:
    problems.append("the all-apps render has no seed init container")
if problems:
    print("seed init containers:\n  " + "\n  ".join(problems)); sys.exit(1)
print("== seed: %d apps decode their rendered settings, mount the keys they name and the roots they write" % len(seen))
' || exit 1
