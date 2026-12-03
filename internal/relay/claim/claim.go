package claim

import (
	"cmp"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const DirName = "relay"

const (
	ClaimsDir = "claims"
	tokenFile = "token"
)

const TTL = 4 * time.Hour

const Refresh = 5 * time.Minute

const markRefresh = TTL / 2

type Claim struct {
	ProjectID  string            `json:"project_id"`
	Tool       string            `json:"tool,omitempty"`
	Repo       string            `json:"repo,omitempty"`
	Worktree   string            `json:"worktree,omitempty"`
	Repository config.Repository `json:"repository,omitzero"`
	Root       string            `json:"root,omitempty"`
	Cwd        string            `json:"cwd,omitempty"`
	Remote     string            `json:"remote,omitempty"`
	Branch     string            `json:"branch,omitempty"`
	ClaimedAt  time.Time         `json:"claimed_at"`
	Parent     string            `json:"parent,omitempty"`
	PIDs       []int             `json:"pids,omitempty"`
	Placements []Placement       `json:"placements,omitempty"`
	Kind       Kind              `json:"kind,omitempty"`
	Profile    string            `json:"profile,omitempty"`
	Evicted    bool              `json:"evicted,omitempty"`
	Account    string            `json:"account,omitempty"`
	CatchAll   bool              `json:"-"`
}

type Kind string

const (
	KindRepository Kind = "repository"
	KindOutsideGit Kind = "outside_git"
)

type Placement struct {
	ProjectID  string            `json:"project_id"`
	Kind       Kind              `json:"kind,omitempty"`
	Profile    string            `json:"profile,omitempty"`
	Account    string            `json:"account,omitempty"`
	Tool       string            `json:"tool,omitempty"`
	Repo       string            `json:"repo,omitempty"`
	Worktree   string            `json:"worktree,omitempty"`
	Repository config.Repository `json:"repository,omitzero"`
	Root       string            `json:"root,omitempty"`
	Cwd        string            `json:"cwd,omitempty"`
	Remote     string            `json:"remote,omitempty"`
	Branch     string            `json:"branch,omitempty"`
	PIDs       []int             `json:"pids,omitempty"`
	Since      time.Time         `json:"since"`
}

const maxPIDs = 64

const maxPlacements = 8

func (c Claim) Covers(pid int) bool {
	return covers(c.PIDs, pid)
}

func (c Claim) CoversPlace(want Claim) bool {
	return samePlace(c, want) && sameDirs(c, want) && sameParent(c, want) && subset(want.PIDs, c.PIDs)
}

func covers(pids []int, pid int) bool {
	if len(pids) == 0 {
		return true
	}
	return pid != 0 && slices.Contains(pids, pid)
}

func (c Claim) placements() []Placement {
	if len(c.Placements) > 0 {
		return c.Placements
	}
	return []Placement{{ProjectID: c.ProjectID, Kind: c.Kind, Profile: c.Profile, Account: c.Account, Tool: c.Tool, Repo: c.Repo, Worktree: c.Worktree,
		Repository: c.Repository, Root: c.Root, Cwd: c.Cwd, Remote: c.Remote, Branch: c.Branch, PIDs: c.PIDs}}
}

func Dir(dir string) string { return filepath.Join(dir, DirName) }

func Enabled(dir string) bool {
	_, err := os.Stat(TokenPath(dir))
	return err == nil
}

const DefaultAddr = "127.0.0.1:43180"

func TokenPath(dir string) string { return filepath.Join(Dir(dir), tokenFile) }

func path(dir, sessionID string) (string, bool) {
	if !session.ValidID(sessionID) {
		return "", false
	}
	return filepath.Join(Dir(dir), ClaimsDir, sessionID+".json"), true
}

var lockWait = 250 * time.Millisecond

func Write(dir, sessionID string, c Claim, now time.Time) bool {
	if c.ProjectID == "" && c.Kind == "" || c.ProjectID != "" && c.Account == "" {
		return false
	}
	return write(dir, sessionID, c, now)
}

func Mark(dir, sessionID, tool string, pids []int, now time.Time) bool {
	return write(dir, sessionID, Claim{Tool: tool, PIDs: pids}, now)
}

func write(dir, sessionID string, c Claim, now time.Time) bool {
	refresh := Refresh
	if c.ProjectID == "" && c.Kind == "" {
		refresh = markRefresh
	}
	p, ok := path(dir, sessionID)
	if !ok {
		return false
	}
	if prev, ok := read(p); ok && canSkipRefresh(p, prev, c, now, refresh) {
		return false
	}
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return false
	}
	ctx, cancel := context.WithTimeout(context.Background(), lockWait)
	unlock, err := flock.Lock(ctx, p+".lock")
	cancel()
	if err != nil {
		return false
	}
	defer unlock()
	now = now.UTC()
	prev, havePrev := read(p)
	if havePrev && c.Parent == "" {
		c.Parent = prev.Parent
	}
	var placements []Placement
	keepSince := false
	switch {
	case !havePrev:
	case samePlace(prev, c):
		if canSkipRefresh(p, prev, c, now, refresh) {
			return false
		}
		prevPls := prev.placements()
		c.PIDs = merge(prev.PIDs, c.PIDs)
		c.Tool, c.Cwd = cmp.Or(c.Tool, prev.Tool), cmp.Or(c.Cwd, prev.Cwd)
		placements = slices.Clone(prevPls[:len(prevPls)-1])
		keepSince = true
	default:
		placements = slices.Clone(prev.placements())
	}
	since := now
	if keepSince {
		since = prev.placements()[len(prev.placements())-1].Since
	}
	placements = append(placements, Placement{ProjectID: c.ProjectID, Kind: c.Kind, Profile: c.Profile, Account: c.Account, Tool: c.Tool, Repo: c.Repo, Worktree: c.Worktree,
		Repository: c.Repository, Root: c.Root, Cwd: c.Cwd, Remote: c.Remote, Branch: c.Branch, PIDs: c.PIDs, Since: since})
	c.Placements, c.Evicted = trimPlacements(placements, havePrev && prev.Evicted)
	c.ClaimedAt = now
	data, err := json.Marshal(c)
	return err == nil && config.WriteFileAtomicNoSync(p, data, 0o600) == nil
}

func trimPlacements(pls []Placement, evicted bool) ([]Placement, bool) {
	if len(pls) <= maxPlacements {
		return pls, evicted
	}
	return pls[len(pls)-maxPlacements:], true
}

func canSkipRefresh(p string, prev, c Claim, now time.Time, refresh time.Duration) bool {
	if !samePlace(prev, c) || !sameDirs(prev, c) || !sameParent(prev, c) || !subset(c.PIDs, prev.PIDs) {
		return false
	}
	info, err := os.Stat(p)
	return err == nil && now.Sub(info.ModTime()) < refresh
}

func samePlace(prev, c Claim) bool {
	return prev.Kind == c.Kind && prev.ProjectID == c.ProjectID && prev.Repository == c.Repository && prev.Profile == c.Profile && prev.Account == c.Account &&
		(c.Kind != KindOutsideGit || prev.Cwd == c.Cwd)
}
func sameDirs(prev, c Claim) bool {
	return prev.Root == c.Root && (c.Cwd == "" || prev.Cwd == c.Cwd) && prev.Worktree == c.Worktree && prev.Remote == c.Remote && prev.Branch == c.Branch
}
func sameParent(prev, c Claim) bool { return c.Parent == "" || c.Parent == prev.Parent }
func subset(a, b []int) bool {
	for _, v := range a {
		if !slices.Contains(b, v) {
			return false
		}
	}
	return true
}

func merge(old, add []int) []int {
	out := slices.Clone(old)
	for _, v := range add {
		if i := slices.Index(out, v); i >= 0 {
			out = slices.Delete(out, i, i+1)
		}
		out = append(out, v)
	}
	if len(out) > maxPIDs {
		out = out[len(out)-maxPIDs:]
	}
	return out
}

func Read(dir, sessionID string, now time.Time) (Claim, bool) {
	p, ok := path(dir, sessionID)
	if !ok {
		return Claim{}, false
	}
	info, err := os.Stat(p)
	if err != nil || now.Sub(info.ModTime()) >= TTL {
		return Claim{}, false
	}
	return read(p)
}

func read(p string) (Claim, bool) {
	data, err := os.ReadFile(p)
	if err != nil {
		return Claim{}, false
	}
	var c Claim
	if json.Unmarshal(data, &c) != nil || c.ProjectID == "" && len(c.Placements) == 0 {
		return Claim{}, false
	}
	return c, true
}

func Prune(dir string, now time.Time) {
	claims := filepath.Join(Dir(dir), ClaimsDir)
	entries, err := os.ReadDir(claims)
	if err != nil {
		return
	}
	for _, e := range entries {
		path := filepath.Join(claims, e.Name())
		if e.IsDir() && strings.HasSuffix(path, ".mixed") {
			pruneLegacyMixedDir(path, now)
			continue
		}
		info, err := e.Info()
		if err != nil || now.Sub(info.ModTime()) < TTL {
			continue
		}
		if !strings.HasSuffix(path, ".lock") {
			_ = os.Remove(path)
		} else if unlock, err := flock.TryLock(path); err == nil {
			flock.Remove(path, unlock)
		}
	}
}

func pruneLegacyMixedDir(dir string, now time.Time) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && now.Sub(info.ModTime()) >= TTL {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
	_ = os.Remove(dir)
}
