# shellcheck shell=bash
# nzbhydra2's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_nzbhydra2_values <file>: the values block a cell switches nzbhydra2 on with.
e2e_app_nzbhydra2_values() { # e2e_app_nzbhydra2_values <file>
  cat >>"$1" <<'EOF'

apps:
  nzbhydra2:
    enabled: true
EOF
}

# e2e_app_nzbhydra2_source <src> <key out>: the app's own API key and one
# configured indexer, written through its own config API, which is exactly what its
# UI does. The key comes from the API help the UI shows a person, because the file
# stores it obfuscated (SensitiveDataObfuscator at v9.4.0). Writing the config does
# not run a caps check, so the fixture contacts no site.
e2e_app_nzbhydra2_source() { # e2e_app_nzbhydra2_source <src> <key out>
  local src=${1:-${CELL_SRC:-}} keyout=${2:-$WORK/source/nzbhydra2.key}
  for _ in $(seq 1 180); do
    if [ -f "$src/var/data/nzbhydra2/nzbhydra.yml" ]; then break; fi
    sleep 1
  done
  migrate_forward "$MIGRATE_LEGACY_NS" svc/nzbhydra2 5076 || return 1
  if ! python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$keyout" <<'PY'
import http.cookiejar, json, sys, time, urllib.error, urllib.request

base, keyout = sys.argv[1:3]
jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def request(path, body=None, method="GET", headers=None):
    data = None if body is None else json.dumps(body).encode()
    req = urllib.request.Request(base + path, data=data, method=method, headers=headers or {})
    req.add_header("Accept", "application/json")
    if body is not None:
        req.add_header("Content-Type", "application/json")
    with opener.open(req, timeout=120) as resp:
        raw = resp.read()
    return resp.status, (json.loads(raw) if raw.strip() else None)

key = ""
for _ in range(120):
    try:
        _, help = request("/internalapi/config/apiHelp")
        key = (help or {}).get("apiKey") or ""
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        key = ""
    if key:
        break
    time.sleep(2)
if not key:
    sys.exit("nzbhydra2 never answered with an API key")

_, config = request("/internalapi/config")
if not isinstance(config, dict):
    sys.exit("nzbhydra2 answered its configuration with something that is not an object")
# The entry's keys are the ones v9.4.0 serializes (its own system test's
# instanceData/nzbhydra.yml), so the write is the app's own shape.
config.setdefault("indexers", []).append({
    "allCapsChecked": True,
    "apiKey": "fixture-key",
    "apiPath": None,
    "backend": "NEWZNAB",
    "binsearchOtherGroups": False,
    "categoryMapping": {"anime": 9090, "audiobook": None, "comic": None, "ebook": 7020,
                        "magazine": None, "categories": []},
    "color": None,
    "configComplete": True,
    "enabledCategories": [],
    "downloadLimit": None,
    "forbiddenWordPrefix": "DOUBLE_DASH",
    "state": "ENABLED",
    "enabledForSearchSource": "BOTH",
    "generalMinSize": None,
    "groupNames": [],
    "hitLimit": None,
    "hitLimitResetTime": None,
    "host": "http://indexer.example.test:8080",
    "lastError": None,
    "disabledUntil": None,
    "disabledLevel": 0,
    "disabledAt": None,
    "loadLimitOnRandom": None,
    "minSeeders": None,
    "name": "Mock1",
    "password": None,
    "customParameters": [],
    "preselect": True,
    "schedule": [],
    "score": 0,
    "searchModuleType": "NEWZNAB",
    "showOnSearch": True,
    "supportedSearchIds": ["IMDB"],
    "supportedSearchTypes": ["SEARCH"],
    "timeout": None,
    "username": None,
    "userAgent": None,
    "vipExpirationDate": None,
    "attributeWhitelist": [],
    "attributeWhitelistCategories": [],
})
token = next((c.value for c in jar if c.name == "HYDRA-XSRF-TOKEN"), "")
status, result = request("/internalapi/config", config, "PUT", {"X-XSRF-TOKEN": token})
if status != 200 or not isinstance(result, dict):
    sys.exit(f"nzbhydra2 answered {status} saving its configuration")
if result.get("errorMessages"):
    sys.exit(f"nzbhydra2 refused the configuration: {result.get('errorMessages')}")

for _ in range(60):
    _, saved = request("/internalapi/config")
    names = [i.get("name") for i in (saved or {}).get("indexers") or []]
    if names == ["Mock1"]:
        with open(keyout, "w") as f:
            f.write(key + "\n")
        print("  nzbhydra2: one configured indexer (Mock1) and its own key")
        break
    time.sleep(1)
else:
    sys.exit(f"nzbhydra2 never listed the indexer it saved: {names}")
PY
  then
    migrate_forward_stop
    return 1
  fi
  migrate_forward_stop
}

# e2e_app_nzbhydra2_check <key file>: the settings the chart seals on the box,
# the source's key, and the indexer the source had. Its own API is read through the
# app's URL base, which is the chart's.
e2e_app_nzbhydra2_check() { # e2e_app_nzbhydra2_check <key file>
  local key=${1:-$WORK/source/nzbhydra2.key} rc
  migrate_forward "$NS" svc/nzbhydra2 5076 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$key" <<'PY'
import json, sys, urllib.request

base, keyfile = sys.argv[1], sys.argv[2]
def get(path):
    with urllib.request.urlopen(base + path, timeout=30) as resp:
        return json.loads(resp.read())

help = get("/nzbhydra2/internalapi/config/apiHelp")
config = get("/nzbhydra2/internalapi/config")
main = config.get("main") or {}
auth = config.get("auth") or {}
problems = []
if (help.get("apiKey") or "") != open(keyfile).read().strip():
    problems.append("its API key is not the one the source had")
if main.get("port") != 5076:
    problems.append(f"main.port is {main.get('port')!r}, want the chart's 5076")
if main.get("urlBase") != "/nzbhydra2":
    problems.append(f"main.urlBase is {main.get('urlBase')!r}, want /nzbhydra2")
if auth.get("authType") != "NONE":
    problems.append(f"auth.authType is {auth.get('authType')!r}, want NONE: its own login would be a second one")
if main.get("updateCheckEnabled") is not False:
    problems.append(f"main.updateCheckEnabled is {main.get('updateCheckEnabled')!r}, want off")
names = [i.get("name") for i in config.get("indexers") or []]
if names != ["Mock1"]:
    problems.append(f"its indexers are {names}, want the one the source had")
print(f"  nzbhydra2: port {main.get('port')}, base {main.get('urlBase')}, auth {auth.get('authType')}, indexers {names}, its own login off, the source's key")
if problems:
    sys.exit("\n  ".join(["nzbhydra2:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
