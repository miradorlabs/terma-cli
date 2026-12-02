package sourcelink

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"
)

type Library struct {
	Dir  string
	Open func(repo, tag string) (io.ReadCloser, error)

	mu    sync.Mutex
	tmp   string
	trees map[string]*tree
}

func New(dir string) *Library { return &Library{Dir: dir, Open: Download} }

func DefaultDir() string {
	dir, err := os.UserCacheDir()
	if err != nil {
		return ""
	}
	return filepath.Join(dir, "terma", "sourcelink")
}

var (
	defaultOnce sync.Once
	defaultLib  *Library
)

func Default() *Library {
	defaultOnce.Do(func() { defaultLib = New(DefaultDir()) })
	return defaultLib
}

func Find(harness, version string, needles []string) (map[string][]Ref, error) {
	return Default().Find(harness, version, needles)
}

func FindText(harness, version, text string) ([]Ref, error) {
	return Default().FindText(harness, version, text)
}

func Download(repo, tag string) (io.ReadCloser, error) {
	client := &http.Client{Timeout: 3 * time.Minute}
	resp, err := client.Get("https://codeload.github.com/" + repo + "/tar.gz/refs/tags/" + tag)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode != http.StatusOK {
		resp.Body.Close()
		return nil, fmt.Errorf("%s at %s: %s", repo, tag, resp.Status)
	}
	return resp.Body, nil
}

var ErrNotPublic = errors.New("source not public")

func (l *Library) Close() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.trees = nil
	if l.tmp != "" {
		_ = os.RemoveAll(l.tmp)
		l.tmp = ""
	}
}

type tree struct {
	file  string
	err   error
	names *index
	text  *textIndex
	env   []string
}

func (l *Library) Scan(s Source, version string, needles map[Needle]bool) (map[Needle][]Hit, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	t, err := l.tree(s, version)
	if err != nil {
		return nil, err
	}
	if t.names == nil {
		lang, err := languageOf(s.Lang)
		if err != nil {
			return nil, err
		}
		if t.names, err = read(l, t, func(r io.Reader) (*index, error) { return indexNames(r, s, lang) }); err != nil {
			return nil, err
		}
	}
	return t.names.find(needles), nil
}

func (l *Library) Find(harness, version string, needles []string) (map[string][]Ref, error) {
	s, ok := Sources[harness]
	if !ok {
		return nil, fmt.Errorf("%s: %w", harness, ErrNotPublic)
	}
	set := map[Needle]bool{}
	for _, n := range needles {
		set[Needle{n, false}] = true
		set[Needle{n, true}] = true
	}
	hits, err := l.Scan(s, version, set)
	if err != nil {
		return nil, err
	}
	out := map[string][]Ref{}
	for _, n := range needles {
		type at struct {
			path string
			line int
		}
		seen := map[at]bool{}
		var refs []Ref
		for _, nd := range []Needle{{n, false}, {n, true}} {
			for _, h := range hits[nd] {
				if !seen[at{h.Path, h.Line}] {
					seen[at{h.Path, h.Line}] = true
					refs = append(refs, Ref{Path: h.Path, Line: h.Line, URL: s.Blob(version, h.Path, h.Line)})
				}
			}
		}
		if len(refs) > 0 {
			out[n] = refs
		}
	}
	return out, nil
}

func (l *Library) FindText(harness, version, text string) ([]Ref, error) {
	s, ok := Sources[harness]
	if !ok {
		return nil, fmt.Errorf("%s: %w", harness, ErrNotPublic)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	t, err := l.tree(s, version)
	if err != nil {
		return nil, err
	}
	if t.text == nil {
		lang, err := languageOf(s.Lang)
		if err != nil {
			return nil, err
		}
		if t.text, err = read(l, t, func(r io.Reader) (*textIndex, error) { return indexText(r, s, lang) }); err != nil {
			return nil, err
		}
	}
	return t.text.find(s, version, text), nil
}

func read[T any](l *Library, t *tree, scan func(io.Reader) (T, error)) (T, error) {
	var zero T
	f, err := os.Open(t.file)
	if err != nil {
		return zero, err
	}
	defer f.Close()
	out, err := scan(f)
	if err != nil {
		if l.Dir != "" {
			_ = os.Remove(t.file)
		}
		return zero, err
	}
	return out, nil
}

func (l *Library) tree(s Source, version string) (*tree, error) {
	tag := s.TagOf(version)
	key := strings.Join([]string{s.Repo, tag, s.Lang, strings.Join(s.Dirs, ",")}, "\x00")
	if t, ok := l.trees[key]; ok {
		return t, t.err
	}
	if l.trees == nil {
		l.trees = map[string]*tree{}
	}
	t := &tree{}
	t.file, t.err = l.fetch(s.Repo, tag)
	l.trees[key] = t
	return t, t.err
}

func (l *Library) fetch(repo, tag string) (string, error) {
	dir := l.Dir
	if dir == "" {
		if l.tmp == "" {
			tmp, err := os.MkdirTemp("", "sourcelink-*")
			if err != nil {
				return "", err
			}
			l.tmp = tmp
		}
		dir = l.tmp
	}
	clean := func(s string) string { return strings.NewReplacer("/", "_", "\\", "_", "..", "_").Replace(s) }
	file := filepath.Join(dir, clean(repo), clean(tag)+".tar.gz")
	if l.Dir != "" {
		if _, err := os.Stat(file); err == nil {
			return file, nil
		}
	}
	if err := os.MkdirAll(filepath.Dir(file), 0o755); err != nil {
		return "", err
	}
	open := l.Open
	if open == nil {
		open = Download
	}
	r, err := open(repo, tag)
	if err != nil {
		return "", err
	}
	defer r.Close()
	part, err := os.CreateTemp(filepath.Dir(file), "partial-*")
	if err != nil {
		return "", err
	}
	defer func() { _ = os.Remove(part.Name()) }()
	if _, err := io.Copy(part, r); err != nil {
		part.Close()
		return "", err
	}
	if err := part.Close(); err != nil {
		return "", err
	}
	if err := os.Rename(part.Name(), file); err != nil {
		return "", err
	}
	return file, nil
}
