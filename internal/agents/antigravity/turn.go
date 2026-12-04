package antigravity

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

type antigravityTurn struct {
	TurnID string    `json:"turn_id"`
	At     time.Time `json:"at"`
	Where  string    `json:"where"`
}

func antigravityTurnPath(dir, sessionID string) string {
	return filepath.Join(dir, antigravityTurnDir, hookrun.EvidenceID(sessionID)+".json")
}

func antigravityWhere(e hookrun.Env, r *hookrun.Repo) string {
	l := spool.LaneOf(e.Account, e.ServerKey)
	if e.Spool != nil {
		l = e.Spool.Lane()
	}
	lane := "@" + l.Account
	if l.NoPerson {
		lane = "no_person"
	}
	return hookrun.EvidenceID(r.Root + "\x00" + r.Repository.Origin + "\x00" + r.ProjectID + "\x00" + lane)
}

func antigravityTranscriptTurnStep(path string, afterStep, fallback int64) int64 {
	maxStep := int64(-1)
	lastPrompt := int64(-1)
	responded := false
	if path != "" {
		f, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
		if err == nil {
			defer func() { _ = f.Close() }()
			if info, statErr := f.Stat(); statErr == nil && info.Mode().IsRegular() {
				br := bufio.NewReader(f)
				for {
					line, _, err := antigravityLine(br)
					if err != nil {
						break
					}
					if line == nil {
						continue
					}
					var s struct {
						StepIndex *int64 `json:"step_index"`
						Type      string `json:"type"`
					}
					if json.Unmarshal(line, &s) != nil || s.StepIndex == nil || *s.StepIndex < 0 {
						continue
					}
					step := *s.StepIndex
					if step > maxStep {
						maxStep = step
					}
					switch s.Type {
					case "USER_INPUT":
						if step > lastPrompt {
							lastPrompt = step
							responded = false
						}
					case "PLANNER_RESPONSE":
						if lastPrompt >= 0 && step > lastPrompt {
							responded = true
						}
					}
				}
			}
		}
	}
	if lastPrompt > afterStep && !responded {
		return lastPrompt + 1
	}
	if maxStep < 0 && afterStep < 0 && fallback > 0 {
		return fallback
	}
	nextStep := max(maxStep+1, afterStep+1)
	return nextStep + 1
}

func writeAntigravityTurn(e hookrun.Env, r *hookrun.Repo, sessionID, turnID string) ([]byte, bool) {
	path := antigravityTurnPath(e.StateDir, sessionID)
	if r == nil || !hookrun.ShortLabel(turnID) {
		_ = os.Remove(path)
		return nil, false
	}
	turn := antigravityTurn{TurnID: turnID, At: e.Time(), Where: antigravityWhere(e, r)}
	b, err := json.Marshal(turn)
	if err != nil {
		_ = os.Remove(path)
		return nil, false
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.Logf("antigravity turn: %v", err)
		_ = os.Remove(path)
		return nil, false
	}
	_, statErr := os.Stat(path)
	if err := hookrun.WriteState(path, b); err != nil {
		e.Logf("antigravity turn: %v", err)
		_ = os.Remove(path)
		return nil, false
	}
	if os.IsNotExist(statErr) {
		hookrun.PruneState(dir, e.Time().Add(-spool.MaxAge))
	}
	return b, true
}

func beginAntigravityTurn(e hookrun.Env, r *hookrun.Repo, in *antigravityHookInput) string {
	return beginAntigravityTurnAfter(e, r, in, -1)
}

func beginAntigravityTurnAfter(e hookrun.Env, r *hookrun.Repo, in *antigravityHookInput, afterStep int64) string {
	path := antigravityTurnPath(e.StateDir, in.id())
	if r == nil {
		_ = os.Remove(path)
		return ""
	}
	var turnID string
	if _, acp := antigravityTrajectoryAppData(in); acp {
		fallback := int64(0)
		if inv, _, ok := hookrun.JSONNumber(in.InvocationNum, true); ok && inv > 0 {
			fallback = int64(inv)
		}
		turnID = "turn-" + strconv.FormatInt(antigravityTranscriptTurnStep(antigravityTranscript(in), afterStep, fallback), 10)
	} else {
		steps, _, ok := hookrun.JSONNumber(in.InitialNumSteps, true)
		if !ok {
			_ = os.Remove(path)
			return ""
		}
		turnID = "turn-" + strconv.FormatUint(uint64(steps), 10)
	}
	if _, ok := writeAntigravityTurn(e, r, in.id(), turnID); !ok {
		return ""
	}
	return turnID
}

func setAntigravityTurnID(e hookrun.Env, r *hookrun.Repo, sessionID, turnID string) ([]byte, bool) {
	return writeAntigravityTurn(e, r, sessionID, turnID)
}

func endAntigravityTurn(e hookrun.Env, sessionID string) {
	if err := os.Remove(antigravityTurnPath(e.StateDir, sessionID)); err != nil && !os.IsNotExist(err) {
		e.Logf("antigravity turn: %v", err)
	}
}

func endAntigravityTurnInEnvironment(e hookrun.Env) {
	if id := os.Getenv(antigravityConversationEnv); session.ValidID(id) {
		endAntigravityTurn(e, id)
	}
}

func antigravityTurnBegun(e hookrun.Env, sessionID string) []byte {
	b, _ := os.ReadFile(antigravityTurnPath(e.StateDir, sessionID))
	return b
}

func endAntigravityTurnBegun(e hookrun.Env, sessionID string, begun []byte) {
	if begun != nil && bytes.Equal(antigravityTurnBegun(e, sessionID), begun) {
		endAntigravityTurn(e, sessionID)
	}
}

func endAntigravityTurnUnlessBegunAt(e hookrun.Env, sessionID string, steps int64) {
	b := antigravityTurnBegun(e, sessionID)
	if b == nil {
		return
	}
	var turn antigravityTurn
	if json.Unmarshal(b, &turn) != nil || antigravityTurnNumber(turn.TurnID) != steps {
		endAntigravityTurn(e, sessionID)
	}
}

func antigravityTurnID(e hookrun.Env, r *hookrun.Repo, sessionID string) string {
	if r == nil {
		return ""
	}
	b, err := os.ReadFile(antigravityTurnPath(e.StateDir, sessionID))
	if err != nil || len(b) > 4<<10 {
		return ""
	}
	var turn antigravityTurn
	if json.Unmarshal(b, &turn) != nil || !hookrun.ShortLabel(turn.TurnID) || turn.Where != antigravityWhere(e, r) {
		return ""
	}
	return turn.TurnID
}

func antigravityTurnNumber(turn string) int64 {
	n, err := strconv.ParseInt(strings.TrimPrefix(turn, "turn-"), 10, 64)
	if err != nil || !strings.HasPrefix(turn, "turn-") {
		return -1
	}
	return n
}
