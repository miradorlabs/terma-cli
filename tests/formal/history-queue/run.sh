#!/usr/bin/env bash
# Runs every config in expect.tsv and every vacuity break in breaks.tsv, and
# compares each TLC verdict with the expected one. Start it through
# ../run.sh history-queue, which picks Boat or this machine.
#   ./run.sh                 all configs and breaks
#   ./run.sh configs         configs only
#   ./run.sh breaks          breaks only
#   ./run.sh one <cfg-name>  one config, prints the TLC output
set -euo pipefail

here=$(cd "$(dirname "$0")" && pwd)
. "$here/../tlc.sh"
out=${OUT:-$here/.out}
mode=${1:-all}
mkdir -p "$out"

spec_of() {
  case "$1" in
    partitions-*) echo HistoryPartitions ;;
    queue-*) echo HistorySessionQueue ;;
    holdings-*) echo HistoryHoldings ;;
    preempt-*) echo HistoryPreempt ;;
    backfill-*) echo HistoryBackfill ;;
    outage-*) echo HistoryOutage ;;
    *) echo "unknown model for $1" >&2; exit 2 ;;
  esac
}

run_tlc() {
  local spec=$1 cfg=$2 log=$3 meta
  meta=$(mktemp -d)
  (cd "$here" && tlc "$meta" "$cfg" "$spec.tla" -cleanup) >"$log" 2>&1 || true
  rm -rf "$meta"
}

verdict() {
  local log=$1 property=${2:-}
  if grep -q "Model checking completed. No error has been found" "$log"; then echo pass
  elif inv=$(grep -oE "Invariant [A-Za-z0-9_]+ is violated" "$log" | head -1 | awk '{print $2}'); [ -n "$inv" ]; then echo "fail:$inv"
  elif grep -q "Deadlock reached" "$log"; then echo "fail:Deadlock"
  elif [ -n "$property" ] && grep -q "Temporal properties were violated" "$log"; then echo "fail:$property"
  elif grep -q "Temporal properties were violated" "$log"; then echo "fail:Temporal"
  else echo "error"; fi
}

stats() {
  grep -oE "[0-9,]+ distinct states found" "$1" | tail -1 | awk '{print $1}'
}

failures=0
report() {
  local name=$1 want=$2 got=$3 log=$4 secs=$5
  local ok=OK
  [ "$want" = "$got" ] || { ok=MISMATCH; failures=$((failures + 1)); }
  printf '%-9s %-48s want %-34s got %-34s %10s states %4ss\n' "$ok" "$name" "$want" "$got" "$(stats "$log")" "$secs"
}

run_configs() {
  while IFS=$'\t' read -r name want property; do
    [[ -z "$name" || "$name" == \#* ]] && continue
    local log="$out/$name.log" start=$SECONDS
    run_tlc "$(spec_of "$name")" "configs/$name.cfg" "$log"
    report "$name" "$want" "$(verdict "$log" "$property")" "$log" $((SECONDS - start))
  done <"$here/expect.tsv"
}

run_breaks() {
  while IFS=$'\t' read -r base brk check want kind; do
    [[ -z "$base" || "$base" == \#* ]] && continue
    local name="$base+$brk" cfg="$out/$base+$brk.cfg" log="$out/$base+$brk.log" start=$SECONDS property=""
    sed -e "s/Break = \"none\"/Break = \"$brk\"/" -e '/^INVARIANTS/,$d' -e '/^PROPERTIES/,$d' "$here/configs/$base.cfg" >"$cfg"
    if [ "${kind:-invariant}" = property ]; then
      printf 'PROPERTIES\n    %s\n' "$check" >>"$cfg"
      property=$check
    elif [ "${kind:-invariant}" = deadlock ]; then
      printf 'INVARIANTS\n    TypeOK\n' >>"$cfg"
    else
      printf 'INVARIANTS\n    %s\n' "$check" >>"$cfg"
    fi
    run_tlc "$(spec_of "$base")" "$cfg" "$log"
    report "$name" "$want" "$(verdict "$log" "$property")" "$log" $((SECONDS - start))
  done <"$here/breaks.tsv"
}

case "$mode" in
  all) run_configs; run_breaks ;;
  configs) run_configs ;;
  breaks) run_breaks ;;
  one)
    [ $# -ge 2 ] || { echo "usage: $0 one <cfg>" >&2; exit 2; }
    want=$(awk -F'\t' -v n="$2" '$1 == n {print $2}' "$here/expect.tsv")
    property=$(awk -F'\t' -v n="$2" '$1 == n {print $3}' "$here/expect.tsv")
    [ -n "$want" ] || { echo "no config $2 in expect.tsv" >&2; exit 2; }
    log="$out/$2.log" start=$SECONDS
    run_tlc "$(spec_of "$2")" "configs/$2.cfg" "$log"
    cat "$log"
    report "$2" "$want" "$(verdict "$log" "$property")" "$log" $((SECONDS - start)) ;;
  *) echo "usage: $0 [all|configs|breaks|one <cfg>]" >&2; exit 2 ;;
esac

echo "logs in $out"
[ "$failures" -eq 0 ] || { echo "$failures verdict(s) differ from the expectation"; exit 1; }
