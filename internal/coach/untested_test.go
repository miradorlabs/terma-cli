package coach

import (
	"strings"
	"testing"
)

func TestOnlyCodeEditsCountAsUntested(t *testing.T) {
	for path, code := range map[string]bool{"/r/main.go": true, "/r/Makefile": true, "/r/docs/pr-body.md": false, "/r/README": false,
		"notes.TXT": false, "/r/LICENSE": false, "/r/app.tsx": true, "/r/img/logo.svg": false, "": true} {
		if CodeFile(path) != code && path != "" {
			t.Errorf("CodeFile(%q) = %v", path, !code)
		}
	}
	for name, tc := range map[string]struct {
		calls []Call
		nudge bool
	}{
		"code edit":                   {[]Call{{Tool: "Edit", Shape: "/r/a.go", Edit: true}}, true},
		"markdown only":               {[]Call{{Tool: "Write", Shape: "/tmp/pr-body.md", Edit: true}}, false},
		"patch touching docs only":    {[]Call{{Tool: "apply_patch", Shape: "*** Begin Patch", Files: []string{"docs/a.md", "CHANGELOG.md"}, Edit: true}}, false},
		"patch touching code and doc": {[]Call{{Tool: "apply_patch", Files: []string{"docs/a.md", "a.go"}, Edit: true}}, true},
		"unknown path counts as code": {[]Call{{Tool: "Edit", Edit: true}}, true},
		"denied code edit":            {[]Call{{Tool: "Edit", Shape: "/r/a.go", Edit: true, Failed: true}}, false},
	} {
		t.Run(name, func(t *testing.T) {
			dir := t.TempDir()
			s := open(t, dir)
			s.Start(prof)
			s.Prompt(prof, "update the thing")
			s.Observe(tc.calls...)
			s.Take(prof)
			s.Stop("Done.\n\n> **:: Terma check-in:** ok. Nothing to change.", false)
			out := s.Prompt(prof, "next thing please")
			if got := strings.Contains(out, "without running a test"); got != tc.nudge {
				t.Fatalf("no-test nudge = %v, want %v:\n%s", got, tc.nudge, out)
			}
		})
	}
}
