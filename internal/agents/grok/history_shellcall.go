package grok

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"mvdan.cc/sh/v3/syntax"
)

func (w *shellWalk) call(c *syntax.CallExpr, st shellState) shellState {
	w.assigns(c.Assigns, st)
	if len(c.Args) == 0 {
		return st
	}
	dirs := st.dirs
	var operands []string
	name, prev, nameAt, ended, back := "", "", 0, false, false
	for j, arg := range c.Args {
		w.substs(arg, st)
		texts := braceWords(arg)
		switch {
		case j == 0, j == nameAt+1 && (name == "builtin" || name == "command") && !strings.HasPrefix(texts[0], "-"):
			name, nameAt, operands = filepath.Base(texts[0]), j, nil
		case ended:
			for _, t := range texts {
				if strings.HasPrefix(t, "-") && slices.ContainsFunc(dirs, func(d string) bool { _, err := os.Lstat(filepath.Join(d, t)); return err == nil }) {
					w.add(dirs, "./"+t, false)
				}
			}
		case slices.ContainsFunc(texts, func(t string) bool { return patternOperand(name, prev, t) }):
			texts = []string{""}
		}
		flags := grokDirFlags[name]
		after := j > nameAt
		dirArg := after && !ended && slices.Contains(flags, prev)
		for _, t := range texts {
			isFlag := !ended && strings.HasPrefix(t, "-")
			back = back || after && t == "-"
			w.add(dirs, t, dirArg || after && !isFlag && (name == "cd" || name == "pushd"))
			if dirArg {
				dirs = w.move(dirs, t)
			}
			if d, ok := attachedDir(flags, t); ok && after && !ended {
				dirs = w.move(dirs, d)
			}
			if after && !isFlag {
				operands = append(operands, t)
			}
		}
		ended = ended || after && len(texts) == 1 && texts[0] == "--"
		prev = texts[len(texts)-1]
	}
	return w.chdir(name, operands, back, st)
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
		st.prev, st.dirs = st.dirs[0], next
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
