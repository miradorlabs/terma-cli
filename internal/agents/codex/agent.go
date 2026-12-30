package codex

import (
	"context"
	"path/filepath"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const (
	name        = "codex"
	displayName = "Codex"
)

type Agent struct {
	ConfigDir string
}

func (Agent) Name() string { return name }

func (Agent) DisplayName() string { return displayName }

func (Agent) Installed(ctx context.Context) bool { return exporter{}.Detect(ctx).Found }

func (Agent) Events() map[string]agents.Handler {
	return map[string]agents.Handler{
		"codex-notify":             notifyHook,
		"codex-session-start":      sessionStart,
		"codex-user-prompt-submit": userPromptSubmit,
		"codex-permission-request": permissionRequest,
		"codex-session-end":        sessionEnd,
		"codex-pre-tool-use":       preToolUse,
		"codex-post-tool-use":      postToolUse,
		"codex-stop":               stop,
		"codex-subagent-start":     subagentStart,
		"codex-subagent-stop":      subagentStop,
	}
}

func (Agent) FlushAfter() []string {
	return []string{"codex-notify", "codex-session-end", "codex-stop"}
}

func (Agent) UserHooksPath() (string, error) { return userHooksPath() }
func (Agent) PlanUserHooks(dir string, command func(string) string, install bool) (hookmgr.Plan, error) {
	return planUserHooks(dir, command, install)
}
func (Agent) ManagedHookFiles(root string) []string {
	return []string{filepath.Join(root, "etc", "codex", "requirements.toml")}
}

func (Agent) ManagedConfig(command func(string) string) (string, []byte, error) {
	return "codex-requirements.toml", []byte(managedRequirements(command)), nil
}

func (Agent) ManagedDeploy() string {
	return "`/etc/codex/requirements.toml` (append to one you already deploy), or\n  the same table in your MDM profile for `com.openai.codex`."
}

func (a Agent) SyncHookTrust(hooksFile string, command func(event string) string, mode agents.HookTrustMode) (agents.TrustSync, error) {
	configPath, err := (exporter{}).ConfigPath()
	if err != nil {
		return agents.TrustSync{}, err
	}
	done, err := syncHookTrust(a.ConfigDir, configPath, hooksFile, command, mode)
	return agents.TrustSync{Approved: done.Approved, Withdrawn: done.Withdrawn}, err
}

func (a Agent) Harness() harness.Harness { return exporter{dir: a.ConfigDir} }

func (Agent) WhenHooksOff() map[string]agents.Handler {
	return map[string]agents.Handler{"codex-notify": func(ctx context.Context, env hookrun.Env) error {
		if len(env.Args) == 0 {
			return nil
		}
		ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
		defer cancel()
		return runPreviousNotify(ctx, env.ConfigDir, env.Args[0])
	}}
}

func (Agent) ContentConsented(c hookrun.Consent) bool { return repliesConsented(c) }

func (Agent) Coverage() (attribution, telemetry agents.CapabilitySupport) {
	return agents.CapabilitySupport{Level: agents.SupportFull},
		agents.CapabilitySupport{Level: agents.SupportFull, Note: "export is machine-wide; it cannot be scoped to a repository"}
}

func (Agent) UserHooksTrustStep() string {
	return "Approve Terma's hooks in Codex: run `/hooks` (in the desktop app: Settings → Hooks → Review). Until then Codex runs none of the new or changed ones, and records nothing for them. One that is missing comes back with `terma setup`."
}

func (Agent) UserHooksTrusted() (present, trusted bool, err error) {
	entries, trust, err := userHookApprovals(termaEntriesIn)
	if err != nil || len(entries) == 0 {
		return len(entries) > 0, false, err
	}
	found := map[string]bool{}
	for _, e := range entries {
		if trust.DisabledKeys[e.Key()] || trust.TrustedHashes[e.Key()] != e.Hash {
			return true, false, nil
		}
		found[e.Event] = true
	}
	for _, h := range codexHooks {
		if !found[h.Event] {
			return true, false, nil
		}
	}
	return true, true, nil
}

func (Agent) UserHooksAwaitApproval(command func(event string) string) (bool, error) {
	entries, trust, err := userHookApprovals(func(path string) ([]Entry, error) { return ownEntries(path, command) })
	if err != nil {
		return false, err
	}
	return slices.ContainsFunc(entries, func(e Entry) bool {
		return !trust.DisabledKeys[e.Key()] && trust.TrustedHashes[e.Key()] != e.Hash
	}), nil
}

func userHookApprovals(entriesIn func(path string) ([]Entry, error)) ([]Entry, hookTrust, error) {
	path, err := userHooksPath()
	if err != nil {
		return nil, hookTrust{}, err
	}
	entries, err := entriesIn(path)
	if err != nil || len(entries) == 0 {
		return nil, hookTrust{}, err
	}
	keyed, err := approvalPath(path)
	if err != nil {
		return entries, hookTrust{}, err
	}
	trust, err := (exporter{}).hookTrustFor(keyed)
	return entries, trust, err
}

func (a Agent) RemoveNotifier() (bool, error) { return exporter{dir: a.ConfigDir}.RemoveNotifier() }

var (
	_ agents.Notifier       = Agent{}
	_ agents.StateKeeper    = Agent{}
	_ agents.UserHooksTrust = Agent{}
	_ agents.Covered        = Agent{}
	_ agents.ContentConsent = Agent{}
	_ agents.OffSwitched    = Agent{}
	_ agents.Exporting      = Agent{}
	_ agents.Agent          = Agent{}
	_ agents.HookTrusting   = Agent{}
	_ agents.UserHooks      = Agent{}
	_ agents.ManagedHooks   = Agent{}
	_ agents.Surfaced       = Agent{}
)

func userHooksPath() (string, error) {
	path, err := (exporter{}).ConfigPath()
	return filepath.Join(filepath.Dir(path), "hooks.json"), err
}

func (Agent) StateDirs() []string {
	return []string{codexFundingCursorDir, codexReplyCursorDir, codexDesktopCursorDir, codexTitleStateDir, codexExpectedDir}
}
