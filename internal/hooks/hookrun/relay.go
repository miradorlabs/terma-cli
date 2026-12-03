package hookrun

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"sync"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
	"github.com/miradorlabs/terma-cli/internal/relay/claim"
)

type PayloadSession struct {
	ID      string
	AgentID string
	Cwd     string
}

func ReadPayloadSession(payload []byte) (PayloadSession, bool) {
	var in struct {
		SessionID string `json:"session_id"`
		AgentID   string `json:"agent_id"`
		Cwd       string `json:"cwd"`
	}
	if json.Unmarshal(payload, &in) != nil || in.SessionID == "" {
		return PayloadSession{}, false
	}
	return PayloadSession{ID: in.SessionID, AgentID: in.AgentID, Cwd: in.Cwd}, true
}

func ClaimFromPayload(ctx context.Context, env Env, s PayloadSession, tool string) bool {
	if s.ID == "" {
		return false
	}
	if env.Routing != nil {
		_, collected, _ := claimRoutedPlace(ctx, env, s, tool)
		return collected
	}
	id := s.ID
	env.Cwd = cmp.Or(s.Cwd, env.Cwd)
	var c claim.Claim
	switch r, err := env.Repo(ctx); {
	case err == nil && r.ProjectID != "":
		c = r.claim(tool)
	case errors.Is(err, ErrNotAdmitted):
		for _, sid := range []string{id, s.AgentID} {
			if sid != "" {
				notCollected(env, sid, tool)
			}
		}
		return false
	case err != nil && env.Policy.Global() && env.Policy.DefaultProjectID != "":
		c = claim.Claim{ProjectID: env.Policy.DefaultProjectID, Tool: tool, Repo: filepath.Base(env.Cwd)}
	default:
		return false
	}
	if env.lane().Lost != "" {
		return false
	}
	c.PIDs, c.Cwd, c.Account = claimPIDs(), env.workingDir(), env.claimAccount()
	if s.AgentID != "" && s.AgentID != id {
		claim.Write(env.StateDir, s.AgentID, c, env.Time())
	}
	if !claim.Write(env.StateDir, id, c, env.Time()) {
		prev, live := claim.Read(env.StateDir, id, env.Time())
		return live && prev.ProjectID != ""
	}
	return true
}

func (e Env) workingDir() string {
	if e.Cwd == "" {
		return ""
	}
	if resolved, err := filepath.EvalSymlinks(e.Cwd); err == nil {
		return resolved
	}
	return e.Cwd
}

func notCollected(env Env, sessionID, tool string) {
	if !env.Policy.Validated() {
		if _, ok := claim.Read(env.StateDir, sessionID, env.Time()); !ok {
			return
		}
	}
	claim.Mark(env.StateDir, sessionID, tool, claimPIDs(), env.Time())
}

var claimPIDs = sync.OnceValue(procinfo.Ancestors)
