package grok

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

type shellUnit struct {
	dirs   []string
	words  []string
	forced []bool
}

type shellWalk struct {
	paths *grokPaths
	units []shellUnit
	stack []string
}

func (w *shellWalk) parse(command, start string) []shellUnit {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		words := strings.FieldsFunc(command, func(c rune) bool { return strings.ContainsRune(" \t\n;&|<>()`'\"", c) })
		return []shellUnit{{dirs: []string{start}, words: words, forced: make([]bool, len(words))}}
	}
	w.stmts(file.Stmts, start)
	return w.units
}

func (w *shellWalk) stmts(list []*syntax.Stmt, cur string) string {
	for _, s := range list {
		cur = w.stmt(s, cur)
	}
	return cur
}

func (w *shellWalk) stmt(s *syntax.Stmt, cur string) string {
	if s == nil {
		return cur
	}
	for _, rd := range s.Redirs {
		if rd.Word != nil {
			w.word(rd.Word, cur)
		}
	}
	switch c := s.Cmd.(type) {
	case nil:
		return cur
	case *syntax.CallExpr:
		return w.call(c, cur)
	case *syntax.BinaryCmd:
		next := w.stmt(c.X, cur)
		if c.Op == syntax.Pipe || c.Op == syntax.PipeAll {
			w.stmt(c.Y, cur)
			return cur
		}
		return w.stmt(c.Y, next)
	case *syntax.Subshell:
		w.stmts(c.Stmts, cur)
		return cur
	case *syntax.Block:
		return w.stmts(c.Stmts, cur)
	}
	syntax.Walk(s.Cmd, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.Stmt:
			w.stmt(n, cur)
			return false
		case *syntax.Word:
			w.word(n, cur)
			return false
		}
		return true
	})
	return cur
}

func (w *shellWalk) word(word *syntax.Word, cur string) {
	texts := braceWords(word)
	w.units = append(w.units, shellUnit{dirs: []string{cur}, words: texts, forced: make([]bool, len(texts))})
	w.substs(word, cur)
}

func (w *shellWalk) substs(word *syntax.Word, cur string) {
	syntax.Walk(word, func(n syntax.Node) bool {
		switch n := n.(type) {
		case *syntax.CmdSubst:
			w.stmts(n.Stmts, cur)
			return false
		case *syntax.ProcSubst:
			w.stmts(n.Stmts, cur)
			return false
		}
		return true
	})
}

func (w *shellWalk) call(c *syntax.CallExpr, cur string) string {
	for _, a := range c.Assigns {
		if a.Value != nil {
			w.word(a.Value, cur)
		}
	}
	if len(c.Args) == 0 {
		return cur
	}
	u := shellUnit{dirs: []string{cur}}
	var operands []string
	name, prev, ended, back := "", "", false, false
	for j, arg := range c.Args {
		w.substs(arg, cur)
		texts := braceWords(arg)
		switch {
		case j == 0:
			name = filepath.Base(texts[0])
		case ended:
			for k, t := range texts {
				if strings.HasPrefix(t, "-") {
					texts[k] = "./" + t
				}
			}
		case slices.ContainsFunc(texts, func(t string) bool { return patternOperand(name, prev, t) }):
			texts = []string{""}
		}
		dirArg := j > 0 && !ended && slices.Contains(grokDirFlags, prev)
		for _, t := range texts {
			isFlag := !ended && strings.HasPrefix(t, "-")
			back = back || j > 0 && t == "-"
			u.words = append(u.words, t)
			u.forced = append(u.forced, dirArg || j > 0 && !isFlag && (name == "cd" || name == "pushd"))
			if dirArg {
				u.dirs = w.addDir(u.dirs, cur, t)
			}
			if d, ok := attachedDir(t); ok && j > 0 && !ended {
				u.dirs = w.addDir(u.dirs, cur, d)
			}
			if j > 0 && !isFlag {
				operands = append(operands, t)
			}
		}
		ended = ended || j > 0 && len(texts) == 1 && texts[0] == "--"
		prev = texts[len(texts)-1]
	}
	w.units = append(w.units, u)
	switch name {
	case "cd", "pushd":
		if back {
			return cur
		}
		target := w.paths.home
		if len(operands) > 0 {
			target = operands[0]
		}
		if name == "pushd" {
			w.stack = append(w.stack, cur)
		}
		if d, ok := w.dir(cur, target); ok {
			return d
		}
	case "popd":
		if n := len(w.stack); n > 0 {
			d := w.stack[n-1]
			w.stack = w.stack[:n-1]
			return d
		}
	}
	return cur
}

func attachedDir(t string) (string, bool) {
	for _, flag := range []string{"--directory=", "--work-tree=", "--git-dir="} {
		if v, ok := strings.CutPrefix(t, flag); ok {
			return v, v != ""
		}
	}
	if v, ok := strings.CutPrefix(t, "-C"); ok && v != "" {
		return v, true
	}
	return "", false
}

func (w *shellWalk) dir(cur, target string) (string, bool) {
	abs, _, ok := w.paths.resolve(cur, target)
	if !ok {
		return "", false
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return "", false
	}
	info, err := os.Stat(resolved)
	return resolved, err == nil && info.IsDir()
}

func (w *shellWalk) addDir(dirs []string, cur, target string) []string {
	if d, ok := w.dir(cur, target); ok && !slices.Contains(dirs, d) {
		return append(dirs, d)
	}
	return dirs
}
