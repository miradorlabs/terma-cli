package hookrun

import (
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/project"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
	"github.com/miradorlabs/terma-cli/internal/session"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func (e Env) NewSession(r *Repo, id, tool, model string) session.Session {
	now := e.Time()
	return session.Session{ID: id, Tool: tool, Model: model, Cwd: r.Root, StartedAt: now, UpdatedAt: now}
}

func (e Env) SetActive(r *Repo, sess session.Session) {
	if err := r.Store.SetActive(sess); err != nil {
		e.Logf("record session: %v", err)
	}
}

func (e Env) PruneManifests(r *Repo, now time.Time) {
	if _, err := r.Store.Prune(now.Add(-ManifestRetention)); err != nil {
		e.Logf("prune: %v", err)
	}
}

func (e Env) EmitStart(r *Repo, sess session.Session, extra map[string]any) {
	attrs := map[string]any{semconv.GenAIMainAgentNameKey: sess.Tool}
	BoundedAttr(attrs, semconv.GenAIRequestModelKey, sess.Model)
	maps.Copy(attrs, extra)
	e.EmitFor(r, spool.Event{Name: semconv.TermaSessionStartEvent, SessionID: sess.ID, Attrs: attrs})
}

func (e Env) Announce(r *Repo, sess session.Session, extra map[string]any) {
	e.SetActive(r, sess)
	e.PruneManifests(r, sess.UpdatedAt)
	e.EmitStart(r, sess, extra)
}

func (e Env) EndSession(r *Repo, id, tool string) {
	_ = r.Store.ClearActive(session.Key{Tool: tool, ID: id})
	e.EmitFor(r, spool.Event{Name: semconv.TermaSessionEndEvent, SessionID: id, Attrs: map[string]any{
		semconv.GenAIMainAgentNameKey: tool,
	}})
}

func (e Env) Touch(r *Repo, sess session.Session, toolName string, paths []string, extra map[string]any) {
	if e.owns(r, sess) && e.recordOwned(r, sess, paths, true) {
		e.report(r, sess, toolName, paths, extra, true)
	}
}

func (e Env) TouchAt(r *Repo, sess session.Session, at time.Time, toolName string, paths []string, extra map[string]any) bool {
	if !e.owns(r, sess) || !e.recordOwned(r, sess, paths, true) {
		return true
	}
	return e.reportAt(r, sess, at, toolName, paths, extra, true, e.EmitSpooled)
}

func (e Env) TouchTelemetryAt(r *Repo, sess session.Session, at time.Time, toolName string, paths []string, extra map[string]any) bool {
	return e.reportAt(r, sess, at, toolName, paths, extra, true, e.EmitSpooled)
}

func (e Env) TouchGuessed(r *Repo, sess session.Session, toolName string, paths []string, extra map[string]any) {
	if e.owns(r, sess) && e.recordOwned(r, sess, paths, true) {
		e.report(r, sess, toolName, paths, extra, false)
	}
}

func (e Env) ReportExpected(r *Repo, sess session.Session, expected []string, toolName string, reported []string, extra map[string]any) {
	if e.owns(r, sess) && e.recordOwned(r, sess, expected, false) {
		e.report(r, sess, toolName, reported, extra, false)
	}
}

func (e Env) owns(r *Repo, sess session.Session) bool {
	if e.afterOwns != nil {
		defer e.afterOwns()
	}
	if r.Store.Owns(sess.Key()) {
		return true
	}
	e.CountLost(r, sendas.LostAccountConflict, 1)
	return false
}

func (e Env) recordOwned(r *Repo, sess session.Session, paths []string, mirror bool) bool {
	if _, refused := e.record(r, sess, paths, mirror); refused {
		e.CountLost(r, sendas.LostAccountConflict, 1)
		return false
	}
	return true
}

func (e Env) Expect(r *Repo, sess session.Session, paths []string) []string {
	own, _ := e.record(r, sess, paths, false)
	return own
}

func (e Env) record(r *Repo, sess session.Session, paths []string, mirror bool) (own []string, refused bool) {
	for _, c := range e.checkouts(r, paths) {
		store := r.Store
		if c.repo != r {
			if !mirror || !sameRepository(r, c.repo) {
				continue
			}
			dir, err := project.StoreDir(e.StateDir, c.repo.Root, c.repo.GitDir)
			if err != nil {
				e.Logf("worktree store: %v", err)
				continue
			}
			store = e.store(dir)
			if _, err := store.Prune(e.Time().Add(-ManifestRetention)); err != nil {
				e.Logf("worktree prune: %v", err)
			}
		}
		if err := store.Touch(sess, c.files, e.Time()); err != nil {
			e.Logf("record files: %v", err)
			refused = refused || c.repo == r && errors.Is(err, session.ErrAccountConflict)
			continue
		}
		if c.repo == r {
			own = c.files
		}
	}
	return own, refused
}

func (e Env) report(r *Repo, sess session.Session, toolName string, paths []string, extra map[string]any, confirmed bool) {
	e.reportAt(r, sess, time.Time{}, toolName, paths, extra, confirmed, e.EmitFor)
}

func (e Env) reportAt(r *Repo, sess session.Session, at time.Time, toolName string, paths []string, extra map[string]any, confirmed bool, send func(*Repo, spool.Event) bool) bool {
	sent := true
	for _, c := range e.checkouts(r, paths) {
		if e.Routing != nil && !c.repo.Collected() {
			continue
		}
		attrs := map[string]any{
			semconv.GenAIMainAgentNameKey: sess.Tool, semconv.GenAIToolNameKey: toolName, semconv.TermaFilesPathsKey: c.files,
		}
		maps.Copy(attrs, extra)
		if remote := c.repo.Remote; remote != "" {
			attrs[semconv.VCSRepositoryURLFullKey] = remote
		}
		vcsAttrs(attrs, c.repo)
		if root := c.repo.workTree(); confirmed && root != "" {
			attrs[semconv.TermaCheckoutIDKey] = CheckoutID(root)
		}
		ev := spool.Event{Name: semconv.TermaFilesTouchedEvent, SessionID: sess.ID, Time: at, Attrs: attrs}
		if c.repo == r {
			sent = send(r, ev) && sent
		} else {
			sent = e.emit(e.enqueued(e.stampFor(c.repo, ev))) && sent
		}
	}
	return sent
}

type touched struct {
	repo  *Repo
	files []string
}

func (e Env) checkouts(r *Repo, paths []string) []touched {
	var out []touched
	byDir := map[string]*Repo{}
	for _, p := range paths {
		if p == "" {
			continue
		}
		if !filepath.IsAbs(p) {
			p = filepath.Join(e.Cwd, p)
		}
		dir := filepath.Dir(p)
		repo, seen := byDir[dir]
		if !seen {
			repo = e.checkoutOf(r, dir)
			byDir[dir] = repo
		}
		if repo == nil {
			continue
		}
		rel := EditedPath(repo.Root, p)
		if rel == "" {
			continue
		}
		i := slices.IndexFunc(out, func(t touched) bool { return samePath(t.repo.Root, repo.Root) })
		if i < 0 {
			i = len(out)
			out = append(out, touched{repo: repo})
		}
		out[i].files = append(out[i].files, rel)
	}
	for i := range out {
		slices.Sort(out[i].files)
		out[i].files = slices.Compact(out[i].files)
	}
	return out
}

func (e Env) checkoutOf(r *Repo, dir string) *Repo {
	root, gitDir, ok := gitx.LocateFS(dir)
	if !ok {
		if e.Routing != nil && (r == nil || r.GitDir != "") {
			if nobodys(dir) {
				return nil
			}
			return &Repo{Root: dir, dest: e.Routing.route(routing.Location{Kind: routing.OutsideGit}, e.Time())}
		}
		return r
	}
	if r != nil && (samePath(root, r.Root) || samePath(gitDir, r.GitDir)) {
		return r
	}
	origin, remote := gitx.OriginFS(gitDir)
	id := config.Repository{Origin: origin}
	if e.Routing != nil {
		return &Repo{Root: root, GitDir: gitDir, Repository: id, Remote: remote, dest: e.Routing.route(locationOf(gitDir, origin), e.Time())}
	}
	if !e.Policy.Admits(id) {
		return nil
	}
	return &Repo{Root: root, GitDir: gitDir, ProjectID: r.ProjectID, Repository: id, Remote: remote}
}

func CheckoutID(root string) string {
	sum := sha256.Sum256([]byte(root))
	return hex.EncodeToString(sum[:16])
}

func sameRepository(a, b *Repo) bool {
	return samePath(gitx.CommonDirFS(a.GitDir), gitx.CommonDirFS(b.GitDir))
}

func samePath(a, b string) bool {
	return a == b || resolved(a) == resolved(b)
}

func EditedPath(root, path string) string {
	if rel := gitx.Relativize(root, path); rel != "" {
		return rel
	}
	return gitx.Relativize(resolved(root), filepath.Join(resolved(filepath.Dir(path)), filepath.Base(path)))
}

func resolved(p string) string {
	if r, err := filepath.EvalSymlinks(p); err == nil {
		return r
	}
	return p
}

var deviceRoots = []string{"/dev", "/proc", "/sys"}

var machineRoots = sync.OnceValue(func() (roots []string) {
	for _, root := range []string{"/etc", "/bin", "/sbin", "/usr", "/lib", "/lib64", "/System", "/Library", "/tmp", "/var/tmp", os.TempDir()} {
		if root = filepath.Clean(root); filepath.IsAbs(root) && root != filepath.Dir(root) {
			roots = appendUnique(roots, root, resolved(root))
		}
	}
	return roots
})

func nobodys(dir string) bool {
	if dir == filepath.Dir(dir) || slices.ContainsFunc(deviceRoots, func(root string) bool { return under(dir, root) }) {
		return true
	}
	if home, err := os.UserHomeDir(); err == nil && home != filepath.Dir(home) && (under(dir, home) || under(dir, resolved(home))) {
		return false
	}
	return slices.ContainsFunc(machineRoots(), func(root string) bool { return under(dir, root) })
}

func under(dir, root string) bool {
	if root == "" || len(dir) < len(root) || dir[:len(root)] != root && (filepath.Separator != '\\' || !strings.EqualFold(dir[:len(root)], root)) {
		return false
	}
	return len(dir) == len(root) || os.IsPathSeparator(dir[len(root)])
}

func appendUnique(dst []string, items ...string) []string {
	for _, s := range items {
		if s != "" && !slices.Contains(dst, s) {
			dst = append(dst, s)
		}
	}
	return dst
}
