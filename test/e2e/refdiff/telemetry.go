package refdiff

import "maps"

var ProbeFields = []string{"type", "unit", "temporality", "monotonic", "parent", "parents", "root"}

func TelemetryMeasured(t map[string]any) (census, probe bool) {
	_, probe = t["export"]
	surfaces, _ := t["surfaces"].(map[string]any)
	for _, raw := range surfaces {
		s, _ := raw.(map[string]any)
		if _, ok := s["keys"]; ok {
			return true, probe
		}
	}
	return false, probe
}

func comparableTelemetry(a, b map[string]any) (map[string]any, map[string]any) {
	ac, ap := TelemetryMeasured(a)
	bc, bp := TelemetryMeasured(b)
	m := measuredByBoth{keys: ac && bc, probe: ap && bp, sameSurfaces: (ac && bc) || (!ac && !bc && ap && bp)}
	return m.strip(a, b), m.strip(b, a)
}

type measuredByBoth struct{ keys, probe, sameSurfaces bool }

func Probed(s map[string]any) bool {
	for _, f := range ProbeFields {
		if _, ok := s[f]; ok {
			return true
		}
	}
	return false
}

func (m measuredByBoth) strip(t, other map[string]any) map[string]any {
	out := maps.Clone(t)
	if !m.probe {
		delete(out, "export")
	} else if e, ok := t["export"].(map[string]any); ok {
		o, _ := other["export"].(map[string]any)
		out["export"] = comparableExport(e, o)
	}
	surfaces, _ := t["surfaces"].(map[string]any)
	if surfaces == nil {
		return out
	}
	others, _ := other["surfaces"].(map[string]any)
	kept := map[string]any{}
	for name, raw := range surfaces {
		o, both := others[name].(map[string]any)
		if m.sameSurfaces || both {
			s, _ := raw.(map[string]any)
			kept[name] = m.stripSurface(s, both && Probed(s) && Probed(o))
		}
	}
	out["surfaces"] = kept
	return out
}

func (m measuredByBoth) stripSurface(s map[string]any, bothProbed bool) map[string]any {
	c := maps.Clone(s)
	if !m.keys {
		delete(c, "keys")
	}
	if !m.probe || !bothProbed {
		for _, f := range ProbeFields {
			delete(c, f)
		}
	}
	return c
}

const minIntervalBatches = 2

func comparableExport(e, other map[string]any) map[string]any {
	out := maps.Clone(e)
	delete(out, "interval_batches")
	intervals, _ := e["interval_ms"].(map[string]any)
	if intervals == nil {
		return out
	}
	batches := func(x map[string]any, signal string) float64 {
		b, _ := x["interval_batches"].(map[string]any)
		n, _ := b[signal].(float64)
		return n
	}
	kept := map[string]any{}
	for signal, v := range intervals {
		if batches(e, signal) >= minIntervalBatches && batches(other, signal) >= minIntervalBatches {
			kept[signal] = v
		}
	}
	if len(kept) == 0 {
		delete(out, "interval_ms")
	} else {
		out["interval_ms"] = kept
	}
	return out
}
