package hookmgr

import (
	"bytes"
	"encoding/json"
	"maps"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

var userHookShape = sync.OnceValue(func() *regexp.Regexp {
	return regexp.MustCompile(`^\[ -x ('(?:[^']|'\\'')+'|"(?:[^"\\]|\\.)+") \] && ` + hookEnvParts + `('(?:[^']|'\\'')+'|"(?:[^"\\]|\\.)+") hook --user [a-z0-9-]+ \|\| true$`)
})

func CallsTerma(entry json.RawMessage) bool {
	var v any
	if json.Unmarshal(entry, &v) != nil {
		return false
	}
	return anyOwnedCommand(v)
}

func anyOwnedCommand(v any) bool {
	switch t := v.(type) {
	case map[string]any:
		for key, value := range t {
			if key == "command" {
				if s, ok := value.(string); ok && ownedHookCommand(s) {
					return true
				}
				continue
			}
			if anyOwnedCommand(value) {
				return true
			}
		}
	case []any:
		if slices.ContainsFunc(t, anyOwnedCommand) {
			return true
		}
	}
	return false
}

func SameJSON(a, b json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(a, &x) != nil || json.Unmarshal(b, &y) != nil {
		return false
	}
	return reflect.DeepEqual(x, y)
}

func MarshalJSON(v any, prefix, indent string) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if indent != "" {
		enc.SetIndent(prefix, indent)
	}
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimRight(buf.Bytes(), "\n"), nil
}

func MarshalOrdered(m map[string]json.RawMessage) ([]byte, error) {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	var buf bytes.Buffer
	buf.WriteString("{\n")
	for i, k := range keys {
		kb, _ := json.Marshal(k)
		buf.WriteString("  ")
		buf.Write(kb)
		buf.WriteString(": ")
		buf.Write(bytes.TrimSpace(m[k]))
		if i < len(keys)-1 {
			buf.WriteString(",")
		}
		buf.WriteString("\n")
	}
	buf.WriteString("}")
	return buf.Bytes(), nil
}

func ownedHookCommand(command string) bool {
	command = strings.TrimSpace(command)
	command, _ = unwrapHook(command)
	return userHookShape().MatchString(command) || bareHookParts().MatchString(command)
}

func SameHookEntry(existing, want json.RawMessage) bool {
	var x, y any
	if json.Unmarshal(existing, &x) != nil || json.Unmarshal(want, &y) != nil {
		return false
	}
	return sameHookValue(x, y)
}

func sameHookValue(x, y any) bool {
	switch a := x.(type) {
	case map[string]any:
		b, ok := y.(map[string]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for key, av := range a {
			bv, ok := b[key]
			if !ok {
				return false
			}
			if key == "command" || key == "commandWindows" {
				as, aok := av.(string)
				bs, bok := bv.(string)
				if aok && bok {
					if !sameHookCommand(as, bs) {
						return false
					}
					continue
				}
			}
			if !sameHookValue(av, bv) {
				return false
			}
		}
		return true
	case []any:
		b, ok := y.([]any)
		if !ok || len(a) != len(b) {
			return false
		}
		for i := range a {
			if !sameHookValue(a[i], b[i]) {
				return false
			}
		}
		return true
	}
	return reflect.DeepEqual(x, y)
}

func sameHookCommand(existing, want string) bool {
	if existing == want {
		return true
	}
	_, wrapExisting := unwrapHook(existing)
	_, wrapWant := unwrapHook(want)
	if wrapExisting != wrapWant || wrapExisting == wrapWindows && !strings.EqualFold(windowsHookShell(existing), windowsHookShell(want)) {
		return false
	}
	binExisting, envExisting, evExisting, _, okExisting := parseUserHook(existing)
	binWant, envWant, evWant, _, okWant := parseUserHook(want)
	if !okExisting || !okWant || evExisting != evWant || !maps.Equal(envExisting, envWant) {
		return false
	}
	return binExisting == binWant || (!procinfo.IsNixStorePath(binExisting) && procinfo.SameBinary(binExisting, binWant))
}

func WithoutTerma(entry json.RawMessage) (json.RawMessage, bool, error) {
	var obj map[string]json.RawMessage
	if err := json.Unmarshal(entry, &obj); err != nil {
		return nil, false, err
	}
	var command string
	if json.Unmarshal(obj["command"], &command) == nil && ownedHookCommand(command) {
		return nil, true, nil
	}
	raw, ok := obj["hooks"]
	if !ok {
		return entry, false, nil
	}
	var handlers []json.RawMessage
	if err := json.Unmarshal(raw, &handlers); err != nil {
		return nil, false, err
	}
	var kept []json.RawMessage
	changed := false
	for _, handler := range handlers {
		remaining, removed, err := WithoutTerma(handler)
		if err != nil {
			return nil, false, err
		}
		changed = changed || removed
		if remaining != nil {
			kept = append(kept, remaining)
		}
	}
	if !changed {
		return entry, false, nil
	}
	if len(kept) == 0 {
		return nil, true, nil
	}
	encoded, err := MarshalJSON(kept, "", "")
	if err != nil {
		return nil, false, err
	}
	obj["hooks"] = encoded
	out, err := MarshalJSON(obj, "", "")
	return out, true, err
}
