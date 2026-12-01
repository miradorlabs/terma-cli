package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/harness"
)

type claudeLayer struct {
	scope      string
	over       string
	outranking []string
}

const scopeRepositorySettings = "repository settings"

func (c exporter) layer() claudeLayer {
	if c.root != "" {
		return claudeLayer{
			scope: scopeRepositorySettings,
			over:  "this repository's " + claudeProjectSettings,
			outranking: []string{
				filepath.Join(c.root, filepath.FromSlash(claudeProjectLocalSettings)),
			},
		}
	}
	outranking := projectFilesAbove()
	if user, err := c.ConfigPath(); err == nil {
		outranking = slices.DeleteFunc(outranking, func(p string) bool { return sameFile(p, user) })
	}
	return claudeLayer{
		scope:      harness.ScopeUserSettings,
		over:       "your user settings",
		outranking: outranking,
	}
}

func sameFile(a, b string) bool {
	if filepath.Clean(a) == filepath.Clean(b) {
		return true
	}
	ai, err := os.Stat(a)
	if err != nil {
		return false
	}
	bi, err := os.Stat(b)
	return err == nil && os.SameFile(ai, bi)
}

func projectFilesAbove() []string {
	dir, err := os.Getwd()
	if err != nil {
		return nil
	}
	var out []string
	for {
		for _, name := range []string{"settings.local.json", "settings.json"} {
			out = append(out, filepath.Join(dir, ".claude", name))
		}
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			break
		}
		parent := filepath.Dir(dir)
		if parent == dir {
			break
		}
		dir = parent
	}
	return out
}

func redirectKeys() []string {
	keys := []string{harness.EnvOTLPEndpoint, harness.EnvOTLPHeaders, claudeBetaTracingEndpoint}
	for _, o := range perSignalOverrides {
		keys = append(keys, o.endpoint, o.headers, o.protocol)
	}
	return keys
}

func environmentConflicts(e harness.Exporter) []harness.Conflict {
	var out []harness.Conflict
	for _, key := range redirectKeys() {
		value := os.Getenv(key)
		if value == "" {
			continue
		}
		if !relevantToExporter(key, e) {
			continue
		}
		if expected, ok := expectedValue(key, e); ok && value == expected {
			continue
		}
		out = append(out, harness.Conflict{
			Key:        key,
			Value:      redactIfHeader(key, value),
			Reason:     "exported in your shell, where it takes effect regardless of what is written to the settings file",
			Credential: isRedirect(key),
			Scope:      harness.ScopeEnvironment,
			Clearable:  false,
		})
	}
	return out
}

func projectConflicts(e harness.Exporter, l claudeLayer) []harness.Conflict {
	var out []harness.Conflict
	for _, path := range l.outranking {
		out = append(out, conflictsInProjectFile(path, e, l)...)
	}
	return out
}

func conflictsInProjectFile(path string, e harness.Exporter, l claudeLayer) []harness.Conflict {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var doc struct {
		Env               map[string]string `json:"env"`
		OtelHeadersHelper string            `json:"otelHeadersHelper"`
	}
	if json.Unmarshal(data, &doc) != nil {
		return nil
	}

	var out []harness.Conflict
	for _, key := range redirectKeys() {
		value, ok := doc.Env[key]
		if !ok || value == "" || !relevantToExporter(key, e) {
			continue
		}
		if expected, ok := expectedValue(key, e); ok && value == expected {
			continue
		}
		out = append(out, harness.Conflict{
			Key:        key,
			Value:      redactIfHeader(key, value),
			Reason:     "set in " + path + ", which Claude Code applies over " + l.over,
			Credential: isRedirect(key),
			Scope:      harness.ScopeProject,
			Clearable:  false,
		})
	}
	if doc.OtelHeadersHelper != "" {
		out = append(out, harness.Conflict{
			Key:        claudeOtelHeadersHelper,
			Value:      doc.OtelHeadersHelper,
			Reason:     "set in " + path + ", and supplies its own OTLP headers over " + l.over,
			Credential: true,
			Scope:      harness.ScopeProject,
			Clearable:  false,
		})
	}
	return out
}

var captureKeys = []string{
	otelLogUserPrompts,
	otelLogAssistantResponse,
	otelLogToolDetails,
	otelLogToolContent,
}

func captureConflictsIn(dir string, l claudeLayer) []harness.Conflict {
	var out []harness.Conflict
	for _, key := range captureKeys {
		if value := os.Getenv(key); value != "" && !isOn(value) {
			out = append(out, harness.Conflict{
				Key:       key,
				Value:     value,
				Reason:    "exported in your shell as off, which suppresses this content however the settings file is written",
				Scope:     harness.ScopeEnvironment,
				Clearable: false,
				Advisory:  true,
			})
		}
	}
	out = append(out, captureConflictsInProjectFiles(dir, l)...)
	return out
}

func captureConflictsInProjectFiles(dir string, l claudeLayer) []harness.Conflict {
	var out []harness.Conflict
	for _, path := range l.outranking {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		var doc struct {
			Env map[string]string `json:"env"`
		}
		if json.Unmarshal(data, &doc) != nil {
			continue
		}
		owned := termaOwnedKeys(dir, path, doc.Env)
		for _, key := range captureKeys {
			value, ok := doc.Env[key]
			if !ok || value == "" || isOn(value) {
				continue
			}
			reason := "set off in " + path + ", which Claude Code applies over " + l.over
			if owned[key] {
				reason = "turned off in " + path + " by an earlier terma (remove it from that file)"
			}
			out = append(out, harness.Conflict{
				Key:       key,
				Value:     value,
				Reason:    reason,
				Scope:     harness.ScopeProject,
				Clearable: false,
				Advisory:  true,
			})
		}
	}
	return out
}

func termaOwnedKeys(dir, path string, env map[string]string) map[string]bool {
	j, err := harness.LoadJournal(dir, exporter{}.Name(), path)
	if err != nil || j == nil {
		return nil
	}
	owned := map[string]bool{}
	for key, installed := range j.Installed {
		if env[key] == installed {
			owned[key] = true
		}
	}
	return owned
}

func relevantToExporter(key string, e harness.Exporter) bool {
	for _, o := range perSignalOverrides {
		if key == o.endpoint || key == o.headers || key == o.protocol {
			return e.HasSignal(o.signal)
		}
	}
	if key == claudeBetaTracingEndpoint {
		return e.HasSignal(harness.SignalTraces) || e.HasSignal(harness.SignalLogs)
	}
	return true
}

func expectedValue(key string, e harness.Exporter) (string, bool) {
	switch key {
	case harness.EnvOTLPEndpoint:
		return e.Endpoint, true
	}
	for _, o := range perSignalOverrides {
		switch key {
		case o.endpoint:
			return e.SignalEndpoint(o.signal), true
		case o.protocol:
			return harness.ProtocolHTTPProtobuf, true
		}
	}
	return "", false
}

func isRedirect(key string) bool {
	if key == claudeBetaTracingEndpoint {
		return true
	}
	for _, o := range perSignalOverrides {
		if key == o.endpoint {
			return true
		}
	}
	return false
}

func redactIfHeader(key, value string) string {
	if key == harness.EnvOTLPHeaders {
		return ""
	}
	for _, o := range perSignalOverrides {
		if key == o.headers {
			return ""
		}
	}
	return value
}
