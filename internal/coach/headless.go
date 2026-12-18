package coach

import (
	"os"
	"os/exec"
	"strconv"
	"strings"
)

const headlessAncestors = 4

var parentCommand = func(pid int) (int, string) {
	out, err := exec.Command("ps", "-o", "ppid=,command=", "-p", strconv.Itoa(pid)).Output()
	if err != nil {
		return 0, ""
	}
	fields := strings.Fields(strings.TrimSpace(string(out)))
	if len(fields) < 2 {
		return 0, ""
	}
	ppid, _ := strconv.Atoi(fields[0])
	return ppid, strings.Join(fields[1:], " ")
}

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

func SubcommandAfter(args []string, binary string, subcommands ...string) bool {
	for i, w := range args {
		if w[strings.LastIndex(w, "/")+1:] != binary {
			continue
		}
		for _, a := range args[i+1:] {
			for _, sub := range subcommands {
				if a == sub {
					return true
				}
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
