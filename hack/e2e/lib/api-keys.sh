# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- qui and autobrr API keys reach the Gateway without the portal --------
# The apps' API keys are created and revoked through a pod port-forward with a
# session, then used through the Gateway with no cookie. The auth routes stay behind
# the portal, the read-only routes answer on their own, and path variants that try to
# reach a login never do.

api_keys_field() { # api_keys_field <json file> <dotted path>: one scalar as a string
  python3 -c 'import json, sys
try:
    doc = json.load(open(sys.argv[1], encoding="utf-8"))
    for part in sys.argv[2].split("."):
        doc = doc[part]
    print("" if doc is None or isinstance(doc, (bool, list, dict)) else doc)
except Exception:
    print("")' "$1" "$2" 2>/dev/null || true
}

# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
assert_api_keys() { # assert_api_keys <address> <ca-file|->
  local addr=$1 ca=$2
  local ca_args=(--cacert "$ca")
  [ "$ca" = - ] && ca_args=(-k)
  local hdrs="$WORK/api-keys-headers.txt"
  local out="$WORK/api-keys-body"
  local qui_key="" qui_key_id="" client_key="" client_id=""
  local autobrr_key="" autobrr_key_id=""
  local mint_code inst_id version login_user login_password

  # edge <path> [curl args...]: a Gateway request with no cookie jar. EDGE_CODE holds
  # the status, EDGE_LOCATION the Location header and the body is in $out.
  api_keys_edge() {
    local path=$1
    shift
    : >"$hdrs"
    EDGE_CODE=$(curl -sS --path-as-is --max-time 15 -o "$out" -D "$hdrs" -w '%{http_code}' \
      "$@" --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}${path}" \
      2>"$WORK/api-keys.err" || true)
    EDGE_LOCATION=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  }

  # ---- mint real keys through the pods, never seeded into the database ----
  port_forward qui-0 7476 || { fail=1; return 0; }
  qui_session "$QUI_BASE"
  echo "  api keys: qui POST /qui/api/auth/login: ${QUI_LOGIN_CODE}"
  if [ "$QUI_LOGIN_CODE" = 200 ]; then
    mint_code=$(curl -sS -o "$WORK/api-keys-qui-key.json" -w '%{http_code}' \
      -X POST "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/api-keys" \
      -H "Cookie: ${QUI_COOKIE}" -H 'X-Requested-With: XMLHttpRequest' \
      -H 'Content-Type: application/json' \
      --data '{"name":"s5n-e2e","permissions":[{"area":"instances","level":"read"}],"instanceIds":[]}' \
      2>/dev/null || true)
    echo "  api keys: qui POST /qui/api/api-keys: ${mint_code}"
    if [ "$mint_code" = 201 ]; then
      qui_key=$(api_keys_field "$WORK/api-keys-qui-key.json" key)
      qui_key_id=$(api_keys_field "$WORK/api-keys-qui-key.json" id)
    else
      echo "qui refused to create an API key (${mint_code}): $(head -c 200 "$WORK/api-keys-qui-key.json" 2>/dev/null)"
      fail=1
    fi
    [ -n "$qui_key" ] && [ -n "$qui_key_id" ] ||
      { echo "qui answered no key or id when creating an API key"; fail=1; }

    curl -sS -H "Cookie: ${QUI_COOKIE}" \
      "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/instances/" \
      >"$WORK/api-keys-qui-instances.json" 2>/dev/null || true
    inst_id=$(python3 -c 'import json, sys
try:
    rows = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception:
    rows = []
print(rows[0]["id"] if len(rows) == 1 else "")' "$WORK/api-keys-qui-instances.json" 2>/dev/null || true)
    if [ -n "$inst_id" ]; then
      mint_code=$(curl -sS -o "$WORK/api-keys-qui-client.json" -w '%{http_code}' \
        -X POST "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/client-api-keys" \
        -H "Cookie: ${QUI_COOKIE}" -H 'X-Requested-With: XMLHttpRequest' \
        -H 'Content-Type: application/json' \
        --data "{\"clientName\":\"s5n-e2e\",\"instanceId\":${inst_id}}" 2>/dev/null || true)
      echo "  api keys: qui POST /qui/api/client-api-keys: ${mint_code}"
      if [ "$mint_code" = 200 ]; then
        client_key=$(api_keys_field "$WORK/api-keys-qui-client.json" key)
        client_id=$(api_keys_field "$WORK/api-keys-qui-client.json" clientApiKey.id)
      else
        echo "qui refused to create a client proxy key (${mint_code}): $(head -c 200 "$WORK/api-keys-qui-client.json" 2>/dev/null)"
        fail=1
      fi
      [ -n "$client_key" ] && [ -n "$client_id" ] ||
        { echo "qui answered no client key or id when creating a proxy key"; fail=1; }
    else
      echo "qui holds no single qBittorrent instance to mint a client proxy key for"; fail=1
    fi
  else
    echo "qui refused the account the chart owns (${QUI_LOGIN_CODE})"; fail=1
  fi
  port_forward_stop

  port_forward autobrr-0 7474 || { fail=1; return 0; }
  autobrr_session "$AUTOBRR_BASE" "$WORK/api-keys-autobrr.jar"
  echo "  api keys: autobrr POST /autobrr/api/auth/login: ${AUTOBRR_LOGIN_CODE}"
  if [ "$AUTOBRR_LOGIN_CODE" = 204 ]; then
    mint_code=$(curl -sS -o "$WORK/api-keys-autobrr-key.json" -w '%{http_code}' \
      -X POST "http://127.0.0.1:${PF_PORT}${AUTOBRR_BASE}/api/keys" \
      -b "$WORK/api-keys-autobrr.jar" -H 'Content-Type: application/json' \
      --data '{"name":"s5n-e2e","scopes":["filters:read"]}' 2>/dev/null || true)
    echo "  api keys: autobrr POST /autobrr/api/keys: ${mint_code}"
    if [ "$mint_code" = 201 ]; then
      autobrr_key=$(api_keys_field "$WORK/api-keys-autobrr-key.json" key)
      autobrr_key_id=$(api_keys_field "$WORK/api-keys-autobrr-key.json" id)
    else
      echo "autobrr refused to create an API key (${mint_code}): $(head -c 200 "$WORK/api-keys-autobrr-key.json" 2>/dev/null)"
      fail=1
    fi
    [ -n "$autobrr_key" ] && [ -n "$autobrr_key_id" ] ||
      { echo "autobrr answered no key or id when creating an API key"; fail=1; }
  else
    echo "autobrr refused the account the chart owns (${AUTOBRR_LOGIN_CODE})"; fail=1
  fi
  port_forward_stop

  # ---- qui API key through the Gateway, with no cookie --------------------
  if [ -n "$qui_key" ]; then
    api_keys_edge "/qui/api/instances/" -H "X-API-Key: ${qui_key}"
    echo "  api keys: GET /qui/api/instances/ with X-API-Key (id ${qui_key_id}): ${EDGE_CODE}"
    [ "$EDGE_CODE" = 200 ] ||
      { echo "qui refused its own API key through the Gateway (${EDGE_CODE}): the client path is not bypassed"; fail=1; }
    python3 - "$out" "$inst_id" <<'PY' || fail=1
import json, sys
try:
    rows = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception:
    print("qui's instances answer was not JSON: %r" % (open(sys.argv[1], encoding="utf-8").read()[:200],))
    sys.exit(1)
if not isinstance(rows, list) or (sys.argv[2] and [str(r.get("id")) for r in rows] != [sys.argv[2]]):
    print("qui's API key read %r, want the box's instance %s" % (rows, sys.argv[2]))
    sys.exit(1)
PY
    api_keys_edge "/qui/api/instances/"
    echo "  api keys: GET /qui/api/instances/ with no key: ${EDGE_CODE}"
    case "$EDGE_CODE" in
      401 | 403) ;;
      *) echo "qui's API route answered ${EDGE_CODE} with no key, want a refusal (not a portal redirect)"; fail=1 ;;
    esac
    api_keys_edge "/qui/api/instances/" -H 'X-API-Key: not-a-real-key'
    echo "  api keys: GET /qui/api/instances/ with a bad key: ${EDGE_CODE}"
    case "$EDGE_CODE" in
      401 | 403) ;;
      *) echo "qui accepted a bad API key or redirected it (${EDGE_CODE})"; fail=1 ;;
    esac
  fi

  # ---- autobrr API key through the Gateway, with no cookie ----------------
  if [ -n "$autobrr_key" ]; then
    api_keys_edge "/autobrr/api/filters" -H "X-API-Token: ${autobrr_key}"
    echo "  api keys: GET /autobrr/api/filters with X-API-Token (id ${autobrr_key_id}): ${EDGE_CODE}"
    [ "$EDGE_CODE" = 200 ] ||
      { echo "autobrr refused its own API key through the Gateway (${EDGE_CODE}): the client path is not bypassed"; fail=1; }
    python3 - "$out" <<'PY' || fail=1
import json, sys
try:
    rows = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception:
    print("autobrr's filters answer was not JSON: %r" % (open(sys.argv[1], encoding="utf-8").read()[:200],))
    sys.exit(1)
if not isinstance(rows, list):
    print("autobrr's filters answer was %r, want a list" % (rows,))
    sys.exit(1)
PY
    api_keys_edge "/autobrr/api/filters?apikey=${autobrr_key}"
    echo "  api keys: GET /autobrr/api/filters?apikey=<key> (id ${autobrr_key_id}): ${EDGE_CODE}"
    [ "$EDGE_CODE" = 200 ] && [ "$(head -c 1 "$out" 2>/dev/null)" = "[" ] ||
      { echo "autobrr refused its API key as the apikey query parameter through the Gateway (${EDGE_CODE})"; fail=1; }
    api_keys_edge "/autobrr/api/filters"
    echo "  api keys: GET /autobrr/api/filters with no key: ${EDGE_CODE}"
    case "$EDGE_CODE" in
      401 | 403) ;;
      *) echo "autobrr's API route answered ${EDGE_CODE} with no key, want a refusal (not a portal redirect)"; fail=1 ;;
    esac
    api_keys_edge "/autobrr/api/filters" -H 'X-API-Token: not-a-real-key'
    echo "  api keys: GET /autobrr/api/filters with a bad key: ${EDGE_CODE}"
    case "$EDGE_CODE" in
      401 | 403) ;;
      *) echo "autobrr accepted a bad API key or redirected it (${EDGE_CODE})"; fail=1 ;;
    esac
    api_keys_edge "/autobrr/api/filters?apikey=not-a-real-key"
    echo "  api keys: GET /autobrr/api/filters?apikey=<bad-key>: ${EDGE_CODE}"
    case "$EDGE_CODE" in
      401 | 403) ;;
      *) echo "autobrr accepted a bad apikey query value or redirected it (${EDGE_CODE})"; fail=1 ;;
    esac
  fi

  # ---- the auth routes stay behind the portal -----------------------------
  for app in qui autobrr; do
    case "$app" in
      qui) login_user=$QUI_USER login_password=$QUI_PASSWORD ;;
      autobrr) login_user=$AUTOBRR_USER login_password=$AUTOBRR_PASSWORD ;;
    esac
    for method in GET POST; do
      if [ "$method" = POST ]; then
        api_keys_edge "/${app}/api/auth/login" -X POST \
          -H 'Accept: text/html,application/xhtml+xml' \
          -H 'Content-Type: application/json' \
          --data "{\"username\":\"${login_user}\",\"password\":\"${login_password}\"}"
      else
        api_keys_edge "/${app}/api/auth/login" -H 'Accept: text/html,application/xhtml+xml'
      fi
      echo "  api keys: ${method} /${app}/api/auth/login with no session: ${EDGE_CODE} -> ${EDGE_LOCATION%%\?*}"
      # Envoy answers a redirected GET with 302 and a redirected POST with 303.
      case "${method}:${EDGE_CODE}" in
        GET:302 | POST:302 | POST:303) ;;
        *) echo "${method} /${app}/api/auth/login answered ${EDGE_CODE}, not the portal's redirect: the auth route is not behind the login"; fail=1 ;;
      esac
      case "$EDGE_LOCATION" in
        "https://${DOMAIN}/auth/"*) ;;
        *) echo "${method} /${app}/api/auth/login answered a redirect to ${EDGE_LOCATION}, not the portal"; fail=1 ;;
      esac
    done
  done

  # ---- qui client proxy through the Gateway --------------------------------
  if [ -n "$client_key" ]; then
    api_keys_edge "/qui/proxy/${client_key}/api/v2/app/version"
    echo "  api keys: GET /qui/proxy/<client-key>/api/v2/app/version (id ${client_id}): ${EDGE_CODE}"
    [ "$EDGE_CODE" = 200 ] ||
      { echo "qui's client proxy refused its own key through the Gateway (${EDGE_CODE})"; fail=1; }
    version=$(tr -d '\r\n' <"$out" 2>/dev/null || true)
    [ -n "$version" ] ||
      { echo "qui's client proxy answered an empty qBittorrent version"; fail=1; }
    api_keys_edge "/qui/proxy/not-a-real-client-key/api/v2/app/version"
    echo "  api keys: GET /qui/proxy/<bad-key>/api/v2/app/version: ${EDGE_CODE}"
    [ "$EDGE_CODE" = 401 ] ||
      { echo "qui's client proxy answered ${EDGE_CODE} to a bad key, want 401"; fail=1; }
  fi

  # ---- normal pages still require the portal -------------------------------
  for app in qui autobrr; do
    api_keys_edge "/${app}" -H 'Accept: text/html,application/xhtml+xml'
    echo "  api keys: GET /${app} with no session: ${EDGE_CODE} -> ${EDGE_LOCATION%%\?*}"
    [ "$EDGE_CODE" = 302 ] ||
      { echo "/${app} answered ${EDGE_CODE} with no session, want the portal's redirect"; fail=1; }
    case "$EDGE_LOCATION" in
      "https://${DOMAIN}/auth/"*) ;;
      *) echo "/${app} sent the browser to ${EDGE_LOCATION}, not the portal"; fail=1 ;;
    esac
  done

  # ---- read-only routes open by design --------------------------------------
  api_keys_edge "/qui/api/themes"
  echo "  api keys: GET /qui/api/themes with no key: ${EDGE_CODE}"
  [ "$EDGE_CODE" = 200 ] ||
    { echo "/qui/api/themes answered ${EDGE_CODE} with no session or key: the app serves it without auth"; fail=1; }
  python3 - "$out" <<'PY' || fail=1
import json, sys
try:
    doc = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception:
    print("qui's themes answer was not JSON: %r" % (open(sys.argv[1], encoding="utf-8").read()[:200],))
    sys.exit(1)
if not isinstance(doc, dict) or not isinstance(doc.get("themes"), list):
    print("qui's themes answer has no themes list: %r" % (doc,))
    sys.exit(1)
PY
  api_keys_edge "/qui/api/themes/settings"
  echo "  api keys: GET /qui/api/themes/settings with no key: ${EDGE_CODE}"
  [ "$EDGE_CODE" = 200 ] ||
    { echo "/qui/api/themes/settings answered ${EDGE_CODE} with no session or key"; fail=1; }
  python3 - "$out" <<'PY' || fail=1
import json, sys
try:
    json.load(open(sys.argv[1], encoding="utf-8"))
except Exception:
    print("qui's theme settings answer was not JSON: %r" % (open(sys.argv[1], encoding="utf-8").read()[:200],))
    sys.exit(1)
PY
  api_keys_edge "/autobrr/api/healthz/readiness"
  echo "  api keys: GET /autobrr/api/healthz/readiness with no key: ${EDGE_CODE}"
  [ "$EDGE_CODE" = 200 ] && [ "$(cat "$out" 2>/dev/null)" = OK ] ||
    { echo "/autobrr/api/healthz/readiness answered ${EDGE_CODE} '$(head -c 60 "$out" 2>/dev/null)', want 200 OK"; fail=1; }

  # ---- path variants all stay behind the portal ----------------------------
  for app in qui autobrr; do
    case "$app" in
      qui) login_user=$QUI_USER login_password=$QUI_PASSWORD ;;
      autobrr) login_user=$AUTOBRR_USER login_password=$AUTOBRR_PASSWORD ;;
    esac
    for shape in "/${app}/api/auth" "/${app}/api/auth/" "/${app}/api/auth/login" \
                 "/${app}/api/auth/login/" "/${app}/api//auth/login" \
                 "/${app}/api/./auth/login" "/${app}/api/%61uth/login" \
                 "/${app}/API/auth/login" "/${app}/api/auth/../auth/login" \
                 "/${app}/%61pi/auth/login"; do
      for query in "" "?x=1"; do
        path="${shape}${query}"
        for method in GET POST; do
          if [ "$method" = POST ]; then
            api_keys_edge "$path" -X POST \
              -H 'Accept: text/html,application/xhtml+xml' \
              -H 'Content-Type: application/json' \
              --data "{\"username\":\"${login_user}\",\"password\":\"${login_password}\"}"
          else
            api_keys_edge "$path" -H 'Accept: text/html,application/xhtml+xml'
          fi
          echo "  api keys: ${method} ${path} with no session: ${EDGE_CODE} -> ${EDGE_LOCATION%%\?*}"
          # Envoy answers a redirected GET with 302 and a redirected POST with 303.
          case "${method}:${EDGE_CODE}" in
            GET:302 | POST:302 | POST:303) ;;
            *) echo "${method} ${path} answered ${EDGE_CODE}, not the portal's redirect: the auth route is not behind the login"; fail=1 ;;
          esac
          case "$EDGE_LOCATION" in
            "https://${DOMAIN}/auth/"*) ;;
            *) echo "${method} ${path} answered a redirect to ${EDGE_LOCATION}, not the portal"; fail=1 ;;
          esac
        done
      done
    done
  done
  for app in qui autobrr; do
    api_keys_edge "/${app}/api/authors" -H 'Accept: text/html,application/xhtml+xml'
    echo "  api keys: GET /${app}/api/authors with no session: ${EDGE_CODE} -> ${EDGE_LOCATION%%\?*}"
    [ "$EDGE_CODE" != 302 ] ||
      { echo "/${app}/api/authors was sent to the portal: the auth portal rule matched a sibling path"; fail=1; }
    case "$EDGE_LOCATION" in
      "https://${DOMAIN}/auth/"*) echo "/${app}/api/authors answered a redirect to the portal: the auth portal rule matched a sibling path"; fail=1 ;;
    esac
    case "$EDGE_CODE" in
      401 | 403 | 404) ;;
      *) echo "/${app}/api/authors answered ${EDGE_CODE}, want the app's refusal (not the portal, not 200)"; fail=1 ;;
    esac
  done

  # ---- revoke the keys and prove the same calls are refused -----------------
  if [ -n "$qui_key" ] || [ -n "$client_key" ]; then
    port_forward qui-0 7476 || { fail=1; return 0; }
    qui_session "$QUI_BASE"
    if [ -n "$qui_key_id" ]; then
      mint_code=$(curl -sS -o "$WORK/api-keys-qui-revoke.json" -w '%{http_code}' \
        -X DELETE "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/api-keys/${qui_key_id}" \
        -H "Cookie: ${QUI_COOKIE}" -H 'X-Requested-With: XMLHttpRequest' 2>/dev/null || true)
      echo "  api keys: DELETE /qui/api/api-keys/${qui_key_id}: ${mint_code}"
      [ "$mint_code" = 200 ] ||
        { echo "qui refused to revoke its API key (${mint_code})"; fail=1; }
    fi
    if [ -n "$client_id" ]; then
      mint_code=$(curl -sS -o "$WORK/api-keys-qui-client-revoke.json" -w '%{http_code}' \
        -X DELETE "http://127.0.0.1:${PF_PORT}${QUI_BASE}/api/client-api-keys/${client_id}" \
        -H "Cookie: ${QUI_COOKIE}" -H 'X-Requested-With: XMLHttpRequest' 2>/dev/null || true)
      echo "  api keys: DELETE /qui/api/client-api-keys/${client_id}: ${mint_code}"
      [ "$mint_code" = 204 ] ||
        { echo "qui refused to revoke its client proxy key (${mint_code})"; fail=1; }
    fi
    port_forward_stop
    if [ -n "$qui_key" ]; then
      api_keys_edge "/qui/api/instances/" -H "X-API-Key: ${qui_key}"
      echo "  api keys: GET /qui/api/instances/ with the revoked key: ${EDGE_CODE}"
      [ "$EDGE_CODE" = 401 ] ||
        { echo "qui accepted a revoked API key (${EDGE_CODE}), want 401"; fail=1; }
    fi
    if [ -n "$client_key" ]; then
      api_keys_edge "/qui/proxy/${client_key}/api/v2/app/version"
      echo "  api keys: GET /qui/proxy/<revoked-client-key>/api/v2/app/version: ${EDGE_CODE}"
      [ "$EDGE_CODE" = 401 ] ||
        { echo "qui's client proxy accepted a revoked key (${EDGE_CODE}), want 401"; fail=1; }
    fi
  fi

  if [ -n "$autobrr_key" ]; then
    port_forward autobrr-0 7474 || { fail=1; return 0; }
    autobrr_session "$AUTOBRR_BASE" "$WORK/api-keys-autobrr-revoke.jar"
    mint_code=$(curl -sS -o "$WORK/api-keys-autobrr-revoke.json" -w '%{http_code}' \
      -X DELETE "http://127.0.0.1:${PF_PORT}${AUTOBRR_BASE}/api/keys/${autobrr_key_id}" \
      -b "$WORK/api-keys-autobrr-revoke.jar" -H 'X-Requested-With: XMLHttpRequest' 2>/dev/null || true)
    echo "  api keys: DELETE /autobrr/api/keys/${autobrr_key_id}: ${mint_code}"
    port_forward_stop
    [ "$mint_code" = 204 ] ||
      { echo "autobrr refused to revoke its API key (${mint_code})"; fail=1; }
    api_keys_edge "/autobrr/api/filters" -H "X-API-Token: ${autobrr_key}"
    echo "  api keys: GET /autobrr/api/filters with the revoked key: ${EDGE_CODE}"
    [ "$EDGE_CODE" = 401 ] ||
      { echo "autobrr accepted a revoked API key (${EDGE_CODE}), want 401"; fail=1; }
    api_keys_edge "/autobrr/api/filters?apikey=${autobrr_key}"
    echo "  api keys: GET /autobrr/api/filters?apikey=<revoked-key>: ${EDGE_CODE}"
    [ "$EDGE_CODE" = 401 ] ||
      { echo "autobrr accepted a revoked apikey query value (${EDGE_CODE}), want 401"; fail=1; }
  fi
}
