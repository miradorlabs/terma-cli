package hookrun

import (
	"context"
	"os"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/repohooks"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
	"github.com/miradorlabs/terma-cli/internal/trailer"
)

func PrepareCommitMsg(ctx context.Context, env Env) error {
	if len(env.Args) == 0 {
		return nil
	}
	msgPath := env.Args[0]
	source := ""
	if len(env.Args) > 1 {
		source = env.Args[1]
	}
	r, err := env.resolve(ctx)
	if err != nil || r.GitDir == "" {
		return nil
	}
	env.dropDraft(r)
	switch source {
	case "merge", "squash":
		return nil
	}
	if !env.mayStamp(r) {
		return nil
	}
	c, ok := env.creditStaged(ctx, r)
	if !ok {
		return nil
	}
	message, err := os.ReadFile(msgPath)
	if err != nil {
		env.Logf("read message: %v", err)
		return nil
	}
	hintChar := trailer.HintChar(string(message))
	rules := messageRulesFor(r)
	if trailer.HasEditorHints(string(message), hintChar) {
		rules.commentChar = hintChar
	}
	comments, wait := rules.beforeEditor(source, string(message))
	if wait && repohooks.StampsAfterEditor(r.GitDir) {
		d := draft{Source: source, CommentChar: hintChar, credit: c}
		if source == "template" {
			d.Template = trailer.AboveScissors(string(message), hintChar)
		}
		env.saveDraft(r, d)
		return nil
	}
	return c.stamp(env, r, msgPath, source, string(message), comments)
}

type credit struct {
	Sessions []creditedSession `json:"sessions"`
	Staged   int               `json:"staged"`
}

type creditedSession struct {
	ID      string `json:"id"`
	Tool    string `json:"tool,omitempty"`
	Account string `json:"account,omitempty"`
}

func (e Env) manifestCutoff() time.Time { return e.Time().Add(-ManifestRetention) }

func (e Env) mayStamp(r *Repo) bool {
	if e.Routing != nil && !e.Routing.stampsCommits(r.dest.d) {
		return false
	}
	cutoff := e.manifestCutoff()
	if wall := time.Now().Add(-ManifestRetention); wall.Before(cutoff) {
		cutoff = wall
	}
	return r.Store.HasManifestsSince(cutoff)
}

func (e Env) creditStaged(ctx context.Context, r *Repo) (c credit, ok bool) {
	cutoff := e.manifestCutoff()
	type stagedResult struct {
		files []gitx.StagedFile
		err   error
	}
	stagedCtx, cancelStaged := context.WithCancel(ctx)
	defer cancelStaged()
	stagedCh := make(chan stagedResult, 1)
	go func() {
		f, err := gitx.StagedFiles(stagedCtx, r.Root)
		stagedCh <- stagedResult{f, err}
	}()
	manifests, err := r.Store.Manifests()
	if err != nil {
		e.Logf("manifests: %v", err)
	}
	manifests = slices.DeleteFunc(manifests, func(m session.Manifest) bool { return m.UpdatedAt.Before(cutoff) })
	if len(manifests) == 0 {
		cancelStaged()
		<-stagedCh
		return credit{}, false
	}
	sr := <-stagedCh
	staged, err := sr.files, sr.err
	if err != nil {
		e.Logf("staged files: %v", err)
		return credit{}, false
	}
	paths := make([]string, 0, len(staged))
	for _, f := range staged {
		paths = append(paths, f.Path)
		if f.OldPath != "" {
			paths = append(paths, f.OldPath)
		}
	}
	c.Staged = len(staged)
	for _, a := range session.Attribute(paths, manifests) {
		c.Sessions = append(c.Sessions, creditedSession{ID: a.SessionID, Tool: a.Tool, Account: a.Account})
	}
	return c, len(c.Sessions) > 0
}

func (c credit) stamp(env Env, r *Repo, msgPath, source, message, commentChar string) error {
	env.Cwd = ""
	trailers := make([]trailer.Trailer, 0, len(c.Sessions))
	accounts := make([]string, 0, len(c.Sessions))
	for _, s := range c.Sessions {
		trailers = append(trailers, trailer.Trailer{SessionID: s.ID, Tool: s.Tool})
		accounts = append(accounts, s.Account)
	}
	stamped, changed := trailer.Stamp(message, trailers, commentChar)
	if !changed {
		return nil
	}
	if err := os.WriteFile(msgPath, []byte(stamped), 0o644); err != nil {
		env.Logf("write message: %v", err)
		return nil
	}
	ids := sessionIDs(trailers)
	attrs := map[string]any{
		semconv.TermaCommitSessionIDsKey: ids, semconv.TermaCommitSessionsKey: sessionsAttr(trailers),
		semconv.TermaCommitSessionCountKey: len(trailers), semconv.TermaCommitStagedCountKey: c.Staged,
	}
	if source != "" {
		attrs[semconv.TermaCommitMessageSourceKey] = source
	}
	vcsAttrs(attrs, r)
	env.emitRecord(r, spool.Event{Name: semconv.TermaCommitStampedEvent, SessionID: ids[0], Attrs: attrs}, accounts)
	return nil
}

const MaxCommitFileStats = 50

func PostCommit(ctx context.Context, env Env) error {
	r, err := env.Repo(ctx)
	if err != nil {
		r = env.sandboxedGitRepo(ctx)
	}
	if r == nil || r.GitDir == "" {
		return nil
	}
	env.Cwd = ""
	head, err := gitx.LastCommit(ctx, r.Root)
	if err != nil || head.SHA == "" {
		return nil
	}
	stamped := uniqueSessions(trailer.Parse(head.Message, gitx.CommentCharFS(r.GitDir)))
	if len(stamped) == 0 {
		emitUnattributedCommit(env, r, head)
		return nil
	}
	files := head.Paths()
	for _, f := range head.Files {
		if f.OldPath != "" {
			files = append(files, f.OldPath)
		}
	}
	keys := sessionKeys(stamped)
	if len(keys) < len(stamped) {
		env.Logf("a session stamped with no %s", trailer.KeyTool)
	}
	owners, accounts := loadStampedManifests(env, r.Store, stamped)
	for _, k := range keys {
		if err := r.Store.Consume(k, files); err != nil {
			env.Logf("consume manifest: %v", err)
		}
	}
	env.emitRecord(r, CommitEvent(r, head, stamped, owners), accounts)
	return nil
}

func CommitEvent(r *Repo, head gitx.Commit, stamped []trailer.Trailer, owners map[string]session.Key) spool.Event {
	attrs := commitAttrs(r, head)
	attrs[semconv.TermaCommitSessionIDsKey] = sessionIDs(stamped)
	attrs[semconv.TermaCommitSessionsKey] = sessionsAttr(stamped)
	attrs[semconv.TermaCommitSessionCountKey] = len(stamped)
	if agent, ok := soleAgent(stamped); ok {
		attrs[semconv.GenAIMainAgentNameKey] = agent
	}
	addFileStats(attrs, head.Files, owners)
	return spool.Event{Name: semconv.TermaCommitEvent, SessionID: stamped[0].SessionID, Attrs: attrs}
}

func loadStampedManifests(env Env, store *session.Store, stamped []trailer.Trailer) (map[string]session.Key, []string) {
	owners := make(map[string]session.Key)
	touchedAt := make(map[string]time.Time)
	accounts := make([]string, 0, len(stamped))
	for _, t := range stamped {
		agent, _ := t.Agent()
		k := session.Key{Tool: agent, ID: t.SessionID}
		m, err := store.LoadKey(k)
		if err != nil {
			env.Logf("manifest %s/%s: %v", k.Tool, k.ID, err)
			accounts = append(accounts, sendas.AccountUnreadable)
			continue
		}
		if m == nil {
			accounts = append(accounts, "")
			continue
		}
		for f, at := range m.Files {
			if prev, ok := touchedAt[f]; ok && !at.After(prev) {
				continue
			}
			owners[f], touchedAt[f] = k, at
		}
		accounts = append(accounts, m.Account)
	}
	return owners, accounts
}

func accountsOf(store *session.Store, stamped []trailer.Trailer) []string {
	keys := make([]session.Key, 0, len(stamped))
	for _, t := range stamped {
		agent, _ := t.Agent()
		keys = append(keys, session.Key{Tool: agent, ID: t.SessionID})
	}
	return store.Accounts(keys)
}

func sessionKeys(stamped []trailer.Trailer) []session.Key {
	keys := make([]session.Key, 0, len(stamped))
	for _, t := range stamped {
		if agent, _ := t.Agent(); agent != "" {
			keys = append(keys, session.Key{Tool: agent, ID: t.SessionID})
		}
	}
	return keys
}

func uniqueSessions(stamped []trailer.Trailer) []trailer.Trailer {
	type key struct{ agent, id string }
	seen := map[key]bool{}
	var out []trailer.Trailer
	for _, t := range stamped {
		agent, _ := t.Agent()
		if k := (key{agent, t.SessionID}); !seen[k] {
			seen[k] = true
			out = append(out, t)
		}
	}
	return out
}

func sessionIDs(sessions []trailer.Trailer) []string {
	ids := make([]string, 0, len(sessions))
	for _, t := range sessions {
		if !slices.Contains(ids, t.SessionID) {
			ids = append(ids, t.SessionID)
		}
	}
	return ids
}

func sessionsAttr(sessions []trailer.Trailer) []map[string]any {
	out := make([]map[string]any, 0, len(sessions))
	for _, t := range sessions {
		e := map[string]any{"session_id": t.SessionID}
		if agent, version := t.Agent(); agent != "" {
			e["agent"] = agent
			if version != "" {
				e["agent_version"] = version
			}
		}
		out = append(out, e)
	}
	return out
}

func soleAgent(sessions []trailer.Trailer) (string, bool) {
	agent, _ := sessions[0].Agent()
	for _, t := range sessions[1:] {
		if a, _ := t.Agent(); a != agent {
			return "", false
		}
	}
	return agent, agent != ""
}

func emitUnattributedCommit(env Env, r *Repo, head gitx.Commit) {
	if head.IsMerge() || head.IsSquash() {
		return
	}
	env.emitRecord(r, spool.Event{Name: semconv.TermaCommitUnattributedEvent, Attrs: commitAttrs(r, head)}, nil)
}

func commitAttrs(r *Repo, head gitx.Commit) map[string]any {
	attrs := map[string]any{semconv.VCSRefHeadRevisionKey: head.SHA, semconv.TermaCommitFileCountKey: len(head.Files)}
	if len(head.Files) > 0 {
		attrs[semconv.TermaCommitLinesAddedKey], attrs[semconv.TermaCommitLinesDeletedKey] = lineTotals(head.Files)
	}
	if remote := r.Remote; remote != "" {
		attrs[semconv.VCSRepositoryURLFullKey] = remote
	}
	if head.Branch != "" {
		attrs[semconv.VCSRefHeadNameKey], attrs[semconv.VCSRefHeadTypeKey] = head.Branch, semconv.VCSRefHeadTypeBranch
	}
	if root := r.workTree(); root != "" {
		attrs[semconv.TermaRepositoryRootKey] = root
	}
	vcsAttrs(attrs, r)
	return attrs
}

func vcsAttrs(attrs map[string]any, r *Repo) {
	o, ok := gitx.ParseOrigin(r.Repository.Origin)
	if !ok {
		return
	}
	attrs[semconv.VCSOwnerNameKey], attrs[semconv.VCSRepositoryNameKey] = o.Owner, o.Name
	if o.Provider != "" {
		attrs[semconv.VCSProviderNameKey] = o.Provider
	}
}

func lineTotals(stats []gitx.FileStat) (added, deleted int) {
	for _, f := range stats {
		added += f.Added
		deleted += f.Deleted
	}
	return added, deleted
}

func addFileStats(attrs map[string]any, stats []gitx.FileStat, owners map[string]session.Key) {
	if len(stats) == 0 {
		return
	}
	reported := stats
	if len(reported) > MaxCommitFileStats {
		reported = reported[:MaxCommitFileStats]
	}
	entries := make([]map[string]any, 0, len(reported))
	for _, f := range reported {
		e := map[string]any{"path": f.Path}
		k, ok := owners[session.Normalize(f.Path)]
		if !ok && f.OldPath != "" {
			k, ok = owners[session.Normalize(f.OldPath)]
		}
		if ok {
			e["session_id"], e["agent"] = k.ID, k.Tool
		}
		if !f.Binary {
			e["lines_added"], e["lines_deleted"] = f.Added, f.Deleted
		}
		entries = append(entries, e)
	}
	attrs[semconv.TermaCommitFileStatsKey] = entries
	attrs[semconv.TermaCommitFileStatsReportedKey] = len(entries)
	attrs[semconv.TermaCommitFileStatsTruncatedKey] = len(entries) < len(stats)
}
