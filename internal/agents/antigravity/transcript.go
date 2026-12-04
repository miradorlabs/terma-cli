package antigravity

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

const antigravityTranscriptName = "transcript_full.jsonl"

var antigravityCallDir = hookrun.AgentStateDir(Agent{}.Name(), "calls")

const antigravityCallLockWait = 3 * time.Second

func antigravityTrajectoryAppData(in *antigravityHookInput) (string, bool) {
	p := in.TranscriptPath
	if p == "" || !filepath.IsAbs(p) {
		return "", false
	}
	p = filepath.Clean(p)
	conversations := filepath.Dir(p)
	if filepath.Base(p) != in.id()+".db" || filepath.Base(conversations) != "conversations" {
		return "", false
	}
	return filepath.Dir(conversations), true
}

func antigravityTranscript(in *antigravityHookInput) string {
	if appData, ok := antigravityTrajectoryAppData(in); ok {
		return filepath.Join(appData, "brain", in.id(), ".system_generated", "logs", antigravityTranscriptName)
	}
	p := in.TranscriptPath
	if p == "" || !filepath.IsAbs(p) {
		return ""
	}
	p = filepath.Clean(p)
	if filepath.Base(p) == "transcript.jsonl" {
		p = filepath.Join(filepath.Dir(p), antigravityTranscriptName)
	}
	if filepath.Base(p) != antigravityTranscriptName {
		return ""
	}
	logs := filepath.Dir(p)
	generated := filepath.Dir(logs)
	conversation := filepath.Dir(generated)
	if filepath.Base(logs) != "logs" || filepath.Base(generated) != ".system_generated" ||
		filepath.Base(conversation) != in.id() || filepath.Base(filepath.Dir(conversation)) != "brain" {
		return ""
	}
	return p
}

func (c *antigravityConversation) read(ctx context.Context) bool {
	if !c.held {
		return false
	}
	e, r, id := c.e, c.r, c.in.id()
	_, acp := antigravityTrajectoryAppData(c.in)
	own := antigravityTurnID(e, r, id)
	first := antigravityTurnNumber(own)
	if acp && own != "" {
		first = 0
	}
	prompt := int64(-1)
	if !acp && first > 0 {
		prompt = first - 1
	}
	passed := 0
	pass := func(s antigravityStep) bool {
		if s.Type == "PLANNER_RESPONSE" {
			passed++
		}
		return true
	}
	next, err := readAntigravitySteps(ctx, antigravityTranscript(c.in), c.state, prompt, c.refuses, func(s antigravityStep) bool {
		if first < 0 || (*s.StepIndex < first && !s.prompt) {
			return pass(s)
		}
		if antigravityTurnID(e, r, id) != own {
			first = -1
			return pass(s)
		}
		return c.send(s, own)
	})
	if err != nil && !errors.Is(err, os.ErrNotExist) {
		e.Logf("antigravity transcript: %v", err)
	}
	if passed > 0 {
		e.CountLost(r, sendas.LostTurnEnded, passed)
	}
	next.Clock = c.state.Clock
	c.state = next
	return err == nil
}

func (c *antigravityConversation) send(s antigravityStep, turn string) bool {
	e, r, id := c.e, c.r, c.in.id()
	at := antigravityLineTime(s, e.Time())
	switch s.Type {
	case "USER_INPUT":
		ev := antigravityPromptEvent(id, s, turn, c.contentFor().prompts)
		ev.Time = c.stamp(at)
		return e.EmitFor(r, ev)
	case "PLANNER_RESPONSE":
		ev := antigravityCallEvent(id, s, turn)
		ev.Time = c.stamp(at)
		if !e.EmitFor(r, ev) {
			return false
		}
		if s.Content == "" || !c.contentFor().prompts {
			return true
		}
		reply := antigravityReplyEvent(id, s, turn)
		reply.Time = c.stamp(at)
		return e.EmitFor(r, reply)
	case "GENERIC":
		c.call.meet(*s.StepIndex, func() time.Time { return c.stamp(at) })
		if s.subagentResult {
			for _, child := range antigravitySubagents(s.Content) {
				if child == id {
					continue
				}
				link := spool.Event{Name: semconv.TermaSessionStartEvent, SessionID: child, Time: c.stamp(at), Attrs: map[string]any{
					semconv.GenAIMainAgentNameKey: antigravityTool, semconv.TermaSessionParentIDKey: id,
				}}
				if !e.EmitFor(r, link) {
					return false
				}
			}
		}
		if !s.toolResult || s.withheld || s.Content == "" || !c.contentFor().tools {
			return true
		}
		ev := antigravityResultEvent(id, s, turn)
		ev.Time = c.stamp(at)
		return e.EmitFor(r, ev)
	}
	return true
}
