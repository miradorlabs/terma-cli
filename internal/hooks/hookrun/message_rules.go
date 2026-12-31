package hookrun

import (
	"os"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/trailer"
)

type messageRules struct {
	commentChar, cleanup string
	noEditor             bool
}

func messageRulesFor(r *Repo) messageRules {
	return messageRules{
		commentChar: gitx.CommentCharFS(r.GitDir),
		cleanup:     gitx.CommitCleanupFS(r.GitDir),
		noEditor:    os.Getenv("GIT_EDITOR") == ":",
	}
}

func givenMessage(source string) bool { return source == "message" || source == "commit" }

func (m messageRules) comments(commentChar string) string {
	switch m.cleanup {
	case "whitespace", "verbatim", "scissors":
		return trailer.OnlyScissors(commentChar)
	}
	return commentChar
}

func (m messageRules) beforeEditor(source, message string) (comments string, wait bool) {
	comments = m.comments(m.commentChar)
	if givenMessage(source) && m.noEditor && m.cleanup != "strip" && !trailer.HasEditorHints(message, m.commentChar) {
		comments = trailer.NoComments
	}
	return comments, source == "" || source == "template" || trailer.Content(message, comments) == ""
}

func (m messageRules) templateHash(message string) string {
	return contentHash(trailer.Content(message, m.commentChar))
}

func (m messageRules) afterEditor(d draft, message, commentChar string) (comments string, stamp bool) {
	comments = m.comments(commentChar)
	if trailer.Content(message, comments) == "" {
		return comments, false
	}
	return comments, d.Source != "template" || m.templateHash(message) != d.Content
}
