package session

import (
	"cmp"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

type Session struct {
	ID          string    `json:"id"`
	Tool        string    `json:"tool"`
	ToolVersion string    `json:"tool_version,omitempty"`
	Model       string    `json:"model,omitempty"`
	Cwd         string    `json:"cwd,omitempty"`
	StartedAt   time.Time `json:"started_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

type Manifest struct {
	SessionID   string               `json:"session_id"`
	Tool        string               `json:"tool"`
	ToolVersion string               `json:"tool_version,omitempty"`
	StartedAt   time.Time            `json:"started_at"`
	UpdatedAt   time.Time            `json:"updated_at"`
	Files       map[string]time.Time `json:"files"`
	Account     string               `json:"account,omitempty"`
}

type Key struct {
	Tool string
	ID   string
}

func (k Key) valid() bool { return ValidID(k.Tool) && ValidID(k.ID) }

func (m Manifest) Key() Key { return Key{Tool: m.Tool, ID: m.SessionID} }

func (s Session) Key() Key { return Key{Tool: s.Tool, ID: s.ID} }

func (m Manifest) ToolLabel() string { return toolLabel(m.Tool, m.ToolVersion) }

func (s Session) ToolLabel() string { return toolLabel(s.Tool, s.ToolVersion) }

func toolLabel(tool, version string) string {
	if tool == "" {
		return ""
	}
	if version == "" {
		return tool
	}
	return tool + "/" + version
}

type Store struct {
	dir            string
	account        string
	lockWait       time.Duration
	emptyOwnerWait func()
	afterDelta     func()
	afterMiss      func()
}

const (
	activeFile   = "session.json"
	parkedExt    = ".jsonl"
	manifestsDir = "manifests"
	manifestExt  = ".json"
	deltaExt     = ".delta"
	deltaSep     = "~"
	lockFile     = "store.lock"
	dirMode      = 0o700
	fileMode     = 0o600
	maxIDLen     = 128
)

func Open(dir string) *Store {
	return &Store{dir: dir, lockWait: hookLockWait}
}

func (s *Store) Bind(account string) { s.account = account }

var ErrAccountConflict = errors.New("the session's manifest names another account")

var ErrBusy = errors.New("could not lock the session store")

func conflicts(stored, account string) bool {
	return stored != "" && account != "" && stored != account
}

func ValidID(id string) bool {
	if id == "" || len(id) > maxIDLen || id[0] == '.' {
		return false
	}
	for i := range len(id) {
		switch c := id[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '.', c == '_', c == '-':
		default:
			return false
		}
	}
	return true
}

func isMultiline(v string) bool {
	return strings.ContainsAny(v, "\r\n")
}

func (s *Store) SetActive(sess Session) error {
	if !sess.Key().valid() {
		return fmt.Errorf("invalid session %q of tool %q", sess.ID, sess.Tool)
	}
	if sess.StartedAt.IsZero() {
		sess.StartedAt = time.Now()
	}
	if sess.UpdatedAt.IsZero() {
		sess.UpdatedAt = sess.StartedAt
	}
	unlock, _, err := s.create()
	if err != nil {
		return err
	}
	defer unlock()
	return writeJSON(filepath.Join(s.dir, activeFile), sess)
}

func (s *Store) Active(now time.Time, ttl time.Duration) (*Session, bool) {
	var sess Session
	if err := readJSON(filepath.Join(s.dir, activeFile), &sess); err != nil {
		return nil, false
	}
	if !ValidID(sess.ID) {
		return nil, false
	}
	if ttl > 0 && now.Sub(sess.UpdatedAt) > ttl {
		return &sess, false
	}
	return &sess, true
}

func (s *Store) ClearActive(k Key) error {
	if s.missing() {
		return nil
	}
	defer s.lock()()
	return s.clearActive(k)
}

func (s *Store) clearActive(k Key) error {
	path := filepath.Join(s.dir, activeFile)
	var sess Session
	if err := readJSON(path, &sess); err != nil || sess.Key() != k {
		return nil
	}
	err := os.Remove(path)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	return err
}

const hookLockWait = 250 * time.Millisecond

func (s *Store) lock() (unlock func()) {
	unlock, _ = s.acquire()
	return unlock
}

func (s *Store) missing() bool {
	_, err := os.Stat(s.dir)
	return errors.Is(err, fs.ErrNotExist)
}

func (s *Store) create() (unlock func(), held bool, err error) {
	for range 3 {
		if err = mkdirAll(s.dir, dirMode); err != nil {
			if folderVanished(err) {
				continue
			}
			return nil, false, err
		}
		if unlock, held = s.acquire(); held || !s.missing() {
			return unlock, held, nil
		}
		unlock()
	}
	return func() {}, false, err
}

func (s *Store) acquire() (unlock func(), held bool) {
	unlock, err := s.lockOrBusy()
	return unlock, err == nil
}

func (s *Store) lockOrBusy() (unlock func(), err error) {
	ctx, cancel := context.WithTimeout(context.Background(), s.lockWait)
	defer cancel()
	unlock, err = flock.Lock(ctx, filepath.Join(s.dir, lockFile))
	if err != nil {
		return func() {}, fmt.Errorf("%w: %w", ErrBusy, err)
	}
	return unlock, nil
}

func (s *Store) unlessGone(err error) error {
	if errors.Is(err, fs.ErrNotExist) && s.missing() {
		return nil
	}
	return err
}

func (s *Store) Touch(sess Session, files []string, at time.Time) error {
	if !sess.Key().valid() {
		return fmt.Errorf("invalid session %q of tool %q", sess.ID, sess.Tool)
	}
	unlock, held, err := s.create()
	if err != nil {
		return err
	}
	defer unlock()
	owner, err := s.claim(sess.Key())
	if err != nil {
		return err
	}
	if conflicts(owner, s.account) {
		return ErrAccountConflict
	}
	touched := newManifest(sess, owner, at)
	for _, f := range files {
		if f = Normalize(f); f != "" {
			touched.Files[f] = at
		}
	}
	if !held {
		m, err := s.manifest(sess.Key())
		if err != nil {
			return unreadableOwner(err)
		}
		if m != nil && conflicts(m.Account, s.account) {
			return ErrAccountConflict
		}
		deltaPath, err := s.writeDeltaFile(touched)
		if err != nil {
			return err
		}
		if s.afterDelta != nil {
			s.afterDelta()
		}
		afterOwner, err := s.claim(sess.Key())
		if err != nil {
			_ = os.Remove(deltaPath)
			return err
		}
		if afterOwner != owner {
			_ = os.Remove(deltaPath)
			return ErrAccountConflict
		}
		return nil
	}
	m, deltas, err := s.load(sess.Key())
	if err != nil {
		return unreadableOwner(err)
	}
	if m != nil && conflicts(m.Account, s.account) {
		return ErrAccountConflict
	}
	m = fold(m, touched)
	if err := writeJSON(s.manifestPath(sess.Key()), m); err != nil {
		return err
	}
	removeAll(deltas)
	if active, _ := s.Active(at, 0); active != nil && active.Key() == sess.Key() {
		active.UpdatedAt = at
		_ = writeJSON(filepath.Join(s.dir, activeFile), active)
	}
	return nil
}

func unreadableOwner(err error) error {
	return fmt.Errorf("%w: its owner can't be read: %w", ErrAccountConflict, err)
}

func newManifest(sess Session, account string, at time.Time) *Manifest {
	return &Manifest{SessionID: sess.ID, Tool: sess.Tool, ToolVersion: sess.ToolVersion, StartedAt: at, UpdatedAt: at, Files: map[string]time.Time{}, Account: account}
}

func fold(dst, src *Manifest) *Manifest {
	if dst == nil {
		dst = &Manifest{SessionID: src.SessionID, Tool: src.Tool, ToolVersion: src.ToolVersion, StartedAt: src.StartedAt, Files: map[string]time.Time{}, Account: src.Account}
	}
	if dst.StartedAt.IsZero() || !src.StartedAt.IsZero() && src.StartedAt.Before(dst.StartedAt) {
		dst.StartedAt = src.StartedAt
	}
	if src.UpdatedAt.After(dst.UpdatedAt) {
		dst.UpdatedAt = src.UpdatedAt
	}
	for f, touched := range src.Files {
		if prev, ok := dst.Files[f]; !ok || touched.After(prev) {
			dst.Files[f] = touched
		}
	}
	return dst
}

func claimed(accounts []string) string {
	owner := ""
	for _, a := range accounts {
		if conflicts(owner, a) {
			return ""
		}
		owner = cmp.Or(owner, a)
	}
	return owner
}

func (s *Store) writeDelta(m *Manifest) error {
	_, err := s.writeDeltaFile(m)
	return err
}

func (s *Store) writeDeltaFile(m *Manifest) (string, error) {
	var b [8]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	path := filepath.Join(s.dir, manifestsDir, m.Tool, m.SessionID+deltaSep+hex.EncodeToString(b[:])+deltaExt)
	if err := writeJSON(path, m); err != nil {
		return "", err
	}
	return path, nil
}

func (s *Store) load(k Key) (*Manifest, []string, error) {
	m, folded, _, err := s.loadWithOwner(k)
	return m, folded, err
}

func (s *Store) loadWithOwner(k Key) (*Manifest, []string, owner, error) {
	m, err := s.manifest(k)
	if err != nil {
		return nil, nil, owner{}, err
	}
	o, err := s.owner(k)
	if err != nil {
		return nil, nil, owner{}, err
	}
	stored := m != nil
	storedAccount := ""
	if stored {
		storedAccount = m.Account
	}
	var claims []string
	paths, _ := filepath.Glob(filepath.Join(s.dir, manifestsDir, k.Tool, k.ID+deltaSep+"*"+deltaExt))
	var folded []string
	for _, p := range paths {
		var d Manifest
		if readJSON(p, &d) != nil || d.Key() != k {
			continue
		}
		if d.Files == nil {
			d.Files = map[string]time.Time{}
		}
		folded = append(folded, p)
		if !o.admits(stored, storedAccount, d.Account) {
			continue
		}
		m = fold(m, &d)
		claims = append(claims, d.Account)
	}
	if m != nil {
		m.Account = o.resolveAccount(stored, storedAccount, claims)
	}
	return m, folded, o, nil
}

func (s *Store) loadClaimed(k Key) (*Manifest, []string, error) {
	m, deltas, o, err := s.loadWithOwner(k)
	if err != nil || m == nil || o.claimed {
		return m, deltas, err
	}
	if _, err := s.claim(k); err != nil {
		return nil, nil, err
	}
	return s.load(k)
}

func (s *Store) HasManifestsSince(cutoff time.Time) bool {
	tools, err := os.ReadDir(filepath.Join(s.dir, manifestsDir))
	if err != nil {
		return false
	}
	for _, t := range tools {
		if !t.IsDir() || !ValidID(t.Name()) {
			continue
		}
		entries, err := os.ReadDir(filepath.Join(s.dir, manifestsDir, t.Name()))
		if err != nil {
			continue
		}
		for _, e := range entries {
			if e.IsDir() {
				continue
			}
			name := e.Name()
			if !strings.HasSuffix(name, manifestExt) && !strings.HasSuffix(name, deltaExt) {
				continue
			}
			if cutoff.IsZero() {
				return true
			}
			info, err := e.Info()
			if err != nil || !info.ModTime().Before(cutoff) {
				return true
			}
		}
	}
	return false
}

func (s *Store) LoadKey(k Key) (*Manifest, error) {
	if !k.valid() {
		return nil, nil
	}
	m, _, err := s.load(k)
	if err != nil || m == nil {
		return nil, err
	}
	if m.Key() != k {
		return nil, fmt.Errorf("manifest %s/%s names %s/%s", k.Tool, k.ID, m.Tool, m.SessionID)
	}
	if isMultiline(m.ToolVersion) {
		m.ToolVersion = ""
	}
	return m, nil
}

func removeAll(paths []string) {
	for _, p := range paths {
		_ = os.Remove(p)
	}
}

func (s *Store) Manifests() ([]Manifest, error) {
	out, _, _, err := s.manifests()
	return out, err
}

func (s *Store) manifests() (out []Manifest, deltas map[Key][]string, torn []Key, err error) {
	tools, err := os.ReadDir(filepath.Join(s.dir, manifestsDir))
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil, nil, nil
	}
	if err != nil {
		return nil, nil, nil, err
	}
	byKey := map[Key]*Manifest{}
	deltas = map[Key][]string{}
	for _, t := range tools {
		if t.IsDir() && ValidID(t.Name()) {
			torn = append(torn, s.readTool(t.Name(), byKey, deltas)...)
		}
	}
	return sorted(byKey), deltas, torn, nil
}

func sorted(byKey map[Key]*Manifest) []Manifest {
	out := make([]Manifest, 0, len(byKey))
	for _, m := range byKey {
		if isMultiline(m.ToolVersion) {
			m.ToolVersion = ""
		}
		out = append(out, *m)
	}
	slices.SortFunc(out, func(a, b Manifest) int { return a.StartedAt.Compare(b.StartedAt) })
	return out
}

func (s *Store) readTool(tool string, byKey map[Key]*Manifest, deltas map[Key][]string) (torn []Key) {
	dir := filepath.Join(s.dir, manifestsDir, tool)
	entries, _ := os.ReadDir(dir)
	stored := map[Key]bool{}
	tornIDs := map[string]bool{}
	claims := map[Key][]string{}
	owners := map[Key]owner{}
	defer func() {
		for k, m := range byKey {
			if k.Tool != tool {
				continue
			}
			m.Account = owners[k].resolveAccount(stored[k], m.Account, claims[k])
		}
	}()
	for _, e := range entries {
		name := e.Name()
		if e.IsDir() {
			continue
		}
		var id string
		switch {
		case strings.HasSuffix(name, deltaExt):
			var named bool
			if id, _, named = strings.Cut(strings.TrimSuffix(name, deltaExt), deltaSep); !named {
				continue
			}
		case strings.HasSuffix(name, manifestExt):
			id = strings.TrimSuffix(name, manifestExt)
		default:
			continue
		}
		if tornIDs[id] {
			deltas[Key{Tool: tool, ID: id}] = append(deltas[Key{Tool: tool, ID: id}], filepath.Join(dir, name))
			continue
		}
		if k := (Key{Tool: tool, ID: id}); k.valid() {
			if _, read := owners[k]; !read {
				o, err := s.owner(k)
				if err != nil {
					tornIDs[id] = true
					torn = append(torn, k)
					if strings.HasSuffix(name, deltaExt) {
						deltas[k] = append(deltas[k], filepath.Join(dir, name))
					}
					continue
				}
				owners[k] = o
			}
		}
		var m Manifest
		if err := readJSON(filepath.Join(dir, name), &m); err != nil {
			if k := (Key{Tool: tool, ID: id}); !strings.HasSuffix(name, deltaExt) && k.valid() {
				tornIDs[id] = true
				torn = append(torn, k)
			}
			continue
		}
		k := m.Key()
		if !k.valid() || k != (Key{Tool: tool, ID: id}) {
			continue
		}
		if m.Files == nil {
			m.Files = map[string]time.Time{}
		}
		if !strings.HasSuffix(name, deltaExt) {
			stored[k] = true
			byKey[k] = fold(byKey[k], &m)
			continue
		}
		deltas[k] = append(deltas[k], filepath.Join(dir, name))
		storedAccount := ""
		if stored[k] {
			storedAccount = byKey[k].Account
		}
		if !owners[k].admits(stored[k], storedAccount, m.Account) {
			continue
		}
		byKey[k] = fold(byKey[k], &m)
		claims[k] = append(claims[k], m.Account)
	}
	return torn
}

func (s *Store) Consume(k Key, files []string) error {
	if s.missing() {
		return nil
	}
	unlock, err := s.lockOrBusy()
	defer unlock()
	if err != nil {
		return s.unlessGone(err)
	}
	m, deltas, err := s.loadClaimed(k)
	if err != nil || m == nil {
		return err
	}
	for _, f := range files {
		delete(m.Files, Normalize(f))
	}
	if err := writeJSON(s.manifestPath(k), m); err != nil {
		return err
	}
	removeAll(deltas)
	return nil
}

func (s *Store) Merge(fromID string, into Session, at time.Time) ([]string, error) {
	if !into.Key().valid() {
		return nil, fmt.Errorf("invalid session %q of tool %q", into.ID, into.Tool)
	}
	from := Key{Tool: into.Tool, ID: fromID}
	if !ValidID(fromID) || fromID == into.ID || s.missing() {
		return nil, nil
	}
	unlock, err := s.lockOrBusy()
	defer unlock()
	if err != nil {
		return nil, s.unlessGone(err)
	}
	src, srcDeltas, err := s.load(from)
	if err != nil || src == nil {
		return nil, err
	}
	dst, dstDeltas, err := s.loadClaimed(into.Key())
	if err != nil {
		return nil, err
	}
	if dst == nil {
		o, err := s.owner(into.Key())
		if err != nil {
			return nil, unreadableOwner(err)
		}
		if src.Account != o.effective(s.account) {
			return nil, ErrAccountConflict
		}
		owner, err := s.claim(into.Key())
		if err != nil {
			return nil, err
		}
		dst = newManifest(into, owner, at)
	}
	if src.Account != dst.Account {
		return nil, ErrAccountConflict
	}
	started, updated := dst.StartedAt, dst.UpdatedAt
	dst = fold(dst, src)
	dst.StartedAt, dst.UpdatedAt = started, updated
	if at.After(dst.UpdatedAt) {
		dst.UpdatedAt = at
	}
	files := make([]string, 0, len(src.Files))
	for f := range src.Files {
		files = append(files, f)
	}
	if err := writeJSON(s.manifestPath(into.Key()), dst); err != nil {
		return nil, err
	}
	removeAll(dstDeltas)
	if err := os.Remove(s.manifestPath(from)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return nil, err
	}
	removeAll(srcDeltas)
	_ = s.clearActive(from)
	slices.Sort(files)
	return files, nil
}

func (s *Store) Prune(before time.Time) (int, error) {
	if s.missing() {
		return 0, nil
	}
	unlock, held := s.acquire()
	defer unlock()
	if !held {
		return 0, nil
	}
	return s.prune(before)
}

func (s *Store) Retire(before time.Time) {
	if s.missing() {
		return
	}
	unlock, held := s.acquire()
	if !held {
		unlock()
		return
	}
	_, err := s.prune(before)
	tools, _ := os.ReadDir(filepath.Join(s.dir, manifestsDir))
	for _, t := range tools {
		dir := filepath.Join(s.dir, manifestsDir, t.Name())
		removeTemps(dir, before)
		_ = os.Remove(dir)
	}
	removeTemps(s.dir, before)
	_ = os.Remove(filepath.Join(s.dir, manifestsDir))
	entries, _ := os.ReadDir(s.dir)
	lock, statErr := os.Stat(filepath.Join(s.dir, lockFile))
	if err != nil || statErr != nil || len(entries) != 1 || !lock.ModTime().Before(before) {
		unlock()
		return
	}
	flock.Remove(filepath.Join(s.dir, lockFile), unlock)
	_ = os.Remove(s.dir)
}

func (s *Store) Park(name string, lines []byte) error {
	unlock, held, err := s.create()
	if err != nil {
		return err
	}
	defer unlock()
	if !held {
		if s.afterMiss != nil {
			s.afterMiss()
		}
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		return writeFile(filepath.Join(s.dir, name+deltaSep+hex.EncodeToString(b[:])+parkedExt), lines)
	}
	f, err := os.OpenFile(filepath.Join(s.dir, name+parkedExt), os.O_CREATE|os.O_WRONLY|os.O_APPEND, fileMode)
	if err != nil {
		return err
	}
	if _, err := f.Write(lines); err != nil {
		_ = f.Close()
		return err
	}
	return f.Close()
}

func (s *Store) Unpark(name string, deliver func(lines []byte) error) error {
	if len(s.parked(name)) == 0 {
		return nil
	}
	unlock, held := s.acquire()
	defer unlock()
	if !held {
		return nil
	}
	var lines []byte
	var read []string
	for _, path := range s.parked(name) {
		data, err := os.ReadFile(path)
		if err != nil {
			continue
		}
		if len(data) > 0 && data[len(data)-1] != '\n' {
			data = append(data, '\n')
		}
		lines, read = append(lines, data...), append(read, path)
	}
	if len(read) == 0 {
		return nil
	}
	if err := deliver(lines); err != nil {
		return err
	}
	removeAll(read)
	return nil
}

func (s *Store) Take(name string, take func(path, id string) error) error {
	if len(s.parked(name)) == 0 {
		return nil
	}
	unlock, held := s.acquire()
	defer unlock()
	if !held {
		return nil
	}
	if open := filepath.Join(s.dir, name+parkedExt); fileExists(open) {
		var b [8]byte
		if _, err := rand.Read(b[:]); err != nil {
			return err
		}
		if err := os.Rename(open, filepath.Join(s.dir, name+deltaSep+hex.EncodeToString(b[:])+parkedExt)); err != nil {
			return err
		}
	}
	for _, path := range s.parked(name) {
		id := strings.TrimSuffix(strings.TrimPrefix(filepath.Base(path), name+deltaSep), parkedExt)
		if err := take(path, id); err != nil {
			return err
		}
	}
	return nil
}

func fileExists(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func (s *Store) parked(name string) []string {
	paths, _ := filepath.Glob(filepath.Join(s.dir, name+deltaSep+"*"+parkedExt))
	if fileExists(filepath.Join(s.dir, name+parkedExt)) {
		paths = append(paths, filepath.Join(s.dir, name+parkedExt))
	}
	return paths
}

func removeTemps(dir string, before time.Time) {
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if info, err := e.Info(); err == nil && strings.HasPrefix(e.Name(), config.TempPrefix) && info.ModTime().Before(before) {
			_ = os.Remove(filepath.Join(dir, e.Name()))
		}
	}
}

func (s *Store) prune(before time.Time) (int, error) {
	manifests, deltas, torn, err := s.manifests()
	if err != nil {
		return 0, err
	}
	n := 0
	for _, m := range manifests {
		if m.UpdatedAt.Before(before) {
			removeAll(deltas[m.Key()])
			if err := os.Remove(s.manifestPath(m.Key())); err == nil || len(deltas[m.Key()]) > 0 {
				n++
			}
			if !s.hasDeltas(m.Key()) {
				_ = os.Remove(s.ownerPath(m.Key()))
			}
		}
	}
	for _, k := range torn {
		info, err := os.Stat(s.manifestPath(k))
		if errors.Is(err, fs.ErrNotExist) {
			info, err = os.Stat(s.ownerPath(k))
		}
		if err == nil && info.ModTime().Before(before) {
			removeAll(deltas[k])
			if os.Remove(s.manifestPath(k)) == nil || len(deltas[k]) > 0 {
				n++
			}
			_ = os.Remove(s.ownerPath(k))
		}
	}
	s.pruneOwners(before)
	if active, _ := s.Active(before, 0); active != nil && active.UpdatedAt.Before(before) {
		_ = s.clearActive(active.Key())
	}
	return n, nil
}

func (s *Store) Owns(k Key) bool {
	o, err := s.owner(k)
	if err != nil || o.conflicts(s.account) {
		return false
	}
	var m *Manifest
	if o.claimed {
		m, err = s.manifest(k)
	} else {
		m, _, err = s.load(k)
	}
	if err != nil {
		return false
	}
	return m == nil || o.admits(true, m.Account, s.account)
}

func (s *Store) Accounts(keys []Key) []string {
	out := make([]string, 0, len(keys))
	for _, k := range keys {
		if !k.valid() {
			out = append(out, "")
			continue
		}
		m, _, err := s.load(k)
		if err != nil {
			out = append(out, sendas.AccountUnreadable)
			continue
		}
		if m == nil {
			out = append(out, "")
			continue
		}
		out = append(out, m.Account)
	}
	return out
}

type Attribution struct {
	SessionID string
	Tool      string
	Account   string
	Files     []string
}

func Attribute(staged []string, manifests []Manifest) []Attribution {
	stagedSet := make(map[string]bool, len(staged))
	for _, f := range staged {
		if n := Normalize(f); n != "" {
			stagedSet[n] = true
		}
	}
	var out []Attribution
	for _, m := range manifests {
		var hit []string
		for f := range m.Files {
			if stagedSet[f] {
				hit = append(hit, f)
			}
		}
		if len(hit) == 0 {
			continue
		}
		slices.Sort(hit)
		out = append(out, Attribution{SessionID: m.SessionID, Tool: m.ToolLabel(), Account: m.Account, Files: hit})
	}
	return out
}

func Normalize(p string) string {
	p = strings.TrimSpace(p)
	p = filepath.ToSlash(p)
	p = strings.TrimPrefix(p, "./")
	return strings.TrimSuffix(p, "/")
}

func (s *Store) manifestPath(k Key) string {
	return filepath.Join(s.dir, manifestsDir, k.Tool, k.ID+manifestExt)
}

func (s *Store) manifest(k Key) (*Manifest, error) {
	if !k.valid() {
		return nil, fmt.Errorf("invalid session %q of tool %q", k.ID, k.Tool)
	}
	var m Manifest
	err := readJSON(s.manifestPath(k), &m)
	if errors.Is(err, fs.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if m.Files == nil {
		m.Files = map[string]time.Time{}
	}
	return &m, nil
}

func readJSON(path string, out any) error {
	data, err := os.ReadFile(path)
	if err != nil {
		return err
	}
	return json.Unmarshal(data, out)
}

func writeJSON(path string, v any) error {
	data, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	return writeFile(path, data)
}

const writeAttempts = 5

var mkdirAll = os.MkdirAll

func writeFile(path string, data []byte) (err error) {
	for range writeAttempts {
		err = mkdirAll(filepath.Dir(path), dirMode)
		if err == nil {
			err = config.WriteFileAtomicNoSync(path, data, fileMode)
		}
		if !folderVanished(err) {
			return err
		}
	}
	return err
}
