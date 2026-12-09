# shellcheck shell=bash
# qbittorrent's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_qbittorrent_values <file>: the values block a cell switches qbittorrent on with.
e2e_app_qbittorrent_values() { # e2e_app_qbittorrent_values <file>
  cat >>"$1" <<'EOF'

apps:
  qbittorrent:
    enabled: true
EOF
}

# e2e_app_qbittorrent_before_start: the app writes no config on a first start, so the
# WebUI login the seed signs in with is written first, as an older install's was.
e2e_app_qbittorrent_before_start() {
  local src=${CELL_SRC:-}
  MIGRATE_QBIT_PASSWORD=$(openssl rand -hex 16)
  printf '%s' "$MIGRATE_QBIT_PASSWORD" >"$WORK/source/qbittorrent-password"
  chmod 600 "$WORK/source/qbittorrent-password"
  migrate_legacy_conf "$src/var/data/qbittorrent/qBittorrent/qBittorrent.conf" \
    "$MIGRATE_QBIT_PASSWORD" ||
    { echo "could not write the source qBittorrent's config"; return 1; }
  # An operator's script is one that runs: its execute bit travels.
  migrate_seed_script "$src/var/data/qbittorrent"
}

# e2e_app_qbittorrent_source <password file>: its own preferences and categories
# through its API, and one torrent, so the read-back has a save path to see moved.
e2e_app_qbittorrent_source() { # e2e_app_qbittorrent_source [password file]
  local pwfile=${1:-$WORK/source/qbittorrent-password}
  migrate_source_qbittorrent "$pwfile" || return 1
  migrate_source_torrent "$pwfile"
}

# e2e_app_qbittorrent_check: the save path the plan moved onto /data, the categories it
# kept, and the one torrent still in the category it was in.
e2e_app_qbittorrent_check() {
  local pass rc
  pass=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qbittorrent-password}' 2>/dev/null |
    base64 -d || true)
  [ -n "$pass" ] || { echo "the release Secret holds no qbittorrent-password"; return 1; }
  migrate_forward "$NS" svc/qbittorrent "$MIGRATE_QBIT_PORT" || return 1
  migrate_check_qbittorrent "$pass"
  rc=$?
  migrate_forward_stop
  [ "$rc" = 0 ] || return "$rc"
  migrate_check_script "$CONFIG_PATH/qbittorrent"
}
