package hookmgr

import (
	"encoding/json"
	"fmt"
	"path/filepath"
)

type EventHook struct {
	Event string
	Entry json.RawMessage
}

type HooksFile struct {
	Path     string
	Defaults map[string]json.RawMessage
}

func MergeEventHooks(root string, file HooksFile, own []EventHook, install bool) (Plan, error) {
	before, err := ReadFile(filepath.Join(root, filepath.FromSlash(file.Path)))
	if err != nil {
		return Plan{}, err
	}
	return mergeEventHooks(before, file, own, install)
}

func MergeEventHooksMap(top map[string]json.RawMessage, own []EventHook, install bool) (bool, error) {
	events := map[string][]json.RawMessage{}
	if raw, ok := top["hooks"]; ok && len(raw) > 0 {
		if err := json.Unmarshal(raw, &events); err != nil {
			return false, err
		}
	}
	if events == nil {
		return false, fmt.Errorf("expected a JSON object")
	}
	changed := false
	for _, h := range own {
		entries := events[h.Event]
		var kept []json.RawMessage
		present := false
		for _, entry := range entries {
			if install && !present && h.Entry != nil && SameHookEntry(entry, h.Entry) {
				kept = append(kept, entry)
				present = true
				continue
			}
			remaining, removed, err := WithoutTerma(entry)
			if err != nil {
				return false, err
			}
			changed = changed || removed
			if remaining != nil {
				kept = append(kept, remaining)
			}
		}
		if install && !present && h.Entry != nil {
			kept = append(kept, h.Entry)
			changed = true
		}
		if len(kept) == 0 {
			delete(events, h.Event)
		} else {
			events[h.Event] = kept
		}
	}
	if !changed {
		return false, nil
	}
	if len(events) == 0 {
		delete(top, "hooks")
		return true, nil
	}
	raw, err := MarshalJSON(events, "  ", "  ")
	if err != nil {
		return false, err
	}
	top["hooks"] = raw
	return true, nil
}

func RenderEventHooks(file HooksFile, own []EventHook) ([]byte, error) {
	p, err := mergeEventHooks(nil, file, own, true)
	if err != nil || len(p.Changes) == 0 {
		return nil, err
	}
	return p.Changes[0].After, nil
}

func mergeEventHooks(before []byte, file HooksFile, own []EventHook, install bool) (Plan, error) {
	p := Plan{}
	top := map[string]json.RawMessage{}
	if before != nil {
		if err := json.Unmarshal(before, &top); err != nil {
			return p, fmt.Errorf("parse %s: %w", file.Path, err)
		}
	}
	if top == nil {
		return p, fmt.Errorf("parse %s: expected a JSON object", file.Path)
	}
	changed, err := MergeEventHooksMap(top, own, install)
	if err != nil {
		return p, fmt.Errorf("parse %s hooks: %w", file.Path, err)
	}
	if !changed {
		return p, nil
	}
	if install {
		for key, value := range file.Defaults {
			if _, ok := top[key]; !ok {
				top[key] = value
			}
		}
	}
	if !install && before != nil && len(top) == 0 {
		p.Changes = append(p.Changes, Change{Path: file.Path, Before: before})
		return p, nil
	}
	out, err := MarshalOrdered(top)
	if err != nil {
		return p, err
	}
	p.Changes = append(p.Changes, Change{Path: file.Path, Before: before, After: append(out, '\n')})
	return p, nil
}

func Group(event, matcher string, handler any) (EventHook, error) {
	h, err := MarshalJSON(handler, "", "")
	if err != nil {
		return EventHook{}, err
	}
	g, err := MarshalJSON(struct {
		Matcher string            `json:"matcher,omitempty"`
		Hooks   []json.RawMessage `json:"hooks"`
	}{matcher, []json.RawMessage{h}}, "", "")
	return EventHook{Event: event, Entry: g}, err
}
