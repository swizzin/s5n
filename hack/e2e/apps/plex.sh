# shellcheck shell=bash
# plex's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_plex_values <file>: the values block a cell switches plex on with.
e2e_app_plex_values() { # e2e_app_plex_values <file>
  cat >>"$1" <<'EOF'

apps:
  plex:
    enabled: true
EOF
}

# e2e_app_plex_before_start: the image the source runs, and the one the seed's own
# shell runs, is the chart's pin: a migration is not about the app's version.
e2e_app_plex_before_start() {
  # shellcheck disable=SC2034 # read by migrate_apps_source_spec and the Plex shell
  MIGRATE_PLEX_IMAGE=$(chart_image plex) ||
    { echo "could not read the chart's plex pin from charts/s5n/variants.yaml"; return 1; }
}

# e2e_app_plex_source: nothing to seed while it runs. Plex builds its library database
# on its first start, and one this script created is one Plex refuses to open.
e2e_app_plex_source() {
  echo "  plex: its first start built the database the migration reads"
}

# e2e_app_plex_after_stop: the rows a library holds, the account token a claimed server
# keeps, and the artwork and caches a migration carries or leaves. Written once the
# source has stopped, so nothing Plex does at shutdown can prune the fixture.
e2e_app_plex_after_stop() {
  local dir="${CELL_SRC}/var/data/plex"
  migrate_seed_plex "$dir" || return 1
  migrate_seed_plex_token "$dir" || return 1
  migrate_source_plex_covers "$dir" || return 1
}

# e2e_app_plex_check: the runner Job's own record, the library database it rewrote
# under /data/media, and the server reading it.
e2e_app_plex_check() {
  local dir="$CONFIG_PATH/plex" rows expected i left
  migrate_check_runner plex || return 1
  $K -n "$NS" scale statefulset plex --replicas=0 >/dev/null ||
    { echo "could not stop Plex to read the database it was migrated with"; return 1; }
  left=""
  for _ in $(seq 1 90); do
    left=$($K -n "$NS" get pods -l app.kubernetes.io/name=plex -o name 2>/dev/null || true)
    [ -z "$left" ] && break
    sleep 2
  done
  [ -z "$left" ] || { echo "Plex is still running (${left}): the database is open and cannot be read"; return 1; }
  rows=$(migrate_plex_rows "$dir") || {
    echo "the migrated library database cannot be read with Plex's shell"; return 1; }
  # Every path the source stored under /data/library is under the box's /data/media;
  # the plex:// GUID and directories.path are not paths and are left as they were.
  local bad=""
  while IFS= read -r line; do
    case "$line" in
      root:* | part:* | stream:*)
        case "$line" in
          *"/data/library"*) bad+="${line}"$'\n' ;;
        esac
        ;;
    esac
  done <<<"$rows"
  if [ -n "$bad" ]; then
    echo "the migrated database still names the source's paths:"; printf '%s' "$bad" | sed 's/^/    /'; return 1
  fi
  for want in "root:/data/media/" "part:/data/media/" "stream:file:///data/media/"; do
    case "$rows" in
      *"$want"*) ;;
      *) echo "the migrated database has no row under ${want}:"; printf '%s\n' "$rows" | sed 's/^/    /'; return 1 ;;
    esac
  done
  # The GUIDs say which rows are paths and which are not.
  case "$rows" in
    *"guid:plex://movie/"*) ;;
    *) echo "the plex:// GUID was rewritten, and it is not a path:"; printf '%s\n' "$rows" | sed 's/^/    /'; return 1 ;;
  esac
  echo "  plex: the library's paths are under /data/media, and its plex:// GUID is untouched"
  expected=$(chart_image plex) ||
    { echo "could not read the chart's plex pin"; return 1; }
  $K -n "$NS" scale statefulset plex --replicas=1 >/dev/null ||
    { echo "could not start the migrated Plex"; return 1; }
  wait_image_ready plex-0 "$expected" ||
    { echo "Plex is not ready on the chart's ${expected} after the migration (it runs $(pod_image plex-0 || true))"; return 1; }
  migrate_check_plex_identity
}
