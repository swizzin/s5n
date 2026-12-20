# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- scenario: upgrade ------------------------------------------------------
# A box that a *published* release installed, moved to this tree's chart -- the path
# a user's box takes. Two bugs reached a real box because nothing here started from a
# published release: 0.6.1's and 0.6.2's update listing read every chart ghcr holds
# and failed on one from before platform.yaml.
#
# The scenario mirrors every published chart and fetches box 0.8.32 from its GitHub
# release, installs with it, puts state in, publishes this tree's chart as the next
# version, and runs this tree's box update. 0.8.32 is the chart's upgrade-from, so the
# update goes straight to the tree's chart with no stepping stone: this is the direct
# floor boundary leg. The tree's box moves the box, never the published one: `box update`
# replaces itself first, and the signature is over the release page's sha256sums.txt,
# which this tree cannot sign. It is the only scenario that needs the internet.

# The release the chart's upgrade-from names (docs/box.md "A minimum box version").
UPGRADE_FROM=0.8.32
# The real releases, not the mirror: the point is what a user's box pulls.
PUBLISHED_CHARTS_REPO=oci://ghcr.io/swizzin/charts/s5n
BOX_RELEASES_URL=https://github.com/swizzin/s5n/releases/download

# published_chart_versions: every chart version ghcr publishes, oldest first. Helm
# cannot list an OCI repository, so this is the registry's tag list, read with the
# anonymous pull token (the way box learns something is out, docs/box.md "The timer").
published_chart_versions() {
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

# chart_annotations <chart .tgz>: a release's box.s5n annotations, which plan an update's path.
chart_annotations() {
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

# mirror_published_charts: every published chart, pulled locally for annotations and
# copied to this run's registry without rewriting its manifest. The manifest digest is
# what GitHub's chart.sig covers: a published box verifies that original signature over
# the mirror, while the run's page is signed for this tree's box only.
mirror_published_charts() {
  local v versions
  local -a tags=()
  versions=$(published_chart_versions) || return 1
  while IFS= read -r v; do
    tags+=("$v")
  done <<<"$versions"
  mkdir -p "$WORK/published-charts"
  for v in "${tags[@]}"; do
    helm pull "$PUBLISHED_CHARTS_REPO" --version "$v" --destination "$WORK/published-charts" >/dev/null ||
      return 1
  done
  "$OCIMIRROR" "$PUBLISHED_CHARTS_REPO" "$CHART_REPO" "${tags[@]}" >/dev/null || return 1
  for v in "${tags[@]}"; do
    sign_chart "$v" || return 1
    echo "  mirrored s5n ${v} ($(chart_annotations "$WORK/published-charts/s5n-${v}.tgz" | tr '\n' ' '))"
  done
}

# fetch_published_box <version> <dir>: box's binary for this architecture, verified
# against the unsigned sha256sums.txt, installed under the name the README uses. The
# name is not cosmetic: Helm records each object's field manager as the base name of
# the binary that wrote it, so an install by box-linux-amd64 and a later apply by box
# are two owners of one field and the upgrade is refused with a conflict.
fetch_published_box() {
  local version=$1 dir=$2 arch name sums
  case "$(uname -m)" in
    x86_64 | amd64) arch=amd64 ;;
    aarch64 | arm64) arch=arm64 ;;
    *)
      echo "no published box binary for $(uname -m)"
      return 1
      ;;
  esac
  name="box-linux-${arch}"
  sums="${dir}/sha256sums-${version}.txt"
  mkdir -p "$dir"
  curl -fsSL --retry 3 --max-time 300 -o "${dir}/${name}" \
    "${BOX_RELEASES_URL}/box-v${version}/${name}" || return 1
  curl -fsSL --retry 3 --max-time 60 -o "$sums" \
    "${BOX_RELEASES_URL}/box-v${version}/sha256sums.txt" || return 1
  grep -q " ${name}\$" "$sums" ||
    { echo "box-v${version}'s sha256sums.txt does not name ${name}"; return 1; }
  # The sums name the asset as published, which is the name it was downloaded under.
  (cd "$dir" && grep " ${name}\$" "$sums" | sha256sum -c -) ||
    { echo "${dir}/${name} does not match box-v${version}'s sha256sums.txt"; return 1; }
  install -m 0755 "${dir}/${name}" "${dir}/box" || return 1
  PUBLISHED_BOX="${dir}/box"
  echo "  ${PUBLISHED_BOX}: box-v${version} ${name}, sha256 verified, installed as box"
}

# upgrade_expected_steps <installed> <target> <box version> <dir>...: the releases an
# update has to install, in order, as internal/update plans them: the target when its
# upgrade-from floor allows the installed release, else the newest release whose floor
# and min-box the current one meets. A step box invents cannot pass this.
upgrade_expected_steps() {
  local installed=$1 target=$2 box=$3
  shift 3
  python3 - "$installed" "$target" "$box" "$@" <<'PY'
import glob, os, sys, tarfile
import yaml

installed, target, box = sys.argv[1:4]
def key(v):
    return tuple(int(p) for p in v.split("."))

charts = {}
for d in sys.argv[4:]:
    for path in glob.glob(os.path.join(d, "*.tgz")):
        version = os.path.basename(path)[len("s5n-"):-len(".tgz")]
        with tarfile.open(path) as tf:
            name = next(n for n in tf.getnames() if n.endswith("/Chart.yaml"))
            doc = yaml.safe_load(tf.extractfile(name)) or {}
        ann = doc.get("annotations") or {}
        charts[version] = (ann.get("box.s5n/min-box", ""), ann.get("box.s5n/upgrade-from", ""))

if target not in charts:
    sys.exit("the target release %s is not among the charts this run can read" % target)

def floor(v):
    f = charts.get(v, ("", ""))[1]
    return key(f) if f else None

def meets_box(v):
    m = charts.get(v, ("", ""))[0]
    return not m or not key(box) < key(m)

steps, cur = [], installed
while key(cur) < key(target):
    f = floor(target)
    if f is None or not key(cur) < f:
        nxt = target
    else:
        nxt = None
        for v in sorted((v for v in charts if key(cur) < key(v) < key(target)), key=key):
            vf = floor(v)
            if (vf is not None and key(cur) < vf) or not meets_box(v):
                continue
            nxt = v
    if nxt is None:
        sys.exit("no published release can be upgraded from %s" % cur)
    steps.append((cur, nxt))
    cur = nxt
if not steps:
    sys.exit("%s is not below %s: there is no step to assert" % (installed, target))
for a, b in steps:
    print(a + " -> " + b)
PY
}

# upgrade_qbittorrent <jar>: sign in through the tunnel; any 2xx is a sign-in.
upgrade_qbittorrent() {
  local jar=$1 password code
  password=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qbittorrent-password}' 2>/dev/null | base64 -d || true)
  [ -n "$password" ] || { echo "the release Secret holds no qBittorrent password"; return 1; }
  code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 30 -c "$jar" \
    --data-urlencode "username=admin" --data-urlencode "password=${password}" \
    "http://127.0.0.1:${PF_PORT}/api/v2/auth/login" 2>/dev/null || true)
  case "$code" in
    2??) return 0 ;;
    *)
      echo "qBittorrent's API answered ${code:-nothing} to its own password"
      return 1
      ;;
  esac
}

# upgrade_torrent_state <jar> <name>: one torrent as "state category bytes", or nothing.
upgrade_torrent_state() {
  local jar=$1 name=$2
  curl -sS --max-time 30 -b "$jar" "http://127.0.0.1:${PF_PORT}/api/v2/torrents/info" 2>/dev/null |
    UPG_NAME="$name" python3 -c 'import json, os, sys
try:
    torrents = json.load(sys.stdin)
except Exception:
    sys.exit(0)
mine = [t for t in torrents if t.get("name") == os.environ["UPG_NAME"]]
if len(mine) != 1:
    sys.exit(0)
t = mine[0]
print("%s %s %s" % (t.get("state", ""), t.get("category", ""), t.get("total_size", "")))' || true
}

# upgrade_sonarr_naming <set|check>: sonarr's naming settings through its own API.
# The format is one no default holds, so a value equal to it can only be there
# because the setting is, and it keeps the season and episode tokens because the app
# refuses a format without them (ValidStandardEpisodeFormatValidator). The API is
# reachable only through the tunnel, with the chart's key from the release Secret.
UPGRADE_NAMING_FORMAT='{Series Title} - S{season:00}E{episode:00} - s5n-e2e'
upgrade_sonarr_naming() {
  local mode=$1 key code
  key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.sonarr-apikey}' 2>/dev/null | base64 -d || true)
  [ -n "$key" ] || { echo "the release Secret holds no sonarr API key"; return 1; }
  port_forward sonarr-0 8989 || return 1
  if [ "$mode" = set ]; then
    # The whole resource, read, one field changed, saved back: the API validates it as the UI does.
    code=$(curl -sS -o "$WORK/upgrade-naming.json" -w '%{http_code}' --max-time 30 \
      "http://127.0.0.1:${PF_PORT}/sonarr/api/v3/config/naming?apikey=${key}" || true)
    case "$code" in
      2??) ;;
      *)
        echo "sonarr answered ${code:-nothing} to its own API key"
        port_forward_stop
        return 1
        ;;
    esac
    python3 - "$WORK/upgrade-naming.json" "$WORK/upgrade-naming-put.json" "$UPGRADE_NAMING_FORMAT" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1]))
doc["standardEpisodeFormat"] = sys.argv[3]
json.dump(doc, open(sys.argv[2], "w"))
PY
    code=$(curl -sS -o "$WORK/upgrade-naming-put.out" -w '%{http_code}' --max-time 30 -X PUT \
      -H 'Content-Type: application/json' --data @"$WORK/upgrade-naming-put.json" \
      "http://127.0.0.1:${PF_PORT}/sonarr/api/v3/config/naming?apikey=${key}" || true)
    case "$code" in
      2??) ;;
      *)
        echo "sonarr answered ${code:-nothing} to the naming settings it was sent: $(head -c 300 "$WORK/upgrade-naming-put.out" 2>/dev/null)"
        port_forward_stop
        return 1
        ;;
    esac
  fi
  # Read back whatever this call did: a save that answered and did not stick.
  curl -sS -o "$WORK/upgrade-naming.json" --max-time 30 \
    "http://127.0.0.1:${PF_PORT}/sonarr/api/v3/config/naming?apikey=${key}" 2>/dev/null || true
  port_forward_stop
  UPG_NAMING=$(python3 -c 'import json, sys
try:
    print(json.load(open(sys.argv[1])).get("standardEpisodeFormat", ""))
except Exception:
    print("")' "$WORK/upgrade-naming.json" 2>/dev/null || true)
  echo "  sonarr naming (${mode}): standardEpisodeFormat=${UPG_NAMING:-unreadable}"
  [ "$UPG_NAMING" = "$UPGRADE_NAMING_FORMAT" ] ||
    { echo "sonarr's standardEpisodeFormat is '${UPG_NAMING}', not '${UPGRADE_NAMING_FORMAT}': the setting did not ${mode}"; fail=1; }
}

# upgrade_torrent_add <name>: one torrent into qBittorrent through its own API, in a
# category the wiring made. Added paused: the tracker does not exist, and what is
# asserted is that the client still has it afterwards, not that it downloaded.
upgrade_torrent_add() {
  local name=$1 jar="$WORK/upgrade-qbt-add.jar" code
  mkdir -p "$WORK/upgrade"
  printf 's5n e2e: a payload the upgrade has to keep\n' >"$WORK/upgrade/${name}"
  python3 hack/make-torrent.py --file "$WORK/upgrade/${name}" --name "$name" \
    --announce http://tracker.example.invalid/announce \
    --out "$WORK/upgrade/${name}.torrent" --meta "$WORK/upgrade/${name}.json" >/dev/null ||
    { echo "could not build the upgrade's test torrent"; return 1; }
  port_forward qbittorrent-0 8080 || return 1
  upgrade_qbittorrent "$jar" || { port_forward_stop; return 1; }
  code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 60 -b "$jar" \
    -F "torrents=@$WORK/upgrade/${name}.torrent" \
    -F "savepath=/data/downloads/movies" -F "category=movies" -F "paused=true" \
    "http://127.0.0.1:${PF_PORT}/api/v2/torrents/add" 2>/dev/null || true)
  port_forward_stop
  case "$code" in
    2??) return 0 ;;
    *)
      echo "qBittorrent answered ${code:-nothing} when the upgrade's torrent was added"
      return 1
      ;;
  esac
}

# upgrade_torrent_check <name> <when>: the client still holds the torrent in its category.
upgrade_torrent_check() {
  local name=$1 when=$2 jar="$WORK/upgrade-qbt-read.jar" state="" i
  port_forward qbittorrent-0 8080 || { fail=1; return 0; }
  upgrade_qbittorrent "$jar" || { port_forward_stop; fail=1; return 0; }
  for i in $(seq 1 30); do
    state=$(upgrade_torrent_state "$jar" "$name")
    [ -n "$state" ] && break
    sleep 2
  done
  port_forward_stop
  echo "  torrent ${when}: ${name}: ${state:-missing} (state category bytes)"
  [ -n "$state" ] ||
    { echo "qBittorrent does not hold ${name} ${when}"; fail=1; return 0; }
  case "$state" in
    *" movies "*) ;;
    *) echo "${name} is not in the movies category ${when}: ${state}"; fail=1 ;;
  esac
}

# upgrade_login <label> <address>: the box's one account at the edge, and an app path
# behind it -- the redirect, the portal taking the install's password, then the app.
# The certificate is the preinstalled scenario's subject, and the app's own answer is
# not either: only that it is not the portal's.
upgrade_login() {
  local label=$1 addr=$2 jar="$WORK/upgrade-login-jar.txt" hdrs="$WORK/upgrade-login-headers.txt" code location
  rm -f "$jar"
  : >"$hdrs"
  code=$(curl -sS -k -D "$hdrs" -o /dev/null -w '%{http_code}' \
    --resolve "${DOMAIN}:443:${addr}" "https://${DOMAIN}/sonarr/" 2>/dev/null || true)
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
  portal_login "$jar" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${DOMAIN}/sonarr/" "$addr" -
  echo "  login ${label}: POST /auth/api/firstfactor: ${PORTAL_CODE}"
  [ "$PORTAL_CODE" = 200 ] ||
    { echo "the portal refused the box's own account ${label} (${PORTAL_CODE})"; fail=1; return 0; }
  : >"$hdrs"
  code=$(curl -sS -k -D "$hdrs" -o /dev/null -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "https://${DOMAIN}/sonarr/" 2>/dev/null || true)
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

# apps_ready <tag> <when>: every app pod Ready, by the chart's own instance and app labels.
apps_ready() {
  if ! $K -n "$NS" wait --for=condition=Ready pod \
    -l 'app.kubernetes.io/instance=s5n,s5n.io/app' --timeout=420s \
    >"$WORK/upgrade-ready-$1.txt" 2>&1; then
    echo "${2}: not every app is Ready:"
    sed 's/^/    /' "$WORK/upgrade-ready-$1.txt"
    $K -n "$NS" get pods
    fail=1
    return 1
  fi
  echo "  ${2}: every app Ready"
}

# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
upgrade_box() {
  # ---- what ghcr publishes --------------------------------------------------
  # The mirror and the binary first, so a host with no route fails in seconds naming
  # what it could not reach, not in the middle of an install.
  log "mirroring every published chart from ${PUBLISHED_CHARTS_REPO}"
  if ! published=$(published_chart_versions); then
    echo "could not list ${PUBLISHED_CHARTS_REPO}: the upgrade scenario needs a route to ghcr.io"
    fail=1
    return 0
  fi
  if ! mirror_published_charts; then
    echo "could not mirror the published charts"
    fail=1
    return 0
  fi
  if ! grep -qxF "$UPGRADE_FROM" <<<"$published"; then
    echo "ghcr holds no ${UPGRADE_FROM}, the release this scenario installs: updates from it cannot be tested"
    fail=1
    return 0
  fi

  log "box ${UPGRADE_FROM} from its GitHub release, verified against sha256sums.txt"
  if ! fetch_published_box "$UPGRADE_FROM" "$WORK/published-box"; then
    echo "could not fetch box-v${UPGRADE_FROM}: the upgrade scenario needs a route to github.com"
    fail=1
    return 0
  fi
  published_says=$("$PUBLISHED_BOX" version 2>&1) || true
  [ "$published_says" = "$UPGRADE_FROM" ] ||
    { echo "the published binary reports '${published_says}', want ${UPGRADE_FROM}"; fail=1; return 0; }

  # ---- this tree's chart, above everything published ------------------------
  # One patch above the newest of Chart.yaml and every published chart: an automatic
  # release publishes a patch Chart.yaml never records (release.yaml's version rule).
  if ! tree_release=$(printf '%s\n' "$published" | python3 -c 'import sys
versions = [[int(p) for p in v.split(".")] for v in [sys.argv[1]] + sys.stdin.read().split()]
tree = max(versions)
tree[2] += 1
print(".".join(str(p) for p in tree))' "$CHART_VERSION"); then
    fail=1
    return 0
  fi
  log "publishing this tree's chart as ${tree_release}, above every published release"
  update_chart "$WORK/chart-upgrade" "$tree_release" || { fail=1; return 0; }

  # The update path from the charts' own floors: none would make every assertion below vacuous.
  if ! expected_steps=$(upgrade_expected_steps "$UPGRADE_FROM" "$tree_release" "$CHART_VERSION" \
    "$WORK/published-charts" "$WORK/charts"); then
    echo "could not work out the update path from ${UPGRADE_FROM} to ${tree_release}"
    fail=1
    return 0
  fi
  echo "  the path the releases' upgrade-from floors require:"
  printf '%s\n' "$expected_steps" | sed 's/^/    /'

  # ---- the install a published release makes --------------------------------
  log "box bootstrap: the platform layer, then root's first install (box and chart ${UPGRADE_FROM})"
  # The published wiring image too, since a real box never runs a newer Job on an older chart.
  awk '/^wiring:/{skip=1; next} skip && /^[^ #]/{skip=0} !skip' "$WORK/values.yaml" >"$WORK/values.published.yaml"
  mv "$WORK/values.published.yaml" "$WORK/values.yaml"
  if grep -q '^wiring:' "$WORK/values.yaml"; then
    echo "the published install's values still override the wiring image"; fail=1; return 0
  fi
  BOX_BIN="$PUBLISHED_BOX"
  INSTALL_VERSION="$UPGRADE_FROM"
  # The published release's catalog also has lidarr, bazarr, sabnzbd and filebrowser;
  # this scenario installs the apps below to keep the run short.
  APPS="qbittorrent,sonarr,radarr,prowlarr,plex,tautulli,seerr,qui,autobrr,maintainerr,pbh"
  PUBLISHED_TRANSCRIPTS="$WORK/bootstrap1.txt"
  if bootstrap "$WORK/bootstrap1.txt"; then
    cat "$WORK/bootstrap1.txt"
  else
    cat "$WORK/bootstrap1.txt"; fail=1; return 0
  fi
  grep -Eq "chart[[:space:]]+s5n ${UPGRADE_FROM}([[:space:]]|$)" "$WORK/bootstrap1.txt" ||
    { echo "box did not pull ${CHART_REPO}:${UPGRADE_FROM}"; fail=1; }
  grep -Eq "wiring[[:space:]]+[0-9]+ checks" "$WORK/bootstrap1.txt" ||
    { echo "the published install did not report a healthy receipt"; fail=1; }
  # The published box prints its five-row receipt; the old output is the update's input, on purpose.
  [ "$fail" = 0 ] || return 0
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$UPGRADE_FROM" ] ||
    { echo "the release is on ${release_chart}, want the published ${UPGRADE_FROM}"; fail=1; }
  apps_ready installed "the published install" || return 0

  # ---- the state the upgrade has to keep ------------------------------------
  # Three things a user's box has and an upgrade could silently lose: an Arr setting,
  # a torrent the client keeps only because it wrote resume data, and the login.
  log "state: a sonarr setting through its API, a torrent in qBittorrent, the login"
  upgrade_sonarr_naming set || { fail=1; return 0; }
  upgrade_torrent_add s5n-e2e-upgrade.bin || { fail=1; return 0; }
  # A torrent added a second ago lives only in the running client's memory, so the pod
  # is replaced once: otherwise the check after the upgrade would prove the pod never
  # restarted, not that the torrent is the box's.
  log "restarting qBittorrent so the torrent is on disk, then reading it back"
  local old_uid new_uid="" i
  old_uid=$($K -n "$NS" get pod qbittorrent-0 -o jsonpath='{.metadata.uid}' 2>/dev/null) || true
  $K -n "$NS" delete pod qbittorrent-0 --wait=true --timeout=180s >/dev/null ||
    { echo "could not restart qbittorrent-0"; fail=1; return 0; }
  # The StatefulSet recreates the pod after the delete, so wait for a new uid, then Ready.
  for i in $(seq 1 60); do
    new_uid=$($K -n "$NS" get pod qbittorrent-0 -o jsonpath='{.metadata.uid}' 2>/dev/null) || true
    [ -n "$new_uid" ] && [ "$new_uid" != "$old_uid" ] && break
    sleep 2
  done
  if [ -z "$new_uid" ] || [ "$new_uid" = "$old_uid" ] ||
    ! $K -n "$NS" wait --for=condition=Ready pod/qbittorrent-0 --timeout=300s >/dev/null 2>&1; then
    echo "qbittorrent-0 did not come back Ready after its restart"; fail=1; return 0
  fi
  upgrade_torrent_check s5n-e2e-upgrade.bin "before the update"
  gw_addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}') || true
  [ -n "$gw_addr" ] || { echo "the Gateway has no address to ask the login at"; fail=1; return 0; }
  upgrade_login "before the update" "$gw_addr"
  [ "$fail" = 0 ] || return 0

  # The platform the published release pins, for the report: where it differs from this
  # tree's, the update's platform half is what moves it, and platform_pins below is what
  # fails when it did not.
  if tar -xzOf "$WORK/published-charts/s5n-${UPGRADE_FROM}.tgz" s5n/platform.yaml >"$WORK/published-platform.yaml" 2>/dev/null; then
    if published_pins=$(go run ./hack/versions "$WORK/published-platform.yaml" 2>&1); then
      # shellcheck disable=SC2154 # set by hack/e2e-box.sh before this file runs
      if [ "$published_pins" = "$pins" ]; then
        echo "  the published release pins the same platform as this tree"
      else
        echo "  the published release pins another platform (this tree's first):"
        diff <(printf '%s\n' "$pins") <(printf '%s\n' "$published_pins") | sed 's/^/    /' || true
      fi
    else
      echo "  could not read ${UPGRADE_FROM}'s platform pins: ${published_pins}"
    fi
  fi

  # ---- the update ----------------------------------------------------------
  log "box update: ${UPGRADE_FROM} -> ${tree_release}, the tree's box over the published install"
  update_started=$(date -u +%Y-%m-%dT%H:%M:%SZ) || true
  # This tree's chart runs this tree's wiring Job.
  cat >>"$WORK/values.yaml" <<EOF
wiring:
  image:
    tag: ${IMAGE_TAG}
EOF
  if grep -q '^dashboard:' "$WORK/values.yaml"; then
    echo "the published install's values file names the dashboard: the default would prove nothing"; fail=1; return 0
  fi
  if "$WORK/box" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --record "$WORK/cluster.yaml" \
    --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" --paths-in-node \
    --kubeconfig "$WORK/kubeconfig" >"$WORK/update-upgrade.txt" 2>&1; then
    cat "$WORK/update-upgrade.txt"
  else
    cat "$WORK/update-upgrade.txt"; fail=1; return 0
  fi
  # The floor boundary: 0.8.32 is at the install floor, so no stone runs and no floor
  # line prints.
  if grep -qE 'below the install floor|updating to .* with box ' "$WORK/update-upgrade.txt"; then
    echo "the update from ${UPGRADE_FROM} ran a stepping stone instead of going straight to the tree's chart:"; fail=1; return 0
  fi
  # `box update` leaves the values file alone; the dashboard needs no key written here.
  if grep -q '^dashboard:' "$WORK/values.yaml"; then
    echo "box update wrote a dashboard key into the values file"; fail=1
  fi

  # The plan: from, to, and one row per step the floors require.
  step_count=$(printf '%s\n' "$expected_steps" | grep -c '')
  case "$step_count" in
    1) step_word=step ;;
    *) step_word=steps ;;
  esac
  grep -qF "s5n ${UPGRADE_FROM} → ${tree_release} · ${step_count} ${step_word}" "$WORK/update-upgrade.txt" ||
    { echo "the update did not plan ${UPGRADE_FROM} → ${tree_release} as ${step_count} ${step_word}:"; head -3 "$WORK/update-upgrade.txt"; fail=1; }
  if [ "$step_count" -gt 1 ]; then
    # One quiet row per step, in the floors' order.
    while read -r from arrow to; do
      [ -n "$from" ] || continue
      grep -qE "^· ${from//./\\.} ${arrow} ${to//./\\.}  " "$WORK/update-upgrade.txt" ||
        { echo "the plan has no row for step ${from} ${arrow} ${to}:"; sed -n '1,12p' "$WORK/update-upgrade.txt"; fail=1; }
    done <<<"$expected_steps"
  fi

  # The release is the tree's: a step stopped halfway is not the update a timer makes.
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$tree_release" ] ||
    { echo "the release is on ${release_chart}, want the tree's ${tree_release}"; fail=1; }

  # The platform is this tree's: every component box manages, the login included, runs
  # the pin the tree's charts/s5n/platform.yaml names, so an update that froze the
  # platform on the published release's versions fails here.
  log "the platform: every component box manages runs this tree's pin"
  platform_pins "after the update" updated

  # Every app healthy, and the wiring that ran is this step's, not the install's.
  apps_ready updated "after the update"
  wiring_status=$(status_field 'd["status"]') || true
  [ "$wiring_status" = ok ] ||
    { echo "the wiring receipt says ${wiring_status:-nothing}: the step's wiring did not pass"; fail=1; }
  job_start=$($K -n "$NS" get job s5n-wiring -o jsonpath='{.status.startTime}' 2>/dev/null) || true
  job_done=$($K -n "$NS" get job s5n-wiring -o jsonpath='{.status.completionTime}' 2>/dev/null) || true
  if [ -z "$job_start" ] || [ -z "$job_done" ]; then
    echo "the step left no completed wiring Job (start '${job_start}', completion '${job_done}')"; fail=1
  fi
  python3 - "$job_start" "$job_done" "$update_started" <<'PY' || fail=1
import sys
from datetime import datetime
job_start, job_done, step = sys.argv[1:4]
parse = lambda s: datetime.fromisoformat(s.replace("Z", "+00:00"))
if parse(job_start) < parse(step):
    sys.exit(f"the wiring Job started {job_start}, before this run began at {step}: it is the install's run, not the step's")
print(f"  wiring Job {job_start} -> {job_done}")
PY

  # The state, read through the app or the edge that owns it, never off the disk.
  upgrade_sonarr_naming check || fail=1
  upgrade_torrent_check s5n-e2e-upgrade.bin "after the update" || fail=1
  gw_addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}') ||
    { echo "the Gateway has no address to ask the login at after the update"; fail=1; return 0; }
  upgrade_login "after the update" "$gw_addr"
  # ---- the dashboard: on by default ----------------------------------------
  # The published install's values file names no dashboard key; this chart's default
  # renders it, and `box update` leaves the values file alone.
  log "the dashboard: s5n-dashboard-api is Ready and answers behind the login"
  $K -n "$NS" get deployment s5n-dashboard-api >/dev/null 2>&1 ||
    { echo "the upgrade left no s5n-dashboard-api Deployment"; fail=1; }
  $K -n "$NS" rollout status deployment/s5n-dashboard-api --timeout=300s >/dev/null ||
    { echo "s5n-dashboard-api is not Ready after the update"; fail=1; }
  local dash_jar="$WORK/upgrade-dashboard-jar.txt" dash_code
  rm -f "$dash_jar"
  portal_login "$dash_jar" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${DOMAIN}/api/box/v1/apps" "$gw_addr" -
  echo "  dashboard after the update: POST /auth/api/firstfactor: ${PORTAL_CODE}"
  [ "$PORTAL_CODE" = 200 ] ||
    { echo "the portal refused the box's own account for the dashboard after the update (${PORTAL_CODE})"; fail=1; }
  dash_code=$(curl -sS -k -o /dev/null -w '%{http_code}' -b "$dash_jar" \
    --resolve "${DOMAIN}:443:${gw_addr}" \
    -H 'Accept: application/json' -H 'X-Requested-With: XMLHttpRequest' \
    "https://${DOMAIN}/api/box/v1/apps" 2>/dev/null || true)
  echo "  dashboard after the update: GET /api/box/v1/apps with that session: ${dash_code}"
  [ "$dash_code" = 200 ] ||
    { echo "the dashboard's API answered ${dash_code} after the update, want 200"; fail=1; }
}

