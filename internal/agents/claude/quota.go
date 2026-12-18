package claude

import (
	"cmp"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

var quotaWindows = []struct{ name, used, resets string }{
	{"five_hour", semconv.TermaRateLimitFiveHourUsedPercentKey, semconv.TermaRateLimitFiveHourResetsAtKey},
	{"seven_day", semconv.TermaRateLimitSevenDayUsedPercentKey, semconv.TermaRateLimitSevenDayResetsAtKey},
	{"spend_limit", semconv.TermaRateLimitSpendLimitUsedPercentKey, semconv.TermaRateLimitSpendLimitResetsAtKey},
}

type quotaState struct {
	Stream     string             `json:"stream,omitempty"`
	Sequence   uint64             `json:"sequence,omitempty"`
	ProjectID  string             `json:"project_id,omitempty"`
	EmittedAt  time.Time          `json:"emitted_at"`
	Quota      map[string]float64 `json:"quota"`
	Model      string             `json:"model"`
	Resets     map[string]int64   `json:"resets"`
	LastQuota  map[string]float64 `json:"last_quota,omitempty"`
	LastResets map[string]int64   `json:"last_resets,omitempty"`
	AccountID  string             `json:"account_id,omitempty"`
	OrgID      string             `json:"organization_id,omitempty"`
}

func (s quotaState) baseline() (map[string]float64, map[string]int64) {
	if len(s.Quota) > 0 {
		return s.Quota, s.Resets
	}
	return s.LastQuota, s.LastResets
}

func captureQuota(e hookrun.Env, p *statusLinePayload) bool {
	if e.Spool == nil {
		return false
	}
	e.Cwd = cmp.Or(p.Cwd, e.Cwd)
	r, err := e.Repo(context.Background())
	if err != nil {
		e.Logf("quota: %v", err)
		return false
	}
	quota := map[string]float64{}
	resets := map[string]int64{}
	for _, w := range quotaWindows {
		if rl, ok := p.RateLimits[w.name]; ok && rl.UsedPercentage != nil {
			quota[w.name] = *rl.UsedPercentage
			if rl.ResetsAt != nil {
				resets[w.name] = *rl.ResetsAt
			}
		}
	}

	now := e.Time()
	statePath := quotaStatePath(e.StateDir, p.SessionID)
	if os.MkdirAll(filepath.Dir(statePath), 0o700) != nil {
		return false
	}
	unlock, err := hookrun.LockEvidence(statePath + ".lock")
	if err != nil {
		e.Logf("quota lock: %v", err)
		return false
	}
	defer unlock()
	prev, absent := readQuotaState(statePath)
	if len(quota) == 0 && prev == nil {
		return false
	}
	projectID := r.ProjectID
	policy := pinKeep
	if prev == nil {
		if absent {
			policy = pinFollow
		}
	} else if quotaShiftedBucket(*prev, quota, resets, now) {
		policy = pinFollow
	}
	funding, pinOK := sessionFunding(e, r.Root, p.SessionID, p.TranscriptPath, policy)
	if policy == pinFollow && !pinOK {
		return false
	}
	accountID, orgID, _ := funding.oauthAccount()
	next := quotaState{EmittedAt: now, Quota: quota, Model: p.Model.ID, Resets: resets, ProjectID: r.RouteKey(), AccountID: accountID, OrgID: orgID}
	if len(quota) == 0 && prev != nil {
		next.LastQuota, next.LastResets = prev.baseline()
	}
	if prev != nil && !quotaChanged(*prev, next) && now.Sub(prev.EmittedAt) < hookrun.QuotaHeartbeat {
		return false
	}

	next.Sequence = 1
	if prev != nil {
		next.Stream = prev.Stream
		next.Sequence = prev.Sequence + 1
	}
	if next.Stream == "" {
		next.Stream = rand.Text()
	}
	identity, _ := json.Marshal(next)
	attrs := map[string]any{
		semconv.GenAIMainAgentNameKey: claudeTool, semconv.TermaEvidenceSourceKey: sourceClaudeStatusline,
		semconv.TermaObservationStreamKey: next.Stream, semconv.TermaObservationSequenceKey: next.Sequence,
		semconv.TermaObservationIDKey:  hookrun.EvidenceID(p.SessionID + string(identity)),
		semconv.TermaEvidenceStatusKey: hookrun.StatusPresent,
	}
	if len(quota) == 0 {
		attrs[semconv.TermaEvidenceStatusKey] = hookrun.StatusUnavailable
	}
	if next.AccountID != "" {
		attrs[semconv.TermaAccountIDKey] = next.AccountID
	}
	if next.OrgID != "" {
		attrs[semconv.TermaAccountOrganizationIDKey] = next.OrgID
	}
	if p.Model.ID != "" {
		attrs[semconv.GenAIRequestModelKey] = p.Model.ID
	}
	for _, w := range quotaWindows {
		if pct, ok := quota[w.name]; ok {
			attrs[w.used] = pct
		}
		if at, ok := resets[w.name]; ok {
			attrs[w.resets] = at
		}
	}
	ev := spool.Event{Name: semconv.TermaSessionQuotaEvent, SessionID: p.SessionID, Repository: r.Repository, Attrs: attrs}
	if projectID != "" {
		attrs[hookrun.AttrProjectID] = projectID
	}
	ev.Time = now
	if err := e.Spool.Append(e.Routed(r, ev)); err != nil {
		e.Logf("quota append: %v", err)
		return false
	}
	writeQuotaState(statePath, next)
	return true
}

func quotaChanged(a, b quotaState) bool {
	if a.ProjectID != b.ProjectID || a.AccountID != b.AccountID || a.OrgID != b.OrgID || !maps.Equal(a.Resets, b.Resets) ||
		a.Model != b.Model || len(a.Quota) != len(b.Quota) {
		return true
	}
	for k, v := range b.Quota {
		if pv, ok := a.Quota[k]; !ok || pv != v {
			return true
		}
	}
	return false
}

const (
	quotaResetJitterSeconds uint64 = 2
	fiveHourRolloverSeconds uint64 = 5 * 3600
)

func isWindowAnchored(name string, baseQuota map[string]float64, baseResets map[string]int64, quota map[string]float64, resets map[string]int64) bool {
	prevPct, hadPct := baseQuota[name]
	nextPct, hasPct := quota[name]
	if !hadPct || !hasPct || nextPct < prevPct {
		return false
	}
	prevReset, hadReset := baseResets[name]
	nextReset, hasReset := resets[name]
	return hadReset && hasReset && resetDeltaSeconds(prevReset, nextReset) <= quotaResetJitterSeconds
}

func isFiveHourRollover(name string, baseResets map[string]int64, resets map[string]int64, now time.Time, sevenDayAnchored bool) bool {
	if name != "five_hour" || !sevenDayAnchored {
		return false
	}
	prevReset, hadReset := baseResets[name]
	nextReset, hasReset := resets[name]
	if !hadReset || !hasReset || nextReset <= prevReset {
		return false
	}
	if resetDeltaSeconds(nextReset, prevReset) < fiveHourRolloverSeconds-quotaResetJitterSeconds {
		return false
	}
	nowUnix := now.Unix()
	return nowUnix >= prevReset || resetDeltaSeconds(prevReset, nowUnix) <= quotaResetJitterSeconds
}

func quotaShiftedBucket(prev quotaState, quota map[string]float64, resets map[string]int64, now time.Time) bool {
	if len(quota) == 0 {
		return false
	}
	baseQuota, baseResets := prev.baseline()
	if len(baseQuota) == 0 {
		return false
	}
	sevenDayAnchored := isWindowAnchored("seven_day", baseQuota, baseResets, quota, resets)
	shared := false
	for k, pct := range quota {
		prevPct, hadPct := baseQuota[k]
		if !hadPct {
			continue
		}
		shared = true
		if isFiveHourRollover(k, baseResets, resets, now, sevenDayAnchored) {
			continue
		}
		prevReset, hadReset := baseResets[k]
		nextReset, hasReset := resets[k]
		if hadReset && hasReset && resetDeltaSeconds(prevReset, nextReset) > quotaResetJitterSeconds {
			return true
		}
		if pct < prevPct {
			return true
		}
	}
	return !shared
}

func resetDeltaSeconds(a, b int64) uint64 {
	if a >= b {
		return uint64(a) - uint64(b)
	}
	return uint64(b) - uint64(a)
}

func quotaStatePath(dir, sessionID string) string {
	sum := sha256.Sum256([]byte(sessionID))
	return filepath.Join(dir, statusLineStateDir, hex.EncodeToString(sum[:])[:16]+".json")
}

func readQuotaState(path string) (*quotaState, bool) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, errors.Is(err, fs.ErrNotExist)
	}
	var s quotaState
	if json.Unmarshal(data, &s) != nil {
		return nil, false
	}
	return &s, false
}

func writeQuotaState(path string, s quotaState) {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return
	}
	fresh := false
	if _, err := os.Stat(path); err != nil {
		fresh = true
	}
	data, err := json.Marshal(s)
	if err != nil {
		return
	}
	_ = hookrun.WriteState(path, data)
	if fresh {
		hookrun.PruneState(dir, s.EmittedAt.Add(-spool.MaxAge))
	}
}
