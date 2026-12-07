# shellcheck shell=bash
# seerr's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_seerr_values <file>: the values block a cell switches seerr on with.
e2e_app_seerr_values() { # e2e_app_seerr_values <file>
  cat >>"$1" <<'EOF'

apps:
  seerr:
    enabled: true
EOF
}

# e2e_app_seerr_source <jellyfin key>: Seerr in Jellyfin mode, the way its setup
# page makes it -- a Jellyfin sign-in (which creates its first admin), the two Arrs,
# and an override rule over a root folder, the one row a fixture without metadata can
# make that carries a path.
e2e_app_seerr_source() { # e2e_app_seerr_source <jellyfin key>
  local jfkey=${1:-$(cat "$WORK/source/jellyfin-seerr.key" 2>/dev/null || true)}
  local jar="$WORK/source/seerr.jar" rc
  if [ -z "$jfkey" ]; then
    # A cell brings Plex, Seerr's other server: its first admin is a Plex sign-in
    # through a browser, and a claim token authenticates the server rather than an
    # account. So the state is the settings the app wrote, edited after it stops; the
    # Plex it names is the release's own.
    printf 'plex\n' >"$WORK/source/seerr.status"
    echo "  seerr: Plex mode, with no admin sign-in this fixture can make"
    return 0
  fi
  printf 'jellyfin\n' >"$WORK/source/seerr.status"
  : >"$jar"
  migrate_forward "$MIGRATE_LEGACY_NS" svc/seerr 5055 || return 1
  MIGRATE_SEERR_JAR="$jar" python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$MIGRATE_APPS_JF_USER" \
    "$MIGRATE_APPS_JF_PASSWORD" "$jfkey" "$MIGRATE_LEGACY_NS" <<'PY'
import http.cookiejar, json, os, sys, time, urllib.error, urllib.request

base, user, password, jfkey, ns = sys.argv[1:6]
jar = http.cookiejar.MozillaCookieJar(os.environ["MIGRATE_SEERR_JAR"])
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def api(path, body=None, method="GET"):
    data, headers = None, {}
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + "/api/v1" + path, data=data, headers=headers, method=method)
    try:
        with opener.open(request, timeout=120) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as err:
        sys.exit(f"{method} {path} answered {err.code}: {err.read().decode('utf-8', 'replace')[:400]}")
    return json.loads(raw) if raw.strip() else None

for _ in range(120):
    try:
        api("/settings/public")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("seerr never answered")

# The setup page's own call: it dials Jellyfin, creates the first admin and records
# mediaServerType=2 in settings.json.
owner = api("/auth/jellyfin", {
    "username": user, "password": password,
    "hostname": "jellyfin.%s" % ns, "port": 8096, "urlBase": "", "useSsl": False, "serverType": 2,
}, "POST")
if not owner or owner.get("id") != 1:
    sys.exit(f"seerr did not make the first user an admin: {owner!r}")
jar.save(ignore_discard=True, ignore_expires=True)

# The Arrs at the source's own Services. Seerr keeps these bodies as its settings and
# asks nothing of a live Arr, so the fixture needs no reachable one to save them.
api("/settings/radarr", {
    "name": "Radarr", "hostname": "radarr.%s" % ns, "port": 7878,
    "apiKey": "source-radarr-key", "useSsl": False, "baseUrl": "",
    "activeProfileId": 1, "activeProfileName": "HD", "activeDirectory": "/library/Movies",
    "is4k": False, "minimumAvailability": "released", "isDefault": True,
    "syncEnabled": True, "preventSearch": False, "tags": [],
}, "POST")
api("/settings/sonarr", {
    "name": "Sonarr", "hostname": "sonarr.%s" % ns, "port": 8989,
    "apiKey": "source-sonarr-key", "useSsl": False, "baseUrl": "",
    "activeProfileId": 1, "activeProfileName": "HD", "activeDirectory": "/library/TV",
    "is4k": False, "enableSeasonFolders": True, "isDefault": True,
    "syncEnabled": True, "preventSearch": False, "tags": [],
}, "POST")
api("/overrideRule", {"users": "1", "rootFolder": "/library/Movies", "radarrServiceId": 0}, "POST")
# The setup page's last step: a Seerr nobody finished is one the install refuses to
# treat as the person's.
api("/settings/initialize", {}, "POST")
public = api("/settings/public")
if not public or not public.get("initialized") or public.get("mediaServerType") != 2:
    sys.exit(f"seerr is not set up against Jellyfin: {public!r}")
PY
  rc=$?
  migrate_forward_stop
  [ "$rc" = 0 ] || return 1
  echo "  seerr: set up against the source Jellyfin, both Arrs at the source's Services, one override rule"
}

# e2e_app_seerr_after_stop: a Plex-mode source has no admin to write with, so its
# settings are edited in the file the app wrote -- the same file the rewriter edits.
e2e_app_seerr_after_stop() {
  [ "$(cat "$WORK/source/seerr.status" 2>/dev/null || true)" = plex ] || return 0
  local file="${CELL_SRC}/var/data/seerr/settings.json"
  for _ in $(seq 1 60); do
    [ -s "$file" ] && break
    sleep 1
  done
  [ -f "$file" ] || { echo "the source seerr wrote no settings.json"; return 1; }
  python3 - "$file" <<'PY'
import json, sys

path = sys.argv[1]
with open(path, encoding="utf-8") as fh:
    doc = json.load(fh)
main = doc.setdefault("main", {})
main["mediaServerType"] = 1
main["initialized"] = True
main["apiKey"] = main.get("apiKey") or "seerr-source-key"
doc["plex"] = {"name": "Plex", "ip": "plex", "port": 32400, "useSsl": False, "libraries": []}
with open(path, "w", encoding="utf-8") as fh:
    json.dump(doc, fh, indent=2)
print("  seerr: Plex mode and initialized, its Plex at the release's name")
PY
}

# e2e_app_seerr_check: the app answers, its settings name the release's Services
# with the chart's bases, and its root folder followed the Arr it belongs to. Seerr's
# settings API needs a Seerr admin session and the box signs people in through its
# Jellyfin, so the state is read from the files the app itself wrote.
e2e_app_seerr_check() { # e2e_app_seerr_check
  local rc
  if [ "$(cat "$WORK/source/seerr.status" 2>/dev/null || true)" = plex ]; then
    migrate_forward "$NS" svc/seerr 5055 || return 1
    python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$CONFIG_PATH/seerr" <<'PYPLEX'
import json, sys, urllib.request

base, config = sys.argv[1:3]
with urllib.request.urlopen(base + "/api/v1/status", timeout=30) as resp:
    status = json.loads(resp.read() or b"{}")
if not status.get("version"):
    sys.exit("seerr does not answer its own status: %r" % (status,))
with open(config + "/settings.json", encoding="utf-8") as fh:
    settings = json.load(fh)
problems = []
if settings.get("main", {}).get("mediaServerType") != 1:
    problems.append("mediaServerType is %r, want 1 (Plex)" % settings.get("main", {}).get("mediaServerType"))
if settings.get("main", {}).get("initialized") is not True:
    problems.append("the instance is not initialized: the migration dropped the settings it carried")
plex = settings.get("plex") or {}
if plex.get("ip") != "plex" or int(plex.get("port") or 0) != 32400:
    problems.append("plex is %r:%r, want the release's plex:32400" % (plex.get("ip"), plex.get("port")))
print("  seerr: Plex mode, initialized, its Plex at the release's plex:32400")
if problems:
    sys.exit("\n  ".join(["seerr:"] + problems))
PYPLEX
    rc=$?
    migrate_forward_stop
    return "$rc"
  fi
  migrate_forward "$NS" svc/seerr 5055 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$CONFIG_PATH/seerr" <<'PY'
import json, sqlite3, sys, urllib.request

base, config = sys.argv[1:3]
with urllib.request.urlopen(base + "/api/v1/status", timeout=30) as resp:
    status = json.loads(resp.read() or b"{}")
if not status.get("version"):
    sys.exit(f"seerr does not answer its own status: {status!r}")

settings = json.load(open(config + "/settings.json"))
problems = []
for name, host, port in (("radarr", "radarr", 7878), ("sonarr", "sonarr", 8989)):
    rows = settings.get(name) or []
    if len(rows) != 1:
        problems.append(f"{name}: {len(rows)} entries, want the one it was migrated with")
        continue
    row = rows[0]
    if row.get("hostname") != host or int(row.get("port") or 0) != port:
        problems.append(f"{name} dials {row.get('hostname')}:{row.get('port')}, want {host}:{port}")
    if (row.get("baseUrl") or "").rstrip("/") != "/" + name:
        problems.append(f"{name} baseUrl is {row.get('baseUrl')!r}, want the chart's /{name}")
    if row.get("useSsl") not in (False, None):
        problems.append(f"{name} useSsl is {row.get('useSsl')!r}")
    print(f"  seerr: {name} -> {row.get('hostname')}:{row.get('port')}{row.get('baseUrl') or ''}")
jellyfin = settings.get("jellyfin") or {}
if jellyfin.get("ip") != "jellyfin" or int(jellyfin.get("port") or 0) != 8096:
    problems.append(f"jellyfin is {jellyfin.get('ip')}:{jellyfin.get('port')}, want the release's jellyfin:8096")
if settings.get("main", {}).get("mediaServerType") != 2:
    problems.append(f"mediaServerType is {settings.get('main', {}).get('mediaServerType')!r}, want 2 (Jellyfin)")

db = sqlite3.connect("file:%s/db/db.sqlite3?mode=ro" % config, uri=True)
rows = list(db.execute("SELECT id, rootFolder, radarrServiceId FROM override_rule"))
if len(rows) != 1:
    problems.append(f"{len(rows)} override rules, want the one the source had")
for row in rows:
    if row[1] != "/data/media/movies":
        problems.append(f"override rule {row[0]} rootFolder is {row[1]!r}, want /data/media/movies (the Arr's category)")
print(f"  seerr: mediaServerType 2 (Jellyfin), override rule {rows}")
if problems:
    sys.exit("\n  ".join(["seerr:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
