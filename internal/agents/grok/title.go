package grok

import (
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const sourceGrokSummary = "grok_summary"

var titleDir = hookrun.AgentStateDir(name, "titles")

func titled(in *grokHookInput) bool { return !in.child() && summaryPath(in) != "" }

func captureTitle(env hookrun.Env, r *hookrun.Repo, in *grokHookInput) {
	if !titled(in) || !(Agent{}).ContentConsented(env.Consent(r)) {
		return
	}
	attrs := map[string]any{semconv.GenAIMainAgentNameKey: name, semconv.TermaEvidenceSourceKey: sourceGrokSummary}
	hookrun.SpoolTitle(env, r, titleDir, in.SessionID, attrs, func() (string, bool, error) {
		return readTitle(summaryPath(in))
	})
}

func summaryPath(in *grokHookInput) string {
	p := in.TranscriptPath
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	p = filepath.Clean(p)
	if filepath.Base(p) != "updates.jsonl" || filepath.Base(filepath.Dir(p)) != in.SessionID {
		return ""
	}
	return filepath.Join(filepath.Dir(p), "summary.json")
}

func readTitle(path string) (title string, found bool, err error) {
	doc, status := hookrun.ReadEvidenceJSON(path)
	switch status {
	case "present":
	case "missing":
		return "", false, nil
	default:
		return "", false, errors.New("summary.json is " + status)
	}
	if raw, ok := doc["generated_title"]; ok {
		if err := json.Unmarshal(raw, &title); err != nil {
			return "", false, err
		}
	}
	title = strings.TrimSpace(title)
	return title, title != "", nil
}
