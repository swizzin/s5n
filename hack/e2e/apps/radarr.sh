# shellcheck shell=bash
# radarr's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_radarr_values <file>: the values block a cell switches radarr on with.
e2e_app_radarr_values() { # e2e_app_radarr_values <file>
  cat >>"$1" <<'EOF'

apps:
  radarr:
    enabled: true
EOF
}

# e2e_app_radarr_source <src> <key out>: one root folder on the source's mount, through
# the app's own API. A cell runs no download client: the Arrs' and clients' wiring is
# the groups lane's, and this Arr's check reads its root folder.
e2e_app_radarr_source() { # e2e_app_radarr_source <src> <key out>
  local src=${1:-${CELL_SRC:-}} keyout=${2:-$WORK/source/radarr.key}
  migrate_source_arr radarr 7878 Movies /library/Movies "$src/var/data/radarr/config.xml" "$keyout" "" ||
    return 1
  echo "  radarr: one root folder on the source's mount"
}

# e2e_app_radarr_check <key>: the root folder the migration renamed onto the box's
# category, answered with the source's own API key.
e2e_app_radarr_check() { # e2e_app_radarr_check <key>
  local key=${1:-$WORK/source/radarr.key}
  migrate_apps_check_arr radarr 7878 movies "" "" "$key"
}
