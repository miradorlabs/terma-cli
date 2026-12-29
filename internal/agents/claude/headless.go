package claude

import (
	"strings"

	"github.com/miradorlabs/terma-cli/internal/coach"
)

func headlessRun(getenv func(string) string) bool {
	if coach.HeadlessAllowed(getenv) {
		return false
	}
	if getenv != nil && strings.HasPrefix(getenv("CLAUDE_CODE_ENTRYPOINT"), "sdk") {
		return true
	}
	return coach.AncestorRuns(printRun)
}

func printRun(args []string) bool { return coach.SubcommandAfter(args, name, "-p", "--print") }
