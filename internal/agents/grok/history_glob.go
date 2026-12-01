package grok

import (
	"cmp"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"syscall"
)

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
	if owner := r.paths.owner(deepestExisting(pattern)); owner == grokOwnerExcluded || owner == grokOwnerUnresolved {
		return grokTaint
	}
	v, _, _ := r.paths.judge("", pattern[:strings.LastIndex(pattern[:meta], "/")+1], true, true)
	if _, err := os.Lstat(pattern); err == nil {
		lv, _, _ := r.paths.judge("", pattern, false, true)
		v = max(v, lv)
	}
	g := globBounded(pattern)
	if v == grokTaint || g.over {
		return grokTaint
	}
	for _, m := range g.missing {
		if owner := r.paths.owner(m); owner == grokOwnerExcluded || owner == grokOwnerUnresolved {
			return grokTaint
		}
	}
	for _, d := range g.dirs {
		dv, _, _ := r.paths.judge("", d, true, true)
		v = max(v, dv)
	}
	for _, m := range g.matches {
		mv, _, _ := r.paths.judge("", m, false, true)
		v = max(v, mv)
	}
	return v
}

func deepestExisting(path string) string {
	deepest, cur := "/", ""
	for _, part := range strings.Split(strings.TrimPrefix(path, "/"), "/") {
		if part == "" {
			continue
		}
		cur += "/" + part
		if _, err := os.Lstat(cur); err != nil {
			break
		}
		deepest = cur
	}
	return deepest
}

type grokGlob struct {
	matches, dirs, missing []string
	over                   bool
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
		meta := strings.ContainsAny(part, "*?[")
		match := strings.ReplaceAll(part, "[!", "[^")
		_, badPattern := filepath.Match(match, "")
		var next []string
		for _, p := range paths {
			cand := p + "/" + part
			if !wild && !meta {
				next = append(next, cand)
				continue
			}
			if meta && wild {
				g.dirs = append(g.dirs, cmp.Or(p, "/"))
			}
			info, err := os.Stat(cand)
			switch {
			case err == nil && last:
				next = append(next, cand)
			case err == nil && info.IsDir():
				next = append(next, cand)
				g.dirs = append(g.dirs, cand)
			case err != nil && !absent(err):
				return grokGlob{over: true}
			case err != nil && (!meta || dangling(cand)):
				g.missing = append(g.missing, cand)
			}
			if !meta || badPattern != nil {
				continue
			}
			err = eachName(cmp.Or(p, "/"), func(n string) bool {
				if n == part {
					return true
				}
				if ok, _ := filepath.Match(match, n); !ok {
					return true
				}
				if last {
					next = append(next, p+"/"+n)
				} else if info, err := os.Stat(p + "/" + n); err == nil && info.IsDir() {
					next = append(next, p+"/"+n)
					g.dirs = append(g.dirs, p+"/"+n)
				} else if dangling(p + "/" + n) {
					g.missing = append(g.missing, p+"/"+n)
				}
				return len(next) <= grokGlobMax
			})
			if err != nil || len(next) > grokGlobMax {
				return grokGlob{over: true}
			}
		}
		paths, wild = next, wild || meta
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

func absent(err error) bool {
	return errors.Is(err, fs.ErrNotExist) || errors.Is(err, syscall.ENOTDIR)
}

func dangling(path string) bool {
	info, err := os.Lstat(path)
	return err == nil && info.Mode()&os.ModeSymlink != 0
}
