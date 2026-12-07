package claude

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type statusLineContextState struct {
	EmittedAt           time.Time `json:"emitted_at"`
	Stream              string    `json:"stream,omitempty"`
	Sequence            uint64    `json:"sequence,omitempty"`
	Model               string    `json:"model,omitempty"`
	WindowSize          int64     `json:"window_size,omitempty"`
	CompactionThreshold int64     `json:"compaction_threshold,omitempty"`
	Tokens              int64     `json:"tokens,omitempty"`
	UsedPercent         float64   `json:"used_percent,omitempty"`
	HasUsedPercent      bool      `json:"has_used_percent,omitempty"`
	HasTokens           bool      `json:"has_tokens,omitempty"`
}

func captureContextObservation(e hookrun.Env, p *statusLinePayload) bool {
	if e.Spool == nil {
		return false
	}
	var windowSize, threshold, tokens int64
	var hasTokens, hasPct bool
	var usedPct float64
	if p.ContextWindow.ContextWindowSize != nil && *p.ContextWindow.ContextWindowSize > 0 {
		windowSize = *p.ContextWindow.ContextWindowSize
	}
	if p.ContextWindow.CompactionThreshold != nil && *p.ContextWindow.CompactionThreshold > 0 {
		threshold = *p.ContextWindow.CompactionThreshold
	}
	if u := p.ContextWindow.CurrentUsage; u != nil {
		hasTokens = true
		if u.InputTokens != nil && *u.InputTokens > 0 {
			tokens += *u.InputTokens
		}
		if u.CacheCreationInputTokens != nil && *u.CacheCreationInputTokens > 0 {
			tokens += *u.CacheCreationInputTokens
		}
		if u.CacheReadInputTokens != nil && *u.CacheReadInputTokens > 0 {
			tokens += *u.CacheReadInputTokens
		}
	}
	if windowSize == 0 && threshold == 0 && !hasTokens {
		return false
	}
	if p.ContextWindow.UsedPercentage != nil && *p.ContextWindow.UsedPercentage >= 0 {
		usedPct = *p.ContextWindow.UsedPercentage
		hasPct = true
	}
	if windowSize == 0 {
		windowSize = contexttelemetry.ClaudeContextWindow(p.Model.ID)
	}
	e.Cwd = cmp.Or(p.Cwd, e.Cwd)
	r, err := e.Repo(context.Background())
	if err != nil {
		return false
	}
	now := e.Time()
	statePath := contextStatePath(e.StateDir, p.SessionID)
	if os.MkdirAll(filepath.Dir(statePath), 0o700) != nil {
		return false
	}
	unlock, err := hookrun.LockEvidence(statePath + ".lock")
	if err != nil {
		return false
	}
	defer unlock()
	prev := readContextState(statePath)
	next := statusLineContextState{
		EmittedAt:           now,
		Sequence:            1,
		Model:               p.Model.ID,
		WindowSize:          windowSize,
		CompactionThreshold: threshold,
		Tokens:              tokens,
		UsedPercent:         usedPct,
		HasUsedPercent:      hasPct,
		HasTokens:           hasTokens,
	}
	if prev != nil {
		if !contextStateChanged(*prev, next) {
			return false
		}
		next.Stream = prev.Stream
		next.Sequence = prev.Sequence + 1
	}
	if next.Stream == "" {
		next.Stream = rand.Text()
	}
	attrs := map[string]any{
		semconv.GenAIMainAgentNameKey:       claudeTool,
		semconv.TermaEvidenceSourceKey:      sourceClaudeStatusline,
		semconv.TermaHookEventKey:           "statusline",
		semconv.TermaObservationStreamKey:   next.Stream,
		semconv.TermaObservationSequenceKey: next.Sequence,
		semconv.TermaObservationIDKey:       hookrun.EvidenceID(p.SessionID + "\x00context\x00" + next.Stream + "\x00" + strconv.FormatUint(next.Sequence, 10)),
	}
	if p.Model.ID != "" {
		attrs[semconv.GenAIRequestModelKey] = p.Model.ID
	}
	contexttelemetry.ApplyContextWindowMap(attrs, windowSize, threshold)
	if hasTokens {
		attrs[semconv.TermaContextTokensKey] = tokens
	}
	if hasPct {
		attrs[semconv.TermaContextUsedPercentKey] = usedPct
	}
	if r.ProjectID != "" {
		attrs[hookrun.AttrProjectID] = r.ProjectID
	}
	ev := spool.Event{Time: now, Name: semconv.TermaSessionObservationEvent, SessionID: p.SessionID, Repository: r.Repository, Attrs: attrs}
	if err := e.Spool.Append(e.Routed(r, ev)); err != nil {
		e.Logf("context observation append: %v", err)
		return false
	}
	if data, err := json.Marshal(next); err == nil {
		fresh := false
		if _, err := os.Stat(statePath); err != nil {
			fresh = true
		}
		_ = hookrun.WriteState(statePath, data)
		if fresh {
			hookrun.PruneState(filepath.Dir(statePath), now.Add(-hookrun.SnapshotStateRetention))
		}
	}
	return true
}

func contextStateChanged(a, b statusLineContextState) bool {
	return a.Model != b.Model || a.WindowSize != b.WindowSize || a.CompactionThreshold != b.CompactionThreshold ||
		a.Tokens != b.Tokens || a.HasTokens != b.HasTokens || a.UsedPercent != b.UsedPercent || a.HasUsedPercent != b.HasUsedPercent
}

func contextStatePath(dir, sessionID string) string {
	sum := sha256.Sum256([]byte("ctx:" + sessionID))
	return filepath.Join(dir, statusLineStateDir, hex.EncodeToString(sum[:])[:16]+".json")
}

func readContextState(path string) *statusLineContextState {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var s statusLineContextState
	if json.Unmarshal(data, &s) != nil {
		return nil
	}
	return &s
}
