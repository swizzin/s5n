# shellcheck shell=bash
# bazarr's migrate-apps seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_bazarr_source <src> <key out> <sonarr key> <radarr key>: the two Arrs
# Bazarr reads and the path mapping of each, through the settings page's own request
# (api/system/settings, save_settings). The app writes config.yaml itself; the sync
# the save starts is what fills its database, so the file is what the check reads.
e2e_app_bazarr_source() { # e2e_app_bazarr_source <src> <key out> <sonarr> <radarr>
  local src=$1 keyout=$2 sonarr=$3 radarr=$4 key
  for _ in $(seq 1 180); do
    key=$(sed -n 's/^  apikey: //p' "$src/var/data/bazarr/config/config.yaml" 2>/dev/null | head -1)
    [ -n "$key" ] && break
    sleep 1
  done
  [ -n "${key:-}" ] || { echo "the source bazarr wrote no api key: the app never started"; return 1; }
  printf '%s\n' "$key" >"$keyout"
  migrate_forward "$MIGRATE_LEGACY_NS" svc/bazarr 6767 || return 1
  # The save's own sync can outlive the request, and Bazarr writes the file before it
  # starts one, so the answer is not trusted and the file is polled for.
  curl -sS -o /dev/null --max-time 150 -H "X-API-KEY: ${key}" -X POST \
    --data-urlencode "settings-sonarr-ip=sonarr.${MIGRATE_LEGACY_NS}" \
    --data-urlencode "settings-sonarr-port=8989" \
    --data-urlencode "settings-sonarr-apikey=${sonarr}" \
    --data-urlencode "settings-sonarr-base_url=/" \
    --data-urlencode "settings-general-use_sonarr=true" \
    --data-urlencode "settings-radarr-ip=radarr.${MIGRATE_LEGACY_NS}" \
    --data-urlencode "settings-radarr-port=7878" \
    --data-urlencode "settings-radarr-apikey=${radarr}" \
    --data-urlencode "settings-radarr-base_url=/" \
    --data-urlencode "settings-general-use_radarr=true" \
    --data-urlencode "settings-general-path_mappings=${MIGRATE_APPS_LIBRARY}/TV,${MIGRATE_APPS_BAZARR_MEDIA}/TV" \
    --data-urlencode "settings-general-path_mappings_movie=${MIGRATE_APPS_LIBRARY}/Movies,${MIGRATE_APPS_BAZARR_MEDIA}/Movies" \
    "http://127.0.0.1:${MIGRATE_PF_PORT}/api/system/settings" 2>/dev/null || true
  migrate_forward_stop
  for _ in $(seq 1 60); do
    if python3 - "$src/var/data/bazarr/config/config.yaml" <<'PY'
import sys, yaml
d = yaml.safe_load(open(sys.argv[1])) or {}
sonarr, radarr = d.get("sonarr") or {}, d.get("radarr") or {}
mappings = d.get("general") or {}
ok = (sonarr.get("port") == 8989 and radarr.get("port") == 7878
      and bool(sonarr.get("apikey")) and bool(radarr.get("apikey"))
      and mappings.get("path_mappings") and mappings.get("path_mappings_movie"))
raise SystemExit(0 if ok else 1)
PY
    then
      echo "  bazarr: reads sonarr and radarr at the source's Services, with a mapping for each"
      return 0
    fi
    sleep 1
  done
  echo "the source bazarr never wrote the two Arr connections into its config.yaml"
  return 1
}

# e2e_app_bazarr_check <key file>: the two Arr addresses the file holds, and the
# path mappings the rewrite collapses -- on the box both apps read one /data.
e2e_app_bazarr_check() { # e2e_app_bazarr_check <key>
  local key rc
  key=$(cat "$1")
  migrate_forward "$NS" svc/bazarr 6767 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/bazarr" "$key" <<'PY'
import json, sys, urllib.request

base, key = sys.argv[1:3]
request = urllib.request.Request(base + "/api/system/settings", headers={"X-API-KEY": key})
with urllib.request.urlopen(request, timeout=30) as resp:
    settings = json.loads(resp.read() or b"{}")

problems = []
for side, port, host in (("sonarr", 8989, "sonarr"), ("radarr", 7878, "radarr")):
    section = settings.get(side) or {}
    if section.get("ip") != host:
        problems.append(f"{side}.ip is {section.get('ip')!r}, want the release's {host!r}")
    if int(section.get("port") or 0) != port:
        problems.append(f"{side}.port is {section.get('port')!r}, want {port}")
    base_url = (section.get("base_url") or "/").rstrip("/") or "/"
    if base_url != "/" + side:
        problems.append(f"{side}.base_url is {section.get('base_url')!r}, want the chart's /{side}")
    if section.get("ssl") not in (False, None):
        problems.append(f"{side}.ssl is {section.get('ssl')!r}: a pod calling a pod needs no TLS")
    print(f"  bazarr: {side} -> {section.get('ip')}:{section.get('port')}{section.get('base_url')} (ssl {section.get('ssl')})")
general = settings.get("general") or {}
for key_name in ("path_mappings", "path_mappings_movie"):
    pairs = general.get(key_name) or []
    if pairs:
        problems.append(f"general.{key_name} is {pairs}, want it dropped: on the box both sides read /data")
if problems:
    sys.exit("\n  ".join(["bazarr:"] + problems))
print("  bazarr: both Arrs' path mappings are gone, because one filesystem needs no mapping")
PY
  rc=$?
  migrate_forward_stop
  return "$rc"
}
