package omp

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/harness"
)

type envFile struct {
	path      string
	writePath string
	symlinked bool
	lines     []string
	existed   bool
	mode      fs.FileMode
}

type envEntry struct {
	key, value string
	start, end int
}

var envKeyRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

func loadEnvFile(path string) (*envFile, error) {
	writePath, symlinked, err := config.ResolveWritePath(path)
	if err != nil {
		return nil, err
	}
	f := &envFile{path: path, writePath: writePath, symlinked: symlinked}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	info, err := os.Stat(path)
	if err != nil {
		return nil, err
	}
	f.existed, f.mode = true, info.Mode().Perm()
	text := strings.TrimSuffix(string(data), "\n")
	if text != "" {
		f.lines = strings.Split(text, "\n")
	}
	return f, nil
}

func (f *envFile) values() map[string]string {
	out := readEnv(f.lines)
	maps.DeleteFunc(out, func(k, v string) bool { return !envKeyRE.MatchString(k) || strings.Contains(v, "\x00") })
	return out
}

func (f *envFile) entries() map[string]string {
	out := map[string]string{}
	for _, e := range parseEnvEntries(f.lines) {
		text := strings.Join(f.lines[e.start:e.end], "\n")
		if prior, ok := out[e.key]; ok {
			text = prior + "\n" + text
		}
		out[e.key] = text
	}
	return out
}

func (f *envFile) apply(changes map[string]*string) error {
	if slices.ContainsFunc(f.lines, func(l string) bool { return strings.Contains(strings.TrimSuffix(l, "\r"), "\r") }) {
		return fmt.Errorf("%s has a carriage return that is not part of a line ending, which OMP reads as a line break: terma will not edit it; remove it and run terma setup again", f.path)
	}
	byStart := map[int]envEntry{}
	for _, e := range parseEnvEntries(f.lines) {
		byStart[e.start] = e
	}
	var out []string
	written := map[string]bool{}
	for i := 0; i < len(f.lines); {
		e, ok := byStart[i]
		if !ok {
			out = append(out, f.lines[i])
			i++
			continue
		}
		value, changed := changes[e.key]
		switch {
		case !changed:
			out = append(out, f.lines[e.start:e.end]...)
		case !written[e.key] && value != nil:
			out = append(out, strings.Split(*value, "\n")...)
		}
		if changed {
			written[e.key] = true
		}
		i = e.end
	}
	for _, key := range slices.Sorted(maps.Keys(changes)) {
		if value := changes[key]; !written[key] && value != nil {
			out = append(out, strings.Split(*value, "\n")...)
		}
	}
	want := readEnv(f.lines)
	got := readEnv(out)
	for key, text := range changes {
		delete(want, key)
		if text != nil {
			want[key] = readEnv(strings.Split(*text, "\n"))[key]
		}
	}
	if !maps.Equal(got, want) {
		return fmt.Errorf("terma cannot edit %s without changing how OMP reads its other entries; check its quoting and run terma setup again", f.path)
	}
	f.lines = out
	return nil
}

func (f *envFile) save(mode *fs.FileMode) error {
	if strings.TrimSpace(strings.Join(f.lines, "")) == "" && !f.symlinked && mode == nil {
		if err := os.Remove(f.writePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(f.writePath), 0o700); err != nil {
		return err
	}
	text := strings.Join(f.lines, "\n")
	if text != "" {
		text += "\n"
	}
	perm := harness.SettingsMode
	if mode != nil {
		perm = *mode
	}
	return config.WriteFileAtomic(f.writePath, []byte(text), perm)
}

func envLine(key, value string) string {
	switch {
	case !strings.ContainsAny(value, " \t#'\"`\\\n\r$"):
		return key + "=" + value
	case !strings.ContainsAny(value, "'\n\r"):
		return key + "='" + value + "'"
	case !strings.Contains(value, "`"):
		return key + "=`" + value + "`"
	default:
		return key + `="` + strings.ReplaceAll(value, "\n", `\n`) + `"`
	}
}

func journaledEntry(key, journaled string) (text, value string) {
	lines := strings.Split(journaled, "\n")
	es := parseEnvEntries(lines)
	end := 0
	for _, e := range es {
		if e.key != key || e.start != end {
			end = -1
			break
		}
		end = e.end
	}
	if len(es) > 0 && end == len(lines) {
		return journaled, es[len(es)-1].value
	}
	return envLine(key, journaled), journaled
}

const envSpace = "\t\v\f \n\r"

type envParser struct {
	src string
	pos int
}

func (p *envParser) skipLine() {
	if i := strings.IndexAny(p.src[p.pos:], "\n\r"); i >= 0 {
		p.pos += i + 1
	} else {
		p.pos = len(p.src)
	}
}

func (p *envParser) skipSpace() {
	for p.pos < len(p.src) && strings.IndexByte(envSpace, p.src[p.pos]) >= 0 {
		p.pos++
	}
}

func (p *envParser) key(checkExport bool) (key string, start int, ok bool) {
	if checkExport {
		p.skipSpace()
	}
	start = p.pos
	end := start
	for end < len(p.src) && isEnvKeyByte(p.src[end]) {
		end++
	}
	if end < len(p.src) && start < end {
		p.pos = end
		p.skipSpace()
		if p.pos < len(p.src) {
			if checkExport && end < p.pos && p.src[start:end] == "export" {
				if k, _, ok := p.key(false); ok {
					return k, start, true
				}
			}
			switch p.src[p.pos] {
			case '=':
				p.pos++
				return p.src[start:end], start, true
			case ':':
				if p.pos+1 < len(p.src) && strings.IndexByte(envSpace, p.src[p.pos+1]) >= 0 {
					p.pos += 2
					return p.src[start:end], start, true
				}
			}
		}
	}
	p.pos = start
	return "", start, false
}

func (p *envParser) value() string {
	start := p.pos
	p.skipSpace()
	if p.pos >= len(p.src) {
		return ""
	}
	if q := p.src[p.pos]; q == '`' || q == '"' || q == '\'' {
		if v, ok := p.quoted(q); ok {
			return v
		}
	}
	end := start
	for end < len(p.src) && p.src[end] != '#' && p.src[end] != '\r' && p.src[end] != '\n' {
		end++
	}
	p.pos = end
	return strings.Trim(p.src[start:end], envSpace)
}

func (p *envParser) quoted(q byte) (string, bool) {
	start := p.pos
	for end := start + 1; end < len(p.src); end++ {
		switch p.src[end] {
		case '\\':
			end++
		case q:
			p.pos = end + 1
			p.skipLine()
			var b strings.Builder
			for i := start + 1; i < end; {
				switch c := p.src[i]; {
				case c == '\\' && q == '"':
					switch p.src[i+1] {
					case 'n':
						b.WriteByte('\n')
					case 'r':
						b.WriteByte('\r')
					default:
						b.WriteString(p.src[i : i+2])
					}
					i += 2
				case c == '\r':
					i++
					if i >= end || p.src[i] != '\n' {
						b.WriteByte('\n')
					}
				default:
					b.WriteByte(c)
					i++
				}
			}
			return b.String(), true
		}
	}
	return "", false
}

func readEnv(lines []string) map[string]string {
	out := map[string]string{}
	for _, e := range parseEnvEntries(lines) {
		out[e.key] = e.value
	}
	return out
}

func parseEnvEntries(lines []string) []envEntry {
	src := strings.Join(lines, "\n") + "\n"
	lineOf := func(pos int) int { return strings.Count(src[:pos], "\n") }
	p := envParser{src: src}
	if strings.HasPrefix(src, "\uFEFF") {
		p.pos = len("\uFEFF")
	}
	var out []envEntry
	for p.pos < len(p.src) {
		key, start, ok := p.key(true)
		if !ok {
			p.skipLine()
			continue
		}
		value := p.value()
		out = append(out, envEntry{key: key, value: value, start: lineOf(start), end: lineOf(p.pos-1) + 1})
	}
	return out
}

func isEnvKeyByte(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '_' || c == '-' || c == '.'
}
