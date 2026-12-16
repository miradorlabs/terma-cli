package history

import (
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"os"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

type reviewSummary struct {
	activity      int64
	witness, loss bool
	records       int
	chain         [32]byte
}

func (r *reviewSummary) event(at time.Time, attrs []*commonpb.KeyValue, qualifies bool) {
	if !at.IsZero() && at.UnixNano() > 1 {
		r.activity = max(r.activity, at.UnixNano())
	} else if qualifies {
		r.loss = true
	}
	if !qualifies {
		return
	}
	for _, a := range attrs {
		switch a.GetKey() {
		case semconv.SessionIDKey, "conversation.id", "gen_ai.conversation.id":
			if a.GetValue().GetStringValue() != "" {
				r.witness = true
				return
			}
		}
	}
	r.loss = true
}

func sessionEventName(src agents.HistorySource, name string) bool {
	switch name {
	case semconv.TermaAssistantMessageEvent, semconv.TermaUserMessageEvent, semconv.TermaCompactionEvent,
		semconv.TermaModelCallEvent, semconv.TermaModelCallResponseEvent, semconv.TermaToolCallEvent, semconv.TermaToolResultEvent,
		semconv.TermaSubagentStartEvent, semconv.TermaSubagentCallEvent, semconv.TermaSubagentEndEvent:
		return true
	}
	native, ok := src.(agents.HistoryLogWitness)
	return ok && native.HistoryLogWitness(name)
}

func (r *reviewSummary) observe(src agents.HistorySource, p PreparedSegment) {
	for _, rl := range p.Logs.GetResourceLogs() {
		for _, sl := range rl.GetScopeLogs() {
			for _, lr := range sl.GetLogRecords() {
				name := cmp.Or(lr.GetEventName(), lr.GetBody().GetStringValue())
				r.event(logRecordTime(lr), lr.GetAttributes(), sessionEventName(src, name))
			}
		}
	}
	for _, rs := range p.Traces.GetResourceSpans() {
		for _, ss := range rs.GetScopeSpans() {
			for _, sp := range ss.GetSpans() {
				op, _, _ := strings.Cut(sp.GetName(), " ")
				r.event(cmp.Or(spanEndTime(sp), spanStartTime(sp)), sp.GetAttributes(), op == "chat" || op == "execute_tool" || op == "invoke_agent" || op == "generate_content")
			}
		}
	}
}

func reviewHash(values ...any) string {
	b, err := json.Marshal(values)
	if err != nil {
		return ""
	}
	h := sha256.Sum256(b)
	return hex.EncodeToString(h[:])
}

func sourceDigest(ctx context.Context, src agents.HistorySource, f agents.HistoryFile) (string, error) {
	h := sha256.New()
	if _, db := src.(agents.HistorySessionStatter); !db && f.Path != "" {
		buf := make([]byte, 64<<10)
		for _, path := range append([]string{f.Path}, f.ExtraPaths...) {
			if err := ctx.Err(); err != nil {
				return "", err
			}
			prior, err := os.Lstat(path)
			if err != nil {
				return "", err
			}
			if !prior.Mode().IsRegular() {
				return "", errInventory
			}
			file, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
			if err != nil {
				return "", err
			}
			if current, err := file.Stat(); err != nil || !os.SameFile(prior, current) {
				_ = file.Close()
				return "", errInventory
			}
			part := sha256.New()
			for err == nil {
				if err = ctx.Err(); err != nil {
					break
				}
				var n int
				n, err = file.Read(buf)
				part.Write(buf[:n])
			}
			_ = file.Close()
			if !errors.Is(err, io.EOF) {
				return "", err
			}
			h.Write(part.Sum(nil))
		}
	}
	return reviewHash(f.Path, f.ExtraPaths, f.WatchDirs, f.SeenWatchFiles, f.CacheToken, f.SessionID, f.ParentSessionID, f.OneWayParent, h.Sum(nil)), nil
}

func summarizeMember(ctx context.Context, opts Options, project routing.Project, sp *routeSessionPlan, parent string) (reviewSummary, string, error) {
	var r reviewSummary
	before, err := sourceDigest(ctx, sp.source, sp.file)
	if err != nil {
		return r, "", err
	}
	resolver := newCwdResolver(opts.State, opts.AuthURL, false, "", "", opts.Now())
	resolver.worktrees = opts.worktrees
	writer := NewChunkWriter(opts.MaxReqBytes, func(ch Chunk) error {
		r.chain = nextChainHash(r.chain, ch.Path, ch.Body)
		r.records += ch.Records
		return ctx.Err()
	})
	allowed := func(id string) bool { return id != "" && id == parent && sp.allowsParent(id) }
	if parent != "" && !allowed(parent) {
		r.loss = true
	}
	ro := agents.HistoryReadOptions{IncludeSupplemental: true, AdmitPath: resolver.admitPath(project.EnrollmentID), AllowParent: allowed, ParentPresent: allowed, OnLoss: func() { r.loss = true }}
	err = sp.source.ReadHistory(ctx, sp.file, ro, func(seg agents.HistorySegment) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		if seg.RecordCount == 0 {
			return nil
		}
		target, ok := resolver.resolvePlanned(ctx, seg, sp.unknownCwds)
		if !ok || target.Project.EnrollmentID != project.EnrollmentID {
			return nil
		}
		prepared, n := PrepareSegment(seg, opts.Filter, project.Policy, buildStampOptions(opts, target))
		if n == 0 {
			return nil
		}
		r.observe(sp.source, prepared)
		return writer.AddPrepared(prepared)
	})
	if err == nil {
		err = writer.Flush()
	}
	if err != nil {
		return r, "", err
	}
	after, err := sourceDigest(ctx, sp.source, sp.file)
	if err != nil {
		return r, "", err
	}
	if before != after || writer.Dropped() != 0 {
		r.loss = true
	}
	return r, reviewHash(before, r.chain, r.records, r.activity, r.witness, r.loss), nil
}
func hexChain(chain [32]byte) string { return hex.EncodeToString(chain[:]) }
