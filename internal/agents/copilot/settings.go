package copilot

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/tailscale/hujson"
)

type settingsDoc struct {
	root  hujson.Value
	obj   *hujson.Object
	added int
}

func parseSettings(data []byte) (*settingsDoc, error) {
	if len(bytes.TrimSpace(data)) == 0 {
		data = []byte("{}\n")
	}
	root, err := hujson.Parse(data)
	if err != nil {
		return nil, err
	}
	obj, ok := root.Value.(*hujson.Object)
	if !ok {
		return nil, errors.New("expected a JSON object")
	}
	return &settingsDoc{root: root, obj: obj}, nil
}

func (d *settingsDoc) pack() []byte { return d.root.Pack() }

func (d *settingsDoc) find(key string) int {
	for i := len(d.obj.Members) - 1; i >= 0; i-- {
		if lit, ok := d.obj.Members[i].Name.Value.(hujson.Literal); ok && lit.String() == key {
			return i
		}
	}
	return -1
}

func (d *settingsDoc) raw(key string) (string, bool) {
	i := d.find(key)
	if i < 0 {
		return "", false
	}
	return string(hujson.Value{Value: d.obj.Members[i].Value.Value}.Pack()), true
}

func (d *settingsDoc) text(key string) (string, bool) {
	i := d.find(key)
	if i < 0 {
		return "", false
	}
	lit, ok := d.obj.Members[i].Value.Value.(hujson.Literal)
	if !ok || lit.Kind() != '"' {
		return "", false
	}
	return lit.String(), true
}

func (d *settingsDoc) set(key, raw string) error {
	value, err := hujson.Parse([]byte(raw))
	if err != nil {
		return fmt.Errorf("%s: %w", key, err)
	}
	if i := d.find(key); i >= 0 {
		d.obj.Members[i].Value.Value = value.Value
		return nil
	}
	indent := "    "
	if len(d.obj.Members) > 0 {
		before := string(d.obj.Members[0].Name.BeforeExtra)
		if i := strings.LastIndexByte(before, '\n'); i >= 0 && strings.Trim(before[i+1:], " \t") == "" && before[i+1:] != "" {
			indent = before[i+1:]
		}
	} else if !bytes.Contains(d.obj.AfterExtra, []byte("\n")) {
		d.obj.AfterExtra = hujson.Extra("\n")
	}
	member := hujson.ObjectMember{
		Name:  hujson.Value{BeforeExtra: hujson.Extra("\n" + indent), Value: hujson.String(key)},
		Value: hujson.Value{BeforeExtra: hujson.Extra(" "), Value: value.Value},
	}
	d.obj.Members = slices.Insert(d.obj.Members, d.added, member)
	d.added++
	return nil
}

func (d *settingsDoc) remove(key string) {
	i := d.find(key)
	if i < 0 {
		return
	}
	before := d.obj.Members[i].Name.BeforeExtra
	if i+1 < len(d.obj.Members) {
		next := &d.obj.Members[i+1].Name
		next.BeforeExtra = carry(before, next.BeforeExtra)
	} else {
		d.obj.AfterExtra = carry(before, d.obj.AfterExtra)
	}
	d.obj.Members = slices.Delete(d.obj.Members, i, i+1)
	if len(d.obj.Members) == 0 && len(bytes.TrimSpace(d.obj.AfterExtra)) == 0 {
		d.obj.AfterExtra = nil
	}
}

func (d *settingsDoc) ignoreNames(names []string) (added []string, ok bool) {
	i := d.find(syncIgnored)
	if i < 0 {
		return names, d.set(syncIgnored, rawList(names)) == nil
	}
	list, ok := d.obj.Members[i].Value.Value.(*hujson.Array)
	if !ok {
		return nil, false
	}
	var before hujson.Extra
	if n := len(list.Elements); n > 0 {
		last := string(list.Elements[n-1].BeforeExtra)
		if at := strings.LastIndexByte(last, '\n'); at >= 0 && strings.Trim(last[at:], " \t\n") == "" {
			before = hujson.Extra(last[at:])
		}
	}
	for _, name := range names {
		if !slices.ContainsFunc(list.Elements, func(e hujson.Value) bool { return named(e, name) }) {
			list.Elements = append(list.Elements, hujson.Value{BeforeExtra: slices.Clone(before), Value: hujson.String(name)})
			added = append(added, name)
		}
	}
	return added, true
}

func (d *settingsDoc) unignoreNames(names []string) {
	i := d.find(syncIgnored)
	if i < 0 {
		return
	}
	list, ok := d.obj.Members[i].Value.Value.(*hujson.Array)
	if !ok {
		return
	}
	for at := len(list.Elements) - 1; at >= 0; at-- {
		e := list.Elements[at]
		if !slices.ContainsFunc(names, func(name string) bool { return named(e, name) }) {
			continue
		}
		if at+1 < len(list.Elements) {
			list.Elements[at+1].BeforeExtra = carry(e.BeforeExtra, list.Elements[at+1].BeforeExtra)
		} else {
			list.AfterExtra = carry(e.BeforeExtra, list.AfterExtra)
		}
		list.Elements = slices.Delete(list.Elements, at, at+1)
	}
	if len(list.Elements) == 0 && len(bytes.TrimSpace(list.AfterExtra)) == 0 {
		d.remove(syncIgnored)
	}
}

func carry(before, after hujson.Extra) hujson.Extra {
	kept := bytes.TrimRight(before, " \t\r\n")
	if len(kept) == 0 {
		return after
	}
	out := slices.Clone(kept)
	if !bytes.Contains(after, []byte("\n")) {
		out = append(out, '\n')
	}
	return append(out, after...)
}

func named(e hujson.Value, name string) bool {
	lit, ok := e.Value.(hujson.Literal)
	return ok && lit.Kind() == '"' && lit.String() == name
}

func rawList(list []string) string {
	out, _ := json.Marshal(list)
	return string(out)
}

func listOf(raw string) []string {
	var list []string
	_ = json.Unmarshal([]byte(raw), &list)
	return list
}
