# shellcheck shell=bash
# sonarr's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_sonarr_values <file>: the values block a cell switches sonarr on with.
e2e_app_sonarr_values() { # e2e_app_sonarr_values <file>
  cat >>"$1" <<'EOF'

apps:
  sonarr:
    enabled: true
EOF
}

# e2e_app_sonarr_source <src> <key out>: one root folder on the source's mount, through
# the app's own API. A cell runs no download client: the Arrs' and clients' wiring is
# the groups lane's, and this Arr's check reads its root folder.
e2e_app_sonarr_source() { # e2e_app_sonarr_source <src> <key out>
  local src=${1:-${CELL_SRC:-}} keyout=${2:-$WORK/source/sonarr.key}
  migrate_source_arr sonarr 8989 TV /library/TV "$src/var/data/sonarr/config.xml" "$keyout" "" ||
    return 1
  echo "  sonarr: one root folder on the source's mount"
}

# e2e_app_sonarr_check <key>: the root folder the migration renamed onto the box's
# category, answered with the source's own API key.
e2e_app_sonarr_check() { # e2e_app_sonarr_check <key>
  local key=${1:-$WORK/source/sonarr.key}
  migrate_apps_check_arr sonarr 8989 tv "" "" "$key"
}

# the cell probe: a comment only
