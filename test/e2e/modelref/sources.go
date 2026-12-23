package main

import (
	"context"
	"strings"
	"time"
)

type observation struct {
	source  string
	vendor  string
	id      string
	url     string
	listed  bool
	stale   bool
	facts   map[string]any
	docs    map[string]Page
	listing map[string]any
}

func sourceRank(source string) int {
	switch {
	case strings.HasSuffix(source, "-api"):
		return 0
	case strings.HasSuffix(source, "-docs"):
		return 1
	case source == "models.dev":
		return 2
	case source == "openrouter":
		return 3
	}
	return 4
}

type vendor struct {
	id, name      string
	docsURL       string
	changelogURL  string
	changelogMD   string
	changelogDate func(heading string, level int, st *dateState) string
	openrouter    []string
	modelsdev     string
	keyEnv        string
	apiLists      bool
	catalogLists  bool
	ownPrefixes   []string
	index         func(ctx context.Context, c *client) ([]string, error)
	docs          func(ctx context.Context, c *client, now time.Time) ([]observation, error)
	api           func(ctx context.Context, c *client, key string) ([]observation, error)
	probe         func(ctx context.Context, c *client, key string, m *Snapshot) *Probes
}

func (v *vendor) owns(id string) bool {
	if strings.Contains(id, "/") {
		return false
	}
	if len(v.ownPrefixes) == 0 {
		return true
	}
	low := strings.ToLower(id)
	for _, p := range v.ownPrefixes {
		p = strings.ToLower(p)
		if !strings.HasPrefix(low, p) {
			continue
		}
		if len(low) == len(p) {
			return true
		}
		c := low[len(p)]
		if c == '-' || c == '.' || c == '_' || isDigit(c) {
			return true
		}
	}
	return false
}

func (v *vendor) inCatalog(src string) bool {
	switch src {
	case "models.dev":
		return v.modelsdev != ""
	case "openrouter":
		return len(v.openrouter) > 0
	}
	return false
}

var vendors = []*vendor{anthropic, openAI, google, xAI, mistral, moonshot, deepseek, alibaba, zai, minimax, meta}

func vendorByID(id string) *vendor {
	for _, v := range vendors {
		if v.id == id {
			return v
		}
	}
	return nil
}

const (
	factName              = "name"
	factReleasedAt        = "released_at"
	factKnowledgeCutoff   = "knowledge_cutoff"
	factTrainingCutoff    = "training_cutoff"
	factContextWindow     = "context_window"
	factMaxInput          = "max_input"
	factMaxOutput         = "max_output"
	factInputModalities   = "input_modalities"
	factOutputModalities  = "output_modalities"
	factReasoning         = "reasoning"
	factReasoningEfforts  = "reasoning_efforts"
	factDefaultEffort     = "default_effort"
	factThinking          = "thinking"
	factToolCalling       = "tool_calling"
	factStructuredOutputs = "structured_outputs"
	factSampling          = "sampling_parameters"
	factOpenWeights       = "open_weights"
	factStatus            = "status"
	factDeprecatedAt      = "deprecated_at"
	factRetiresAt         = "retires_at"
	factRetiresNotBefore  = "retires_not_before"
	factAliases           = "aliases"
	factSnapshots         = "snapshots"
	factPlatformIDs       = "platform_ids"
	factEndpoints         = "endpoints"
	factFeatures          = "features"
	factUnsupported       = "unsupported_features"
	factTools             = "tools"
	factRegions           = "regions"
	factBatch             = "batch"
	factLatency           = "latency"
	factDescription       = "description"
)

var factOrder = []string{factName, factDescription, factStatus, factReleasedAt, factKnowledgeCutoff, factTrainingCutoff,
	factContextWindow, factMaxInput, factMaxOutput, factInputModalities, factOutputModalities, factReasoning, factThinking,
	factReasoningEfforts, factDefaultEffort, factToolCalling, factStructuredOutputs, factSampling, factOpenWeights,
	factFeatures, factUnsupported, factTools, factEndpoints, factBatch, factLatency, factRegions, factAliases, factSnapshots,
	factPlatformIDs, factDeprecatedAt, factRetiresAt, factRetiresNotBefore, factReplacement}

func setFact(facts map[string]any, key string, v any) {
	switch x := v.(type) {
	case nil:
		return
	case string:
		switch strings.TrimSpace(x) {
		case "", "—", "–", "-", "N/A", "n/a":
			return
		}
	case []string:
		if len(x) == 0 {
			return
		}
	case map[string]string:
		if len(x) == 0 {
			return
		}
	}
	facts[key] = v
}
