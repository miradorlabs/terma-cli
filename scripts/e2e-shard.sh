#!/bin/sh
# Splits the e2e tests that match a -run pattern into CI shards and prints the -run pattern
# for one of them: `e2e-shard.sh <shard> '<pattern>'`. `e2e-shard.sh list '<pattern>'` prints
# every test with the shard it runs in. A test runs in the first shard whose pattern matches
# its name; `others` takes the rest, so a new test always runs somewhere. CI runs the
# OpenCode shard once per pinned build (TERMA_E2E_OPENCODE_VERSIONS).
set -eu
ROOT="$(cd "$(dirname "$0")/.." && pwd)"
SHARDS="claude-workloads claude antigravity-codex-workloads codex-ui codex copilot-profile copilot dsh-grok omp pi-workloads pi opencode others"

[ $# -eq 2 ] || { echo "usage: $0 <shard|list> '<go test -run pattern>'" >&2; exit 2; }

pattern() {
	case "$1" in
	# The workload comparisons and T3 take about as long as the other scenarios together.
	claude-workloads) echo '^TestRelay(WorkloadsClaude|T3)$' ;;
	claude) echo 'Claude' ;;
	antigravity-codex-workloads) echo 'Antigravity|^Test(RelayWorkloadsCodex|CodexTelemetry)$' ;;
	codex-ui) echo '^TestRelayCodex(LongTurn|DaemonTUI|Desktop.*)$' ;;
	codex) echo 'Codex' ;;
	# GitHub Copilot, which runs against GitHub's service: its own check.
	copilot-profile) echo '^TestCopilotProfile' ;;
	copilot) echo 'Copilot' ;;
	dsh-grok) echo 'Dsh|Grok' ;;
	omp) echo 'Omp' ;;
	pi-workloads) echo '^TestRelay(WorkloadsPi|Pi|PiOutsideARepository|PiChildren)$' ;;
	pi) echo 'Pi([A-Z]|$)' ;;
	opencode) echo 'OpenCode' ;;
	others) echo '.' ;;
	*) echo "unknown shard $1; one of: $SHARDS" >&2; exit 2 ;;
	esac
}

shard_of() {
	for s in $SHARDS; do
		if echo "$1" | grep -Eq "$(pattern "$s")"; then
			echo "$s"
			return
		fi
	done
}

[ "$1" = list ] || pattern "$1" >/dev/null
# -list compiles the package without running it; TERMA_E2E=0 keeps TestMain from writing a report.
tests=$(cd "$ROOT/test/e2e" && TERMA_E2E=0 go test -list "$2" . | grep '^Test')

picked=""
for t in $tests; do
	s=$(shard_of "$t")
	if [ "$1" = list ]; then
		printf '%-10s %s\n' "$s" "$t"
	elif [ "$s" = "$1" ]; then
		picked="${picked:+$picked|}$t"
	fi
done
[ "$1" = list ] && exit 0
[ -n "$picked" ] || { echo "shard $1 has no tests" >&2; exit 1; }
echo "^($picked)\$"
