package claude

import (
	"cmp"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/servinghost"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func servingBackend(repoRoot string) string {
	f := readFunding(repoRoot)
	if f.route.unreadable {
		return ""
	}
	return routeBackend(f.route.lookup, f.route.helper || f.Status == hookrun.StatusPresent)
}

func routeBackend(lookup func(string) string, storedCredential bool) string {
	base := lookup("ANTHROPIC_BASE_URL")
	if isOn(lookup("CLAUDE_CODE_USE_GATEWAY")) && base != "" {
		return baseURLBackend(base)
	}
	if c, ok := cloudRoute(lookup); ok {
		own := lookup(c.baseURLVar)
		if own == "" {
			return c.backend
		}
		switch kind, ok := servinghost.Of(own); {
		case !ok:
			return ""
		case slices.Contains(c.own, kind):
			return c.backend
		}
		return semconv.TermaServingBackendPrivate
	}
	if base != "" {
		return baseURLBackend(base)
	}
	if storedCredential || firstPartyKey(lookup) {
		return semconv.TermaServingBackendAnthropic
	}
	return ""
}

var claudeHostBackends = map[servinghost.Kind]string{
	servinghost.Anthropic:            semconv.TermaServingBackendAnthropic,
	servinghost.Bedrock:              semconv.TermaServingBackendAwsBedrock,
	servinghost.Vertex:               semconv.TermaServingBackendGoogleVertex,
	servinghost.Azure:                semconv.TermaServingBackendAzureFoundry,
	servinghost.AnthropicAWS:         semconv.TermaServingBackendAnthropicAws,
	servinghost.AnthropicGoogleCloud: semconv.TermaServingBackendAnthropicGoogleCloud,
}

func baseURLBackend(raw string) string {
	kind, ok := servinghost.Of(raw)
	if !ok || kind == servinghost.GooglePSC {
		return ""
	}
	return cmp.Or(claudeHostBackends[kind], semconv.TermaServingBackendPrivate)
}
