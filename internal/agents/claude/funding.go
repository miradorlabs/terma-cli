package claude

import (
	"encoding/json"
	"errors"
	"io/fs"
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
	storedLogin    bool
}

type claudeRoute struct {
	envs          []map[string]json.RawMessage
	rejectedKeys  []string
	keysUnchecked bool
	helper        bool
	unreadable    bool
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
	var responses struct {
		Rejected []string `json:"rejected"`
	}
	raw, ok := doc["customApiKeyResponses"]
	switch {
	case status != hookrun.StatusPresent && status != "missing":
		route.keysUnchecked = true
	case !ok:
	case json.Unmarshal(raw, &responses) != nil:
		route.keysUnchecked = true
	default:
		route.rejectedKeys = responses.Rejected
	}
	f := claudeFunding{FundingEvidence: e, route: route, oauthEffective: oauthAccountIsEffective(route), storedLogin: e.Status == hookrun.StatusPresent}
	if !f.oauthEffective {
		delete(e.Attrs, semconv.UserEmailKey)
	}
	return f
}

var claudeManagedSettingsRoot = func() string {
	if runtime.GOOS == "windows" {
		return `C:\`
	}
	return "/"
}()

func claudeManagedSettingsPath() string {
	switch runtime.GOOS {
	case "darwin":
		return filepath.Join(claudeManagedSettingsRoot, "Library", "Application Support", "ClaudeCode", "managed-settings.json")
	case "windows":
		return filepath.Join(claudeManagedSettingsRoot, "Program Files", "ClaudeCode", "managed-settings.json")
	}
	return filepath.Join(claudeManagedSettingsRoot, "etc", "claude-code", "managed-settings.json")
}

type settingsSource struct {
	path    string
	trusted bool
}

func readClaudeRoute(repoRoot, configPath string) claudeRoute {
	var sources []settingsSource
	managed := isOn(os.Getenv("CLAUDE_CODE_PROVIDER_MANAGED_BY_HOST"))
	if !managed {
		sources = append(sources, settingsSource{claudeManagedSettingsPath(), true})
	}
	if repoRoot != "" {
		sources = append(sources, settingsSource{filepath.Join(repoRoot, ".claude", "settings.local.json"), false})
		if project := filepath.Join(repoRoot, ".claude", "settings.json"); project != filepath.Clean(configPath) {
			sources = append(sources, settingsSource{project, false})
		}
	}
	sources = append(sources, settingsSource{configPath, true})
	var r claudeRoute
	helperDecided := false
	for _, src := range sources {
		settings, status := readSettings(src)
		if status != hookrun.StatusPresent && status != "missing" {
			r.unreadable = true
			continue
		}
		var env map[string]json.RawMessage
		if raw, ok := settings["env"]; ok && json.Unmarshal(raw, &env) != nil {
			r.unreadable = true
		} else if !managed && env != nil {
			r.envs = append(r.envs, env)
		}
		if raw, ok := settings["apiKeyHelper"]; ok && !helperDecided {
			helperDecided = true
			var command string
			if json.Unmarshal(raw, &command) != nil {
				r.unreadable = true
			}
			r.helper = strings.TrimSpace(command) != ""
		}
	}
	return r
}

func readSettings(src settingsSource) (map[string]json.RawMessage, string) {
	if !src.trusted {
		return hookrun.ReadEvidenceJSON(src.path)
	}
	resolved, err := filepath.EvalSymlinks(src.path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, "missing"
	}
	if err != nil {
		return nil, "unreadable"
	}
	return hookrun.ReadEvidenceJSON(resolved)
}

var claudeCredentialVars = []string{"ANTHROPIC_API_KEY", "ANTHROPIC_AUTH_TOKEN", "CLAUDE_CODE_OAUTH_TOKEN"}

func (r claudeRoute) lookup(key string) string {
	v := r.configured(key)
	if key == "ANTHROPIC_API_KEY" && slices.Contains(r.rejectedKeys, claudeKeySuffix(v)) {
		return ""
	}
	return v
}

func claudeKeySuffix(key string) string {
	return key[max(0, len(key)-20):]
}

func (r claudeRoute) configured(key string) string {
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
