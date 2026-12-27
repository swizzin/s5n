# shellcheck shell=bash
# The retrying fetch the e2e scripts use for an upstream manifest or checksum from
# raw.githubusercontent.com or a GitHub release: a transient 5xx or reset must not fail
# a run before it proves anything.

fetch_url() { # fetch_url <url> [curl arguments...]
  local url=$1 body rc=0
  shift
  # To a file: curl empties it before a retry, where a pipe would keep the broken half.
  body=$(mktemp)
  curl -fsSL --retry 5 --retry-delay 2 --retry-all-errors --max-time 120 "$@" -o "$body" "$url" || rc=$?
  [ "$rc" != 0 ] || cat "$body"
  rm -f "$body"
  return "$rc"
}
