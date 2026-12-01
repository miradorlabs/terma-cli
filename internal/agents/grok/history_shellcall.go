package grok

import (
	"cmp"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

var grokCommandWrappers = []string{"builtin", "command", "env", "sudo", "nohup", "exec", "nice", "timeout"}

var grokWrapperArgs = map[string][]string{
	"env":     {"-C", "--chdir", "-u", "--unset", "-S", "--split-string"},
	"exec":    {"-a"},
	"sudo":    {"-u", "--user", "-g", "--group", "-D", "--chdir", "-h", "--host", "-p", "--prompt", "-C", "--close-from", "-r", "--role", "-t", "--type", "-U", "--other-user", "-T", "--command-timeout"},
	"nice":    {"-n", "--adjustment"},
	"timeout": {"-k", "--kill-after", "-s", "--signal"},
}

var grokDuration = regexp.MustCompile(`^([0-9]+(\.[0-9]*)?|\.[0-9]+)[smhd]?$`)

func (w *shellWalk) call(c *syntax.CallExpr, st shellState) shellState {
	w.assigns(c.Assigns, st)
	if len(c.Args) == 0 {
		return st
	}
	cst, dirs, start := st, st.dirs, st.dirs
	var operands, makeWords []string
	name, prev, nameAt, ended, back, external := "", "", 0, false, false, false
	for j, arg := range c.Args {
		if w.truncated {
			break
		}
		w.substs(arg, st)
		texts := braceWords(arg)
		wrapper := j > nameAt && slices.Contains(grokCommandWrappers, name)
		wrapArg := wrapper && (slices.Contains(grokWrapperArgs[name], prev) || name == "timeout" && grokDuration.MatchString(texts[0]))
		switch {
		case j == 0, wrapper && !wrapArg && (ended || !strings.HasPrefix(texts[0], "-")) && !strings.Contains(texts[0], "="):
			external = external || j > 0 && name != "builtin" && name != "command"
			name, nameAt, operands, ended, start = filepath.Base(texts[0]), j, nil, false, dirs
		case ended:
			for _, t := range texts {
				if strings.HasPrefix(t, "-") && slices.ContainsFunc(dirs, func(d string) bool { _, err := os.Lstat(filepath.Join(d, t)); return err == nil }) {
					w.add(cst, dirs, "./"+t, false)
				}
			}
		case slices.ContainsFunc(texts, func(t string) bool { return patternOperand(name, prev, t) }):
			texts = []string{""}
		case name == "docker" || name == "podman":
			for k, t := range texts {
				if v, ok := strings.CutPrefix(t, "--volume="); ok || prev == "-v" || prev == "--volume" {
					host, _, _ := strings.Cut(cmp.Or(v, t), ":")
					texts[k] = host
				}
			}
		}
		flags, exact := grokDirFlags[name]
		if !exact {
			flags = []string{"-C", "--directory", "--cwd"}
		}
		after := j > nameAt
		dirArg := after && !ended && (slices.Contains(flags, prev) || name == "tar" && tarDirBundle(prev))
		archive := name == "tar" && after && !ended && (prev == "--file" || prev == "-f" || strings.HasPrefix(prev, "-") && !strings.HasPrefix(prev, "--") && tarBundle(prev) || j == nameAt+2 && tarBundle(prev))
		for _, t := range texts {
			isFlag := !ended && strings.HasPrefix(t, "-")
			external = external || name == "command" && after && isFlag && strings.ContainsAny(t[1:], "vV")
			back = back || after && t == "-"
			at := dirs
			if archive || name == "tar" && isFlag && (strings.HasPrefix(t, "--file=") || !strings.HasPrefix(t, "--") && strings.Contains(t, "f")) {
				at = start
			}
			_, attached := attachedDir(flags, t)
			if name == "make" && after && !dirArg && !attached {
				if len(w.units)+len(makeWords) >= grokShellUnitsMax {
					w.truncated = true
					break
				}
				makeWords = append(makeWords, t)
				if unquotedGlob(arg) {
					w.addLiteral(st.dirs, t)
				}
			} else {
				w.add(cst, at, t, dirArg || after && !isFlag && (name == "cd" || name == "pushd"))
				if unquotedGlob(arg) && !slices.Equal(at, st.dirs) {
					w.addLiteral(st.dirs, t)
				}
			}
			if dirArg {
				dirs = w.shift(&cst, dirs, t, exact)
			}
			if d, ok := attachedDir(flags, t); ok && after && !ended {
				dirs = w.shift(&cst, dirs, d, exact)
			}
			if after && !isFlag {
				operands = append(operands, t)
			}
		}
		ended = ended || after && len(texts) == 1 && texts[0] == "--"
		prev = texts[len(texts)-1]
	}
	for _, t := range makeWords {
		w.add(cst, dirs, t, false)
	}
	if external {
		return st
	}
	return w.chdir(name, operands, back, st)
}

func (w *shellWalk) shift(st *shellState, dirs []string, target string, exact bool) []string {
	moved := w.move(dirs, target)
	if exact {
		return moved
	}
	merged := mergeStates(shellState{dirs: dirs}, shellState{dirs: moved})
	st.over = st.over || merged.over
	return merged.dirs
}

func tarDirBundle(t string) bool {
	return strings.HasPrefix(t, "-") && !strings.HasPrefix(t, "--") && tarBundle(strings.TrimSuffix(t, "C")+"f") && strings.HasSuffix(t, "C")
}

func tarBundle(t string) bool {
	t = strings.TrimPrefix(t, "-")
	if t == "" || !strings.HasSuffix(t, "f") || strings.HasPrefix(t, "-") {
		return false
	}
	for i := range len(t) {
		if !isASCIILetter(t[i]) {
			return false
		}
	}
	return true
}

func (w *shellWalk) chdir(name string, operands []string, back bool, st shellState) shellState {
	if len(st.dirs) == 0 {
		return st
	}
	switch name {
	case "cd", "pushd":
		next, moved := st.dirs, true
		switch {
		case back:
			moved = st.prev != ""
			if moved {
				next = []string{st.prev}
			}
		case len(operands) > 0:
			next, moved = w.moveChecked(st.dirs, operands[0])
		case name == "pushd" && len(st.stack) > 0:
			st.stack = slices.Clone(st.stack)
			top := st.stack[len(st.stack)-1]
			st.stack[len(st.stack)-1] = st.dirs[0]
			next = []string{top}
		case name == "cd" && w.paths.home != "":
			next, moved = w.moveChecked(st.dirs, w.paths.home)
		default:
			moved = false
		}
		if !moved {
			return st
		}
		if name == "pushd" && len(operands) > 0 {
			st.stack = append(slices.Clone(st.stack), st.dirs[0])
		}
		st.prev, st.dirs = st.dirs[0], next
	case "popd":
		if n := len(st.stack); n > 0 {
			st.prev, st.dirs, st.stack = st.dirs[0], []string{st.stack[n-1]}, slices.Clone(st.stack[:n-1])
		}
	}
	return st
}

func (w *shellWalk) moveChecked(dirs []string, target string) ([]string, bool) {
	next := w.move(dirs, target)
	for i, d := range dirs {
		if i < len(next) && next[i] != d {
			return next, true
		}
	}
	for _, d := range dirs {
		if abs, _, ok := w.paths.resolve(d, target); ok {
			if info, err := os.Stat(abs); err == nil && info.IsDir() {
				return next, true
			}
		}
	}
	return next, false
}

func attachedDir(flags []string, t string) (string, bool) {
	for _, flag := range flags {
		if strings.HasPrefix(flag, "--") {
			if v, ok := strings.CutPrefix(t, flag+"="); ok && v != "" {
				return v, true
			}
		} else if v, ok := strings.CutPrefix(t, flag); ok && strings.TrimPrefix(v, "=") != "" {
			return strings.TrimPrefix(v, "="), true
		}
	}
	return "", false
}

func unquotedGlob(w *syntax.Word) bool {
	for _, part := range w.Parts {
		lit, ok := part.(*syntax.Lit)
		if !ok {
			continue
		}
		for i := 0; i < len(lit.Value); i++ {
			switch lit.Value[i] {
			case '\\':
				i++
			case '*', '?', '[':
				return true
			}
		}
	}
	return false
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
