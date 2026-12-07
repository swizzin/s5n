# shellcheck shell=bash
# prowlarr's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_prowlarr_values <file>: the values block a cell switches prowlarr on with.
e2e_app_prowlarr_values() { # e2e_app_prowlarr_values <file>
  cat >>"$1" <<'EOF'

apps:
  prowlarr:
    enabled: true
EOF
}

# e2e_app_prowlarr_source <src> <key out> <sonarr key> <radarr key> <lidarr key>:
# the source Prowlarr's applications, one per Arr at the source's own Service, each
# saved through Prowlarr's own validation -- which dials the Arr and syncs its
# indexers, so the rows the migration rewrites are real ones. An Arr whose key is
# empty is not in this cell, so it is not seeded: the cross-app wiring is the groups
# lane's.
e2e_app_prowlarr_source() { # e2e_app_prowlarr_source <src> <key out> <sonarr> <radarr> <lidarr>
  local src=${1:-${CELL_SRC:-}} keyout=${2:-$WORK/source/prowlarr.key} key out
  local sonarr=${3:-$(cat "$WORK/source/sonarr.key" 2>/dev/null || true)}
  local radarr=${4:-$(cat "$WORK/source/radarr.key" 2>/dev/null || true)}
  local lidarr=${5:-$(cat "$WORK/source/lidarr.key" 2>/dev/null || true)}
  key=$(migrate_apps_src_read_key "$src/var/data/prowlarr/config.xml") ||
    { echo "the source prowlarr wrote no <ApiKey>: the app never started"; return 1; }
  migrate_forward "$MIGRATE_LEGACY_NS" svc/prowlarr 9696 || return 1
  out=$(python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$key" "$WORK/source" \
    "prowlarr.${MIGRATE_LEGACY_NS}" "$sonarr" "$radarr" "$lidarr" <<'PY'
import json, os, sys, time, urllib.error, urllib.request

base, key, work, prowlarr_host, sonarr_key, radarr_key, lidarr_key = sys.argv[1:8]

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
        api("/api/v1/system/status")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("prowlarr's API never answered")

apps = [
    ("Sonarr", "sonarr", 8989, sonarr_key, [5000, 5010, 5020, 5030, 5040, 5045, 5050, 5060]),
    ("Radarr", "radarr", 7878, radarr_key, [2000, 2010, 2020, 2030, 2040, 2045, 2050, 2060]),
    ("Lidarr", "lidarr", 8686, lidarr_key, [3000, 3010, 3020, 3030, 3040]),
]
apps = [row for row in apps if row[3]]
schema = {row["implementation"]: row for row in api("/api/v1/applications/schema")}
for implementation, host, port, arr_key, categories in apps:
    if implementation not in schema:
        sys.exit(f"prowlarr has no {implementation} application schema: {sorted(schema)}")
    fields = []
    for field in schema[implementation].get("fields") or []:
        item = {"name": field["name"], "value": field.get("value")}
        if field["name"] == "prowlarrUrl":
            item["value"] = "http://%s:9696" % prowlarr_host
        elif field["name"] == "baseUrl":
            item["value"] = "http://%s:%d" % (host, port)
        elif field["name"] == "apiKey":
            item["value"] = arr_key
        elif field["name"] == "syncCategories":
            item["value"] = categories
        fields.append(item)
    body = {
        "name": implementation,
        "implementation": implementation,
        "implementationName": schema[implementation].get("implementationName"),
        "configContract": schema[implementation].get("configContract"),
        "syncLevel": "fullSync",
        "fields": fields,
        "tags": [],
    }
    created = api("/api/v1/applications?forceSave=true", body, "POST")
    if not created or not created.get("id"):
        sys.exit(f"prowlarr did not return the {implementation} application it created: {created!r}")
    with open(os.path.join(work, "prowlarr-%s.app-id" % implementation.lower()), "w") as fh:
        fh.write(str(created["id"]))
    print("  prowlarr: %s application %s at http://%s:%d" % (implementation, created["id"], host, port), file=sys.stderr)
print(key)
PY
  ) || { migrate_forward_stop; return 1; }
  migrate_forward_stop
  printf '%s\n' "$out" >"$keyout"
}

# e2e_app_prowlarr_check <key file>
e2e_app_prowlarr_check() { # e2e_app_prowlarr_check <key>
  local keyfile=${1:-$WORK/source/prowlarr.key} key rc
  key=$(cat "$keyfile")
  migrate_forward "$NS" svc/prowlarr 9696 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/prowlarr/api/v1" "$key" "$WORK/source" <<'PY'
import json, os, sys, urllib.request

base, key, work = sys.argv[1:4]

def api(path):
    request = urllib.request.Request(base + path, headers={"X-Api-Key": key})
    with urllib.request.urlopen(request, timeout=30) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

rows = api("/applications")
# The applications the source kept: a cell brings no Arr, so its Prowlarr has none.
want = {"Sonarr": "http://sonarr:8989/sonarr", "Radarr": "http://radarr:7878/radarr", "Lidarr": "http://lidarr:8686/lidarr"}
want = {name: host for name, host in want.items()
        if os.path.exists(os.path.join(work, "prowlarr-%s.app-id" % name.lower()))}
if len(rows) != len(want):
    sys.exit(f"prowlarr has {len(rows)} applications ({[r.get('name') for r in rows]}), want the {len(want)} it was migrated with")
problems = []
for row in rows:
    fields = {f["name"]: f.get("value") for f in row.get("fields") or []}
    name = row.get("name")
    host = want.get(name)
    if host is None:
        problems.append(f"{name!r} is an application the source did not have")
        continue
    try:
        with open(os.path.join(work, "prowlarr-%s.app-id" % name.lower())) as fh:
            source_id = fh.read().strip()
    except OSError:
        source_id = ""
    if source_id and str(row.get("id")) != source_id:
        problems.append(f"{name}: id {row.get('id')}, and the source's was {source_id}: wiring created a second application")
    if (fields.get("baseUrl") or "").rstrip("/") != host:
        problems.append(f"{name}: baseUrl {fields.get('baseUrl')!r}, want {host!r}")
    if (fields.get("prowlarrUrl") or "").rstrip("/") != "http://prowlarr:9696/prowlarr":
        problems.append(f"{name}: prowlarrUrl {fields.get('prowlarrUrl')!r}, want the release's own address")
    if row.get("syncLevel") != "fullSync":
        problems.append(f"{name}: syncLevel {row.get('syncLevel')!r}, want fullSync as the source had it")
    print(f"  prowlarr: {name} (id {row.get('id')}) -> {fields.get('baseUrl')}")
if problems:
    sys.exit("\n  ".join(["prowlarr:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
