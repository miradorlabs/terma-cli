#!/usr/bin/env bash
# Runs the repo's formal verification checks (TLA+ models with TLC).
# Uses throwaway offload jobs when the offload CLI is installed, otherwise this machine.
#
#   tests/formal/run.sh [--offload|--local] <area|all> [area args...]
#
# Areas: history-upload, history-queue, oauth-refresh, relay-fencing,
# spool-routing, daemon-handoff, session-manifests. Extra args go to the area's
# own script (all, configs, breaks, or one <cfg-name>). Environment:
#   FORMAL_RUNNER=offload|local  same as --offload / --local
#   FORMAL_OFFLOAD_MEM           memory each job claims, a hard limit (default 8G)
#   FORMAL_OFFLOAD_CPU           CPUs each job claims (default 8)
#   FORMAL_OFFLOAD_TIMEOUT       seconds before a job's command is stopped (default 7200)
#   TLC_XMX, TLC_TIMEOUT         passed through to the area scripts
set -uo pipefail

here=$(cd "$(dirname "$0")" && pwd)
AREAS="history-upload history-queue oauth-refresh relay-fencing spool-routing daemon-handoff session-manifests"

usage() {
  sed -n '2,14p' "$0" | sed 's/^# \{0,1\}//'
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

offload_bin() {
  command -v offload && return
  [ -x "$HOME/.fleet/bin/offload" ] && echo "$HOME/.fleet/bin/offload"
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

run_offload() {
  local area=$1 mem=${FORMAL_OFFLOAD_MEM:-8G} cpu=${FORMAL_OFFLOAD_CPU:-8} bin cmd v
  area_entry "$area" >/dev/null || { echo "unknown area: $area" >&2; usage; }
  bin=$(offload_bin) || { echo "offload is not on PATH or in ~/.fleet/bin; use --local" >&2; return 127; }
  cmd="FORMAL_INSTALL=1"
  for v in TLC_XMX TLC_TIMEOUT; do
    if [ -n "${!v:-}" ]; then cmd+=" $v=$(printf %q "${!v}")"; fi
  done
  cmd+=" bash run.sh --local$(printf ' %q' "$@")"
  echo "== $area (offload, $mem, $cpu CPUs)"
  (cd "$here" && "$bin" run --mem "$mem" --cpu "$cpu" \
    --timeout "${FORMAL_OFFLOAD_TIMEOUT:-7200}" -- "$cmd")
}

mode=${FORMAL_RUNNER:-}
case ${1:-} in
  --offload) mode=offload; shift ;;
  --local) mode=local; shift ;;
esac
if [ -z "$mode" ]; then
  if offload_bin >/dev/null; then mode=offload; else mode=local; fi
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
if [ "$mode" = offload ]; then
  logs=$(mktemp -d)
  pids=""
  for a in $AREAS; do
    run_offload "$a" >"$logs/$a.log" 2>&1 &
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
