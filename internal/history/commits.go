package history

import (
	"context"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/trailer"
)

const maxCommitLookups = 256

type commitBudget struct {
	attempts atomic.Int32
	elapsed  atomic.Int64
	timedOut sync.Map
}

type commitSession struct {
	*commitBudget
	owners map[string]session.Key
	root   string
}

func commitRepo(seg *agents.HistorySegment, target RouteTarget) *hookrun.Repo {
	pol, co := target.Project.Policy, target.Checkout
	if target.Location.Kind != routing.Repository || co.Origin == "" || co.Origin != target.Location.Repository || seg.Cwd != co.Cwd {
		return nil
	}
	repo := config.Repository{Origin: co.Origin}
	root, gitDir, place := gitx.PlaceFolderFS(co.Root)
	if place != gitx.InCheckout || root != co.Root || !pol.Admits(repo) {
		return nil
	}
	if !hookrun.AdmitExistingTarget(co.Cwd, co.Cwd, true, func(dir, origin string) bool {
		return dir == gitDir && origin == co.Origin
	}) {
		return nil
	}
	return &hookrun.Repo{Root: root, GitDir: gitDir, Remote: co.Remote, Repository: repo}
}

func (b *commitSession) rememberEdits(cwd string, owner session.Key, paths []string) {
	for _, path := range paths {
		if path == "" || len(path) > 4096 || len(b.owners) >= 4096 {
			continue
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(cwd, path)
		}
		if rel := hookrun.EditedPath(b.root, path); rel != "" {
			b.owners[session.Normalize(rel)] = owner
		}
	}
}

func (b *commitSession) enrich(ctx context.Context, seg *agents.HistorySegment, target RouteTarget, until time.Time) {
	if b.commitBudget == nil || len(seg.Git) == 0 || !target.Project.Policy.GitHooks {
		return
	}
	r := commitRepo(seg, target)
	if r == nil {
		return
	}
	if b.root != r.Root {
		b.root = r.Root
		b.owners = make(map[string]session.Key)
	}
	_, toolContent := target.Project.Policy.Content()
	for _, call := range seg.Git {
		if _, slow := b.timedOut.Load(r.Root); slow {
			return
		}
		if ctx.Err() != nil || b.attempts.Load() >= maxCommitLookups || time.Duration(b.elapsed.Load()) >= 5*time.Second {
			return
		}
		if call.At.IsZero() || !until.IsZero() && call.At.After(until) {
			continue
		}
		if call.Edits != nil {
			b.rememberEdits(seg.Cwd, session.Key{Tool: call.Tool, ID: seg.SessionID}, call.Edits)
			continue
		}
		summary, ok := parseCommit(call.Command, call.Output)
		if !ok || b.attempts.Add(1) > maxCommitLookups {
			continue
		}
		start := time.Now()
		head, ok := gitx.HistoryCommit(ctx, r.Root, r.GitDir, summary.short)
		elapsed := time.Since(start)
		b.elapsed.Add(int64(elapsed))
		if !ok && elapsed >= gitx.HistoryCommitTimeout {
			b.timedOut.Store(r.Root, true)
			return
		}
		if !ok || !summary.matches(head) || gitx.RepositoryFS(r.GitDir) != r.Repository.Origin {
			clear(b.owners)
			continue
		}
		head.Branch = summary.branch
		event := hookrun.CommitEvent(r, head, []trailer.Trailer{{Tool: call.Tool, SessionID: seg.SessionID}}, b.owners)
		for _, f := range head.Files {
			delete(b.owners, session.Normalize(f.Path))
			delete(b.owners, session.Normalize(f.OldPath))
		}
		event.Time = call.At
		logs, err := delivery.HookLogs(event, target.Project.ProjectID)
		if err != nil {
			continue
		}
		if seg.SupplementalLogs == nil {
			seg.SupplementalLogs = logs
		} else {
			seg.SupplementalLogs.ResourceLogs = append(seg.SupplementalLogs.ResourceLogs, logs.ResourceLogs...)
		}
		if call.SetID != nil && toolContent {
			call.SetID(head.SHA)
		}
	}
}

type commitSummary struct {
	branch, short, title  string
	files, added, deleted int
	root                  bool
}

var commitLine = regexp.MustCompile(`^\[([^[:space:]]+)( \(root-commit\))? ([0-9a-f]{7,64})\] (.+)$`)
var commitCounts = regexp.MustCompile(`^ ([0-9]+) files? changed(?:, ([0-9]+) insertions?\(\+\))?(?:, ([0-9]+) deletions?\(-\))?$`)

func parseCommit(cmd, output string) (commitSummary, bool) {
	first, rest, _ := strings.Cut(output, "\n")
	second, tail, _ := strings.Cut(rest, "\n")
	line, counts := commitLine.FindStringSubmatch(first), commitCounts.FindStringSubmatch(second)
	if line == nil || counts == nil || counts[2] == "" && counts[3] == "" || strings.Contains("\n"+tail, "\n[") || !commitCommand(cmd) {
		return commitSummary{}, false
	}
	s := commitSummary{branch: line[1], root: line[2] != "", short: line[3], title: line[4]}
	for i, v := range []*int{&s.files, &s.added, &s.deleted} {
		if counts[i+1] != "" {
			n, err := strconv.Atoi(counts[i+1])
			if err != nil {
				return commitSummary{}, false
			}
			*v = n
		}
	}
	return s, s.files > 0
}

func (s commitSummary) matches(c gitx.Commit) bool {
	if s.root != (len(c.Parents) == 0) || s.title != c.Message || len(c.Files) != s.files {
		return false
	}
	for _, f := range c.Files {
		s.added -= f.Added
		s.deleted -= f.Deleted
	}
	return s.added == 0 && s.deleted == 0
}

func commitCommand(command string) bool {
	if len(command) > 64<<10 || !strings.Contains(command, "commit") {
		return false
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil || len(f.Stmts) != 1 {
		return false
	}
	git := func(stmt *syntax.Stmt, sub string) bool {
		c, ok := stmt.Cmd.(*syntax.CallExpr)
		return ok && !stmt.Background && !stmt.Negated && len(stmt.Redirs) == 0 && len(c.Assigns) == 0 && len(c.Args) >= 2 && c.Args[0].Lit() == "git" && c.Args[1].Lit() == sub
	}
	stmt := f.Stmts[0]
	if chain, ok := stmt.Cmd.(*syntax.BinaryCmd); ok {
		return !stmt.Background && !stmt.Negated && chain.Op == syntax.AndStmt && git(chain.X, "add") && git(chain.Y, "commit")
	}
	return git(stmt, "commit")
}
