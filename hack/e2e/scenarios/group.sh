# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- scenario: group --------------------------------------------------------
# One wiring group: the stack hack/e2e/groups.yaml draws, its apps switched on by
# their own values blocks, and every catalog edge inside it proved twice -- on the
# install's receipt, and on the receipt of the wiring Job run again once every pod is
# up. hack/e2egroups prints the matrix: the apps, the receipt rows, and whether the
# group is the one whose references are seeded in a source install and migrated.
#
# What a group proves that a cell cannot is the wiring between apps: the receipt row
# each caller writes is the Job's own test of the callee through the app's API, so a
# row on the second run is a call that reached its callee from the running app -- and
# an ingress rule the catalog's `calls` did not derive is a refusal here.

# group_values <file> <app>...: one values file for the group, from each app's own
# block (hack/e2e/apps/<app>.sh). Which instances exist and what the grant owns stay
# the grant's: a group switches apps on and names no instance.
group_values() { # group_values <file> <app>...
  local file=$1 app tmp
  shift
  tmp="$WORK/group-values"
  rm -rf "$tmp"
  mkdir -p "$tmp"
  for app in "$@"; do
    : >"$tmp/$app.yaml"
    cell_values "$app" "$tmp/$app.yaml" ||
      { echo "group: ${app} carries no values block, and every app file has one"; return 1; }
  done
  python3 - "$file" "$tmp" "$@" <<'PY'
import os, sys, yaml

path, tmp = sys.argv[1:3]
doc = yaml.safe_load(open(path, encoding="utf-8")) or {}
apps = doc.setdefault("apps", {})
for app in sys.argv[3:]:
    block = yaml.safe_load(open(os.path.join(tmp, app + ".yaml"), encoding="utf-8")) or {}
    for name, entry in (block.get("apps") or {}).items():
        apps.setdefault(name, {}).update(entry or {})
open(path, "w", encoding="utf-8").write(yaml.safe_dump(doc, sort_keys=False))
PY
}

# group_receipt <row>...: the Job's word on each row the group's edges write, from the
# install's receipt and from the run after it. A row one run writes and another reports
# differently (Seerr's setup is the one) is the same edge either way: the row is taken
# from the newer receipt, then from the older. A row neither has, or one that failed, is
# the group's failure; pending and skipped carry the Job's reason and pass.
group_receipt() { # group_receipt <row>...
  $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.status\.json}' >"$WORK/group-receipt-2.json" ||
    { echo "the release published no wiring status in ${NS}"; return 1; }
  python3 - "$WORK/group-receipt-1.json" "$WORK/group-receipt-2.json" "$@" <<'PY'
import json, sys

runs = []
for path in sys.argv[1:3]:
    try:
        runs.append(json.load(open(path, encoding="utf-8")))
    except (OSError, ValueError):
        runs.append({})
newest = runs[1]
problems = []
if newest.get("status") != "ok":
    problems.append("the Job's receipt is %r, and a group's runs ok" % newest.get("status"))
for want in sys.argv[3:]:
    step = None
    for doc in (newest, runs[0]):
        for name in want.split("|"):
            step = next((s for s in doc.get("steps") or [] if s.get("name") == name), None)
            if step:
                break
        if step:
            break
    if step is None:
        problems.append("%s: neither receipt has such a row" % want)
        continue
    detail = step.get("detail") or ""
    print("  %-34s %-8s %s" % (step.get("name"), step.get("result"), detail))
    if step.get("result") not in ("ok", "pending", "skipped"):
        problems.append("%s: %s" % (step.get("name"), step.get("result")))
    elif step.get("result") != "ok" and not detail:
        problems.append("%s is %s with no reason" % (step.get("name"), step.get("result")))
if problems:
    print("the wiring receipt:", file=sys.stderr)
    for problem in problems:
        print("  " + problem, file=sys.stderr)
    sys.exit(1)
PY
}

# group_edge_tests <row>...: the wiring Job run again, once every pod of the group is
# up. Each of the Job's steps proves the caller's reference through the app's own test
# endpoint before it writes anything -- the Arr's download-client test, Prowlarr's
# application test, autobrr's downloader test, qui's instance test -- so an `ok` row
# from this run is a call that reached its callee from the running app, and an ingress
# rule the catalog's `calls` did not derive is a refusal here. It is the same helpers
# the install uses, not a second copy of them.
group_edge_tests() { # group_edge_tests <row>...
  log "the wiring Job again: each caller's own test of each callee, from a fresh run"
  if ! rerun_wiring "$WORK/group-wiring.txt"; then
    echo "the second wiring run did not finish:"
    tail -20 "$WORK/group-wiring.txt"
    return 1
  fi
  group_receipt "$@"
}


# group_migrate_box <app>...: the cross-app group, which is a migration: the source's
# apps are seeded through their own APIs so every reference points at a source
# address, the source stops, box cuts over with the group's values, and each reference
# is read back through the app that holds it. The apps are the group's, so the
# cross-references cells do not hold are read back here and nowhere else.
# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
group_migrate_box() { # group_migrate_box <app>...
  local source_apps=("$@") src="$WORK/hostfs/legacy" puid pgid app instance folder snapshot bazarr_secret
  puid=$(id -u)
  pgid=$(id -g)
  if [ "$puid" = 0 ] || [ "$pgid" = 0 ]; then
    echo "the migration's seedbox user ${puid}:${pgid} must not be root: box runs as root here"; fail=1; return 0
  fi
  DATA_PATH="$src/var/data"
  CONFIG_PATH="$WORK/hostfs/config"
  mkdir -p "$WORK/source"
  BOX_TMP="$WORK/box-tmp"
  rm -rf "$BOX_TMP"
  mkdir -p "$BOX_TMP"
  chmod 700 "$BOX_TMP"
  # The pins a source install names outside `migrate`: the chart's own images.
  MIGRATE_QUI_IMAGE=$(chart_image qui) ||
    { echo "could not read the chart's qui pin"; fail=1; return 0; }
  MIGRATE_AUTOBRR_IMAGE=$(chart_image autobrr) ||
    { echo "could not read the chart's autobrr pin"; fail=1; return 0; }

  log "the source install's host tree under ${src}"
  docker exec "${CLUSTER}-control-plane" bash -c "
    rm -rf '$CONFIG_PATH' '$WORK/hostfs/data'
    mkdir -p '$CONFIG_PATH'
    chown -R '${puid}:${pgid}' '$WORK/hostfs'" ||
    { echo "could not clear the preamble's host roots"; fail=1; return 0; }
  mkdir -p "$src/var/data/Downloads" "$src/var/data/library/Movies" "$src/var/data/library/TV" \
    "$src/var/data/library/Music"
  for tree in Movies TV; do
    printf 's5n e2e: a file in the source library\n' >"$src/var/data/library/${tree}/s5n-e2e.mkv"
  done
  for app in "${source_apps[@]}"; do
    mkdir -p "$src/var/data/${app}"
    printf 's5n e2e: this config directory was the source install\n' >"$src/var/data/${app}/.s5n-e2e-source"
  done
  # One hardlinked pair per Arr: the download and the import are the same inode, which
  # is what the data contract exists to keep.
  for instance in sonarr radarr lidarr; do
    arr_facts "$instance" || { fail=1; return 0; }
    folder=${ARR_FOLDER#/library/}
    mkdir -p "$src/var/data/Downloads/${ARR_DOWNLOAD}" "$src/var/data/library/${folder}"
    printf 's5n e2e: a downloaded file, and the import that is the same inode\n' \
      >"$src/var/data/Downloads/${ARR_DOWNLOAD}/${instance}.mkv"
    ln -f "$src/var/data/Downloads/${ARR_DOWNLOAD}/${instance}.mkv" \
      "$src/var/data/library/${folder}/${instance}.mkv"
  done
  MIGRATE_QBIT_PASSWORD=$(openssl rand -hex 16)
  printf '%s' "$MIGRATE_QBIT_PASSWORD" >"$WORK/source/qbittorrent-password"
  chmod 600 "$WORK/source/qbittorrent-password"
  migrate_legacy_conf "$src/var/data/qbittorrent/qBittorrent/qBittorrent.conf" "$MIGRATE_QBIT_PASSWORD" ||
    { echo "could not write the source qBittorrent's config"; fail=1; return 0; }
  # The categories the Arrs' grabs are in, each with no save path of its own.
  MIGRATE_DOWNLOAD_CATEGORIES="TV Movies lidarr"
  node_root "$CLUSTER" "chown -R '$puid:$pgid' '$WORK/hostfs/legacy'
    find '$WORK/hostfs/legacy' -type d -exec chmod a+rwx {} +
    find '$WORK/hostfs/legacy' -type f -exec chmod a+r {} +" ||
    { echo "could not give the source tree to ${puid}:${pgid}"; fail=1; return 0; }

  log "the source install: ${source_apps[*]} over host directories, in namespace ${MIGRATE_LEGACY_NS}"
  migrate_source_apps "$WORK/source-manifests.yaml" "$src" "$puid" "$pgid" "${source_apps[@]}" ||
    { fail=1; return 0; }
  if ! $K apply -f "$WORK/source-manifests.yaml" >"$WORK/source-apply.txt" 2>&1; then
    cat "$WORK/source-apply.txt"; fail=1; return 0
  fi
  for app in "${source_apps[@]}"; do
    if ! $K -n "$MIGRATE_LEGACY_NS" rollout status "deployment/${app}" --timeout=600s; then
      echo "${app} never became ready in the source install"
      $K -n "$MIGRATE_LEGACY_NS" get pods
      fail=1; return 0
    fi
  done

  # ---- the seed, each through the app's own API ---------------------------
  log "seeding the source: the clients, the Arrs and one reference per app"
  if ! migrate_source_qbittorrent "$WORK/source/qbittorrent-password"; then
    fail=1; return 0
  fi
  for instance in sonarr radarr; do
    arr_facts "$instance" || { fail=1; return 0; }
    if ! migrate_source_arr "$instance" "$ARR_PORT" "$ARR_DOWNLOAD" "$ARR_FOLDER" \
      "$src/var/data/${instance}/config.xml" "$WORK/source/${instance}.key" \
      "$WORK/source/qbittorrent-password"; then
      echo "could not seed the source ${instance}"
      fail=1; return 0
    fi
    echo "  ${instance}: root folder ${ARR_FOLDER}, download category ${ARR_DOWNLOAD}, download client $(cat "$WORK/source/${instance}.client-id")"
  done
  if ! e2e_app_lidarr_source "$src" "$WORK/source/lidarr.key" "$WORK/source/lidarr.client-id"; then
    echo "could not seed the source lidarr"; fail=1; return 0
  fi
  # The Arrs' own accounts exist before anything registers them.
  if ! e2e_app_qui_source; then fail=1; return 0; fi
  if ! e2e_app_autobrr_source; then fail=1; return 0; fi
  if ! e2e_app_prowlarr_source "$src" "$WORK/source/prowlarr.key" \
    "$(cat "$WORK/source/sonarr.key")" "$(cat "$WORK/source/radarr.key")" "$(cat "$WORK/source/lidarr.key")"; then
    echo "could not seed the source prowlarr"; fail=1; return 0
  fi
  if ! migrate_source_qui_instance "$MIGRATE_QUI_INSTANCE" "http://qbittorrent:${MIGRATE_QBIT_PORT}"; then
    fail=1; return 0
  fi
  if ! migrate_source_qui_arr_instances sonarr radarr; then
    fail=1; return 0
  fi
  if ! migrate_source_autobrr_clients sonarr radarr; then
    echo "could not seed the source autobrr's downloaders"; fail=1; return 0
  fi
  if ! e2e_app_bazarr_source "$src" "$WORK/source/bazarr.key" \
    "$(cat "$WORK/source/sonarr.key")" "$(cat "$WORK/source/radarr.key")"; then
    echo "could not seed the source bazarr"; fail=1; return 0
  fi
  if ! e2e_app_jellyfin_source "$MIGRATE_APPS_JF_USER" "$MIGRATE_APPS_JF_PASSWORD"; then
    echo "could not seed the source jellyfin"; fail=1; return 0
  fi
  if ! e2e_app_seerr_source "$(cat "$WORK/source/jellyfin-seerr.key")"; then
    echo "could not seed the source seerr"; fail=1; return 0
  fi
  [ "$fail" = 0 ] || return 0
  # The apps write their databases as they run, and the snapshot copies them live.
  sleep 10

  # ---- stopping the source, the way an operator cuts over ------------------
  log "stopping the source, and installing beside it"
  $K -n "$MIGRATE_LEGACY_NS" scale deployment --all --replicas=0 >/dev/null
  for app in "${source_apps[@]}"; do
    $K -n "$MIGRATE_LEGACY_NS" wait --for=delete pod -l "app=${app}" --timeout=180s >/dev/null 2>&1 || true
  done
  snapshot="$WORK/final.tar.gz"

  log "box migrate cutover: the snapshot, then ${name} onto this cluster"
  if ! box_migrate migrate cutover --yes --out "$snapshot" --no-prior-discover \
    --kubeconfig "$WORK/kubeconfig" --namespace "$MIGRATE_LEGACY_NS" --root / \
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
  if ! apps_ready "group-${name}" "after the migration"; then
    $K -n "$NS" get pods
    return 0
  fi

  # ---- every reference, read back through the app that holds it -----------
  log "the migrated references, each read back through its own app"
  for instance in sonarr radarr; do
    arr_facts "$instance" || { fail=1; return 0; }
    migrate_apps_check_arr "$instance" "$(release_port "$instance")" "$ARR_CATEGORY" "$ARR_DOWNLOAD" \
      "$(cat "$WORK/source/${instance}.client-id")" "$WORK/source/${instance}.key" || fail=1
  done
  e2e_app_lidarr_check "$WORK/source/lidarr.key" "$WORK/source/lidarr.client-id" || fail=1
  e2e_app_prowlarr_check "$WORK/source/prowlarr.key" || fail=1
  e2e_app_qui_check || fail=1
  # autobrr holds one downloader per edge the group runs: the release's qBittorrent
  # and an Arr client each, which the migration seeded under names of its own.
  e2e_app_autobrr_check QBITTORRENT SONARR RADARR LIDARR || fail=1
  bazarr_secret=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.bazarr-apikey}' 2>/dev/null | base64 -d || true)
  [ -n "$bazarr_secret" ] || { echo "the release Secret holds no bazarr-apikey"; fail=1; }
  if [ -n "$bazarr_secret" ]; then
    printf '%s\n' "$bazarr_secret" >"$WORK/source/bazarr.secret"
    e2e_app_bazarr_check "$WORK/source/bazarr.secret" || fail=1
  fi
  e2e_app_jellyfin_check "$MIGRATE_APPS_JF_USER" "$MIGRATE_APPS_JF_PASSWORD" || fail=1
  e2e_app_seerr_check || fail=1
  [ "$fail" = 0 ] || return 0
}

# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
group_box() {
  UNIT_ARGS=(--unit-dir "$WORK/units")
  local name=${E2E_GROUP_NAME:-} apps=${E2E_GROUP_APPS:-} receipts=${E2E_GROUP_RECEIPTS:-}
  local migrate=${E2E_GROUP_MIGRATE:-false}
  # The final lines name the group, as a cell's name their app.
  SCENARIO_LABEL="group ${name}"
  case "${E2E_GROUP_NAME:-}" in
    [a-z0-9] | [a-z0-9][a-z0-9-]*) ;;
    *)
      echo "group: E2E_GROUP_NAME='${E2E_GROUP_NAME:-}' is not a group name; hack/e2egroups prints the matrix" >&2
      exit 2
      ;;
  esac
  [ -n "$apps" ] || { echo "group: E2E_GROUP_APPS names no apps; hack/e2egroups prints the matrix"; fail=1; return 0; }
  [ -n "$receipts" ] || { echo "group: E2E_GROUP_RECEIPTS names no row; hack/e2egroups prints the matrix"; fail=1; return 0; }
  # box's --apps is the grant's allow list; the values file is the apps' own switches.
  APPS=$(printf '%s' "$apps" | tr ' ' ',')
  log "group ${name}: the release runs ${apps}"
  # shellcheck disable=SC2086 # one app name per word, from the matrix
  group_values "$WORK/values.yaml" $apps || { fail=1; return 0; }
  if [ "$migrate" = true ]; then
    # shellcheck disable=SC2086 # one app name per word, from the matrix
    group_migrate_box $apps
  else
    # shellcheck disable=SC2086 # one app name per word, from the matrix
    group_install_box $apps
  fi
  [ "$fail" = 0 ] || return 0
  # The install's receipt is kept: the run after it replaces rows that say something
  # different the second time (Seerr's setup), and both are the Job's word on an edge.
  $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.status\.json}' >"$WORK/group-receipt-1.json" ||
    { echo "the release published no wiring status in ${NS}"; fail=1; return 0; }
  # The group's own proof, whichever way it installed.
  # shellcheck disable=SC2086 # one row per word, from the matrix
  group_receipt $receipts || fail=1
  # shellcheck disable=SC2086 # one row per word, from the matrix
  group_edge_tests $receipts || fail=1
  # The torrent group runs rTorrent with Flood and autobrr, the two clients
  # that add at the daemon's default directory through the method filter.
  case "${E2E_GROUP_NAME:-}" in
    torrent)
      log "the torrent group's live default-directory adds"
      e2e_app_flood_rtorrent_add_check || fail=1
      e2e_app_autobrr_rtorrent_add_check || fail=1
      ;;
  esac
}

# group_install_box <app>...: the group switched on by a fresh install: the platform
# layer, the box's release with every app in the group, and the app set and image the
# release reports.
group_install_box() { # group_install_box <app>...
  local app image running want
  log "box bootstrap: the platform layer, then the ${name} group"
  if bootstrap "$WORK/bootstrap1.txt"; then
    cat "$WORK/bootstrap1.txt"
  else
    cat "$WORK/bootstrap1.txt"; fail=1; return 0
  fi
  has_receipt "$WORK/bootstrap1.txt" ||
    { echo "the install printed no wiring receipt row"; fail=1; }
  apps_ready "group-${name}" "after the install" || return 0
  # The app set is the group's, and each app runs the image the chart blessed for it.
  want=$(printf '%s\n' "$@" | sort -u | tr '\n' ' ')
  running=$($K -n "$NS" get pods -l 'app.kubernetes.io/instance=s5n,s5n.io/app' \
    -o jsonpath='{range .items[*]}{.metadata.labels.s5n\.io/app}{"\n"}{end}' 2>/dev/null |
    sort -u | tr '\n' ' ') || true
  echo "  apps running: ${running:-none}"
  [ "$running" = "$want" ] ||
    { echo "the group runs ${running:-nothing}, want ${want}"; fail=1; }
  for app in "$@"; do
    image=$(chart_image "$app") || { echo "could not read the chart's ${app} pin"; fail=1; return 0; }
    wait_image_ready "${app}-0" "$image" ||
      { echo "${app}-0 is not ready on the chart's ${image} (it runs $(pod_image "${app}-0" || true))"; fail=1; }
  done
}

