package antigravity

import (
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

func beginAntigravityTurn(e hookrun.Env, r *hookrun.Repo, in *antigravityHookInput) string {
	path := antigravityTurnPath(e.StateDir, in.id())
	numField := in.InitialNumSteps
	if _, acp := antigravityTrajectoryAppData(in); acp {
		numField = in.InvocationNum
	}
	steps, _, ok := hookrun.JSONNumber(numField, true)
	if r == nil || !ok {
		_ = os.Remove(path)
		return ""
	}
	turn := antigravityTurn{TurnID: "turn-" + strconv.FormatUint(uint64(steps), 10), At: e.Time(), Where: antigravityWhere(e, r)}
	b, err := json.Marshal(turn)
	if err != nil {
		_ = os.Remove(path)
		return ""
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		e.Logf("antigravity turn: %v", err)
		_ = os.Remove(path)
		return ""
	}
	_, statErr := os.Stat(path)
	if err := hookrun.WriteState(path, b); err != nil {
		e.Logf("antigravity turn: %v", err)
		_ = os.Remove(path)
		return ""
	}
	if os.IsNotExist(statErr) {
		hookrun.PruneState(dir, e.Time().Add(-spool.MaxAge))
	}
	return turn.TurnID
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
