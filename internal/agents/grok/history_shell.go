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

func (r *grokReplay) globVerdict(base, tok string) grokVerdict {
	pattern, _, ok := r.paths.resolve(base, tok)
	if !ok {
		return grokTaint
	}
	dir := pattern[:strings.LastIndex(pattern[:strings.IndexAny(pattern, "*?[")], "/")+1]
	v, owner, _ := r.paths.judge("", dir, true, true)
	if v == grokTaint {
		return v
	}
	matches, over, deep := globBounded(pattern)
	if over {
		if !deep && (owner == grokOwnerCollected || owner == grokOwnerNone && r.paths.global()) {
			return max(v, grokStrip)
		}
		return grokTaint
	}
	for _, m := range matches {
		mv, _, _ := r.paths.judge("", m, false, true)
		v = max(v, mv)
	}
	return v
}

func globBounded(pattern string) (matches []string, over, deep bool) {
	paths := []string{""}
	parts := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	for i, part := range parts {
		if part == "" {
			continue
		}
		last := i == len(parts)-1
		var next []string
		if !strings.ContainsAny(part, "*?[") {
			for _, p := range paths {
				next = append(next, p+"/"+part)
			}
		} else {
			if _, err := filepath.Match(part, ""); err != nil {
				return nil, false, false
			}
			for _, p := range paths {
				names, err := listNames(cmp.Or(p, "/"))
				if err != nil {
					return nil, true, !last
				}
				for _, n := range names {
					if ok, _ := filepath.Match(part, n); !ok {
						continue
					}
					if info, err := os.Stat(p + "/" + n); last || err == nil && info.IsDir() {
						next = append(next, p+"/"+n)
					}
				}
				if len(next) > grokGlobMax {
					return nil, true, !last
				}
			}
		}
		paths = next
	}
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			matches = append(matches, p)
		}
	}
	return matches, false, false
}

func listNames(dir string) ([]string, error) {
	f, err := os.Open(dir)
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.IsDir() {
		return nil, err
	}
	return f.Readdirnames(-1)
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
			for _, w := range n.Args {
				words = append(words, shellWord(w))
			}
			out = append(out, words)
		case *syntax.Word:
			out = append(out, []string{shellWord(n)})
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
