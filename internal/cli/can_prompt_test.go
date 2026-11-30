package cli

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

func TestPromptsAreGatedOnCanPrompt(t *testing.T) {
	direct := regexp.MustCompile(`\bprompt\.Interactive\(\)`)
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range files {
		if strings.HasSuffix(name, "_test.go") {
			continue
		}
		data, err := os.ReadFile(name)
		if err != nil {
			t.Fatal(err)
		}
		for i, line := range strings.Split(string(data), "\n") {
			if direct.MatchString(line) && !strings.Contains(line, "return output.Interactive() && prompt.Interactive()") {
				t.Errorf("%s:%d asks prompt.Interactive() directly; use canPrompt(): %s", name, i+1, strings.TrimSpace(line))
			}
		}
	}
}
