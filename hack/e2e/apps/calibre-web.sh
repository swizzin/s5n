# shellcheck shell=bash
# calibre-web's seed and read-back, sourced by hack/e2e-box.sh.

# e2e_app_calibre_web_values <file>: the values block a cell switches calibre-web on with.
e2e_app_calibre_web_values() { # e2e_app_calibre_web_values <file>
  cat >>"$1" <<'EOF'

apps:
  calibre-web:
    enabled: true
EOF
}

# e2e_app_calibre_web_source <uuid out>: the source's library and its one
# account, written after the app made its own app.db. The library is under the
# source's mount at /library, which the plan renames onto /data/media; the account
# is deliberately not box's login, because a migration keeps the users it had.
e2e_app_calibre_web_source() { # e2e_app_calibre_web_source <uuid out>
  local uuidout=${1:-$WORK/source/calibre-web.uuid} uuid
  for _ in $(seq 1 180); do
    if $K -n "$MIGRATE_LEGACY_NS" exec deployment/calibre-web -- test -f /config/app.db 2>/dev/null; then
      break
    fi
    sleep 1
  done
  uuid=$($K -n "$MIGRATE_LEGACY_NS" exec deployment/calibre-web -- python3 -c '
import os, shutil, sqlite3, uuid

library = "/library/ebooks"
os.makedirs(library, exist_ok=True)
metadata = os.path.join(library, "metadata.db")
fresh = not os.path.exists(metadata)
if fresh:
    shutil.copyfile("/usr/share/calibre-web/empty-library/metadata.db", metadata)
con = sqlite3.connect(metadata)
if fresh:
    uid = str(uuid.uuid4())
    if con.execute("SELECT count(*) FROM library_id").fetchone()[0]:
        con.execute("UPDATE library_id SET uuid = ?", (uid,))
    else:
        con.execute("INSERT INTO library_id (uuid) VALUES (?)", (uid,))
    con.commit()
else:
    uid = con.execute("SELECT uuid FROM library_id").fetchone()[0]
con.close()

con = sqlite3.connect("/config/app.db")
con.execute("UPDATE settings SET config_calibre_dir = ?", (library,))
con.execute("INSERT INTO \"user\" (name, email, role, password) VALUES"
            " (?, ?, 1, ?) ON CONFLICT(name) DO NOTHING",
            ("sourceuser", "source@example.com", "hash-of-source-password"))
con.commit()
con.close()
print(uid)' 2>/dev/null) || true
  [ -n "${uuid:-}" ] ||
    { echo "the source calibre-web kept no library or its database"; return 1; }
  printf '%s\n' "$uuid" >"$uuidout"
  echo "  calibre-web: library at /library/ebooks (${uuid}), one source account"
}

# e2e_app_calibre_web_check <uuid>: the library the plan placed is the one the
# app now uses, the source's user is still there, and the box's login is an
# administrator the chart's init made.
e2e_app_calibre_web_check() { # e2e_app_calibre_web_check <uuid>
  local wanted=${1:-$(cat "$WORK/source/calibre-web.uuid")} settings user lib admin
  settings=$($K -n "$NS" exec calibre-web-0 -- python3 -c 'import sqlite3
print(sqlite3.connect("/config/app.db").execute("SELECT config_calibre_dir FROM settings").fetchone()[0])' 2>/dev/null) || true
  user=$($K -n "$NS" exec calibre-web-0 -- python3 -c 'import sqlite3
print(sqlite3.connect("/config/app.db").execute("SELECT password FROM \"user\" WHERE name = ?", ("sourceuser",)).fetchone()[0])' 2>/dev/null) || true
  admin=$($K -n "$NS" exec calibre-web-0 -- python3 -c 'import sqlite3, sys
print(sqlite3.connect("/config/app.db").execute("SELECT count(*) FROM \"user\" WHERE name = ? AND (role & 1) = 1", (sys.argv[1],)).fetchone()[0])' "$LOGIN" 2>/dev/null) || true
  lib=$($K -n "$NS" exec calibre-web-0 -- python3 -c 'import sqlite3
print(sqlite3.connect("/data/media/ebooks/metadata.db").execute("SELECT uuid FROM library_id").fetchone()[0])' 2>/dev/null) || true
  echo "  calibre-web: library ${settings}, source user password ${user:-(missing)}, user ${LOGIN} admin ${admin:-0}, library id ${lib:-(missing)}"
  [ "$settings" = "/data/media/ebooks" ] ||
    { echo "the migrated calibre-web reads its library at ${settings}, not the box's /data/media/ebooks"; return 1; }
  [ "$user" = "hash-of-source-password" ] ||
    { echo "the source's user did not survive the migration"; return 1; }
  [ "$admin" = 1 ] ||
    { echo "the box's login ${LOGIN} is not an administrator of the migrated calibre-web"; return 1; }
  # The source's admin was on the default password, which /opds would take from anyone.
  $K -n "$NS" exec calibre-web-0 -- python3 -c 'import sqlite3
from werkzeug.security import check_password_hash
stored = [p for (p,) in sqlite3.connect("/config/app.db").execute("SELECT password FROM \"user\"") if p and p.count("$") == 2]
raise SystemExit(any(check_password_hash(p, "admin123") for p in stored) or not stored)' ||
    { echo "a migrated calibre-web account still has the default password"; return 1; }
  [ "$lib" = "$wanted" ] ||
    { echo "the library at /data/media/ebooks is ${lib:-(none)}, not the source's ${wanted}: the init reseeded it"; return 1; }
  # The chart's own empty library is not the migrated one: the init must not make it beside
  # a library the plan placed elsewhere.
  if $K -n "$NS" exec calibre-web-0 -- test -e /data/media/books/metadata.db 2>/dev/null; then
    echo "the init seeded /data/media/books beside the migrated library: it overrode the plan"
    return 1
  fi
}
