# shellcheck shell=bash
# emby's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_emby_values <file>: the values block a cell switches emby on with.
e2e_app_emby_values() { # e2e_app_emby_values <file>
  cat >>"$1" <<'EOF'

apps:
  emby:
    enabled: true
EOF
}

# e2e_app_emby_source <user> <password>: the first-run wizard through Emby's own
# API and a Movies library over the source's media path. The scan matters: the paths
# the migration rewrites are the rows it writes, so a library nothing was scanned into
# would prove less.
e2e_app_emby_source() { # e2e_app_emby_source <user> <password>
  local user=${1:-$MIGRATE_APPS_EMBY_USER} password=${2:-$MIGRATE_APPS_EMBY_PASSWORD} rc
  migrate_forward "$MIGRATE_LEGACY_NS" svc/emby 8096 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$user" "$password" \
    "${MIGRATE_APPS_LIBRARY}/Movies" <<'PY'
import json, sys, time, urllib.error, urllib.parse, urllib.request

base, user, password, movies = sys.argv[1:5]
AUTH = 'MediaBrowser Client="s5n-e2e", Device="e2e", DeviceId="e2e-emby", Version="1.0.0"'

def call(path, body=None, token=None, method="GET"):
    headers = {"Authorization": AUTH + (', Token="%s"' % token if token else "")}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + "/emby" + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            return resp.status, resp.read()
    except urllib.error.HTTPError as err:
        return err.code, err.read()

def as_json(raw):
    return json.loads(raw) if raw and raw.strip() else None

for _ in range(150):
    code, _ = call("/System/Info/Public")
    if code == 200:
        break
    time.sleep(2)
else:
    sys.exit("emby never answered /emby/System/Info/Public")

for _ in range(60):
    code, raw = call("/Startup/Configuration")
    if code == 200:
        break
    time.sleep(2)
else:
    sys.exit("emby never offered its configuration (%d)" % code)
code, raw = call("/Startup/Configuration", as_json(raw), method="POST")
if code not in (200, 204):
    sys.exit("emby refused its configuration (%d): %r" % (code, raw[:200]))
for _ in range(60):
    code, raw = call("/Startup/User", {"Name": user, "Password": password}, method="POST")
    if code in (200, 204, 403):
        break
    time.sleep(2)
else:
    sys.exit("emby refused to name its first user (%d): %r" % (code, raw[:200]))
call("/Startup/RemoteAccess", {"EnableRemoteAccess": True, "EnableAutomaticPortMapping": False}, method="POST")
call("/Startup/Complete", method="POST")

code, raw = call("/Users/AuthenticateByName", {"Username": user, "Pw": password}, method="POST")
if code != 200:
    sys.exit("emby refused the account its wizard made (%d): %r" % (code, raw[:200]))
token = as_json(raw)["AccessToken"]

query = urllib.parse.urlencode({"name": "Movies", "collectionType": "movies",
                                "paths": movies, "refreshLibrary": "true"})
code, raw = call("/Library/VirtualFolders?" + query, token=token, method="POST")
if code not in (200, 204):
    sys.exit("emby refused the Movies library (%d): %r" % (code, raw[:200]))

for _ in range(120):
    code, raw = call("/Items?Recursive=true&IncludeItemTypes=Movie", token=token)
    if code == 200 and (as_json(raw) or {}).get("TotalRecordCount"):
        break
    time.sleep(2)
else:
    sys.exit("emby scanned no movie out of %r" % movies)
PY
  rc=$?
  migrate_forward_stop
  [ "$rc" = 0 ] || return "$rc"
  echo "  emby: the wizard is complete, ${user} is its one account, Movies is a library over ${MIGRATE_APPS_LIBRARY}/Movies"
}

# e2e_app_emby_check: the library the database holds, and the server it belongs
# to -- the rewritten paths in data/library.db, then the account the source had, which
# the box's own wizard must not have replaced.
e2e_app_emby_check() { # e2e_app_emby_check <user> <password>
  local user=${1:-$MIGRATE_APPS_EMBY_USER} password=${2:-$MIGRATE_APPS_EMBY_PASSWORD} rc
  # The category a library directory is renamed onto comes from the Arr that names
  # it: a cell brings none, so its library stays under the name it had.
  local movie=/data/media/movies
  if ! $K -n "$NS" get svc radarr >/dev/null 2>&1; then movie=/data/media/Movies; fi
  python3 - "$CONFIG_PATH/emby/data/library.db" "$movie" <<'PYEB'
import json, sqlite3, sys

db = sqlite3.connect("file:%s?mode=ro" % sys.argv[1], uri=True)
movie = sys.argv[2]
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
        out, stack = [], [doc]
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

for name, path in db.execute("SELECT Name, Path FROM MediaItems WHERE Path IS NOT NULL"):
    # The source kept the library at /library; /data/media is the box's.
    for stored in paths_in(path):
        if stored == "/library" or stored.startswith("/library/"):
            problems.append(f"MediaItems.{name} still names the source's {stored}")
libraries = {}
for name, value in db.execute(
        "SELECT i.Name, e.Value FROM MediaItems i"
        " JOIN ItemExtradata e ON e.ItemId = i.Id"
        " JOIN ItemExtradataTypes t ON t.ExtradataTypeId = e.ExtradataTypeId"
        " WHERE t.Name = 'LibraryOptions'"):
    roots = sorted(p.get("Path") or "" for p in (json.loads(value).get("PathInfos") or []))
    # The library's own row under /config is the app's state, not media.
    libraries[name] = [p for p in roots if not p.startswith("/config")]
want = {"Movies": [movie]}
for name, roots in want.items():
    if libraries.get(name) != roots:
        problems.append(f"the {name} library's options are at {libraries.get(name)}, want {roots}")
print(f"  emby: the database's libraries are {libraries}")
if problems:
    sys.exit("\n  ".join(["emby:"] + problems))
PYEB
  rc=$?
  [ "$rc" = 0 ] || return "$rc"
  # The chart's wizard container ran and found the source's wizard complete: the one
  # thing that could have replaced the source's accounts and libraries.
  emby_init_log=$($K -n "$NS" logs emby-0 -c startup-wizard 2>/dev/null || true)
  case "$emby_init_log" in
    *"startup wizard: already complete"*) ;;
    *) echo "Emby's startup-wizard did not find the source's wizard complete: ${emby_init_log:-no log}" ; return 1 ;;
  esac
  migrate_forward "$NS" svc/emby 8096 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$user" "$password" "$movie" <<'PYEBAPI'
import json, sys, urllib.error, urllib.request

base, source_user, password, movie = sys.argv[1:5]
AUTH = 'MediaBrowser Client="s5n-e2e", Device="e2e", DeviceId="e2e-emby", Version="1.0.0"'

def call(path, body=None, token=None, method="GET"):
    headers = {"Authorization": AUTH + (', Token="%s"' % token if token else "")}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + "/emby" + path, data=data, headers=headers, method=method)
    with urllib.request.urlopen(request, timeout=60) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

token = call("/Users/AuthenticateByName", {"Username": source_user, "Pw": password}, method="POST")["AccessToken"]
users = [u.get("Name") for u in call("/Users", token=token)]
libraries = {l.get("Name"): sorted(l.get("Locations") or []) for l in call("/Library/VirtualFolders", token=token)}
print(f"  emby: the server serves {libraries} to {users}")
problems = []
# The source's one account, and no account box's init container would have named: a
# reset would have taken the password this signed in with, too.
if users != [source_user]:
    problems.append(f"the accounts are {users}, want only the source's {source_user!r}")
for name, want in (("Movies", [movie]),):
    if libraries.get(name) != want:
        problems.append(f"the server serves {name} at {libraries.get(name)}, want {want}")
if problems:
    sys.exit("\n  ".join(["emby:"] + problems))
PYEBAPI
  rc=$?
  migrate_forward_stop
  return "$rc"
}
