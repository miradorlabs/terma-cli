//go:build !windows

package opencode

import (
	"cmp"
	"encoding/json"
	"math"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

const (
	evPrompt = iota
	evCall
	evTool
	evSystem
)

const (
	ruleRefusal = "The user has specified a rule which prevents"
	askRefusal  = "The user rejected permission"

	blockedRefusal  = "Permission denied:"
	declinedRefusal = "The user declined this tool call"
)

var (
	placeholderTitle = regexp.MustCompile(`^New session - \d{4}-\d{2}-\d{2}T`)
	patchIndex       = regexp.MustCompile(`(?m)^Index: ([^\r\n]+)\r?$`)
)

type ocSession struct {
	id            string
	parentID      string
	version       string
	title         string
	suppressTitle bool
	events        []ocEvent
}

type ocEvent struct {
	kind        int
	cwd         string
	prompt      *ocPrompt
	call        *ocCall
	tool        *ocTool
	systemBytes int64
}

type ocPrompt struct {
	msgID, text, agent, model, provider string
	ms                                  int64
	contextWindow, compactionThreshold  int64
}

type ocTokens struct {
	Input     *float64 `json:"input"`
	Output    *float64 `json:"output"`
	Reasoning *float64 `json:"reasoning"`
	Cache     *struct {
		Read  *float64 `json:"read"`
		Write *float64 `json:"write"`
	} `json:"cache"`
}

type ocError struct {
	kind, message string
}

type ocCall struct {
	id, msgID, turn, kind, model, provider, agent string
	finish, text, compactionReason                string
	startMs, endMs                                int64
	contextWindow, compactionThreshold            int64
	preTokens, postTokens                         int64
	tokens                                        *ocTokens
	cost                                          *float64
	err                                           *ocError
}

type ocTool struct {
	msgID, callID, name, turn, status, denial string
	title, output, subagent                   string
	input                                     json.RawMessage
	exit                                      *int64
	files, rawFiles                           []string
	startMs, endMs                            int64
}

type msTime struct {
	Created   *float64 `json:"created"`
	Completed *float64 `json:"completed"`
	Start     *float64 `json:"start"`
	End       *float64 `json:"end"`
	Ran       *float64 `json:"ran"`
}

func ms(v *float64) int64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v <= 0 || *v > 9.2e12 {
		return 0
	}
	return int64(math.Round(*v))
}

func positiveInt64(v *float64) int64 {
	if v == nil || math.IsNaN(*v) || math.IsInf(*v, 0) || *v <= 0 || *v > 9.2e15 {
		return 0
	}
	return int64(math.Round(*v))
}

func (t *msTime) get(pick func(*msTime) *float64) int64 {
	if t == nil {
		return 0
	}
	return ms(pick(t))
}

func minPos(a, b int64) int64 {
	switch {
	case a <= 0:
		return b
	case b <= 0:
		return a
	}
	return min(a, b)
}

func usageAny(t *ocTokens, cost *float64) bool {
	pos := func(v *float64) bool { return v != nil && *v > 0 }
	if pos(cost) {
		return true
	}
	if t == nil {
		return false
	}
	if pos(t.Input) || pos(t.Output) || pos(t.Reasoning) {
		return true
	}
	return t.Cache != nil && (pos(t.Cache.Read) || pos(t.Cache.Write))
}

func jsonString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) == nil {
		return s
	}
	var named struct {
		Name string `json:"name"`
		ID   string `json:"id"`
	}
	if json.Unmarshal(raw, &named) == nil {
		return cmp.Or(named.Name, named.ID)
	}
	return ""
}

func isRealTitle(t string) bool {
	return strings.TrimSpace(t) != "" && !placeholderTitle.MatchString(t)
}

func evalSymlinksIfExists(p string) string {
	if p == "" {
		return ""
	}
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return filepath.Clean(p)
}

func resolveToolFile(cwd, f string) string {
	if filepath.IsAbs(f) || cwd == "" || strings.HasPrefix(f, "~") || strings.Contains(f, "://") || !filepath.IsLocal(f) {
		return f
	}
	return filepath.Join(cwd, f)
}

func toolFiles(cwd string, raw []string) []string {
	var out []string
	for _, f := range raw {
		if r := resolveToolFile(cwd, f); f != "" && !slices.Contains(out, r) {
			out = append(out, r)
		}
	}
	return out
}

func uniqueRaw(raw []string) []string {
	var out []string
	for _, f := range raw {
		if f != "" && !slices.Contains(out, f) {
			out = append(out, f)
		}
	}
	return out
}

type legacyMsg struct {
	id, role, parentID, cwd string
}

type legacyCwds struct {
	cwdOf map[string]string
	multi bool
}

func resolveLegacyCwds(sessionDir string, msgs []legacyMsg) legacyCwds {
	out := legacyCwds{cwdOf: map[string]string{}}
	resolvedDir := evalSymlinksIfExists(sessionDir)
	distinct := map[string]bool{}
	only := ""
	for _, m := range msgs {
		if m.role != "assistant" || m.cwd == "" {
			continue
		}
		r := evalSymlinksIfExists(m.cwd)
		if !distinct[r] && only == "" {
			only = m.cwd
		}
		distinct[r] = true
		if sessionDir != "" && r != resolvedDir {
			out.multi = true
		}
	}
	if len(distinct) > 1 {
		out.multi = true
	}
	fallback := ""
	if !out.multi {
		fallback = cmp.Or(only, sessionDir)
	}
	firstChild := map[string]string{}
	for _, m := range msgs {
		if m.role == "assistant" && m.parentID != "" && m.cwd != "" {
			if _, ok := firstChild[m.parentID]; !ok {
				firstChild[m.parentID] = m.cwd
			}
		}
	}
	for _, m := range msgs {
		switch m.role {
		case "assistant":
			out.cwdOf[m.id] = cmp.Or(m.cwd, fallback)
		case "user":
			out.cwdOf[m.id] = cmp.Or(firstChild[m.id], fallback)
		}
	}
	return out
}
