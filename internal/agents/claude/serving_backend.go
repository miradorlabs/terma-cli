package claude

import (
	"cmp"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/servinghost"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func servingBackend(repoRoot string) string {
	return readFunding(repoRoot).servingBackend()
}

func (f claudeFunding) servingBackend() string {
	if f.route.unreadable {
		return ""
	}
	return routeBackend(f.route.lookup, f.route.helper || f.storedLogin)
}

var claudeCloudBackends = []string{
	semconv.TermaServingBackendAwsBedrock, semconv.TermaServingBackendGoogleVertex, semconv.TermaServingBackendAzureFoundry,
	semconv.TermaServingBackendAnthropicAws, semconv.TermaServingBackendAnthropicGoogleCloud,
}

func (f claudeFunding) authKind(backend string) string {
	switch {
	case f.route.unreadable, backend == "", backend == semconv.TermaServingBackendPrivate:
		return ""
	case slices.Contains(claudeCloudBackends, backend):
		return semconv.TermaAuthKindCloud
	case backend == semconv.TermaServingBackendAnthropic &&
		f.route.lookup("ANTHROPIC_AUTH_TOKEN") == "" && f.route.lookup("CLAUDE_CODE_OAUTH_TOKEN") == "" &&
		(f.route.helper || !f.route.keysUnchecked && f.route.lookup("ANTHROPIC_API_KEY") != ""):
		return semconv.TermaAuthKindApiKey
	}
	return ""
}

func (f claudeFunding) routeAttrs(attrs map[string]any) {
	backend := f.servingBackend()
	hookrun.BoundedAttr(attrs, semconv.TermaServingBackendKey, backend)
	hookrun.BoundedAttr(attrs, semconv.TermaAuthKindKey, f.authKind(backend))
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
