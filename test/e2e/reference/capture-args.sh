#!/usr/bin/env bash
# Tell refgen which builds were attempted and which to retry. A single artifact is
# extracted directly into runs, several into subdirectories. Match the results
# themselves so a different version or the other platform cannot stand in for one.
set -euo pipefail

runs=$1

# Linux uploads its files profiles separately. macOS includes the first turn.
# Desktop compatibility tests target the agent pinned by the app, whose version
# only the matching app profile in the same artifact can identify.
recorded=$(
	while IFS= read -r -d '' checks; do
		profiles="${checks%/*}/profiles.json"
		if [ ! -f "$profiles" ]; then profiles=/dev/null; fi
		jq -r --slurpfile profiles "$profiles" '
			(.[] | select(.platform | startswith("linux/")) | "linux \(.harness)=\(.version)"),
			(. as $rows | $profiles[0][]? as $p
				| (if $p.harness | endswith("-desktop") then $p.binary.agent.version else $p.version end) as $agent
				| select($agent != null and $agent != "" and any($rows[];
					.harness == $p.harness and .version == $agent and (.platform | startswith("darwin/"))))
				| "darwin \($p.harness)=\($p.version)")' "$checks"
	done < <(find "$runs" -name compat.json -type f -print0)
)

unfinished() {
	local h=$1 versions=$2 os=$3 v missing=""
	for v in ${versions//,/ }; do
		if ! grep -Fxq "$os $h=$v" <<<"$recorded"; then missing="${missing:+$missing,}$v"; fi
	done
	if [ -n "$missing" ]; then printf '%s\n' -unfinished "$h=$missing"; fi
}

while IFS= read -r line; do
	[ -n "$line" ] || continue
	printf '%s\n' -attempted "$line"
	unfinished "${line%%=*}" "${line#*=}" darwin
done <<<"${BUILDS:-}"
unfinished claude "${CLAUDE_BUILDS:-}" linux
unfinished codex "${CODEX_BUILDS:-}" linux
