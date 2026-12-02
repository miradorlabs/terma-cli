package tomledit

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/harness"

	toml "github.com/pelletier/go-toml/v2"
)

type File struct {
	path      string
	name      string
	writePath string
	raw       []byte
	Doc       map[string]any
	Table     map[string]any
	Existed   bool

	symlinked bool
	mode      fs.FileMode
}

func Load(path, name string) (*File, error) {
	f := &File{
		path:      path,
		name:      name,
		writePath: path,
		Doc:       map[string]any{},
		Table:     map[string]any{},
		mode:      harness.SettingsMode,
	}

	writePath, symlinked, err := config.ResolveWritePath(path)
	if err != nil {
		return nil, err
	}
	f.writePath, f.symlinked = writePath, symlinked

	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return f, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	f.Existed = true
	f.raw = data

	if info, statErr := os.Stat(path); statErr == nil {
		f.mode = info.Mode().Perm()
	}

	if len(bytes.TrimSpace(data)) == 0 {
		return f, nil
	}

	if err := toml.Unmarshal(data, &f.Doc); err != nil {
		return nil, fmt.Errorf("parse %s: %w (fix or move the file, then retry)", path, err)
	}
	if f.Doc == nil {
		f.Doc = map[string]any{}
	}
	if raw, ok := f.Doc[name]; ok {
		table, ok := raw.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("parse %s: %q is %s, want a table (fix the file, then retry)",
				path, name, TypeName(raw))
		}
		f.Table = table
	}
	return f, nil
}

func (f *File) Mode() fs.FileMode { return f.mode }

func (f *File) Save(tighten bool) error {
	out, err := Splice(f.raw, f.name, f.Table)
	if err != nil {
		return fmt.Errorf("rewrite %s: %w", f.path, err)
	}

	if err := Verify(f.Doc, f.name, f.Table, out); err != nil {
		return fmt.Errorf("rewrite %s: %w", f.path, err)
	}

	if len(bytes.TrimSpace(out)) == 0 && !f.symlinked {
		if !f.Existed {
			return nil
		}
		if err := os.Remove(f.writePath); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("remove %s: %w", f.writePath, err)
		}
		return nil
	}

	mode := f.mode
	if tighten && mode&0o077 != 0 {
		mode = harness.SettingsMode
	}
	if err := os.MkdirAll(filepath.Dir(f.writePath), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(f.writePath), err)
	}
	return config.WriteFileAtomic(f.writePath, out, mode)
}

func (f *File) Backup(replace bool) (string, error) {
	return harness.BackupFile(f.writePath, f.Existed, replace)
}

func Verify(original map[string]any, name string, otel map[string]any, out []byte) error {
	reparsed := map[string]any{}
	if len(bytes.TrimSpace(out)) > 0 {
		if err := toml.Unmarshal(out, &reparsed); err != nil {
			return fmt.Errorf("the rewritten file does not parse (%w); nothing was written", err)
		}
	}

	rest := func(doc map[string]any) map[string]any {
		copied := make(map[string]any, len(doc))
		for k, v := range doc {
			if k != name {
				copied[k] = v
			}
		}
		return copied
	}
	before, err := Render(rest(original))
	if err != nil {
		return err
	}
	after, err := Render(rest(reparsed))
	if err != nil {
		return err
	}
	if before != after {
		return fmt.Errorf("the rewrite would change settings outside the %s table; nothing was written", name)
	}

	got, _ := reparsed[name].(map[string]any)
	if len(got) == 0 && len(otel) == 0 {
		return nil
	}
	wantText, err := Render(otel)
	if err != nil {
		return err
	}
	gotText, err := Render(got)
	if err != nil {
		return err
	}
	if wantText != gotText {
		return fmt.Errorf("the rewritten %s table does not read back as intended; nothing was written", name)
	}
	return nil
}

var (
	anyHeaderRE      = regexp.MustCompile(`^\s*\[`)
	commentOrBlankRE = regexp.MustCompile(`^\s*(?:#.*)?$`)
)

func tableREs(name string) (header, rootDotted *regexp.Regexp) {
	q := regexp.QuoteMeta(name)
	names := `(?:` + q + `|"` + q + `"|'` + q + `')`
	return regexp.MustCompile(`^\s*\[\s*` + names + `\s*(?:\]|\.)`), regexp.MustCompile(`^\s*` + names + `\s*\.`)
}

func Splice(raw []byte, name string, otel map[string]any) ([]byte, error) {
	block, err := renderTable(name, otel)
	if err != nil {
		return nil, err
	}
	otelHeaderRE, otelRootDottedRE := tableREs(name)

	text := string(raw)
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	var lines []string
	if text != "" {
		lines = strings.Split(text, "\n")
	}
	trailingNewline := strings.HasSuffix(text, "\n")
	if trailingNewline {
		lines = lines[:len(lines)-1]
	}
	clean := func(line string) string { return strings.TrimRight(line, "\r") }
	isBlank := func(line string) bool { return strings.TrimSpace(clean(line)) == "" }

	type span struct {
		start, end int
		header     bool
	}
	var spans []span
	preamble := true
	for i := 0; i < len(lines); {
		line := clean(lines[i])
		if anyHeaderRE.MatchString(line) {
			preamble = false
			if otelHeaderRE.MatchString(line) {
				j := i + 1
				for j < len(lines) && !anyHeaderRE.MatchString(clean(lines[j])) {
					j++
				}
				end := j
				for end > i+1 && commentOrBlankRE.MatchString(clean(lines[end-1])) {
					end--
				}
				spans = append(spans, span{i, end, true})
				i = j
				continue
			}
		} else if preamble && otelRootDottedRE.MatchString(line) {
			spans = append(spans, span{i, i + 1, false})
		}
		i++
	}

	blockLines := strings.Split(strings.TrimSuffix(block, "\n"), "\n")
	if eol == "\r\n" {
		for k := range blockLines {
			blockLines[k] += "\r"
		}
	}

	var out []string
	inserted := false
	blockEnd := -1
	next := 0
	for _, sp := range spans {
		out = append(out, lines[next:sp.start]...)
		next = sp.end
		if sp.header && !inserted && len(otel) > 0 {
			out = append(out, blockLines...)
			blockEnd = len(out)
			inserted = true
			continue
		}
		if len(out) > 0 && isBlank(out[len(out)-1]) && sp.end < len(lines) && isBlank(lines[sp.end]) {
			out = out[:len(out)-1]
		}
	}
	out = append(out, lines[next:]...)

	if len(otel) > 0 && !inserted {
		if len(out) > 0 && !isBlank(out[len(out)-1]) {
			out = append(out, strings.TrimSuffix(eol, "\n"))
		}
		out = append(out, blockLines...)
		blockEnd = len(out)
	}
	if blockEnd == len(out) {
		trailingNewline = true
	}
	if len(spans) > 0 {
		if spans[0].start == 0 {
			for len(out) > 0 && isBlank(out[0]) {
				out = out[1:]
			}
		}
		if spans[len(spans)-1].end == len(lines) && blockEnd != len(out) {
			for len(out) > 0 && isBlank(out[len(out)-1]) {
				out = out[:len(out)-1]
			}
		}
	}

	joined := strings.Join(out, "\n")
	if trailingNewline && joined != "" {
		joined += "\n"
	}
	return []byte(joined), nil
}

func renderTable(name string, otel map[string]any) (string, error) {
	if len(otel) == 0 {
		return "", nil
	}
	keys := make([]string, 0, len(otel))
	for k := range otel {
		keys = append(keys, k)
	}
	slices.Sort(keys)

	var b strings.Builder
	b.WriteString("[" + QuoteKey(name) + "]\n")
	for _, k := range keys {
		v, err := Render(otel[k])
		if err != nil {
			return "", fmt.Errorf("%s.%s: %w", name, k, err)
		}
		b.WriteString(QuoteKey(k) + " = " + v + "\n")
	}
	return b.String(), nil
}

func Render(v any) (string, error) {
	switch x := v.(type) {
	case nil:
		return "", errors.New("nil value")
	case string:
		return QuoteString(x), nil
	case bool:
		return strconv.FormatBool(x), nil
	case int:
		return strconv.Itoa(x), nil
	case int64:
		return strconv.FormatInt(x, 10), nil
	case uint64:
		return strconv.FormatUint(x, 10), nil
	case float64:
		switch {
		case math.IsNaN(x):
			return "nan", nil
		case math.IsInf(x, 1):
			return "inf", nil
		case math.IsInf(x, -1):
			return "-inf", nil
		}
		s := strconv.FormatFloat(x, 'g', -1, 64)
		if !strings.ContainsAny(s, ".eE") {
			s += ".0"
		}
		return s, nil
	case time.Time:
		return x.Format(time.RFC3339Nano), nil
	case toml.LocalDate:
		return x.String(), nil
	case toml.LocalDateTime:
		return x.String(), nil
	case toml.LocalTime:
		return x.String(), nil
	case []any:
		parts := make([]string, 0, len(x))
		for _, item := range x {
			s, err := Render(item)
			if err != nil {
				return "", err
			}
			parts = append(parts, s)
		}
		return "[" + strings.Join(parts, ", ") + "]", nil
	case map[string]any:
		if len(x) == 0 {
			return "{}", nil
		}
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		parts := make([]string, 0, len(keys))
		for _, k := range keys {
			s, err := Render(x[k])
			if err != nil {
				return "", err
			}
			parts = append(parts, QuoteKey(k)+" = "+s)
		}
		return "{ " + strings.Join(parts, ", ") + " }", nil
	default:
		return "", fmt.Errorf("unsupported TOML value of type %s", reflect.TypeOf(v))
	}
}

func Parse(text string) (any, error) {
	var doc map[string]any
	if err := toml.Unmarshal([]byte("v = "+text), &doc); err != nil {
		return nil, fmt.Errorf("parse TOML value %q: %w", text, err)
	}
	v, ok := doc["v"]
	if !ok {
		return nil, fmt.Errorf("parse TOML value %q: no value", text)
	}
	return v, nil
}

var bareKeyRE = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

func QuoteKey(k string) string {
	if bareKeyRE.MatchString(k) {
		return k
	}
	return QuoteString(k)
}

func QuoteString(s string) string {
	var b strings.Builder
	b.Grow(len(s) + 2)
	b.WriteByte('"')
	for _, r := range s {
		switch r {
		case '"':
			b.WriteString(`\"`)
		case '\\':
			b.WriteString(`\\`)
		case '\b':
			b.WriteString(`\b`)
		case '\t':
			b.WriteString(`\t`)
		case '\n':
			b.WriteString(`\n`)
		case '\f':
			b.WriteString(`\f`)
		case '\r':
			b.WriteString(`\r`)
		case utf8.RuneError:
			b.WriteString(`�`)
		default:
			if r < 0x20 || r == 0x7f {
				fmt.Fprintf(&b, `\u%04X`, r)
			} else {
				b.WriteRune(r)
			}
		}
	}
	b.WriteByte('"')
	return b.String()
}

func TypeName(v any) string {
	switch v.(type) {
	case map[string]any:
		return "a table"
	case []any:
		return "an array"
	case string:
		return "a string"
	case bool:
		return "a boolean"
	case int64, float64:
		return "a number"
	default:
		return reflect.TypeOf(v).String()
	}
}

func Unmarshal(data []byte, v any) error {
	return toml.Unmarshal(data, v)
}
