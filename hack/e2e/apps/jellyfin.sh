# shellcheck shell=bash
# jellyfin's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_jellyfin_values <file>: the values block a cell switches jellyfin on with.
e2e_app_jellyfin_values() { # e2e_app_jellyfin_values <file>
  cat >>"$1" <<'EOF'

apps:
  jellyfin:
    enabled: true
EOF
}

# e2e_app_jellyfin_source <user> <password>: the first-run wizard through the
# app's own API, the two libraries an operator's server has, and one API key per app
# that dials it. GET /Startup/User is what makes the default account exist
# (UserManager.InitializeAsync at v12.4); a POST before it answers 404.
e2e_app_jellyfin_source() { # e2e_app_jellyfin_source <user> <password>
  local user=${1:-$MIGRATE_APPS_JF_USER} password=${2:-$MIGRATE_APPS_JF_PASSWORD}
  local out jf_seerr_key jf_maintainerr_key jf_user_id
  migrate_forward "$MIGRATE_LEGACY_NS" svc/jellyfin 8096 || return 1
  out=$(python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$user" "$password" \
    "${MIGRATE_APPS_LIBRARY}/Movies" "${MIGRATE_APPS_LIBRARY}/TV" <<'PY'
import http.client, json, sys, time, urllib.error, urllib.request

base, user, password, movies, tv = sys.argv[1:6]
AUTH = 'MediaBrowser Client="s5n-e2e", Device="e2e", DeviceId="e2e", Version="1.0.0"'

# The source's server answers a request while it is still starting and drops the
# connection, so a call that never reached an answer is asked again for a bounded
# minute (Jellyfin's own start). `retry` is off for a create: an answered request whose
# reply was lost would be made twice.
def call(path, body=None, token=None, method="GET", retry=True):
    headers = {"Authorization": AUTH + (', Token="%s"' % token if token else "")}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    for attempt in range(31):
        try:
            with urllib.request.urlopen(request, timeout=60) as resp:
                return resp.status, resp.read()
        except urllib.error.HTTPError as err:
            return err.code, err.read()
        except (urllib.error.URLError, http.client.HTTPException, ConnectionError, TimeoutError, OSError) as err:
            if not retry:
                raise
            if attempt == 30:
                sys.exit("%s %s never answered: %s" % (method, path, err))
            time.sleep(2)

def as_json(raw):
    return json.loads(raw) if raw and raw.strip() else None

for _ in range(150):
    code, raw = call("/System/Info/Public")
    if code == 200:
        break
    time.sleep(2)
else:
    sys.exit("jellyfin never answered /System/Info/Public")

for _ in range(60):
    code, _ = call("/Startup/User")
    if code == 200:
        break
    time.sleep(2)
else:
    sys.exit("jellyfin never offered its first user (%d)" % code)

for _ in range(60):
    code, raw = call("/Startup/User", {"Name": user, "Password": password}, method="POST")
    if code in (200, 204, 403):
        break
    time.sleep(2)
else:
    sys.exit("jellyfin refused to name its first user (%d): %r" % (code, raw[:200]))
call("/Startup/RemoteAccess", {"EnableRemoteAccess": True, "EnableAutomaticPortMapping": False}, method="POST")
call("/Startup/Complete", method="POST")

code, raw = call("/Users/AuthenticateByName", {"Username": user, "Pw": password}, method="POST")
if code != 200:
    sys.exit("jellyfin refused the account its wizard made (%d): %r" % (code, raw[:200]))
account = as_json(raw)
token = account["AccessToken"]

for name, kind, path in (("Movies", "movies", movies), ("TV", "tvshows", tv)):
    code, raw = call("/Library/VirtualFolders?name=%s&collectionType=%s&paths=%s&refreshLibrary=true"
                     % (name, kind, path), token=token, method="POST", retry=False)
    if code not in (200, 204):
        sys.exit("jellyfin refused the %s library (%d): %r" % (name, code, raw[:200]))

# One key per app that dials it, minted the way the chart's own Job mints one.
for app in ("seerr", "maintainerr"):
    call("/Auth/Keys?app=%s" % app, token=token, method="POST", retry=False)
code, raw = call("/Auth/Keys", token=token)
items = (as_json(raw) or {}).get("Items") or []
found = {}
for item in items:
    name = (item.get("AppName") or "").lower()
    if name in ("seerr", "maintainerr") and item.get("AccessToken"):
        found[name] = item["AccessToken"]
if len(found) != 2:
    sys.exit("jellyfin minted no key for %r: %r" % (sorted({"seerr", "maintainerr"} - set(found)), items))
print(found["seerr"], found["maintainerr"], account["User"]["Id"])
PY
  ) || { migrate_forward_stop; return 1; }
  migrate_forward_stop
  read -r jf_seerr_key jf_maintainerr_key jf_user_id <<<"$out"
  printf '%s\n' "$jf_seerr_key" >"$WORK/source/jellyfin-seerr.key"
  printf '%s\n' "$jf_maintainerr_key" >"$WORK/source/jellyfin-maintainerr.key"
  printf '%s\n' "$jf_user_id" >"$WORK/source/jellyfin-user-id"
  echo "  jellyfin: the wizard is complete, ${user} is its one account, Movies and TV are libraries"
}

# e2e_app_jellyfin_check <box password file>: the libraries the server adopted
# by path (a second one is a rewrite that missed), and the account the source had.
e2e_app_jellyfin_check() { # e2e_app_jellyfin_check <user> <password>
  local user=${1:-$MIGRATE_APPS_JF_USER} password=${2:-$MIGRATE_APPS_JF_PASSWORD} rc
  # The category a library directory is renamed onto comes from the Arr that names
  # it: a cell brings none, so its libraries stay under the names they had.
  local movies=/data/media/movies tv=/data/media/tv
  if ! $K -n "$NS" get svc sonarr >/dev/null 2>&1 && ! $K -n "$NS" get svc radarr >/dev/null 2>&1; then
    movies=/data/media/Movies tv=/data/media/TV
  fi
  # The stored paths first, from the database the rewriter edited, then the server
  # the account it kept signs in to.
  python3 - "$CONFIG_PATH/jellyfin/data/jellyfin.db" "$movies" "$tv" <<'PYJF'
import json, sqlite3, sys

db = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
movies, tv = sys.argv[2:4]
problems = []

def paths_in(value):
    """Every string in a column: a path, or the JSON blob a library keeps."""
    if not value:
        return []
    if value.lstrip().startswith(("{", "[")):
        try:
            doc = json.loads(value)
        except ValueError:
            return []
        out = []
        stack = [doc]
        while stack:
            item = stack.pop()
            if isinstance(item, str):
                out.append(item)
            elif isinstance(item, list):
                stack.extend(item)
            elif isinstance(item, dict):
                stack.extend(item.values())
        return out
    return [value]

rows = list(db.execute("SELECT Type, Name, Path, Data FROM BaseItems"))
libraries = {}
for kind, name, path, data in rows:
    # The source kept the library at /library; /data/media is the box's.
    for stored in paths_in(path) + paths_in(data):
        if stored == "/library" or stored.startswith("/library/"):
            problems.append(f"BaseItems.{name} still names the source's {stored}")
    if (kind or "").endswith("CollectionFolder"):
        try:
            locations = (json.loads(data or "{}") or {}).get("PhysicalLocationsList") or []
        except ValueError:
            locations = []
        # The library's own row under /config is the app's state, not media.
        media = [p for p in locations if not p.startswith("/config")]
        if media:
            libraries[name] = sorted(media)
want = {"Movies": [movies], "TV": [tv]}
for name, locations in want.items():
    got = libraries.get(name)
    if got != locations:
        problems.append(f"the {name} library is at {got}, want {locations}")
print(f"  jellyfin: the database's libraries are {libraries}")
if problems:
    sys.exit("\n  ".join(["jellyfin:"] + problems))
PYJF
  rc=$?
  [ "$rc" = 0 ] || return "$rc"
  migrate_forward "$NS" svc/jellyfin 8096 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$user" "$password" "$movies" "$tv" <<'PYJFAPI'
import json, sys, urllib.request

base, source_user, password, movies, tv = sys.argv[1:6]
AUTH = 'MediaBrowser Client="s5n-e2e", Device="e2e", DeviceId="e2e", Version="1.0.0"'

def call(path, body=None, token=None, method="GET"):
    headers = {"Authorization": AUTH + (', Token="%s"' % token if token else "")}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    with urllib.request.urlopen(request, timeout=60) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

token = call("/Users/AuthenticateByName", {"Username": source_user, "Pw": password}, method="POST")["AccessToken"]
users = [u.get("Name") for u in call("/Users", token=token)]
libraries = {l.get("Name"): sorted(l.get("Locations") or []) for l in call("/Library/VirtualFolders", token=token)}
print(f"  jellyfin: the server serves {libraries} to {users}")
problems = []
if source_user not in users:
    problems.append(f"the source's account {source_user!r} is gone: the server has {users}")
for name, want in (("Movies", [movies]), ("TV", [tv])):
    if libraries.get(name) != want:
        problems.append(f"the server serves {name} at {libraries.get(name)}, want {want}")
if problems:
    sys.exit("\n  ".join(["jellyfin:"] + problems))
PYJFAPI
  rc=$?
  migrate_forward_stop
  return "$rc"
}
