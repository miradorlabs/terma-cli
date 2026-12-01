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

const (
	grokGlobMax   = 4096
	grokShellDirs = 32
)

var grokPatternFlags = map[string][]string{
	"find":  {"-name", "-iname", "-path", "-ipath", "-wholename", "-iwholename", "-regex", "-iregex", "-lname", "-ilname"},
	"rg":    {"-g", "--glob", "--iglob", "-e", "--regexp"},
	"grep":  {"-e", "--regexp", "--include", "--exclude", "--exclude-dir"},
	"egrep": {"-e", "--regexp", "--include", "--exclude", "--exclude-dir"},
	"fgrep": {"-e", "--regexp", "--include", "--exclude", "--exclude-dir"},
}

var grokDirFlags = []string{"cd", "pushd", "-C", "--git-dir", "--work-tree", "--directory"}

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
	cmds := shellCommands(*in.Command)
	bases := append([]string{base, cwd}, r.shellDirs...)
	for _, cmd := range cmds {
		for i, word := range cmd {
			if i == 0 || !slices.Contains(grokDirFlags, cmd[i-1]) {
				continue
			}
			for _, b := range slices.Clone(bases) {
				if abs, _, ok := r.paths.resolve(b, word); ok && !slices.Contains(bases, abs) {
					bases = append(bases, abs)
				}
			}
		}
	}
	for _, cmd := range cmds {
		for i, word := range cmd {
			forced := i > 0 && slices.Contains(grokDirFlags, cmd[i-1])
			for _, tok := range shellOperands(word) {
				v = max(v, r.tokenVerdict(base, tok, forced))
				for _, b := range bases[1:] {
					if b != base && relativeUnder(b, tok) {
						v = max(v, r.tokenVerdict(b, tok, forced))
					}
				}
			}
		}
	}
	for _, b := range bases {
		if b != "" && !slices.Contains(r.shellDirs, b) && len(r.shellDirs) < grokShellDirs {
			r.shellDirs = append(r.shellDirs, b)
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

func relativeUnder(base, tok string) bool {
	if tok == "" || base == "" || pathLike(tok) {
		return false
	}
	probe := tok
	if first, _, _ := strings.Cut(tok, "/"); first != "." && first != ".." {
		probe = first
	}
	if strings.ContainsAny(probe, "*?[") {
		probe = filepath.Dir(probe[:strings.IndexAny(probe, "*?[")] + "x")
	}
	_, err := os.Lstat(filepath.Join(base, probe))
	return err == nil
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
		if len(word) <= 2 {
			return nil
		}
		rest := word[2:]
		out := []string{rest}
		if i := strings.IndexAny(rest, "/~"); i > 0 {
			out = append(out, rest[i:])
		}
		return out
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

func shellCommands(command string) [][]string {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return [][]string{strings.FieldsFunc(command, func(c rune) bool { return strings.ContainsRune(" \t\n;&|<>()`'\"", c) })}
	}
	var out [][]string
	patterns := map[*syntax.Word]bool{}
	syntax.Walk(file, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CallExpr:
			var words []string
			name, prev, ended := "", "", false
			for j, w := range n.Args {
				texts := braceWords(w)
				if j == 0 && len(texts) > 0 {
					name = filepath.Base(texts[0])
				}
				pattern := j > 0 && !ended && slices.ContainsFunc(texts, func(t string) bool { return patternOperand(name, prev, t) })
				if pattern {
					patterns[w], texts = true, []string{""}
				}
				ended = ended || len(texts) == 1 && texts[0] == "--"
				words = append(words, texts...)
				prev = texts[len(texts)-1]
			}
			out = append(out, words)
		case *syntax.Word:
			if !patterns[n] {
				out = append(out, braceWords(n))
			}
		}
		return true
	})
	return out
}

func braceWords(w *syntax.Word) []string {
	copied := &syntax.Word{Parts: slices.Clone(w.Parts)}
	syntax.SplitBraces(copied)
	var out []string
	for alt, err := range expand.BracesSeq(nil, copied) {
		if err != nil {
			return []string{"/\x00"}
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
