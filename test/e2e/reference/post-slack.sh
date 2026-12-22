#!/usr/bin/env bash
# Posts what refgen wrote (-announce, -spot: a JSON list, each entry's Slack payload under slack)
# to SLACK_WEBHOOK_URL, one message an entry. With DRY_RUN=true, or where there is no webhook, it
# posts nothing; a dry run writes the text to GITHUB_STEP_SUMMARY.
set -euo pipefail

news=$1
[ -s "$news" ] || exit 0
if [ "${DRY_RUN:-}" = true ]; then
	{
		echo '### What would be announced'
		jq -r '.[] | .slack.blocks[] | select(.text) | .text.text, ""' "$news"
	} >>"${GITHUB_STEP_SUMMARY:-/dev/stdout}"
	exit 0
fi
if [ -z "${SLACK_WEBHOOK_URL:-}" ]; then
	echo "::notice::No Slack webhook in the live-harnesses environment: $(jq length "$news") messages not posted."
	exit 0
fi
failed=0
while read -r message; do
	curl -fsS --max-time 30 -X POST -H 'Content-Type: application/json' --data "$message" "$SLACK_WEBHOOK_URL" || failed=$((failed + 1))
done < <(jq -c '.[].slack' "$news")
if [ "$failed" -gt 0 ]; then
	echo "::error::$failed of $(jq length "$news") messages did not reach Slack."
	exit 1
fi
