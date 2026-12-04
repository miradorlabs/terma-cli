#!/usr/bin/env bash
# Runs the repo's formal verification checks (TLA+ models with TLC).
# Uses a Boat sandbox when the boat CLI is on PATH, otherwise this machine.
#
#   tests/formal/run.sh [--boat|--local] <area|all> [area args...]
#
# Areas: history-upload, history-queue, oauth-refresh, relay-fencing,
# spool-routing, daemon-handoff, session-manifests. Extra args go to the area's
# own script (all, configs, breaks, or one <cfg-name>). Environment:
#   FORMAL_RUNNER=boat|local   same as --boat / --local
#   FORMAL_BOAT_TYPE           sandbox size (default: large)
#   FORMAL_BOAT_TIMEOUT        seconds before the sandbox run is stopped (default 7200)
#   TLC_XMX, TLC_TIMEOUT       passed through to the area scripts
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
AREAS="history-upload history-queue oauth-refresh relay-fencing spool-routing daemon-handoff session-manifests"

usage() {
  sed -n '2,12p' "$0" | sed 's/^# \{0,1\}//'
  exit 2
}

area_entry() {
  case $1 in
    history-upload) echo history-upload/run.sh ;;
    history-queue) echo history-queue/run.sh ;;
    oauth-refresh) echo oauth-refresh/run.sh ;;
    relay-fencing) echo relay-fencing/run.sh ;;
    spool-routing) echo spool-routing/run.sh ;;
    daemon-handoff) echo daemon-handoff/run.sh ;;
    session-manifests) echo session-manifests/run.sh ;;
    *) return 1 ;;
  esac
}

area_boat_type() {
  case $1 in
    *) echo large ;;
  esac
}

ensure_tlc_java() {
  command -v "${JAVA:-java}" >/dev/null 2>&1 && return 0
  if [ "${FORMAL_INSTALL:-}" = 1 ] && command -v apt-get >/dev/null 2>&1; then
    sudo apt-get update -qq && sudo DEBIAN_FRONTEND=noninteractive apt-get install -y -qq openjdk-21-jre-headless >/dev/null
    return
  fi
  echo "TLC needs Java 11 or newer on PATH (for example: brew install openjdk, or apt install openjdk-21-jre-headless)." >&2
  return 2
}

run_local() {
  local area=$1 entry
  shift
  entry=$(area_entry "$area") || { echo "unknown area: $area" >&2; usage; }
  ensure_tlc_java || return 2
  echo "== $area (local)"
  bash "$here/$entry" "$@"
}

run_boat() {
  local area=$1 envs=() v
  shift
  area_entry "$area" >/dev/null || { echo "unknown area: $area" >&2; usage; }
  for v in TLC_XMX TLC_TIMEOUT; do
    if [ -n "${!v:-}" ]; then envs+=(-e "$v=${!v}"); fi
  done
  echo "== $area (boat, ${FORMAL_BOAT_TYPE:-$(area_boat_type "$area")})"
  boat run --no-env --type "${FORMAL_BOAT_TYPE:-$(area_boat_type "$area")}" \
    --timeout "${FORMAL_BOAT_TIMEOUT:-7200}" --push "$here" \
    -e FORMAL_INSTALL=1 ${envs[@]+"${envs[@]}"} \
    -- bash run.sh --local "$area" "$@"
}

mode=${FORMAL_RUNNER:-}
case ${1:-} in
  --boat) mode=boat; shift ;;
  --local) mode=local; shift ;;
esac
if [ -z "$mode" ]; then
  if command -v boat >/dev/null 2>&1; then mode=boat; else mode=local; fi
fi
[ $# -ge 1 ] || usage
target=$1
shift

if [ "$target" != all ]; then
  "run_$mode" "$target" "$@"
  exit $?
fi

[ $# -eq 0 ] || { echo "'all' takes no area args" >&2; exit 2; }
status=0
if [ "$mode" = boat ]; then
  logs=$(mktemp -d)
  pids=""
  for a in $AREAS; do
    run_boat "$a" >"$logs/$a.log" 2>&1 &
    pids="$pids $!"
  done
  set -- $pids
  for a in $AREAS; do
    if wait "$1"; then r=0; else r=$?; status=1; fi
    shift
    cat "$logs/$a.log"
    echo "== $a exit $r"
  done
  rm -rf "$logs"
else
  for a in $AREAS; do
    run_local "$a" || status=1
  done
fi
exit $status
