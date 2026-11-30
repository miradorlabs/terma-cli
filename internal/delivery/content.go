package delivery

import (
	"maps"
	"net/url"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

var hookContent = map[string][]string{
	semconv.TermaToolCallEvent:          {semconv.GenAIToolCallArgumentsKey},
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
	if !r.Allowed(org, projectID, e) {
		return spool.Event{}, false
	}
	return r.withhold(routing.EffectivePolicy(r.StateDir, org, projectID), e)
}

func (r Router) withhold(pol config.Policy, e spool.Event) (spool.Event, bool) {
	prompts, toolContent := pol.Content()
	promptKeys, said := promptContent[e.Name]
	if said && (!prompts || !r.consented(e, pol.Global())) {
		e.Attrs = maps.Clone(e.Attrs)
		for _, k := range promptKeys {
			delete(e.Attrs, k)
		}
	}
	toolKeys, ok := hookContent[e.Name]
	if ok && !r.consented(e, pol.Global()) {
		e.Attrs = maps.Clone(e.Attrs)
		for _, k := range toolKeys {
			delete(e.Attrs, k)
		}
	}
	if prompts && toolContent {
		return e, true
	}
	if !ok && !contentFree[e.Name] && !said {
		return spool.Event{}, false
	}
	e.Attrs = maps.Clone(e.Attrs)
	delete(e.Attrs, semconv.UserEmailKey)
	if !toolContent {
		for _, k := range toolKeys {
			delete(e.Attrs, k)
		}
		delete(e.Attrs, semconv.TermaRepositoryRootKey)
	}
	return e, true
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
