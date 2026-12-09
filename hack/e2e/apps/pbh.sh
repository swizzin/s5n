# shellcheck shell=bash
# pbh's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_pbh_values <file>: the values block a cell switches pbh on with.
e2e_app_pbh_values() { # e2e_app_pbh_values <file>
  cat >>"$1" <<'EOF'

apps:
  pbh:
    enabled: true
EOF
}

# e2e_app_pbh_source: the v7 config the source's own image wrote on its first start --
# config-version 27 with no privacy block. A cell runs no downloader: the client the
# migration re-keys is the groups lane's.
e2e_app_pbh_source() {
  local file="${CELL_SRC}/var/data/pbh/config/config.yml"
  for _ in $(seq 1 150); do
    [ -f "$file" ] && break
    sleep 2
  done
  [ -f "$file" ] || { echo "the source PeerBanHelper wrote no config.yml"; return 1; }
  grep -qx 'config-version: 27' "$file" ||
    { echo "the source PeerBanHelper wrote '$(sed -n '1p' "$file")', want config-version: 27"; return 1; }
  if grep -q '^privacy:' "$file"; then
    echo "the source PeerBanHelper's config has a privacy block, and the v7 config this fixture runs has none"
    return 1
  fi
  echo "  pbh: the source's config.yml is a v7 shape (config-version 27, no privacy block)"
}

# e2e_app_pbh_check: the box's file is past the migration that writes the privacy block
# back, its analytics switch is off, the app answers its own token, and the one
# downloader it holds is the release's qBittorrent.
e2e_app_pbh_check() {
  local conf version token qbit
  conf=$(config_read "$CLUSTER" "$CONFIG_PATH/pbh/config/config.yml") || {
    echo "could not read the migrated PeerBanHelper config"; return 1; }
  grep -qx '  analytics: false' <<<"$conf" ||
    { echo "the migrated PeerBanHelper's config does not say analytics: false:"; sed -n '/^privacy:/,+4p' <<<"$conf"; return 1; }
  version=$(sed -n 's/^config-version: *//p' <<<"$conf") || true
  [ "${version:-0}" -ge 41 ] ||
    { echo "the migrated PeerBanHelper's config is at version ${version:-none}, and its own migrations did not run"; return 1; }
  echo "  pbh: its config is at version ${version} and says analytics: false"
  token=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.pbh-token}' 2>/dev/null | base64 -d || true)
  [ -n "$token" ] || { echo "the release Secret holds no PeerBanHelper token"; return 1; }
  migrate_forward "$NS" svc/pbh 9898 || return 1
  curl -sS --max-time 20 -H "Authorization: Bearer ${token}" \
    "http://127.0.0.1:${MIGRATE_PF_PORT}/api/downloaders" >"$WORK/pbh-cell.json" 2>/dev/null || true
  migrate_forward_stop
  # Its source had no downloader; the Job adds the release's qBittorrent, one row.
  qbit=$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' 2>/dev/null |
    python3 -c 'import json, sys
print(json.load(sys.stdin)["qbittorrent"]["url"])' 2>/dev/null || true) || true
  [ -n "$qbit" ] || { echo "the wiring config names no qBittorrent"; return 1; }
  python3 - "$WORK/pbh-cell.json" "${qbit%/}/api/v2" <<'PY' || return 1
import json, sys

path, want = sys.argv[1:3]
rows = (json.load(open(path)).get("data") or [])
print("  pbh holds: %s" % [(r.get("name"), r.get("endpoint")) for r in rows])
if len(rows) != 1:
    sys.exit("PeerBanHelper holds %d downloaders, want the one the Job made for the release's qBittorrent"
             % len(rows))
if (rows[0].get("endpoint") or "").rstrip("/") != want:
    sys.exit("it dials %r, want the release's %r" % (rows[0].get("endpoint"), want))
print("  pbh: its own token answers, and its one downloader is the release's qBittorrent")
PY
}
