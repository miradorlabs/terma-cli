package claude

import (
	"bufio"
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const claudeInferenceGeoUnknown = "not_available"

var claudeCallResponseStateDir = hookrun.AgentStateDir(name, "call-responses")

type claudeCallResponse struct {
	RequestID      string
	ThinkingTokens *int64
	Model          string
	StopReason     string
	ServiceTier    string
	InferenceGeo   string
	Time           time.Time
}

type claudeAssistantRecord struct {
	Type      string    `json:"type"`
	RequestID string    `json:"requestId"`
	Timestamp time.Time `json:"timestamp"`
	Message   struct {
		Model      string `json:"model"`
		StopReason string `json:"stop_reason"`
		Usage      struct {
			ServiceTier         string `json:"service_tier"`
			InferenceGeo        string `json:"inference_geo"`
			OutputTokensDetails *struct {
				ThinkingTokens *int64 `json:"thinking_tokens"`
			} `json:"output_tokens_details"`
		} `json:"usage"`
	} `json:"message"`
}

type callResponseState struct {
	Offset int64 `json:"offset"`
}

func captureClaudeCallResponses(e hookrun.Env, r *hookrun.Repo, sessionID, transcript string) {
	if transcript == "" || e.Spool == nil || !session.ValidID(sessionID) || !titleConsented(e.Consent(r)) {
		return
	}
	dir := filepath.Join(e.StateDir, claudeCallResponseStateDir)
	if os.MkdirAll(dir, 0o700) != nil {
		return
	}
	path := filepath.Join(dir, hookrun.EvidenceID(transcript)+".json")
	unlock, err := hookrun.LockEvidence(path + ".lock")
	if err != nil {
		return
	}
	defer unlock()
	var last callResponseState
	b, readErr := os.ReadFile(path)
	if readErr == nil && json.Unmarshal(b, &last) != nil {
		last = callResponseState{}
	}
	calls, offset, err := readCallResponses(transcript, last.Offset)
	if err != nil {
		e.Logf("call responses: %v", err)
		return
	}
	backend := ""
	if len(calls) > 0 {
		backend = servingBackend(r.Root)
	}
	for _, c := range calls {
		attrs := map[string]any{
			semconv.GenAIMainAgentNameKey:         claudeTool,
			semconv.TermaEvidenceSourceKey:        sourceClaudeTranscript,
			semconv.GenAIResponseFinishReasonsKey: []string{c.StopReason},
		}
		hookrun.BoundedAttr(attrs, semconv.TermaModelCallIDKey, c.RequestID)
		if attrs[semconv.TermaModelCallIDKey] == nil {
			continue
		}
		if c.ThinkingTokens != nil {
			attrs[semconv.GenAIUsageReasoningOutputTokensKey] = *c.ThinkingTokens
		}
		hookrun.BoundedAttr(attrs, semconv.GenAIResponseModelKey, c.Model)
		hookrun.BoundedAttr(attrs, semconv.TermaResponseServiceTierKey, c.ServiceTier)
		hookrun.BoundedAttr(attrs, semconv.TermaResponseInferenceGeoKey, c.InferenceGeo)
		hookrun.BoundedAttr(attrs, semconv.TermaServingBackendKey, backend)
		if !e.EmitFor(r, spool.Event{Time: c.Time, Name: semconv.TermaModelCallResponseEvent, SessionID: sessionID, Attrs: attrs}) {
			return
		}
	}
	if b, err := json.Marshal(callResponseState{Offset: offset}); err == nil {
		if err := hookrun.WriteState(path, b); err != nil {
			e.Logf("call response state: %v", err)
		}
	}
	if os.IsNotExist(readErr) {
		hookrun.PruneState(dir, e.Time().Add(-spool.MaxAge))
	}
}

func readCallResponses(path string, offset int64) ([]claudeCallResponse, int64, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, offset, nil
	}
	if err != nil {
		return nil, offset, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, offset, err
	}
	if offset > info.Size() {
		offset = 0
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return nil, offset, err
	}
	var calls []claudeCallResponse
	index := map[string]int{}
	br := bufio.NewReader(f)
	for {
		line, err := br.ReadBytes('\n')
		if err != nil {
			if errors.Is(err, io.EOF) {
				return calls, offset, nil
			}
			return calls, offset, err
		}
		offset += int64(len(line))
		if !bytes.Contains(line, []byte("stop_reason")) {
			continue
		}
		var rec claudeAssistantRecord
		if json.Unmarshal(line, &rec) != nil || rec.Type != "assistant" || rec.RequestID == "" || rec.Message.Model == "<synthetic>" || rec.Message.StopReason == "" {
			continue
		}
		i, seen := index[rec.RequestID]
		if !seen {
			i = len(calls)
			index[rec.RequestID] = i
			calls = append(calls, claudeCallResponse{RequestID: rec.RequestID, Time: rec.Timestamp})
		}
		c, u := &calls[i], rec.Message.Usage
		c.StopReason = rec.Message.StopReason
		c.Model = cmp.Or(rec.Message.Model, c.Model)
		c.ServiceTier = cmp.Or(u.ServiceTier, c.ServiceTier)
		if u.InferenceGeo != claudeInferenceGeoUnknown {
			c.InferenceGeo = cmp.Or(u.InferenceGeo, c.InferenceGeo)
		}
		if d := u.OutputTokensDetails; d != nil && d.ThinkingTokens != nil && *d.ThinkingTokens >= 0 {
			c.ThinkingTokens = d.ThinkingTokens
		}
	}
}
