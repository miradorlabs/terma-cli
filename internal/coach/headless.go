package coach

import (
	"os"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

const headlessAncestors = 4

var parentCommand = procinfo.CommandOf

func AncestorRuns(match func(args []string) bool) bool {
	pid := os.Getppid()
	for range headlessAncestors {
		if pid <= 1 {
			return false
		}
		ppid, cmd := parentCommand(pid)
		if match(strings.Fields(cmd)) {
			return true
		}
		pid = ppid
	}
	return false
}

func PersonPresent(getenv func(string) string, headless func(args []string) bool) bool {
	readable := false
	return HeadlessAllowed(getenv) || !AncestorRuns(func(args []string) bool {
		readable = readable || len(args) > 0
		return headless(args)
	}) && readable
}

func SubcommandAfter(args []string, binary string, subcommands ...string) bool {
	for i, w := range args {
		if w[strings.LastIndex(w, "/")+1:] != binary {
			continue
		}
		for _, a := range args[i+1:] {
			if slices.Contains(subcommands, a) {
				return true
			}
		}
		return false
	}
	return false
}

const HeadlessEnv = "TERMA_COACH_HEADLESS"

func HeadlessAllowed(getenv func(string) string) bool {
	return getenv != nil && getenv(HeadlessEnv) == "1"
}

func Headless(getenv func(string) string, match func(args []string) bool) bool {
	return !HeadlessAllowed(getenv) && AncestorRuns(match)
}
