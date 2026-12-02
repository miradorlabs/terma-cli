package cli

import (
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

func readOnlySetupHint(path string) string {
	return "left " + output.TildePath(path) + " as it is: it is read-only. Update it in your config manager, or make it writable and rerun `terma setup`."
}

func readOnlyRemoveHint(path string, teardown bool) string {
	rerun := "rerun `terma setup`"
	if teardown {
		rerun = "rerun `terma teardown`"
	}
	return "left " + output.TildePath(path) + " as it is: it is read-only. Remove terma's settings from it in your config manager, or make it writable and " + rerun + "."
}

func nonEmpty(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func tildePaths(paths []string) []string {
	out := make([]string, 0, len(paths))
	for _, p := range paths {
		out = append(out, output.TildePath(p))
	}
	return out
}
