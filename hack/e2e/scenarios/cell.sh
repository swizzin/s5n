# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- scenario: cell and shard ------------------------------------------------
# One catalog app, alone in its release: the app the catalog names, plus exactly the
# apps its `requires` bring. hack/e2ecells prints the rest of what this asserts -- how
# the chart serves it, and the prefixes it answers without a session -- so a new app
# needs no edit here.
#
# The cell is a migration, not an install: the app's source is seeded through its own
# API on this cluster, the way an operator's old install has it, the source stops, and
# `box migrate cutover` takes the snapshot and installs the box beside it. What the
# cell proves is what the chart promises for that app: every pod Ready, its route
# behind the box's login (the portal's redirect with no session, the page with one) or,
# where the catalog says the app signs people in itself, the app's own answer; each
# client path answering without a session; no app in the release that this cell did not
# bring; and the app reading back what its source seeded.
#
# A cell is a shard of one. A shard is several cells in turn on one cluster: the
# registry, the chart package, the kind cluster, the image and box build and the
# platform install are paid once, and shard_reset puts the cluster back between cells so
# each one is still a first install of its own app set (see shard_box).
# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
cell_one() {
  UNIT_ARGS=(--unit-dir "$WORK/units")
  local app=${E2E_CELL_APP:-} apps=${E2E_CELL_APPS:-${E2E_CELL_APP:-}}
  local exposure=${E2E_CELL_EXPOSURE:-path} login=${E2E_CELL_LOGIN:-portal}
  local client_paths=${E2E_CELL_CLIENT_PATHS:-}
  local src="$WORK/hostfs/legacy" puid pgid snapshot a source_apps data_args
  local host path base addr anchor code location want_running running image prefix
  local route_host route_facts candidate signed_in page escape jar="$WORK/portal-jar.txt" hdrs="$WORK/cell-headers.txt"

  [ -n "$app" ] || { echo "cell: E2E_CELL_APP names no app"; fail=1; return 0; }
  case "$exposure" in
    path | host) ;;
    *) echo "cell: E2E_CELL_EXPOSURE='${exposure}' is neither path nor host"; fail=1; return 0 ;;
  esac
  case "$login" in
    portal | own) ;;
    *) echo "cell: E2E_CELL_LOGIN='${login}' is neither portal nor own"; fail=1; return 0 ;;
  esac
  case " ${apps} " in
    *" ${app} "*) ;;
    *) echo "cell: E2E_CELL_APPS='${apps}' does not name ${app}"; fail=1; return 0 ;;
  esac

  puid=$(id -u)
  pgid=$(id -g)
  # shellcheck disable=SC2034 # read by hack/e2e/apps/*.sh and the source spec
  CELL_SRC=$src
  DATA_PATH="$src/var/data"
  CONFIG_PATH="$WORK/hostfs/config"
  # What every seed writes beside its source tree, and the temporary directory box
  # gets: a size that holds one chart, never a snapshot.
  mkdir -p "$WORK/source"
  BOX_TMP="$WORK/box-tmp"
  rm -rf "$BOX_TMP"
  mkdir -p "$BOX_TMP"
  chmod 700 "$BOX_TMP"
  # A qBittorrent cell seeds the categories its own source has, not the four the
  # source fixture names for its Arrs.
  : "${MIGRATE_DOWNLOAD_CATEGORIES:=TV Movies}"
  # The pins a source install names outside `migrate`: the chart's own images.
  MIGRATE_PLEX_IMAGE=$(chart_image plex) ||
    { echo "could not read the chart's plex pin"; fail=1; return 0; }
  MIGRATE_AUTOBRR_IMAGE=$(chart_image autobrr) ||
    { echo "could not read the chart's autobrr pin"; fail=1; return 0; }
  MIGRATE_QUI_IMAGE=$(chart_image qui) ||
    { echo "could not read the chart's qui pin"; fail=1; return 0; }
  MIGRATE_TAUTULLI_IMAGE=$(chart_image tautulli) ||
    { echo "could not read the chart's tautulli pin"; fail=1; return 0; }

  # The source is the app and what its catalog `requires` bring, and nothing else: a
  # download client names the data root where the catalog brings one, and a cell
  # without one hands box the root its trees are under.
  source_apps=$apps
  # autobrr, qui and PBH read back the one downloader box's wiring gives them, which is
  # the release's qBittorrent: their source runs it, so their release has it.
  case " ${source_apps} " in
    *" autobrr "* | *" qui "* | *" pbh "*) source_apps="qbittorrent ${source_apps}" ;;
  esac
  data_args=()
  case " ${source_apps} " in
    *" qbittorrent "* | *" transmission "* | *" rtorrent "* | *" deluge "* | *" sabnzbd "* | *" nzbget "*) ;;
    *) data_args=(--data-path "$DATA_PATH") ;;
  esac
  # Navidrome reads one music folder, and the box's is the chart's category: without
  # an Arr's root folder to rename, the source's is that name already.
  CELL_NAV_MUSIC=/library/music
  case " ${source_apps} " in
    *" lidarr "*) CELL_NAV_MUSIC=/library/Music ;;
  esac
  log "cell ${app}: the release runs ${source_apps}"

  # ---- the source install's host tree ------------------------------------
  # The preamble's roots go: the config root starts as empty as `box configure` makes
  # one, and the data root is the source's own, adopted in place.
  log "the source install's host tree under ${src}"
  docker exec "${CLUSTER}-control-plane" bash -c "
    rm -rf '$CONFIG_PATH' '$WORK/hostfs/data'
    mkdir -p '$CONFIG_PATH'
    chown -R '${puid}:${pgid}' '$WORK/hostfs'" ||
    { echo "could not clear the preamble's host roots"; fail=1; return 0; }
  # The two trees a box's data contract names, and one file in each library directory
  # so a media server's first scan has something to find, as an operator's has.
  mkdir -p "$src/var/data/Downloads" "$src/var/data/library/Movies" "$src/var/data/library/TV" \
    "$src/var/data/library/Music"
  for tree in Movies TV; do
    printf 's5n e2e: a file in the source library\n' >"$src/var/data/library/${tree}/s5n-e2e.mkv"
  done
  for a in $source_apps; do
    mkdir -p "$src/var/data/${a}"
    printf 's5n e2e: this config directory was the source install\n' >"$src/var/data/${a}/.s5n-e2e-source"
  done
  # Each app's own files a container has to read before its first start.
  for a in $source_apps; do
    cell_hook "$a" before_start || { echo "could not prepare the source ${a}"; fail=1; return 0; }
  done
  node_root "$CLUSTER" "chown -R '$puid:$pgid' '$WORK/hostfs/legacy'
    find '$WORK/hostfs/legacy' -type d -exec chmod a+rwx {} +
    find '$WORK/hostfs/legacy' -type f -exec chmod a+r {} +" ||
    { echo "could not give the source tree to ${puid}:${pgid}"; fail=1; return 0; }

  log "the source install: ${source_apps} over host directories, in namespace ${MIGRATE_LEGACY_NS}"
  # shellcheck disable=SC2086 # one app name per word, from the matrix
  migrate_source_apps "$WORK/source-manifests.yaml" "$src" "$puid" "$pgid" $source_apps ||
    { fail=1; return 0; }
  if ! $K apply -f "$WORK/source-manifests.yaml" >"$WORK/source-apply.txt" 2>&1; then
    cat "$WORK/source-apply.txt"; fail=1; return 0
  fi
  for a in $source_apps; do
    # jfa-go exits until the Jellyfin account its seed makes exists: its own source
    # waits for it, after Jellyfin's.
    [ "$a" = jfa-go ] && continue
    if ! $K -n "$MIGRATE_LEGACY_NS" rollout status "deployment/${a}" --timeout=600s; then
      echo "${a} never became ready in the source install"
      $K -n "$MIGRATE_LEGACY_NS" get pods
      # The image and why it is waiting: a registry hiccup is an obvious rerun, and
      # not this app.
      $K -n "$MIGRATE_LEGACY_NS" get pods -o jsonpath='{range .items[*]}{range .status.containerStatuses[*]}{.name}: {.image} {.state.waiting.reason}{"\n"}{end}{end}' 2>/dev/null |
        sed 's/^/    /' || true
      fail=1; return 0
    fi
  done

  # ---- the seed, each through the app's own API ----------------------------
  log "seeding the source: ${source_apps}"
  for a in $source_apps; do
    cell_hook "$a" source || { echo "could not seed the source ${a}"; fail=1; return 0; }
  done
  [ "$fail" = 0 ] || return 0
  # The apps write their databases as they run, and the snapshot copies them live.
  sleep 10

  # ---- stopping the source, the way an operator cuts over ------------------
  log "stopping the source, and installing beside it"
  $K -n "$MIGRATE_LEGACY_NS" scale deployment --all --replicas=0 >/dev/null
  for a in $source_apps; do
    $K -n "$MIGRATE_LEGACY_NS" wait --for=delete pod -l "app=${a}" --timeout=180s >/dev/null 2>&1 || true
  done
  for a in $source_apps; do
    cell_hook "$a" after_stop || { echo "could not finish the source ${a}'s seed"; fail=1; return 0; }
  done
  [ "$fail" = 0 ] || return 0
  # One name per cell: a shard's cells never write over one another's snapshot.
  snapshot=${CELL_SNAPSHOT:-$WORK/final.tar.gz}

  # ---- the install: the snapshot, then box onto this cluster and the adoption
  # The cell's values block is the app's own, so a cell switches on what the chart
  # says it needs there; the migration switches on what it moved.
  log "box migrate cutover: the snapshot, box onto this cluster, then ${app} on"
  cell_values "$app" "$WORK/values.yaml" || { fail=1; return 0; }
  # shellcheck disable=SC2153 # set by hack/e2e-box.sh before this file runs
  if ! box_migrate migrate cutover --yes --out "$snapshot" --no-prior-discover \
    --kubeconfig "$WORK/kubeconfig" --namespace "$MIGRATE_LEGACY_NS" --root / \
    ${data_args[@]+"${data_args[@]}"} \
    --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" --chart-version "$CHART_VERSION" \
    --values "$WORK/values.yaml" --grant "$WORK/grant.yaml" \
    --record "$WORK/cluster.yaml" \
    --domain "$DOMAIN" --login "$LOGIN" --password-file "$WORK/authelia-password" \
    --config-path "$CONFIG_PATH" --box-namespace "$NS" --paths-in-node --unit-dir "$WORK/units" \
    >"$WORK/cutover.txt" 2>&1; then
    cat "$WORK/cutover.txt"; fail=1
    return 0
  fi
  cat "$WORK/cutover.txt"
  has_receipt "$WORK/cutover.txt" ||
    { echo "the install printed no healthy wiring receipt"; fail=1; }
  # An app box keeps off until a run's wiring has proved its sign-in (jfa-go) needs
  # that proof before the cell waits for it to be Ready.
  cell_hook "$app" after_install || { echo "${app} did not finish its install"; fail=1; }
  if ! apps_ready cell "after the migration"; then
    return 0
  fi

  # The cell is this app: no pod names an app this cell did not bring.
  want_running=$(printf '%s' "$source_apps" | tr ' ' '\n' | sort -u | tr '\n' ' ')
  running=$($K -n "$NS" get pods -l 'app.kubernetes.io/instance=s5n,s5n.io/app' \
    -o jsonpath='{range .items[*]}{.metadata.labels.s5n\.io/app}{"\n"}{end}' 2>/dev/null |
    sort -u | tr '\n' ' ') || true
  echo "  apps running: ${running:-none}"
  [ "$running" = "$want_running" ] ||
    { echo "the cell runs ${running:-nothing}, want ${want_running}"; fail=1; }
  [ "$fail" = 0 ] || return 0

  # The app's own pod, the chart's image, and the probe that made it Ready.
  image=$($K -n "$NS" get pods -l "s5n.io/app=${app}" -o jsonpath='{.items[0].spec.containers[0].image}' 2>/dev/null) || true
  $K -n "$NS" wait --for=condition=Ready pod -l "s5n.io/app=${app}" --timeout=120s >/dev/null ||
    { echo "${app} has no Ready pod (${image:-no image reported})"; fail=1; }
  echo "  ${app}: Ready on ${image:-an unreported image}"

  # The route the chart rendered, not the app's name: rTorrent's page is /rutorrent, and
  # a hosted app answers at its own hostname. Both are the HTTPRoute's own fields.
  $K -n "$NS" get httproute -o json >"$WORK/cell-routes.json" 2>/dev/null || true
  route_facts=$(python3 - "$WORK/cell-routes.json" "$app" <<'PY'
import json, sys

path, app = sys.argv[1:3]
try:
    doc = json.load(open(path, encoding="utf-8"))
except (OSError, ValueError):
    doc = {}
hosts, bases = [], []
for route in doc.get("items") or []:
    spec = route.get("spec") or {}
    rules = spec.get("rules") or []
    backends = {b.get("name") for rule in rules for b in (rule.get("backendRefs") or [])}
    if route["metadata"]["name"] != app and app not in backends:
        continue
    hosts.extend(spec.get("hostnames") or [])
    for rule in rules:
        for match in rule.get("matches") or []:
            value = ((match.get("path") or {}).get("value") or "").rstrip("/")
            if value:
                bases.append(value)
print((hosts[0] if hosts else "-"), (min(bases, key=len) if bases else "-"))
PY
)
  route_host=${route_facts%% *}
  base=${route_facts##* }
  [ "$route_host" = - ] && route_host=""
  [ "$base" = - ] && base=""
  if [ "$exposure" = host ]; then
    host=${route_host:-${app}.${DOMAIN}}
    base=""
    path="/"
  else
    host="$DOMAIN"
    path="${base}/"
    [ -n "$base" ] ||
      { echo "the release rendered no HTTPRoute for ${app}"; fail=1; return 0; }
  fi
  log "the route: https://${host}${path} behind the ${login} login"
  anchor=$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' 2>/dev/null) || true
  [ -n "$anchor" ] ||
    { echo "the box wrote no s5n-host-ca anchor in ${NS}"; fail=1; return 0; }
  printf '%s' "$anchor" >"$WORK/anchor.pem"
  addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}' 2>/dev/null) || true
  [ -n "$addr" ] ||
    { echo "the Gateway has no address to ask ${app} at"; fail=1; return 0; }

  # The certificate and the route take a moment after the install; an answer that is a
  # connection's own failure is asked again, and the first real one is what is checked.
  for _ in $(seq 1 180); do
    : >"$hdrs"
    code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
      -H 'Accept: text/html,application/xhtml+xml' \
      --resolve "${host}:443:${addr}" --cacert "$WORK/anchor.pem" \
      "https://${host}${path}" 2>"$WORK/cell.err" || true)
    case "$code" in
      '' | 000 | 404 | 503) sleep 1 ;;
      *) break ;;
    esac
  done
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  no session: ${code} -> ${location:-none}"
  case "$login" in
    portal)
      [ "$code" = 302 ] ||
        { echo "${path} answered ${code} with no session, want the portal's redirect"; fail=1; }
      case "$location" in
        "https://${DOMAIN}/auth/"*) : ;;
        *) echo "${path} sent the browser to ${location:-nowhere}, not the portal"; fail=1 ;;
      esac
      rm -f "$jar"
      portal_login "$jar" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${host}${path}" "$addr" "$WORK/anchor.pem"
      echo "  portal: POST /auth/api/firstfactor: ${PORTAL_CODE}"
      [ "$PORTAL_CODE" = 200 ] ||
        { echo "the portal refused the box's own account (${PORTAL_CODE})"; fail=1; }
      signed_in=$path
      for _ in $(seq 1 60); do
        : >"$hdrs"
        code=$(curl -sS -o "$WORK/cell-page.html" -D "$hdrs" -w '%{http_code}' -b "$jar" -c "$jar" \
          --resolve "${host}:443:${addr}" --cacert "$WORK/anchor.pem" \
          "https://${host}${signed_in}" 2>"$WORK/cell.err" || true)
        location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
        echo "  signed in: ${signed_in}: ${code} -> ${location:-none}"
        # Tautulli answers 303 to a request behind TLS (an open upstream issue): that
        # redirect is the app's own answer, not a page a browser would reach.
        if [ "$code" = 303 ] && [ "$app" = tautulli ]; then break; fi
        case "$code" in
          200) break ;;
          # The Gateway's route and the app behind it take a moment after the release
          # moves: an answer of the gateway's own is asked again, as the first one was.
          000 | 404 | 503) sleep 1; continue ;;
          301 | 302 | 303 | 307 | 308) ;;
          *) echo "${signed_in} answered ${code} to a signed-in browser, want the app's page"; fail=1; break ;;
        esac
        [ -n "$location" ] || { echo "${signed_in} answered ${code} with no Location"; fail=1; break; }
        # A browser resolves the Location against the page it came from, and follows it
        # when it stays on the app: Jackett's cookie test is a relative one.
        resolved=$(cell_resolve "https://${host}${signed_in}" "$location")
        next_host=${resolved%% *}
        page=${resolved#* }
        if [ "$next_host" != "$host" ]; then
          echo "${signed_in} sent the signed-in browser to ${location} on ${next_host}"
          fail=1
          break
        fi
        inside=1
        if [ -n "$base" ]; then
          inside=0
          [ "$page" = "$base" ] && inside=1
          [ "$page" = "${base}/" ] && inside=1
          case "$page" in "${base}"/*) inside=1 ;; esac
        fi
        if [ "$inside" = 0 ]; then
          echo "${signed_in} sent the signed-in browser to ${page}, outside ${app}"
          fail=1
          break
        fi
        signed_in=$page
      done
      if [ "$code" = 200 ]; then
        grep -qi '<html' "$WORK/cell-page.html" ||
          { echo "${signed_in} answered without an HTML document"; fail=1; }
      elif [ "$code" = 303 ] && [ "$app" = tautulli ]; then
        echo "  ${signed_in}: the app's own 303 behind TLS (open upstream issue), left as it is"
      else
        echo "${signed_in} never served the app's page to a signed-in browser (${code})"; fail=1
      fi
      ;;
    own)
      # The app signs people in itself: no session of the box's is what it expects, and
      # a credential of its own refused (401, 403) is still the app's own answer.
      case "$code:$location" in
        302:*"/auth/"*)
          echo "${path} sent the browser to the portal, and the catalog says ${app} signs people in itself"
          fail=1
          ;;
      esac
      case "$code" in
        200 | 201 | 301 | 302 | 303 | 307 | 308 | 401 | 403) : ;;
        *) echo "${path} answered ${code} with no session, want ${app}'s own page"; fail=1 ;;
      esac
      ;;
  esac

  # A phone or reader app sends its own credential where the box's login cannot go: each
  # path answers without a session, and never by sending the client to the portal.
  for prefix in $client_paths; do
    : >"$hdrs"
    code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' -H 'Accept: */*' \
      --resolve "${host}:443:${addr}" --cacert "$WORK/anchor.pem" \
      "https://${host}${path%/}${prefix}" 2>"$WORK/cell.err" || true)
    location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
    echo "  ${prefix} with no session: ${code} -> ${location:-none}"
    case "$code:$location" in
      302:*"/auth/"*)
        echo "${prefix} sent the client to the portal, and the catalog exempts it"
        fail=1
        ;;
    esac
    [ "$code" != 000 ] ||
      { echo "${prefix} did not answer at all"; fail=1; }
    # An escaped separator right after the path would skip the login and miss this route,
    # and Bazarr's page then prints its API key (bazarr/app/ui.py at v1.6.3, catch_all).
    for escape in %3F %23 %3B; do
      code=$(curl -sS --path-as-is -o /dev/null -w '%{http_code} %{redirect_url}' \
        --resolve "${host}:443:${addr}" --cacert "$WORK/anchor.pem" \
        "https://${host}${path%/}${prefix}${escape}" 2>"$WORK/cell.err" || true)
      echo "  ${prefix}${escape} with no session: ${code%%\?*}"
      case "$code" in
        "403 "* | "302 https://${DOMAIN}/auth/"*) ;;
        *) echo "${prefix}${escape} answered ${code} with no session, want a refusal or the login"; fail=1 ;;
      esac
    done
  done
  assert_app_api_key "$app" "$host" "${path%/}" "$addr" || fail=1

  # The app's own state, read the way its source seeded it: what the migration promised
  # is that this app, on the chart's image, serves what its old install had.
  log "the app's own read-back: ${app}"
  cell_hook "$app" check ||
    { echo "${app} did not read back what its source seeded"; fail=1; }
}

# app_api_key <app>: the key the running app checks, from the Secret or its own config.
app_api_key() {
  case "$1" in
    tautulli | bazarr | sabnzbd)
      $K -n "$NS" get secret s5n-keys -o jsonpath="{.data.${1}-apikey}" | base64 -d ;;
    jackett)
      python3 -c 'import json, sys; print(json.load(open(sys.argv[1], encoding="utf-8-sig"))["APIKey"])' \
        <(docker exec "${CLUSTER}-control-plane" cat "$CONFIG_PATH/jackett/Jackett/ServerConfig.json") ;;
    nzbhydra2)
      cat "$WORK/source/nzbhydra2.key" ;;
    syncthing)
      docker exec "${CLUSTER}-control-plane" cat "$CONFIG_PATH/syncthing/config.xml" |
        sed -n 's:.*<apikey>\([^<]*\)</apikey>.*:\1:p' | head -1 ;;
  esac
}

# assert_app_api_key <app> <host> <base> <address>: through the Gateway with no session,
# every open path of the app's API gives its data to the right key, and not to a wrong key
# or none.
assert_app_api_key() {
  local app=$1 host=$2 base=$3 addr=$4 key path sent bad=0
  case "$app" in tautulli | bazarr | sabnzbd | jackett | nzbhydra2 | syncthing) ;; *) return 0 ;; esac
  # The pages beside the open paths check nothing themselves: a key, a cookie or a support
  # bundle is on some of them, so only the box's login guards them.
  local closed
  case "$app" in
    tautulli) closed="/home /settings /apix /api/../settings" ;;
    bazarr) closed="/ /apix /settings/general /api/../ /api/%2e%2e/" ;;
    sabnzbd) closed="/ /config/general/ /apix /api/../config/general/" ;;
    jackett) closed="/UI/Login /UI/Dashboard /apix /api/../UI/Login /dl/%2e%2e/UI/Login" ;;
    nzbhydra2) closed="/ /internalapi/config /getnzb/user/1 /gettorrent/user/1 /api/../internalapi/config" ;;
    syncthing) closed="/ /meta.js /restx /rest/../ /rest/debug /rest/debug/support /rest//debug/support /rest/%64ebug/support" ;;
  esac
  for path in $closed; do
    sent=$(curl -sS --path-as-is --max-time 30 -o /dev/null -w '%{http_code} %{redirect_url}' \
      -H 'Accept: text/html' --resolve "${host}:443:${addr}" --cacert "$WORK/anchor.pem" \
      "https://${host}${base}${path}" 2>"$WORK/cell.err" || true)
    echo "  ${path} with no session: ${sent%%\?*}"
    case "$sent" in
      "302 https://${DOMAIN}/auth/"*) ;;
      *) echo "${app}'s ${path} is not behind the login (${sent})"; bad=1 ;;
    esac
  done
  key=$(app_api_key "$app") || true
  [ -n "$key" ] || { echo "found no API key for ${app}"; return 1; }
  case "$app" in
    tautulli) app_api_path '/api/v2?cmd=get_settings' '"result": "success"' apikey ;;
    bazarr) app_api_path /api/system/status bazarr_version X-API-KEY: ;;
    sabnzbd) app_api_path '/api?mode=queue&output=json' '"queue"' apikey ;;
    jackett)
      app_api_path '/api/v2.0/indexers/all/results/torznab/api?t=caps' '<caps' apikey || bad=1
      # A download needs a link only a search makes. The key is checked before the link:
      # DownloadController.cs at v0.25.295. No test sets this indexer up, and Jackett says so.
      app_api_path '/dl/thepiratebay/?path=none&file=none' 'This indexer is not configured' jackett_apikey ;;
    nzbhydra2)
      app_api_path '/api?t=caps' '<caps' apikey || bad=1
      app_api_path '/torznab/api?t=caps' '<caps' apikey || bad=1
      app_api_path /getnzb/api/1 'Invalid or outdated search result ID' apikey || bad=1
      app_api_path /externalapi/v1/ping serverTime apikey ;;
    syncthing) app_api_path /rest/system/version longVersion X-API-Key: ;;
  esac || bad=1
  return "$bad"
}

# app_api_path <path> <mark> <parameter|header:>: one open path with no key, a wrong key and
# the right one. The mark is text only the right key gets, whatever the status. It reads app,
# host, base, addr and key from assert_app_api_key.
app_api_path() {
  local path=$1 mark=$2 name=$3 try sent code open bad=0 body="$WORK/app-api-body"
  for try in none wrong right; do
    case "$try" in none) sent="" ;; wrong) sent=not-the-key ;; right) sent=$key ;; esac
    local args=(-sS --max-time 30 -o "$body" -w '%{http_code}' --resolve "${host}:443:${addr}" --cacert "$WORK/anchor.pem")
    case "$name" in
      *:) [ -z "$sent" ] || args+=(-H "${name} ${sent}") ;;
      *) [ -z "$sent" ] || args+=(--get --data-urlencode "${name}=${sent}") ;;
    esac
    : >"$body"
    code=$(curl "${args[@]}" "https://${host}${base}${path}" 2>"$WORK/cell.err" || true)
    open=no
    if grep -qF -- "$mark" "$body"; then open=yes; fi
    echo "  ${app} ${path%%\?*}, ${try} key: ${code}"
    case "$try:$open" in
      right:no) echo "${app}'s ${path%%\?*} refused its own key (${code})"; bad=1 ;;
      none:yes | wrong:yes) echo "${app}'s ${path%%\?*} answered a request with ${try} key (${code})"; bad=1 ;;
    esac
  done
  return "$bad"
}

# shard_cells: the cells this run proves, one tab-separated line each: the app, the apps
# its release runs, how the chart serves it, its login and the prefixes it answers without
# a session. A `cell` run is one line from E2E_CELL_*; a `shard` run is E2E_SHARD_CELLS,
# which hack/e2ecells printed from the catalog.
shard_cells() {
  if [ -n "${E2E_SHARD_CELLS:-}" ]; then
    printf '%s' "$E2E_SHARD_CELLS" | python3 -c '
import json, sys
for cell in json.load(sys.stdin):
    print("\t".join([cell["app"], cell["apps"], cell["exposure"], cell["login"], cell.get("clientPaths") or ""]))
'
    return 0
  fi
  printf '%s\t%s\t%s\t%s\t%s\n' "${E2E_CELL_APP:-}" "${E2E_CELL_APPS:-${E2E_CELL_APP:-}}" \
    "${E2E_CELL_EXPOSURE:-path}" "${E2E_CELL_LOGIN:-portal}" "${E2E_CELL_CLIENT_PATHS:-}"
}

# shard_reset: puts the cluster back the way the next cell finds a fresh one -- no
# release, no box on this host, no Gateway answering and no source install left -- so
# every cell is still a first install of its own app set. The platform releases, the
# claims and their host directories stay: they are what the shard pays for once.
shard_reset() {
  local busy i
  log "clearing the last cell's release, Gateway, source install and box record"
  # The wiring Job is a hook, so `helm uninstall` leaves it and the data claim it holds.
  $K -n "$NS" delete job s5n-wiring --ignore-not-found --wait=true >/dev/null 2>&1 || true
  # A release the last cell left failed is uninstalled like any other.
  if $HELM -n "$NS" status s5n >/dev/null 2>&1; then
    if ! $HELM uninstall s5n -n "$NS" --wait --timeout 180s >"$WORK/shard-uninstall.txt" 2>&1; then
      cat "$WORK/shard-uninstall.txt"
      echo "the last cell's release would not uninstall, so the next cell would migrate onto it"
      return 1
    fi
  fi
  # A fresh install's pre-flight refuses a cluster whose 80 someone already answers
  # (migrate/discover's Blockers). That Gateway is box's own and the platform releases
  # stay, so the next cutover rebuilds it for its own app's hosts and certificates.
  $K -n s5n-gateway delete gateway s5n --ignore-not-found --wait=true >/dev/null 2>&1 || true
  for i in $(seq 1 90); do
    busy=$($K get svc -A -o jsonpath='{range .items[*]}{.spec.type}{" "}{.spec.ports[*].port}{"\n"}{end}' 2>/dev/null |
      grep -E '^LoadBalancer 80( |$)' || true)
    [ -z "$busy" ] && break
    if [ "$i" = 90 ]; then
      echo "the last cell's Gateway still answers on 80 after it was deleted (${busy}):"
      echo "the next cell's install would refuse the cluster as one box did not build"
      return 1
    fi
    sleep 1
  done
  # Discovery reads every workload in the source's namespace, so a leftover one would be
  # in the next cell's plan and in its release too.
  $K delete namespace "$MIGRATE_LEGACY_NS" --ignore-not-found --wait=true --timeout=120s >/dev/null 2>&1 ||
    { echo "the last cell's source install would not go, and the next cell would read it"; return 1; }
  # The box's own files: without the record, the next cutover installs rather than adopts.
  rm -f "$WORK/cluster.yaml" "$WORK/grant.yaml"
  # The next cell appends its app's block to the values file the preamble wrote.
  base_values
  # The source's tree is also the box's adopted data root, and nothing runs on it now.
  rm -rf "$WORK/source" "$WORK/hostfs/legacy"
}

# shard_box: the cells one job runs, in turn on this cluster. A `cell` is a shard of one.
# A cell that fails is diagnosed and the shard carries on where the cluster still takes
# the next one, and the run fails if any cell did.
# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
shard_box() {
  local cells app apps exposure login client_paths first=1 started wall reset_failed=0
  local failed=() proved=() skipped=()
  cells=$(shard_cells) ||
    { echo "shard: the cells this job runs did not read as a list"; fail=1; return 0; }
  [ -n "$cells" ] || { echo "shard: this job runs no cell"; fail=1; return 0; }
  while IFS=$'\t' read -r app apps exposure login client_paths; do
    [ -n "$app" ] || continue
    if [ "$reset_failed" = 1 ]; then
      # A cluster the shard could not put back proves nothing for the cells after it.
      skipped+=("$app")
      continue
    fi
    if [ "$first" = 1 ]; then
      first=0
    elif ! shard_reset; then
      reset_failed=1
      skipped+=("$app")
      continue
    fi
    export E2E_CELL_APP=$app E2E_CELL_APPS=$apps E2E_CELL_EXPOSURE=$exposure
    export E2E_CELL_LOGIN=$login E2E_CELL_CLIENT_PATHS=$client_paths
    CELL_SNAPSHOT="$WORK/final-${app}.tar.gz"
    fail=0
    started=$SECONDS
    if ! cell_one; then fail=1; fi
    wall=$((SECONDS - started))
    proved+=("$app")
    if [ "$fail" = 0 ]; then
      log "PASS (cell ${app})"
    else
      log "FAIL (cell ${app})"
      cell_diagnose
      failed+=("$app")
    fi
    echo "wall time (cell ${app}): ${wall}s"
  done <<<"$cells"
  # A shard's own line names every cell it ran; a cell's stays the scenario's.
  if [ -n "${E2E_SHARD_CELLS:-}" ]; then SCENARIO_LABEL="shard ${proved[*]}"; fi
  [ "$reset_failed" = 0 ] ||
    { echo "the shard could not put the cluster back between its cells; not run: ${skipped[*]}"; fail=1; }
  if [ "${#failed[@]}" != 0 ]; then
    echo "the cells that failed: ${failed[*]}"
    fail=1
  fi
}

# cell_resolve <url> <location>: where a browser goes next, as its host and its path, for
# the Location a page answers with: an absolute URL, an absolute path or a relative one.
cell_resolve() {
  python3 -c 'import sys, urllib.parse
parts = urllib.parse.urlsplit(urllib.parse.urljoin(sys.argv[1], sys.argv[2]))
query = ("?" + parts.query) if parts.query else ""
print("%s %s%s" % (parts.hostname or "", parts.path or "/", query))' "$1" "$2"
}

# cell_diagnose: what the cell's pods are doing, so a red cell says why. Each pod's
# phase, every container's ready flag, waiting reason and image, the events of a pod
# that never started and the last lines of its app's log. The shard driver calls it once
# per failed cell: a pod waiting on a pull says which image and that it was a pull, so a
# registry hiccup is an obvious rerun.
cell_diagnose() {
  echo "the cell's pods:"
  $K -n "$NS" get pods -o wide 2>&1 | sed 's/^/    /' || true
  $K -n "$NS" get pods -o json >"$WORK/cell-pods.json" 2>/dev/null || return 0
  python3 - "$WORK/cell-pods.json" <<'PY'
import json, sys
doc = json.load(open(sys.argv[1], encoding="utf-8"))
pulled = False
for pod in doc.get("items") or []:
    status = pod.get("status") or {}
    print("  %s: %s" % (pod["metadata"]["name"], status.get("phase")))
    for cs in (status.get("initContainerStatuses") or []) + (status.get("containerStatuses") or []):
        state = cs.get("state") or {}
        detail = next(iter(state.values()), {}) or {}
        if "running" in state:
            what = "running"
        elif "terminated" in state:
            what = "terminated %s" % detail.get("reason")
        else:
            what = "waiting %s" % detail.get("reason")
        print("    %s: ready=%s %s %s" % (cs.get("name"), cs.get("ready"), what, cs.get("image")))
        if detail.get("reason") in ("ImagePullBackOff", "ErrImagePull", "InvalidImageName"):
            pulled = True
if pulled:
    print("  the cell could not pull the image above: a registry failure, not this app -- rerun the job")
PY
  local pod
  for pod in $($K -n "$NS" get pods -l 'app.kubernetes.io/instance=s5n,s5n.io/app' -o name 2>/dev/null); do
    echo "  ${pod}: events"
    $K -n "$NS" describe "$pod" 2>/dev/null | sed -n '/^Events:/,$p' | tail -8 | sed 's/^/    /' || true
    echo "  ${pod}: the app's last lines"
    $K -n "$NS" logs "$pod" --all-containers --tail=25 2>&1 | sed 's/^/    /' || true
  done
}

