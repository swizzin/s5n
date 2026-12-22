# shellcheck shell=bash
# navidrome's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_navidrome_values <file>: the values block a cell switches navidrome on with.
e2e_app_navidrome_values() { # e2e_app_navidrome_values <file>
  cat >>"$1" <<'EOF'

apps:
  navidrome:
    enabled: true
EOF
}

# e2e_app_navidrome_source: a tagged track in the source's library, the admin its
# own first-run route makes, a scan, a star on the track and a playlist holding it. The
# users, stars and playlists are state a migration keeps; the track's path is the one
# the plan rewrites.
e2e_app_navidrome_source() { # e2e_app_navidrome_source <src> <music dir>
  # shellcheck disable=SC2034 # the flow passes every seed its source tree
  local src=${1:-${CELL_SRC:-}} pod
  # The directory the app's music folder is: the one its source Deployment scans, which
  # a cell sets to the box's own category (no Arr renames it there).
  local music=${2:-${CELL_NAV_MUSIC:-/library/Music}}
  pod=$($K -n "$MIGRATE_LEGACY_NS" get pod -l app=navidrome \
    -o jsonpath='{.items[0].metadata.name}' 2>/dev/null || true)
  [ -n "${pod:-}" ] || { echo "the source navidrome has no pod"; return 1; }
  # The app's own ffmpeg writes the file, tagged, because the scanner probes what it
  # reads and skips what it cannot: a file the seed wrote unprobeable would prove
  # nothing.
  # shellcheck disable=SC2016 # the pod's shell expands its own $dir and $1
  if ! $K -n "$MIGRATE_LEGACY_NS" exec "$pod" -- sh -c '
      set -eu
      dir="$1/Source Artist/Source Album"
      mkdir -p "$dir"
      ffmpeg -nostdin -loglevel error -f lavfi -i anullsrc=r=44100:cl=stereo -t 2 \
        -metadata title="Source Track" -metadata artist="Source Artist" \
        -metadata album="Source Album" -codec:a libmp3lame -q:a 9 "$dir/01 Source Track.mp3"
      test -s "$dir/01 Source Track.mp3"
      printf "Address = \"127.0.0.1\"\nTLSCert = \"/gone.crt\"\nTLSKey = \"/gone.key\"\nUIWelcomeMessage = \"e2e-welcome\"\n" >/config/navidrome.toml' sh "$music"; then
    echo "the source navidrome's pod could not write a track and its settings file"; return 1
  fi
  migrate_forward "$MIGRATE_LEGACY_NS" svc/navidrome 4533 || return 1
  if ! python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}" "$MIGRATE_APPS_NAV_USER" "$MIGRATE_APPS_NAV_PASSWORD" <<'PYNAVSEED'
import json, sys, time, urllib.error, urllib.parse, urllib.request

base, user, password = sys.argv[1:4]

def call(path, body=None, method="GET"):
    headers = {}
    data = None
    if body is not None:
        headers["Content-Type"] = "application/json"
        data = json.dumps(body).encode()
    request = urllib.request.Request(base + path, data=data, headers=headers, method=method)
    with urllib.request.urlopen(request, timeout=60) as resp:
        return resp.status, resp.read()

# The first-run route a person uses makes the administrator; a second attempt answers
# 403, which is the account already there.
for _ in range(120):
    try:
        call("/auth/createAdmin", {"username": user, "password": password}, "POST")
        break
    except urllib.error.HTTPError as exc:
        if exc.code == 403:
            break
        time.sleep(2)
    except (urllib.error.URLError, ConnectionError, TimeoutError, OSError):
        time.sleep(2)
else:
    sys.exit("navidrome never answered its first-run route")

def subsonic(endpoint, **params):
    params.update({"u": user, "p": password, "v": "1.16.1", "c": "s5n-e2e", "f": "json"})
    _, raw = call("/rest/" + endpoint + "?" + urllib.parse.urlencode(params))
    return json.loads(raw).get("subsonic-response", {})

# A full scan: the fast one skips a folder it has already seen untouched.
subsonic("startScan", fullScan=True)
for _ in range(120):
    status = subsonic("getScanStatus").get("scanStatus") or {}
    if not status.get("scanning") and int(status.get("count") or 0) > 0:
        break
    time.sleep(2)
else:
    sys.exit("navidrome never finished scanning the track it was given")

songs = ((subsonic("search3", query="Source Track", songCount=10, artistCount=0, albumCount=0)
          .get("searchResult3") or {}).get("song") or [])
if not songs:
    sys.exit("the source navidrome scanned no track")
song = songs[0]
subsonic("star", id=song["id"])
subsonic("createPlaylist", name="Source Mix", songId=song["id"])
print("  navidrome: track %r at %r, starred, one playlist" % (song.get("title"), song.get("path")))
PYNAVSEED
  then
    migrate_forward_stop
    echo "could not seed the source navidrome"
    return 1
  fi
  migrate_forward_stop
}

# e2e_app_navidrome_check: the account the source had signs in, the track and its
# playlist are the ones it had, and the database on the config claim holds the box's
# music folder. The track's own path is read from the database: the Subsonic API
# answers a made-up path unless the player asks for the real one.
e2e_app_navidrome_check() { # e2e_app_navidrome_check
  local rc music=/data/media/music
  migrate_forward "$NS" svc/navidrome 4533 || return 1
  python3 - "http://127.0.0.1:${MIGRATE_PF_PORT}/navidrome" "$CONFIG_PATH/navidrome" \
    "$MIGRATE_APPS_NAV_USER" "$MIGRATE_APPS_NAV_PASSWORD" "$music" <<'PYNAVCHECK'
import json, os, sqlite3, sys, urllib.parse, urllib.request

base, config, user, password, music = sys.argv[1:6]

def subsonic(endpoint, **params):
    params.update({"u": user, "p": password, "v": "1.16.1", "c": "s5n-e2e", "f": "json"})
    url = base + "/rest/" + endpoint + "?" + urllib.parse.urlencode(params)
    with urllib.request.urlopen(url, timeout=60) as resp:
        return json.loads(resp.read()).get("subsonic-response", {})

problems = []
with urllib.request.urlopen(base + "/app/", timeout=60) as resp:
    if "e2e-welcome" not in resp.read().decode():
        problems.append("the source's setting is not in navidrome.toml, or the app does not read it")
    else:
        print("  navidrome: navidrome.toml is in use")
ping = subsonic("ping")
if ping.get("status") != "ok":
    problems.append("the account the source had cannot sign in: %r" % ping)
songs = ((subsonic("search3", query="Source Track", songCount=10, artistCount=0, albumCount=0)
          .get("searchResult3") or {}).get("song") or [])
if not songs:
    problems.append("the migrated library holds no track")
for song in songs:
    if song.get("starred") in (None, ""):
        problems.append("track %r lost its star" % song.get("title"))
    print("  navidrome: %r, starred %r, played %r"
          % (song.get("title"), song.get("starred"), song.get("playCount")))
playlists = (subsonic("getPlaylists").get("playlists") or {}).get("playlist") or []
by_name = {p.get("name"): p for p in playlists}
if "Source Mix" not in by_name:
    problems.append("the playlist the source had is gone: %r" % sorted(by_name))
elif int(by_name["Source Mix"].get("songCount") or 0) != 1:
    problems.append("the playlist holds %r songs, want the one it had" % by_name["Source Mix"].get("songCount"))
else:
    print("  navidrome: playlist %r holds 1 song" % "Source Mix")

db = sqlite3.connect("file:%s?mode=ro" % os.path.join(config, "navidrome.db"), uri=True)
libraries = [row[0] for row in db.execute("SELECT path FROM library ORDER BY id")]
if libraries != [music]:
    problems.append("the libraries are at %r, want the box's music folder %r" % (libraries, music))
tracks = [row[0] for row in db.execute("SELECT path FROM media_file ORDER BY path")]
# A track is stored relative to its library, which 0.65.0 keeps equal to the root the
# row above names: the box's folder is the root, and the track keeps its own path.
want = ["Source Artist/Source Album/01 Source Track.mp3"]
if tracks != want:
    problems.append("tracks are stored as %r, want %r under the box's music folder" % (tracks, want))
else:
    print("  navidrome: the library is %s and its track is under it" % music)
users = [row[0] for row in db.execute("SELECT user_name FROM user ORDER BY user_name")]
if user not in users:
    problems.append("the accounts are %r, and the source's %r is not among them" % (users, user))
if problems:
    sys.exit("\n  ".join(["navidrome:"] + problems))
PYNAVCHECK
  rc=$?
  migrate_forward_stop
  return "$rc"
}
