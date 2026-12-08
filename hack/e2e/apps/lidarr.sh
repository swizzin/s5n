# shellcheck shell=bash
# lidarr's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_lidarr_values <file>: the values block a cell switches lidarr on with.
e2e_app_lidarr_values() { # e2e_app_lidarr_values <file>
  cat >>"$1" <<'EOF'

apps:
  lidarr:
    enabled: true
EOF
}

# e2e_app_lidarr_source <src> <key out> <client id out>: the third Arr's state through
# its own API -- a root folder on the source's mount and, unless the client id is empty,
# a qBittorrent client whose music category is the one Lidarr defaults to. A cell's
# Arr seeds the root folder alone: its download client is the groups lane's.
e2e_app_lidarr_source() { # e2e_app_lidarr_source <src> <key out> <client id out>
  local src=${1:-${CELL_SRC:-}} keyout=${2:-$WORK/source/lidarr.key} idout=${3:-} key out
  key=$(migrate_apps_src_read_key "$src/var/data/lidarr/config.xml") ||
    { echo "the source lidarr wrote no <ApiKey>: the app never started"; return 1; }
  migrate_forward "$MIGRATE_LEGACY_NS" svc/lidarr 8686 || return 1
  out=$(python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/api/v1" "$key" \
    "qbittorrent.${MIGRATE_LEGACY_NS}" "$MIGRATE_QBIT_PORT" "$idout" <<'PY'
import json, sys, time, urllib.error, urllib.request

base, key, qbit_host, qbit_port, idout = sys.argv[1:6]

def api(path, body=None, method="GET"):
    headers = {"Content-Type": "application/json", "X-Api-Key": key}
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    try:
        with urllib.request.urlopen(request, timeout=60) as resp:
            raw = resp.read()
    except urllib.error.HTTPError as err:
        sys.exit(f"{method} {path} answered {err.code}: {err.read().decode('utf-8', 'replace')[:400]}")
    return json.loads(raw) if raw.strip() else None

for _ in range(120):
    try:
        api("/system/status")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("lidarr's API never answered")

quality = api("/qualityprofile")
metadata = api("/metadataprofile")
if not quality or not metadata:
    sys.exit("lidarr named no quality or metadata profile, and a root folder needs both")
folder = "/library/Music"
if not [f for f in api("/rootfolder") if f.get("path") == folder]:
    api("/rootfolder", {
        "name": "Music",
        "path": folder,
        "defaultQualityProfileId": quality[0]["id"],
        "defaultMetadataProfileId": metadata[0]["id"],
        "defaultMonitorOption": "all",
        "defaultNewItemMonitorOption": "all",
        "defaultTags": [],
        "isCalibreLibrary": False,
    }, "POST")

if not idout:
    print(key)
    raise SystemExit(0)

schema = api("/downloadclient/schema")
impl = next((e for e in schema if (e.get("implementation") or "").lower() == "qbittorrent"), None)
if impl is None:
    sys.exit("lidarr's download client schema has no qBittorrent")
fields = []
for field in impl.get("fields") or []:
    item = {"name": field["name"], "value": field.get("value")}
    name = field["name"].lower()
    if name == "host":
        item["value"] = qbit_host
    elif name == "port":
        item["value"] = int(qbit_port)
    elif name == "usessl":
        item["value"] = False
    elif name == "urlbase":
        item["value"] = ""
    elif name in ("username", "password"):
        # No credential, as migrate's own Arrs: the release's qBittorrent admits the
        # private ranges without a login, so a source that matches it adopts as it is.
        item["value"] = ""
    elif name == "musiccategory":
        # The one Lidarr's client defaults to (QBittorrentSettings.cs at v3.1.2.4902:
        # MusicCategory), which is the category its torrents are already in.
        item["value"] = "lidarr"
    fields.append(item)
body = {k: impl.get(k) for k in ("implementation", "implementationName", "configContract", "protocol", "priority", "enable")}
body["enable"] = True
body.update({"name": "qBT", "fields": fields, "tags": []})
created = api("/downloadclient?forceSave=true", body, "POST")
if not created or not created.get("id"):
    sys.exit(f"lidarr did not return the download client it created: {created!r}")
print(key, created["id"])
PY
  ) || { migrate_forward_stop; return 1; }
  migrate_forward_stop
  read -r key id <<<"$out"
  printf '%s\n' "$key" >"$keyout"
  if [ -n "${id:-}" ]; then
    printf '%s\n' "$id" >"$idout"
  fi
}

# e2e_app_lidarr_check <key file> <client id file>
e2e_app_lidarr_check() { # e2e_app_lidarr_check <key> <client id>
  local keyfile=${1:-$WORK/source/lidarr.key} idfile=${2:-} key rc
  local id_arg=""
  key=$(cat "$keyfile")
  migrate_forward "$NS" svc/lidarr 8686 || return 1
  if [ -n "$idfile" ]; then id_arg=$(cat "$idfile"); fi
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/lidarr/api/v1" "$key" \
    "$id_arg" <<'PY'
import json, sys, urllib.request

base, key, want_id = sys.argv[1:4]

def api(path):
    request = urllib.request.Request(base + path, headers={"X-Api-Key": key})
    with urllib.request.urlopen(request, timeout=30) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

folders = [f.get("path") for f in api("/rootfolder")]
if folders != ["/data/media/music"]:
    sys.exit(f"lidarr's root folders are {folders}, want ['/data/media/music']")
if not want_id:
    # A cell's Arr has no source download client: its root folder is the seed.
    print("  lidarr: root folder /data/media/music")
    raise SystemExit(0)
# A box that also runs SABnzbd has a second client, so this is the qBittorrent one
# the migration adopted, never a count.
clients = [c for c in api("/downloadclient")
           if (c.get("implementation") or "").lower() == "qbittorrent"]
if len(clients) != 1:
    sys.exit(f"lidarr has {len(clients)} qBittorrent clients ({[c.get('name') for c in clients]}), want exactly the one it was migrated with")
client = clients[0]
if str(client.get("id")) != str(want_id):
    sys.exit(f"lidarr's download client is id {client.get('id')}, and the source's was {want_id}: wiring created a second one instead of adopting the one the migration rewrote")
fields = {f["name"]: f.get("value") for f in client.get("fields") or []}
if client.get("name") != "qBT":
    sys.exit(f"lidarr's download client is named {client.get('name')!r}, want the operator's own qBT: the name is theirs and is never rewritten")
if fields.get("host") != "qbittorrent" or str(fields.get("port")) != "8080":
    sys.exit(f"lidarr's download client dials {fields.get('host')}:{fields.get('port')}, want the release's qbittorrent:8080")
if fields.get("musicCategory") != "lidarr":
    sys.exit(f"lidarr's download client downloads into {fields.get('musicCategory')!r}, want the category its torrents are in (lidarr), not the library's (music)")
if fields.get("useSsl") not in (False, None):
    sys.exit(f"lidarr's download client still asks for TLS: {fields.get('useSsl')!r}")
print(f"  lidarr: root folder /data/media/music, the source's client (id {client.get('id')}) at qbittorrent:8080, category lidarr")
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
