# shellcheck shell=bash
# netronome's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_netronome_values <file>: the values block a cell switches netronome on with.
e2e_app_netronome_values() { # e2e_app_netronome_values <file>
  cat >>"$1" <<'EOF'

apps:
  netronome:
    enabled: true
EOF
}

# e2e_app_netronome_source <out>: one account, one saved iperf server and one
# schedule, through the app's own API and its own login. The values the check reads
# back afterwards are written to <out>.
# e2e_app_netronome_before_start: its own config.toml, at the path its image looks in
# first, with its login on: the migration carries the database beside it and the chart
# writes the file.
e2e_app_netronome_before_start() {
  local dir="${CELL_SRC}/var/data/netronome/.config/netronome"
  mkdir -p "$dir"
  cat >"$dir/config.toml" <<'EOF'
check_for_updates = false

[database]
type = "sqlite"
path = "netronome.db"

[server]
host = "0.0.0.0"
port = 7575
base_url = "/"

[auth]
whitelist = []
trusted_proxies = []
EOF
  printf 's5n e2e: this config directory was the source install\n' >"$dir/.s5n-e2e-source"
}

e2e_app_netronome_source() { # e2e_app_netronome_source <out>
  local out=${1:-$WORK/source/netronome.json}
  migrate_forward "$MIGRATE_LEGACY_NS" svc/netronome 7575 || return 1
  if ! python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$out" <<'PY'
import http.cookiejar, json, sys, time, urllib.error, urllib.request

base, out = sys.argv[1:3]
user, password = "sourceuser", "netronome-source-password"
jar = http.cookiejar.CookieJar()
opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(jar))

def api(path, body=None, method="GET"):
    headers = {} if body is None else {"Content-Type": "application/json"}
    data = None if body is None else json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    with opener.open(request, timeout=60) as resp:
        raw = resp.read()
    return json.loads(raw) if raw.strip() else None

for _ in range(120):
    try:
        api("/api/auth/status")
        break
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("netronome's API never answered")

api("/api/auth/register", {"username": user, "password": password}, "POST")
# The source's login is on (its whitelist is empty), so the rest needs a session.
api("/api/auth/login", {"username": user, "password": password}, "POST")
api("/api/iperf/servers", {"name": "source iperf", "host": "iperf.example.test", "port": 5201}, "POST")
schedule = api("/api/schedules", {
    "serverIds": [],
    "interval": "6h",
    "enabled": True,
    "options": {
        "enableDownload": True,
        "enableUpload": True,
        "enablePacketLoss": False,
        "enablePing": True,
        "enableJitter": False,
        "useIperf": True,
        "serverHost": "iperf.example.test",
        "serverName": "source iperf",
        "isPublicServer": False,
    },
}, "POST")
if not schedule or not schedule.get("id"):
    sys.exit(f"netronome did not return the schedule it created: {schedule!r}")
with open(out, "w") as fh:
    json.dump({"user": user, "schedule": schedule["id"], "interval": "6h",
               "host": "iperf.example.test"}, fh)
print(f"  netronome: account {user}, schedule {schedule['id']} every 6h against iperf.example.test")
PY
  then
    migrate_forward_stop
    return 1
  fi
  migrate_forward_stop
}

# e2e_app_netronome_check <seeded>: the box answers with the source's account,
# schedule and saved server, and with no login of its own, though the accounts that
# asked for one are still in the database.
e2e_app_netronome_check() { # e2e_app_netronome_check <seeded.json>
  local rc
  migrate_forward "$NS" svc/netronome 7575 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$CONFIG_PATH/netronome" "${1:-$WORK/source/netronome.json}" <<'PY'
import json, os, sqlite3, sys, urllib.request

base, config, seeded = sys.argv[1:4]
want = json.load(open(seeded))
problems = []

def get(path):
    with urllib.request.urlopen(base + "/netronome" + path, timeout=60) as resp:
        return json.loads(resp.read() or b"null")

# No session and no cookie: the box's config covers every address in its
# whitelist, which is how its own login is off (internal/server/auth.go:606).
who = get("/api/auth/user")
if (who or {}).get("user", {}).get("username") != "whitelisted":
    problems.append(f"the box asks for a login: {who!r}")

schedules = get("/api/schedules")
rows = [s for s in schedules or [] if s.get("id") == want["schedule"]]
if not rows:
    problems.append(f"schedules are {[s.get('id') for s in schedules or []]}, want the source's {want['schedule']}")
else:
    row = rows[0]
    got = (row.get("interval"), (row.get("options") or {}).get("serverHost"))
    if got != (want["interval"], want["host"]):
        problems.append(f"the schedule is {got!r}, want {(want['interval'], want['host'])!r}")
    else:
        print(f"  netronome: schedule {row['id']} every {got[0]} against {got[1]}, with no login asked")

# The chart owns config.toml, and its init container writes it as the app's user:
# the source's file is gone and the box's listen address, prefix and login are there.
conf = os.path.join(config, "config.toml")
try:
    text = open(conf).read()
except OSError as err:
    problems.append(f"the chart's config.toml is not on the config claim: {err}")
else:
    for needle in ('base_url = "/netronome"', 'path = "/config/netronome.db"',
                   'whitelist = ["0.0.0.0/0", "::/0"]'):
        if needle not in text:
            problems.append(f"the config claim's config.toml does not hold {needle!r}")
    print("  netronome: the config claim holds the chart's config.toml")

db = sqlite3.connect("file:%s?mode=ro" % os.path.join(config, "netronome.db"), uri=True)
accounts = [row[0] for row in db.execute("SELECT username FROM users")]
if accounts != [want["user"]]:
    problems.append(f"accounts are {accounts}, want the source's {want['user']!r}")
else:
    print(f"  netronome: the carried database holds {want['user']!r}")
for table, want_n in (("schedules", 1), ("saved_iperf_servers", 1)):
    n = db.execute("SELECT count(*) FROM %s" % table).fetchone()[0]
    if n != want_n:
        problems.append(f"{table} holds {n} rows, want the source's {want_n}")
if problems:
    sys.exit("\n  ".join(["netronome:"] + problems))
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
