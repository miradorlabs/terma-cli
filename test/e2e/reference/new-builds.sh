#!/usr/bin/env bash
# Which harness builds the Harness Reference has yet to capture whole, so the frequent check
# (reference.yml) captures each of them once, fully, when it comes out: its page and changelog
# are published once, with terma's verdict. A few requests a harness: its registry's releases,
# and the published index. Prints one line a
# harness with builds to capture, "harness=version,version", oldest first; prints nothing when
# there are none.
#
# A build to capture is one of a harness's newest TERMA_REFERENCE_MAX (5) releases the reference
# has not published (a backport released late among them), or one of its newest five published
# builds with partial captures or missing checks whose last attempt is TERMA_REFERENCE_RETRY_AFTER
# seconds old (6 h), until it has made TERMA_REFERENCE_MAX_ATTEMPTS (4) attempts: a capture that
# failed is tried again, but neither every quarter hour nor for good. A harness the reference has
# never published is its newest build alone.
#
# A registry or the reference that cannot be read is a warning, not a failure: the next check
# catches up. Only a reference that says it has no index for a harness (404) makes it a harness
# never published.
#
# The published index is read through GitHub's API (with GITHUB_TOKEN where it is set), not
# raw.githubusercontent.com, which serves a copy up to five minutes old: a check queued behind a
# long capture would read the index from before that capture and capture its builds again.
# TERMA_REFERENCE_URL reads <url>/<harness>/index.json instead, TERMA_NPM_REGISTRY another npm
# registry, TERMA_GITHUB_API another GitHub API root, TERMA_REFERENCE_FEEDS_URL a desktop app's
# update feed at <url>/<harness>, and TERMA_REFERENCE_HARNESSES (a comma list) asks about those
# harnesses alone.
set -euo pipefail

max=${TERMA_REFERENCE_MAX:-5}
retry_after=${TERMA_REFERENCE_RETRY_AFTER:-21600}
max_attempts=${TERMA_REFERENCE_MAX_ATTEMPTS:-4}
registry=${TERMA_NPM_REGISTRY:-https://registry.npmjs.org}
github_api=${TERMA_GITHUB_API:-https://api.github.com}
only=${TERMA_REFERENCE_HARNESSES:-}

# watched says whether this run asks about harness.
watched() { [ -z "$only" ] || [[ ",$only," == *",$1,"* ]]; }

# The builds the suite can fetch by version (TERMA_E2E_<HARNESS>_VERSIONS), each with its
# npm package, read in npm's abbreviated form (versions and tags, not every manifest).
# DeepSeek Harness ships prereleases alone: its newest is npm's latest tag.
harnesses=(
	"claude @anthropic-ai/claude-code releases"
	"codex @openai/codex releases"
	"gemini @google/gemini-cli releases"
	"opencode opencode-ai releases"
	"copilot @github/copilot releases"
	"dsh @deepseek-ai/dsh latest"
	"pi @earendil-works/pi-coding-agent releases"
	"t3 t3 releases"
)

# Harnesses shipped as GitHub Releases alone (no npm package), as "harness owner/repo asset_prefix".
github_releases=(
	"antigravity google-antigravity/antigravity-cli agy_cli"
)

# The desktop apps (TERMA_E2E_<APP>_APP_VERSIONS), by the update feed each one's updater reads:
# Claude Desktop's Squirrel RELEASES.json names its current release alone, the Codex app's
# Sparkle appcast every release. Only the newest is captured: the app's update feed is all
# there is to fetch an app by.
desktop=(
	"claude-desktop https://downloads.claude.ai/releases/darwin/universal/RELEASES.json squirrel"
	"codex-desktop https://persistent.oaistatic.com/codex-app-prod/appcast.xml sparkle"
)

# vsort sorts versions as the reference ranks them: it is refdiff.VersionCompare itself
# (refdiff/cmd/versionsort, built once here from test/e2e's go.mod and refdiff alone, no module
# to download), so the frequent check and the published order never disagree. Its arguments are
# versionsort's (-u).
e2e_dir=$(cd "$(dirname "$0")/.." && pwd)
vsort_dir=$(mktemp -d)
trap 'rm -rf "$vsort_dir"' EXIT
(cd "$e2e_dir" && go build -o "$vsort_dir/versionsort" ./refdiff/cmd/versionsort)
vsort() { "$vsort_dir/versionsort" "$@"; }

# read_index sets index to harness's published index.json: status 0 when there is one, 1 when the
# reference has none (404, a harness never published), 2 when it could not be read (a timeout, a
# 5xx), which the caller skips rather than take for never published: an outage of the host
# would otherwise start every capture each quarter hour.
read_index() {
	local code url
	local -a auth=()
	index=""
	if [ -n "${TERMA_REFERENCE_URL:-}" ]; then
		url="$TERMA_REFERENCE_URL/$1/index.json"
	else
		url="https://api.github.com/repos/miradorlabs/terma-cli/contents/docs/harnesses/$1/index.json?ref=compat-matrix"
		auth=(-H "Accept: application/vnd.github.raw+json")
		if [ -n "${GITHUB_TOKEN:-}" ]; then auth+=(-H "Authorization: Bearer $GITHUB_TOKEN"); fi
	fi
	code=$(curl -sSL --max-time 30 ${auth[@]+"${auth[@]}"} -o "$vsort_dir/index.json" -w '%{http_code}' "$url" 2>/dev/null) || code=000
	case "$code" in
	200) index=$(cat "$vsort_dir/index.json") ;;
	404) return 1 ;;
	*)
		echo "::warning::could not read $1's published index (HTTP $code)" >&2
		return 2
		;;
	esac
}

# retry is, of the published builds it is given, those whose capture or checks are incomplete, with attempts to
# spare, and whose last attempt (attempted_at; captured_at before there was one) is old enough to
# try again. A time that does not parse is an old one: the build is tried again rather than never.
retry() {
	jq -r --argjson after "$retry_after" --argjson max "$max_attempts" '
		$ARGS.positional as $builds
		| .versions[] | select(.version as $v | $builds | index($v))
		| select((.partial == true or .needs_checks == true) and (.attempts // 1) < $max)
		| ((.attempted_at // .captured_at) as $at
			| try ($at | sub("\\.[0-9]+"; "") | sub("[+-]00:00$"; "Z") | fromdateiso8601) catch 0) as $t
		| select(now - $t > $after)
		| .version' --args "$@" <<<"$index"
}

capture_platforms=${TERMA_REFERENCE_PLATFORMS:-darwin-arm64 linux-x64}

registry_has() {
	local name=$1 version=$2 file
	file="$vsort_dir/versions-${name//\//_}"
	if ! [ -f "$file" ]; then
		if ! curl -fsSL --max-time 30 -H "Accept: application/vnd.npm.install-v1+json" "$registry/${name//\//%2F}" |
			jq -r '.versions | keys[]' >"$file.part"; then
			echo "::warning::could not read $name's releases" >&2
			rm -f "$file.part"
			return 1
		fi
		mv "$file.part" "$file"
	fi
	grep -qxF "$version" "$file"
}

platform_builds_out() {
	local version=$1 name spec target wanted
	while IFS=$'\t' read -r name spec; do
		[ -n "$name" ] || continue
		target=$name
		wanted=$spec
		if [[ $spec == npm:* ]]; then
			target=${spec#npm:}
			target=${target%@*}
			wanted=${spec##*@}
		fi
		[[ $wanted =~ ^[0-9][0-9A-Za-z.+_-]*$ ]] || continue
		if [ "$target" = "$pkg" ]; then
			jq -e --arg v "$wanted" '.versions | has($v)' <<<"$doc" >/dev/null || return 1
		else
			registry_has "$target" "$wanted" || return 1
		fi
	done < <(jq -r --arg v "$version" --arg platforms "$capture_platforms" '
		($platforms | split(" ") | map(select(. != ""))) as $p
		| .versions[$v].optionalDependencies // {} | to_entries[]
		| select(.key as $k | $p | any(. as $x | $k | endswith("-" + $x)))
		| "\(.key)\t\(.value)"' <<<"$doc")
}

published_whole() {
	local version
	while IFS= read -r version; do
		[ -n "$version" ] || continue
		if platform_builds_out "$version"; then
			echo "$version"
		else
			echo "::notice::$pkg $version: a build for $capture_platforms is not on the registry yet" >&2
		fi
	done
}

github_assets_out() {
	local version=$1 prefix=$2 platform os arch asset checked=0
	for platform in $capture_platforms; do
		os=${platform%%-*}
		arch=${platform#*-}
		case "$os" in
		darwin) os=mac ;;
		linux) os=linux ;;
		*) return 1 ;;
		esac
		case "$arch" in
		arm64) arch=arm64 ;;
		x64 | amd64) arch=x64 ;;
		*) return 1 ;;
		esac
		checked=$((checked + 1))
		asset="${prefix}_${os}_${arch}.tar.gz"
		jq -e --arg v "$version" --arg a "$asset" '
			any(.[]; .draft != true and .prerelease != true and (.tag_name | ltrimstr("v")) == $v
				and any(.assets // [] | .[]; .name == $a))' <<<"$doc" >/dev/null || return 1
	done
	[ "$checked" -gt 0 ]
}

select_todo() {
	local harness=$1 releases=$2 published="" status=0
	read_index "$harness" || status=$?
	case $status in
	0) published=$(jq -r '.versions[].version' <<<"$index" | vsort) ;;
	2) return 0 ;;
	esac
	if [ -z "$published" ]; then
		tail -n 1 <<<"$releases"
	else
		# The newest releases not published, a backport among them; and the newest published
		# one again, where its capture was partial.
		{
			tail -n "$max" <<<"$releases" | grep -vxF -f <(printf '%s\n' "$published") || true
			# shellcheck disable=SC2046 # one version a word
			retry $(tail -n "$max" <<<"$published")
		} | vsort -u
	fi
}

for entry in "${harnesses[@]}"; do
	read -r harness pkg mode <<<"$entry"
	watched "$harness" || continue
	if ! doc=$(curl -fsSL --max-time 30 -H "Accept: application/vnd.npm.install-v1+json" "$registry/${pkg//\//%2F}"); then
		echo "::warning::could not read $pkg's releases" >&2
		continue
	fi
	if [ "$mode" = latest ]; then
		releases=$(jq -r '.["dist-tags"].latest // empty' <<<"$doc")
	else
		# A release is numbers and dots: no prerelease, as the suite's isRelease says.
		releases=$(jq -r '.versions | keys[]' <<<"$doc" | { grep -E '^[0-9]+(\.[0-9]+)*$' || true; } | vsort)
	fi
	[ -n "$releases" ] || continue
	todo=$(select_todo "$harness" "$releases")
	todo=$(published_whole <<<"$todo")
	[ -n "$todo" ] || continue
	echo "$harness=$(paste -sd, - <<<"$todo")"
done

github_published_whole() {
	local version repo=$1 prefix=$2
	while IFS= read -r version; do
		[ -n "$version" ] || continue
		if github_assets_out "$version" "$prefix"; then
			echo "$version"
		else
			echo "::notice::$repo $version: a build for $capture_platforms is not on the release yet" >&2
		fi
	done
}

github_next_link() {
	tr -d '\r' <"$1" | awk '
		/^HTTP\// { link = "" }
		tolower($0) ~ /^link:[[:space:]]*/ {
			line = $0
			sub(/^[^:]*:[[:space:]]*/, "", line)
			link = link (link ? ", " : "") line
		}
		END {
			n = split(link, parts, ",")
			for (i = 1; i <= n; i++) {
				low = tolower(parts[i])
				if (low ~ /;[[:space:]]*rel[[:space:]]*=[[:space:]]*"?next"?([[:space:];]|$)/) {
					if (match(parts[i], /<[^>]+>/)) {
						print substr(parts[i], RSTART + 1, RLENGTH - 2)
						exit
					}
				}
			}
		}
	'
}

max_gh_pages=${TERMA_GITHUB_MAX_PAGES:-10}
for entry in "${github_releases[@]}"; do
	read -r harness repo prefix <<<"$entry"
	watched "$harness" || continue
	next_url="$github_api/repos/$repo/releases?per_page=100"
	seen_urls="|"
	page=0
	page_ok=1
	: >"$vsort_dir/gh-pages.json"
	while [ -n "$next_url" ] && [ "$page" -lt "$max_gh_pages" ]; do
		case "$seen_urls" in *"|$next_url|"*) break ;; esac
		seen_urls="${seen_urls}${next_url}|"
		auth=(-H "Accept: application/vnd.github+json")
		if [ -z "${TERMA_GITHUB_API:-}" ] && [ -n "${GITHUB_TOKEN:-}" ] && [[ "$next_url" == https://api.github.com/* ]]; then
			auth+=(-H "Authorization: Bearer $GITHUB_TOKEN")
		fi
		if ! curl -fsSL --max-time 30 -D "$vsort_dir/gh-headers" "${auth[@]}" -o "$vsort_dir/gh-page.json" "$next_url"; then
			echo "::warning::could not read $repo's releases" >&2
			page_ok=0
			break
		fi
		{ cat "$vsort_dir/gh-page.json"; printf '\n'; } >>"$vsort_dir/gh-pages.json"
		next_url=$(github_next_link "$vsort_dir/gh-headers")
		page=$((page + 1))
	done
	[ "$page_ok" -eq 1 ] || continue
	if ! doc=$(jq -s 'add // []' "$vsort_dir/gh-pages.json"); then
		echo "::warning::could not parse $repo's releases" >&2
		continue
	fi
	releases=$(jq -r '.[] | select(.draft != true and .prerelease != true) | (.tag_name | ltrimstr("v"))' <<<"$doc" | { grep -E '^[0-9]+(\.[0-9]+)*$' || true; } | vsort -u)
	[ -n "$releases" ] || continue
	todo=$(select_todo "$harness" "$releases")
	todo=$(github_published_whole "$repo" "$prefix" <<<"$todo")
	[ -n "$todo" ] || continue
	echo "$harness=$(paste -sd, - <<<"$todo")"
done

for entry in "${desktop[@]}"; do
	read -r harness feed kind <<<"$entry"
	watched "$harness" || continue
	if [ -n "${TERMA_REFERENCE_FEEDS_URL:-}" ]; then feed="$TERMA_REFERENCE_FEEDS_URL/$harness"; fi
	if ! doc=$(curl -fsSL --max-time 30 "$feed"); then
		echo "::warning::could not read $harness's update feed" >&2
		continue
	fi
	if [ "$kind" = squirrel ]; then
		newest=$(jq -r '.releases[].updateTo.version // empty' <<<"$doc" | vsort | tail -n 1)
	else
		newest=$(grep -o '<sparkle:shortVersionString>[^<]*' <<<"$doc" | sed 's/.*>//' | vsort | tail -n 1)
	fi
	[ -n "$newest" ] || continue
	status=0
	read_index "$harness" || status=$?
	[ "$status" -ne 2 ] || continue
	if [ "$status" -eq 0 ] && jq -r '.versions[].version' <<<"$index" | grep -qxF "$newest" && [ -z "$(retry "$newest")" ]; then
		continue
	fi
	echo "$harness=$newest"
done
