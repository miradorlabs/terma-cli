package sourcelink

import (
	"archive/tar"
	"bufio"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

type Needle struct {
	Text  string
	Field bool
}

type Hit struct {
	Path string
	Line int
	Fn   int
}

const MaxHits = 10000

const maxFile = 4 << 20

type index struct {
	strs   map[string][]Hit
	fields map[string][]Hit
	consts []constant
	uses   map[string][]use
	n      int
}

type constant struct{ name, lit string }

type use struct {
	hit Hit
	n   int
}

func (x *index) add(m map[string][]Hit, key string, h Hit) {
	if len(m[key]) < MaxHits {
		m[key] = append(m[key], h)
	}
}

func (x *index) find(needles map[Needle]bool) map[Needle][]Hit {
	out := map[Needle][]Hit{}
	for n := range needles {
		src := x.strs
		if n.Field {
			src = x.fields
		}
		if hs := src[n.Text]; len(hs) > 0 {
			out[n] = slices.Clone(hs)
		}
	}
	aliases := map[string]string{}
	for _, c := range x.consts {
		if needles[Needle{c.lit, false}] {
			aliases[c.name] = c.lit
		}
	}
	byLit := map[string][]use{}
	for _, name := range slices.Sorted(maps.Keys(aliases)) {
		byLit[aliases[name]] = append(byLit[aliases[name]], x.uses[name]...)
	}
	for lit, us := range byLit {
		slices.SortFunc(us, func(a, b use) int { return a.n - b.n })
		n := Needle{lit, false}
		for _, u := range us[:min(len(us), MaxHits)] {
			out[n] = append(out[n], u.hit)
		}
	}
	return out
}

func tarFiles(r io.Reader, s Source, want func(file string) bool, each func(file string, r io.Reader) error) error {
	zr, err := gzip.NewReader(r)
	if err != nil {
		return err
	}
	tr := tar.NewReader(zr)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
		_, file, _ := strings.Cut(h.Name, "/")
		if h.Typeflag != tar.TypeReg || h.Size > maxFile || !s.holds(file) || !want(file) {
			continue
		}
		if err := each(file, tr); err != nil {
			return err
		}
	}
}

func lines(file string, r io.Reader, each func(n int, line string)) error {
	sc := bufio.NewScanner(r)
	sc.Buffer(make([]byte, 64<<10), maxFile)
	for n := 1; sc.Scan(); n++ {
		each(n, sc.Text())
	}
	if err := sc.Err(); err != nil {
		return fmt.Errorf("%s: %w", file, err)
	}
	return nil
}

func indexNames(r io.Reader, s Source, lang *language) (*index, error) {
	x := &index{strs: map[string][]Hit{}, fields: map[string][]Hit{}, uses: map[string][]use{}}
	code := func(file string) bool { return lang.code(file) && !lang.testFile(file) }
	err := tarFiles(r, s, code, func(file string, r io.Reader) error {
		var (
			tests     testModule
			lex       = newLexer(s.Lang, false)
			pending   string
			fn        int
			importing bool
			enum      string
			depth     int
		)
		return lines(file, r, func(n int, raw string) {
			line, _ := lex.line(raw)
			t := strings.TrimSpace(line)
			if (lang.testModules && tests.skip(line)) || t == "" {
				return
			}
			if lang.fnStart(line) {
				fn = n
			}
			h := Hit{file, n, fn}
			imported := lang.imported(t, &importing)
			parts := strings.Split(line, `"`)
			for i := 1; i < len(parts)-1; i += 2 {
				x.add(x.strs, parts[i], h)
			}
			if lang.quoted != nil {
				for _, name := range lang.quoted(line) {
					x.add(x.strs, name, h)
				}
			}
			defines := false
			if m := lang.constName.FindStringSubmatch(line); m != nil {
				x.consts = append(x.consts, constant{m[1], m[2]})
				defines = true
			}
			if pending != "" && len(parts) > 2 && strings.HasPrefix(t, `"`) {
				x.consts = append(x.consts, constant{pending, parts[1]})
			}
			pending = ""
			if lang.constHead != nil {
				if m := lang.constHead.FindStringSubmatch(line); m != nil {
					pending = m[1]
				}
			}
			if lang.enums {
				if enum == "" {
					if m := tsEnum.FindStringSubmatch(line); m != nil {
						enum, depth = m[1], 0
					}
				}
				if enum != "" {
					for _, m := range tsEnumVal.FindAllStringSubmatch(line, -1) {
						x.consts = append(x.consts, constant{enum + "." + m[1], m[2]})
						defines = true
					}
					if depth += braces(line); depth <= 0 && strings.Contains(line, "}") {
						enum = ""
					}
				}
			}
			for _, name := range lang.fields(line) {
				x.add(x.fields, name, h)
			}
			if imported || defines {
				return
			}
			type token struct {
				at   int
				name string
			}
			var tokens []token
			for _, re := range lang.constant {
				for _, m := range re.FindAllStringIndex(line, -1) {
					tokens = append(tokens, token{m[0], line[m[0]:m[1]]})
				}
			}
			slices.SortStableFunc(tokens, func(a, b token) int { return a.at - b.at })
			for _, tok := range tokens {
				if len(x.uses[tok.name]) < MaxHits {
					x.uses[tok.name] = append(x.uses[tok.name], use{h, x.n})
				}
				x.n++
			}
		})
	})
	if err != nil {
		return nil, err
	}
	defined := map[string]bool{}
	for _, c := range x.consts {
		defined[c.name] = true
	}
	maps.DeleteFunc(x.uses, func(name string, _ []use) bool { return !defined[name] })
	return x, nil
}
