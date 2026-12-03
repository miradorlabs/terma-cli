package e2e

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"
	"unicode/utf8"
)

type StorageRoot struct{ Dir, Name string }

type FileShape struct {
	Path        string              `json:"path"`
	Paths       []string            `json:"paths,omitempty"`
	MorePaths   int                 `json:"more_paths,omitempty"`
	Format      string              `json:"format"`
	RecordTypes map[string][]string `json:"record_types,omitempty"`
	Keys        []string            `json:"keys,omitempty"`
	Tables      map[string][]string `json:"tables,omitempty"`
	Files       int                 `json:"files"`
}

type fileStamp struct {
	size int64
	mod  time.Time
}

type FileSnapshot map[string]fileStamp

func SnapshotFiles(roots ...StorageRoot) FileSnapshot {
	snap := FileSnapshot{}
	for _, r := range roots {
		walkFiles(r.Dir, func(path string, info fs.FileInfo) {
			snap[path] = fileStamp{info.Size(), info.ModTime()}
		})
	}
	return snap
}

func walkFiles(dir string, fn func(string, fs.FileInfo)) {
	_ = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return nil
		}
		if d.IsDir() && d.Name() == ".git" {
			return filepath.SkipDir
		}
		if !d.Type().IsRegular() {
			return nil
		}
		if info, err := d.Info(); err == nil {
			fn(path, info)
		}
		return nil
	})
}

type StorageOptions struct {
	Roots   []StorageRoot
	Replace map[string]string
	Exclude []string
	Kinds   []StorageKind
	Rewrite []StorageRewrite
}

type StorageRewrite struct {
	Match   *regexp.Regexp
	Replace string
}

type StorageKind struct {
	Match *regexp.Regexp
	Kind  string
}

func WrittenFiles(snap FileSnapshot, opts StorageOptions) map[string][]string {
	out := map[string][]string{}
	seen := map[string]bool{}
	for _, r := range opts.Roots {
		walkFiles(r.Dir, func(path string, info fs.FileInfo) {
			if seen[path] {
				return
			}
			seen[path] = true
			if was, ok := snap[path]; ok && was.size == info.Size() && was.mod.Equal(info.ModTime()) {
				return
			}
			pattern := opts.pattern(path)
			if pattern == "" || slices.Contains(opts.Exclude, pattern) {
				return
			}
			out[pattern] = append(out[pattern], path)
		})
	}
	return out
}

func RecordStorage(t *testing.T, b Binary, snap FileSnapshot, opts StorageOptions) {
	t.Helper()
	for kind, shape := range StorageShapes(snap, opts) {
		RecordFile(t, b, kind, shape)
	}
}

func StorageShapes(snap FileSnapshot, opts StorageOptions) map[string]*FileShape {
	written := WrittenFiles(snap, opts)
	shapes := map[string]*FileShape{}
	for _, pattern := range slices.Sorted(maps.Keys(written)) {
		kind := opts.kind(pattern)
		s := shapes[kind]
		switch {
		case s == nil:
			s = &FileShape{Path: pattern}
			shapes[kind] = s
		case len(s.Paths) >= maxKindPaths:
			s.MorePaths++
		default:
			if len(s.Paths) == 0 {
				s.Paths = []string{s.Path}
			}
			s.Paths = append(s.Paths, pattern)
		}
		for _, path := range written[pattern] {
			s.Files++
			opts.shapeOf(path, s)
		}
	}
	for _, s := range shapes {
		for k, v := range s.RecordTypes {
			s.RecordTypes[k] = sortedUnique(v)
		}
		s.Keys = sortedUnique(s.Keys)
		for k, v := range s.Tables {
			s.Tables[k] = sortedUnique(v)
		}
	}
	return shapes
}

const maxKindPaths = 25

func sortedUnique(v []string) []string {
	if v == nil {
		return nil
	}
	sort.Strings(v)
	return slices.Compact(v)
}

var (
	uuidRE     = regexp.MustCompile(`[0-9a-fA-F]{8}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{4}-[0-9a-fA-F]{12}`)
	datetimeRE = regexp.MustCompile(`\d{4}-\d{2}-\d{2}[T_ ]\d{2}[-:.]?\d{2}(?:[-:.]?\d{2})?(?:[.-]\d{1,6})?Z?`)
	dateRE     = regexp.MustCompile(`\d{4}-\d{2}-\d{2}`)
	hexRE      = regexp.MustCompile(`[0-9a-fA-F]{16,}`)
	digitsRE   = regexp.MustCompile(`\d{5,}`)
)

func (o StorageOptions) pattern(path string) string {
	for _, r := range o.Roots {
		rel, err := filepath.Rel(r.Dir, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		segs := strings.Split(filepath.ToSlash(rel), "/")
		for i, s := range segs {
			segs[i] = o.normalize(s)
		}
		return r.Name + "/" + strings.Join(segs, "/")
	}
	return ""
}

func (o StorageOptions) normalize(s string) string {
	for _, lit := range slices.SortedFunc(maps.Keys(o.Replace), func(a, b string) int { return len(b) - len(a) }) {
		if lit != "" {
			s = strings.ReplaceAll(s, lit, o.Replace[lit])
		}
	}
	for _, r := range o.Roots {
		s = strings.ReplaceAll(s, r.Dir, r.Name)
	}
	s = uuidRE.ReplaceAllString(s, "<uuid>")
	s = datetimeRE.ReplaceAllString(s, "<time>")
	s = dateRE.ReplaceAllString(s, "<date>")
	s = hexRE.ReplaceAllString(s, "<hash>")
	s = digitsRE.ReplaceAllString(s, "<n>")
	for _, r := range o.Rewrite {
		s = r.Match.ReplaceAllString(s, r.Replace)
	}
	if s != "" && strings.Trim(s, "0123456789") == "" {
		s = "<n>"
	}
	return s
}

func (o StorageOptions) kind(pattern string) string {
	for _, k := range o.Kinds {
		if k.Match.MatchString(pattern) {
			return k.Kind
		}
	}
	return storageKind(pattern)
}

func storageKind(pattern string) string {
	_, rel, _ := strings.Cut(pattern, "/")
	base := filepath.Base(rel)
	lower := strings.ToLower(rel)
	stem := func(name string) string {
		name = strings.TrimLeft(name, ".")
		name = strings.TrimSuffix(name, filepath.Ext(name))
		return strings.TrimRight(strings.Trim(strings.ToLower(name), "._-<>"), "0123456789_-")
	}
	switch {
	case dbFileRE.MatchString(base):
		return stem(dbFileRE.FindStringSubmatch(base)[1])
	case strings.Contains(base, ".lock"):
		return "locks"
	case strings.Contains(lower, "history"):
		return "history"
	case strings.HasSuffix(lower, ".log") || strings.Contains(lower, "/log/") || strings.HasPrefix(lower, "log/") ||
		strings.Contains(lower, "logs/") || strings.HasPrefix(lower, "debug/"):
		return "logs"
	case strings.Contains(lower, "cache"):
		return "cache"
	case strings.HasPrefix(base, "settings") || base == "config.toml" || base == "config.json" || base == "config.yaml":
		return "settings"
	}
	parts := strings.Split(rel, "/")
	if strings.HasPrefix(pattern, "<home>/") {
		switch {
		case len(parts) > 3 && parts[0] == ".local" && (parts[1] == "share" || parts[1] == "state"):
			parts = parts[3:]
		case len(parts) > 2 && parts[0] == ".config":
			parts = parts[2:]
		case len(parts) > 1 && strings.HasPrefix(parts[0], "."):
			parts = parts[1:]
		}
	}
	name := parts[0]
	if len(parts) == 1 {
		name = stem(name)
	}
	if name = strings.TrimRight(strings.Trim(strings.ToLower(name), "._-<>"), "0123456789_-"); name == "" {
		return "other"
	}
	return name
}

var dbFileRE = regexp.MustCompile(`^(.+?)\.(?:db|sqlite|sqlite3)(?:-wal|-shm|-journal)?$`)

const maxShapeRead = 16 << 20

func (o StorageOptions) shapeOf(path string, s *FileShape) {
	f, err := os.Open(path)
	if err != nil {
		return
	}
	data := make([]byte, maxShapeRead)
	n, _ := f.Read(data)
	for n < len(data) {
		m, err := f.Read(data[n:])
		n += m
		if err != nil || m == 0 {
			break
		}
	}
	_ = f.Close()
	data = data[:n]
	format := fileFormat(path, data)
	if s.Format == "" || s.Format == "text" {
		s.Format = format
	}
	switch format {
	case "jsonl":
		if s.RecordTypes == nil {
			s.RecordTypes = map[string][]string{}
		}
		sc := bufio.NewScanner(bytes.NewReader(data))
		sc.Buffer(make([]byte, 1<<20), maxShapeRead)
		for sc.Scan() {
			var rec map[string]any
			if json.Unmarshal(sc.Bytes(), &rec) != nil {
				continue
			}
			typ := recordType(rec)
			s.RecordTypes[typ] = append(s.RecordTypes[typ], o.keyPaths(rec, 3)...)
		}
	case "json":
		var doc any
		if json.Unmarshal(data, &doc) == nil {
			s.Keys = append(s.Keys, o.keyPaths(doc, 3)...)
		}
	case "toml":
		s.Keys = append(s.Keys, o.tomlKeys(data)...)
	case "yaml":
		s.Keys = append(s.Keys, o.yamlKeys(data)...)
	case "sqlite":
		for table, cols := range sqliteTables(path) {
			if s.Tables == nil {
				s.Tables = map[string][]string{}
			}
			s.Tables[table] = append(s.Tables[table], cols...)
		}
	}
}

func fileFormat(path string, data []byte) string {
	ext := strings.ToLower(filepath.Ext(path))
	trimmed := bytes.TrimSpace(data)
	switch {
	case bytes.HasPrefix(data, []byte("SQLite format 3\x00")):
		return "sqlite"
	case strings.HasSuffix(ext, "-wal") || strings.HasSuffix(ext, "-shm") || strings.HasSuffix(ext, "-journal"):
		return "sqlite-" + ext[strings.LastIndexByte(ext, '-')+1:]
	case ext == ".jsonl" || ext == ".ndjson":
		return "jsonl"
	case len(trimmed) > 0 && json.Valid(trimmed):
		return "json"
	case len(trimmed) > 0 && trimmed[0] == '{' && jsonLines(trimmed):
		return "jsonl"
	case ext == ".toml":
		return "toml"
	case ext == ".yaml" || ext == ".yml":
		return "yaml"
	case ext == ".md":
		return "markdown"
	case utf8.Valid(data):
		return "text"
	}
	return "binary"
}

func jsonLines(data []byte) bool {
	for line := range bytes.SplitSeq(data, []byte("\n")) {
		if line = bytes.TrimSpace(line); len(line) > 0 && !json.Valid(line) {
			return false
		}
	}
	return true
}

func recordType(rec map[string]any) string {
	typ, _ := rec["type"].(string)
	if typ == "" {
		typ = "(untyped)"
	}
	if payload, ok := rec["payload"].(map[string]any); ok {
		if pt, ok := payload["type"].(string); ok && pt != "" {
			typ += "/" + pt
		}
	}
	return typ
}

const maxRecordKeys = 32

func (o StorageOptions) keyPaths(v any, depth int) []string {
	var out []string
	var walk func(v any, prefix string, d int)
	walk = func(v any, prefix string, d int) {
		switch x := v.(type) {
		case map[string]any:
			if len(x) > maxRecordKeys {
				path := "*"
				if prefix != "" {
					path = prefix + ".*"
				}
				out = append(out, path)
				if d+1 < depth {
					for _, item := range x {
						walk(item, path, d+1)
					}
				}
				return
			}
			for k, item := range x {
				path := o.normalize(k)
				if prefix != "" {
					path = prefix + "." + path
				}
				out = append(out, path)
				if d+1 < depth {
					walk(item, path, d+1)
				}
			}
		case []any:
			for _, item := range x {
				if _, ok := item.(map[string]any); ok {
					walk(item, prefix+"[]", d)
				}
			}
		}
	}
	walk(v, "", 0)
	return out
}

var (
	tomlTableRE = regexp.MustCompile(`^\s*\[\[?\s*([^\]]+?)\s*\]\]?\s*(#.*)?$`)
	tomlKeyRE   = regexp.MustCompile(`^\s*("[^"]*"|[A-Za-z0-9_.-]+)\s*=`)
	yamlKeyRE   = regexp.MustCompile(`^(\s*)(?:-\s+)?("[^"]*"|'[^']*'|[A-Za-z0-9_.$-]+)\s*:(\s|$)`)
)

func (o StorageOptions) tomlKeys(data []byte) []string {
	var out []string
	table := ""
	for line := range strings.Lines(string(data)) {
		if m := tomlTableRE.FindStringSubmatch(line); m != nil {
			table = o.dotted(m[1])
			out = append(out, limitDepth(table, 3))
			continue
		}
		if m := tomlKeyRE.FindStringSubmatch(line); m != nil {
			key := o.dotted(m[1])
			if table != "" {
				key = table + "." + key
			}
			out = append(out, limitDepth(key, 3))
		}
	}
	return out
}

func (o StorageOptions) yamlKeys(data []byte) []string {
	var out []string
	type level struct {
		indent int
		key    string
	}
	var stack []level
	for line := range strings.Lines(string(data)) {
		m := yamlKeyRE.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		indent := len(m[1])
		for len(stack) > 0 && stack[len(stack)-1].indent >= indent {
			stack = stack[:len(stack)-1]
		}
		key := o.normalize(strings.Trim(m[2], `"'`))
		path := key
		if len(stack) > 0 {
			path = stack[len(stack)-1].key + "." + key
		}
		stack = append(stack, level{indent, path})
		out = append(out, limitDepth(path, 3))
	}
	return out
}

func (o StorageOptions) dotted(key string) string {
	var parts []string
	for key != "" {
		key = strings.TrimSpace(key)
		var part string
		if strings.HasPrefix(key, `"`) {
			end := strings.Index(key[1:], `"`)
			if end < 0 {
				part, key = key[1:], ""
			} else {
				part, key = key[1:end+1], strings.TrimPrefix(strings.TrimSpace(key[end+2:]), ".")
			}
		} else {
			part, key, _ = strings.Cut(key, ".")
		}
		parts = append(parts, o.normalize(strings.TrimSpace(part)))
	}
	return strings.Join(parts, ".")
}

func limitDepth(path string, depth int) string {
	parts := strings.SplitN(path, ".", depth+1)
	if len(parts) > depth {
		parts = parts[:depth]
	}
	return strings.Join(parts, ".")
}

func sqliteTables(path string) map[string][]string {
	if _, err := exec.LookPath("sqlite3"); err != nil {
		return nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "sqlite3", "-readonly", "-separator", "\t", path,
		"SELECT m.name, p.name FROM sqlite_master m JOIN pragma_table_info(m.name) p WHERE m.type = 'table' ORDER BY m.name, p.cid").Output()
	if err != nil {
		return nil
	}
	tables := map[string][]string{}
	for line := range strings.Lines(string(out)) {
		if table, col, ok := strings.Cut(strings.TrimRight(line, "\r\n"), "\t"); ok {
			tables[table] = append(tables[table], col)
		}
	}
	return tables
}
