# shellcheck shell=bash
# bazarr's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_bazarr_values <file>: the values block a cell switches bazarr on with.
e2e_app_bazarr_values() { # e2e_app_bazarr_values <file>
  cat >>"$1" <<'EOF'

apps:
  bazarr:
    enabled: true
EOF
}

# e2e_app_bazarr_source <src> <key out> <sonarr key> <radarr key>: the Arrs Bazarr
# reads and the path mapping of each, through the settings page's own request
# (api/system/settings, save_settings). A cell brings one of its two Arrs, so a side
# whose key is empty is left out -- the Arrs' own wiring is the groups lane's. The app
# writes config.yaml itself; the sync the save starts is what fills its database, so
# the file is what the check reads.
e2e_app_bazarr_source() { # e2e_app_bazarr_source <src> <key out> <sonarr> <radarr>
  local src=${1:-${CELL_SRC:-}} keyout=${2:-$WORK/source/bazarr.key} key
  local sonarr=${3:-$(cat "$WORK/source/sonarr.key" 2>/dev/null || true)}
  local radarr=${4:-$(cat "$WORK/source/radarr.key" 2>/dev/null || true)}
  local sides=()
  [ -n "$sonarr" ] && sides+=(sonarr)
  [ -n "$radarr" ] && sides+=(radarr)
  [ "${#sides[@]}" -gt 0 ] || { echo "the source bazarr has no Arr key to read"; return 1; }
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
  local form=()
  case " ${sides[*]} " in
    *" sonarr "*)
      form+=(--data-urlencode "settings-sonarr-ip=sonarr.${MIGRATE_LEGACY_NS}"
        --data-urlencode "settings-sonarr-port=8989"
        --data-urlencode "settings-sonarr-apikey=${sonarr}"
        --data-urlencode "settings-sonarr-base_url=/"
        --data-urlencode "settings-general-use_sonarr=true"
        --data-urlencode "settings-general-path_mappings=${MIGRATE_APPS_LIBRARY}/TV,${MIGRATE_APPS_BAZARR_MEDIA}/TV")
      ;;
  esac
  case " ${sides[*]} " in
    *" radarr "*)
      form+=(--data-urlencode "settings-radarr-ip=radarr.${MIGRATE_LEGACY_NS}"
        --data-urlencode "settings-radarr-port=7878"
        --data-urlencode "settings-radarr-apikey=${radarr}"
        --data-urlencode "settings-radarr-base_url=/"
        --data-urlencode "settings-general-use_radarr=true"
        --data-urlencode "settings-general-path_mappings_movie=${MIGRATE_APPS_LIBRARY}/Movies,${MIGRATE_APPS_BAZARR_MEDIA}/Movies")
      ;;
  esac
  curl -sS -o /dev/null --max-time 150 -H "X-API-KEY: ${key}" -X POST \
    "${form[@]}" "http://127.0.0.1:${MIGRATE_PF_PORT}/api/system/settings" 2>/dev/null || true
  migrate_forward_stop
  for _ in $(seq 1 60); do
    if python3 - "$src/var/data/bazarr/config/config.yaml" "${sides[@]}" <<'PY'
import sys, yaml
d = yaml.safe_load(open(sys.argv[1])) or {}
general = d.get("general") or {}
ok = True
for side in sys.argv[2:]:
    section = d.get(side) or {}
    if not (section.get("port") and section.get("apikey")):
        ok = False
    mapping = general.get("path_mappings_movie" if side == "radarr" else "path_mappings")
    if not mapping:
        ok = False
raise SystemExit(0 if ok else 1)
PY
    then
      echo "  bazarr: reads ${sides[*]} at the source's Services, with a mapping for each"
      return 0
    fi
    sleep 1
  done
  echo "the source bazarr never wrote its Arr connections into its config.yaml"
  return 1
}

# e2e_app_bazarr_check <key file>: the two Arr addresses the file holds, and the
# path mappings the rewrite collapses -- on the box both apps read one /data.
e2e_app_bazarr_check() { # e2e_app_bazarr_check <key>
  local key rc sides=()
  if [ -n "${1:-}" ]; then
    key=$(cat "$1")
  else
    # The chart seals the release Secret's key into the app's config, so the box
    # answers that one, not the source's: a cell passes no key file.
    key=$($K -n "$NS" get secret s5n-keys -o jsonpath='{.data.bazarr-apikey}' 2>/dev/null |
      base64 -d || true)
    [ -n "$key" ] || { echo "the release Secret holds no bazarr-apikey"; return 1; }
  fi
  # Only the Arrs this release runs: a cell brings one of Bazarr's two.
  for side in sonarr radarr; do
    $K -n "$NS" get svc "$side" >/dev/null 2>&1 && sides+=("$side")
  done
  [ "${#sides[@]}" -gt 0 ] || { echo "the release runs neither Arr Bazarr reads"; return 1; }
  migrate_forward "$NS" svc/bazarr 6767 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/bazarr" "$key" "${sides[@]}" <<'PY'
import json, sys, urllib.request

base, key = sys.argv[1:3]
sides = sys.argv[3:]
request = urllib.request.Request(base + "/api/system/settings", headers={"X-API-KEY": key})
with urllib.request.urlopen(request, timeout=30) as resp:
    settings = json.loads(resp.read() or b"{}")

problems = []
for side, port, host in [s for s in (("sonarr", 8989, "sonarr"), ("radarr", 7878, "radarr")) if s[0] in sides]:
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
