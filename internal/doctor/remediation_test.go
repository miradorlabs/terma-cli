package doctor

import (
	"testing"

	"github.com/miradorlabs/terma-cli/internal/remediation"
)

func TestRemediationSectionLeadsTheContext(t *testing.T) {
	t.Parallel()
	c := &remediation.Campaign{Title: "Update terma", Steps: []string{"terma update"}, MinimumClientVersion: "0.43.0"}
	sections := Context(Env{Remediation: remediation.Evaluate(c, "0.41.2", sessionOK)})
	if len(sections) != 1 || sections[0].Title != "Required" {
		t.Fatalf("sections without a configuration = %+v", sections)
	}
	lines := sections[0].Lines
	if len(lines) != 3 || lines[0].Mark != MarkWarn || lines[0].Text == "" ||
		lines[1] != (Line{Text: "Update terma"}) || lines[2] != (Line{Text: "1. terma update"}) {
		t.Fatalf("lines = %+v", lines)
	}
	if got := RemediationSections(remediation.Evaluate(c, "0.43.0", sessionOK)); got != nil {
		t.Fatalf("a current machine got %+v", got)
	}
	if got := Context(Env{}); got != nil {
		t.Fatalf("no configuration and no campaign = %+v", got)
	}
}

func sessionOK() bool { return true }
