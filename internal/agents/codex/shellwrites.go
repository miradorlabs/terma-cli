package codex

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/applypatch"
)

func shellWrites(command, cwd string) (paths []string, commits []int) {
	file, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		for _, p := range applypatch.Paths(command) {
			if !filepath.IsAbs(p) {
				p = filepath.Join(cwd, p)
			}
			paths = append(paths, filepath.Clean(p))
		}
		return paths, nil
	}
	dir := cwd
	var out []string
	resolve := func(w word) (string, bool) {
		if !w.literal || w.text == "" || (dir == "" && !filepath.IsAbs(w.text)) {
			return "", false
		}
		p := filepath.Clean(w.text)
		if !filepath.IsAbs(p) {
			p = filepath.Join(dir, p)
		}
		return p, true
	}
	made := map[string]bool{}
	add := func(w word) {
		p, ok := resolve(w)
		if !ok || made[p] {
			return
		}
		if info, err := os.Stat(p); err == nil && !info.Mode().IsRegular() {
			return
		} else if err != nil && !made[filepath.Dir(p)] {
			if parent, err := os.Stat(filepath.Dir(p)); err != nil || !parent.IsDir() {
				return
			}
		}
		out = append(out, p)
	}
	type scope struct {
		node syntax.Node
		dir  string
	}
	var stack []scope
	syntax.Walk(file, func(n syntax.Node) bool {
		if n == nil {
			top := stack[len(stack)-1]
			stack = stack[:len(stack)-1]
			switch t := top.node.(type) {
			case *syntax.Subshell, *syntax.CmdSubst, *syntax.ProcSubst:
				dir = top.dir
			case *syntax.BinaryCmd:
				if t.Op == syntax.Pipe || t.Op == syntax.PipeAll {
					dir = top.dir
				}
			case *syntax.IfClause, *syntax.CaseClause, *syntax.WhileClause, *syntax.ForClause:
				if dir != top.dir {
					dir = ""
				}
			}
			return true
		}
		switch n := n.(type) {
		case *syntax.FuncDecl:
			return false
		case *syntax.Stmt:
			for _, patch := range patches(n) {
				for _, p := range applypatch.Paths(patch) {
					if p, ok := resolve(word{p, true}); ok {
						out = append(out, p)
					}
				}
			}
		case *syntax.Redirect:
			if written(n) {
				add(literal(n.Word))
			}
		case *syntax.CallExpr:
			words := wordsOf(n)
			if len(words) > 0 && words[0].text == "cd" {
				switch {
				case len(words) == 2 && words[1].literal && filepath.IsAbs(words[1].text):
					dir = filepath.Clean(words[1].text)
				case len(words) == 2 && words[1].literal && dir != "":
					dir = filepath.Join(dir, words[1].text)
				default:
					dir = ""
				}
			}
			if len(words) > 0 && filepath.Base(words[0].text) == "mkdir" {
				args := make([]string, len(words))
				for i, w := range words {
					args[i] = w.text
				}
				for _, i := range operands(args, "-m", "--mode") {
					if p, ok := resolve(words[i]); ok {
						made[p] = true
					}
				}
			}
			for _, w := range writtenOperands(words) {
				add(w)
			}
			if slices.Contains(committing, gitSubcommand(words)) {
				commits = append(commits, len(out))
			}
		}
		stack = append(stack, scope{n, dir})
		return true
	})
	return out, commits
}

func patches(st *syntax.Stmt) []string {
	call, ok := st.Cmd.(*syntax.CallExpr)
	if !ok {
		return nil
	}
	words := wordsOf(call)
	if len(words) == 0 || filepath.Base(words[0].text) != "apply_patch" {
		return nil
	}
	var out []string
	for _, w := range words[1:] {
		if w.literal {
			out = append(out, w.text)
		}
	}
	for _, r := range st.Redirs {
		if r.Op != syntax.Hdoc && r.Op != syntax.DashHdoc || r.Hdoc == nil {
			continue
		}
		var b strings.Builder
		for _, p := range r.Hdoc.Parts {
			if lit, ok := p.(*syntax.Lit); ok {
				b.WriteString(lit.Value)
			}
		}
		out = append(out, b.String())
	}
	return out
}

func wordsOf(call *syntax.CallExpr) []word {
	words := make([]word, len(call.Args))
	for i, a := range call.Args {
		words[i] = literal(a)
	}
	for len(words) > 0 {
		switch filepath.Base(words[0].text) {
		case "command", "exec":
			words = words[1:]
			for len(words) > 0 && strings.HasPrefix(words[0].text, "-") {
				if strings.ContainsAny(words[0].text, "vV") {
					return nil
				}
				words = words[1:]
			}
		case "env":
			words = words[1:]
			for len(words) > 0 && (strings.HasPrefix(words[0].text, "-") || strings.Contains(words[0].text, "=")) {
				switch a := words[0].text; {
				case a == "-C" || a == "--chdir" || strings.HasPrefix(a, "--chdir="):
					return nil
				case a == "-u":
					words = words[1:]
				}
				words = words[1:]
			}
		default:
			return words
		}
	}
	return words
}

var committing = []string{"commit", "cherry-pick", "revert", "rebase", "am"}

func gitSubcommand(words []word) string {
	if len(words) == 0 || filepath.Base(words[0].text) != "git" {
		return ""
	}
	for i := 1; i < len(words); i++ {
		switch a := words[i].text; {
		case a == "-C" || a == "-c" || a == "--git-dir" || a == "--work-tree" || a == "--namespace":
			i++
		case !strings.HasPrefix(a, "-"):
			return a
		}
	}
	return ""
}

func written(r *syntax.Redirect) bool {
	if r.N != nil && r.N.Value != "1" {
		return false
	}
	switch r.Op {
	case syntax.RdrOut, syntax.AppOut, syntax.RdrClob, syntax.RdrAll, syntax.AppAll:
		return true
	case syntax.DplOut:
		w := literal(r.Word)
		return w.literal && w.text != "-" && strings.Trim(w.text, "0123456789") != ""
	}
	return false
}

type word struct {
	text    string
	literal bool
}

func literal(w *syntax.Word) word {
	var b strings.Builder
	for _, part := range w.Parts {
		switch p := part.(type) {
		case *syntax.Lit:
			if strings.ContainsAny(p.Value, "*?[{\\") || strings.HasPrefix(p.Value, "~") {
				return word{}
			}
			b.WriteString(p.Value)
		case *syntax.SglQuoted:
			b.WriteString(p.Value)
		case *syntax.DblQuoted:
			for _, inner := range p.Parts {
				l, ok := inner.(*syntax.Lit)
				if !ok {
					return word{}
				}
				b.WriteString(l.Value)
			}
		default:
			return word{}
		}
	}
	return word{b.String(), true}
}

func writtenOperands(words []word) []word {
	if len(words) > 2 && filepath.Base(words[0].text) == "git" && words[1].text == "mv" {
		words = words[1:]
	}
	args := make([]string, len(words))
	for i, w := range words {
		args[i] = w.text
		if !w.literal {
			args[i] = "$"
		}
	}
	var out []word
	for _, i := range writtenIndexes(args) {
		out = append(out, words[i])
	}
	if len(out) > 0 && (filepath.Base(args[0]) == "cp" || filepath.Base(args[0]) == "mv") {
		dest := out[len(out)-1]
		for _, i := range operands(args) {
			if src := words[i]; src != dest {
				out = append(out, word{filepath.Join(dest.text, filepath.Base(src.text)), dest.literal && src.literal})
			}
		}
	}
	return out
}

func writtenIndexes(args []string) []int {
	if len(args) == 0 {
		return nil
	}
	ops := operands(args)
	has := func(flags ...string) bool {
		return slices.ContainsFunc(args[1:], func(a string) bool { return slices.Contains(flags, a) })
	}
	switch filepath.Base(args[0]) {
	case "tee":
		return ops
	case "sed", "gsed":
		return inPlaceOperands(args, "ef")
	case "perl":
		return inPlaceOperands(args, "eE")
	case "gofmt", "goimports":
		if has("-w") {
			return ops
		}
	case "prettier":
		if has("--write", "-w") {
			return operands(args, "--config", "--ignore-path", "--plugin", "--parser", "--log-level",
				"--cache-location", "--cache-strategy", "--stdin-filepath")
		}
	case "biome":
		ops := operands(args, "--config-path", "--stdin-file-path", "--vcs-root", "--log-level",
			"--max-diagnostics", "--diagnostic-level", "--reporter", "--log-kind")
		if has("--write", "--fix", "--apply") && len(ops) > 0 {
			return ops[1:]
		}
	case "cp":
		if len(ops) >= 2 {
			return ops[len(ops)-1:]
		}
	case "mv":
		if len(ops) >= 2 {
			return ops
		}
	}
	return nil
}

func operands(args []string, valueFlags ...string) []int {
	var out []int
	for i := 1; i < len(args); i++ {
		switch {
		case slices.Contains(valueFlags, args[i]):
			i++
		case !strings.HasPrefix(args[i], "-"):
			out = append(out, i)
		}
	}
	return out
}

func inPlaceOperands(args []string, scriptFlags string) []int {
	inPlace, script := false, false
	var ops []int
	for i := 1; i < len(args); i++ {
		a := args[i]
		switch {
		case strings.HasPrefix(a, "--in-place"):
			inPlace = true
		case a == "--expression" || a == "--file":
			script = true
			i++
		case strings.HasPrefix(a, "--expression=") || strings.HasPrefix(a, "--file="):
			script = true
		case strings.HasPrefix(a, "--"):
		case strings.HasPrefix(a, "-") && len(a) > 1:
			flags := a[1:]
			if before, _, ok := strings.Cut(flags, "i"); ok && strings.Trim(before, noArgSwitches) == "" {
				inPlace, flags = true, before
				if a == "-i" && i+1 < len(args) && args[i+1] == "" {
					i++
				}
			}
			if j := strings.IndexAny(flags, scriptFlags); j >= 0 && strings.Trim(flags[:j], noArgSwitches) == "" {
				script = true
				if j == len(flags)-1 {
					i++
				}
			}
		default:
			ops = append(ops, i)
		}
	}
	if !inPlace {
		return nil
	}
	if !script && len(ops) > 0 {
		ops = ops[1:]
	}
	return ops
}

const noArgSwitches = "nprslaEz"
