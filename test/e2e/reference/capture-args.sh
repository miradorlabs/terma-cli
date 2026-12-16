#!/usr/bin/env bash
# Tell refgen which builds were attempted and which to retry. A single artifact is
# extracted directly into runs, several into subdirectories. Match the results
# themselves so a different version or the other platform cannot stand in for one.
set -euo pipefail

runs=$1

recorded() {
	local h=$1 v=$2 os=$3 checks profiles
	while IFS= read -r -d '' checks; do
		jq -e --arg h "$h" --arg v "$v" --arg os "$os/" \
			'any(.[]; .harness == $h and .version == $v and (.platform | startswith($os)))' \
			"$checks" >/dev/null || continue
		# Linux uploads its files profiles separately. macOS includes the first turn.
		[ "$os" = linux ] && return 0
		profiles="${checks%/*}/profiles.json"
		if [ -f "$profiles" ] && jq -e --arg h "$h" --arg v "$v" \
			'any(.[]; .harness == $h and .version == $v)' "$profiles" >/dev/null; then
			return 0
		fi
	done < <(find "$runs" -name compat.json -type f -print0)
	return 1
}

unfinished() {
	local h=$1 versions=$2 os=$3 v missing=""
	for v in ${versions//,/ }; do
		if ! recorded "$h" "$v" "$os"; then missing="${missing:+$missing,}$v"; fi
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
