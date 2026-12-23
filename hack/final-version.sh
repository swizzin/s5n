#!/usr/bin/env bash
set -euo pipefail
cd "$(dirname "$0")/.."

chart=charts/s5n/Chart.yaml
version=$(awk '/^version:/ { print $2; exit }' "$chart")
if [[ ! "$version" =~ ^([0-9]+\.[0-9]+\.[0-9]+)-rc\.[0-9]+$ ]]; then
  echo "final-version: ${version} is not a release candidate"
  exit 0
fi
final=${BASH_REMATCH[1]}
sed -i \
  -e "s/^version: ${version//./\\.}\$/version: ${final}/" \
  -e "s/^appVersion: \"${version//./\\.}\"\$/appVersion: \"${final}\"/" \
  -e "s/^  box\.s5n\/min-box: \"${version//./\\.}\"\$/  box.s5n\/min-box: \"${final}\"/" \
  "$chart"
if grep -nE -- '^(version|appVersion|  box\.s5n/[a-z-]+):.*-rc\.' "$chart"; then
  echo "final-version: ${chart} still names a release candidate" >&2
  exit 1
fi
echo "final-version: testing ${version} as ${final}"
