package main

import (
	"maps"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

type rustTree struct {
	files  map[string]*rustFile
	byName map[string][]*rustItem
	crates map[string]string
}

var (
	cargoPackageRE = regexp.MustCompile(`(?m)^\[package\][^\[]*?^name\s*=\s*"([^"]+)"`)
	cargoLibRE     = regexp.MustCompile(`(?m)^\[lib\][^\[]*?^name\s*=\s*"([^"]+)"`)
)

func newRustTree(files map[string][]byte) *rustTree {
	t := &rustTree{files: map[string]*rustFile{}, byName: map[string][]*rustItem{}, crates: map[string]string{}}
	for p, data := range files {
		if path.Base(p) != "Cargo.toml" {
			continue
		}
		name := ""
		if m := cargoLibRE.FindSubmatch(data); m != nil {
			name = string(m[1])
		} else if m := cargoPackageRE.FindSubmatch(data); m != nil {
			name = string(m[1])
		}
		if name != "" {
			t.crates[strings.ReplaceAll(name, "-", "_")] = path.Dir(p)
		}
	}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		if !strings.HasSuffix(p, ".rs") {
			continue
		}
		f := parseRustFile(p, t.crateOf(p), string(files[p]))
		t.files[p] = f
		for _, it := range f.items {
			t.byName[it.name] = append(t.byName[it.name], it)
		}
	}
	return t
}

func (t *rustTree) crateOf(p string) string {
	best, bestDir := "", ""
	for name, dir := range t.crates {
		if strings.HasPrefix(p, dir+"/") && len(dir) > len(bestDir) {
			best, bestDir = name, dir
		}
	}
	return best
}

func (t *rustTree) resolve(from *rustFile, typ []rustTok) *rustItem {
	it := t.resolvePath(from, typePath(typ), 0)
	for hops := 0; it != nil && it.alias != nil && hops < 4; hops++ {
		it = t.resolvePath(t.files[it.file], typePath(it.alias), 0)
	}
	return it
}

func platformAlias(f *rustFile, name string) *rustItem {
	var plain, any *rustItem
	for _, it := range f.items {
		if it.name != name || it.alias == nil {
			continue
		}
		if any == nil {
			any = it
		}
		cfg := ""
		for _, a := range it.attrs {
			if a.name == "cfg" {
				cfg = joinAttr(a)
			}
		}
		switch {
		case strings.Contains(cfg, `target_os="macos"`) && !strings.HasPrefix(cfg, "not"):
			return it
		case cfg == "" && plain == nil:
			plain = it
		}
	}
	if plain != nil {
		return plain
	}
	return any
}

func joinAttr(a rustAttr) string {
	var parts []string
	for _, it := range a.items {
		switch {
		case it.str:
			parts = append(parts, it.key+`="`+it.value+`"`)
		case it.value != "":
			parts = append(parts, it.key+"("+it.value+")")
		default:
			parts = append(parts, it.key)
		}
	}
	return strings.Join(parts, ",")
}

func (t *rustTree) resolvePath(from *rustFile, p []string, hops int) *rustItem {
	if len(p) == 0 || hops > 6 {
		return nil
	}
	if len(p) == 1 {
		if use, ok := from.uses[p[0]]; ok && !(len(use) == 1 && use[0] == p[0]) {
			return t.resolvePath(from, use, hops+1)
		}
		for _, it := range from.items {
			if it.name == p[0] {
				if it.alias != nil {
					return platformAlias(from, p[0])
				}
				return it
			}
		}
		return t.inCrate(from.crate, p[0], nil, hops)
	}
	name := p[len(p)-1]
	mods := p[:len(p)-1]
	switch mods[0] {
	case "crate", "self", "super":
		return t.inCrate(from.crate, name, mods[1:], hops)
	}
	if _, ok := t.crates[mods[0]]; ok {
		return t.inCrate(mods[0], name, mods[1:], hops)
	}
	if use, ok := from.uses[mods[0]]; ok {
		return t.resolvePath(from, append(slices.Clone(use), p[1:]...), hops+1)
	}
	return t.inCrate(from.crate, name, mods, hops)
}

func (t *rustTree) inCrate(crate, name string, mods []string, hops int) *rustItem {
	var found []*rustItem
	for _, it := range t.byName[name] {
		if it.crate == crate {
			found = append(found, it)
		}
	}
	if len(found) > 1 && len(mods) > 0 {
		for _, it := range found {
			if strings.Contains(it.file, "/"+mods[len(mods)-1]) {
				return it
			}
		}
	}
	if len(found) > 0 {
		return found[0]
	}
	for _, p := range slices.Sorted(maps.Keys(t.files)) {
		f := t.files[p]
		if f.crate != crate {
			continue
		}
		if use, ok := f.uses[name]; ok && use[len(use)-1] != name || ok && len(use) > 1 && use[0] != "crate" {
			if it := t.resolvePath(f, use, hops+1); it != nil {
				return it
			}
		}
	}
	if all := t.byName[name]; len(all) == 1 {
		return all[0]
	}
	return nil
}

func typePath(typ []rustTok) []string {
	for {
		var p []string
		i := 0
		for i < len(typ) && (typ[i].kind == 'i' || typ[i].text == "::" || typ[i].text == "&") {
			if typ[i].kind == 'i' && typ[i].text != "mut" && typ[i].text != "dyn" {
				p = append(p, typ[i].text)
			}
			i++
		}
		if len(p) == 0 {
			return nil
		}
		last := p[len(p)-1]
		if (last == "Option" || last == "Box") && i < len(typ) && typ[i].text == "<" {
			typ = typ[i+1:]
			if n := len(typ); n > 0 && typ[n-1].text == ">" {
				typ = typ[:n-1]
			}
			continue
		}
		return p
	}
}

type clapLocation struct {
	file string
	line int
}

type clapOption struct {
	key    string
	global bool
	loc    clapLocation
}

func (t *rustTree) clapIndex(root, bin string) map[string]clapLocation {
	var it *rustItem
	for _, cand := range t.byName[root] {
		if cand.derives("Parser") {
			it = cand
			break
		}
	}
	if it == nil {
		return nil
	}
	out := map[string]clapLocation{}
	t.command(out, bin, it, nil, nil, 0)
	return out
}

func (t *rustTree) command(out map[string]clapLocation, name string, it *rustItem, inline []rustField, inherited []clapOption, depth int) {
	if depth > 8 {
		return
	}
	var opts []clapOption
	var subs []*rustItem
	version := false
	var fields []rustField
	var from *rustFile
	if it != nil {
		fields = it.fields
		from = t.files[it.file]
		version = commandSays(it.attrs, "version")
	} else {
		fields = inline
	}
	t.args(&opts, &subs, &version, fields, from, 0)
	help := clapOption{key: "--help"}
	if it != nil {
		help.loc = clapLocation{file: it.file, line: it.line}
	}
	if it == nil || !commandSays(it.attrs, "disable_help_flag") {
		opts = append(opts, help)
	}
	if version {
		opts = append(opts, clapOption{key: "--version", loc: help.loc})
	}
	all := append(slices.Clone(inherited), opts...)
	var globals []clapOption
	for _, o := range all {
		id := "cli.commands." + name + ".options." + o.key
		if _, seen := out[id]; !seen {
			out[id] = o.loc
		}
		if o.global {
			globals = append(globals, o)
		}
	}
	for _, sub := range subs {
		t.subcommands(out, name, sub, globals, depth)
	}
}

func commandSays(attrs []rustAttr, key string) bool {
	for _, a := range attrs {
		if !a.clap() {
			continue
		}
		if v, ok := a.get(key); ok && (v == "" || v == "true" || key == "version") {
			return true
		}
	}
	return false
}

func (t *rustTree) args(opts *[]clapOption, subs *[]*rustItem, version *bool, fields []rustField, from *rustFile, depth int) {
	if depth > 6 {
		return
	}
	for _, f := range fields {
		var clapAttrs []rustAttr
		for _, a := range f.attrs {
			if a.clap() {
				clapAttrs = append(clapAttrs, a)
			}
		}
		has := func(k string) bool { return slices.ContainsFunc(clapAttrs, func(a rustAttr) bool { return a.has(k) }) }
		get := func(k string) (string, bool) {
			for _, a := range clapAttrs {
				if v, ok := a.get(k); ok {
					return v, true
				}
			}
			return "", false
		}
		if v, ok := get("hide"); ok && (v == "" || v == "true") {
			continue
		}
		switch {
		case has("flatten"):
			if from == nil {
				continue
			}
			sub := t.resolve(from, f.typ)
			for hops := 0; sub != nil && !sub.enum && len(sub.fields) == 0 && len(sub.tuple) == 1 && hops < 3; hops++ {
				sub = t.resolve(t.files[sub.file], sub.tuple[0])
			}
			if sub != nil && !sub.enum {
				*version = *version || commandSays(sub.attrs, "version")
				t.args(opts, subs, version, sub.fields, t.files[sub.file], depth+1)
			}
		case has("subcommand"):
			if from == nil {
				continue
			}
			if sub := t.resolve(from, f.typ); sub != nil && sub.enum {
				*subs = append(*subs, sub)
			}
		case has("long") || has("short"):
			key, line := "", f.line
			if v, ok := get("long"); ok {
				if v == "" {
					v = strings.ReplaceAll(f.name, "_", "-")
					v = strings.TrimPrefix(v, "r#")
				} else {
					for _, a := range clapAttrs {
						for _, it := range a.items {
							if it.key == "long" {
								line = it.line
							}
						}
					}
				}
				key = "--" + v
			} else {
				v, _ := get("short")
				if v == "" && f.name != "" {
					v = f.name[:1]
				}
				key = "-" + v
			}
			g, _ := get("global")
			p := ""
			if from != nil {
				p = from.path
			}
			*opts = append(*opts, clapOption{key: key, global: has("global") && (g == "" || g == "true"), loc: clapLocation{file: p, line: line}})
		}
	}
}

func (t *rustTree) subcommands(out map[string]clapLocation, parent string, en *rustItem, globals []clapOption, depth int) {
	from := t.files[en.file]
	for _, v := range en.variants {
		var get func(string) (string, bool)
		has := func(k string) bool {
			return slices.ContainsFunc(v.attrs, func(a rustAttr) bool { return a.clap() && a.has(k) })
		}
		get = func(k string) (string, bool) {
			for _, a := range v.attrs {
				if a.clap() {
					if x, ok := a.get(k); ok {
						return x, true
					}
				}
			}
			return "", false
		}
		if x, ok := get("hide"); ok && (x == "" || x == "true") {
			continue
		}
		if has("external_subcommand") {
			continue
		}
		if has("flatten") && len(v.tuple) == 1 {
			if sub := t.resolve(from, v.tuple[0]); sub != nil && sub.enum {
				t.subcommands(out, parent, sub, globals, depth+1)
			}
			continue
		}
		name, explicit := get("name")
		if !explicit || name == "" {
			name = kebab(v.name)
		}
		cmd := parent + " " + name
		id := "cli.commands." + cmd
		if _, seen := out[id]; !seen {
			out[id] = clapLocation{file: en.file, line: v.line}
		}
		switch {
		case len(v.tuple) == 1:
			sub := t.resolve(from, v.tuple[0])
			switch {
			case sub == nil:
				t.command(out, cmd, nil, nil, globals, depth+1)
			case sub.enum && sub.derives("Subcommand"):
				t.command(out, cmd, nil, nil, globals, depth+1)
				t.subcommands(out, cmd, sub, globals, depth+1)
			default:
				t.command(out, cmd, sub, nil, globals, depth+1)
			}
		case len(v.fields) > 0:
			holder := &rustItem{file: en.file, crate: en.crate, name: v.name, fields: v.fields, attrs: v.attrs, line: v.line}
			t.command(out, cmd, holder, nil, globals, depth+1)
		default:
			t.command(out, cmd, nil, nil, globals, depth+1)
		}
	}
}

func kebab(s string) string {
	var sb strings.Builder
	rs := []rune(s)
	for i, r := range rs {
		if unicode.IsUpper(r) {
			if i > 0 && (unicode.IsLower(rs[i-1]) || unicode.IsDigit(rs[i-1]) || i+1 < len(rs) && unicode.IsLower(rs[i+1]) && unicode.IsUpper(rs[i-1])) {
				sb.WriteByte('-')
			}
			sb.WriteRune(unicode.ToLower(r))
			continue
		}
		if r == '_' {
			sb.WriteByte('-')
			continue
		}
		sb.WriteRune(r)
	}
	return sb.String()
}
