# shellcheck shell=bash
# autobrr's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_autobrr_values <file>: the values block a cell switches autobrr on with.
e2e_app_autobrr_values() { # e2e_app_autobrr_values <file>
  cat >>"$1" <<'EOF'

apps:
  autobrr:
    enabled: true
EOF
}

# e2e_app_autobrr_source: the one account autobrr allows, made by its own CLI under a
# name that is not box's, so the migration has to make it box's.
e2e_app_autobrr_source() {
  local pwfile="$WORK/source/source-account-password"
  if [ ! -s "$pwfile" ]; then
    printf '%s' "$(openssl rand -hex 16)" >"$pwfile"
    chmod 600 "$pwfile"
  fi
  migrate_source_account autobrr "$MIGRATE_SOURCE_ACCOUNT" "$pwfile"
}

# e2e_app_autobrr_check [<type>...]: box's own account signs in, and autobrr holds
# exactly one downloader of each type named -- the release's qBittorrent by default,
# which is a cell's one; a group names the Arr types beside it. The names are the
# operator's and the migration keeps them, so what is asserted is the type; the
# qBittorrent row's address is asserted too, because it carries no credential (an Arr's
# key is masked by autobrr's API, and the receipt's own test is what proves that one).
e2e_app_autobrr_check() { # e2e_app_autobrr_check [<type>...]
  local base user jar="$WORK/autobrr-cell.jar" qbit
  local want=("$@")
  [ "${#want[@]}" -gt 0 ] || want=(QBITTORRENT)
  read -r base user <<<"$(
    $K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' 2>/dev/null |
      python3 -c 'import json, sys
cfg = json.load(sys.stdin)
print(cfg["autobrr"]["urlBase"], cfg["autobrr"]["username"])' 2>/dev/null || true)" || true
  [ -n "$base" ] || { echo "the wiring config names no autobrr"; return 1; }
  # shellcheck disable=SC2034 # read by autobrr_session
  AUTOBRR_USER=$user
  AUTOBRR_PASSWORD=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.autobrr-password}' 2>/dev/null |
    base64 -d || true)
  [ -n "$AUTOBRR_PASSWORD" ] || { echo "the release Secret holds no autobrr-password"; return 1; }
  port_forward autobrr-0 7474 || return 1
  autobrr_session "$base" "$jar"
  curl -sS -b "$jar" "http://127.0.0.1:${PF_PORT}${base}/api/downloaders" >"$WORK/autobrr-cell.json" 2>/dev/null || true
  port_forward_stop
  echo "  autobrr: POST ${base}/api/auth/login as ${user}: ${AUTOBRR_LOGIN_CODE}"
  [ "$AUTOBRR_LOGIN_CODE" = 204 ] ||
    { echo "autobrr refused the account box owns (${AUTOBRR_LOGIN_CODE})"; return 1; }
  qbit=$($K -n "$NS" get cm s5n-wiring -o jsonpath='{.data.wiring\.json}' 2>/dev/null |
    python3 -c 'import json, sys
print(json.load(sys.stdin)["qbittorrent"]["url"])' 2>/dev/null || true) || true
  [ -n "$qbit" ] || { echo "the wiring config names no qBittorrent"; return 1; }
  python3 - "$WORK/autobrr-cell.json" "${qbit%/}" "${want[@]}" <<'PY' || return 1
import json, sys

path, qbit = sys.argv[1:3]
want = sorted(sys.argv[3:])
rows = json.load(open(path))
print("  autobrr holds: %s" % ", ".join("%s(%s)" % (r.get("name"), r.get("type")) for r in rows))
problems = []
held = sorted(row.get("type") or "" for row in rows)
if held != want:
    problems.append("its downloaders are %s, want one of each %s" % (held, want))
for row in rows:
    if row.get("type") != "QBITTORRENT":
        continue
    if (row.get("host") or "").rstrip("/") != qbit:
        problems.append("its qBittorrent dials %r, want the release's %r" % (row.get("host"), qbit))
if problems:
    sys.exit("\n  ".join(["autobrr:"] + problems))
print("  autobrr: its own account is box's, and its downloaders are the release's")
PY
}
