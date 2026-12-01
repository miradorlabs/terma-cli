package grok

import (
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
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
	meta := strings.IndexAny(pattern, "*?[")
	if meta < 0 {
		v, _, _ := r.paths.judge("", pattern, false, true)
		return v
	}
	v, owner, _ := r.paths.judge("", pattern[:strings.LastIndex(pattern[:meta], "/")+1], true, true)
	if _, err := os.Lstat(pattern); err == nil {
		lv, _, _ := r.paths.judge("", pattern, false, true)
		v = max(v, lv)
	}
	if v == grokTaint {
		return v
	}
	g := globBounded(pattern)
	for _, d := range g.dirs {
		dv, _, _ := r.paths.judge("", d, true, true)
		v = max(v, dv)
	}
	for _, m := range g.missing {
		if r.paths.owner(m) == grokOwnerExcluded {
			return grokTaint
		}
	}
	switch {
	case v == grokTaint:
		return v
	case g.over:
		if !g.deep && (owner == grokOwnerCollected || owner == grokOwnerNone && r.paths.global()) {
			return max(v, grokStrip)
		}
		return grokTaint
	}
	for _, m := range g.matches {
		mv, _, _ := r.paths.judge("", m, false, true)
		v = max(v, mv)
	}
	return v
}

type grokGlob struct {
	matches, dirs, missing []string
	over, deep             bool
}

func globBounded(pattern string) grokGlob {
	var g grokGlob
	paths := []string{""}
	parts := strings.Split(strings.TrimPrefix(pattern, "/"), "/")
	wild := false
	for i, part := range parts {
		if part == "" {
			continue
		}
		last := i == len(parts)-1
		var next []string
		if !strings.ContainsAny(part, "*?[") {
			for _, p := range paths {
				cand := p + "/" + part
				if !wild {
					next = append(next, cand)
					continue
				}
				info, err := os.Stat(cand)
				switch {
				case errors.Is(err, fs.ErrNotExist):
					g.missing = append(g.missing, cand)
				case err != nil:
					return grokGlob{over: true, deep: true}
				case last:
					next = append(next, cand)
				case info.IsDir():
					next = append(next, cand)
					g.dirs = append(g.dirs, cand)
				}
			}
			paths = next
			continue
		}
		if _, err := filepath.Match(part, ""); err != nil {
			return grokGlob{}
		}
		for _, p := range paths {
			if wild {
				g.dirs = append(g.dirs, cmp.Or(p, "/"))
			}
			err := eachName(cmp.Or(p, "/"), func(n string) bool {
				if ok, _ := filepath.Match(part, n); !ok {
					return true
				}
				if last {
					next = append(next, p+"/"+n)
				} else if info, err := os.Stat(p + "/" + n); err == nil && info.IsDir() {
					next = append(next, p+"/"+n)
					g.dirs = append(g.dirs, p+"/"+n)
				}
				return len(next) <= grokGlobMax
			})
			if err != nil || len(next) > grokGlobMax {
				g.over, g.deep = true, err != nil || !last
				return g
			}
		}
		paths, wild = next, true
	}
	for _, p := range paths {
		if _, err := os.Lstat(p); err == nil {
			g.matches = append(g.matches, p)
		}
	}
	return g
}

func eachName(dir string, fn func(string) bool) error {
	f, err := os.Open(dir)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.IsDir() {
		return err
	}
	for {
		names, err := f.Readdirnames(512)
		for _, n := range names {
			if !fn(n) {
				return nil
			}
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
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
