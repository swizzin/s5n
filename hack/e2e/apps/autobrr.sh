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

# e2e_app_autobrr_check: box's own account signs in with the release Secret's
# password, and the app holds no downloader the source did not have.
e2e_app_autobrr_check() {
  local base user jar="$WORK/autobrr-cell.jar" rows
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
  rows=$(python3 -c 'import json, sys
print(len(json.load(open(sys.argv[1]))))' "$WORK/autobrr-cell.json" 2>/dev/null || echo "?") || true
  [ "$rows" = 0 ] ||
    { echo "autobrr holds ${rows} downloaders, and its source had none"; return 1; }
  echo "  autobrr: its own account is box's, and it holds the source's no downloaders"
}
