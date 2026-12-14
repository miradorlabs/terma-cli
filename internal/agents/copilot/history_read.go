package copilot

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/pisession"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/gitx"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/session"
)

func (Agent) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	dir, err := copilotSessionsDir()
	if err != nil {
		return err
	}
	return readCopilotHistory(ctx, dir, file, opts, emit)
}

func readCopilotHistory(ctx context.Context, rootPath string, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	if !session.ValidID(file.SessionID) || filepath.Clean(file.Path) != filepath.Join(rootPath, file.SessionID, copilotEventsName) {
		return fs.ErrNotExist
	}
	root, err := openCopilotRoot(rootPath)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	dir, err := openCopilotDir(root, file.SessionID)
	if err != nil {
		return err
	}
	defer func() { _ = dir.Close() }()
	ws, wsInfo, err := readCopilotWorkspace(dir)
	var wsMod time.Time
	switch {
	case errors.Is(err, fs.ErrNotExist):
	case err != nil:
		return err
	case ws.ID != "" && ws.ID != file.SessionID:
		return fs.ErrNotExist
	default:
		wsMod = wsInfo.ModTime()
	}
	chain, _, err := copilotChain(dir, file.SessionID)
	if err != nil {
		return err
	}
	r := newCpReplay(file.SessionID, ws)
	r.scanOnly = opts.ScanOnly || !opts.IncludeSupplemental
	for _, name := range append(chain, copilotEventsName) {
		if err := eachCopilotLine(ctx, dir, name, func(b []byte) {
			if opts.OnLoss != nil && !json.Valid(b) {
				opts.OnLoss()
			}
			r.line(b)
		}); err != nil {
			return err
		}
	}
	return r.build(wsMod, func(s cpSegment) error {
		hs := agents.HistorySegment{SourceSystem: name, SessionID: file.SessionID, Cwd: s.inter.ctx.cwd, FallbackBranch: s.inter.ctx.branch,
			ExpectedOutsideGit: s.inter.ctx.outsideGit, RecordCount: len(s.spans) + len(s.logs)}
		fallback, unverified := copilotFallbackRepo(s.inter.ctx.repo, s.inter.ctx.hostType, s.inter.ctx.repoHost)
		hs.FallbackRepoURL, hs.UnverifiedRepo = fallback, unverified || s.inter.ctx.pending
		if !r.scanOnly {
			hs.NativeTraces = r.traces(s.spans)
			if len(s.logs) > 0 {
				hs.SupplementalLogs = suppLogs(s.logs)
			}
		}
		return emit(hs)
	})
}

func eachCopilotLine(ctx context.Context, dir *os.Root, file string, fn func([]byte)) error {
	f, _, err := openCopilotFile(dir, file)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, over, rerr := pisession.ReadLineBounded(br, copilotLineMax)
		if over {
			return errCopilotLineTooLong
		}
		if line = bytes.TrimSpace(line); len(line) > 0 {
			fn(line)
		}
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				return nil
			}
			return rerr
		}
	}
}

func (r *cpReplay) lineage() (fork bool, err error) {
	if r.detached != "" {
		return false, errCopilotDetached
	}
	if r.forkMsg != "" {
		src, dst, ok := parseForkNotice(r.forkMsg)
		if !ok || dst != r.sessionID || !session.ValidID(src) || src == dst {
			return false, errUnverifiedLineage
		}
		return true, nil
	}
	if r.startSession != "" && r.startSession != r.sessionID {
		return false, errUnverifiedLineage
	}
	return false, nil
}

func parseForkNotice(msg string) (src, dst string, ok bool) {
	rest, ok := strings.CutPrefix(msg, "Forked from ")
	if !ok {
		return "", "", false
	}
	src, rest, ok = parseForkRef(rest)
	if !ok {
		return "", "", false
	}
	if after, found := strings.CutPrefix(rest, " before event "); found {
		i := strings.Index(after, " as ")
		if i <= 0 || strings.ContainsAny(after[:i], " \"") {
			return "", "", false
		}
		rest = after[i:]
	}
	rest, ok = strings.CutPrefix(rest, " as ")
	if !ok {
		return "", "", false
	}
	dst, rest, ok = parseForkRef(rest)
	if !ok || rest != "." {
		return "", "", false
	}
	return src, dst, true
}

func parseForkRef(s string) (id, rest string, ok bool) {
	if strings.HasPrefix(s, `"`) {
		dec := json.NewDecoder(strings.NewReader(s))
		var label string
		if dec.Decode(&label) != nil {
			return "", "", false
		}
		s, ok = strings.CutPrefix(s[dec.InputOffset():], " (")
		end := strings.IndexByte(s, ')')
		if !ok || end <= 0 {
			return "", "", false
		}
		return s[:end], s[end+1:], session.ValidID(s[:end])
	}
	end := strings.IndexAny(s, " .")
	if end <= 0 {
		return "", "", false
	}
	return s[:end], s[end:], session.ValidID(s[:end])
}

func (r *cpReplay) build(wsMod time.Time, emit func(cpSegment) error) error {
	fork, err := r.lineage()
	if err != nil {
		return err
	}
	calls := r.pairCalls()
	r.toolSpans, r.launchKey = map[*cpTool][]byte{}, map[*cpTool]string{}
	for key, s := range r.subs {
		if s.launch != nil {
			r.launchKey[s.launch] = key
		}
	}
	seen := map[string]int{}
	for _, t := range r.toolOrder {
		seen[t.id]++
		key := t.id
		if n := seen[t.id]; n > 1 {
			key += ":dup:" + strconv.Itoa(n)
		}
		r.toolSpans[t] = toolSpanID(r.sessionID, key)
	}
	byInter := map[*cpInteraction]map[string][]cpItem{}
	add := func(in *cpInteraction, scope string, it cpItem) {
		if in == nil {
			return
		}
		if byInter[in] == nil {
			byInter[in] = map[string][]cpItem{}
		}
		byInter[in][scope] = append(byInter[in][scope], it)
	}
	for _, c := range calls {
		add(c.inter, c.scope, cpItem{seq: c.seq, call: c})
	}
	for _, t := range r.toolOrder {
		if t.name != "" {
			add(t.inter, t.scope, cpItem{seq: t.seq, tool: t})
		}
	}
	var lastEnd time.Time
	for i, in := range r.inters {
		e := &cpEncoder{r: r, in: in, children: byInter[in], visited: map[string]bool{}, callKeys: r.callKeys(),
			traceID: cpHash(16, "terma-copilot-trace:", r.sessionID, ":", in.id), invokeID: cpHash(8, "terma-copilot-span:invoke:", r.sessionID, ":", in.id)}
		e.scope("", e.invokeID, "", 0)
		orphans := slices.Sorted(func(yield func(string) bool) {
			for s := range e.children {
				if !e.visited[s] && !yield(s) {
					return
				}
			}
		})
		for _, s := range orphans {
			if !e.visited[s] {
				e.scope(s, e.invokeID, "", 1)
			}
		}
		e.spans = append([]*tracepb.Span{e.invoke()}, e.spans...)
		e.logs = append(e.logs, r.compactionLogsFor(in)...)
		for _, sp := range e.spans {
			lastEnd = later(lastEnd, time.Unix(0, int64(sp.EndTimeUnixNano)))
		}
		if i == len(r.inters)-1 && !fork && strings.TrimSpace(r.ws.Name) != "" && len(r.cwds) == 1 && len(r.repos) <= 1 {
			at := later(later(lastEnd.Add(time.Nanosecond), parseCopilotTime(r.ws.UpdatedAt)), wsMod)
			title := hookrun.TruncateBytes(strings.TrimSpace(r.ws.Name), hookrun.TitleMaxBytes)
			e.logs = append(e.logs, r.suppRecord(semconv.TermaSessionTitleEvent, at,
				kvStr(semconv.TermaEvidenceSourceKey, sourceCopilotWorkspace), kvStr(semconv.TermaSessionTitleKey, title)))
		}
		if err := emit(cpSegment{inter: in, spans: e.spans, logs: e.logs}); err != nil {
			return err
		}
	}
	return nil
}

func (r *cpReplay) callKeys() map[string]int {
	if r.keys == nil {
		r.keys = map[string]int{}
	}
	return r.keys
}

func (e *cpEncoder) invoke() *tracepb.Span {
	in := e.in
	attrs := append(e.common("invoke_agent"), kvStr("gen_ai.provider.name", cmp.Or(e.provider, providerName(nil, e.r.byokProvider))),
		kvStr("github.copilot.agent.type", "builtin"), kvInt("github.copilot.turn_count", int64(e.mainCall)))
	attrs = addStr(attrs, semconv.GenAIRequestModelKey, cmp.Or(e.model, e.r.model))
	if e.cost != nil {
		attrs = append(attrs, kvDouble("github.copilot.cost", *e.cost))
	}
	if e.nano != nil {
		attrs = append(attrs, kvDouble("github.copilot.nano_aiu", *e.nano))
	}
	sp := &tracepb.Span{TraceId: e.traceID, SpanId: e.invokeID, Name: "invoke_agent", Kind: tracepb.Span_SPAN_KIND_INTERNAL, Attributes: attrs}
	end := in.end
	for _, s := range e.spans {
		end = later(end, time.Unix(0, int64(s.EndTimeUnixNano)))
	}
	spanTimes(sp, in.start, end, in.start)
	ev := []*commonpb.KeyValue{kvStr("github.copilot.user.message.interaction_id", in.id)}
	if len(in.prompts) > 0 {
		ev = append(ev, kvStr("github.copilot.user.message.source", cmp.Or(in.prompts[0].source, "user")))
		ev = addStr(ev, "github.copilot.user.message.turn_id", in.prompts[0].turnID)
	}
	sp.Events = []*tracepb.Span_Event{{TimeUnixNano: sp.StartTimeUnixNano, Name: "github.copilot.user.message", Attributes: ev}}
	return sp
}

func (r *cpReplay) suppRecord(event string, at time.Time, extra ...*commonpb.KeyValue) *logspb.LogRecord {
	attrs := []*commonpb.KeyValue{kvStr(semconv.SessionIDKey, r.sessionID), kvStr(semconv.GenAIMainAgentNameKey, name), kvBool(semconv.TermaSessionHistoricalKey, true)}
	return &logspb.LogRecord{TimeUnixNano: nanos(at), ObservedTimeUnixNano: nanos(at), SeverityNumber: logspb.SeverityNumber_SEVERITY_NUMBER_INFO,
		EventName: event, Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: event}}, Attributes: append(attrs, extra...)}
}

func (r *cpReplay) traces(spans []*tracepb.Span) *tracepb.TracesData {
	res := []*commonpb.KeyValue{kvStr("service.name", "github-copilot"), kvStr("service.instance.id", "terma-history:"+r.sessionID), kvBool(semconv.TermaSessionHistoricalKey, true)}
	res = addStr(res, "service.version", r.version)
	if host := strings.ToLower(r.ws.ClientName + " " + r.producer); strings.Contains(host, "vscode") || strings.Contains(host, "agent-host") {
		res = append(res, kvStr("service.namespace", "vscode.agent-host"))
	}
	return &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{Resource: &resourcepb.Resource{Attributes: res},
		ScopeSpans: []*tracepb.ScopeSpans{{Scope: &commonpb.InstrumentationScope{Name: "github.copilot", Version: r.version}, Spans: spans}}}}}
}

func suppLogs(records []*logspb.LogRecord) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{kvStr("service.name", "terma-cli")}},
		ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: "terma-cli"}, LogRecords: records}}}}}
}

func copilotFallbackRepo(repo, hostType, repoHost string) (string, bool) {
	repo = strings.TrimSpace(repo)
	if repo == "" {
		return "", false
	}
	if strings.Contains(repo, "://") {
		if config.Owner(gitx.RepositoryID(repo)) != "" {
			return gitx.NormalizeRemote(repo), false
		}
		return "", true
	}
	if repoHost == "" || strings.Contains(repoHost, "://") || strings.ContainsAny(repoHost, "/\\@ \t\r\n") {
		return "", true
	}
	segs := strings.Split(repo, "/")
	if slices.ContainsFunc(segs, func(s string) bool { return s == "" || s == "." || s == ".." || strings.ContainsAny(s, "\\@ \t\r\n:") }) {
		return "", true
	}
	switch {
	case strings.EqualFold(repoHost, "ssh.dev.azure.com") && len(segs) == 3:
		return "https://ssh.dev.azure.com/v3/" + repo, false
	case (hostType == "ado" || strings.EqualFold(repoHost, "dev.azure.com")) && len(segs) == 3:
		return "https://" + repoHost + "/" + segs[0] + "/" + segs[1] + "/_git/" + segs[2], false
	case len(segs) >= 2:
		return "https://" + repoHost + "/" + repo, false
	}
	return "", true
}
