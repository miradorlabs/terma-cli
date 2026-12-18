package history

import (
	"context"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"mvdan.cc/sh/v3/syntax"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
	"github.com/miradorlabs/terma-cli/internal/trailer"
)

const maxCommitLookups = 64

type commitSession struct {
	timedOut *sync.Map
	attempts int
	edits    map[string]map[string]agents.HistoryGit
	pending  int
}

func commitRepo(seg *agents.HistorySegment, target RouteTarget) *hookrun.Repo {
	pol, co := target.Project.Policy, target.Checkout
	if target.Location.Kind != routing.Repository || co.Origin == "" || co.Origin != target.Location.Repository || seg.Cwd != co.Cwd {
		return nil
	}
	repo := config.Repository{Origin: co.Origin}
	root, gitDir, place := gitx.PlaceFolderFS(co.Root)
	if place != gitx.InCheckout || root != co.Root || !pol.GitHooks || !pol.Admits(repo) {
		return nil
	}
	if !hookrun.AdmitExistingTarget(co.Cwd, co.Cwd, true, func(dir, origin string) bool {
		return dir == gitDir && origin == co.Origin
	}) {
		return nil
	}
	return &hookrun.Repo{Root: root, GitDir: gitDir, Remote: co.Remote, Repository: repo}
}

func (b *commitSession) rememberEdits(r *hookrun.Repo, cwd string, call agents.HistoryGit) {
	paths := call.Edits
	call.Edits = nil
	for _, path := range paths {
		if path == "" || len(path) > 4096 || b.pending >= 4096 {
			continue
		}
		if rel := r.AdmittedEdit(cwd, path); rel != "" {
			if b.edits[r.Root] == nil {
				b.edits[r.Root] = make(map[string]agents.HistoryGit)
			}
			key := session.Normalize(rel)
			if _, ok := b.edits[r.Root][key]; !ok {
				b.pending++
			}
			b.edits[r.Root][key] = call
		}
	}
}

func (b *commitSession) forgetEdits(root string) {
	if root == "" {
		b.edits, b.pending = make(map[string]map[string]agents.HistoryGit), 0
		return
	}
	b.pending -= len(b.edits[root])
	delete(b.edits, root)
}

func (b *commitSession) enrich(ctx context.Context, seg *agents.HistorySegment, target RouteTarget, until time.Time) {
	if b.timedOut == nil || len(seg.Git) == 0 {
		return
	}
	r := commitRepo(seg, target)
	if b.edits == nil {
		b.forgetEdits("")
	}
	_, toolContent := target.Project.Policy.Content()
	for _, call := range seg.Git {
		summary, ok := commitSummary{}, false
		if r != nil && !call.At.IsZero() {
			summary, ok = parseCommit(call.Command, call.Output, r.Root, seg.Cwd)
		}
		if !ok && call.Edits == nil && possibleCommit.MatchString(call.Command) {
			if r == nil && call.Output != "" {
				b.forgetEdits(commitCheckout(call.Command, seg.Cwd))
			} else {
				b.forgetEdits("")
			}
			continue
		}
		if r == nil || call.At.IsZero() || !until.IsZero() && call.At.After(until) {
			continue
		}
		if _, slow := b.timedOut.Load(r.Root); slow || ctx.Err() != nil || b.attempts >= maxCommitLookups {
			if ok {
				b.forgetEdits(r.Root)
			}
			continue
		}
		if call.Edits != nil {
			b.rememberEdits(r, seg.Cwd, call)
			continue
		}
		if !ok || len(b.edits[r.Root]) == 0 {
			continue
		}
		b.attempts++
		start := time.Now()
		head, ok := gitx.HistoryCommit(ctx, r.Root, r.GitDir, summary.short)
		if !ok && time.Since(start) >= gitx.HistoryCommitTimeout {
			b.timedOut.Store(r.Root, true)
			b.forgetEdits(r.Root)
			continue
		}
		if !ok || !summary.matches(head) || gitx.RepositoryFS(r.GitDir) != r.Repository.Origin {
			b.forgetEdits("")
			continue
		}
		head.Branch = summary.branch
		if b.committedElsewhere(ctx, r.Root, head, call.At) {
			continue
		}
		owners, touches := b.consumeEdits(head, call, r.Root, seg.SessionID, summary.stageAll && toolContent)
		if len(owners) == 0 {
			continue
		}
		event := hookrun.CommitEvent(r, head, []trailer.Trailer{{Tool: call.Tool, SessionID: seg.SessionID}}, owners)
		event.Time = call.At
		logs, err := delivery.HookLogs(target.Project.ProjectID, event)
		if err != nil {
			continue
		}
		if len(touches) > 0 {
			files, err := delivery.HookLogs(target.Project.ProjectID, touches...)
			if err != nil {
				continue
			}
			logs.ResourceLogs = append(files.ResourceLogs, logs.ResourceLogs...)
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

func (b *commitSession) committedElsewhere(ctx context.Context, root string, head gitx.Commit, at time.Time) bool {
	var since time.Time
	var paths, keys []string
	for _, f := range head.Files {
		for _, name := range []string{f.Path, f.OldPath} {
			if edit, found := b.edits[root][session.Normalize(name)]; found && name != "" && !edit.At.After(at) {
				paths, keys = append(paths, name), append(keys, session.Normalize(name))
				if since.IsZero() || edit.At.Before(since) {
					since = edit.At
				}
			}
		}
	}
	if len(paths) == 0 || len(head.Parents) == 0 {
		return false
	}
	if stale, ok := gitx.HistoryTouchedSince(ctx, root, head.SHA, since, paths); ok && !stale {
		return false
	}
	for _, key := range keys {
		if _, found := b.edits[root][key]; found {
			delete(b.edits[root], key)
			b.pending--
		}
	}
	return true
}

func (b *commitSession) consumeEdits(head gitx.Commit, call agents.HistoryGit, root, sid string, reportTouches bool) (map[string]session.Key, []spool.Event) {
	owners := map[string]session.Key{}
	var touches []spool.Event
	for _, f := range head.Files {
		for _, name := range []string{f.Path, f.OldPath} {
			key := session.Normalize(name)
			edit, found := b.edits[root][key]
			if !found || edit.At.After(call.At) {
				continue
			}
			delete(b.edits[root], key)
			b.pending--
			owners[key] = session.Key{Tool: call.Tool, ID: sid}
			if reportTouches && edit.CallID != "" && len(touches) < hookrun.MaxCommitFileStats {
				touches = append(touches, spool.Event{Name: semconv.TermaFilesTouchedEvent, Time: edit.At, SessionID: sid, Attrs: map[string]any{
					semconv.GenAIMainAgentNameKey: edit.Tool, semconv.GenAIToolCallIDKey: edit.CallID, semconv.GenAIToolNameKey: edit.Name,
					semconv.TermaFilesPathsKey: []string{filepath.Join(root, name)},
				}})
			}
		}
	}
	return owners, touches
}

type commitSummary struct {
	branch, short, title  string
	files, added, deleted int
	root, stageAll        bool
}

func commitCheckout(cmd, cwd string) string {
	dir := cwd
	if m := commitDir.FindStringSubmatch(cmd); m != nil {
		dir = strings.TrimRight(strings.Trim(m[1], `"'`), "/")
	}
	path := dir
	if !filepath.IsAbs(path) {
		path = filepath.Join(cwd, dir)
	}
	path, err := filepath.EvalSymlinks(path)
	root, _, place := gitx.PlaceFolderFS(path)
	if _, ok := commitCommand(cmd, root, dir); err != nil || place != gitx.InCheckout || !ok {
		return ""
	}
	return root
}

var commitDir = regexp.MustCompile(`(?:^\s*cd|\bgit\s+-C)\s+("[^"]*"|'[^']*'|[^\s;&|]+)`)
var possibleCommit = regexp.MustCompile(`(?s)\bgit\s+(?:-.*?)?commit\b`)
var commitLine = regexp.MustCompile(`^\[(detached HEAD|[^[:space:]]+)( \(root-commit\))? ([0-9a-f]{7,64})\] (.+)$`)
var commitCounts = regexp.MustCompile(`^ ([0-9]+) files? changed(?:, ([0-9]+) insertions?\(\+\))?(?:, ([0-9]+) deletions?\(-\))?$`)

func parseCommit(cmd, output, root, cwd string) (commitSummary, bool) {
	first, rest, _ := strings.Cut(strings.ReplaceAll(output, "\r\n", "\n"), "\n")
	second, tail, _ := strings.Cut(rest, "\n")
	for strings.HasPrefix(second, " Author: ") || strings.HasPrefix(second, " Committer: ") || strings.HasPrefix(second, " Date: ") {
		if strings.HasPrefix(second, " Date: ") {
			if _, err := time.Parse("Mon Jan 2 15:04:05 2006 -0700", second[7:]); err != nil {
				return commitSummary{}, false
			}
		}
		second, tail, _ = strings.Cut(tail, "\n")
	}
	line, counts := commitLine.FindStringSubmatch(first), commitCounts.FindStringSubmatch(second)
	if line == nil || counts == nil || counts[2] == "" && counts[3] == "" || strings.Contains("\n"+tail, "\n[") {
		return commitSummary{}, false
	}
	s := commitSummary{branch: line[1], root: line[2] != "", short: line[3], title: line[4]}
	if s.branch == "detached HEAD" {
		s.branch = ""
	}
	for i, v := range []*int{&s.files, &s.added, &s.deleted} {
		if counts[i+1] != "" {
			n, err := strconv.Atoi(counts[i+1])
			if err != nil {
				return commitSummary{}, false
			}
			*v = n
		}
	}
	stageAll, ok := commitCommand(cmd, root, cwd)
	s.stageAll = stageAll
	return s, ok && s.files > 0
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

func commitCommand(command, root, cwd string) (stageAll, ok bool) {
	if len(command) > 64<<10 || !strings.Contains(command, "commit") {
		return false, false
	}
	f, err := syntax.NewParser().Parse(strings.NewReader(command), "")
	if err != nil {
		return false, false
	}
	sameDir := func(w *syntax.Word) bool {
		dir := w.Lit()
		if len(w.Parts) == 1 {
			switch q := w.Parts[0].(type) {
			case *syntax.SglQuoted:
				if !q.Dollar {
					dir = q.Value
				}
			case *syntax.DblQuoted:
				if !q.Dollar {
					dir = (&syntax.Word{Parts: q.Parts}).Lit()
				}
			}
		}
		dir = strings.TrimRight(dir, "/")
		return dir != "" && (dir == root || dir == cwd || dir == ".")
	}
	committed, first := false, true
	var accept func(*syntax.Stmt, bool) bool
	accept = func(stmt *syntax.Stmt, andNext bool) bool {
		if stmt.Background || stmt.Negated {
			return false
		}
		if chain, ok := stmt.Cmd.(*syntax.BinaryCmd); ok {
			return chain.Op == syntax.AndStmt && accept(chain.X, true) && accept(chain.Y, andNext)
		}
		c, ok := stmt.Cmd.(*syntax.CallExpr)
		if !ok || len(c.Assigns) != 0 || len(c.Args) < 2 {
			return false
		}
		for _, r := range stmt.Redirs {
			if r.Op != syntax.DplOut || r.N == nil || r.N.Value != "2" || r.Word.Lit() != "1" {
				return false
			}
		}
		args := c.Args[1:]
		cd := first && andNext && c.Args[0].Lit() == "cd"
		first = false
		if cd {
			return len(args) == 1 && sameDir(args[0])
		}
		if c.Args[0].Lit() != "git" {
			return false
		}
	options:
		for len(args) >= 3 {
			switch args[0].Lit() {
			case "-C":
				if !sameDir(args[1]) {
					return false
				}
			case "-c":
				key, _, found := strings.Cut(args[1].Lit(), "=")
				if !found || !strings.Contains(key, ".") {
					return false
				}
			default:
				break options
			}
			args = args[2:]
		}
		sub := args[0].Lit()
		if committed {
			return slices.Contains([]string{"status", "log", "show", "diff", "push"}, sub)
		}
		if sub != "commit" {
			return sub == "add"
		}
		committed = true
		for _, w := range args[1:] {
			flag := w.Lit()
			if flag == "--" {
				break
			}
			prefix, _ := w.Parts[0].(*syntax.Lit)
			if flag == "--all" || prefix != nil && stageAllFlag.MatchString(prefix.Value) {
				stageAll = true
				break
			}
		}
		return true
	}
	for i, stmt := range f.Stmts {
		if !accept(stmt, false) || i+1 < len(f.Stmts) && !stmt.Semicolon.IsValid() {
			return false, false
		}
	}
	return stageAll, committed
}

var stageAllFlag = regexp.MustCompile(`^-[^mFcCtSuU-]*a`)
