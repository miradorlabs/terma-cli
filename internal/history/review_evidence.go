package history

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"hash"
	"io"
	"os"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

func reviewHash(values ...any) string {
	b, err := json.Marshal(values)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

type inputDigest struct {
	files  []string
	hashes []hash.Hash
}

func (d *inputDigest) observe(path string, r io.Reader) io.Reader {
	h := sha256.New()
	d.files = append(d.files, path)
	d.hashes = append(d.hashes, h)
	return io.TeeReader(r, h)
}

func (d *inputDigest) digest(ctx context.Context, f agents.HistoryFile) string {
	if len(d.files) != len(f.ExtraPaths)+1 || d.files[0] != f.Path {
		return ""
	}
	h := sha256.New()
	for i, part := range d.hashes {
		if i > 0 && d.files[i] != f.ExtraPaths[i-1] {
			return ""
		}
		h.Write(part.Sum(nil))
	}
	for _, path := range f.OptionalPaths {
		part := sha256.New()
		err := hashInput(ctx, path, part, make([]byte, 64<<10))
		if errors.Is(err, os.ErrNotExist) {
			h.Write([]byte{0})
			continue
		}
		if err != nil {
			return ""
		}
		h.Write([]byte{1})
		h.Write(part.Sum(nil))
	}
	return reviewHash(f.Path, f.ExtraPaths, f.WatchDirs, f.SeenWatchFiles, f.CacheToken, f.SessionID, f.ParentSessionID, f.OneWayParent, f.Ambiguous, h.Sum(nil))
}

func sourceDigest(ctx context.Context, src agents.HistorySource, f agents.HistoryFile) (string, error) {
	if statter, ok := src.(agents.HistorySessionStatter); ok {
		snap, err := statter.StatHistorySession(ctx, f, nil)
		if err != nil || snap.Busy {
			return "", errInventory
		}
		return reviewHash(f, snap), nil
	}
	var d inputDigest
	buf := make([]byte, 64<<10)
	for _, path := range append([]string{f.Path}, f.ExtraPaths...) {
		part := sha256.New()
		if err := hashInput(ctx, path, part, buf); err != nil {
			return "", err
		}
		d.files = append(d.files, path)
		d.hashes = append(d.hashes, part)
	}
	digest := d.digest(ctx, f)
	if digest == "" {
		return "", errInventory
	}
	return digest, nil
}

func hashInput(ctx context.Context, path string, h hash.Hash, buf []byte) error {
	before, err := os.Lstat(path)
	if err != nil {
		return err
	}
	if !before.Mode().IsRegular() {
		return errInventory
	}
	file, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		return err
	}
	defer func() { _ = file.Close() }()
	current, err := file.Stat()
	if err != nil || !os.SameFile(before, current) {
		return errInventory
	}
	for ctx.Err() == nil {
		n, err := file.Read(buf)
		h.Write(buf[:n])
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return err
		}
	}
	return ctx.Err()
}

type routeProof struct {
	Segment  cachedSegment
	Required bool
	Location string
}

func (o Options) attemptResolver() *cwdResolver {
	r := newCwdResolver(o.State, o.AuthURL, false, "", "", o.Now())
	r.worktrees = o.worktrees
	return r
}

type inputCheck struct {
	resolver *cwdResolver
	digests  map[*routeSessionPlan]string
}

func (sp *routeSessionPlan) currentInput(ctx context.Context, o Options, eid string, check *inputCheck) bool {
	if sp.review == nil {
		return true
	}
	if o.ReviewAllowed == nil || !o.ReviewAllowed() || sp.review.content == "" {
		return false
	}
	var r *cwdResolver
	var digest string
	if check != nil {
		r = check.resolver
		digest = check.digests[sp]
	}
	if digest == "" {
		var err error
		digest, err = sourceDigest(ctx, sp.source, sp.file)
		if err != nil {
			return false
		}
	}
	if digest != sp.review.content {
		return false
	}
	if r == nil {
		r = o.attemptResolver()
	}
	for _, ev := range sp.review.routes {
		seg := ev.Segment.segment(sp.file.SourceSystem, sp.file.SessionID)
		seg.RequiresCheckout = ev.Required
		target, ok, _ := r.resolve(ctx, seg)
		if !ok || target.Project.EnrollmentID != eid || reviewHash(target.Location, target.Checkout, target.recovered) != ev.Location {
			return false
		}
	}
	return len(sp.review.routes) > 0 && o.ReviewAllowed()
}

func (s *fileScan) recordActivity(cwd string, at time.Time) {
	if at.IsZero() || at.UnixNano() <= 0 {
		s.loss = true
		return
	}
	if s.activity == nil {
		s.activity = map[string]int64{}
	}
	s.activity[cwd] = max(s.activity[cwd], at.UnixNano())
}

func (s *fileScan) observeSegment(seg agents.HistorySegment) {
	for _, rl := range seg.NativeLogs.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			for _, lr := range sl.GetLogRecords() {
				s.recordActivity(seg.Cwd, logRecordTime(lr))
			}
		}
	}
	for _, rs := range seg.NativeTraces.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			for _, span := range ss.GetSpans() {
				s.recordActivity(seg.Cwd, spanEndTime(span))
			}
		}
	}
}
