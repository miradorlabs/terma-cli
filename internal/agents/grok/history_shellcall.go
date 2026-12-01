package grok

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

var grokCommandWrappers = []string{"builtin", "command", "env", "sudo", "nohup", "exec", "nice"}

var grokWrapperArgs = map[string][]string{
	"env":  {"-C", "--chdir", "-u", "--unset", "-S", "--split-string"},
	"exec": {"-a"},
	"sudo": {"-u", "--user", "-g", "--group", "-D", "--chdir", "-h", "--host", "-p", "--prompt", "-C", "--close-from", "-r", "--role", "-t", "--type", "-U", "--other-user", "-T", "--command-timeout"},
	"nice": {"-n", "--adjustment"},
}

func (w *shellWalk) call(c *syntax.CallExpr, st shellState) shellState {
	w.assigns(c.Assigns, st)
	if len(c.Args) == 0 {
		return st
	}
	cst, dirs := st, st.dirs
	var operands, makeWords []string
	name, prev, nameAt, ended, back := "", "", 0, false, false
	for j, arg := range c.Args {
		w.substs(arg, st)
		texts := braceWords(arg)
		wrapper := j > nameAt && slices.Contains(grokCommandWrappers, name)
		wrapArg := wrapper && slices.Contains(grokWrapperArgs[name], prev)
		switch {
		case j == 0, wrapper && !wrapArg && (ended || !strings.HasPrefix(texts[0], "-")) && !strings.Contains(texts[0], "="):
			name, nameAt, operands, ended = filepath.Base(texts[0]), j, nil, false
		case ended:
			for _, t := range texts {
				if strings.HasPrefix(t, "-") && slices.ContainsFunc(dirs, func(d string) bool { _, err := os.Lstat(filepath.Join(d, t)); return err == nil }) {
					w.add(cst, dirs, "./"+t, false)
				}
			}
		case slices.ContainsFunc(texts, func(t string) bool { return patternOperand(name, prev, t) }):
			texts = []string{""}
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
			back = back || after && t == "-"
			at := dirs
			if archive || name == "tar" && isFlag && (strings.HasPrefix(t, "--file=") || !strings.HasPrefix(t, "--") && strings.Contains(t, "f")) {
				at = st.dirs
			}
			w.add(cst, at, t, dirArg || after && !isFlag && (name == "cd" || name == "pushd"))
			if name == "make" && after && !isFlag && !dirArg {
				makeWords = append(makeWords, t)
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
	switch name {
	case "cd", "pushd":
		next := st.dirs
		switch {
		case back:
			if st.prev != "" {
				next = []string{st.prev}
			}
		case len(operands) > 0:
			next = w.move(st.dirs, operands[0])
		case name == "pushd" && len(st.stack) > 0:
			st.stack = slices.Clone(st.stack)
			top := st.stack[len(st.stack)-1]
			st.stack[len(st.stack)-1] = st.dirs[0]
			next = []string{top}
		case name == "cd" && w.paths.home != "":
			next = w.move(st.dirs, w.paths.home)
		}
		if name == "pushd" && len(operands) > 0 {
			st.stack = append(slices.Clone(st.stack), st.dirs[0])
		}
		if !slices.Equal(next, st.dirs) {
			st.prev, st.dirs = st.dirs[0], next
		}
	case "popd":
		if n := len(st.stack); n > 0 {
			st.prev, st.dirs, st.stack = st.dirs[0], []string{st.stack[n-1]}, slices.Clone(st.stack[:n-1])
		}
	}
	return st
}

func attachedDir(flags []string, t string) (string, bool) {
	for _, flag := range flags {
		if strings.HasPrefix(flag, "--") {
			if v, ok := strings.CutPrefix(t, flag+"="); ok && v != "" {
				return v, true
			}
		} else if v, ok := strings.CutPrefix(t, flag); ok && v != "" {
			return v, true
		}
	}
	return "", false
}
