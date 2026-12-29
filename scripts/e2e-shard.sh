#!/bin/sh
# Splits the e2e tests that match a -run pattern into CI shards and prints the -run pattern
# for one of them: `e2e-shard.sh <shard> '<pattern>'`. `e2e-shard.sh list '<pattern>'` prints
# every test with the shard it runs in. A test runs in the first shard whose pattern matches
# its name; `others` takes the rest, so a new test always runs somewhere. CI runs the
# OpenCode shard once per pinned build (TERMA_E2E_OPENCODE_VERSIONS).
set -eu
ROOT="$(cd "$(dirname "$0")/.." && pwd)"

[ $# -eq 2 ] || { echo "usage: $0 <shard|list> '<go test -run pattern>'" >&2; exit 2; }

# CI supplies the compiled suite. TERMA_E2E=0 keeps TestMain from writing a report.
if [ -n "${TERMA_E2E_TEST_BINARY:-}" ]; then
	tests=$(cd "$ROOT/test/e2e" && TERMA_E2E=0 "$TERMA_E2E_TEST_BINARY" -test.list "$2")
else
	tests=$(cd "$ROOT/test/e2e" && TERMA_E2E=0 go test -list "$2" .)
fi
tests=$(printf '%s\n' "$tests" | grep '^Test')

picked=""
for t in $tests; do
	case "$t" in
	TestRelayWorkloadsClaude) s=claude-workloads ;;
	*Claude* | TestRelayT3) s=claude ;;
	TestRelayWorkloadsCodex | TestCodexTelemetry) s=codex-workloads ;;
	TestRelayCodexLongTurn | TestRelayCodexDaemonTUI | TestRelayCodexDesktop*) s=codex-ui ;;
	*Codex*) s=codex ;;
	*Copilot*) s=copilot ;;
	*Dsh* | *Grok*) s=dsh-grok ;;
	TestRelayWorkloadsOmp) s=omp-workloads ;;
	*Omp*) s=omp ;;
	TestRelayWorkloadsPi) s=pi-workloads ;;
	TestRelayPi | TestRelayPiOutsideARepository) s=pi-relay ;;
	*Pi[A-Z]* | *Pi) s=pi ;;
	*OpenCode*) s=opencode ;;
	*) s=others ;;
	esac
	if [ "$1" = list ]; then
		printf '%-10s %s\n' "$s" "$t"
	elif [ "$s" = "$1" ]; then
		picked="${picked:+$picked|}$t"
	fi
done
[ "$1" = list ] && exit 0
[ -n "$picked" ] || { echo "shard $1 has no tests" >&2; exit 1; }
echo "^($picked)\$"
