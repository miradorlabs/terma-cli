#!/usr/bin/env bash
# What refgen is told of a run's captures (reference.yml's publish job), one argument a line:
# -attempted for every build the run set out to capture, and -unfinished for those a job of it
# did not finish. A capture job's run writes compat.json when it gets to its end (TestMain), so a
# job without one did not finish (a timeout, a runner lost): its builds are published partial, and
# tried again some hours later (new-builds.sh). Each desktop release runs separately and needs its own
# profile and check results, even if a different release in the matrix failed.
#
# capture-args.sh <runs>, where <runs> holds the jobs' artifacts, each in a folder of its name;
# BUILDS is the detect job's lines (harness=version,…), CLAUDE_BUILDS and CODEX_BUILDS what the
# Linux job captured.
set -euo pipefail

runs=$1

# unrecorded prints, comma-separated, the versions of harness without both artifacts.
unrecorded() {
	local harness=$1 versions=$2 v dir missing=""
	for v in ${versions//,/ }; do
		dir="$runs/profiles-$harness-$v"
		if ! [ -f "$dir/compat.json" ] || ! [ -f "$dir/profiles.json" ] ||
			! jq -e --arg h "$harness" --arg v "$v" 'any(.[]; .harness == $h and .version == $v)' \
				"$dir/profiles.json" >/dev/null; then
			missing="${missing:+$missing,}$v"
		fi
	done
	echo "$missing"
}

while IFS= read -r line; do
	[ -n "$line" ] || continue
	harness=${line%%=*}
	printf '%s\n' -attempted "$line"
	case "$harness" in
	claude-desktop | codex-desktop)
		missing=$(unrecorded "$harness" "${line#*=}")
		if [ -n "$missing" ]; then printf '%s\n' -unfinished "$harness=$missing"; fi
		;;
	*) [ -f "$runs/capture-$harness/compat.json" ] || printf '%s\n' -unfinished "$line" ;;
	esac
done <<<"${BUILDS:-}"
if [ ! -f "$runs/compat-linux/compat.json" ]; then
	if [ -n "${CLAUDE_BUILDS:-}" ]; then printf '%s\n' -unfinished "claude=$CLAUDE_BUILDS"; fi
	if [ -n "${CODEX_BUILDS:-}" ]; then printf '%s\n' -unfinished "codex=$CODEX_BUILDS"; fi
fi
