package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"

	"github.com/miradorlabs/terma-cli/e2e"
	"github.com/miradorlabs/terma-cli/e2e/refdiff"
)

var patterns = []struct {
	re   *regexp.Regexp
	with string
}{
	{regexp.MustCompile(`(^|[^\w-])\d{4}-\d{2}-\d{2}[T ]\d{2}:\d{2}:\d{2}(?:\.\d+)?(?:Z|[+-]\d{2}:?\d{2})?`), "${1}<timestamp>"},
	{uuidPattern, uuidWith},
	{regexp.MustCompile(`(^|[^\w-])\d{4}-\d{2}-\d{2}\b`), "${1}<date>"},
	{regexp.MustCompile(`\b(?:Monday|Tuesday|Wednesday|Thursday|Friday|Saturday|Sunday),? (?:January|February|March|April|May|June|July|August|September|October|November|December) \d{1,2},? \d{4}\b`), "<date>"},
	{regexp.MustCompile(`\b(?:January|February|March|April|May|June|July|August|September|October|November|December) \d{1,2},? \d{4}\b`), "<date>"},
	{regexp.MustCompile(`(?:/private)?/var/folders/[^\s"'<>)\]]+`), "<tmp>"},
	{regexp.MustCompile(`(?:/private)?/tmp/[^\s"'<>)\]]+`), "<tmp>"},
	{regexp.MustCompile(`\b(?:127\.0\.0\.1|localhost|\[::1\]):\d{2,5}\b`), "<local>"},
	{regexp.MustCompile(`\b(?:Africa|America|Antarctica|Asia|Atlantic|Australia|Europe|Indian|Pacific|Etc)/[A-Z][A-Za-z_]+(?:/[A-Z][A-Za-z_]+)?\b`), "<timezone>"},
	{regexp.MustCompile(`\b(Mac OS|macOS|Darwin|Linux) \d+(?:\.\d+){1,2}\b`), "$1 <os-release>"},
	{regexp.MustCompile(`\b[0-9a-f]{32,64}\b`), "<hex>"},
	{regexp.MustCompile(`(Recent commits:\s*\n)[0-9a-f]{7,12}\b`), "${1}<commit>"},
}

var uuidPattern = regexp.MustCompile(`(?i)(^|[^0-9a-z])[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}(_|\b)`)

const uuidWith = "${1}<uuid>${2}"

var (
	nonAlnum    = regexp.MustCompile(`[^A-Za-z0-9]`)
	buildSuffix = regexp.MustCompile(`<version>\.[0-9a-f]{3,12}\b`)
)

func normalize(p e2e.Profile) e2e.Profile {
	literals := make([]string, 0, len(p.Placeholders)*2)
	with := map[string]string{}
	for lit, name := range p.Placeholders {
		if len(lit) < 4 {
			continue
		}
		forms := []string{lit}
		if strings.HasPrefix(lit, "/var/") {
			forms = append(forms, "/private"+lit)
		}
		for _, form := range forms {
			literals = append(literals, form)
			with[form] = name
		}
	}
	for _, form := range append([]string(nil), literals...) {
		if !strings.HasPrefix(form, "/") {
			continue
		}
		slug := nonAlnum.ReplaceAllString(form, "-")
		if _, named := with[slug]; named {
			continue
		}
		literals = append(literals, slug)
		with[slug] = strings.TrimSuffix(with[form], ">") + "-slug>"
	}
	sort.Slice(literals, func(i, j int) bool { return len(literals[i]) > len(literals[j]) })
	data, err := json.Marshal(p)
	if err != nil {
		return p
	}
	var tree any
	if err := json.Unmarshal(data, &tree); err != nil {
		return p
	}
	var version *regexp.Regexp
	if len(p.Version) >= 5 {
		version = regexp.MustCompile(`(^|[^\w.])` + regexp.QuoteMeta(p.Version) + `($|[^\w])`)
	}
	tree = walkStrings(tree, func(s string) string { return normalizeText(s, literals, with, version) })
	data = marshalPlain(tree)
	var out e2e.Profile
	if err := json.Unmarshal(data, &out); err != nil {
		panic(fmt.Sprintf("normalize %s %s: %v", p.Harness, p.Version, err))
	}
	out.Placeholders = nil
	return out
}

func normalizeText(s string, literals []string, with map[string]string, version *regexp.Regexp) string {
	for _, lit := range literals {
		if strings.Contains(s, lit) {
			s = strings.ReplaceAll(s, lit, with[lit])
		}
	}
	if version != nil {
		s = version.ReplaceAllString(s, "${1}<version>${2}")
		s = buildSuffix.ReplaceAllString(s, "<version>")
	}
	for _, p := range patterns {
		s = p.re.ReplaceAllString(s, p.with)
	}
	return refdiff.Steady(s)
}

func marshalPlain(v any) []byte {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
	return bytes.TrimRight(buf.Bytes(), "\n")
}

var keptKeys = map[string]bool{"at": true, "checked_at": true, "signed_at": true, "not_before": true,
	"not_after": true, "serial": true, "sha256": true}

func walkStrings(v any, f func(string) string) any {
	switch x := v.(type) {
	case string:
		return f(x)
	case []any:
		for i := range x {
			x[i] = walkStrings(x[i], f)
		}
		return x
	case map[string]any:
		out := make(map[string]any, len(x))
		for _, k := range slices.Sorted(maps.Keys(x)) {
			if keptKeys[k] {
				out[k] = x[k]
				continue
			}
			key, val := f(k), walkStrings(x[k], f)
			if prev, seen := out[key]; seen {
				val = mergeObserved(key, prev, val)
			}
			out[key] = val
		}
		return out
	}
	return v
}

type machineField struct {
	name string
	get  func(s *Snapshot) any
	set  func(s *Snapshot, v any)
}

var machineFields = []machineField{
	{"capture.command", func(s *Snapshot) any { return s.Capture.Command }, func(s *Snapshot, v any) {
		s.Capture.Command = nil
		for _, a := range v.([]any) {
			s.Capture.Command = append(s.Capture.Command, a.(string))
		}
	}},
	{"cli.launch", func(s *Snapshot) any { return s.CLI["launch"] }, func(s *Snapshot, v any) { s.CLI["launch"] = v }},
	{"hooks", func(s *Snapshot) any { return s.Hooks }, func(s *Snapshot, v any) { s.Hooks = v.(map[string]any) }},
	{"network", func(s *Snapshot) any { return s.Network }, func(s *Snapshot, v any) { s.Network = v.(map[string]any) }},
	{"storage", func(s *Snapshot) any { return s.Storage }, func(s *Snapshot, v any) { s.Storage = v.(map[string]any) }},
	{"filesystem", func(s *Snapshot) any { return s.Filesystem }, func(s *Snapshot, v any) { s.Filesystem = v.(map[string]any) }},
	{"binary", func(s *Snapshot) any { return s.Binary }, func(s *Snapshot, v any) { s.Binary = v.(map[string]any) }},
}

var scrubMachine = scrubMachineFields

func scrubMachineFields(s *Snapshot) bool {
	changed := false
	for _, f := range machineFields {
		v := f.get(s)
		if v == nil || reflect.ValueOf(v).IsNil() {
			continue
		}
		if data, err := json.Marshal(v); err == nil && !fullRender && !machineMayApply(data) {
			continue
		}
		before := jsonOf(v)
		after := scrubMachineTree(jsonOf(v))
		if reflect.DeepEqual(before, after) {
			continue
		}
		f.set(s, after)
		changed = true
	}
	return changed
}

func scrubMachineTree(v any) any {
	switch x := v.(type) {
	case string:
		return scrubMachineText(x)
	case []any:
		out := make([]any, len(x))
		for i := range x {
			out[i] = scrubMachineTree(x[i])
		}
		return out
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		out := make(map[string]any, len(x))
		for _, k := range keys {
			nk, nv := scrubMachineText(k), scrubMachineTree(x[k])
			if prev, ok := out[nk]; ok {
				nv = mergeObserved(nk, prev, nv)
			}
			out[nk] = nv
		}
		return out
	}
	return v
}

var fullRender bool

func machineMayApply(data []byte) bool {
	return e2e.MachinePathsMayApply(string(data)) || hasUUID(data)
}

func hasUUID(data []byte) bool {
	hex := func(b []byte) bool {
		for _, c := range b {
			if !('0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F') {
				return false
			}
		}
		return true
	}
	for i := 8; i+28 <= len(data); i++ {
		if data[i] != '-' {
			continue
		}
		u := data[i-8 : i+28]
		if u[13] == '-' && u[18] == '-' && u[23] == '-' && hex(u[:8]) && hex(u[9:13]) && hex(u[14:18]) && hex(u[19:23]) && hex(u[24:36]) {
			return true
		}
	}
	return false
}

func mayLeak(data []byte) bool {
	return fullRender || e2e.MachineLeak(string(data)) != ""
}

func scrubMachineText(s string) string {
	return uuidPattern.ReplaceAllString(e2e.MachinePaths(s), uuidWith)
}

func mergeObserved(key string, a, b any) any {
	switch x := a.(type) {
	case map[string]any:
		y, ok := b.(map[string]any)
		if !ok {
			return a
		}
		keys := make([]string, 0, len(y))
		for k := range y {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if prev, ok := x[k]; ok {
				x[k] = mergeObserved(k, prev, y[k])
			} else {
				x[k] = y[k]
			}
		}
		return x
	case []any:
		y, _ := b.([]any)
		for _, item := range y {
			if !slices.ContainsFunc(x, func(have any) bool { return reflect.DeepEqual(have, item) }) {
				x = append(x, item)
			}
		}
		return x
	case float64:
		if y, ok := b.(float64); ok && key == "count" {
			return x + y
		}
	case string:
		if y, ok := b.(string); ok && key == "role" && x != y {
			return e2e.RoleBoth
		}
	}
	return a
}

type machineLeak struct {
	field, value, match string
}

func machineLeaks(s *Snapshot) []machineLeak {
	var out []machineLeak
	for _, f := range machineFields {
		v := f.get(s)
		if v == nil || reflect.ValueOf(v).IsNil() {
			continue
		}
		if data, err := json.Marshal(v); err == nil && !mayLeak(data) {
			continue
		}
		walkStrings(jsonOf(v), func(str string) string {
			if l := e2e.MachineLeak(str); l != "" {
				out = append(out, machineLeak{f.name, str, l})
			}
			return str
		})
	}
	return out
}

func diffMachineLeaks(d *Diff) []machineLeak {
	if data, err := json.Marshal(d.Changes); err == nil && !mayLeak(data) {
		return nil
	}
	var out []machineLeak
	for _, c := range d.Changes {
		if !observedChange(c) {
			continue
		}
		field := c.Category
		if len(c.Path) > 1 {
			field += "." + c.Path[1]
		}
		see := func(s string) string {
			if l := e2e.MachineLeak(s); l != "" {
				out = append(out, machineLeak{field, s, l})
			}
			return s
		}
		for _, s := range append([]string{c.ID, c.Title}, c.Path...) {
			see(s)
		}
		walkStrings(jsonOf([]any{c.Before, c.After}), see)
		if c.TextDiff != nil {
			see(*c.TextDiff)
		}
	}
	return out
}

func observedChange(c Change) bool {
	for _, f := range machineFields {
		sec, sub, _ := strings.Cut(f.name, ".")
		if c.Category == sec && (sub == "" || len(c.Path) > 1 && c.Path[1] == sub) {
			return true
		}
	}
	return false
}

func machineGuard(h string, snaps map[string]*Snapshot, diffs map[string]*Diff) error {
	type found struct {
		file string
		machineLeak
	}
	var all []found
	for _, v := range slices.Sorted(maps.Keys(snaps)) {
		for _, l := range machineLeaks(snaps[v]) {
			all = append(all, found{h + "/versions/" + v + ".json", l})
		}
	}
	for _, key := range slices.Sorted(maps.Keys(diffs)) {
		for _, l := range diffMachineLeaks(diffs[key]) {
			all = append(all, found{h + "/diffs/" + key + ".json", l})
		}
	}
	if len(all) == 0 {
		return nil
	}
	first := all[0]
	msg := fmt.Sprintf("refusing to publish what names the machine: %s, %s holds %s", first.file, first.field, first.match)
	if len(all) > 1 {
		msg += fmt.Sprintf(" (and %d more)", len(all)-1)
	}
	return errors.New(msg)
}
