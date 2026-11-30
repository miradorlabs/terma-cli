package main

import (
	"errors"
	"io/fs"
	"maps"
	"path/filepath"
	"slices"
	"strings"
)

type Lineage struct {
	SchemaVersion int                     `json:"schema_version"`
	Harness       string                  `json:"harness"`
	Window        LineageWindow           `json:"window"`
	Items         map[string]*LineageItem `json:"items"`
}

type LineageWindow struct {
	Oldest string `json:"oldest"`
	Newest string `json:"newest"`
	Builds int    `json:"builds"`
}

type LineageItem struct {
	Kind         string         `json:"kind"`
	Ranges       []LineageRange `json:"ranges"`
	SinceBounded bool           `json:"since_bounded"`
	Source       *LineageSource `json:"source,omitempty"`
}

type LineageRange struct {
	Since   string  `json:"since"`
	Until   *string `json:"until"`
	Removed *string `json:"removed"`
}

type LineageSource struct {
	Tag     string `json:"tag"`
	Version string `json:"version"`
	Commit  string `json:"commit"`
	URL     string `json:"url"`
	SourceLocation
	Verified string          `json:"verified"`
	Current  *SourceLocation `json:"current,omitempty"`
}

type SourceLocation struct {
	Tag       string `json:"tag,omitempty"`
	Version   string `json:"version,omitempty"`
	File      string `json:"file"`
	Line      int    `json:"line"`
	Permalink string `json:"permalink"`
}

const (
	kindSubcommand = "subcommand"
	kindOption     = "option"
	kindSetting    = "setting"
	kindEnvVar     = "env_var"
)

const lineageFile = "lineage.json"

type observation struct {
	present map[string]string
	known   func(id string) bool
}

func lineageOf(harness string, versions []string, byVersion map[string]*Snapshot) *Lineage {
	l := &Lineage{SchemaVersion: schemaVersion, Harness: harness, Items: map[string]*LineageItem{}}
	if len(versions) == 0 {
		return l
	}
	l.Window = LineageWindow{Oldest: versions[0], Newest: versions[len(versions)-1], Builds: len(versions)}
	ref := referenceKinds(versions, byVersion)
	obs := make([]observation, len(versions))
	kinds := map[string]string{}
	for i, v := range versions {
		obs[i] = observe(byVersion[v], ref)
		maps.Copy(kinds, obs[i].present)
	}
	for _, id := range slices.Sorted(maps.Keys(kinds)) {
		item := &LineageItem{Kind: kinds[id], Ranges: []LineageRange{}}
		absentSeen, last := false, ""
		open := false
		for i, v := range versions {
			if _, ok := obs[i].present[id]; ok {
				if !open {
					if len(item.Ranges) == 0 {
						item.SinceBounded = absentSeen
					}
					item.Ranges = append(item.Ranges, LineageRange{Since: v})
					open = true
				}
				last = v
				continue
			}
			if !obs[i].known(id) {
				continue
			}
			absentSeen = true
			if open {
				r := &item.Ranges[len(item.Ranges)-1]
				until, removed := last, v
				r.Until, r.Removed = &until, &removed
				open = false
			}
		}
		l.Items[id] = item
	}
	boundNested(l)
	return l
}

func boundNested(l *Lineage) {
	for _, id := range slices.SortedFunc(maps.Keys(l.Items), func(a, b string) int { return len(a) - len(b) }) {
		item := l.Items[id]
		parent := l.Items[lineageParent(id)]
		if item.SinceBounded || parent == nil || !parent.SinceBounded || len(parent.Ranges) == 0 || len(item.Ranges) == 0 {
			continue
		}
		if item.Ranges[0].Since == parent.Ranges[0].Since {
			item.SinceBounded = true
		}
	}
}

func lineageParent(id string) string {
	if rest, ok := strings.CutPrefix(id, "config.options."); ok {
		if i := strings.LastIndexByte(rest, '.'); i > 0 {
			return "config.options." + rest[:i]
		}
		return ""
	}
	if cmd, _, ok := strings.Cut(id, ".options."); ok && strings.HasPrefix(id, "cli.commands.") {
		return cmd
	}
	return ""
}

type refKinds struct{ options, env string }

func referenceKinds(versions []string, byVersion map[string]*Snapshot) refKinds {
	var r refKinds
	for i := len(versions) - 1; i >= 0; i-- {
		cfg := byVersion[versions[i]].Config
		if cfg == nil {
			continue
		}
		if _, ok := cfg["options"].(map[string]any); ok && r.options == "" {
			r.options = optionSourceKind(cfg)
		}
		if cfg["env_vars"] != nil && r.env == "" {
			r.env = envSourceKind(cfg)
		}
	}
	return r
}

func optionSourceKind(cfg map[string]any) string {
	s, _ := cfg["source"].(string)
	if i := strings.LastIndex(s, " at "); i >= 0 && !strings.Contains(s[i+4:], " ") {
		s = s[:i]
	}
	return s
}

func envSourceKind(cfg map[string]any) string {
	if s, _ := cfg["env_source"].(string); s != "" {
		return s
	}
	return "the names its strings hold"
}

func observe(s *Snapshot, ref refKinds) observation {
	o := observation{present: map[string]string{}}
	cmds, _ := s.CLI["commands"].(map[string]any)
	cliSeen := s.CLI != nil && cmds != nil
	helped := func(cmd string) bool {
		c, _ := cmds[cmd].(map[string]any)
		h, _ := c["helped"].(bool)
		return h
	}
	for name, raw := range cmds {
		c, _ := raw.(map[string]any)
		if strings.Contains(name, " ") {
			o.present["cli.commands."+name] = kindSubcommand
		}
		if h, _ := c["helped"].(bool); !h {
			continue
		}
		opts, _ := c["options"].(map[string]any)
		for flag := range opts {
			o.present["cli.commands."+name+".options."+flag] = kindOption
		}
	}
	var commandKnown func(cmd string) bool
	commandKnown = func(cmd string) bool {
		if !cliSeen {
			return false
		}
		if _, ok := cmds[cmd]; ok {
			return true
		}
		parent, _, ok := cutLast(cmd, " ")
		if !ok {
			return false
		}
		if _, ok := cmds[parent]; ok {
			return helped(parent)
		}
		return commandKnown(parent)
	}

	cfg := s.Config
	opts, _ := cfg["options"].(map[string]any)
	optsSeen := cfg != nil && opts != nil && optionSourceKind(cfg) == ref.options
	approx := strings.Contains(optionSourceKind(cfg), "minified")
	if optsSeen {
		for k := range opts {
			o.present["config.options."+k] = kindSetting
		}
	}
	envSeen := cfg != nil && cfg["env_vars"] != nil && envSourceKind(cfg) == ref.env
	if envSeen {
		for _, v := range anyStrings(cfg["env_vars"]) {
			o.present["config.env_vars."+v] = kindEnvVar
		}
	}
	unobservedTops := map[string]bool{}
	for _, v := range anyStrings(cfg["unobserved"]) {
		unobservedTops[v] = true
	}

	o.known = func(id string) bool {
		switch {
		case strings.HasPrefix(id, "cli.commands."):
			rest := strings.TrimPrefix(id, "cli.commands.")
			if cmd, _, ok := strings.Cut(rest, ".options."); ok {
				if _, there := cmds[cmd]; there {
					return helped(cmd)
				}
				return commandKnown(cmd)
			}
			return commandKnown(rest)
		case strings.HasPrefix(id, "config.options."):
			key := strings.TrimPrefix(id, "config.options.")
			if !optsSeen {
				return false
			}
			top, _, _ := strings.Cut(key, ".")
			top, _, _ = strings.Cut(top, "[")
			if (approx && strings.ContainsAny(key, ".[")) || unobservedTops[top] || unreadTable(opts, key) {
				return false
			}
			return true
		case strings.HasPrefix(id, "config.env_vars."):
			return envSeen
		}
		return false
	}
	return o
}

func unreadTable(opts map[string]any, key string) bool {
	i := strings.LastIndex(key, ".")
	if i < 0 {
		return false
	}
	parent := strings.TrimSuffix(key[:i], "[]")
	if _, ok := opts[parent]; !ok {
		return false
	}
	for k := range opts {
		if strings.HasPrefix(k, parent+".") || strings.HasPrefix(k, parent+"[].") {
			return false
		}
	}
	return true
}

func cutLast(s, sep string) (before, after string, found bool) {
	i := strings.LastIndex(s, sep)
	if i < 0 {
		return s, "", false
	}
	return s[:i], s[i+len(sep):], true
}

func anyStrings(v any) []string {
	switch x := v.(type) {
	case []string:
		return x
	case []any:
		out := make([]string, 0, len(x))
		for _, e := range x {
			if s, ok := e.(string); ok {
				out = append(out, s)
			}
		}
		return out
	}
	return nil
}

func keepSources(l, old *Lineage) {
	if old == nil {
		return
	}
	for id, item := range l.Items {
		if o := old.Items[id]; o != nil && o.Source != nil && item.Source == nil {
			item.Source = o.Source
		}
	}
	applySources(l)
}

func applySources(l *Lineage) {
	for _, item := range l.Items {
		if item.Source == nil || len(item.Ranges) == 0 || item.SinceBounded {
			continue
		}
		first := &item.Ranges[0]
		if !versionLess(first.Since, item.Source.Version) {
			first.Since = item.Source.Version
			item.SinceBounded = true
		}
	}
}

func readLineage(dir string) (*Lineage, error) {
	var l Lineage
	if err := readJSON(filepath.Join(dir, lineageFile), &l); err != nil {
		if errors.Is(err, fs.ErrNotExist) {
			return nil, nil
		}
		return nil, err
	}
	return &l, nil
}

type lineageSourcer interface {
	lookup(l *Lineage) error
	refresh(l *Lineage) error
}

func writeLineage(dir, harness string, versions []string, byVersion map[string]*Snapshot, src lineageSourcer) error {
	l := lineageOf(harness, versions, byVersion)
	old, err := readLineage(dir)
	if err != nil {
		return err
	}
	keepSources(l, old)
	if src != nil {
		if err := src.lookup(l); err != nil {
			return err
		}
		if err := src.refresh(l); err != nil {
			return err
		}
		applySources(l)
	}
	return writeJSON(filepath.Join(dir, lineageFile), l)
}
