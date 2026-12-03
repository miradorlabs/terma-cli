package sourcelink

import (
	"fmt"
	"slices"
	"strings"
)

type Ref struct {
	Path string `json:"path"`
	Line int    `json:"line"`
	URL  string `json:"url"`
}

type Source struct {
	Repo string
	Tag  string
	Tags map[string]string
	Dirs []string
	Lang string
}

var Sources = map[string]Source{
	"codex":  {Repo: "openai/codex", Tag: "rust-v%s", Dirs: []string{"codex-rs/"}, Lang: "rust"},
	"gemini": {Repo: "google-gemini/gemini-cli", Tag: "v%s", Dirs: []string{"packages/cli/", "packages/core/"}, Lang: "typescript"},
	"opencode": {Repo: "anomalyco/opencode", Tag: "v%s", Dirs: []string{
		"packages/opencode/", "packages/core/", "packages/llm/", "packages/server/", "packages/tui/",
		"packages/protocol/", "packages/codemode/", "packages/plugin/", "packages/schema/",
	}, Lang: "typescript"},
	"pi": {Repo: "earendil-works/pi", Tag: "v%s", Dirs: []string{
		"packages/coding-agent/", "packages/agent/", "packages/ai/", "packages/codemode/",
		"packages/mcp/", "packages/tui/", "packages/chord/",
	}, Lang: "typescript"},
	"omp": {Repo: "can1357/oh-my-pi", Tag: "v%s", Dirs: []string{
		"packages/coding-agent/", "packages/agent/", "packages/ai/", "packages/catalog/", "packages/mnemopi/",
		"packages/natives/", "packages/tui/", "packages/utils/", "packages/wire/", "packages/snapcompact/",
		"packages/stats/", "packages/omptype/",
	}, Lang: "typescript"},
	"dsh":    {Repo: "deepseek-ai/deepseek-harness", Tag: "dsh-v%s", Dirs: []string{"apps/cli/", "packages/"}, Lang: "typescript"},
	"t3":     {Repo: "pingdotgg/t3code", Tag: "v%s", Dirs: []string{"apps/server/", "packages/"}, Lang: "typescript"},
	"hermes": {Repo: "NousResearch/hermes-agent", Tag: "v%s", Tags: hermesDateTags, Lang: "python"},
}

var hermesDateTags = map[string]string{
	"0.2.0": "v2026.3.12", "0.3.0": "v2026.3.17", "0.4.0": "v2026.3.23", "0.5.0": "v2026.3.28",
	"0.6.0": "v2026.3.30", "0.7.0": "v2026.4.3", "0.8.0": "v2026.4.8", "0.9.0": "v2026.4.13",
	"0.10.0": "v2026.4.16", "0.11.0": "v2026.4.23", "0.12.0": "v2026.4.30", "0.13.0": "v2026.5.7",
	"0.14.0": "v2026.5.16", "0.15.0": "v2026.5.28", "0.15.1": "v2026.5.29", "0.15.2": "v2026.5.29.2",
	"0.16.0": "v2026.6.5", "0.17.0": "v2026.6.19", "0.18.0": "v2026.7.1", "0.18.1": "v2026.7.7",
	"0.18.2": "v2026.7.7.2", "0.19.0": "v2026.7.20", "0.19.1": "v2026.7.30", "0.20.0": "v2026.8.3",
	"0.20.1": "v2026.8.13", "0.20.2": "v2026.8.16", "0.20.3": "v2026.8.16.2", "0.20.4": "v2026.8.18",
	"0.20.5": "v2026.8.19", "0.20.6": "v2026.8.27", "0.21.0": "v2026.8.31", "0.21.1": "v2026.9.7",
	"0.21.2": "v2026.9.11", "0.21.3": "v2026.9.14", "0.21.4": "v2026.9.21", "0.21.5": "v2026.9.24",
}

func Has(harness string) bool {
	_, ok := Sources[harness]
	return ok
}

func Compare(harness, from, to string) string {
	s, ok := Sources[harness]
	if !ok {
		return ""
	}
	return s.Compare(from, to)
}

func (s Source) URL() string { return "https://github.com/" + s.Repo }

func (s Source) TagOf(version string) string {
	if tag, ok := s.Tags[version]; ok {
		return tag
	}
	return fmt.Sprintf(s.Tag, version)
}

func (s Source) Blob(version, file string, line int) string {
	return fmt.Sprintf("https://github.com/%s/blob/%s/%s#L%d", s.Repo, s.TagOf(version), file, line)
}

func (s Source) Compare(from, to string) string {
	return fmt.Sprintf("https://github.com/%s/compare/%s...%s", s.Repo, s.TagOf(from), s.TagOf(to))
}

var unshipped = []string{"docs", "doc", "website", "i18n", "examples", "example", "scripts", "benchmarks"}

func (s Source) holds(file string) bool {
	if !(len(s.Dirs) == 0 || slices.ContainsFunc(s.Dirs, func(dir string) bool { return strings.HasPrefix(file, dir) })) {
		return false
	}
	dirs := strings.Split(file, "/")
	base := strings.ToUpper(dirs[len(dirs)-1])
	for _, dir := range dirs[:len(dirs)-1] {
		if slices.Contains(unshipped, dir) {
			return false
		}
	}
	for _, doc := range []string{"README", "CHANGELOG", "CONTRIBUTING", "LICENSE", "SECURITY", "AGENTS.MD", "CLAUDE.MD", "GEMINI.MD"} {
		if strings.HasPrefix(base, doc) {
			return false
		}
	}
	return true
}
