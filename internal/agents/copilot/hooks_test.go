package copilot

import (
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
)

func TestRetiredHookIsRemovedFromExistingInstalls(t *testing.T) {
	t.Parallel()
	installed := hookruntest.ReadFile(t, "testdata", "terma-with-post-tool-use-failure.json")
	const retired = `"PostToolUseFailure": [`
	shared := strings.Replace(installed, retired, retired+`{"type": "command", "command": "./mine.sh"},`, 1)
	if shared == installed {
		t.Fatal("the fixture has no PostToolUseFailure hook")
	}
	for name, tc := range map[string]struct {
		file    string
		install bool
		mine    int
		deleted bool
	}{
		"setup":                       {file: installed, install: true},
		"setup beside a user hook":    {file: shared, install: true, mine: 1},
		"teardown":                    {file: installed, deleted: true},
		"teardown beside a user hook": {file: shared, mine: 1},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			root := t.TempDir()
			hookruntest.WriteFile(t, root, hooksFile, tc.file)
			plan, err := planUserHooks(root, hookmgr.UserHookCommand("/usr/local/bin/terma"), tc.install)
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Changes) != 1 || (plan.Changes[0].After == nil) != tc.deleted {
				t.Fatalf("changes = %+v, want the file deleted: %v", plan.Changes, tc.deleted)
			}
			after := string(plan.Changes[0].After)
			if strings.Contains(after, "copilot-post-tool-use-failure") || strings.Count(after, "./mine.sh") != tc.mine {
				t.Fatalf("retired hook kept or user hook lost:\n%s", after)
			}
			if strings.Contains(after, "copilot-post-tool-use ||") != tc.install {
				t.Fatalf("current hooks installed = %v, want %v:\n%s", !tc.install, tc.install, after)
			}
		})
	}
}
