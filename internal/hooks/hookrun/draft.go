package hookrun

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/repohooks"
)

type draft struct {
	Source      string `json:"source,omitempty"`
	Template    string `json:"template,omitempty"`
	CommentChar string `json:"comment_char,omitempty"`
	credit
}

func (e Env) saveDraft(r *Repo, d draft) {
	data, err := json.Marshal(d)
	path := repohooks.DraftPath(r.GitDir)
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = config.WriteFileAtomicNoSync(path, data, 0o600)
	}
	if err != nil {
		e.Logf("commit draft: %v", err)
	}
}

func (e Env) takeDraft(r *Repo) (d draft, ok bool) {
	path := repohooks.DraftPath(r.GitDir)
	data, err := os.ReadFile(path)
	if err != nil {
		return draft{}, false
	}
	if err := os.Remove(path); err != nil {
		e.Logf("commit draft: %v", err)
	}
	return d, json.Unmarshal(data, &d) == nil
}

func templateOf(r *Repo, message string) string {
	path := gitx.CommitTemplateFS(r.GitDir)
	if path == "" {
		return message
	}
	if !filepath.IsAbs(path) {
		path = filepath.Join(r.Root, path)
	}
	template, err := os.ReadFile(path)
	if err != nil || !strings.Contains(message, string(template)) {
		return message
	}
	return string(template)
}

func CommitMsg(ctx context.Context, env Env) error {
	if len(env.Args) == 0 {
		return nil
	}
	msgPath := env.Args[0]
	r, err := env.resolve(ctx)
	if err != nil || r.GitDir == "" {
		return nil
	}
	d, ok := env.takeDraft(r)
	if !ok || !env.mayStamp(r) {
		return nil
	}
	message, err := os.ReadFile(msgPath)
	if err != nil {
		env.Logf("read message: %v", err)
		return nil
	}
	commentChar, cleanup := gitx.MessageSettings(ctx, r.Root)
	if commentChar == gitx.AutoCommentChar {
		commentChar = d.CommentChar
	}
	comments, stamp := messageRules{commentChar: commentChar, cleanup: cleanup}.afterEditor(d, string(message))
	if !stamp {
		return nil
	}
	return d.stamp(env, r, msgPath, d.Source, string(message), comments)
}
