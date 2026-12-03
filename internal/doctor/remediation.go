package doctor

import "github.com/miradorlabs/terma-cli/internal/remediation"

func RemediationSections(n remediation.Notice) []Section {
	if !n.Warn() {
		return nil
	}
	s := Section{Title: "Required", Lines: []Line{{Mark: MarkWarn, Text: n.Summary()}}}
	for _, line := range n.Lines() {
		s.Lines = append(s.Lines, Line{Text: line})
	}
	return []Section{s}
}
