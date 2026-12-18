package claude

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

var claudeAccountStateDir = hookrun.AgentStateDir(name, "accounts")

const claudeLoginCommand = "<command-name>/login</command-name>"

type pinPolicy uint8

const (
	pinKeep pinPolicy = iota
	pinReplace
	pinFollow
)

type pinAction uint8

const (
	pinReturn pinAction = iota
	pinTouchAndReturn
	pinDefer
	pinDeferStale
	pinWrite
	pinRemove
)

type pinStatus uint8

const (
	pinDeferred pinStatus = iota
	pinResolved
	pinPending
)

func captureClaudeAccount(e hookrun.Env, r *hookrun.Repo, in *claudeHookInput) {
	policy := pinKeep
	if in.Source == "startup" || in.Source == "resume" {
		policy = pinReplace
	}
	f, _ := sessionFunding(e, r.Root, in.SessionID, in.TranscriptPath, policy)
	e.CaptureFunding(r, in.SessionID, claudeTool, semconv.TermaSessionAccountEvent, f.FundingEvidence)
}

type accountPin struct {
	Status string         `json:"status"`
	Attrs  map[string]any `json:"attrs"`
	At     time.Time      `json:"at"`
}

const (
	accountPinLockWait   = 100 * time.Millisecond
	accountPinLockPoll   = 5 * time.Millisecond
	accountPinSkewWindow = time.Minute
)

func canFollowPin(policy pinPolicy, f claudeFunding) bool {
	return policy == pinFollow && f.oauthEffective && f.Attrs[semconv.TermaAccountIDKey] != nil
}

func isTransientFundingStatus(status string) bool {
	return status == "unreadable" || status == "malformed"
}

func readAccountPin(path string) (pin accountPin, ok, absent bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return accountPin{}, false, errors.Is(err, fs.ErrNotExist)
	}
	if json.Unmarshal(b, &pin) != nil || pin.Attrs[semconv.TermaAccountIDKey] == nil {
		return accountPin{}, false, false
	}
	return pin, true, false
}

func touchAccountPin(path string, now time.Time) {
	if info, err := os.Stat(path); err == nil && now.Sub(info.ModTime()) > time.Hour {
		_ = os.Chtimes(path, now, now)
	}
}

func decideAccountPin(f claudeFunding, pin accountPin, hasPin, absent bool, sessionID, transcript string, now time.Time, policy pinPolicy) (claudeFunding, pinAction) {
	if policy != pinReplace && hasPin {
		if policy == pinFollow && f.oauthEffective && isTransientFundingStatus(f.Status) {
			return f, pinDefer
		}
		if sameAccount(pin.Attrs, f.Attrs) {
			if now.Sub(pin.At) < time.Minute {
				return f, pinReturn
			}
		} else if !canFollowPin(policy, f) {
			if !loggedInSince(transcript, sessionID, pin.At) {
				f.Status, f.Attrs = pin.Status, pin.Attrs
				return f, pinTouchAndReturn
			}
		} else if pin.At.After(now) && pin.At.Sub(now) <= accountPinSkewWindow && !loggedInSince(transcript, sessionID, pin.At) {
			return f, pinDeferStale
		}
	}
	if f.Attrs[semconv.TermaAccountIDKey] == nil {
		if policy == pinReplace && !absent {
			return f, pinRemove
		}
		return f, pinReturn
	}
	return f, pinWrite
}

func runReadPinAction(e hookrun.Env, path string, f claudeFunding, hasPin bool, now time.Time, policy pinPolicy, action pinAction) (bool, pinStatus) {
	switch action {
	case pinReturn:
		if policy == pinFollow && hasPin && !f.oauthEffective {
			return true, pinPending
		}
		return true, pinResolved
	case pinTouchAndReturn:
		touchAccountPin(path, now)
		if policy == pinFollow {
			return true, pinPending
		}
		return true, pinResolved
	case pinDefer:
		e.Logf("claude account: deferring pin follow (status=%s)", f.Status)
		return true, pinDeferred
	case pinDeferStale:
		e.Logf("claude account: deferring pin follow (stale clock)")
		return true, pinDeferred
	default:
		return false, pinDeferred
	}
}

func lockAccountPin(path string, wait bool) (func(), error) {
	lockPath := path + ".lock"
	if !wait {
		return hookrun.LockEvidence(lockPath)
	}
	deadline := time.Now().Add(accountPinLockWait)
	for {
		unlock, err := hookrun.LockEvidence(lockPath)
		if err == nil || !flock.IsBusy(err) || !time.Now().Before(deadline) {
			return unlock, err
		}
		time.Sleep(accountPinLockPoll)
	}
}

func sessionFunding(e hookrun.Env, root, sessionID, transcript string, policy pinPolicy) (claudeFunding, pinStatus) {
	dir := filepath.Join(e.StateDir, claudeAccountStateDir)
	path := filepath.Join(dir, hookrun.EvidenceID(sessionID)+".json")
	now := e.Time()
	f := readFunding(root)
	pin, hasPin, absent := readAccountPin(path)
	resolved, action := decideAccountPin(f, pin, hasPin, absent, sessionID, transcript, now, policy)
	if done, status := runReadPinAction(e, path, f, hasPin, now, policy, action); done {
		return resolved, status
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.Logf("claude account: %v", err)
		return resolved, pinDeferred
	}
	unlock, err := lockAccountPin(path, policy == pinFollow)
	if err != nil {
		if policy == pinFollow || !flock.IsBusy(err) {
			e.Logf("claude account lock: %v", err)
		}
		return resolved, pinDeferred
	}
	defer unlock()
	now = e.Time()
	f = readFunding(root)
	pin, hasPin, absent = readAccountPin(path)
	resolved, action = decideAccountPin(f, pin, hasPin, absent, sessionID, transcript, now, policy)
	if done, status := runReadPinAction(e, path, f, hasPin, now, policy, action); done {
		return resolved, status
	}
	if action == pinRemove {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			e.Logf("claude account: %v", err)
			return resolved, pinDeferred
		}
		return resolved, pinResolved
	}
	stored := maps.Clone(resolved.Attrs)
	delete(stored, semconv.UserEmailKey)
	b, err := json.Marshal(accountPin{Status: resolved.Status, Attrs: stored, At: now})
	if err != nil {
		e.Logf("claude account: %v", err)
		return resolved, pinDeferred
	}
	if err := hookrun.WriteState(path, b); err != nil {
		e.Logf("claude account: %v", err)
		return resolved, pinDeferred
	}
	if absent {
		hookrun.PruneState(dir, now.Add(-spool.MaxAge))
	}
	if policy == pinFollow && !resolved.oauthEffective {
		return resolved, pinPending
	}
	return resolved, pinResolved
}

func sameAccount(a, b map[string]any) bool {
	return a[semconv.TermaAccountIDKey] == b[semconv.TermaAccountIDKey] &&
		a[semconv.TermaAccountOrganizationIDKey] == b[semconv.TermaAccountOrganizationIDKey]
}

func loggedInSince(transcript, sessionID string, since time.Time) bool {
	if transcript == "" {
		return false
	}
	buf, err := readTranscriptTail(transcript)
	if err != nil {
		return false
	}
	for line := range bytes.Lines(buf) {
		if !bytes.Contains(line, []byte(claudeLoginCommand)) {
			continue
		}
		var rec struct {
			Type      string    `json:"type"`
			SessionID string    `json:"sessionId"`
			Timestamp time.Time `json:"timestamp"`
			Message   struct {
				Content string `json:"content"`
			} `json:"message"`
		}
		if json.Unmarshal(line, &rec) == nil && rec.Type == "user" && rec.SessionID == sessionID &&
			strings.HasPrefix(rec.Message.Content, claudeLoginCommand) && rec.Timestamp.After(since) {
			return true
		}
	}
	return false
}

var claudeLimitStateDir = hookrun.AgentStateDir(name, "limits")

func stopFailure(ctx context.Context, env hookrun.Env) error {
	in, err := readClaudeInput(env.Stdin)
	if err != nil || !session.ValidID(in.SessionID) {
		return nil
	}
	env.Cwd = cmp.Or(in.Cwd, env.Cwd)
	r, err := env.Repo(ctx)
	if err != nil {
		return nil
	}
	if spoolLimit(env, r, in, in.Error, sourceClaudeStopFailure) {
		markLimit(env, in.SessionID)
	}
	captureClaudeCallResponses(env, r, in.SessionID, in.TranscriptPath)
	return nil
}

func limitFromTranscript(env hookrun.Env, r *hookrun.Repo, in *claudeHookInput) {
	at, kind, ok := lastAPIError(in.TranscriptPath, in.SessionID)
	if !ok || env.Time().Sub(at) > spool.MaxAge {
		return
	}
	path := limitMarker(env, in.SessionID)
	if os.MkdirAll(filepath.Dir(path), 0o700) != nil {
		return
	}
	unlock, err := hookrun.LockEvidence(path + ".lock")
	if err != nil {
		return
	}
	defer unlock()
	var reported time.Time
	if b, err := os.ReadFile(path); err == nil && json.Unmarshal(b, &reported) == nil && !reported.Before(at) {
		return
	}
	if spoolLimit(env, r, in, kind, sourceClaudeTranscript) {
		markLimit(env, in.SessionID)
	}
}

func spoolLimit(env hookrun.Env, r *hookrun.Repo, in *claudeHookInput, kind, source string) bool {
	funding, _ := sessionFunding(env, r.Root, in.SessionID, in.TranscriptPath, pinKeep)
	accountID, owned := funding.accountID()
	env.CaptureFunding(r, in.SessionID, claudeTool, semconv.TermaSessionAccountEvent, funding.FundingEvidence)
	switch kind {
	case "rate_limit", "overloaded", "authentication_failed", "oauth_org_not_allowed", "account_on_hold", "billing_error", "invalid_request", "model_not_found", "server_error", "max_output_tokens", "cloud_credential_error":
	case "":
		return true
	default:
		kind = semconv.ErrorTypeOther
	}
	attrs := map[string]any{
		semconv.GenAIMainAgentNameKey: claudeTool, semconv.ErrorTypeKey: kind, semconv.TermaEvidenceSourceKey: source,
	}
	if owned {
		attrs[semconv.TermaAccountIDKey] = accountID
	}
	return env.EmitFor(r, spool.Event{Name: semconv.TermaSessionLimitEvent, SessionID: in.SessionID, Attrs: attrs})
}

func limitMarker(env hookrun.Env, sessionID string) string {
	return filepath.Join(env.StateDir, claudeLimitStateDir, hookrun.EvidenceID(sessionID)+".json")
}

func markLimit(env hookrun.Env, sessionID string) {
	path := limitMarker(env, sessionID)
	b, err := json.Marshal(env.Time())
	if err == nil {
		err = os.MkdirAll(filepath.Dir(path), 0o700)
	}
	if err == nil {
		err = hookrun.WriteState(path, b)
	}
	if err != nil {
		env.Logf("claude limit: %v", err)
	}
}

func lastAPIError(transcript, sessionID string) (time.Time, string, bool) {
	if transcript == "" {
		return time.Time{}, "", false
	}
	buf, err := readTranscriptTail(transcript)
	if err != nil {
		return time.Time{}, "", false
	}
	var at time.Time
	var kind string
	for line := range bytes.Lines(buf) {
		if !bytes.Contains(line, []byte(`"isApiErrorMessage":true`)) {
			continue
		}
		var rec struct {
			SessionID  string    `json:"sessionId"`
			Timestamp  time.Time `json:"timestamp"`
			IsAPIError bool      `json:"isApiErrorMessage"`
			Error      string    `json:"error"`
		}
		if json.Unmarshal(line, &rec) == nil && rec.IsAPIError && rec.SessionID == sessionID {
			at, kind = rec.Timestamp, rec.Error
		}
	}
	return at, kind, !at.IsZero()
}

func (f claudeFunding) oauthAccount() (accountID, orgID string, ok bool) {
	if accountID, ok = f.accountID(); !ok {
		return "", "", false
	}
	orgID, _ = f.Attrs[semconv.TermaAccountOrganizationIDKey].(string)
	return accountID, orgID, true
}

func (f claudeFunding) accountID() (string, bool) {
	if !f.oauthEffective {
		return "", false
	}
	id, ok := f.Attrs[semconv.TermaAccountIDKey].(string)
	if !ok || id == "" {
		return "", false
	}
	return id, true
}
