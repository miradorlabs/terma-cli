package delivery

import (
	"maps"
	"net/url"
	"strings"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const legacyNudgeTextKey = "terma.nudge.text"

var hookContent = map[string][]string{
	semconv.TermaToolCallEvent:          {semconv.GenAIToolCallArgumentsKey, semconv.TermaSkillNameKey},
	semconv.TermaSkillLoadedEvent:       {semconv.TermaSkillNameKey},
	semconv.TermaNudgeEvent:             {legacyNudgeTextKey},
	semconv.TermaApprovalRequestedEvent: {semconv.TermaApprovalReasonKey},
}

var contentFree = map[string]bool{
	semconv.TermaSessionStartEvent: true, semconv.TermaSessionEndEvent: true,
	semconv.TermaCompactionEvent: true, semconv.TermaFilesTouchedEvent: true,
	semconv.TermaCommitStampedEvent: true, semconv.TermaCommitEvent: true, semconv.TermaCommitUnattributedEvent: true,
	semconv.TermaPushEvent: true, semconv.TermaSessionQuotaEvent: true, semconv.TermaSessionAccountEvent: true, semconv.TermaSessionLimitEvent: true,
	semconv.TermaSessionCaptureEvent: true, semconv.TermaSubagentStartEvent: true, semconv.TermaSubagentEndEvent: true,
	semconv.TermaSubagentCallEvent: true, semconv.TermaSessionObservationEvent: true,
	semconv.TermaAssistantMessageEvent: true, semconv.TermaSessionTitleEvent: true,
	semconv.TermaModelCallResponseEvent: true, semconv.TermaModelCallEvent: true,
	semconv.TermaToolResultEvent: true,
}

var promptContent = map[string][]string{
	semconv.TermaUserMessageEvent: {semconv.TermaMessageTextKey, semconv.TermaMessageTruncatedKey},
}

func (r Router) Outgoing(org config.Policy, projectID string, e spool.Event) (spool.Event, bool) {
	org = routing.EffectivePolicy(r.StateDir, org, projectID)
	if !org.Admits(e.Repository) {
		return spool.Event{}, false
	}
	return r.admit(org, e)
}

type EventContentRule struct {
	Keep      bool
	StripKeys []string
}

func StripSkillName(skillSource string, prompts, toolContent bool) bool {
	switch skillSource {
	case semconv.TermaSkillSourcePrompt:
		return !prompts
	case semconv.TermaSkillSourceTool:
		return !toolContent
	default:
		return !prompts || !toolContent
	}
}

func ClassifyEventContent(eventName string, prompts, toolContent bool, consented func() bool) EventContentRule {
	var rule EventContentRule
	switch {
	case promptContent[eventName] != nil:
		rule.Keep = true
		if !prompts || !consented() {
			rule.StripKeys = append(rule.StripKeys, promptContent[eventName]...)
		}
	case eventName == semconv.TermaNudgeEvent:
		rule.Keep = true
		rule.StripKeys = append(rule.StripKeys, hookContent[eventName]...)
	case eventName == semconv.TermaSkillLoadedEvent:
		rule.Keep = true
		if !prompts || !toolContent || !consented() {
			rule.StripKeys = append(rule.StripKeys, hookContent[eventName]...)
		}
	case hookContent[eventName] != nil:
		rule.Keep = true
		if !toolContent || !consented() {
			rule.StripKeys = append(rule.StripKeys, hookContent[eventName]...)
		}
	case eventName == semconv.TermaAssistantMessageEvent, eventName == semconv.TermaSessionTitleEvent:
		rule.Keep = prompts && consented()
	case eventName == semconv.TermaToolResultEvent:
		rule.Keep = toolContent && consented()
	case contentFree[eventName]:
		rule.Keep = true
	default:
		rule.Keep = prompts && toolContent
	}
	if !rule.Keep || prompts && toolContent {
		return rule
	}
	rule.StripKeys = append(rule.StripKeys, semconv.UserEmailKey)
	if !toolContent {
		rule.StripKeys = append(rule.StripKeys, semconv.TermaRepositoryRootKey)
	}
	return rule
}

func (r Router) admit(pol config.Policy, e spool.Event) (spool.Event, bool) {
	if pol.CollectsNothing || e.Global && !pol.Global() {
		return spool.Event{}, false
	}
	prompts, toolContent := pol.Content()
	consented := sync.OnceValue(func() bool { return r.consented(e, pol.Global()) })
	rule := ClassifyEventContent(e.Name, prompts, toolContent, consented)
	if !rule.Keep {
		return spool.Event{}, false
	}
	strip := rule.StripKeys
	if e.Name == semconv.TermaSkillLoadedEvent {
		src, _ := e.Attrs[semconv.TermaSkillSourceKey].(string)
		if !StripSkillName(src, prompts, toolContent) && consented() {
			strip = withoutKey(strip, semconv.TermaSkillNameKey)
		}
	}
	if len(strip) > 0 {
		e.Attrs = maps.Clone(e.Attrs)
		for _, k := range strip {
			delete(e.Attrs, k)
		}
	}
	return e, true
}

func withoutKey(keys []string, drop string) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if k != drop {
			out = append(out, k)
		}
	}
	return out
}

func wire(batch []spool.Event) []spool.Event {
	out := make([]spool.Event, len(batch))
	for i, e := range batch {
		e.Attrs = maps.Clone(e.Attrs)
		delete(e.Attrs, hookrun.AttrProjectID)
		if _, named := e.Attrs[semconv.VCSRepositoryURLFullKey]; !named {
			if u := repositoryURL(e.Repository); u != "" {
				if e.Attrs == nil {
					e.Attrs = map[string]any{}
				}
				e.Attrs[semconv.VCSRepositoryURLFullKey] = u
			}
		}
		out[i] = e
	}
	return out
}

func repositoryURL(r config.Repository) string {
	host, path, ok := strings.Cut(r.Origin, "/")
	if !ok || host == "" || path == "" {
		return ""
	}
	if strings.HasSuffix(path, ".git") {
		path += ".git"
	}
	if strings.Contains(host, ":") {
		host = "[" + host + "]"
	}
	return (&url.URL{Scheme: "https", Host: host, Path: "/" + path}).String()
}
