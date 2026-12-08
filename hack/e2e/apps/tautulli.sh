# shellcheck shell=bash
# tautulli's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_tautulli_values <file>: the values block a cell switches tautulli on with.
e2e_app_tautulli_values() { # e2e_app_tautulli_values <file>
  cat >>"$1" <<'EOF'

apps:
  tautulli:
    enabled: true
EOF
}

# e2e_app_tautulli_source <src> <key out>: the file the app wrote, behind the URL root
# an operator's proxy gives it and the Plex it was entered by hand as. A cell's Plex is
# in the same source, so its address is the one the box will serve.
e2e_app_tautulli_source() { # e2e_app_tautulli_source <src> <key out>
  local src=${1:-${CELL_SRC:-}} keyout=${2:-$WORK/source/tautulli.key}
  migrate_source_tautulli "$src" "$keyout"
}

# e2e_app_tautulli_check: the box's config.ini under the chart's prefix with its own
# login off, and the app answering the source's key under that prefix. A page request
# through the Gateway can answer 303 while the app settles on its URL root; that is
# the app's own answer and not a wrong one, so the state asserted here is the file the
# app serves from.
e2e_app_tautulli_check() {
  local conf key answer
  conf=$(config_read "$CLUSTER" "$CONFIG_PATH/tautulli/config.ini") || {
    echo "the box holds no ${CONFIG_PATH}/tautulli/config.ini"; return 1; }
  grep -qE '^http_root = *"?/?tautulli"?$' <<<"$conf" ||
    { echo "the box's Tautulli config.ini does not carry the chart's URL root: $(sed -n '/^http_root/p' <<<"$conf")"; return 1; }
  for want in "^http_username = *(\"\"|'')?$" "^http_password = *(\"\"|'')?$" \
              "^http_hash_password = *0$" "^http_hashed_password = *0$" "^http_basic_auth = *0$" \
              "^first_run_complete = *1$" "^allow_public_no_password = *1$"; do
    grep -qE "$want" <<<"$conf" ||
      { echo "the box's Tautulli config.ini has not switched its own login off: $(grep -E '^http_|^first_run|^allow_public' <<<"$conf" | tr '\n' ' ')"; return 1; }
  done
  for want in "pms_ssl = 0" "pms_url = http://plex:32400" "http_proxy = 1"; do
    grep -qx "$want" <<<"$conf" ||
      { echo "the box's Tautulli config.ini has no \"${want}\""; return 1; }
  done
  if sed -n 's/^\([^ ]*\) = .*/\1/p' <<<"$conf" | grep -q '[A-Z]'; then
    echo "the box's Tautulli config.ini gained a key with a capital in it, and the app writes and reads lower-case ones only:"
    sed -n 's/^\([^ ]*\) = .*/\1/p' <<<"$conf" | grep '[A-Z]' | head -3 | sed 's/^/    /'
    return 1
  fi
  key=$(cat "${1:-$WORK/source/tautulli.key}")
  [ "$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.tautulli-apikey}' 2>/dev/null | base64 -d || true)" = "$key" ] ||
    { echo "the release Secret's tautulli-apikey is not the key the source had"; return 1; }
  migrate_forward "$NS" svc/tautulli "$MIGRATE_TAUTULLI_PORT" || return 1
  answer=$(curl -sS --max-time 20 \
    "http://127.0.0.1:${MIGRATE_PF_PORT}/tautulli/api/v2?apikey=${key}&cmd=status" 2>/dev/null || true)
  # The Gateway terminates TLS and forwards plain http with X-Forwarded-Proto, so a
  # redirect Tautulli builds from its own scheme sends the browser back to port 80.
  # This asks the app the way the Gateway does, without needing the edge up.
  location=$(curl -sS --max-time 20 -o /dev/null -w '%{redirect_url}' \
    -H 'X-Forwarded-Proto: https' -H 'X-Forwarded-Host: box.example.test' \
    "http://127.0.0.1:${MIGRATE_PF_PORT}/tautulli/" 2>/dev/null || true)
  migrate_forward_stop
  [ "$location" = "https://box.example.test/tautulli/home" ] ||
    { echo "Tautulli's root redirect is ${location:-missing}, want https://box.example.test/tautulli/home: it builds the URL from its own http scheme"; return 1; }
  python3 -c 'import json,sys
body = json.loads(sys.argv[1])["response"]
raise SystemExit(0 if body.get("result") == "success" else "tautulli answered result %r" % body.get("result"))' "$answer" ||
    { echo "the migrated Tautulli did not answer its own key under /tautulli: $(head -c 200 <<<"$answer")"; return 1; }
  echo "  tautulli: the chart's prefix and its own login off, and /tautulli/api/v2 answers the source's key"
}
