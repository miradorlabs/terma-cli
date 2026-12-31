package hookrun

import (
	"os"
	"strings"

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

func (m messageRules) comments() string {
	switch m.cleanup {
	case "whitespace", "verbatim", "scissors":
		return trailer.OnlyScissors(m.commentChar)
	}
	return m.commentChar
}

func (m messageRules) beforeEditor(source, message string) (comments string, wait bool) {
	comments = m.comments()
	if givenMessage(source) && m.noEditor && m.cleanup != "strip" && !trailer.HasEditorHints(message, m.commentChar) {
		comments = trailer.NoComments
	}
	return comments, source == "" || source == "template" || trailer.Content(message, comments) == ""
}

func (m messageRules) afterEditor(d draft, message string) (comments string, stamp bool) {
	comments = m.comments()
	written := trailer.Content(message, comments)
	if written == "" {
		return comments, false
	}
	untouched := trailer.Content(message, m.commentChar) == trailer.Content(d.Template, m.commentChar) &&
		strings.HasPrefix(trailer.Content(d.Template, comments), written)
	return comments, d.Source != "template" || !untouched
}
