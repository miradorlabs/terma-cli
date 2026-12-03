package claude

import (
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/servinghost"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const (
	sourceClaudeAccount     = "claude_account"
	sourceClaudeStatusline  = "claude_statusline"
	sourceClaudeStopFailure = "claude_stop_failure"
	sourceClaudeTranscript  = "claude_transcript"
)

type claudeFunding struct {
	hookrun.FundingEvidence
	route          claudeRoute
	oauthEffective bool
}

type claudeRoute struct {
	envs       []map[string]json.RawMessage
	helper     bool
	unreadable bool
}

func readFunding(repoRoot string) claudeFunding {
	e := hookrun.FundingEvidence{Source: sourceClaudeAccount, Status: "unreadable", Attrs: map[string]any{}}
	unread := claudeRoute{unreadable: true}
	configPath, err := (exporter{}).ConfigPath()
	if err != nil {
		return claudeFunding{FundingEvidence: e, route: unread}
	}
	accountPath := filepath.Join(filepath.Dir(configPath), ".claude.json")
	if strings.TrimSpace(os.Getenv("CLAUDE_CONFIG_DIR")) == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return claudeFunding{FundingEvidence: e, route: unread}
		}
		accountPath = filepath.Join(home, ".claude.json")
	}
	doc, status := hookrun.ReadEvidenceJSON(accountPath)
	e.Status = status
	if status == "present" {
		var account map[string]json.RawMessage
		raw, ok := doc["oauthAccount"]
		if !ok || string(raw) == "null" {
			e.Status = "missing"
		} else if json.Unmarshal(raw, &account) != nil || account == nil {
			e.Status = "malformed"
		} else {
			for from, to := range map[string]string{
				"accountUuid": semconv.TermaAccountIDKey, "organizationUuid": semconv.TermaAccountOrganizationIDKey,
				"billingType": semconv.TermaAccountBillingTypeKey, "organizationType": semconv.TermaAccountOrganizationTypeKey,
				"seatTier": semconv.TermaAccountSeatTierKey, "userRateLimitTier": semconv.TermaAccountRateLimitTierKey,
				"organizationRateLimitTier": semconv.TermaAccountOrganizationRateLimitTierKey,
			} {
				hookrun.CopyEvidenceString(e.Attrs, account, from, to)
			}
			hookrun.CopyEvidenceBool(e.Attrs, account, "hasExtraUsageEnabled", semconv.TermaAccountExtraUsageEnabledKey)
			var email string
			if json.Unmarshal(account["emailAddress"], &email) == nil && hookrun.ValidEmail(email) {
				e.Attrs[semconv.UserEmailKey] = email
			}
		}
	}
	route := readClaudeRoute(repoRoot, configPath)
	f := claudeFunding{FundingEvidence: e, route: route, oauthEffective: oauthAccountIsEffective(route)}
	if !f.oauthEffective {
		delete(e.Attrs, semconv.UserEmailKey)
	}
	return f
}

var claudeManagedSettingsRoot = string(filepath.Separator)

func readClaudeRoute(repoRoot, configPath string) claudeRoute {
	var paths []string
	if repoRoot != "" {
		paths = append(paths, filepath.Join(repoRoot, ".claude", "settings.local.json"), filepath.Join(repoRoot, ".claude", "settings.json"))
	}
	paths = append(paths, configPath)
	var r claudeRoute
	managed := isOn(os.Getenv("CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"))
	if !managed && runtime.GOOS != "windows" {
		paths = append(Agent{}.ManagedHookFiles(claudeManagedSettingsRoot), paths...)
	}
	for _, path := range paths {
		settings, status := hookrun.ReadEvidenceJSON(path)
		if status != hookrun.StatusPresent && status != "missing" {
			r.unreadable = true
			continue
		}
		var env map[string]json.RawMessage
		if !managed && json.Unmarshal(settings["env"], &env) == nil {
			r.envs = append(r.envs, env)
		}
		if raw, ok := settings["apiKeyHelper"]; ok {
			var command string
			if json.Unmarshal(raw, &command) != nil || strings.TrimSpace(command) != "" {
				r.helper = true
			}
		}
	}
	return r
}

var claudeCredentialVars = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"}

func (r claudeRoute) lookup(key string) string {
	if v, ok := os.LookupEnv(key); ok && (v != "" || !slices.Contains(claudeCredentialVars, key)) {
		return strings.TrimSpace(v)
	}
	for _, env := range r.envs {
		if raw, ok := env[key]; ok {
			var v string
			_ = json.Unmarshal(raw, &v)
			return strings.TrimSpace(v)
		}
	}
	return ""
}

type claudeCloud struct {
	switchVar, baseURLVar string
	own                   []servinghost.Kind
	backend               string
}

var claudeClouds = []claudeCloud{
	{"CLAUDE_CODE_USE_BEDROCK", "ANTHROPIC_BEDROCK_BASE_URL", []servinghost.Kind{servinghost.Bedrock}, semconv.TermaServingBackendAwsBedrock},
	{"CLAUDE_CODE_USE_FOUNDRY", "ANTHROPIC_FOUNDRY_BASE_URL", []servinghost.Kind{servinghost.Azure}, semconv.TermaServingBackendAzureFoundry},
	{"CLAUDE_CODE_USE_ANTHROPIC_AWS", "ANTHROPIC_AWS_BASE_URL", []servinghost.Kind{servinghost.AnthropicAWS},
		semconv.TermaServingBackendAnthropicAws},
	{"CLAUDE_CODE_USE_ANTHROPIC_GOOGLE_CLOUD", "ANTHROPIC_GOOGLE_CLOUD_BASE_URL",
		[]servinghost.Kind{servinghost.AnthropicGoogleCloud, servinghost.GooglePSC}, semconv.TermaServingBackendAnthropicGoogleCloud},
	{claudeUseMantle, "ANTHROPIC_BEDROCK_MANTLE_BASE_URL", []servinghost.Kind{servinghost.Bedrock}, semconv.TermaServingBackendAwsBedrock},
	{"CLAUDE_CODE_USE_VERTEX", "ANTHROPIC_VERTEX_BASE_URL", []servinghost.Kind{servinghost.Vertex, servinghost.GooglePSC},
		semconv.TermaServingBackendGoogleVertex},
}

const claudeUseMantle = "CLAUDE_CODE_USE_MANTLE"

func cloudRoute(lookup func(string) string) (claudeCloud, bool) {
	i := slices.IndexFunc(claudeClouds, func(c claudeCloud) bool { return isOn(lookup(c.switchVar)) })
	if i < 0 {
		return claudeCloud{}, false
	}
	if i == 0 && isOn(lookup(claudeUseMantle)) {
		i = slices.IndexFunc(claudeClouds, func(c claudeCloud) bool { return c.switchVar == claudeUseMantle })
	}
	return claudeClouds[i], true
}

func firstPartyKey(lookup func(string) string) bool {
	return slices.ContainsFunc(claudeCredentialVars, func(key string) bool { return lookup(key) != "" })
}

func oauthAccountIsEffective(r claudeRoute) bool {
	_, cloud := cloudRoute(r.lookup)
	return !r.unreadable && !r.helper && !cloud && !firstPartyKey(r.lookup)
}
