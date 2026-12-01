package grok

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

const (
	grokShellDirsMax  = 32
	grokShellUnitsMax = 20000
	grokShellLoopMax  = 32
)

var grokDirFlags = map[string][]string{
	"git":   {"-C"},
	"tar":   {"-C", "--directory"},
	"make":  {"-C", "--directory"},
	"env":   {"-C", "--chdir"},
	"sudo":  {"-D", "--chdir"},
	"go":    {"-C"},
	"pnpm":  {"-C", "--dir"},
	"yarn":  {"--cwd"},
	"ninja": {"-C"},
}

var grokLiteralPath = regexp.MustCompile(`(?:^|[\s'"=(])((?:/[^/\s'"` + "`" + `;|&<>(){}$*?\[]|~/)[^\s'"` + "`" + `;|&<>(){}$*?\[]*)`)

var grokValueOps = []syntax.ParExpOperator{
	syntax.AlternateUnset, syntax.AlternateUnsetOrNull, syntax.DefaultUnset, syntax.DefaultUnsetOrNull,
	syntax.ErrorUnset, syntax.ErrorUnsetOrNull, syntax.AssignUnset, syntax.AssignUnsetOrNull,
}

type shellUnit struct {
	dirs    []string
	word    string
	forced  bool
	over    bool
	literal bool
}

type shellState struct {
	dirs  []string
	ghost []string
	prev  string
	stack []string
	over  bool
}

func (s shellState) scoped() shellState {
	s.dirs, s.stack = slices.Clone(s.dirs), slices.Clone(s.stack)
	return s
}

func mergeStates(base shellState, others ...shellState) shellState {
	for len(base.dirs) == 0 && len(others) > 0 {
		base, others = others[0], others[1:]
	}
	out := base.scoped()
	for _, o := range others {
		out.over = out.over || o.over
		for _, d := range o.dirs {
			switch {
			case slices.Contains(out.dirs, d):
			case len(out.dirs) < grokShellDirsMax:
				out.dirs = append(out.dirs, d)
			default:
				out.over = true
			}
		}
	}
	return out
}

type shellWalk struct {
	paths     *grokPaths
	units     []shellUnit
	truncated bool
	start     string
}

func (w *shellWalk) parse(command, start, prev string) ([]shellUnit, shellState) {
	st := shellState{dirs: []string{start}, prev: prev}
	w.start = start
	for _, m := range grokLiteralPath.FindAllStringSubmatch(command, grokShellUnitsMax) {
		w.units = append(w.units, shellUnit{dirs: st.dirs, word: m[1], literal: true})
	}
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		for _, word := range strings.FieldsFunc(command, func(c rune) bool { return strings.ContainsRune(" \t\n;&|<>()`'\"", c) }) {
			w.add(st, st.dirs, word, false)
		}
		return w.units, st
	}
	return w.units, w.stmts(file.Stmts, st)
}

func (w *shellWalk) add(st shellState, dirs []string, word string, forced bool) {
	if len(w.units) >= grokShellUnitsMax {
		w.truncated = true
		return
	}
	w.units = append(w.units, shellUnit{dirs: dirs, word: word, forced: forced, over: st.over})
}

func (w *shellWalk) stmts(list []*syntax.Stmt, st shellState) shellState {
	for _, s := range list {
		st = w.stmt(s, st)
	}
	return st
}

func (w *shellWalk) stmt(s *syntax.Stmt, st shellState) shellState {
	if s == nil || w.truncated {
		return st
	}
	if len(st.dirs) == 0 {
		ghost := st.ghost
		if len(ghost) == 0 {
			ghost = []string{w.start}
		}
		return shellState{ghost: w.stmt(s, shellState{dirs: ghost}).dirs}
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
	end := w.cmd(s.Cmd, st)
	if exits(s) {
		return shellState{ghost: end.dirs}
	}
	return end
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
		ok, fail := w.logic(c, st)
		return mergeStates(ok, fail)
	case *syntax.Subshell:
		w.stmts(c.Stmts, st.scoped())
		return st
	case *syntax.Block:
		return w.stmts(c.Stmts, st)
	case *syntax.TimeClause:
		return w.stmt(c.Stmt, st)
	case *syntax.IfClause:
		var exits []shellState
		cur := st
		for clause := c; clause != nil; clause = clause.Else {
			if len(clause.Cond) == 0 {
				exits = append(exits, w.stmts(clause.Then, cur.scoped()))
				break
			}
			ok, fail := w.sides(clause.Cond, cur.scoped())
			exits = append(exits, w.stmts(clause.Then, ok.scoped()))
			cur = fail
			if clause.Else == nil {
				exits = append(exits, fail)
			}
		}
		return mergeStates(exits[0], exits[1:]...)
	case *syntax.WhileClause:
		return w.loop(c.Cond, c.Do, c.Until, st)
	case *syntax.ForClause:
		w.nested(c.Loop, st)
		return w.loop(nil, c.Do, false, st)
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

func (w *shellWalk) logic(c *syntax.BinaryCmd, st shellState) (ok, fail shellState) {
	xok, xfail := w.side(c.X, st)
	if c.Op == syntax.AndStmt {
		yok, yfail := w.side(c.Y, xok.scoped())
		return yok, mergeStates(xfail, yfail)
	}
	yok, yfail := w.side(c.Y, xfail.scoped())
	return mergeStates(xok, yok), yfail
}

func (w *shellWalk) side(s *syntax.Stmt, st shellState) (ok, fail shellState) {
	if b, isBin := s.Cmd.(*syntax.BinaryCmd); isBin && (b.Op == syntax.AndStmt || b.Op == syntax.OrStmt) && !s.Background && len(s.Redirs) == 0 {
		ok, fail = w.logic(b, st)
	} else if blk, isBlock := s.Cmd.(*syntax.Block); isBlock && !s.Background && len(s.Redirs) == 0 {
		ok, fail = w.sides(blk.Stmts, st)
	} else {
		end := w.stmt(s, st)
		ok, fail = end, end
		switch {
		case exits(s):
			ok, fail = shellState{}, shellState{}
		case movesDir(s):
			fail = mergeStates(st)
		}
	}
	if s.Negated {
		ok, fail = fail, ok
	}
	return ok, fail
}

func (w *shellWalk) sides(list []*syntax.Stmt, st shellState) (ok, fail shellState) {
	ok, fail = st, st
	for i, s := range list {
		if i < len(list)-1 {
			st = w.stmt(s, st)
			continue
		}
		ok, fail = w.side(s, st)
	}
	return ok, fail
}

func exits(s *syntax.Stmt) bool {
	switch commandName(s) {
	case "exit":
		return true
	case "exec":
		call, _ := s.Cmd.(*syntax.CallExpr)
		return call != nil && slices.ContainsFunc(call.Args[1:], func(a *syntax.Word) bool { return !strings.HasPrefix(a.Lit(), "-") })
	}
	return false
}

func movesDir(s *syntax.Stmt) bool {
	name := commandName(s)
	return name == "cd" || name == "pushd" || name == "popd"
}

func commandName(s *syntax.Stmt) string {
	call, isCall := s.Cmd.(*syntax.CallExpr)
	if !isCall || s.Background {
		return ""
	}
	inCommand := false
	for _, arg := range call.Args {
		name := arg.Lit()
		if inCommand && strings.HasPrefix(name, "-") && strings.ContainsAny(name[1:], "vV") {
			return ""
		}
		if name != "builtin" && name != "command" && !strings.HasPrefix(name, "-") {
			return name
		}
		inCommand = inCommand || name == "command"
	}
	return ""
}

func (w *shellWalk) loop(cond, do []*syntax.Stmt, until bool, st shellState) shellState {
	cur := st
	for range grokShellLoopMax {
		ok, fail := w.sides(cond, cur.scoped())
		if until {
			ok, fail = fail, ok
		}
		next := mergeStates(cur, ok, fail, w.stmts(do, ok.scoped()))
		if slices.Equal(next.dirs, cur.dirs) && next.over == cur.over {
			return next
		}
		cur = next
	}
	cur.over = true
	w.stmts(do, w.stmts(cond, cur.scoped()))
	return cur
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
		w.add(st, st.dirs, text, false)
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
