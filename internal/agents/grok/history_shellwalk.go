package grok

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const grokShellDirsMax = 8

var grokDirFlags = map[string][]string{
	"git":  {"-C"},
	"tar":  {"-C", "--directory"},
	"make": {"-C", "--directory"},
}

var grokValueOps = []syntax.ParExpOperator{
	syntax.AlternateUnset, syntax.AlternateUnsetOrNull, syntax.DefaultUnset, syntax.DefaultUnsetOrNull,
	syntax.ErrorUnset, syntax.ErrorUnsetOrNull, syntax.AssignUnset, syntax.AssignUnsetOrNull,
}

type shellUnit struct {
	dirs   []string
	word   string
	forced bool
}

type shellState struct {
	dirs  []string
	prev  string
	stack []string
}

func (s shellState) scoped() shellState {
	s.dirs, s.stack = slices.Clone(s.dirs), slices.Clone(s.stack)
	return s
}

func mergeStates(base shellState, others ...shellState) shellState {
	out := base.scoped()
	for _, o := range others {
		for _, d := range o.dirs {
			if !slices.Contains(out.dirs, d) && len(out.dirs) < grokShellDirsMax {
				out.dirs = append(out.dirs, d)
			}
		}
	}
	return out
}

type shellWalk struct {
	paths *grokPaths
	units []shellUnit
}

func (w *shellWalk) parse(command, start, prev string) []shellUnit {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		for _, word := range strings.FieldsFunc(command, func(c rune) bool { return strings.ContainsRune(" \t\n;&|<>()`'\"", c) }) {
			w.add([]string{start}, word, false)
		}
		return w.units
	}
	w.stmts(file.Stmts, shellState{dirs: []string{start}, prev: prev})
	return w.units
}

func (w *shellWalk) add(dirs []string, word string, forced bool) {
	w.units = append(w.units, shellUnit{dirs: dirs, word: word, forced: forced})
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
	if s.Background || s.Coprocess {
		w.cmd(s.Cmd, st.scoped())
		return st
	}
	return w.cmd(s.Cmd, st)
}

func (w *shellWalk) cmd(cmd syntax.Command, st shellState) shellState {
	switch c := cmd.(type) {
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
		left := w.stmt(c.X, st)
		return mergeStates(w.stmt(c.Y, left.scoped()), left)
	case *syntax.Subshell:
		w.stmts(c.Stmts, st.scoped())
		return st
	case *syntax.Block:
		return w.stmts(c.Stmts, st)
	case *syntax.TimeClause:
		return w.stmt(c.Stmt, st)
	case *syntax.IfClause:
		exits := []shellState{}
		cur := st
		for clause := c; clause != nil; clause = clause.Else {
			cur = w.stmts(clause.Cond, cur.scoped())
			exits = append(exits, w.stmts(clause.Then, cur.scoped()), cur)
		}
		return mergeStates(st, exits...)
	case *syntax.WhileClause:
		cond := w.stmts(c.Cond, st.scoped())
		body := w.stmts(c.Do, cond.scoped())
		return mergeStates(st, cond, body, w.stmts(c.Do, mergeStates(cond, body)))
	case *syntax.ForClause:
		w.nested(c.Loop, st)
		body := w.stmts(c.Do, st.scoped())
		return mergeStates(st, body, w.stmts(c.Do, mergeStates(st, body)))
	case *syntax.CaseClause:
		w.word(c.Word, st)
		exits := []shellState{}
		for _, item := range c.Items {
			for _, p := range item.Patterns {
				w.substs(p, st)
			}
			exits = append(exits, w.stmts(item.Stmts, st.scoped()))
		}
		return mergeStates(st, exits...)
	case *syntax.DeclClause:
		w.assigns(c.Args, st)
		return st
	case *syntax.TestClause:
		w.test(c.X, st)
		return st
	}
	w.nested(cmd, st)
	return st
}

func (w *shellWalk) test(x syntax.TestExpr, st shellState) {
	switch t := x.(type) {
	case *syntax.BinaryTest:
		w.test(t.X, st)
		if y, ok := t.Y.(*syntax.Word); ok && slices.Contains([]syntax.BinTestOperator{syntax.TsMatch, syntax.TsMatchShort, syntax.TsNoMatch, syntax.TsReMatch}, t.Op) {
			w.substs(y, st)
			return
		}
		w.test(t.Y, st)
	case *syntax.UnaryTest:
		w.test(t.X, st)
	case *syntax.ParenTest:
		w.test(t.X, st)
	case *syntax.Word:
		w.word(t, st)
	}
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
		w.add(st.dirs, text, false)
	}
	w.substs(word, st)
}

func (w *shellWalk) substs(n syntax.Node, st shellState) {
	syntax.Walk(n, func(node syntax.Node) bool {
		switch node := node.(type) {
		case *syntax.CmdSubst:
			w.stmts(node.Stmts, st.scoped())
			return false
		case *syntax.ProcSubst:
			w.stmts(node.Stmts, st.scoped())
			return false
		case *syntax.ParamExp:
			w.paramExp(node, st)
			return false
		case *syntax.Word:
			if node != n {
				w.word(node, st)
				return false
			}
		}
		return true
	})
}

func (w *shellWalk) paramExp(p *syntax.ParamExp, st shellState) {
	if p.Exp != nil && p.Exp.Word != nil {
		if slices.Contains(grokValueOps, p.Exp.Op) {
			w.word(p.Exp.Word, st)
		} else {
			w.substs(p.Exp.Word, st)
		}
	}
	if p.Index != nil {
		w.substs(p.Index, st)
	}
	if p.Slice != nil {
		for _, e := range []syntax.ArithmExpr{p.Slice.Offset, p.Slice.Length} {
			if e != nil {
				w.substs(e, st)
			}
		}
	}
	if p.Repl != nil {
		for _, e := range []*syntax.Word{p.Repl.Orig, p.Repl.With} {
			if e != nil {
				w.substs(e, st)
			}
		}
	}
}

func (w *shellWalk) assigns(list []*syntax.Assign, st shellState) {
	for _, a := range list {
		if a.Index != nil {
			w.substs(a.Index, st)
		}
		if a.Value != nil {
			w.word(a.Value, st)
		}
		if a.Array != nil {
			for _, e := range a.Array.Elems {
				if e.Index != nil {
					w.substs(e.Index, st)
				}
				if e.Value != nil {
					w.word(e.Value, st)
				}
			}
		}
	}
}

func (w *shellWalk) move(dirs []string, target string) []string {
	out := make([]string, 0, len(dirs))
	for _, d := range dirs {
		if next := w.moveOne(d, target); !slices.Contains(out, next) {
			out = append(out, next)
		}
	}
	return out
}

func (w *shellWalk) moveOne(cur, target string) string {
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
