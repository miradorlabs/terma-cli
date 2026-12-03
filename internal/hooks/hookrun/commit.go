package hookrun

import (
	"context"
	"os"
	"slices"
	"time"

	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/semconv"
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
	switch source {
	case "merge", "squash":
		return nil
	}
	r, err := env.resolve(ctx)
	if err != nil || r.GitDir == "" {
		return nil
	}
	if env.Routing != nil && !env.Routing.stampsCommits(r.dest.d) {
		return nil
	}
	env.Cwd = ""
	manifests, err := r.Store.Manifests()
	if err != nil {
		env.Logf("manifests: %v", err)
	}
	cutoff := env.Time().Add(-ManifestRetention)
	manifests = slices.DeleteFunc(manifests, func(m session.Manifest) bool { return m.UpdatedAt.Before(cutoff) })
	if len(manifests) == 0 {
		return nil
	}
	staged, err := gitx.StagedFiles(ctx, r.Root)
	if err != nil {
		env.Logf("staged files: %v", err)
		return nil
	}
	paths := make([]string, 0, len(staged))
	for _, f := range staged {
		paths = append(paths, f.Path)
		if f.OldPath != "" {
			paths = append(paths, f.OldPath)
		}
	}
	attributions := session.Attribute(paths, manifests)
	if len(attributions) == 0 {
		return nil
	}
	original, err := os.ReadFile(msgPath)
	if err != nil {
		env.Logf("read message: %v", err)
		return nil
	}
	trailers := make([]trailer.Trailer, 0, len(attributions))
	for _, a := range attributions {
		trailers = append(trailers, trailer.Trailer{SessionID: a.SessionID, Tool: a.Tool})
	}
	stamped, changed := trailer.Stamp(string(original), trailers, gitx.CommentCharFS(r.GitDir))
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
		semconv.TermaCommitSessionCountKey: len(trailers), semconv.TermaCommitStagedCountKey: len(staged),
	}
	if source != "" {
		attrs[semconv.TermaCommitMessageSourceKey] = source
	}
	vcsAttrs(attrs, r)
	accounts := make([]string, 0, len(attributions))
	for _, a := range attributions {
		accounts = append(accounts, a.Account)
	}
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
	owners := fileOwners(env, r.Store, keys)
	accounts := accountsOf(r.Store, stamped)
	for _, k := range keys {
		if err := r.Store.Consume(k, files); err != nil {
			env.Logf("consume manifest: %v", err)
		}
	}
	attrs := commitAttrs(r, head)
	attrs[semconv.TermaCommitSessionIDsKey] = sessionIDs(stamped)
	attrs[semconv.TermaCommitSessionsKey] = sessionsAttr(stamped)
	attrs[semconv.TermaCommitSessionCountKey] = len(stamped)
	if agent, ok := soleAgent(stamped); ok {
		attrs[semconv.GenAIMainAgentNameKey] = agent
	}
	addFileStats(attrs, head.Files, owners)
	env.emitRecord(r, spool.Event{Name: semconv.TermaCommitEvent, SessionID: stamped[0].SessionID, Attrs: attrs}, accounts)
	return nil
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

func fileOwners(env Env, store *session.Store, keys []session.Key) map[string]session.Key {
	manifests, err := store.Manifests()
	if err != nil {
		env.Logf("manifests: %v", err)
		return nil
	}
	owners := make(map[string]session.Key)
	touchedAt := make(map[string]time.Time)
	for _, m := range manifests {
		if !slices.Contains(keys, m.Key()) {
			continue
		}
		for f, at := range m.Files {
			if prev, seen := touchedAt[f]; seen && !at.After(prev) {
				continue
			}
			owners[f], touchedAt[f] = m.Key(), at
		}
	}
	return owners
}
