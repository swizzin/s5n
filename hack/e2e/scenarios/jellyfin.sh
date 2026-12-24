# shellcheck shell=bash
# Sourced by hack/e2e-box.sh at this point of the run; see its header.
# ---- scenario: jellyfin ------------------------------------------------------
# A box whose one media server is Jellyfin, not Plex. Seerr talks to exactly one server,
# so this release's request page is the Jellyfin-mode one: its owner is the person's own
# Jellyfin account -- which the Job signs in itself, because the password is in the
# release Secret -- and the libraries the release made on the server are the ones it can
# be asked for. What this asserts is the whole chain: the Job's setup, and the person
# signing in to Seerr afterwards and seeing those libraries. Then a real Jellyfin
# playback session holds an image-only chart move while prowlarr updates, a retry keeps
# the hold, stopping the session moves Jellyfin, and the hold deadline, manual --yes and
# a failed probe all fail open.
# shellcheck disable=SC2034 # read by another file of the run (hack/e2e-box.sh sources them all)

# A hold long enough for the timer run that records it (chart apply, wiring hook and
# health gate) to finish before the retry, and short enough to wait out in the deadline leg.
PLAYBACK_HOLD=120s
PLAYBACK_HOLD_SECONDS=120
JELLYFIN_API_CLIENT='MediaBrowser Client="s5n-e2e", Device="e2e", DeviceId="s5n-playback", Version="1.0"'

# jellyfin_api <token|-> <method> <path> <out> [body-file]: one request to the box's
# Jellyfin host through the Gateway, answering the HTTP status. A token rides
# Authorization after the client schema; - signs in with none.
jellyfin_api() { # jellyfin_api <token|-> <method> <path> <out> [body-file]
  local token=$1 method=$2 path=$3 out=$4 body=${5:-} auth
  auth=$JELLYFIN_API_CLIENT
  [ "$token" = - ] || auth="${auth}, Token=\"${token}\""
  if [ -n "$body" ]; then
    curl -sS --max-time 30 -X "$method" \
      --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
      -H "Authorization: ${auth}" -H 'Content-Type: application/json' \
      --data-binary @"$body" -o "$out" -w '%{http_code}' \
      "https://${JELLYFIN_HOST}${path}" 2>/dev/null || true
  else
    curl -sS --max-time 30 -X "$method" \
      --resolve "${JELLYFIN_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
      -H "Authorization: ${auth}" -o "$out" -w '%{http_code}' \
      "https://${JELLYFIN_HOST}${path}" 2>/dev/null || true
  fi
}

# jellyfin_playback_token <user> <password> <prefix>: signs in with
# POST /Users/AuthenticateByName and prints the AccessToken; any failure is empty and
# says the answer on stderr.
jellyfin_playback_token() { # jellyfin_playback_token <user> <password> <prefix>
  local user=$1 password=$2 prefix=$3 body="$3-auth-body.json" out="$3-auth.json" code
  python3 - "$user" "$password" "$body" <<'PY'
import json, sys
with open(sys.argv[3], "w", encoding="utf-8") as f:
    json.dump({"Username": sys.argv[1], "Pw": sys.argv[2]}, f)
PY
  code=$(jellyfin_api - POST /Users/AuthenticateByName "$out" "$body")
  if [ "$code" != 200 ]; then
    echo "  Jellyfin sign-in as ${user} answered ${code}: $(head -c 200 "$out" 2>/dev/null || true)" >&2
    return 1
  fi
  python3 - "$out" <<'PY'
import json, sys
token = json.load(open(sys.argv[1], encoding="utf-8")).get("AccessToken") or ""
if not token:
    sys.exit("Jellyfin answered a sign-in with no AccessToken")
print(token)
PY
}

# jellyfin_playback_start <token> <prefix> <true|false>: POST /Sessions/Playing with an
# inline Item, setting NowPlayingItem and IsPaused, then reads GET /Sessions back as
# the server's own answer that the stream is active.
jellyfin_playback_start() { # jellyfin_playback_start <token> <prefix> <true|false>
  local token=$1 prefix=$2 paused=$3 body="$2-start-body.json" out="$2-start.json" sessions="$2-sessions.json" code
  python3 - "$body" "$paused" <<'PY'
import json, sys
body = {
    "Item": {
        "Name": "E2E Playback Hold",
        "Type": "Movie",
        "Id": "00000000-0000-0000-0000-000000000001",
    },
    "PlaySessionId": "s5n-e2e-playback-hold",
    "MediaSourceId": "00000000-0000-0000-0000-000000000001",
    "CanSeek": True,
    "IsPaused": sys.argv[2] == "true",
    "IsMuted": False,
    "PositionTicks": 0,
    "PlayMethod": "DirectPlay",
}
with open(sys.argv[1], "w", encoding="utf-8") as f:
    json.dump(body, f)
PY
  code=$(jellyfin_api "$token" POST /Sessions/Playing "$out" "$body")
  if [ "$code" != 204 ]; then
    echo "  POST /Sessions/Playing answered ${code}: $(head -c 200 "$out" 2>/dev/null || true)"
    return 1
  fi
  code=$(jellyfin_api "$token" GET /Sessions "$sessions")
  if [ "$code" != 200 ]; then
    echo "  GET /Sessions answered ${code}: $(head -c 200 "$sessions" 2>/dev/null || true)"
    return 1
  fi
  python3 - "$sessions" "$LOGIN" "$paused" <<'PY'
import json, sys
path, user, paused = sys.argv[1:4]
sessions = json.load(open(path, encoding="utf-8"))
mine = [s for s in sessions if s.get("UserName") == user and s.get("NowPlayingItem")]
if len(mine) != 1:
    sys.exit(f"Jellyfin lists {len(mine)} played sessions for {user}, want 1: {sessions}")
ps = mine[0].get("PlayState") or {}
if bool(ps.get("IsPaused")) != (paused == "true"):
    sys.exit(f"Jellyfin reports IsPaused {ps.get('IsPaused')!r}, want {paused}")
print(f"  Jellyfin /Sessions shows {user} playing "
      f"({'paused' if paused == 'true' else 'active'}): {mine[0]['NowPlayingItem'].get('Name')}")
PY
}

# jellyfin_playback_stop <token> <prefix>: POST /Sessions/Playing/Stopped and confirm
# GET /Sessions no longer reports a NowPlayingItem for the person.
jellyfin_playback_stop() { # jellyfin_playback_stop <token> <prefix>
  local token=$1 prefix=$2 body="$2-stop-body.json" out="$2-stop.json" sessions="$2-after-stop.json" code
  python3 - "$body" <<'PY'
import json, sys
with open(sys.argv[1], "w", encoding="utf-8") as f:
    json.dump({"PlaySessionId": "s5n-e2e-playback-hold", "PositionTicks": 10000000}, f)
PY
  code=$(jellyfin_api "$token" POST /Sessions/Playing/Stopped "$out" "$body")
  if [ "$code" != 204 ]; then
    echo "  POST /Sessions/Playing/Stopped answered ${code}: $(head -c 200 "$out" 2>/dev/null || true)"
    return 1
  fi
  code=$(jellyfin_api "$token" GET /Sessions "$sessions")
  if [ "$code" != 200 ]; then
    echo "  GET /Sessions after Stopped answered ${code}: $(head -c 200 "$sessions" 2>/dev/null || true)"
    return 1
  fi
  python3 - "$sessions" "$LOGIN" <<'PY'
import json, sys
sessions = json.load(open(sys.argv[1], encoding="utf-8"))
mine = [s for s in sessions if s.get("UserName") == sys.argv[2] and s.get("NowPlayingItem")]
if mine:
    sys.exit(f"Jellyfin still lists a played session after Stopped: {mine}")
print("  Jellyfin /Sessions reports nobody playing after Stopped")
PY
}

# jellyfin_playback_due: push update.json's last check back so the next --timer wake
# is a due check; the hold records and first-held time are left alone.
jellyfin_playback_due() { # jellyfin_playback_due
  python3 - "$WORK/update.json" <<'PY'
import json, sys
path = sys.argv[1]
try:
    state = json.load(open(path, encoding="utf-8"))
except FileNotFoundError:
    sys.exit(f"{path} is missing: box update wrote no state")
state["lastCheck"] = "2000-01-01T00:00:00Z"
with open(path, "w", encoding="utf-8") as f:
    json.dump(state, f, indent=2)
    f.write("\n")
PY
}

# jellyfin_playback_deadline_wait <update.json>: print seconds to sleep until the one
# hold's deadline has passed, plus a two-second margin.
jellyfin_playback_deadline_wait() { # jellyfin_playback_deadline_wait <update.json>
  python3 - "$1" <<'PY'
import json, sys
from datetime import datetime, timezone
holds = json.load(open(sys.argv[1], encoding="utf-8")).get("playback") or []
if len(holds) != 1 or not holds[0].get("deadline"):
    sys.exit(f"{sys.argv[1]} names no single playback deadline: {holds}")
deadline = datetime.fromisoformat(holds[0]["deadline"].replace("Z", "+00:00"))
seconds = (deadline - datetime.now(timezone.utc)).total_seconds() + 2
print(f"{max(seconds, 0):.1f}")
PY
}

jellyfin_box() {
  UNIT_ARGS=(--unit-dir "$WORK/units")

  # Nothing here resolves on this machine, so root decides on a self-signed certificate:
  # the anchor it writes into the namespace is what the curls below trust. --yes answers
  # the install's one question, so no terminal is needed.
  log "box bootstrap: the platform layer, then a Jellyfin-only seedbox"
  if bootstrap "$WORK/bootstrap1.txt"; then
    cat "$WORK/bootstrap1.txt"
  else
    cat "$WORK/bootstrap1.txt"; fail=1; return 0
  fi
  has_receipt "$WORK/bootstrap1.txt" ||
    { echo "the install printed no wiring receipt row"; fail=1; }
  apps_ready jellyfin "after the install"

  # Bazarr refreshes this box's one media server after a subtitle download: its
  # Jellyfin section is the release's URL, the box's single s5n API key, and the two
  # libraries that hold the pair's own media. Read through the app's API on a tunnel,
  # which is the same view its UI has, without needing the edge login.
  if port_forward bazarr-0 6767; then
    bazarr_key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.bazarr-apikey}' | base64 -d || true)
    curl -sS --max-time 30 -H "X-API-KEY: ${bazarr_key}" \
      "http://127.0.0.1:${PF_PORT}/bazarr/api/system/settings" -o "$WORK/bazarr-settings.json" 2>/dev/null || true
    port_forward_stop
  else
    fail=1
  fi
  python3 - "$WORK/bazarr-settings.json" <<'PY' || fail=1
import json, sys
try:
    doc = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception as exc:
    sys.exit(f"Bazarr's settings could not be read: {exc}")
jf = doc.get("jellyfin") or {}
general = doc.get("general") or {}
problems = []
if general.get("use_jellyfin") is not True:
    problems.append("general.use_jellyfin is off")
if not str(jf.get("url") or "").startswith("http://jellyfin:"):
    problems.append(f"jellyfin.url is {jf.get('url')!r}, want the in-release Service")
if not jf.get("apikey"):
    problems.append("jellyfin.apikey is empty")
if jf.get("movie_library") != ["Movies"]:
    problems.append(f"jellyfin.movie_library is {jf.get('movie_library')!r}, want the release's Movies library")
if jf.get("series_library") != ["TV"]:
    problems.append(f"jellyfin.series_library is {jf.get('series_library')!r}, want the release's TV library")
for key in ("movie_library_ids", "series_library_ids"):
    if not jf.get(key):
        problems.append(f"jellyfin.{key} is empty, so a refresh names no library")
for key in ("update_movie_library", "update_series_library"):
    if jf.get(key) is not True:
        problems.append(f"jellyfin.{key} is off, so a subtitle download refreshes nothing")
if problems:
    print("; ".join(problems))
    sys.exit(1)
PY

  # The Job's entry for Seerr names the server this release runs, and the address people
  # reach it at: Seerr stores it and builds its own links from it.
  $K -n "$NS" get configmap s5n-wiring -o jsonpath='{.data.wiring\.json}' >"$WORK/wiring.json" ||
    { echo "the release published no wiring config"; fail=1; return 0; }
  python3 - "$WORK/wiring.json" "${JELLYFIN_HOST}" <<'PY' || fail=1
import json, sys
entries = json.load(open(sys.argv[1], encoding="utf-8"))["seerrs"]
seerr = next((e for e in entries if e.get("name") == "seerr"), {})
problems = []
if [e.get("name") for e in entries] != ["seerr"]:
    problems.append(f"the Job was given {[e.get('name') for e in entries]} for Seerr, want the one instance")
if seerr.get("mediaServer") != "jellyfin":
    problems.append(f"the Job's Seerr entry is a {seerr.get('mediaServer')!r} one")
if seerr.get("mediaServerUrl") != f"https://{sys.argv[2]}":
    problems.append(f"it names {seerr.get('mediaServerUrl')!r} as the server's address, want https://{sys.argv[2]}")
if problems:
    print("; ".join(problems))
    sys.exit(1)
PY

  # The Job's own rows: the sign-in that made the person's account the owner, the
  # libraries it switched on, the server's address, and the initialize.
  for row in seerr/ready seerr/login seerr/libraries seerr/media-server seerr/initialize; do
    result=$(status_field "[s['result'] for s in d['steps'] if s['name']=='${row}'][0]" 2>/dev/null || true)
    echo "  receipt: ${row} ${result:-missing}"
    [ "$result" = ok ] || { echo "the receipt's ${row} is ${result:-missing}, want ok"; fail=1; }
  done
  # A Plex-mode row would mean the Job treated this box as the other server's.
  if plex_row=$(status_field "[s['result'] for s in d['steps'] if s['name']=='seerr/plex'][0]" 2>/dev/null); then
    echo "a Jellyfin-only box printed a Plex-mode Seerr row (${plex_row})"
    fail=1
  fi

  # ---- the person signs in to Seerr -----------------------------------------
  jf_user_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.jellyfin-user-password}' | base64 -d || true)
  [ -n "$jf_user_pw" ] || { echo "the release Secret has no jellyfin-user-password"; fail=1; return 0; }
  anchor=$($K -n "$NS" get configmap s5n-host-ca -o jsonpath='{.data.ca\.crt}' 2>/dev/null || true)
  [ -n "$anchor" ] || { echo "a self-signed box wrote no s5n-host-ca for this namespace"; fail=1; return 0; }
  printf '%s' "$anchor" >"$WORK/anchor.pem"
  gw_addr=$($K -n s5n-gateway get gateway s5n -o jsonpath='{.status.addresses[0].value}') ||
    { echo "the Gateway has no address to ask Seerr at"; fail=1; return 0; }

  # Seerr's public settings say what this instance is: set up, against Jellyfin.
  curl -sS --max-time 30 -o "$WORK/seerr-public.json" \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    "https://${SEERR_HOST}/api/v1/settings/public" 2>/dev/null || true
  python3 - "$WORK/seerr-public.json" <<'PY' || fail=1
import json, sys
try:
    public = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception as exc:
    sys.exit(f"Seerr's public settings could not be read: {exc}")
problems = []
if public.get("initialized") is not True:
    problems.append("the instance is not initialized")
# MediaServerType: JELLYFIN is 2 (server/constants/server.ts at v3.5.2).
if public.get("mediaServerType") != 2:
    problems.append(f"mediaServerType is {public.get('mediaServerType')!r}, want 2 (Jellyfin)")
if problems:
    print("; ".join(problems))
    sys.exit(1)
PY

  # The account box showed the person, on Seerr's own host, through the login the app's
  # form makes: username and password, and the session it answers with.
  python3 - "$LOGIN" "$jf_user_pw" >"$WORK/seerr-login.json" <<'PY'
import json, sys
print(json.dumps({"username": sys.argv[1], "password": sys.argv[2], "email": sys.argv[1]}))
PY
  login_code=$(curl -sS --max-time 30 -o "$WORK/seerr-login-out.json" -c "$WORK/seerr-cookies" \
    -w '%{http_code}' \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    -H 'Content-Type: application/json' --data-binary @"$WORK/seerr-login.json" \
    "https://${SEERR_HOST}/api/v1/auth/jellyfin" 2>/dev/null || true)
  echo "  POST https://${SEERR_HOST}/api/v1/auth/jellyfin as ${LOGIN}: ${login_code}"
  [ "$login_code" = 200 ] ||
    { echo "the person cannot sign in to Seerr with their own Jellyfin account: ${login_code}"; fail=1; }
  # Seerr's first user is its owner: the account that signed in is user 1.
  python3 - "$WORK/seerr-login-out.json" <<'PY' || fail=1
import json, sys
try:
    user = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception as exc:
    sys.exit(f"the sign-in answered no user: {exc}")
if user.get("id") != 1:
    sys.exit(f"the account that signed in is user {user.get('id')!r}, want 1 (Seerr's owner)")
PY

  # And it sees the libraries the release made, switched on.
  libs_code=$(curl -sS --max-time 30 -o "$WORK/seerr-libs.json" -b "$WORK/seerr-cookies" \
    -w '%{http_code}' \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    "https://${SEERR_HOST}/api/v1/settings/jellyfin" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/api/v1/settings/jellyfin as ${LOGIN}: ${libs_code}"
  [ "$libs_code" = 200 ] ||
    { echo "the owner cannot read Seerr's media-server settings: ${libs_code}"; fail=1; }
  python3 - "$WORK/seerr-libs.json" "${JELLYFIN_HOST}" <<'PY' || fail=1
import json, sys
try:
    row = json.load(open(sys.argv[1], encoding="utf-8"))
except Exception as exc:
    sys.exit(f"Seerr's media-server settings could not be read: {exc}")
enabled = sorted(lib["name"] for lib in row.get("libraries") or [] if lib.get("enabled"))
problems = []
if enabled != ["Movies", "TV"]:
    problems.append(f"the libraries Seerr can be asked for are {enabled}, want the release's Movies and TV")
if row.get("externalHostname") != f"https://{sys.argv[2]}":
    problems.append(f"Seerr's external hostname is {row.get('externalHostname')!r}, want https://{sys.argv[2]}")
if problems:
    print("; ".join(problems))
    sys.exit(1)
PY

  # The page itself: a bundle that did not load is a request page nobody can use.
  seerr_ui=$(curl -sS -L -o "$WORK/seerr.html" -w '%{http_code}' --max-time 30 \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    "https://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/: ${seerr_ui}"
  if [ "$seerr_ui" != 200 ] || ! grep -qi '<!doctype html' "$WORK/seerr.html"; then
    echo "Seerr's host did not serve its UI: ${seerr_ui}"; fail=1
  fi

  # ---- a renamed host: the one it stopped serving is removed ---------------
  # The Seerr instance moves to requests.<domain>: its listener, Certificate and login rule
  # follow it, and the pair for the old name is removed rather than left answering forever.
  # Nothing redirects from the old name -- it is simply not served.
  log "box apply: Seerr moves to requests.${DOMAIN}"
  python3 - "$WORK/grant.yaml" <<'PY' || { echo "could not rename the Seerr host in the grant"; fail=1; }
import sys, yaml
path = sys.argv[1]
grant = yaml.safe_load(open(path, encoding="utf-8"))
# The instance list is the grant's to write as a whole: configure leaves the chart's default in
# place, so the rename states the list it wants. Whether the instance runs is the values' key.
seerr = grant.setdefault("apps", {}).setdefault("seerr", {})
seerr["instances"] = [{"suffix": "", "host": "requests"}]
open(path, "w", encoding="utf-8").write(yaml.safe_dump(grant, sort_keys=False))
PY
  [ "$fail" = 0 ] || return 0
  if apply "$WORK/apply-host.txt"; then
    cat "$WORK/apply-host.txt"
  else
    cat "$WORK/apply-host.txt"; fail=1; return 0
  fi
  # The row names what went, and Seerr's own setting is the person's to change.
  grep -qE '^✓ hosts +removed +seerr\.' "$WORK/apply-host.txt" ||
    { echo "box did not say it removed the old host:"; grep -iE "host|certificate" "$WORK/apply-host.txt" | head -5; fail=1; }
  grep -qF "Seerr's Application URL" "$WORK/apply-host.txt" ||
    { echo "box did not say Seerr's Application URL is the person's to update"; fail=1; }

  old_flat=$(printf '%s' "${SEERR_HOST}" | tr '.' '-')
  new_flat=$(printf 'requests.%s' "${DOMAIN}" | tr '.' '-')
  box_flat=$(printf '%s' "${DOMAIN}" | tr '.' '-')
  listeners=$($K -n s5n-gateway get gateway s5n -o jsonpath='{range .spec.listeners[*]}{.name}{"\n"}{end}')
  certs=$($K -n s5n-gateway get certificate -o jsonpath='{range .items[*]}{.metadata.name}{"\n"}{end}')
  for want in "http-${new_flat}" "https-${new_flat}" "https-${box_flat}"; do
    grep -qx -- "$want" <<<"$listeners" ||
      { echo "the Gateway has no listener ${want} after the rename:"; printf '%s\n' "$listeners"; fail=1; }
  done
  for gone in "http-${old_flat}" "https-${old_flat}"; do
    if grep -qx -- "$gone" <<<"$listeners"; then
      echo "the Gateway still has the listener ${gone} for a name box no longer serves"
      fail=1
    fi
  done
  grep -qx -- "s5n-tls-${new_flat}" <<<"$certs" ||
    { echo "requests.${DOMAIN} has no Certificate after the rename:"; printf '%s\n' "$certs"; fail=1; }
  if grep -qx -- "s5n-tls-${old_flat}" <<<"$certs"; then
    echo "the Certificate for ${SEERR_HOST} outlived the name box stopped serving"
    fail=1
  fi

  # The new name serves Seerr; the old one is not there, on 443 or as a redirect on 80.
  moved_code=$(curl -sS -L -o "$WORK/seerr-moved.html" -w '%{http_code}' --max-time 30 \
    --resolve "requests.${DOMAIN}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    "https://requests.${DOMAIN}/" 2>/dev/null || true)
  echo "  GET https://requests.${DOMAIN}/: ${moved_code}"
  [ "$moved_code" = 200 ] || { echo "the new name does not serve Seerr: ${moved_code}"; fail=1; }
  old_code=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 20 \
    --resolve "${SEERR_HOST}:443:${gw_addr}" --cacert "$WORK/anchor.pem" \
    "https://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET https://${SEERR_HOST}/ (the old name): ${old_code:-no answer}"
  [ "$old_code" != 200 ] || { echo "the old name still serves Seerr after the rename"; fail=1; }
  old_80=$(curl -sS -o /dev/null -w '%{http_code}' --max-time 20 \
    --resolve "${SEERR_HOST}:80:${gw_addr}" "http://${SEERR_HOST}/" 2>/dev/null || true)
  echo "  GET http://${SEERR_HOST}/ (the old name, port 80): ${old_80:-no answer}"
  case "$old_80" in
    301|302|308) echo "port 80 still redirects the old name, so box wrote a redirect for a name it dropped"; fail=1 ;;
  esac

  # ---- playback hold: a real Jellyfin session and the chart's new images ----
  [ "$fail" = 0 ] || return 0
  log "playback hold: a real Jellyfin session holds the image-only chart move"
  jf_box_pw=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.jellyfin-box-password}' | base64 -d || true)
  if [ -z "$jf_user_pw" ] || [ -z "$jf_box_pw" ]; then
    echo "the release Secret has no Jellyfin password for the playback leg"; fail=1; return 0
  fi
  # A short hold deadlines the test without sleeping hours; root's file is edited as
  # the update scenario edits notices.url.
  sed -i "s|^  playback-hold: .*\$|  playback-hold: ${PLAYBACK_HOLD}|" "$WORK/box.yaml"
  grep -qxF "  playback-hold: ${PLAYBACK_HOLD}" "$WORK/box.yaml" ||
    { echo "could not set update.playback-hold in $WORK/box.yaml"; fail=1; return 0; }

  jellyfin_pin=$(variant_pin jellyfin) || true
  prowlarr_pin=$(variant_pin prowlarr) || true
  if [ -z "$jellyfin_pin" ] || [ -z "$prowlarr_pin" ]; then
    echo "charts/s5n/variants.yaml names no Jellyfin or Prowlarr image: '${jellyfin_pin}' '${prowlarr_pin}'"
    fail=1; return 0
  fi
  read -r jellyfin_repo jellyfin_tag jellyfin_digest <<<"$jellyfin_pin"
  read -r prowlarr_repo _ prowlarr_digest <<<"$prowlarr_pin"
  if [ -z "$jellyfin_repo" ] || [ -z "$jellyfin_tag" ] || [ -z "$jellyfin_digest" ] ||
    [ -z "$prowlarr_repo" ] || [ -z "$prowlarr_digest" ]; then
    echo "a pinned Jellyfin or Prowlarr variant has no repository, tag and digest"; fail=1; return 0
  fi

  jellyfin_old_image=$(pod_image jellyfin-0) || true
  prowlarr_old_image=$(pod_image prowlarr-0) || true
  if [ -z "$jellyfin_old_image" ] || [ -z "$prowlarr_old_image" ]; then
    echo "jellyfin-0/prowlarr-0 do not say what they run: '${jellyfin_old_image}' '${prowlarr_old_image}'"
    fail=1; return 0
  fi
  echo "  jellyfin runs ${jellyfin_old_image}; prowlarr runs ${prowlarr_old_image}"
  jellyfin_uid=$($K -n "$NS" get pod jellyfin-0 -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
  revision_base=$(helm_revision "$NS") || true
  if [ -z "$jellyfin_uid" ] || [ -z "$revision_base" ]; then
    echo "could not read Jellyfin's pod UID or the Helm revision before the playback leg"
    fail=1; return 0
  fi

  playback_token_a=$(jellyfin_playback_token "$LOGIN" "$jf_user_pw" "$WORK/playback-active") ||
    { echo "the person cannot sign in to Jellyfin for the playback leg"; fail=1; return 0; }
  [ -n "$playback_token_a" ] ||
    { echo "Jellyfin answered no token for the playback leg"; fail=1; return 0; }
  jellyfin_playback_start "$playback_token_a" "$WORK/playback-active" false ||
    { echo "could not create an active Jellyfin playback session"; fail=1; return 0; }

  # Release B retags both images and moves both apps in one chart: Jellyfin's pod
  # template changes only in its image, so the playing app can be held alone while
  # prowlarr moves.
  playback_tag1=playback-1
  release_b=$(next_patch "$CHART_VERSION") || true
  [ -n "$release_b" ] || { echo "could not derive the release after ${CHART_VERSION}"; fail=1; return 0; }
  retag_pinned "$jellyfin_repo" "$jellyfin_digest" "$playback_tag1" || { fail=1; return 0; }
  retag_pinned "$prowlarr_repo" "$prowlarr_digest" "$playback_tag1" || { fail=1; return 0; }
  update_chart "$WORK/chart-playback-b" "$release_b" jellyfin "$playback_tag1" prowlarr "$playback_tag1" ||
    { fail=1; return 0; }

  log "box update --timer: the chart moves and prowlarr rolls while Jellyfin stays held"
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/playback-hold-1.txt" 2>&1; then
    cat "$WORK/playback-hold-1.txt"
  else
    cat "$WORK/playback-hold-1.txt"; fail=1; return 0
  fi
  cp "$WORK/update.json" "$WORK/update-hold-1.json"
  release_chart_1=$(helm_chart_version) || true
  revision_hold_1=$(helm_revision "$NS") || true
  if [ "$release_chart_1" != "$release_b" ] || [ -z "$revision_hold_1" ] || [ "$revision_hold_1" = "$revision_base" ]; then
    echo "the held chart move left chart '${release_chart_1}' (want ${release_b}) and revision '${revision_hold_1}' (was ${revision_base})"
    fail=1; return 0
  fi

  # Run the retry straight away, before waiting on pods or status, so it is inside the
  # short hold deadline; age update.json's last check to make the wake due.
  log "box update --timer: a retry before the deadline keeps the hold and the check time"
  jellyfin_playback_due || { fail=1; return 0; }
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/playback-hold-2.txt" 2>&1; then
    cat "$WORK/playback-hold-2.txt"
  else
    cat "$WORK/playback-hold-2.txt"; fail=1; return 0
  fi
  cp "$WORK/update.json" "$WORK/update-hold-2.json"
  release_chart_2=$(helm_chart_version) || true
  revision_hold_2=$(helm_revision "$NS") || true
  if [ "$release_chart_2" != "$release_chart_1" ] || [ "$revision_hold_2" != "$revision_hold_1" ]; then
    echo "the held retry wrote the release: chart ${release_chart_1} -> ${release_chart_2}, revision ${revision_hold_1} -> ${revision_hold_2}"
    fail=1; return 0
  fi

  # A wake seconds after that retry is not due and moves nothing.
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/playback-not-due.txt" 2>&1; then
    cat "$WORK/playback-not-due.txt"
  else
    cat "$WORK/playback-not-due.txt"; fail=1; return 0
  fi
  cp "$WORK/update.json" "$WORK/update-after-not-due.json"
  revision_not_due=$(helm_revision "$NS") || true
  [ "$revision_not_due" = "$revision_hold_1" ] ||
    { echo "a wake that was not due moved the Helm revision ${revision_hold_1} -> ${revision_not_due}"; fail=1; }

  wait_image_ready prowlarr-0 "${prowlarr_repo}:${playback_tag1}" ||
    { echo "prowlarr-0 is not ready on the moved image after the held update"; fail=1; }
  jellyfin_now=$(pod_image jellyfin-0) || true
  [ "$jellyfin_now" = "$jellyfin_old_image" ] ||
    { echo "jellyfin-0 moved to ${jellyfin_now}, want its held image ${jellyfin_old_image}"; fail=1; }
  jellyfin_ready=$($K -n "$NS" get pod jellyfin-0 -o jsonpath='{.status.conditions[?(@.type=="Ready")].status}' 2>/dev/null || true)
  [ "$jellyfin_ready" = True ] ||
    { echo "the held Jellyfin pod is not Ready (${jellyfin_ready:-unknown})"; fail=1; }
  jellyfin_uid_after=$($K -n "$NS" get pod jellyfin-0 -o jsonpath='{.metadata.uid}' 2>/dev/null || true)
  [ "$jellyfin_uid_after" = "$jellyfin_uid" ] ||
    { echo "the held Jellyfin pod restarted: uid ${jellyfin_uid} -> ${jellyfin_uid_after}"; fail=1; }
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$release_b" ] ||
    { echo "the release is on ${release_chart}, want ${release_b} after the held chart move"; fail=1; }
  revision_b=$(helm_revision "$NS") || true
  [ "$revision_b" = "$revision_hold_1" ] ||
    { echo "the retry or not-due wake moved the Helm revision ${revision_hold_1} -> ${revision_b}"; fail=1; }

  status_held=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || true
  printf '%s\n' "$status_held" >"$WORK/playback-status-held.txt"
  printf '%s\n' "$status_held" | sed -n '1,2p'

  python3 - "$WORK/update-hold-1.json" "$WORK/update-hold-2.json" "$WORK/update-after-not-due.json" \
    "$WORK/playback-hold-1.txt" "$WORK/playback-hold-2.txt" "$WORK/playback-status-held.txt" \
    "$CHART_VERSION" "$release_b" "$jellyfin_repo" "$jellyfin_tag" "$jellyfin_digest" \
    "$PLAYBACK_HOLD_SECONDS" "$LOGIN" <<'PY' || fail=1
import json, sys
from datetime import datetime
(one_path, two_path, after_path, out1_path, out2_path, status_path,
 base, target, repo, tag, digest, hold_s, user) = sys.argv[1:14]
hold_s = int(hold_s)
months = ("Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec")
def stamp(iso):
    return datetime.fromisoformat(iso.replace("Z", "+00:00"))
def label(iso):
    dt = stamp(iso).astimezone()
    return f"{months[dt.month - 1]} {dt.day} {dt.strftime('%H:%M')}"
one = json.load(open(one_path, encoding="utf-8"))
two = json.load(open(two_path, encoding="utf-8"))
after = json.load(open(after_path, encoding="utf-8"))
holds = one.get("playback") or []
if len(holds) != 1:
    sys.exit(f"{one_path}: playback = {holds!r}, want one Jellyfin hold")
h = holds[0]
for key, want in (("app", "jellyfin"), ("target", target), ("streams", 1), ("reason", "image-only")):
    if h.get(key) != want:
        sys.exit(f"hold.{key} = {h.get(key)!r}, want {want!r}: {h}")
if h.get("whole"):
    sys.exit(f"an image-only hold carries whole=true: {h}")
image = h.get("image") or {}
if (image.get("repository"), image.get("tag"), image.get("digest")) != (repo, tag, digest):
    sys.exit(f"hold image = {image!r}, want {repo}:{tag}@{digest}")
first, deadline = stamp(h["firstHeld"]), stamp(h["deadline"])
if (deadline - first).total_seconds() != hold_s:
    sys.exit(f"hold runs {deadline - first}, want {hold_s}s from {h['firstHeld']} to {h['deadline']}")
if not one.get("lastCheck"):
    sys.exit("the held check did not record lastCheck")
if two.get("playback") != one.get("playback"):
    sys.exit(f"the retry changed the hold: {one.get('playback')} -> {two.get('playback')}")
if two.get("lastStep") != one.get("lastStep"):
    sys.exit(f"the retry wrote a step: {one.get('lastStep')} -> {two.get('lastStep')}")
t1, t2 = stamp(one["lastCheck"]), stamp(two["lastCheck"])
if not t2 > t1:
    sys.exit(f"the retry did not advance lastCheck: {one['lastCheck']} -> {two['lastCheck']}")
if not t2 < deadline:
    sys.exit(f"the retry checked at {two['lastCheck']}, after the deadline {h['deadline']}")
if after.get("lastCheck") != two.get("lastCheck") or after.get("playback") != two.get("playback"):
    sys.exit("a wake that was not due moved lastCheck or the hold")
out1 = open(out1_path, encoding="utf-8").read()
out2 = open(out2_path, encoding="utf-8").read()
heading = f"s5n {base} → {target} · 1 step · prowlarr will update"
if heading not in out1:
    sys.exit(f"the held update did not plan only prowlarr's move ({heading!r}):\n{out1[:4000]}")
row = f"1 stream ({user}) playing — update held at {tag} until {label(h['deadline'])}"
if row not in out1:
    sys.exit(f"the held update output lacks the hold row {row!r}:\n{out1[:4000]}")
if f"s5n {target} is current" not in out2:
    sys.exit(f"the retry did not stay current on {target}:\n{out2[:4000]}")
if row not in out2:
    sys.exit(f"the retry output lacks the hold row {row!r}:\n{out2[:4000]}")
if "playback hold cleared" in out2:
    sys.exit(f"the retry cleared the hold:\n{out2[:4000]}")
status = open(status_path, encoding="utf-8").read()
if "held: jellyfin" not in status:
    sys.exit(f"box status does not name the held app:\n{status}")
if f"held: update waiting for 1 stream until {label(h['deadline'])}" not in status:
    sys.exit(f"box status does not say the update is waiting for the stream:\n{status}")
print(f"  update.json: jellyfin held at {tag} until {h['deadline']}, reason image-only; "
      f"retry lastCheck {one['lastCheck']} -> {two['lastCheck']}")
PY
  if grep -qF -e "$jf_user_pw" -e "$jf_box_pw" -e "$playback_token_a" \
    "$WORK/update-hold-1.json" "$WORK/update-hold-2.json" "$WORK/update-after-not-due.json" \
    "$WORK/playback-hold-1.txt" "$WORK/playback-hold-2.txt" "$WORK/playback-status-held.txt"; then
    echo "a Jellyfin credential reached update.json or the held update's output"; fail=1
  fi

  # ---- the session stops: the held image moves and the hold clears ----------------
  log "the playback session stops: Jellyfin moves with the chart and the hold clears"
  jellyfin_playback_stop "$playback_token_a" "$WORK/playback-active" ||
    { echo "could not clear the Jellyfin playback session"; fail=1; return 0; }
  jellyfin_playback_due || { fail=1; return 0; }
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/playback-clear.txt" 2>&1; then
    cat "$WORK/playback-clear.txt"
  else
    cat "$WORK/playback-clear.txt"; fail=1; return 0
  fi
  wait_image_ready jellyfin-0 "${jellyfin_repo}:${playback_tag1}" ||
    { echo "jellyfin-0 is not ready on the cleared image ${jellyfin_repo}:${playback_tag1}"; fail=1; }
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$release_b" ] ||
    { echo "the clearing move changed the chart from ${release_b} to ${release_chart}"; fail=1; }
  revision_c=$(helm_revision "$NS") || true
  [ -n "$revision_c" ] && [ "$revision_c" != "$revision_b" ] ||
    { echo "the clearing move did not advance the Helm revision from ${revision_b}"; fail=1; }

  status_clear=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || true
  printf '%s\n' "$status_clear" >"$WORK/playback-status-clear.txt"
  python3 - "$WORK/update.json" "$WORK/playback-clear.txt" "$WORK/playback-status-clear.txt" \
    "$release_b" "$LOGIN" <<'PY' || fail=1
import json, sys
state_path, out_path, status_path, target, user = sys.argv[1:6]
state = json.load(open(state_path, encoding="utf-8"))
if state.get("playback"):
    sys.exit(f"update.json still holds playing apps after the session stopped: {state['playback']}")
step = state.get("lastStep") or {}
if (step.get("from"), step.get("to"), step.get("outcome")) != (target, target, "ok"):
    sys.exit(f"the clearing step is {step!r}, want {target} -> {target} ok")
if "jellyfin" not in (step.get("moved") or []):
    sys.exit(f"the clearing step did not move Jellyfin: {step}")
out = open(out_path, encoding="utf-8").read()
for want in (f"s5n {target} · 1 step · jellyfin will update",
             "nobody is playing, playback hold cleared"):
    if want not in out:
        sys.exit(f"the clearing output lacks {want!r}:\n{out[:4000]}")
if f"1 stream ({user})" in out:
    sys.exit(f"the clearing output still names a stream:\n{out[:4000]}")
status = open(status_path, encoding="utf-8").read()
if "held: jellyfin" in status or "update waiting" in status:
    sys.exit(f"box status still reports the cleared hold:\n{status}")
print(f"  update.json: playback holds cleared; last step {target} -> {target} moved jellyfin")
PY
  if grep -qF -e "$jf_user_pw" -e "$jf_box_pw" -e "$playback_token_a" \
    "$WORK/update.json" "$WORK/playback-clear.txt" "$WORK/playback-status-clear.txt"; then
    echo "a Jellyfin credential reached the cleared update's state or output"; fail=1
  fi

  # ---- the deadline fails open, a paused stream counting as playing --------------
  log "playback hold deadline: a paused stream holds, then the deadline moves it anyway"
  playback_tag2=playback-2
  release_e=$(next_patch "$release_b") || true
  [ -n "$release_e" ] || { echo "could not derive the release after ${release_b}"; fail=1; return 0; }
  retag_pinned "$jellyfin_repo" "$jellyfin_digest" "$playback_tag2" || { fail=1; return 0; }
  retag_pinned "$prowlarr_repo" "$prowlarr_digest" "$playback_tag2" || { fail=1; return 0; }
  update_chart "$WORK/chart-playback-e" "$release_e" jellyfin "$playback_tag2" prowlarr "$playback_tag2" ||
    { fail=1; return 0; }
  playback_token_e=$(jellyfin_playback_token "$LOGIN" "$jf_user_pw" "$WORK/playback-deadline") ||
    { echo "the person cannot sign in to Jellyfin for the deadline leg"; fail=1; return 0; }
  [ -n "$playback_token_e" ] ||
    { echo "Jellyfin answered no token for the deadline leg"; fail=1; return 0; }
  jellyfin_playback_start "$playback_token_e" "$WORK/playback-deadline" true ||
    { echo "could not create a paused Jellyfin playback session"; fail=1; return 0; }
  jellyfin_playback_due || { fail=1; return 0; }
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/playback-deadline-hold.txt" 2>&1; then
    cat "$WORK/playback-deadline-hold.txt"
  else
    cat "$WORK/playback-deadline-hold.txt"; fail=1; return 0
  fi
  cp "$WORK/update.json" "$WORK/update-hold-e.json"
  python3 - "$WORK/update-hold-e.json" "$WORK/playback-deadline-hold.txt" \
    "$release_b" "$release_e" "$jellyfin_repo" "$playback_tag1" "$PLAYBACK_HOLD_SECONDS" "$LOGIN" <<'PY' || fail=1
import json, sys
from datetime import datetime
state_path, out_path, base, target, repo, tag, hold_s, user = sys.argv[1:9]
hold_s = int(hold_s)
months = ("Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec")
def stamp(iso):
    return datetime.fromisoformat(iso.replace("Z", "+00:00"))
def label(iso):
    dt = stamp(iso).astimezone()
    return f"{months[dt.month - 1]} {dt.day} {dt.strftime('%H:%M')}"
state = json.load(open(state_path, encoding="utf-8"))
holds = state.get("playback") or []
if len(holds) != 1:
    sys.exit(f"the paused stream was not held: playback = {holds!r}")
h = holds[0]
for key, want in (("app", "jellyfin"), ("target", target), ("streams", 1), ("reason", "image-only")):
    if h.get(key) != want:
        sys.exit(f"hold.{key} = {h.get(key)!r}, want {want!r}: {h}")
if (h.get("image") or {}).get("tag") != tag:
    sys.exit(f"the deadline hold is on {h.get('image')!r}, want {tag}")
if (stamp(h["deadline"]) - stamp(h["firstHeld"])).total_seconds() != hold_s:
    sys.exit(f"the deadline hold does not run {hold_s}s: {h}")
out = open(out_path, encoding="utf-8").read()
row = f"1 stream ({user}) playing — update held at {tag} until {label(h['deadline'])}"
if row not in out:
    sys.exit(f"the paused-stream hold row is missing ({row!r}):\n{out[:4000]}")
print(f"  update.json: paused Jellyfin held at {tag} until {h['deadline']}")
PY

  wait_s=$(jellyfin_playback_deadline_wait "$WORK/update-hold-e.json") ||
    { echo "could not read the hold deadline"; fail=1; return 0; }
  echo "  waiting ${wait_s}s for the hold deadline to pass while paused"
  sleep "$wait_s"
  jellyfin_playback_due || { fail=1; return 0; }
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/playback-deadline-passed.txt" 2>&1; then
    cat "$WORK/playback-deadline-passed.txt"
  else
    cat "$WORK/playback-deadline-passed.txt"; fail=1; return 0
  fi
  wait_image_ready jellyfin-0 "${jellyfin_repo}:${playback_tag2}" ||
    { echo "jellyfin-0 did not move on at its playback hold deadline"; fail=1; }
  wait_image_ready prowlarr-0 "${prowlarr_repo}:${playback_tag2}" ||
    { echo "prowlarr-0 is not ready on the deadline release's image"; fail=1; }
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$release_e" ] ||
    { echo "the deadline update left the release on ${release_chart}, want ${release_e}"; fail=1; }
  status_deadline=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || true
  printf '%s\n' "$status_deadline" >"$WORK/playback-status-deadline.txt"
  python3 - "$WORK/update.json" "$WORK/update-hold-e.json" "$WORK/playback-deadline-passed.txt" \
    "$WORK/playback-status-deadline.txt" "$release_e" "$LOGIN" <<'PY' || fail=1
import json, sys
from datetime import datetime
state_path, hold_path, out_path, status_path, target, user = sys.argv[1:7]
months = ("Jan", "Feb", "Mar", "Apr", "May", "Jun", "Jul", "Aug", "Sep", "Oct", "Nov", "Dec")
def stamp(iso):
    return datetime.fromisoformat(iso.replace("Z", "+00:00"))
def label(iso):
    dt = stamp(iso).astimezone()
    return f"{months[dt.month - 1]} {dt.day} {dt.strftime('%H:%M')}"
state = json.load(open(state_path, encoding="utf-8"))
if state.get("playback"):
    sys.exit(f"the deadline update kept a playback hold: {state['playback']}")
old = (json.load(open(hold_path, encoding="utf-8")).get("playback") or [{}])[0]
out = open(out_path, encoding="utf-8").read()
row = (f"1 stream ({user}) playing — the playback hold ended at "
       f"{label(old['deadline'])}. Updating anyway")
if row not in out:
    sys.exit(f"the deadline output lacks {row!r}:\n{out[:4000]}")
if f"s5n {target} · 1 step · jellyfin will update" not in out:
    sys.exit(f"the deadline output did not apply the held image's move:\n{out[:4000]}")
step = state.get("lastStep") or {}
if (step.get("from"), step.get("to"), step.get("outcome")) != (target, target, "ok"):
    sys.exit(f"the deadline step is {step!r}, want {target} -> {target} ok")
if "jellyfin" not in (step.get("moved") or []):
    sys.exit(f"the deadline step did not move Jellyfin: {step}")
status = open(status_path, encoding="utf-8").read()
if "held: jellyfin" in status or "update waiting" in status:
    sys.exit(f"box status still reports a hold after the deadline:\n{status}")
print("  update.json: deadline passed, Jellyfin moved and the hold cleared")
PY
  if grep -qF -e "$jf_user_pw" -e "$jf_box_pw" -e "$playback_token_e" \
    "$WORK/update-hold-e.json" "$WORK/update.json" "$WORK/playback-deadline-hold.txt" \
    "$WORK/playback-deadline-passed.txt" "$WORK/playback-status-deadline.txt"; then
    echo "a Jellyfin credential reached the deadline leg's state or output"; fail=1
  fi

  # ---- a manual --yes proceeds while someone is playing ---------------------------
  log "box update --yes: a playing Jellyfin does not block a manual update"
  playback_tag3=playback-3
  release_f=$(next_patch "$release_e") || true
  [ -n "$release_f" ] || { echo "could not derive the release after ${release_e}"; fail=1; return 0; }
  retag_pinned "$jellyfin_repo" "$jellyfin_digest" "$playback_tag3" || { fail=1; return 0; }
  retag_pinned "$prowlarr_repo" "$prowlarr_digest" "$playback_tag3" || { fail=1; return 0; }
  update_chart "$WORK/chart-playback-f" "$release_f" jellyfin "$playback_tag3" prowlarr "$playback_tag3" ||
    { fail=1; return 0; }
  playback_token_m=$(jellyfin_playback_token "$LOGIN" "$jf_user_pw" "$WORK/playback-manual") ||
    { echo "the person cannot sign in to Jellyfin for the manual leg"; fail=1; return 0; }
  [ -n "$playback_token_m" ] ||
    { echo "Jellyfin answered no token for the manual leg"; fail=1; return 0; }
  jellyfin_playback_start "$playback_token_m" "$WORK/playback-manual" false ||
    { echo "could not create an active Jellyfin session for the manual leg"; fail=1; return 0; }
  revision_before_manual=$(helm_revision "$NS") || true
  if "$WORK/box" update --yes --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/playback-manual.txt" 2>&1; then
    cat "$WORK/playback-manual.txt"
  else
    cat "$WORK/playback-manual.txt"; fail=1; return 0
  fi
  wait_image_ready jellyfin-0 "${jellyfin_repo}:${playback_tag3}" ||
    { echo "jellyfin-0 is not ready on the manual --yes update's image"; fail=1; }
  wait_image_ready prowlarr-0 "${prowlarr_repo}:${playback_tag3}" ||
    { echo "prowlarr-0 is not ready on the manual --yes update's image"; fail=1; }
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$release_f" ] ||
    { echo "the manual --yes update left the release on ${release_chart}, want ${release_f}"; fail=1; }
  revision_after_manual=$(helm_revision "$NS") || true
  [ -n "$revision_after_manual" ] && [ "$revision_after_manual" != "$revision_before_manual" ] ||
    { echo "the manual --yes update did not advance the Helm revision from ${revision_before_manual}"; fail=1; }
  status_manual=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || true
  printf '%s\n' "$status_manual" >"$WORK/playback-status-manual.txt"
  python3 - "$WORK/update.json" "$WORK/playback-manual.txt" "$WORK/playback-status-manual.txt" \
    "$release_e" "$release_f" "$LOGIN" <<'PY' || fail=1
import json, sys
state_path, out_path, status_path, frm, to, user = sys.argv[1:7]
state = json.load(open(state_path, encoding="utf-8"))
if state.get("playback"):
    sys.exit(f"the manual --yes update kept a playback hold: {state['playback']}")
step = state.get("lastStep") or {}
if (step.get("from"), step.get("to"), step.get("outcome")) != (frm, to, "ok"):
    sys.exit(f"the manual --yes step is {step!r}, want {frm} -> {to} ok")
moved = step.get("moved") or []
if sorted(moved) != ["jellyfin", "prowlarr"]:
    sys.exit(f"the manual --yes step moved {moved!r}, want jellyfin and prowlarr")
out = open(out_path, encoding="utf-8").read()
if "not a terminal" in out or "oh heck, nvm" in out:
    sys.exit(f"manual --yes was not unattended:\n{out[:4000]}")
if f"1 stream ({user}) playing" not in out:
    sys.exit(f"the manual --yes output did not name the playing session:\n{out[:4000]}")
if f"s5n {frm} → {to} · 1 step" not in out:
    sys.exit(f"the manual --yes update did not move the release:\n{out[:4000]}")
status = open(status_path, encoding="utf-8").read()
if "held: jellyfin" in status or "update waiting" in status:
    sys.exit(f"box status still reports a hold after manual --yes:\n{status}")
print("  update.json: manual --yes moved jellyfin and prowlarr and cleared holds")
PY
  if grep -qF -e "$jf_user_pw" -e "$jf_box_pw" -e "$playback_token_m" \
    "$WORK/update.json" "$WORK/playback-manual.txt" "$WORK/playback-status-manual.txt"; then
    echo "a Jellyfin credential reached the manual --yes state or output"; fail=1
  fi

  # ---- a failed probe warns once and updates without a hold -----------------------
  log "playback probe failure: a stopped Jellyfin warns once and updates without a hold"
  playback_tag4=playback-4
  release_g=$(next_patch "$release_f") || true
  [ -n "$release_g" ] || { echo "could not derive the release after ${release_f}"; fail=1; return 0; }
  retag_pinned "$jellyfin_repo" "$jellyfin_digest" "$playback_tag4" || { fail=1; return 0; }
  retag_pinned "$prowlarr_repo" "$prowlarr_digest" "$playback_tag4" || { fail=1; return 0; }
  update_chart "$WORK/chart-playback-g" "$release_g" jellyfin "$playback_tag4" prowlarr "$playback_tag4" ||
    { fail=1; return 0; }
  $K -n "$NS" scale statefulset jellyfin --replicas=0 >/dev/null ||
    { echo "could not stop Jellyfin to make the playback probe fail"; fail=1; return 0; }
  stopped=0
  for _ in $(seq 1 120); do
    if ! $K -n "$NS" get pod jellyfin-0 >/dev/null 2>&1; then
      stopped=1
      break
    fi
    sleep 1
  done
  [ "$stopped" = 1 ] || { echo "jellyfin-0 did not stop for the probe-failure leg"; fail=1; return 0; }
  for _ in $(seq 1 60); do
    endpoints=$($K -n "$NS" get endpoints jellyfin -o jsonpath='{range .subsets[*].addresses[*]}{.ip}{"\n"}{end}' 2>/dev/null || true)
    [ -z "$endpoints" ] && break
    sleep 1
  done
  jellyfin_playback_due || { fail=1; return 0; }
  if "$WORK/box" update --timer --chart-repo "$CHART_REPO" --chart-releases "$CHART_RELEASES" \
    --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" --values "$WORK/values.yaml" \
    --paths-in-node --kubeconfig "$WORK/kubeconfig" >"$WORK/playback-probe-fail.txt" 2>&1; then
    cat "$WORK/playback-probe-fail.txt"
  else
    cat "$WORK/playback-probe-fail.txt"; fail=1; return 0
  fi
  wait_image_ready jellyfin-0 "${jellyfin_repo}:${playback_tag4}" ||
    { echo "jellyfin-0 is not ready after the probe-failure update"; fail=1; }
  wait_image_ready prowlarr-0 "${prowlarr_repo}:${playback_tag4}" ||
    { echo "prowlarr-0 is not ready after the probe-failure update"; fail=1; }
  release_chart=$(helm_chart_version) || true
  [ "$release_chart" = "$release_g" ] ||
    { echo "the probe-failure update left the release on ${release_chart}, want ${release_g}"; fail=1; }
  status_probe=$("$WORK/box" status --record "$WORK/cluster.yaml" --grant "$WORK/grant.yaml" \
    --values "$WORK/values.yaml" --kubeconfig "$WORK/kubeconfig" 2>&1) || true
  printf '%s\n' "$status_probe" >"$WORK/playback-status-probe.txt"
  python3 - "$WORK/update.json" "$WORK/playback-probe-fail.txt" "$WORK/playback-status-probe.txt" \
    "$release_f" "$release_g" <<'PY' || fail=1
import json, sys
state_path, out_path, status_path, frm, to = sys.argv[1:6]
state = json.load(open(state_path, encoding="utf-8"))
if state.get("playback"):
    sys.exit(f"the failed probe wrote a playback hold: {state['playback']}")
step = state.get("lastStep") or {}
if (step.get("from"), step.get("to"), step.get("outcome")) != (frm, to, "ok"):
    sys.exit(f"the probe-failure step is {step!r}, want {frm} -> {to} ok")
moved = step.get("moved") or []
if sorted(moved) != ["jellyfin", "prowlarr"]:
    sys.exit(f"the probe-failure step moved {moved!r}, want jellyfin and prowlarr")
out = open(out_path, encoding="utf-8").read()
lines = [line for line in out.splitlines() if line.startswith("! jellyfin: cannot probe playback (")]
if len(lines) != 1:
    sys.exit(f"the probe failure printed {len(lines)} warning rows, want one:\n{out[:4000]}")
warn = lines[0]
if "updating without a hold" not in warn:
    sys.exit(f"the probe warning does not say it fails open: {warn!r}")
if not any(reason in warn for reason in ("503", "no endpoints", "Service Unavailable",
                                        "port-forward target not found", "not found")):
    sys.exit(f"the probe warning does not name the reason: {warn!r}")
if "update held at" in out or "playback hold cleared" in out:
    sys.exit(f"the probe failure did not simply fail open:\n{out[:4000]}")
status = open(status_path, encoding="utf-8").read()
if "held: jellyfin" in status or "update waiting" in status:
    sys.exit(f"box status reports a hold after the failed probe:\n{status}")
print(f"  update.json: failed probe warned once ({warn.split('updating without a hold')[0].strip()}) and updated without a hold")
PY
  if grep -qF -e "$jf_user_pw" -e "$jf_box_pw" -e "$playback_token_m" \
    "$WORK/update.json" "$WORK/playback-probe-fail.txt" "$WORK/playback-status-probe.txt"; then
    echo "a Jellyfin credential reached the probe-failure state or output"; fail=1
  fi

}

