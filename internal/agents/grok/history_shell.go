package grok

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/expand"
	"mvdan.cc/sh/v3/syntax"
)

const grokGlobMax = 4096

var grokPatternFlags = map[string][]string{
	"find":  {"-name", "-iname", "-path", "-ipath", "-wholename", "-iwholename", "-regex", "-iregex", "-lname", "-ilname"},
	"rg":    {"-g", "--glob", "--iglob", "-e", "--regexp"},
	"grep":  {"-e", "--regexp", "--include", "--exclude", "--exclude-dir"},
	"egrep": {"-e", "--regexp", "--include", "--exclude", "--exclude-dir"},
	"fgrep": {"-e", "--regexp", "--include", "--exclude", "--exclude-dir"},
	"sed":   {"-e", "--expression"},
}

var (
	grokSchemeURL = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
	grokEnvName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
	grokFlagName  = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
)

func (r *grokReplay) shellVerdict(t *grokTool, cwd string) grokVerdict {
	var in struct {
		Command *string `json:"command"`
	}
	if len(t.input) == 0 || json.Unmarshal(t.input, &in) != nil || in.Command == nil {
		return grokTaint
	}
	var out struct {
		Type       string `json:"type"`
		CurrentDir string `json:"current_dir"`
		TaskID     string `json:"task_id"`
	}
	_ = json.Unmarshal(t.output, &out)
	v := grokAllow
	if out.CurrentDir != "" {
		v, _, _ = r.paths.judge(cwd, out.CurrentDir, true, false)
	}
	walk := &shellWalk{paths: r.paths}
	var units []shellUnit
	final := shellState{}
	if v != grokTaint {
		units, final = walk.parse(*in.Command, cmp.Or(r.shellDir, cwd), r.shellPrev)
	}
	if walk.truncated {
		v = grokTaint
	}
judge:
	for _, u := range units {
		if v == grokTaint {
			break
		}
		for _, dir := range u.dirs {
			for _, op := range shellOperands(u.word) {
				if u.over && op.text != "" && !pathLike(op.text) && !grokSchemeURL.MatchString(op.text) {
					v = grokTaint
					break judge
				}
				if u.literal {
					if r.literalTaints(dir, op.text) {
						v = grokTaint
					}
				} else if !op.soft || r.softPresent(dir, op.text) {
					v = max(v, r.tokenVerdict(dir, op.text, u.forced))
				}
				if v == grokTaint {
					break judge
				}
			}
		}
	}
	switch {
	case final.prev != "":
		r.shellPrev = final.prev
	case out.CurrentDir != "" && out.CurrentDir != r.shellDir:
		r.shellPrev = cmp.Or(r.shellDir, cwd)
	}
	r.shellDir = cmp.Or(out.CurrentDir, r.shellDir)
	tasks := r.taskOf[t.id]
	if out.Type == "BackgroundTaskStarted" && out.TaskID != "" {
		tasks = append(tasks, out.TaskID)
	}
	for _, id := range tasks {
		r.tasks[id] = max(r.tasks[id], v)
	}
	return v
}

func (r *grokReplay) literalTaints(dir, tok string) bool {
	if strings.ContainsAny(tok, "*?[") {
		return r.tokenVerdict(dir, tok, false) == grokTaint
	}
	abs, _, ok := r.paths.resolve(dir, tok)
	if !ok {
		return false
	}
	if _, err := os.Lstat(abs); err == nil {
		owner := r.paths.owner(abs)
		return owner == grokOwnerExcluded || owner == grokOwnerUnresolved
	}
	return r.paths.owner(deepestExisting(abs)) == grokOwnerExcluded
}

func (r *grokReplay) softPresent(dir, tok string) bool {
	if !pathLike(tok) || strings.ContainsAny(tok, "*?[") {
		return true
	}
	abs, _, ok := r.paths.resolve(dir, tok)
	if !ok {
		return false
	}
	if home := r.paths.home; home != "" && strings.HasPrefix(abs, strings.TrimSuffix(home, "/")+"/") {
		return true
	}
	if _, err := os.Lstat(abs); err == nil {
		return true
	}
	if _, err := os.Lstat(filepath.Dir(abs)); err == nil {
		return true
	}
	owner := r.paths.owner(deepestExisting(abs))
	return owner == grokOwnerExcluded || owner == grokOwnerUnresolved
}

type shellOperand struct {
	text string
	soft bool
}

func shellOperands(word string) []shellOperand {
	switch {
	case word == "":
		return nil
	case strings.HasPrefix(word, "--"):
		if _, v, ok := strings.Cut(word, "="); ok {
			return []shellOperand{{text: v}}
		}
		return nil
	case strings.HasPrefix(word, "-"):
		if k, v, ok := strings.Cut(word[1:], "="); ok && grokFlagName.MatchString(k) {
			return []shellOperand{{text: v}}
		}
		var out []shellOperand
		for i := 2; i < len(word) && i < 66 && isASCIILetter(word[i-1]); i++ {
			out = append(out, shellOperand{text: word[i:], soft: true})
		}
		return out
	}
	if k, v, ok := strings.Cut(word, "="); ok && grokEnvName.MatchString(k) {
		return []shellOperand{{text: v}}
	}
	return []shellOperand{{text: word}}
}

func isASCIILetter(c byte) bool { return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' }

func (r *grokReplay) tokenVerdict(base, tok string, forced bool) grokVerdict {
	if tok == "" || grokSchemeURL.MatchString(tok) && !strings.HasPrefix(tok, "file://") {
		return grokAllow
	}
	judged := forced || pathLike(tok) || strings.HasPrefix(tok, "./") || strings.HasPrefix(tok, "../") || tok == "." || tok == ".."
	if !judged {
		first, _, _ := strings.Cut(tok, "/")
		if first == "" || base == "" {
			return grokAllow
		}
		if !strings.ContainsAny(first, "*?[") {
			if _, err := os.Lstat(filepath.Join(base, first)); err != nil {
				return grokAllow
			}
		}
	}
	if strings.ContainsAny(tok, "*?[") {
		return r.globVerdict(base, tok)
	}
	v, _, _ := r.paths.judge(base, tok, false, true)
	return v
}

func braceWords(w *syntax.Word) []string {
	copied := &syntax.Word{Parts: slices.Clone(w.Parts)}
	syntax.SplitBraces(copied)
	var out []string
	for alt, err := range expand.BracesSeq(nil, copied) {
		if err != nil {
			return []string{shellWord(w)}
		}
		out = append(out, shellWord(alt))
	}
	if len(out) == 0 {
		out = []string{shellWord(w)}
	}
	return out
}

func patternOperand(name, prev, word string) bool {
	for _, flag := range grokPatternFlags[name] {
		switch {
		case prev == flag:
			return true
		case strings.HasPrefix(flag, "--") && strings.HasPrefix(word, flag+"="):
			return true
		case len(flag) == 2 && len(word) > 2 && strings.HasPrefix(word, flag):
			return true
		}
	}
	return false
}

func shellWord(w *syntax.Word) string {
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			b.WriteString(unescapeShell(p.Value))
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, inner := range p.Parts {
				lit, ok := inner.(*syntax.Lit)
				if !ok {
					return literalDir(b.String())
				}
				b.WriteString(lit.Value)
			}
		default:
			return literalDir(b.String())
		}
	}
	return b.String()
}

func literalDir(prefix string) string {
	if i := strings.LastIndex(prefix, "/"); i >= 0 {
		return prefix[:i+1]
	}
	if pathLike(prefix) {
		return prefix
	}
	return ""
}

func unescapeShell(s string) string {
	if !strings.Contains(s, `\`) {
		return s
	}
	var b strings.Builder
	escaped := false
	for _, c := range s {
		if c == '\\' && !escaped {
			escaped = true
			continue
		}
		escaped = false
		b.WriteRune(c)
	}
	return b.String()
}
