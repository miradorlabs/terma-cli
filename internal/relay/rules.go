package relay

import (
	"cmp"
	"fmt"
	"maps"
	"slices"
	"strings"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type rules struct {
	sessionKeys          []shape.SessionKey
	startEvents          []string
	promptFields         []string
	promptDropFields     []string
	promptBodyEvents     []string
	resourcePromptFields []string
	messageFields        []string
	toolContentFields    []string
	toolContentEvents    []string
	agents               []shape.CaptureRules
	bodyPrefixes         []string
	safeKeys             map[string]bool
	safePrefixes         []string
	metricSafeKeys       map[string][]string
	homeRelativeScopes   []string
	principalEmails      []string
}

const defaultMarker = "<REDACTED>"

var generic = shape.CaptureRules{
	PromptDropFields: []string{"gen_ai.prompt", "gen_ai.completion", "gen_ai.input.messages", "gen_ai.output.messages",
		"gen_ai.system_instructions", "gen_ai.tool.definitions", "gen_ai.tool.description", "gen_ai.agent.description",
		"gen_ai.request.stop_sequences",
		"error", "reason", "reasoning", "metadata", "value", "key", "from", "db"},
	MessageFields:        []string{"gen_ai.input.messages", "gen_ai.output.messages"},
	ResourcePromptFields: []string{"process.command_args", "process.command_line"},
	ToolContentFields:    []string{"gen_ai.tool.call.arguments", "gen_ai.tool.call.result", semconv.TermaSkillNameKey, "file_path", "result", "cwd"},
}

func compose(correlators []shape.Correlator, capturers []shape.Capturer) *rules {
	r := &rules{}
	type scopedAttr struct{ attr, scope string }
	byAttr := map[scopedAttr]shape.SessionKey{}
	for _, c := range correlators {
		cor := c.Correlation()
		for _, k := range cor.SessionKeys {
			at := scopedAttr{k.Attr, k.Scope}
			if prev, ok := byAttr[at]; ok && prev != k {
				panic(fmt.Sprintf("relay: session key %q declared as %+v and %+v", k.Attr, prev, k))
			}
			byAttr[at] = k
		}
		r.startEvents = union(r.startEvents, cor.StartEvents)
	}
	r.sessionKeys = slices.SortedFunc(maps.Values(byAttr), func(a, b shape.SessionKey) int {
		return cmp.Or(cmp.Compare(a.Rank, b.Rank), strings.Compare(a.Attr, b.Attr), strings.Compare(b.Scope, a.Scope))
	})
	r.safeKeys, r.safePrefixes = maps.Clone(genericSafeKeys), slices.Clone(genericSafePrefixes)
	r.metricSafeKeys = map[string][]string{}
	all := []shape.CaptureRules{generic}
	for _, c := range capturers {
		all = append(all, c.CaptureRules())
	}
	for _, c := range all {
		r.promptFields = union(r.promptFields, c.PromptFields)
		r.promptDropFields = union(r.promptDropFields, c.PromptDropFields)
		r.promptBodyEvents = union(r.promptBodyEvents, c.PromptBodyEvents)
		r.resourcePromptFields = union(r.resourcePromptFields, c.ResourcePromptFields)
		r.messageFields = union(r.messageFields, c.MessageFields)
		r.promptDropFields = union(r.promptDropFields, c.MessageFields)
		r.toolContentFields = union(r.toolContentFields, c.ToolContentFields)
		r.toolContentEvents = union(r.toolContentEvents, c.ToolContentEvents)
		r.bodyPrefixes = union(r.bodyPrefixes, c.BodyPrefixes)
		r.homeRelativeScopes = union(r.homeRelativeScopes, c.HomeRelativeScopes)
		for _, k := range c.SafeKeys {
			r.safeKeys[k] = true
		}
		r.safePrefixes = union(r.safePrefixes, c.SafePrefixes)
		for metric, keys := range c.MetricSafeKeys {
			r.metricSafeKeys[metric] = union(r.metricSafeKeys[metric], keys)
		}
		if c.Principal.Email != "" {
			r.principalEmails = union(r.principalEmails, []string{c.Principal.Email})
		}
		if len(c.MarkerKeys) > 0 {
			r.agents = append(r.agents, shape.CaptureRules{Marker: c.Marker, MarkerKeys: slices.Clone(c.MarkerKeys), Principal: c.Principal})
		}
	}
	return r
}

func union(set, add []string) []string {
	for _, s := range add {
		if !slices.Contains(set, s) {
			set = append(set, s)
		}
	}
	return set
}

func (r *rules) agent(attrs []*commonpb.KeyValue) (shape.CaptureRules, bool) {
	for _, a := range r.agents {
		for _, kv := range attrs {
			if slices.Contains(a.MarkerKeys, kv.GetKey()) {
				return a, true
			}
		}
	}
	return shape.CaptureRules{}, false
}

func (r *rules) marker(attrs []*commonpb.KeyValue) string {
	if a, ok := r.agent(attrs); ok && a.Marker != "" {
		return a.Marker
	}
	return defaultMarker
}

func (r *rules) principal(attrs []*commonpb.KeyValue) *commonpb.KeyValue {
	a, ok := r.agent(attrs)
	if !ok || a.Principal.Email == "" {
		return nil
	}
	scope, email := attrString(attrs, a.Principal.Scope), attrString(attrs, a.Principal.Email)
	if scope == "" || email == "" {
		return nil
	}
	return &commonpb.KeyValue{Key: semconv.TermaAccountSeatIDKey, Value: strValue(shape.SeatID(scope, email))}
}
