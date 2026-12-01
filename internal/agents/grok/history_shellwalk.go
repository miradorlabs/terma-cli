package grok

import (
	"cmp"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

type shellUnit struct {
	dir    string
	word   string
	forced bool
}

type shellState struct {
	cur, prev string
	stack     []string
}

func (s shellState) scoped() shellState {
	s.stack = slices.Clone(s.stack)
	return s
}

type shellWalk struct {
	paths *grokPaths
	units []shellUnit
}

func (w *shellWalk) parse(command, start string) []shellUnit {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		for _, word := range strings.FieldsFunc(command, func(c rune) bool { return strings.ContainsRune(" \t\n;&|<>()`'\"", c) }) {
			w.add(start, word, false)
		}
		return w.units
	}
	w.stmts(file.Stmts, shellState{cur: start})
	return w.units
}

func (w *shellWalk) add(dir, word string, forced bool) {
	w.units = append(w.units, shellUnit{dir: dir, word: word, forced: forced})
}

func (w *shellWalk) stmts(list []*syntax.Stmt, st shellState) shellState {
	for _, s := range list {
		st = w.stmt(s, st)
	}
	return st
}

func (w *shellWalk) stmt(s *syntax.Stmt, st shellState) shellState {
	if s == nil {
		return st
	}
	for _, rd := range s.Redirs {
		if rd.Word != nil {
			w.word(rd.Word, st)
		}
		if rd.Hdoc != nil {
			w.substs(rd.Hdoc, st)
		}
	}
	switch c := s.Cmd.(type) {
	case nil:
		return st
	case *syntax.CallExpr:
		return w.call(c, st)
	case *syntax.BinaryCmd:
		if c.Op == syntax.Pipe || c.Op == syntax.PipeAll {
			w.stmt(c.X, st.scoped())
			w.stmt(c.Y, st.scoped())
			return st
		}
		return w.stmt(c.Y, w.stmt(c.X, st))
	case *syntax.Subshell:
		w.stmts(c.Stmts, st.scoped())
		return st
	case *syntax.Block:
		return w.stmts(c.Stmts, st)
	case *syntax.IfClause:
		for clause := c; clause != nil; clause = clause.Else {
			w.stmts(clause.Then, w.stmts(clause.Cond, st.scoped()))
		}
		return st
	case *syntax.WhileClause:
		w.stmts(c.Do, w.stmts(c.Cond, st.scoped()))
		return st
	case *syntax.ForClause:
		w.nested(c.Loop, st)
		w.stmts(c.Do, st.scoped())
		return st
	case *syntax.CaseClause:
		w.word(c.Word, st)
		for _, item := range c.Items {
			w.stmts(item.Stmts, st.scoped())
		}
		return st
	case *syntax.DeclClause:
		w.assigns(c.Args, st)
		return st
	}
	w.nested(s.Cmd, st)
	return st
}

func (w *shellWalk) nested(n syntax.Node, st shellState) {
	syntax.Walk(n, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.Stmt:
			w.stmt(node, st.scoped())
			return false
		case *syntax.Word:
			w.word(node, st)
			return false
		}
		return true
	})
}

func (w *shellWalk) word(word *syntax.Word, st shellState) {
	for _, text := range braceWords(word) {
		w.add(st.cur, text, false)
	}
	w.substs(word, st)
}

func (w *shellWalk) substs(n syntax.Node, st shellState) {
	syntax.Walk(n, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.Word:
			if node != n {
				w.word(node, st)
				return false
			}
		case *syntax.CmdSubst:
			w.stmts(node.Stmts, st.scoped())
			return false
		case *syntax.ProcSubst:
			w.stmts(node.Stmts, st.scoped())
			return false
		}
		return true
	})
}

func (w *shellWalk) assigns(list []*syntax.Assign, st shellState) {
	for _, a := range list {
		if a.Value != nil {
			w.word(a.Value, st)
		}
		if a.Array != nil {
			for _, e := range a.Array.Elems {
				if e.Value != nil {
					w.word(e.Value, st)
				}
			}
		}
	}
}

func (w *shellWalk) call(c *syntax.CallExpr, st shellState) shellState {
	w.assigns(c.Assigns, st)
	if len(c.Args) == 0 {
		return st
	}
	dir := st.cur
	var operands []string
	name, prev, ended, back := "", "", false, false
	for j, arg := range c.Args {
		w.substs(arg, st)
		texts := braceWords(arg)
		switch {
		case j == 0:
			name = filepath.Base(texts[0])
		case ended:
			for _, t := range texts {
				if _, err := os.Lstat(filepath.Join(dir, t)); err == nil && strings.HasPrefix(t, "-") {
					w.add(dir, "./"+t, false)
				}
			}
		case slices.ContainsFunc(texts, func(t string) bool { return patternOperand(name, prev, t) }):
			texts = []string{""}
		}
		dirArg := j > 0 && !ended && slices.Contains(grokDirFlags, prev)
		for _, t := range texts {
			isFlag := !ended && strings.HasPrefix(t, "-")
			back = back || j > 0 && t == "-"
			w.add(dir, t, dirArg || j > 0 && !isFlag && (name == "cd" || name == "pushd"))
			if dirArg {
				dir = w.move(dir, t)
			}
			if d, ok := attachedDir(t); ok && j > 0 && !ended {
				dir = w.move(dir, d)
			}
			if j > 0 && !isFlag {
				operands = append(operands, t)
			}
		}
		ended = ended || j > 0 && len(texts) == 1 && texts[0] == "--"
		prev = texts[len(texts)-1]
	}
	return w.chdir(name, operands, back, st)
}

func (w *shellWalk) chdir(name string, operands []string, back bool, st shellState) shellState {
	switch name {
	case "cd", "pushd":
		next := st.cur
		switch {
		case back:
			next = cmp.Or(st.prev, st.cur)
		case len(operands) > 0:
			next = w.move(st.cur, operands[0])
		case name == "cd" && w.paths.home != "":
			next = w.move(st.cur, w.paths.home)
		}
		if name == "pushd" {
			st.stack = append(slices.Clone(st.stack), st.cur)
		}
		st.prev, st.cur = st.cur, next
	case "popd":
		if n := len(st.stack); n > 0 {
			st.prev, st.cur, st.stack = st.cur, st.stack[n-1], slices.Clone(st.stack[:n-1])
		}
	}
	return st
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

func (w *shellWalk) move(cur, target string) string {
	abs, _, ok := w.paths.resolve(cur, target)
	if !ok {
		return cur
	}
	resolved, err := filepath.EvalSymlinks(abs)
	if err != nil {
		return cur
	}
	if info, err := os.Stat(resolved); err != nil || !info.IsDir() {
		return cur
	}
	return resolved
}
