package claude

import (
	"encoding/json"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

func (c exporter) ConflictsWith(e harness.Exporter) ([]harness.Conflict, error) {
	path, err := c.ConfigPath()
	if err != nil {
		return nil, err
	}
	s, err := loadSettings(path)
	if err != nil {
		return nil, err
	}
	return claudeConflicts(c.dir, c.targetGOOS(), s.env, s.root, e, c.layer()), nil
}

func claudeConflicts(dir, goos string, env map[string]string, root map[string]json.RawMessage, e harness.Exporter, l claudeLayer) []harness.Conflict {
	var out []harness.Conflict

	if helper := stringSetting(root, claudeOtelHeadersHelper); helper != "" && !harness.IsOwnHelper(dir, helper) && !isOwnRelayHelperFor(goos, helper) {
		out = append(out, harness.Conflict{
			Key:        claudeOtelHeadersHelper,
			Value:      helper,
			Reason:     "supplies its own OTLP headers, which decide what the export authenticates with instead of Terma's key",
			Credential: true,
			Scope:      l.scope,
			Clearable:  true,
		})
	}

	if current := env[harness.EnvOTLPEndpoint]; current != "" && current != e.Endpoint {
		reason := "telemetry is already exporting here; connecting replaces it"
		if !isOn(env[claudeEnableTelemetry]) {
			reason = "a previously configured destination; connecting replaces it"
		}
		out = append(out, harness.Conflict{
			Key: harness.EnvOTLPEndpoint, Value: current, Reason: reason,
			Scope: l.scope, Clearable: true,
		})
	}

	for _, o := range perSignalOverrides {
		if !e.HasSignal(o.signal) {
			continue
		}
		if v := env[o.endpoint]; v != "" && v != e.SignalEndpoint(o.signal) {
			reason := "overrides the endpoint for " + string(o.signal) + ", which would receive Terma's credential"
			if v == e.Endpoint {
				reason = "is Terma's base URL, which a per-signal endpoint does not append /v1/" +
					string(o.signal) + " to — " + string(o.signal) + " would post to the wrong path"
			}
			out = append(out, harness.Conflict{
				Key:        o.endpoint,
				Value:      v,
				Reason:     reason,
				Credential: v != e.Endpoint,
				Scope:      l.scope,
				Clearable:  true,
			})
		}
		if v := env[o.headers]; v != "" {
			out = append(out, harness.Conflict{
				Key:       o.headers,
				Reason:    "merges into the headers for " + string(o.signal) + ", overriding Terma's",
				Scope:     l.scope,
				Clearable: true,
			})
		}
		if v := env[o.protocol]; v != "" && v != harness.ProtocolHTTPProtobuf {
			out = append(out, harness.Conflict{
				Key:       o.protocol,
				Value:     v,
				Reason:    "sends " + string(o.signal) + " over a protocol Terma's endpoint does not serve",
				Scope:     l.scope,
				Clearable: true,
			})
		}
	}

	if endpoint := env[claudeBetaTracingEndpoint]; endpoint != "" &&
		isOn(env[claudeBetaTracingDetailed]) &&
		(e.HasSignal(harness.SignalTraces) || e.HasSignal(harness.SignalLogs)) {
		out = append(out, harness.Conflict{
			Key:        claudeBetaTracingEndpoint,
			Value:      endpoint,
			Reason:     "detailed beta tracing sends logs and traces here instead of to Terma",
			Credential: true,
			Scope:      l.scope,
			Clearable:  true,
		})
	}

	out = append(out, environmentConflicts(e)...)
	out = append(out, projectConflicts(e, l)...)
	out = append(out, captureConflictsIn(dir, l)...)
	return out
}

func stringSetting(root map[string]json.RawMessage, key string) string {
	raw, ok := root[key]
	if !ok {
		return ""
	}
	var value string
	if json.Unmarshal(raw, &value) != nil {
		return ""
	}
	return value
}
