package grok

import (
	"cmp"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const grokGlobMax = 256

var (
	grokSchemeURL = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)
	grokEnvName   = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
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
	base := cmp.Or(out.CurrentDir, cwd)
	for _, cmd := range shellCommands(*in.Command) {
		for i, word := range cmd {
			forced := i > 0 && (cmd[i-1] == "cd" || cmd[i-1] == "pushd" || cmd[i-1] == "-C" || cmd[i-1] == "--git-dir")
			for _, tok := range shellOperands(word) {
				v = max(v, r.tokenVerdict(base, tok, forced))
			}
		}
	}
	tasks := r.taskOf[t.id]
	if out.Type == "BackgroundTaskStarted" && out.TaskID != "" {
		tasks = append(tasks, out.TaskID)
	}
	for _, id := range tasks {
		r.tasks[id] = max(r.tasks[id], v)
	}
	return v
}

func shellOperands(word string) []string {
	switch {
	case word == "":
		return nil
	case strings.HasPrefix(word, "--"):
		if _, v, ok := strings.Cut(word, "="); ok {
			return []string{v}
		}
		return nil
	case strings.HasPrefix(word, "-"):
		if len(word) > 2 && strings.ContainsAny(word[2:3], "/~.") {
			return []string{word[2:]}
		}
		return nil
	}
	if k, v, ok := strings.Cut(word, "="); ok && grokEnvName.MatchString(k) {
		return []string{v}
	}
	return []string{word}
}

func (r *grokReplay) tokenVerdict(base, tok string, forced bool) grokVerdict {
	if tok == "" || grokSchemeURL.MatchString(tok) && !strings.HasPrefix(tok, "file://") {
		return grokAllow
	}
	judged := forced || pathLike(tok) || strings.HasPrefix(tok, "./") || strings.HasPrefix(tok, "../") || tok == "." || tok == ".."
	if !judged {
		first, _, _ := strings.Cut(tok, "/")
		if first == "" || base == "" || strings.ContainsAny(first, "*?[") {
			return grokAllow
		}
		if _, err := os.Lstat(filepath.Join(base, first)); err != nil {
			return grokAllow
		}
	}
	if i := strings.IndexAny(tok, "*?["); i >= 0 {
		return r.globVerdict(base, tok, i)
	}
	v, _, _ := r.paths.judge(base, tok, false, true)
	return v
}

func (r *grokReplay) globVerdict(base, tok string, meta int) grokVerdict {
	prefix := tok[:meta]
	dir := "."
	if i := strings.LastIndex(prefix, "/"); i >= 0 {
		dir = prefix[:i+1]
	}
	if dir == "." || dir == "" {
		dir = base
	}
	v, _, _ := r.paths.judge(base, dir, true, true)
	if v == grokTaint {
		return v
	}
	pattern, _, ok := r.paths.resolve(base, tok)
	if !ok {
		return grokTaint
	}
	parent, last := filepath.Split(pattern)
	if strings.ContainsAny(parent, "*?[") {
		return max(v, grokStrip)
	}
	matches, over := globOne(parent, last)
	if over {
		return max(v, grokStrip)
	}
	for _, m := range matches {
		mv, _, _ := r.paths.judge(base, m, false, true)
		v = max(v, mv)
	}
	return v
}

func globOne(dir, pattern string) ([]string, bool) {
	if _, err := filepath.Match(pattern, ""); err != nil {
		return nil, false
	}
	f, err := os.Open(dir)
	if err != nil {
		return nil, false
	}
	defer func() { _ = f.Close() }()
	var out []string
	for {
		names, err := f.Readdirnames(512)
		for _, n := range names {
			if ok, _ := filepath.Match(pattern, n); ok {
				if out = append(out, filepath.Join(dir, n)); len(out) > grokGlobMax {
					return nil, true
				}
			}
		}
		if err != nil {
			return out, false
		}
	}
}

func shellCommands(command string) [][]string {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return [][]string{strings.Fields(command)}
	}
	var out [][]string
	syntax.Walk(file, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CallExpr:
			var words []string
			for _, a := range n.Assigns {
				if a.Value != nil {
					words = append(words, shellWord(a.Value))
				}
			}
			for _, w := range n.Args {
				words = append(words, shellWord(w))
			}
			out = append(out, words)
		case *syntax.Redirect:
			if n.Word != nil {
				out = append(out, []string{shellWord(n.Word)})
			}
		case *syntax.DeclClause:
			var words []string
			for _, a := range n.Args {
				if a.Value != nil {
					words = append(words, shellWord(a.Value))
				}
			}
			out = append(out, words)
		}
		return true
	})
	return out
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
	if !pathLike(prefix) {
		return ""
	}
	if i := strings.LastIndex(prefix, "/"); i >= 0 {
		return prefix[:i+1]
	}
	return prefix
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
