# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- the front door a browser meets -----------------------------------------
# What an API call never meets: an app whose redirects leave its prefix, an app whose
# own login stands in front of the box's, and a request carrying a header credential
# while its session cookie is valid.
#
# assert_front_door <address> <ca-file|->. Tautulli is the app under all three: served
# under /tautulli, its password form sealed off (internal/ttlconf: a non-empty
# http_password is what makes it ask), and its redirects absolute from its URL root --
# a route that stripped the prefix sent a signed-in browser to the host's /home.
#
# The header is PeerBanHelper's shape: "Authorization: Bearer ${authToken}" on every
# /api call (webui/src/service/utils.ts:20), which with no token is "Bearer ".
# Authelia 4.39.28 fails to parse that empty value before looking at the cookie, so a
# valid session answered 401 (a well-formed token of another provider is swallowed as
# errTokenIntent and the cookie is tried). The endpoint names CookieSession as its
# only strategy now, so a header cannot decide anything.
# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)
assert_front_door() {
  local addr=$1 ca=$2
  local ca_args=(--cacert "$ca")
  [ "$ca" = - ] && ca_args=(-k)
  local jar="$WORK/front-door-jar.txt"
  local hdrs="$WORK/front-door-headers.txt"
  local code location

  # A reserved escape in a client path must be refused at the edge, not read
  # differently by the login and the route: Authelia decodes it and exempts the
  # client path, while Envoy's segment-prefix match falls to the base rule that
  # keeps the login's headers. Signed in, Authelia's one-factor would admit these
  # shapes, so the 403 must be the Gateway's own. Query escapes, a double-encoded
  # %253F and an escape later in the path are not the seam and must still reach the app.
  reserved_escapes_refused() { # <label> <client path>
    local label=$1 client=$2 shape suffix
    for shape in '%3F/x' '%3f/x' '%23x' '%3Bx'; do
      : >"$WORK/reserved-headers"
      code=$(curl -sS --path-as-is -o "$WORK/reserved-body" -D "$WORK/reserved-headers" -w '%{http_code}' \
        -b "$jar" -H "Remote-User: ${LOGIN}" \
        --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
        "https://${DOMAIN}${client}${shape}" 2>"$WORK/front-door.err" || true)
      echo "  edge path ${label} ${client}${shape} signed in: ${code}"
      if [ "$code" != 403 ] || ! grep -q '^RBAC: access denied' "$WORK/reserved-body"; then
        echo "${label} ${client}${shape} answered ${code}, want the Gateway's 403: the reserved escape reached the app or missed the edge's path rule"; fail=1
      fi
      if grep -qi '^set-cookie:' "$WORK/reserved-headers"; then
        echo "${label} ${client}${shape} set a cookie on a refused path"; fail=1
      fi
    done
    for suffix in '?probe=%3F%23%3B' '/%253F/x' '/literal%23'; do
      code=$(curl -sS --path-as-is -o "$WORK/reserved-body" -w '%{http_code}' \
        -b "$jar" -H "Remote-User: ${LOGIN}" \
        --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
        "https://${DOMAIN}${client}${suffix}" 2>"$WORK/front-door.err" || true)
      echo "  edge path ${label} ${client}${suffix} signed in: ${code}"
      if [ "$code" = 403 ] || grep -q '^RBAC: access denied' "$WORK/reserved-body"; then
        echo "${label} ${client}${suffix} was refused (${code}): queries and escapes later in a path are not the seam"; fail=1
      fi
    done
  }

  # A person signs in at the portal; the app path is where they were going.
  rm -f "$jar"
  portal_login "$jar" "$LOGIN" "$AUTHELIA_PASSWORD" "https://${DOMAIN}/tautulli/" "$addr" "$ca"
  echo "  front door: POST /auth/api/firstfactor: ${PORTAL_CODE}"
  [ "$PORTAL_CODE" = 200 ] ||
    { echo "the portal refused the box's own account (${PORTAL_CODE})"; fail=1; }

  # Without a cookie the answer is the portal's redirect; Accept is a browser's navigation.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    -H 'Accept: text/html,application/xhtml+xml' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/tautulli/" \
    2>"$WORK/front-door.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  front door: /tautulli/ with no cookie: ${code} -> ${location%%\?*}"
  [ "$code" = 302 ] ||
    { echo "/tautulli/ answered ${code} with no session, want the portal's redirect"; fail=1; }
  case "$location" in
    "https://${DOMAIN}/auth/"*) : ;;
    *) echo "/tautulli/ sent the browser to ${location}, not the portal: the app is not behind the login"; fail=1 ;;
  esac

  # A page's background call is not a navigation, and an SPA reads a 302 to the login
  # as a broken endpoint: the edge answers 401 to Accept: application/json and to an
  # XHR (Authelia's IsXHR, which the SecurityPolicy must forward).
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    -H 'Accept: application/json' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/tautulli/home" \
    2>"$WORK/front-door.err" || true)
  echo "  front door: /tautulli/home with no cookie, Accept: application/json: ${code}"
  [ "$code" = 401 ] ||
    { echo "/tautulli/home answered ${code} to a JSON request with no session, want 401: an SPA reads a redirect to the login as a broken endpoint"; fail=1; }
  # The same call as an XHR, with the Accept a fetch leaves alone.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' \
    -H 'Accept: */*' -H 'X-Requested-With: XMLHttpRequest' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/tautulli/home" \
    2>"$WORK/front-door.err" || true)
  echo "  front door: /tautulli/home with no cookie, X-Requested-With: ${code}"
  [ "$code" = 401 ] ||
    { echo "/tautulli/home answered ${code} to an XHR with no session, want 401: the header does not reach the login, or the login ignores it"; fail=1; }

  # Signed in, the app's redirect stays inside its prefix and the page renders. Only
  # the path is asserted: Tautulli builds an absolute URL in the scheme it is reached
  # by inside the cluster, so the page is asked again on the box's own TLS.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' -b "$jar" -c "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/tautulli/" \
    2>"$WORK/front-door.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  front door: /tautulli/ signed in: ${code} -> ${location}"
  case "$code" in
    301 | 302 | 303 | 307 | 308) : ;;
    *) echo "/tautulli/ answered ${code} to a signed-in browser, want the app's own redirect"; fail=1 ;;
  esac
  page=$(location_path "$location")
  case "$page" in
    /tautulli/*) : ;;
    *) echo "/tautulli/ sent the signed-in browser to ${location}: the app does not know the prefix it is served under"; fail=1 ;;
  esac
  case "$page" in
    */auth/* | */auth) echo "/tautulli/ sent the signed-in browser to ${location}: the app asked for its own login, which box seals off (internal/ttlconf)"; fail=1 ;;
  esac
  if [ -n "$page" ]; then
    code=$(curl -sS -o "$WORK/front-door-page.html" -w '%{http_code}' -b "$jar" -c "$jar" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}${page}" \
      2>"$WORK/front-door.err" || true)
    echo "  front door: GET ${page} signed in: ${code}"
    [ "$code" = 200 ] || { echo "${page} did not serve the app's page: ${code}"; fail=1; }
    grep -qi '<!doctype html' "$WORK/front-door-page.html" ||
      { echo "${page} answered ${code} without an HTML document"; fail=1; }
    # The person signs in once, at the edge. A page holding Tautulli's own login
    # form is a second password they were never given.
    if grep -q 'id="login-form"' "$WORK/front-door-page.html"; then
      echo "${page} served Tautulli's own login form: its web login is back in front of the box's"
      fail=1
    fi
  fi

  # A prefix typed without its trailing slash is the gateway's redirect to it, signed
  # in or not: autobrr mounts its routes under "/autobrr/" as a string.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' -b "$jar" \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/autobrr" \
    2>"$WORK/front-door.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  front door: /autobrr signed in: ${code} -> ${location}"
  [ "$code" = 301 ] ||
    { echo "/autobrr answered ${code} to a signed-in browser, want the gateway's 301 to /autobrr/"; fail=1; }
  case "$(location_path "$location")" in
    /autobrr/) : ;;
    *) echo "/autobrr sent the browser to ${location}, want /autobrr/"; fail=1 ;;
  esac

  # A request carrying the app's own header credential (empty, since nobody gave it
  # one) is the app's redirect again: the cookie is what the edge checks.
  : >"$hdrs"
  code=$(curl -sS -o /dev/null -D "$hdrs" -w '%{http_code}' -b "$jar" \
    -H 'Authorization: Bearer ' \
    --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/tautulli/" \
    2>"$WORK/front-door.err" || true)
  location=$(sed -n 's/^[Ll]ocation: *//p' "$hdrs" | tr -d '\r' | head -1)
  echo "  front door: /tautulli/ signed in, with a header credential of its own: ${code} -> ${location}"
  case "$code" in
    401) echo "/tautulli/ refused a signed-in request because it carried an Authorization header: the edge's authz checks the header instead of the session"; fail=1 ;;
  esac
  page=$(location_path "$location")
  case "$page" in
    /tautulli/*) : ;;
    *) [ "$code" = 401 ] || { echo "/tautulli/ answered ${code} and sent the browser to ${location}, want the app's redirect"; fail=1; } ;;
  esac

  # Paths the edge pins: the login's exempt `/api` and the protected page under the
  # same prefix must never be two readings of one request. Envoy normalises dot
  # segments before any filter; box's ClientTrafficPolicy (s5n-paths) merges
  # adjacent slashes and refuses a path carrying %2F or %5C. Each shape below is
  # tried with an Arr, since /api is the bypass the login really exempts.
  if $K -n "$NS" get statefulset sonarr >/dev/null 2>&1; then
    api_key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.radarr-apikey}' 2>/dev/null | base64 -d || true)
    [ -n "$api_key" ] ||
      { echo "the release Secret carries no radarr-apikey: the exempt API cannot be asked"; fail=1; }
    path_pin=$($K -n s5n-gateway get clienttrafficpolicy s5n-paths \
      -o jsonpath='{.spec.targetRef.kind}/{.spec.targetRef.name} {.spec.path.escapedSlashesAction}/{.spec.path.disableMergeSlashes}' 2>/dev/null || true)
    echo "  edge path policy: ${path_pin}"
    [ "$path_pin" = "Gateway/s5n RejectRequest/false" ] ||
      { echo "s5n-paths is not on the Gateway pinning RejectRequest and merged slashes: the path the login judges is the implementation's default"; fail=1; }
    # edge_path <path>: EDGE_CODE, EDGE_LOCATION and the body in $WORK/edge-path.html.
    # EDGE_AUTH holds the headers of the call, if any.
    edge_path() {
      EDGE_CODE=$(curl -sS --path-as-is --max-time 10 -o "$WORK/edge-path.html" -D "$WORK/edge-path-headers" \
        -w '%{http_code}' ${EDGE_AUTH[@]+"${EDGE_AUTH[@]}"} \
        --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}$1" 2>/dev/null || true)
      EDGE_LOCATION=$(sed -n 's/^[Ll]ocation: *//p' "$WORK/edge-path-headers" | tr -d '\r' | head -1)
    }
    edge_not_the_page() { # edge_not_the_page <shape> [404]
      if grep -qiE '<title>(Radarr|Sonarr)' "$WORK/edge-path.html"; then
        echo "${1} served the app's UI without the login"; fail=1
      fi
      case "$EDGE_CODE" in
        302)
          case "$EDGE_LOCATION" in
            "https://${DOMAIN}/auth/"*) ;;
            *) echo "${1} answered a redirect to ${EDGE_LOCATION}, not the portal"; fail=1 ;;
          esac ;;
        400 | 401) ;;
        404) [ "${2:-}" = 404 ] || { echo "${1} answered 404: the login never saw a protected page"; fail=1; } ;;
        *) echo "${1} answered ${EDGE_CODE}, want the login, a refusal, or the app's own 401"; fail=1 ;;
      esac
    }
    # An escaped slash is refused, not decoded: only the edge's own 400 is an answer
    # here, because anything else means one party decoded what another did not.
    for shape in /radarr/api%2F..%2F /radarr/settings%2F..%2F /sonarr/api/..%2Fsettings; do
      EDGE_AUTH=()
      edge_path "$shape"
      echo "  edge path ${shape}: ${EDGE_CODE}"
      [ "$EDGE_CODE" = 400 ] ||
        { echo "${shape} answered ${EDGE_CODE}: an escaped slash reached a party that may read a different path"; fail=1; }
    done
    # Out of the exempt API into the page under the same prefix. Envoy removes
    # `..` before any filter, so each of these is a protected path by the time the
    # login reads it.
    for shape in /radarr/api/../ /radarr/settings/../ /radarr//settings /radarr/settings/..\;/; do
      EDGE_AUTH=()
      edge_path "$shape"
      echo "  edge path ${shape}: ${EDGE_CODE} -> ${EDGE_LOCATION%%\?*}"
      edge_not_the_page "$shape"
    done
    # `%2e%2e` is a dot segment too, so this one leaves /radarr for the root, where
    # the host serves nothing: the edge's own refusal (or the login, if a root route
    # ever exists) is the answer, and only the app's page would be a way through.
    EDGE_AUTH=()
    edge_path /radarr/%2e%2e/
    echo "  edge path /radarr/%2e%2e/: ${EDGE_CODE} -> ${EDGE_LOCATION%%\?*}"
    edge_not_the_page /radarr/%2e%2e/ 404
    # The exempt API itself: a merged slash is still the API, and it answers to the
    # app's key alone (the app's 401, never the portal).
    EDGE_AUTH=()
    edge_path /radarr//api
    echo "  edge path /radarr//api: ${EDGE_CODE} -> ${EDGE_LOCATION%%\?*}"
    case "$EDGE_CODE" in
      200 | 302)
        echo "/radarr//api answered ${EDGE_CODE}: the merged path is not treated as the exempt API"
        fail=1 ;;
    esac
    EDGE_AUTH=(-H "X-Api-Key: ${api_key}")
    edge_path /radarr//api/v3/system/status
    echo "  edge path /radarr//api/v3/system/status with the app's key: ${EDGE_CODE}"
    [ "$EDGE_CODE" = 200 ] ||
      { echo "the merged API path refused the app's own key (${EDGE_CODE})"; fail=1; }
    EDGE_AUTH=()
    edge_path /radarr/api/v3/system/status
    echo "  edge path /radarr/api/v3/system/status without the key: ${EDGE_CODE}"
    [ "$EDGE_CODE" = 401 ] ||
      { echo "the exempt API without a key answered ${EDGE_CODE}, want the app's own 401"; fail=1; }
    # The path the login exempted is the path the app answers: a shape that stays
    # under /api may be the app's 404, but never the app's page.
    for shape in /sonarr/api/..\;/ /radarr/api/..\;/; do
      EDGE_AUTH=()
      edge_path "$shape"
      echo "  edge path ${shape}: ${EDGE_CODE} -> ${EDGE_LOCATION%%\?*}"
      edge_not_the_page "$shape" 404
    done
  fi

  # Navidrome signs the person in by the header the login forwards, not by a page: its
  # index carries the account and the admin flag the app resolved from Remote-User, and
  # the first account a header creates is the administrator (server/auth.go at v0.65.0).
  # Without the cookie the app is never asked: the edge answers first.
  if $K -n "$NS" get statefulset navidrome >/dev/null 2>&1; then
    : >"$hdrs"
    code=$(curl -sS -o "$WORK/navidrome-app.html" -D "$hdrs" -w '%{http_code}' -L -b "$jar" -c "$jar" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/navidrome/" \
      2>"$WORK/front-door.err" || true)
    echo "  front door: /navidrome/ signed in: ${code}"
    [ "$code" = 200 ] ||
      { echo "/navidrome/ did not serve the app's page to a signed-in browser: ${code}"; fail=1; }
    if ! python3 - "$WORK/navidrome-app.html" "$LOGIN" <<'PYNAV'
import json, re, sys

page, login = sys.argv[1:3]
html = open(page, encoding="utf-8", errors="replace").read()
# The page writes the config as a JS string literal holding JSON (html/template
# escapes it), and the UI parses it: the check unpacks the same two layers.
m = re.search(r'window\.__APP_CONFIG__ = ("(?:[^"\\]|\\.)*")', html, re.S)
if not m:
    sys.exit("/navidrome/ carries no app config: the page is not the app's index")
try:
    config = json.loads(json.loads(m.group(1)))
except ValueError as exc:
    sys.exit("/navidrome/'s app config is not JSON: %s" % exc)
auth = config.get("auth") or {}
problems = []
if auth.get("username") != login:
    problems.append("the app signed in %r, and the login admitted %r: Remote-User did not reach it"
                    % (auth.get("username"), login))
if auth.get("isAdmin") is not True:
    problems.append("the first account is not the administrator")
print("  navidrome: signed in as %r, isAdmin %r" % (auth.get("username"), auth.get("isAdmin")))
if problems:
    sys.exit("\n  ".join(["navidrome:"] + problems))
PYNAV
    then fail=1; fi

    # A phone app speaks Subsonic and sends a password, not a portal session: /rest is
    # exempt from the login, and the route removes the login's forwarding headers there.
    # (a) the password works without a cookie, (b) a forged Remote-User without one does
    # not, (c) the app's own path still gets the portal.
    nav_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.navidrome-user-password}' 2>/dev/null | base64 -d || true)
    [ -n "$nav_pw" ] ||
      { echo "the release Secret carries no navidrome-user-password"; fail=1; }
    code=$(curl -sS -o "$WORK/navidrome-rest.json" -w '%{http_code}' \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
      "https://${DOMAIN}/navidrome/rest/ping?u=${LOGIN}&p=${nav_pw}&v=1.16.1&c=s5n-e2e&f=json" \
      2>"$WORK/front-door.err" || true)
    nav_ok=$(python3 - "$WORK/navidrome-rest.json" <<'PYNAVREST'
import json, sys
try:
    with open(sys.argv[1], encoding="utf-8") as fh:
        print((json.load(fh).get("subsonic-response") or {}).get("status"))
except ValueError:
    print("unreadable")
PYNAVREST
)
    echo "  phone: /navidrome/rest/ping with the printed password, no cookie -> ${code} ${nav_ok}"
    if [ "$code" != 200 ] || [ "$nav_ok" != ok ]; then
      echo "the Subsonic API refused the password box printed, without a portal session: ${code} ${nav_ok}"; fail=1
    fi
    code=$(curl -sS -o "$WORK/navidrome-forged.json" -w '%{http_code}' \
      -H "Remote-User: ${LOGIN}" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" \
      "https://${DOMAIN}/navidrome/rest/ping?v=1.16.1&c=s5n-e2e&f=json" \
      2>"$WORK/front-door.err" || true)
    nav_forged=$(python3 - "$WORK/navidrome-forged.json" <<'PYNAVREST'
import json, sys
try:
    with open(sys.argv[1], encoding="utf-8") as fh:
        print((json.load(fh).get("subsonic-response") or {}).get("status"))
except ValueError:
    print("unreadable")
PYNAVREST
)
    echo "  phone: /navidrome/rest/ping with a forged Remote-User alone -> ${code} ${nav_forged}"
    [ "$nav_forged" != ok ] ||
      { echo "a forged Remote-User authenticated to Navidrome's Subsonic API: the route did not remove the header"; fail=1; }
    : >"$WORK/navidrome-forged-headers"
    code=$(curl -sS -o /dev/null -D "$WORK/navidrome-forged-headers" -w '%{http_code}' \
      -H "Remote-User: ${LOGIN}" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/navidrome/" \
      2>"$WORK/front-door.err" || true)
    nav_sent=$(grep -i '^location:' "$WORK/navidrome-forged-headers" | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
    echo "  phone: /navidrome/ (not a client path) with a forged Remote-User -> ${code} ${nav_sent}"
    case "$code:$nav_sent" in
      302:*"/auth/"*) : ;;
      *) echo "a non-exempt path with a forged header answered ${code} ${nav_sent}, not the portal"; fail=1 ;;
    esac
    reserved_escapes_refused navidrome /navidrome/rest
  fi

  # An e-reader reads Calibre-Web's OPDS feed, which authenticates with HTTP basic auth
  # instead of the portal session: /opds is exempt, and the route removes the login's
  # forwarding headers there.
  if $K -n "$NS" get statefulset calibre-web >/dev/null 2>&1; then
    cw_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.calibre-web-user-password}' 2>/dev/null | base64 -d || true)
    [ -n "$cw_pw" ] ||
      { echo "the release Secret carries no calibre-web-user-password"; fail=1; }
    code=$(curl -sS -o "$WORK/calibre-opds.xml" -w '%{http_code}' \
      --user "${LOGIN}:${cw_pw}" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/calibre-web/opds" \
      2>"$WORK/front-door.err" || true)
    echo "  reader: /calibre-web/opds with the printed password, no cookie -> ${code}"
    if [ "$code" != 200 ] || ! grep -qi '<feed' "$WORK/calibre-opds.xml"; then
      echo "OPDS refused the password box printed, without a portal session: ${code}"; fail=1
    fi
    code=$(curl -sS -o /dev/null -w '%{http_code}' \
      -H "Remote-User: ${LOGIN}" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/calibre-web/opds" \
      2>"$WORK/front-door.err" || true)
    echo "  reader: /calibre-web/opds with a forged Remote-User alone -> ${code}"
    [ "$code" = 401 ] ||
      { echo "a forged Remote-User read the OPDS feed (${code}): the route did not remove the header"; fail=1; }
    : >"$WORK/calibre-forged-headers"
    code=$(curl -sS -o /dev/null -D "$WORK/calibre-forged-headers" -w '%{http_code}' \
      -H "Remote-User: ${LOGIN}" \
      --resolve "${DOMAIN}:443:${addr}" "${ca_args[@]}" "https://${DOMAIN}/calibre-web/" \
      2>"$WORK/front-door.err" || true)
    cw_sent=$(grep -i '^location:' "$WORK/calibre-forged-headers" | tr -d '\r' | sed 's/^[Ll]ocation: *//' || true)
    echo "  reader: /calibre-web/ (not a client path) with a forged Remote-User -> ${code} ${cw_sent}"
    case "$code:$cw_sent" in
      302:*"/auth/"*) : ;;
      *) echo "a non-exempt path with a forged header answered ${code} ${cw_sent}, not the portal"; fail=1 ;;
    esac
    reserved_escapes_refused calibre-web /calibre-web/opds
  fi

  if $K -n "$NS" get statefulset jfa-go >/dev/null 2>&1; then
    reserved_escapes_refused jfa-go /jfa-go/invite
  fi
}

