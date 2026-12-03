package configschema

import (
	"slices"
	"sort"
	"strings"
)

const MaxDepth = 4

type Option struct {
	Type        string `json:"type,omitempty"`
	Description string `json:"description,omitempty"`
	Default     any    `json:"default,omitempty"`
	Enum        []any  `json:"enum,omitempty"`
	Deprecated  bool   `json:"deprecated,omitempty"`
}

type Options map[string]Option

type node struct {
	types      []string
	desc       string
	def        any
	hasDef     bool
	enum       []any
	deprecated bool
	props      []prop
	rest       *node
	items      *node
}

type prop struct {
	name string
	n    *node
}

func (n *node) addType(ts ...string) {
	for _, t := range ts {
		if t != "" && !slices.Contains(n.types, t) {
			n.types = append(n.types, t)
		}
	}
}

func (n *node) addEnum(vs ...any) {
	for _, v := range vs {
		if !slices.ContainsFunc(n.enum, func(e any) bool { return e == v }) {
			n.enum = append(n.enum, v)
		}
	}
}

func (n *node) setProp(name string, c *node) {
	for i, p := range n.props {
		if p.name == name {
			n.props[i].n = c
			return
		}
	}
	n.props = append(n.props, prop{name, c})
}

func (n *node) merge(o *node) {
	if o == nil {
		return
	}
	n.addType(o.types...)
	n.addEnum(o.enum...)
	if n.desc == "" {
		n.desc = o.desc
	}
	if !n.hasDef && o.hasDef {
		n.def, n.hasDef = o.def, true
	}
	n.deprecated = n.deprecated || o.deprecated
	for _, p := range o.props {
		if !slices.ContainsFunc(n.props, func(q prop) bool { return q.name == p.name }) {
			n.props = append(n.props, p)
		}
	}
	if n.rest == nil {
		n.rest = o.rest
	}
	if n.items == nil {
		n.items = o.items
	}
}

func (n *node) clone() *node {
	c := *n
	c.types = slices.Clone(n.types)
	c.enum = slices.Clone(n.enum)
	c.props = slices.Clone(n.props)
	return &c
}

func kindOf(v any) string {
	switch v.(type) {
	case string:
		return "string"
	case bool:
		return "boolean"
	case float64, int, int64:
		return "number"
	case nil:
		return "null"
	case []any:
		return "array"
	case map[string]any:
		return "object"
	}
	return ""
}

func (n *node) typeOf() string {
	ts := slices.Clone(n.types)
	for _, v := range n.enum {
		if k := kindOf(v); k != "" && !slices.Contains(ts, k) && !(k == "number" && slices.Contains(ts, "integer")) {
			ts = append(ts, k)
		}
	}
	if slices.Contains(ts, "integer") {
		ts = slices.DeleteFunc(ts, func(t string) bool { return t == "number" })
	}
	sort.Strings(ts)
	return strings.Join(ts, "|")
}

func deprecatedText(desc string) bool {
	d := strings.ToLower(strings.TrimSpace(desc))
	return strings.HasPrefix(d, "@deprecated") || strings.HasPrefix(d, "[deprecated]") ||
		strings.HasPrefix(d, "deprecated") || strings.HasPrefix(d, "(deprecated)")
}

func flatten(root *node) Options {
	out := Options{}
	var walk func(n *node, path string, depth int, seen map[*node]bool)
	walk = func(n *node, path string, depth int, seen map[*node]bool) {
		if n == nil || seen[n] {
			return
		}
		seen[n] = true
		defer delete(seen, n)
		emit := func(key string, c *node) {
			if c == nil {
				return
			}
			p := key
			if path != "" {
				p = path + "." + key
			}
			out[p] = c.option()
			if depth+1 < MaxDepth {
				walk(c, p, depth+1, seen)
			}
		}
		for _, p := range n.props {
			emit(p.name, p.n)
		}
		if n.rest != nil {
			emit("<name>", n.rest)
		}
		if n.items != nil && path != "" && (len(n.items.props) > 0 || n.items.rest != nil) {
			items := path + "[]"
			for _, p := range n.items.props {
				out[items+"."+p.name] = p.n.option()
				if depth+1 < MaxDepth {
					walk(p.n, items+"."+p.name, depth+1, seen)
				}
			}
		}
	}
	walk(root, "", 0, map[*node]bool{})
	return out
}

func (n *node) option() Option {
	o := Option{Type: n.typeOf(), Description: strings.TrimSpace(n.desc), Deprecated: n.deprecated || deprecatedText(n.desc)}
	if n.hasDef && n.def != nil {
		o.Default = n.def
	}
	if len(n.enum) > 0 {
		o.Enum = slices.Clone(n.enum)
	}
	return o
}
