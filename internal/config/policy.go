package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

const PoliciesDir = "policies"

func PolicyPath(stateDir, project string) (string, error) {
	if project == "" || project != filepath.Base(project) || strings.HasPrefix(project, ".") {
		return "", errors.New("invalid policy project ID")
	}
	return filepath.Join(stateDir, PoliciesDir, project+".json"), nil
}

func ReadPolicy(stateDir, project string) (Policy, bool, error) {
	if stateDir == "" || project == "" {
		return Policy{}, false, nil
	}
	path, err := PolicyPath(stateDir, project)
	if err != nil {
		return Policy{}, false, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return Policy{}, false, nil
	}
	if err != nil {
		return Policy{}, false, err
	}
	var p Policy
	if err := json.Unmarshal(b, &p); err != nil {
		return Policy{}, false, fmt.Errorf("parse %s: %w", path, err)
	}
	if p.ProjectID != project || p.FetchedAt.IsZero() || p.Mode != ModeRepo && p.Mode != ModeGlobal {
		return Policy{}, false, fmt.Errorf("invalid collection policy in %s", path)
	}
	return p, true, nil
}

func WritePolicy(stateDir string, p Policy) error {
	path, err := PolicyPath(stateDir, p.ProjectID)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	return WriteFileAtomic(path, b, 0o600)
}

const (
	ModeRepo   = "repo"
	ModeGlobal = "global"
)

type Policy struct {
	Mode                 string    `json:"mode"`
	Repositories         []string  `json:"repositories,omitempty"`
	IncludePrompts       bool      `json:"include_prompts"`
	IncludeToolContent   bool      `json:"include_tool_content"`
	GitHooks             bool      `json:"git_hooks"`
	HarnessNotifications bool      `json:"harness_notifications,omitempty"`
	Unset                bool      `json:"unset,omitempty"`
	CollectsNothing      bool      `json:"collects_nothing,omitempty"`
	Revision             int64     `json:"revision"`
	UpdatedAt            time.Time `json:"updated_at"`
	OrganizationID       string    `json:"organization_id,omitempty"`
	ProjectID            string    `json:"project_id,omitempty"`
	AuthURL              string    `json:"auth_url,omitempty"`
	DefaultProjectID     string    `json:"default_project_id,omitempty"`
	FetchedAt            time.Time `json:"fetched_at"`
	Wildcards            bool      `json:"wildcards,omitempty"`
}

const MaxPolicyAge = 7 * 24 * time.Hour

func (p Policy) Expired(now time.Time) bool {
	return !p.FetchedAt.IsZero() && now.Sub(p.FetchedAt) > MaxPolicyAge
}

const PolicyStaleAfter = 2 * time.Minute

func (p Policy) Stale(now time.Time) bool {
	return p.Validated() && now.Sub(p.FetchedAt) > PolicyStaleAfter
}

func (p Policy) Project() string {
	if p.ProjectID == "" && p.Global() {
		return p.DefaultProjectID
	}
	return p.ProjectID
}

func DefaultPolicy() Policy {
	return Policy{Mode: ModeRepo, IncludePrompts: true, IncludeToolContent: true}
}

func (p Policy) Content() (prompts, toolContent bool) {
	if p.CollectsNothing {
		return false, false
	}
	return p.IncludePrompts, p.IncludeToolContent
}

func (p Policy) Global() bool { return p.Mode == ModeGlobal }

func (p Policy) AppliesTo(organizationID, authURL string) bool {
	return (p.OrganizationID == "" || p.OrganizationID == organizationID) &&
		(p.AuthURL == "" || p.AuthURL == authURL)
}

func NoPolicy(organizationID, authURL string) Policy {
	return Policy{Mode: ModeRepo, CollectsNothing: true, OrganizationID: organizationID, AuthURL: authURL}
}

func PolicyStub() string { return os.Getenv("TERMA_POLICY_STUB") }

func (p Policy) InForce(organizationID, authURL string) Policy {
	if p.Validated() {
		return p
	}
	return NoPolicy(organizationID, authURL)
}

func (p Policy) Notifies(now time.Time) bool {
	return p.Validated() && !p.Expired(now) && p.HarnessNotifications
}

func (p Policy) Validated() bool {
	return !p.FetchedAt.IsZero() && (p.ProjectID != "" || PolicyStub() != "")
}
