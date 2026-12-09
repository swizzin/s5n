# shellcheck shell=bash
# qui's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_qui_values <file>: the values block a cell switches qui on with.
e2e_app_qui_values() { # e2e_app_qui_values <file>
  cat >>"$1" <<'EOF'

apps:
  qui:
    enabled: true
EOF
}

# e2e_app_qui_source: the one account qui allows, made by its own CLI under a name that
# is not box's, so the migration has to make it box's.
e2e_app_qui_source() {
  local pwfile="$WORK/source/source-account-password"
  if [ ! -s "$pwfile" ]; then
    printf '%s' "$(openssl rand -hex 16)" >"$pwfile"
    chmod 600 "$pwfile"
  fi
  migrate_source_account qui "$MIGRATE_SOURCE_ACCOUNT" "$pwfile"
}

# e2e_app_qui_check: box's own account signs in with the release Secret's password, and
# the one instance it holds is the release's qBittorrent.
e2e_app_qui_check() {
  local base qbit
  QUI_USER=s5n
  QUI_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.qui-password}' 2>/dev/null |
    base64 -d || true)
  [ -n "$QUI_PASSWORD" ] || { echo "the release Secret holds no qui-password"; return 1; }
  base=$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' 2>/dev/null |
    python3 -c 'import json, sys
print((json.load(sys.stdin).get("qui") or {}).get("urlBase") or "/qui")' 2>/dev/null || true) || true
  [ -n "$base" ] || base=/qui
  port_forward qui-0 7476 || return 1
  qui_session "$base"
  curl -sS -H "Cookie: ${QUI_COOKIE}" \
    "http://127.0.0.1:${PF_PORT}${base}/api/instances/" >"$WORK/qui-cell.json" 2>/dev/null || true
  port_forward_stop
  echo "  qui: POST ${base}/api/auth/login as ${QUI_USER}: ${QUI_LOGIN_CODE}"
  [ "$QUI_LOGIN_CODE" = 200 ] ||
    { echo "qui refused the account box owns (${QUI_LOGIN_CODE}): ${QUI_LOGIN_BODY:-}"; return 1; }
  # Its source had no instance; the Job adds the release's qBittorrent, one row.
  qbit=$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' 2>/dev/null |
    python3 -c 'import json, sys
print(json.load(sys.stdin)["qbittorrent"]["url"])' 2>/dev/null || true) || true
  [ -n "$qbit" ] || { echo "the wiring config names no qBittorrent"; return 1; }
  python3 - "$WORK/qui-cell.json" "${qbit%/}" <<'PY' || return 1
import json, sys

path, want = sys.argv[1:3]
rows = json.load(open(path))
print("  qui holds: %s" % [(r.get("name"), r.get("host")) for r in rows])
if len(rows) != 1:
    sys.exit("qui holds %d instances, want the one the Job made for the release's qBittorrent"
             % len(rows))
row = rows[0]
if (row.get("host") or "").rstrip("/") != want:
    sys.exit("it dials %r, want the release's %r" % (row.get("host"), want))
print("  qui: its own account is box's, and its one instance is the release's qBittorrent")
PY
}
