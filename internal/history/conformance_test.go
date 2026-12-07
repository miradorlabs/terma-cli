package history

import (
	"context"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"hash/crc32"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	commonpb "go.opentelemetry.io/proto/otlp/common/v1"
	logspb "go.opentelemetry.io/proto/otlp/logs/v1"
	resourcepb "go.opentelemetry.io/proto/otlp/resource/v1"
	tracepb "go.opentelemetry.io/proto/otlp/trace/v1"
	"google.golang.org/protobuf/proto"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/builtin"
	"github.com/miradorlabs/terma-cli/internal/delivery"
	"github.com/miradorlabs/terma-cli/internal/relay"
	"github.com/miradorlabs/terma-cli/internal/relay/shape"
	"github.com/miradorlabs/terma-cli/internal/routing"
	"github.com/miradorlabs/terma-cli/internal/semconv"
	"github.com/miradorlabs/terma-cli/internal/sendas"
)

const (
	sigNativeLogs   = "NativeLogs"
	sigNativeTraces = "NativeTraces"
	sigSupplemental = "SupplementalLogs"
)

type conformanceCaps struct {
	signals         []string
	exactPass1Count bool
	sessionKeys     []string
	fork            bool
	forkTitle       bool
	subagent        bool
	parentPresent   bool
	parentLinkKey   string
	admitPath       bool
	filesTouched    bool
	touchedAlso     []string
	multiCwd        bool
	companionCwd    bool
}

type confCall struct {
	session string
	project string
	key     string
	tokens  int64
}

type modelCallSpec struct {
	what  string
	calls func(u *confCapture, sessionOf func(res, attrs []*commonpb.KeyValue) string) ([]confCall, []string)
}

type confSession struct {
	id       string
	prompt   []string
	tool     []string
	fullOnly []string
	never    []string
	tokens   []int64
}

type confFork struct {
	origID, forkID string
	preFork        []string
	preTitle       string
	postFork       []string
	postTokens     []int64
}

type confSubagent struct {
	parentID, childID string
	parentPrompt      string
	brief             string
	child             string
	parentTokens      []int64
	childTokens       int64
	childMarkKey      string
	childMarkValue    string
}

type confSplit struct {
	id      string
	inA     []string
	inB     []string
	nowhere []string
	tokensA []int64
	tokensB []int64
}

type confPaths struct {
	id      string
	args    [][]string
	results [][]string
}

type conformanceDriver struct {
	caps     conformanceCaps
	calls    modelCallSpec
	session  func(e *confEnv, tag, repo string) confSession
	fork     func(e *confEnv, tag string) confFork
	subagent func(e *confEnv, tag string) confSubagent
	split    func(e *confEnv, tag string) confSplit
	edits    func(e *confEnv, tag string, targets []string) string
	paths    func(e *confEnv, tag string, batches [][]string) confPaths
}

type confEnv struct {
	t                   *testing.T
	home                string
	repoA, repoB, repoC string
	now                 time.Time
	src                 agents.HistorySource
	drv                 conformanceDriver
	stateDir            string
}

const (
	confRemoteA = "https://github.com/org-a/app.git"
	confRemoteB = "https://github.com/org-b/secret.git"
	confRemoteC = "https://github.com/org-c/uncollected.git"
)

func newConfEnv(t *testing.T, src agents.HistorySource, drv conformanceDriver) *confEnv {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	for k, v := range map[string]string{
		"HOME": home, "USERPROFILE": home, "XDG_DATA_HOME": filepath.Join(home, ".local", "share"), "XDG_CONFIG_HOME": filepath.Join(home, ".config"),
		"CLAUDE_CONFIG_DIR": filepath.Join(home, ".claude"), "CODEX_HOME": filepath.Join(home, ".codex"), "COPILOT_HOME": filepath.Join(home, ".copilot"),
		"GROK_HOME": filepath.Join(home, ".grok"), "T3CODE_HOME": filepath.Join(home, "t3"),
		"PI_CODING_AGENT_DIR": "", "PI_CONFIG_DIR": "", "PI_CODING_AGENT_SESSION_DIR": "", "OPENCODE_DB": "",
	} {
		t.Setenv(k, v)
	}
	e := &confEnv{t: t, home: home, now: time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC), src: src, drv: drv, stateDir: t.TempDir()}
	e.repoA = e.gitRepo("repo-a", confRemoteA)
	e.repoB = e.gitRepo("repo-b", confRemoteB)
	e.repoC = e.gitRepo("repo-c", confRemoteC)
	return e
}

func (e *confEnv) gitRepo(name, remote string) string {
	e.t.Helper()
	dir := filepath.Join(e.home, name)
	for _, args := range [][]string{{"init", "-q", dir}, {"-C", dir, "remote", "add", "origin", remote}} {
		if out, err := exec.Command("git", args...).CombinedOutput(); err != nil {
			e.t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	return dir
}

func (e *confEnv) write(path, body string) {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		e.t.Fatal(err)
	}
	old := e.now.Add(-24 * time.Hour)
	if err := os.Chtimes(path, old, old); err != nil {
		e.t.Fatal(err)
	}
}

func (e *confEnv) symlink(target, link string) bool {
	e.t.Helper()
	if err := os.MkdirAll(filepath.Dir(link), 0o755); err != nil {
		e.t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		if runtime.GOOS != "windows" {
			e.t.Fatalf("symlink %s -> %s: %v", link, target, err)
		}
		return false
	}
	return true
}

func (e *confEnv) sessionOf(res, attrs []*commonpb.KeyValue) string {
	keys := e.drv.caps.sessionKeys
	if len(keys) == 0 {
		keys = []string{semconv.SessionIDKey}
	}
	for _, k := range keys {
		if v, ok := confAttr(attrs, k); ok && v != "" {
			return v
		}
		if v, ok := confAttr(res, k); ok && v != "" {
			return v
		}
	}
	return ""
}

func confAttr(attrs []*commonpb.KeyValue, key string) (string, bool) {
	for _, kv := range attrs {
		if kv.GetKey() != key {
			continue
		}
		switch v := kv.GetValue().GetValue().(type) {
		case *commonpb.AnyValue_StringValue:
			return v.StringValue, true
		case *commonpb.AnyValue_IntValue:
			return strconv.FormatInt(v.IntValue, 10), true
		case *commonpb.AnyValue_DoubleValue:
			return strconv.FormatFloat(v.DoubleValue, 'f', -1, 64), true
		case *commonpb.AnyValue_BoolValue:
			return strconv.FormatBool(v.BoolValue), true
		default:
			b, _ := proto.Marshal(kv.GetValue())
			return string(b), true
		}
	}
	return "", false
}

func confEventName(lr *logspb.LogRecord) string {
	if lr.GetEventName() != "" {
		return lr.GetEventName()
	}
	v, _ := confAttr(lr.GetAttributes(), "event.name")
	return v
}

type confReq struct {
	project string
	raw     []byte
	logs    *logspb.LogsData
	traces  *tracepb.TracesData
}

type confCapture struct {
	mu   sync.Mutex
	reqs []confReq
	srv  *httptest.Server
}

func newConfCapture(t *testing.T) *confCapture {
	c := &confCapture{}
	c.srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		r := confReq{project: req.Header.Get(sendas.ProjectHeader), raw: b}
		switch req.URL.Path {
		case otlpLogsPath:
			r.logs = &logspb.LogsData{}
			if err := proto.Unmarshal(b, r.logs); err != nil {
				t.Errorf("logs do not decode: %v", err)
			}
		case otlpTracesPath:
			r.traces = &tracepb.TracesData{}
			if err := proto.Unmarshal(b, r.traces); err != nil {
				t.Errorf("traces do not decode: %v", err)
			}
		}
		c.mu.Lock()
		c.reqs = append(c.reqs, r)
		c.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(c.srv.Close)
	return c
}

func (c *confCapture) raw(project string) string {
	c.mu.Lock()
	defer c.mu.Unlock()
	var sb strings.Builder
	for _, r := range c.reqs {
		if project == "" || r.project == project {
			sb.Write(r.raw)
			sb.WriteByte('\n')
		}
	}
	return sb.String()
}

func (c *confCapture) byProject() map[string]string {
	c.mu.Lock()
	defer c.mu.Unlock()
	out := map[string]string{}
	for _, r := range c.reqs {
		out[r.project] += string(r.raw) + "\n"
	}
	return out
}

type confRec struct {
	project string
	session string
	res     []*commonpb.KeyValue
	attrs   []*commonpb.KeyValue
	log     *logspb.LogRecord
	span    *tracepb.Span
}

func (r confRec) bytes() string {
	var b []byte
	if r.log != nil {
		b, _ = proto.Marshal(r.log)
	} else {
		b, _ = proto.Marshal(r.span)
	}
	return string(b)
}

func confRecords(logs []*logspb.LogsData, traces []*tracepb.TracesData, project, session string) []confRec {
	var out []confRec
	for _, ld := range logs {
		for _, rl := range ld.GetResourceLogs() {
			for _, sl := range rl.GetScopeLogs() {
				for _, lr := range sl.GetLogRecords() {
					out = append(out, confRec{project: project, session: session, res: rl.GetResource().GetAttributes(), attrs: lr.GetAttributes(), log: lr})
				}
			}
		}
	}
	for _, td := range traces {
		for _, rs := range td.GetResourceSpans() {
			for _, ss := range rs.GetScopeSpans() {
				for _, sp := range ss.GetSpans() {
					out = append(out, confRec{project: project, session: session, res: rs.GetResource().GetAttributes(), attrs: sp.GetAttributes(), span: sp})
				}
			}
		}
	}
	return out
}

func (c *confCapture) records() []confRec {
	c.mu.Lock()
	defer c.mu.Unlock()
	var out []confRec
	for _, r := range c.reqs {
		var logs []*logspb.LogsData
		var traces []*tracepb.TracesData
		if r.logs != nil {
			logs = append(logs, r.logs)
		}
		if r.traces != nil {
			traces = append(traces, r.traces)
		}
		out = append(out, confRecords(logs, traces, r.project, "")...)
	}
	return out
}

func confFilter() *relay.ContentFilter {
	return relay.NewContentFilter(builtin.Agents("").With[shape.Capturer]())
}

func (e *confEnv) upload(st routing.State, consent []string) *confCapture {
	e.t.Helper()
	c := newConfCapture(e.t)
	opts := uploadOpts(e.stateDir, st, c.srv, e.now, e.src)
	opts.Filter = confFilter()
	opts.ConsentFor = selectedAgents(consent...)
	opts.Transport.Compress = false
	if _, err := Upload(context.Background(), opts); err != nil {
		e.t.Fatal(err)
	}
	return c
}

func (e *confEnv) discover() []agents.HistoryFile {
	e.t.Helper()
	files, err := e.src.DiscoverHistory(context.Background(), agents.HistoryDiscoverOptions{Since: e.now.Add(-90 * 24 * time.Hour), Now: e.now, ActiveWindow: time.Hour})
	if err != nil {
		e.t.Fatal(err)
	}
	return files
}

func (e *confEnv) read(f agents.HistoryFile, supplemental bool, admit func(cwd, target string, isDir bool) bool, parentPresent func(string) bool) []agents.HistorySegment {
	e.t.Helper()
	var segs []agents.HistorySegment
	err := e.src.ReadHistory(context.Background(), f, agents.HistoryReadOptions{IncludeSupplemental: supplemental, AdmitPath: admit, ParentPresent: parentPresent}, func(s agents.HistorySegment) error {
		segs = append(segs, s)
		return nil
	})
	if err != nil {
		e.t.Fatal(err)
	}
	return segs
}

func (e *confEnv) readAll(supplemental bool, admit func(cwd, target string, isDir bool) bool, parentPresent func(string) bool) []agents.HistorySegment {
	var out []agents.HistorySegment
	for _, f := range e.discover() {
		out = append(out, e.read(f, supplemental, admit, parentPresent)...)
	}
	return out
}

func (e *confEnv) admitA() func(cwd, target string, isDir bool) bool {
	st := singleProjectRoutingState(e.now, "acc1", "org-a", "project-a", "github.com/org-a/app", true, true)
	return newCwdResolver(st, "https://auth.example.com", false, "", "", e.now).admitPath("enr-project-a")
}

func segRecords(segs []agents.HistorySegment) []confRec {
	var out []confRec
	for _, s := range segs {
		var logs []*logspb.LogsData
		var traces []*tracepb.TracesData
		if s.NativeLogs != nil {
			logs = append(logs, s.NativeLogs)
		}
		if s.SupplementalLogs != nil {
			logs = append(logs, s.SupplementalLogs)
		}
		if s.NativeTraces != nil {
			traces = append(traces, s.NativeTraces)
		}
		out = append(out, confRecords(logs, traces, "", s.SessionID)...)
	}
	return out
}

func segBytes(segs []agents.HistorySegment) string {
	var sb strings.Builder
	for _, r := range segRecords(segs) {
		sb.WriteString(r.bytes())
		for _, kv := range r.res {
			b, _ := proto.Marshal(kv)
			sb.Write(b)
		}
	}
	return sb.String()
}

func conformanceRoutingState(now time.Time) routing.State {
	st := twoOrgState(now, true)
	st.Projects = slices.DeleteFunc(st.Projects, func(p routing.Project) bool { return p.EnrollmentID == "enr-a" })
	return st
}

func conformanceDropRoutingState(now time.Time) routing.State {
	st := twoOrgState(now, false)
	st.Projects = slices.DeleteFunc(st.Projects, func(p routing.Project) bool { return p.EnrollmentID == "enr-b" })
	return st
}

func checkConformanceRegistry(sources []string, drivers map[string]conformanceDriver) []string {
	var out []string
	for _, s := range sources {
		d, ok := drivers[s]
		switch {
		case !ok:
			out = append(out, s+": registered history source has no conformance driver")
			continue
		case len(d.caps.signals) == 0:
			out = append(out, s+": driver declares no expected signals")
		case d.calls.calls == nil || d.calls.what == "":
			out = append(out, s+": driver has no model-call spec")
		case d.session == nil:
			out = append(out, s+": driver has no session fixture")
		}
		for name, missing := range map[string]bool{"fork": d.caps.fork && d.fork == nil, "subagent": d.caps.subagent && d.subagent == nil, "split": (d.caps.multiCwd || d.caps.companionCwd) && d.split == nil, "edits": d.caps.filesTouched && d.edits == nil, "paths": d.caps.admitPath && d.paths == nil} {
			if missing {
				out = append(out, s+": capability "+name+" declared without a fixture")
			}
		}
	}
	for name := range drivers {
		if !slices.Contains(sources, name) {
			out = append(out, name+": stale conformance driver for an unregistered source")
		}
	}
	sort.Strings(out)
	return out
}

func checkPassContract(caps conformanceCaps, files []agents.HistoryFile, p1, p2 []agents.HistorySegment) []string {
	var out []string
	cwds := func(segs []agents.HistorySegment) []string {
		var c []string
		for _, s := range segs {
			if s.Cwd != "" && !slices.Contains(c, s.Cwd) {
				c = append(c, s.Cwd)
			}
		}
		slices.Sort(c)
		return c
	}
	if !slices.Equal(cwds(p1), cwds(p2)) || len(cwds(p2)) == 0 {
		out = append(out, "pass 1 cwds "+strings.Join(cwds(p1), ",")+" differ from pass 2 cwds "+strings.Join(cwds(p2), ","))
	}
	t1, t2 := 0, 0
	for _, s := range p1 {
		if s.SupplementalLogs != nil {
			out = append(out, "pass 1 emitted supplemental logs")
		}
		t1 += s.RecordCount
	}
	signals := map[string]bool{}
	for _, s := range p2 {
		logs, spans, supp := 0, 0, 0
		if s.NativeLogs != nil {
			logs = countLogs(s.NativeLogs)
		}
		if s.NativeTraces != nil {
			spans = countTraces(s.NativeTraces)
		}
		if s.SupplementalLogs != nil {
			supp = countLogs(s.SupplementalLogs)
		}
		signals[sigNativeLogs] = signals[sigNativeLogs] || logs > 0
		signals[sigNativeTraces] = signals[sigNativeTraces] || spans > 0
		signals[sigSupplemental] = signals[sigSupplemental] || supp > 0
		if s.RecordCount != logs+spans+supp {
			out = append(out, "pass 2 segment record count "+strconv.Itoa(s.RecordCount)+" != decoded "+strconv.Itoa(logs+spans+supp))
		}
		t2 += s.RecordCount
		for _, r := range segRecords([]agents.HistorySegment{s}) {
			if r.log != nil && confEventName(r.log) == semconv.TermaFilesTouchedEvent && !caps.filesTouched {
				out = append(out, "terma.files.touched emitted without the filesTouched capability")
			}
		}
	}
	switch {
	case t2 == 0:
		out = append(out, "pass 2 emitted no records")
	case caps.exactPass1Count && t1 != t2:
		out = append(out, "pass 1 counted "+strconv.Itoa(t1)+", pass 2 "+strconv.Itoa(t2))
	case !caps.exactPass1Count && (t1 > t2 || t1 == 0):
		out = append(out, "pass 1 counted "+strconv.Itoa(t1)+" against pass 2 "+strconv.Itoa(t2))
	}
	for _, sig := range []string{sigNativeLogs, sigNativeTraces, sigSupplemental} {
		if want := slices.Contains(caps.signals, sig); want != signals[sig] {
			out = append(out, sig+" declared "+strconv.FormatBool(want)+" but emitted "+strconv.FormatBool(signals[sig]))
		}
	}
	for _, f := range files {
		if f.ParentSessionID != "" && !caps.fork && !caps.subagent {
			out = append(out, f.SessionID+": ParentSessionID set without fork or subagent capability")
		}
		if f.OneWayParent && !caps.fork {
			out = append(out, f.SessionID+": OneWayParent set without fork capability")
		}
	}
	return out
}

var (
	confSemconvOnce sync.Once
	confSemconvKeys map[string]bool
)

func semconvKeys() map[string]bool {
	confSemconvOnce.Do(func() {
		confSemconvKeys = map[string]bool{}
		f, err := parser.ParseFile(token.NewFileSet(), filepath.Join("..", "semconv", "semconv.go"), nil, 0)
		if err != nil {
			return
		}
		ast.Inspect(f, func(n ast.Node) bool {
			vs, ok := n.(*ast.ValueSpec)
			if !ok {
				return true
			}
			for i, name := range vs.Names {
				if !strings.HasSuffix(name.Name, "Key") || i >= len(vs.Values) {
					continue
				}
				if lit, ok := vs.Values[i].(*ast.BasicLit); ok && lit.Kind == token.STRING {
					if v, err := strconv.Unquote(lit.Value); err == nil {
						confSemconvKeys[v] = true
					}
				}
			}
			return true
		})
	})
	return confSemconvKeys
}

var (
	confPromptKeys = []string{semconv.TermaMessageTextKey, semconv.TermaMessageTruncatedKey, semconv.TermaSessionTitleKey}
	confToolKeys   = []string{semconv.GenAIToolCallArgumentsKey, semconv.GenAIToolCallResultKey, semconv.TermaApprovalReasonKey, semconv.TermaRepositoryRootKey, semconv.TermaWorkingDirectoryKey}
)

func confProbe(attrs []*commonpb.KeyValue) {
	for _, kv := range attrs {
		if kv.GetKey() == "event.name" {
			continue
		}
		switch kv.GetValue().GetValue().(type) {
		case *commonpb.AnyValue_StringValue, *commonpb.AnyValue_BytesValue, *commonpb.AnyValue_ArrayValue, *commonpb.AnyValue_KvlistValue:
			kv.Value = &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "probe-text"}}
		}
	}
}

func checkAttributeClassification(filter *relay.ContentFilter, segs []agents.HistorySegment) []string {
	seen := map[string]bool{}
	var out []string
	add := func(s string) {
		if !seen[s] {
			seen[s] = true
			out = append(out, s)
		}
	}
	modes := []struct {
		name           string
		prompts, tools bool
	}{{"metadata_only", false, false}, {"prompts_only", true, false}, {"tools_only", false, true}}
	for _, s := range segs {
		if s.NativeLogs != nil {
			for _, m := range modes {
				_, unc := filter.FilterLogs(proto.CloneOf(s.NativeLogs), m.prompts, m.tools)
				for k := range unc {
					add("native logs " + m.name + ": unclassified " + k)
				}
			}
			probe := proto.CloneOf(s.NativeLogs)
			for _, rl := range probe.GetResourceLogs() {
				confProbe(rl.GetResource().GetAttributes())
				for _, sl := range rl.GetScopeLogs() {
					confProbe(sl.GetScope().GetAttributes())
					for _, lr := range sl.GetLogRecords() {
						confProbe(lr.GetAttributes())
					}
				}
			}
			_, unc := filter.FilterLogs(probe, false, false)
			for k := range unc {
				add("native logs probe: unclassified text key " + k)
			}
		}
		if s.NativeTraces != nil {
			for _, m := range modes {
				_, unc := filter.FilterTraces(proto.CloneOf(s.NativeTraces), m.prompts, m.tools)
				for k := range unc {
					add("native traces " + m.name + ": unclassified " + k)
				}
			}
			probe := proto.CloneOf(s.NativeTraces)
			for _, rs := range probe.GetResourceSpans() {
				confProbe(rs.GetResource().GetAttributes())
				for _, ss := range rs.GetScopeSpans() {
					confProbe(ss.GetScope().GetAttributes())
					for _, sp := range ss.GetSpans() {
						confProbe(sp.GetAttributes())
						for _, ev := range sp.GetEvents() {
							confProbe(ev.GetAttributes())
						}
					}
				}
			}
			_, unc := filter.FilterTraces(probe, false, false)
			for k := range unc {
				add("native traces probe: unclassified text key " + k)
			}
		}
		if s.SupplementalLogs != nil {
			for _, msg := range checkSupplementalClassification(s.SupplementalLogs) {
				add(msg)
			}
		}
	}
	sort.Strings(out)
	return out
}

func checkSupplementalClassification(ld *logspb.LogsData) []string {
	var out []string
	known := semconvKeys()
	always := func() bool { return true }
	for _, rl := range ld.GetResourceLogs() {
		for _, kv := range rl.GetResource().GetAttributes() {
			if !known[kv.GetKey()] || kv.GetKey() == semconv.UserEmailKey || slices.Contains(confPromptKeys, kv.GetKey()) || slices.Contains(confToolKeys, kv.GetKey()) {
				out = append(out, "supplemental resource: unexpected key "+kv.GetKey())
			}
		}
		for _, sl := range rl.GetScopeLogs() {
			for _, kv := range sl.GetScope().GetAttributes() {
				out = append(out, "supplemental scope: unexpected key "+kv.GetKey())
			}
			for _, lr := range sl.GetLogRecords() {
				name := lr.GetEventName()
				if !delivery.ClassifyEventContent(name, true, false, always).Keep && !delivery.ClassifyEventContent(name, false, true, always).Keep {
					out = append(out, "supplemental "+name+": event unknown to ClassifyEventContent")
				}
				for _, kv := range lr.GetAttributes() {
					key := kv.GetKey()
					if !known[key] {
						out = append(out, "supplemental "+name+": key "+key+" is not a semconv key")
						continue
					}
					for _, m := range []struct {
						prompts, tools bool
						forbid         []string
					}{{false, false, slices.Concat(confPromptKeys, confToolKeys, []string{semconv.UserEmailKey})}, {true, false, slices.Concat(confToolKeys, []string{semconv.UserEmailKey})}, {false, true, slices.Concat(confPromptKeys, []string{semconv.UserEmailKey})}} {
						if !slices.Contains(m.forbid, key) {
							continue
						}
						rule := delivery.ClassifyEventContent(name, m.prompts, m.tools, always)
						stamped := !m.tools && name != semconv.TermaFilesTouchedEvent && (key == semconv.TermaRepositoryRootKey || key == semconv.TermaWorkingDirectoryKey)
						if rule.Keep && !slices.Contains(rule.StripKeys, key) && !stamped {
							out = append(out, "supplemental "+name+": content key "+key+" survives prompts="+strconv.FormatBool(m.prompts)+" tools="+strconv.FormatBool(m.tools))
						}
					}
				}
			}
		}
	}
	return out
}

type confMode struct {
	name           string
	prompts, tools bool
}

var confModes = []confMode{{"full", true, true}, {"metadata_only", false, false}, {"prompts_only", true, false}, {"tools_only", false, true}}

func checkUploadedCanaries(m confMode, raw string, s confSession, tag string) []string {
	var out []string
	if len(s.prompt) == 0 || len(s.tool) == 0 {
		out = append(out, "session fixture declares no prompt or no tool canary")
	}
	if !m.prompts && !m.tools && strings.Contains(raw, "CNRY"+tag) {
		out = append(out, m.name+": a CNRY"+tag+" canary reached the upload")
	}
	expect := func(kind string, canaries []string, want bool) {
		for _, c := range canaries {
			if strings.Contains(raw, c) != want {
				out = append(out, m.name+": "+kind+" canary "+c+" present="+strconv.FormatBool(!want))
			}
		}
	}
	expect("prompt", s.prompt, m.prompts)
	expect("tool", s.tool, m.tools)
	expect("full-only", s.fullOnly, m.prompts && m.tools)
	expect("never-uploaded", s.never, false)
	return out
}

func checkHistoricalAndPresent(recs []confRec) []string {
	if len(recs) == 0 {
		return []string{"no records uploaded"}
	}
	var out []string
	for _, r := range recs {
		rv, _ := confAttr(r.res, semconv.TermaSessionHistoricalKey)
		v, _ := confAttr(r.attrs, semconv.TermaSessionHistoricalKey)
		if rv != "true" || v != "true" {
			out = append(out, "record without terma.session.historical=true")
			break
		}
	}
	return out
}

func checkModelCallUniqueness(calls []confCall, specViolations []string, session string, want []int64) []string {
	out := slices.Clone(specViolations)
	if len(want) == 0 {
		out = append(out, "fixture expects no model calls")
	}
	seen := map[string]bool{}
	var got []int64
	for _, c := range calls {
		if c.session != session {
			continue
		}
		if c.key == "" {
			out = append(out, "model call with a blank consumer key")
			continue
		}
		if seen[c.key] {
			out = append(out, "duplicate consumer model-call key "+c.key)
		}
		seen[c.key] = true
		got = append(got, c.tokens)
	}
	slices.Sort(got)
	w := slices.Sorted(slices.Values(want))
	if !slices.Equal(got, w) {
		out = append(out, "model-call output tokens "+confInts(got)+" want "+confInts(w))
	}
	return out
}

func confInts(v []int64) string {
	var s []string
	for _, n := range v {
		s = append(s, strconv.FormatInt(n, 10))
	}
	return "[" + strings.Join(s, ",") + "]"
}

func checkForkConservation(raw string, calls []confCall, f confFork, title bool) []string {
	out := checkModelCallUniqueness(calls, nil, f.forkID, f.postTokens)
	for _, c := range calls {
		if c.session == f.origID {
			out = append(out, "parent model call "+c.key+" uploaded although the parent was already done")
		}
	}
	for _, c := range f.postFork {
		if !strings.Contains(raw, c) {
			out = append(out, "post-fork canary "+c+" missing")
		}
	}
	for _, c := range f.preFork {
		if strings.Contains(raw, c) {
			out = append(out, "pre-fork canary "+c+" re-uploaded under the fork")
		}
	}
	if title && f.preTitle != "" && strings.Contains(raw, f.preTitle) {
		out = append(out, "pre-fork title "+f.preTitle+" re-uploaded under the fork")
	}
	return out
}

func checkSubagentAttribution(full, promptsOnly []confRec, calls []confCall, sessionOf func(res, attrs []*commonpb.KeyValue) string, s confSubagent) []string {
	var out []string
	if !slices.ContainsFunc(calls, func(c confCall) bool { return c.session == s.childID && c.key != "" && c.tokens == s.childTokens }) {
		out = append(out, "child model call with "+strconv.FormatInt(s.childTokens, 10)+" output tokens missing under "+s.childID)
	}
	if len(s.parentTokens) == 0 {
		out = append(out, "subagent fixture declares no parent model calls")
	}
	want := map[string][]int64{s.parentID: s.parentTokens, s.childID: {s.childTokens}}
	if s.parentID == s.childID {
		want = map[string][]int64{s.parentID: append(slices.Clone(s.parentTokens), s.childTokens)}
	}
	for session, tokens := range want {
		for _, v := range checkModelCallUniqueness(calls, nil, session, tokens) {
			out = append(out, "session "+session+": "+v)
		}
	}
	owner := map[string]string{}
	for _, c := range calls {
		if _, ok := want[c.session]; !ok {
			out = append(out, "model call "+c.key+" under unexpected session \""+c.session+"\"")
		}
		if o, dup := owner[c.key]; dup && c.key != "" && o != c.session {
			out = append(out, "consumer model-call key "+c.key+" shared by sessions "+o+" and "+c.session)
		}
		owner[c.key] = c.session
	}
	if s.parentID == s.childID {
		if s.childMarkKey == "" {
			out = append(out, "shared-session subagent fixture declares no child marker")
		}
		for _, r := range full {
			if !strings.Contains(r.bytes(), s.child) {
				continue
			}
			v, ok := confAttr(r.attrs, s.childMarkKey)
			if !ok {
				v, _ = confAttr(r.res, s.childMarkKey)
			}
			if v != s.childMarkValue {
				out = append(out, "child canary "+s.child+" on a record without "+s.childMarkKey+"="+s.childMarkValue)
			}
		}
	}
	if s.parentID != s.childID && slices.ContainsFunc(full, func(r confRec) bool {
		return sessionOf(r.res, r.attrs) == s.parentID && strings.Contains(r.bytes(), s.child)
	}) {
		out = append(out, "child canary "+s.child+" duplicated onto the parent session")
	}
	for c, session := range map[string]string{s.parentPrompt: s.parentID, s.child: s.childID} {
		if !slices.ContainsFunc(full, func(r confRec) bool {
			return sessionOf(r.res, r.attrs) == session && strings.Contains(r.bytes(), c)
		}) {
			out = append(out, "no "+session+" record carries "+c)
		}
	}
	for _, r := range promptsOnly {
		if sessionOf(r.res, r.attrs) == s.parentID && strings.Contains(r.bytes(), s.brief) {
			out = append(out, "subagent brief emitted as a prompt on the parent session")
		}
	}
	return out
}

func checkParentLink(recs []confRec, sessionOf func(res, attrs []*commonpb.KeyValue) string, key, childID, parentID string, want bool) []string {
	found := false
	for _, r := range recs {
		if r.session != childID && (sessionOf == nil || sessionOf(r.res, r.attrs) != childID) {
			continue
		}
		v, ok := confAttr(r.attrs, key)
		if !ok {
			v, ok = confAttr(r.res, key)
		}
		if ok && v == parentID {
			found = true
		} else if ok {
			return []string{"child carries " + key + "=" + v + ", want " + parentID}
		}
	}
	switch {
	case want && !found:
		return []string{"child " + childID + " lost its parent link " + key}
	case !want && found:
		return []string{"child " + childID + " carries parent link " + key + " without a present parent"}
	}
	return nil
}

func checkRoutedSessions(recs []confRec, sessionOf func(res, attrs []*commonpb.KeyValue) string, want map[string]string, dropped []string) []string {
	var out []string
	got := map[string]bool{}
	for _, r := range recs {
		sid := sessionOf(r.res, r.attrs)
		if slices.Contains(dropped, sid) {
			out = append(out, "dropped session "+sid+" uploaded to "+r.project)
		}
		p, ok := want[sid]
		switch {
		case ok && p != r.project:
			out = append(out, "session "+sid+" uploaded to "+r.project+", want "+p)
		case !ok && !slices.Contains(dropped, sid):
			out = append(out, "record of unexpected session \""+sid+"\" uploaded to "+r.project)
		}
		got[sid] = got[sid] || ok
	}
	for sid, p := range want {
		if !got[sid] {
			out = append(out, "session "+sid+" never reached "+p)
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func checkRoutedCalls(calls []confCall, want map[string][]int64) []string {
	var out []string
	got := map[string][]int64{}
	seen := map[string]string{}
	for _, c := range calls {
		if _, ok := want[c.project]; !ok {
			out = append(out, "model call "+c.key+" uploaded to unexpected project \""+c.project+"\"")
			continue
		}
		switch p, dup := seen[c.key]; {
		case c.key == "":
			out = append(out, "model call with a blank consumer key in "+c.project)
		case dup:
			out = append(out, "model call "+c.key+" uploaded to "+p+" and "+c.project)
		}
		seen[c.key] = c.project
		got[c.project] = append(got[c.project], c.tokens)
	}
	for project, tokens := range want {
		if len(tokens) == 0 {
			out = append(out, "fixture expects no model calls in "+project)
		}
		g := slices.Sorted(slices.Values(got[project]))
		w := slices.Sorted(slices.Values(tokens))
		if !slices.Equal(g, w) {
			out = append(out, project+" model-call output tokens "+confInts(g)+" want "+confInts(w))
		}
	}
	sort.Strings(out)
	return out
}

func checkRouted(byProject map[string]string, want map[string][]string, nowhere []string) []string {
	var out []string
	for project, canaries := range want {
		for _, c := range canaries {
			for p, raw := range byProject {
				if has := strings.Contains(raw, c); has != (p == project) {
					out = append(out, c+" present in "+p+"="+strconv.FormatBool(has))
				}
			}
			if !strings.Contains(byProject[project], c) {
				out = append(out, c+" missing from "+project)
			}
		}
	}
	for _, c := range nowhere {
		for p, raw := range byProject {
			if strings.Contains(raw, c) {
				out = append(out, c+" leaked to "+p)
			}
		}
	}
	sort.Strings(out)
	return slices.Compact(out)
}

func checkFilesTouchedRecords(recs []confRec, want []string) []string {
	var got []string
	for _, r := range recs {
		if r.log == nil || confEventName(r.log) != semconv.TermaFilesTouchedEvent {
			continue
		}
		for _, kv := range r.attrs {
			if kv.GetKey() != semconv.TermaFilesPathsKey {
				continue
			}
			for _, v := range kv.GetValue().GetArrayValue().GetValues() {
				if !slices.Contains(got, v.GetStringValue()) {
					got = append(got, v.GetStringValue())
				}
			}
		}
	}
	slices.Sort(got)
	if !slices.Equal(got, want) {
		return []string{"terma.files.paths = [" + strings.Join(got, ",") + "], want [" + strings.Join(want, ",") + "]"}
	}
	return nil
}

func confID(tag string, n int) string {
	return fmt.Sprintf("%08x-0000-4000-8000-%012x", crc32.ChecksumIEEE([]byte(tag)), n)
}

func logCallSpec(what, event, tokenKey string, idKeys ...string) modelCallSpec {
	return modelCallSpec{what: what, calls: func(u *confCapture, sessionOf func(res, attrs []*commonpb.KeyValue) string) ([]confCall, []string) {
		var calls []confCall
		for _, r := range u.records() {
			if r.log == nil || confEventName(r.log) != event {
				continue
			}
			id := ""
			for _, k := range idKeys {
				if v, ok := confAttr(r.attrs, k); ok && v != "" {
					id = v
					break
				}
			}
			tok, _ := confAttr(r.attrs, tokenKey)
			n, _ := strconv.ParseInt(tok, 10, 64)
			sid := sessionOf(r.res, r.attrs)
			key := ""
			if sid != "" && id != "" {
				key = sid + "|" + id
			}
			calls = append(calls, confCall{session: sid, project: r.project, key: key, tokens: n})
		}
		return calls, nil
	}}
}

func spanCallSpec(what string, match func(*tracepb.Span) bool, idKey string) modelCallSpec {
	return modelCallSpec{what: what, calls: func(u *confCapture, sessionOf func(res, attrs []*commonpb.KeyValue) string) ([]confCall, []string) {
		return spanCalls(u.records(), sessionOf, match, idKey), nil
	}}
}

func spanCalls(recs []confRec, sessionOf func(res, attrs []*commonpb.KeyValue) string, match func(*tracepb.Span) bool, idKey string) []confCall {
	var calls []confCall
	for _, r := range recs {
		if r.span == nil || !match(r.span) {
			continue
		}
		sid := sessionOf(r.res, r.attrs)
		id := ""
		if idKey == "" {
			if len(r.span.GetTraceId()) > 0 && len(r.span.GetSpanId()) > 0 {
				id = string(r.span.GetTraceId()) + ":" + string(r.span.GetSpanId())
			}
		} else {
			id, _ = confAttr(r.attrs, idKey)
		}
		tok, _ := confAttr(r.attrs, semconv.GenAIUsageOutputTokensKey)
		n, _ := strconv.ParseInt(tok, 10, 64)
		key := ""
		if sid != "" && id != "" {
			key = sid + "|" + id
		}
		calls = append(calls, confCall{session: sid, project: r.project, key: key, tokens: n})
	}
	return calls
}

func historySources(t *testing.T) (*agents.Registry, []agents.HistorySource) {
	t.Helper()
	reg := builtin.Agents("")
	return reg, reg.With[agents.HistorySource]()
}

func TestHistoryConformanceCoversAllRegisteredSources(t *testing.T) {
	_, srcs := historySources(t)
	var names []string
	for _, s := range srcs {
		names = append(names, s.Name())
	}
	if len(names) < 9 {
		t.Fatalf("only %d registered history sources: %v", len(names), names)
	}
	for _, v := range checkConformanceRegistry(names, conformanceDrivers()) {
		t.Error(v)
	}
}

func confReport(t *testing.T, what string, violations []string) {
	t.Helper()
	for _, v := range violations {
		t.Errorf("%s: %s", what, v)
	}
}

func TestHistoryConformance(t *testing.T) {
	reg, srcs := historySources(t)
	drivers := conformanceDrivers()
	for _, src := range srcs {
		drv, ok := drivers[src.Name()]
		if !ok {
			t.Errorf("%s: no conformance driver", src.Name())
			continue
		}
		t.Run(src.Name(), func(t *testing.T) {
			if runtime.GOOS == "windows" && !reg.IsSupported(src.Name()) {
				t.Skip("unsupported on windows")
			}
			runConformance(t, src, drv)
		})
	}
}

func runConformance(t *testing.T, src agents.HistorySource, drv conformanceDriver) {
	name := src.Name()
	t.Run("ContentPolicyCanaries", func(t *testing.T) {
		e := newConfEnv(t, src, drv)
		s := drv.session(e, "CP", e.repoA)
		files := e.discover()
		admit := e.admitA()
		var p1, p2 []agents.HistorySegment
		for _, f := range files {
			p1 = append(p1, e.read(f, false, admit, func(string) bool { return true })...)
			p2 = append(p2, e.read(f, true, admit, func(string) bool { return true })...)
		}
		confReport(t, "pass contract", checkPassContract(drv.caps, files, p1, p2))
		confReport(t, "classification", checkAttributeClassification(confFilter(), p2))
		for _, m := range confModes {
			st := singleProjectRoutingState(e.now, "acc1", "org-a", "project-a", "github.com/org-a/app", m.prompts, m.tools)
			e.stateDir = t.TempDir()
			c := e.upload(st, []string{name})
			confReport(t, m.name, checkHistoricalAndPresent(c.records()))
			confReport(t, "canaries", checkUploadedCanaries(m, c.raw(""), s, "CP"))
		}
		e.stateDir = t.TempDir()
		c := e.upload(singleProjectRoutingState(e.now, "acc1", "org-a", "project-a", "github.com/org-a/app", true, true), nil)
		if n := len(c.records()); n != 0 {
			t.Errorf("unselected agent uploaded %d records", n)
		}
	})
	t.Run("ModelCallUniqueness", func(t *testing.T) {
		e := newConfEnv(t, src, drv)
		s := drv.session(e, "MC", e.repoA)
		c := e.upload(conformanceRoutingState(e.now), []string{name})
		calls, bad := drv.calls.calls(c, e.sessionOf)
		confReport(t, drv.calls.what, checkModelCallUniqueness(calls, bad, s.id, s.tokens))
	})
	t.Run("WholeSessionRouting", func(t *testing.T) {
		e := newConfEnv(t, src, drv)
		a, b := drv.session(e, "RA", e.repoA), drv.session(e, "RB", e.repoB)
		c := e.upload(conformanceRoutingState(e.now), []string{name})
		confReport(t, "collect-all", checkRouted(c.byProject(), map[string][]string{"project-p": confAll(a), "project-b": confAll(b)}, nil))
		confReport(t, "collect-all sessions", checkRoutedSessions(c.records(), e.sessionOf, map[string]string{a.id: "project-p", b.id: "project-b"}, nil))
		e = newConfEnv(t, src, drv)
		a, d := drv.session(e, "DA", e.repoA), drv.session(e, "DC", e.repoC)
		c = e.upload(conformanceDropRoutingState(e.now), []string{name})
		confReport(t, "drop", checkRouted(c.byProject(), map[string][]string{"project-a": confAll(a)}, confAll(d)))
		confReport(t, "drop sessions", checkRoutedSessions(c.records(), e.sessionOf, map[string]string{a.id: "project-a"}, []string{d.id}))
	})
	if drv.caps.admitPath {
		t.Run("PathAdmission", func(t *testing.T) { runPathAdmission(t, src, drv) })
	}
	if drv.caps.filesTouched {
		t.Run("FilesTouched", func(t *testing.T) {
			e := newConfEnv(t, src, drv)
			e.write(filepath.Join(e.repoA, "edited.go"), "package a\n")
			e.write(filepath.Join(e.repoB, "secret.go"), "package b\n")
			targets := []string{filepath.Join(e.repoA, "edited.go"), filepath.Join(e.repoB, "secret.go"), filepath.Join("..", "repo-b", "secret.go"), "https://example.com/secret.go"}
			if e.symlink(e.repoB, filepath.Join(e.repoA, "sublink")) {
				targets = append(targets, filepath.Join(e.repoA, "sublink", "secret.go"))
			}
			id := drv.edits(e, "FT", targets)
			c := e.upload(conformanceRoutingState(e.now), []string{name})
			var mine []confRec
			for _, r := range c.records() {
				if e.sessionOf(r.res, r.attrs) == id {
					mine = append(mine, r)
				}
			}
			confReport(t, "files touched", checkFilesTouchedRecords(mine, slices.Sorted(slices.Values(append([]string{"edited.go"}, drv.caps.touchedAlso...)))))
		})
	}
	if drv.caps.fork {
		t.Run("ForkNoDoubleCountAndTitleSuppression", func(t *testing.T) {
			e := newConfEnv(t, src, drv)
			f := drv.fork(e, "FK")
			rs := NewRouteState("acc1", "default", "enr-p", "project-p")
			rs.MarkDone(src.SourceSystem(), f.origID, e.now.Add(-time.Hour), 1, 1)
			if err := SaveState(e.stateDir, rs); err != nil {
				t.Fatal(err)
			}
			c := e.upload(conformanceRoutingState(e.now), []string{name})
			calls, bad := drv.calls.calls(c, e.sessionOf)
			confReport(t, "fork", append(bad, checkForkConservation(c.raw(""), calls, f, drv.caps.forkTitle)...))
		})
	}
	if drv.caps.subagent {
		t.Run("SubagentAttributionAndParentLinks", func(t *testing.T) { runSubagent(t, src, drv) })
	}
	if drv.caps.multiCwd || drv.caps.companionCwd {
		t.Run("MultiCwdAndCompanionIsolation", func(t *testing.T) {
			e := newConfEnv(t, src, drv)
			s := drv.split(e, "MX")
			c := e.upload(conformanceRoutingState(e.now), []string{name})
			confReport(t, "split", checkRouted(c.byProject(), map[string][]string{"project-p": s.inA, "project-b": s.inB}, s.nowhere))
			calls, bad := drv.calls.calls(c, e.sessionOf)
			confReport(t, "split model calls", append(bad, checkRoutedCalls(calls, map[string][]int64{"project-p": s.tokensA, "project-b": s.tokensB})...))
		})
	}
}

func confAll(s confSession) []string {
	return slices.Concat(s.prompt, s.tool, s.fullOnly)
}

func runPathAdmission(t *testing.T, src agents.HistorySource, drv conformanceDriver) {
	name := src.Name()
	files := func(e *confEnv) {
		e.write(filepath.Join(e.repoA, "ok.go"), "package a\n")
		e.write(filepath.Join(e.repoB, "secret.go"), "package b\n")
		e.write(filepath.Join(e.repoC, "drop.go"), "package c\n")
	}
	e := newConfEnv(t, src, drv)
	files(e)
	refused := []string{filepath.Join(e.repoB, "secret.go"), filepath.Join(e.repoA, "missing.go")}
	if e.symlink(filepath.Join(e.repoB, "secret.go"), filepath.Join(e.repoA, "filelink.go")) {
		refused = append(refused, filepath.Join(e.repoA, "filelink.go"))
	}
	if e.symlink(e.repoB, filepath.Join(e.repoA, "sublink")) {
		refused = append(refused, filepath.Join(e.repoA, "sublink", "secret.go"))
	}
	p := drv.paths(e, "PA", [][]string{{filepath.Join(e.repoA, "ok.go")}, refused})
	c := e.upload(conformanceRoutingState(e.now), []string{name})
	confReport(t, "collect-all", checkRouted(c.byProject(), map[string][]string{"project-p": slices.Concat(p.args[0], p.results[0])}, slices.Concat(p.args[1], p.results[1])))
	if raw := c.raw("project-b"); raw != "" {
		t.Errorf("collect-all: project-b received %d bytes from a repo-a session", len(raw))
	}
	e = newConfEnv(t, src, drv)
	files(e)
	p = drv.paths(e, "PD", [][]string{{filepath.Join(e.repoA, "ok.go")}, {filepath.Join(e.repoB, "secret.go"), filepath.Join(e.repoC, "drop.go")}})
	c = e.upload(conformanceDropRoutingState(e.now), []string{name})
	confReport(t, "drop", checkRouted(c.byProject(), map[string][]string{"project-a": slices.Concat(p.args[0], p.results[0])}, slices.Concat(p.args[1], p.results[1])))
	nilSegs := e.readAll(true, nil, func(string) bool { return true })
	if len(segRecords(nilSegs)) == 0 {
		t.Error("AdmitPath nil: the session lost every record")
	}
	raw := segBytes(nilSegs)
	for _, canary := range slices.Concat(slices.Concat(p.args...), slices.Concat(p.results...)) {
		if strings.Contains(raw, canary) {
			t.Errorf("AdmitPath nil: %s survived", canary)
		}
	}
}

func runSubagent(t *testing.T, src agents.HistorySource, drv conformanceDriver) {
	name := src.Name()
	e := newConfEnv(t, src, drv)
	s := drv.subagent(e, "SA")
	full := e.upload(conformanceRoutingState(e.now), []string{name})
	e.stateDir = t.TempDir()
	st := conformanceRoutingState(e.now)
	for i := range st.Projects {
		st.Projects[i].Policy.IncludeToolContent = false
	}
	po := e.upload(st, []string{name})
	calls, bad := drv.calls.calls(full, e.sessionOf)
	confReport(t, "subagent", append(bad, checkSubagentAttribution(full.records(), po.records(), calls, e.sessionOf, s)...))
	if drv.caps.parentLinkKey != "" {
		confReport(t, "uploaded parent link", checkParentLink(full.records(), e.sessionOf, drv.caps.parentLinkKey, s.childID, s.parentID, true))
	}
	if drv.caps.parentPresent {
		var child agents.HistoryFile
		for _, f := range e.discover() {
			if f.SessionID == s.childID {
				child = f
			}
		}
		if child.SessionID == "" {
			t.Fatalf("child %s not discovered", s.childID)
		}
		for _, tc := range []struct {
			label   string
			present func(string) bool
			want    bool
		}{{"nil", nil, false}, {"false", func(string) bool { return false }, false}, {"true", func(string) bool { return true }, true}} {
			var asked []string
			present := tc.present
			if present != nil {
				present = func(id string) bool { asked = append(asked, id); return tc.present(id) }
			}
			recs := segRecords(e.read(child, true, e.admitA(), present))
			if len(recs) == 0 {
				t.Errorf("parent present %s: child lost every record", tc.label)
			}
			if tc.present != nil && !slices.Contains(asked, s.parentID) {
				t.Errorf("parent present %s: callback asked %v, want %s", tc.label, asked, s.parentID)
			}
			confReport(t, "parent present "+tc.label, checkParentLink(recs, e.sessionOf, drv.caps.parentLinkKey, s.childID, s.parentID, tc.want))
		}
	} else if drv.caps.parentLinkKey != "" {
		recs := segRecords(e.readAll(true, e.admitA(), func(string) bool { return true }))
		confReport(t, "parent link", checkParentLink(recs, e.sessionOf, drv.caps.parentLinkKey, s.childID, s.parentID, true))
	}
}

func confKV(k, v string) *commonpb.KeyValue {
	return &commonpb.KeyValue{Key: k, Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: v}}}
}

func confLogs(res []*commonpb.KeyValue, recs ...*logspb.LogRecord) *logspb.LogsData {
	return &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: &resourcepb.Resource{Attributes: res}, ScopeLogs: []*logspb.ScopeLogs{{LogRecords: recs}}}}}
}

func confSessionRec(session string, kv ...*commonpb.KeyValue) confRec {
	attrs := append([]*commonpb.KeyValue{confKV("session.id", session)}, kv...)
	return confRec{attrs: attrs, log: &logspb.LogRecord{Attributes: attrs}}
}

func TestConformanceCheckersRejectViolations(t *testing.T) {
	type tc struct {
		got  []string
		want string
	}
	cases := map[string]tc{}
	full := conformanceDriver{caps: conformanceCaps{signals: []string{sigSupplemental}}, calls: logCallSpec("x", "e", "t", "id"), session: func(*confEnv, string, string) confSession { return confSession{} }}
	cases["missing driver"] = tc{checkConformanceRegistry([]string{"a", "b"}, map[string]conformanceDriver{"a": full}), "b: registered history source has no conformance driver"}
	cases["empty signals"] = tc{checkConformanceRegistry([]string{"a"}, map[string]conformanceDriver{"a": {calls: full.calls, session: full.session}}), "driver declares no expected signals"}
	cases["empty model-call spec"] = tc{checkConformanceRegistry([]string{"a"}, map[string]conformanceDriver{"a": {caps: full.caps, session: full.session}}), "driver has no model-call spec"}
	cases["stale driver"] = tc{checkConformanceRegistry([]string{"a"}, map[string]conformanceDriver{"a": full, "z": full}), "z: stale conformance driver"}
	cases["capability without fixture"] = tc{checkConformanceRegistry([]string{"a"}, map[string]conformanceDriver{"a": {caps: conformanceCaps{signals: full.caps.signals, fork: true}, calls: full.calls, session: full.session}}), "capability fork declared without a fixture"}
	start := &logspb.LogRecord{EventName: semconv.TermaSessionStartEvent, Attributes: []*commonpb.KeyValue{confKV(semconv.SessionIDKey, "s"), confKV(semconv.TermaMessageTextKey, "leak")}}
	cases["misplaced message text"] = tc{checkSupplementalClassification(confLogs(nil, start)), "content key terma.message.text survives prompts=false tools=false"}
	unknownEvent := &logspb.LogRecord{EventName: "terma.conformance.unknown", Attributes: []*commonpb.KeyValue{confKV(semconv.SessionIDKey, "s")}}
	cases["unknown supplemental event"] = tc{checkSupplementalClassification(confLogs(nil, unknownEvent)), "event unknown to ClassifyEventContent"}
	unknownKey := &logspb.LogRecord{EventName: semconv.TermaSessionStartEvent, Attributes: []*commonpb.KeyValue{confKV("conformance.unknown", "x")}}
	cases["unknown supplemental key"] = tc{checkSupplementalClassification(confLogs(nil, unknownKey)), "key conformance.unknown is not a semconv key"}
	cases["user.email on supplemental resource"] = tc{checkSupplementalClassification(confLogs([]*commonpb.KeyValue{confKV(semconv.UserEmailKey, "a@b.c")}, &logspb.LogRecord{EventName: semconv.TermaSessionStartEvent})), "supplemental resource: unexpected key user.email"}
	touched := &logspb.LogRecord{EventName: semconv.TermaFilesTouchedEvent, Attributes: []*commonpb.KeyValue{confKV(semconv.TermaWorkingDirectoryKey, "/home/u/secret")}}
	cases["working directory on files touched"] = tc{checkSupplementalClassification(confLogs(nil, touched)), "terma.files.touched: content key " + semconv.TermaWorkingDirectoryKey + " survives prompts=false tools=false"}
	native := func(kv *commonpb.KeyValue) []agents.HistorySegment {
		lr := &logspb.LogRecord{Body: &commonpb.AnyValue{Value: &commonpb.AnyValue_StringValue{StringValue: "claude_code.user_prompt"}}, Attributes: []*commonpb.KeyValue{confKV("event.name", "user_prompt"), confKV("session.id", "s"), kv}}
		return []agents.HistorySegment{{NativeLogs: &logspb.LogsData{ResourceLogs: []*logspb.ResourceLogs{{Resource: &resourcepb.Resource{Attributes: []*commonpb.KeyValue{confKV("service.name", "claude-code")}}, ScopeLogs: []*logspb.ScopeLogs{{Scope: &commonpb.InstrumentationScope{Name: "com.anthropic.claude_code.events"}, LogRecords: []*logspb.LogRecord{lr}}}}}}}}
	}
	cases["unknown native string"] = tc{checkAttributeClassification(confFilter(), native(confKV("conformance.unknown", "text"))), "native logs metadata_only: unclassified conformance.unknown"}
	cases["unknown numeric string"] = tc{checkAttributeClassification(confFilter(), native(confKV("conformance.unknown", "42"))), "native logs probe: unclassified text key conformance.unknown"}
	span := &tracepb.Span{Name: "chat", TraceId: []byte("t1"), SpanId: []byte("s1"), Attributes: []*commonpb.KeyValue{confKV("session.id", "s")}, Events: []*tracepb.Span_Event{{Name: "conformance.event", Attributes: []*commonpb.KeyValue{confKV("conformance.unknown", "text")}}}}
	cases["unknown span event attribute"] = tc{checkAttributeClassification(confFilter(), []agents.HistorySegment{{NativeTraces: &tracepb.TracesData{ResourceSpans: []*tracepb.ResourceSpans{{ScopeSpans: []*tracepb.ScopeSpans{{Spans: []*tracepb.Span{span}}}}}}}}), "native traces metadata_only: unclassified conformance.unknown"}
	sessionOf := func(res, attrs []*commonpb.KeyValue) string { v, _ := confAttr(attrs, "session.id"); return v }
	chat := func(sp *tracepb.Span) bool { return sp.GetName() == "chat" }
	var dupSpans []confRec
	for _, id := range []string{"s1", "s2"} {
		dupSpans = append(dupSpans, confRec{attrs: []*commonpb.KeyValue{confKV("session.id", "s"), confKV("opencode.call.id", "c1")}, span: &tracepb.Span{Name: "chat", TraceId: []byte("t"), SpanId: []byte(id)}})
	}
	cases["duplicate opencode.call.id"] = tc{checkModelCallUniqueness(spanCalls(dupSpans, sessionOf, chat, "opencode.call.id"), nil, "s", []int64{0, 0}), "duplicate consumer model-call key s|c1"}
	noTrace := []confRec{{attrs: []*commonpb.KeyValue{confKV("session.id", "s")}, span: &tracepb.Span{Name: "chat", SpanId: []byte("s1")}}}
	cases["blank copilot trace id"] = tc{checkModelCallUniqueness(spanCalls(noTrace, sessionOf, chat, ""), nil, "s", []int64{0}), "model call with a blank consumer key"}
	grokRec := &logspb.LogRecord{EventName: "grok_code.api_request", Attributes: []*commonpb.KeyValue{confKV("event.name", "grok_code.api_request"), confKV("session.id", "s"), {Key: "event.sequence", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 1}}}, {Key: "output_tokens", Value: &commonpb.AnyValue{Value: &commonpb.AnyValue_IntValue{IntValue: 5}}}}}
	grokCap := &confCapture{reqs: []confReq{{logs: confLogs([]*commonpb.KeyValue{confKV("service.instance.id", "")}, grokRec)}}}
	grokCalls, _ := grokConformanceDriver().calls.calls(grokCap, sessionOf)
	cases["blank grok service.instance.id"] = tc{checkModelCallUniqueness(grokCalls, nil, "s", []int64{5}), "model call with a blank consumer key"}
	cases["missing model call"] = tc{checkModelCallUniqueness([]confCall{{session: "s", key: "s|1", tokens: 5}}, nil, "s", []int64{5, 7}), "model-call output tokens [5] want [5,7]"}
	cases["undercounted tokens"] = tc{checkModelCallUniqueness([]confCall{{session: "s", key: "s|1", tokens: 3}}, nil, "s", []int64{42}), "model-call output tokens [3] want [42]"}
	cases["no expected model calls"] = tc{checkModelCallUniqueness(nil, nil, "s", nil), "fixture expects no model calls"}
	f := confFork{origID: "o", forkID: "f", preFork: []string{"PRE"}, preTitle: "PRETITLE", postFork: []string{"POST"}, postTokens: []int64{9}}
	cases["pre-fork token leak"] = tc{checkForkConservation("POST", []confCall{{session: "f", key: "f|1", tokens: 9}, {session: "f", key: "f|0", tokens: 4}}, f, true), "model-call output tokens [4,9] want [9]"}
	cases["pre-fork turn leak"] = tc{checkForkConservation("POST PRE", []confCall{{session: "f", key: "f|1", tokens: 9}}, f, true), "pre-fork canary PRE re-uploaded under the fork"}
	cases["pre-fork title leak"] = tc{checkForkConservation("POST PRETITLE", []confCall{{session: "f", key: "f|1", tokens: 9}}, f, true), "pre-fork title PRETITLE re-uploaded"}
	cases["done parent re-uploaded"] = tc{checkForkConservation("POST", []confCall{{session: "f", key: "f|1", tokens: 9}, {session: "o", key: "o|0", tokens: 4}}, f, true), "parent model call o|0 uploaded"}
	cases["missing child parent link"] = tc{checkParentLink([]confRec{{session: "c", attrs: []*commonpb.KeyValue{confKV("session.id", "c")}}}, nil, semconv.TermaSessionParentIDKey, "c", "p", true), "child c lost its parent link"}
	cases["companion child parent link missing"] = tc{checkParentLink([]confRec{{project: "p", attrs: []*commonpb.KeyValue{confKV("session.id", "c")}}}, sessionOf, semconv.TermaSessionParentIDKey, "c", "p", true), "child c lost its parent link"}
	cases["parent link without parent"] = tc{checkParentLink([]confRec{{session: "c", attrs: []*commonpb.KeyValue{confKV(semconv.TermaSessionParentIDKey, "p")}}}, nil, semconv.TermaSessionParentIDKey, "c", "p", false), "carries parent link"}
	cases["parent link on the project, not the session"] = tc{checkParentLink([]confRec{{project: "c", attrs: []*commonpb.KeyValue{confKV("session.id", "x"), confKV(semconv.TermaSessionParentIDKey, "p")}}}, sessionOf, semconv.TermaSessionParentIDKey, "c", "p", true), "child c lost its parent link"}
	sub := confSubagent{parentID: "p", childID: "c", parentPrompt: "HUMAN", brief: "BRIEF", child: "CHILD", parentTokens: []int64{5}, childTokens: 9}
	childCall := []confCall{{session: "p", key: "p|1", tokens: 5}, {session: "c", key: "c|1", tokens: 9}}
	shared := confSubagent{parentID: "s", childID: "s", parentPrompt: "HUMAN", brief: "BRIEF", child: "CHILD", parentTokens: []int64{5}, childTokens: 9, childMarkKey: "agent_id", childMarkValue: "x1"}
	sharedGood := []confRec{confSessionRec("s", confKV("prompt", "HUMAN")), confSessionRec("s", confKV("text", "CHILD"), confKV("agent_id", "x1"))}
	sharedCalls := []confCall{{session: "s", key: "s|1", tokens: 5}, {session: "s", key: "s|2", tokens: 9}}
	rec := confSessionRec
	good := []confRec{rec("p", confKV("prompt", "HUMAN")), rec("c", confKV("text", "CHILD"))}
	cases["subagent brief as parent prompt"] = tc{checkSubagentAttribution(good, []confRec{rec("p", confKV("prompt", "BRIEF"))}, childCall, sessionOf, sub), "subagent brief emitted as a prompt on the parent session"}
	cases["child record under the parent session"] = tc{checkSubagentAttribution([]confRec{rec("p", confKV("prompt", "HUMAN")), rec("p", confKV("text", "CHILD"))}, nil, childCall, sessionOf, sub), "no c record carries CHILD"}
	cases["child model call dropped"] = tc{checkSubagentAttribution(good, nil, []confCall{{session: "p", key: "p|1", tokens: 9}}, sessionOf, sub), "child model call with 9 output tokens missing under c"}
	cases["child call duplicated onto the parent"] = tc{checkSubagentAttribution(good, nil, append(slices.Clone(childCall), confCall{session: "p", key: "p|2", tokens: 9}), sessionOf, sub), "session p: model-call output tokens [5,9] want [5]"}
	cases["child record duplicated onto the parent"] = tc{checkSubagentAttribution(append(slices.Clone(good), rec("p", confKV("text", "CHILD"))), nil, childCall, sessionOf, sub), "child canary CHILD duplicated onto the parent session"}
	cases["parent call dropped"] = tc{checkSubagentAttribution(good, nil, childCall[1:], sessionOf, sub), "session p: model-call output tokens [] want [5]"}
	cases["call under an unexpected session"] = tc{checkSubagentAttribution(good, nil, append(slices.Clone(childCall), confCall{session: "x", key: "x|1", tokens: 1}), sessionOf, sub), "model call x|1 under unexpected session \"x\""}
	cases["fixture without parent calls"] = tc{checkSubagentAttribution(good, nil, childCall[1:], sessionOf, confSubagent{parentID: "p", childID: "c", parentPrompt: "HUMAN", brief: "BRIEF", child: "CHILD", childTokens: 9}), "subagent fixture declares no parent model calls"}
	cases["shared-session child reuses the parent call key"] = tc{checkSubagentAttribution(sharedGood, nil, []confCall{{session: "s", key: "s|1", tokens: 5}, {session: "s", key: "s|1", tokens: 9}}, sessionOf, shared), "session s: duplicate consumer model-call key s|1"}
	cases["child reuses the parent call key across sessions"] = tc{checkSubagentAttribution(good, nil, []confCall{{session: "p", key: "i|1", tokens: 5}, {session: "c", key: "i|1", tokens: 9}}, sessionOf, sub), "consumer model-call key i|1 shared by sessions p and c"}
	cases["shared-session child record copied without its marker"] = tc{checkSubagentAttribution(append(slices.Clone(sharedGood), confSessionRec("s", confKV("text", "CHILD"))), nil, sharedCalls, sessionOf, shared), "child canary CHILD on a record without agent_id=x1"}
	unmarked := shared
	unmarked.childMarkKey = ""
	cases["shared-session fixture without a child marker"] = tc{checkSubagentAttribution(sharedGood, nil, sharedCalls, sessionOf, unmarked), "shared-session subagent fixture declares no child marker"}
	cases["shared-session child call uploaded twice"] = tc{checkSubagentAttribution(sharedGood, nil, append(slices.Clone(sharedCalls), confCall{session: "s", key: "s|3", tokens: 9}), sessionOf, shared), "session s: model-call output tokens [5,9,9] want [5,9]"}
	splitCalls := []confCall{{project: "project-p", key: "s|1", tokens: 3}, {project: "project-b", key: "s|2", tokens: 6}}
	splitWant := map[string][]int64{"project-p": {3}, "project-b": {6}}
	cases["split call in the wrong project"] = tc{checkRoutedCalls([]confCall{{project: "project-p", key: "s|1", tokens: 3}, {project: "project-p", key: "s|2", tokens: 6}}, splitWant), "project-b model-call output tokens [] want [6]"}
	cases["split call sent to both projects"] = tc{checkRoutedCalls(append(slices.Clone(splitCalls), confCall{project: "project-b", key: "s|1", tokens: 3}), splitWant), "model call s|1 uploaded to project-p and project-b"}
	cases["split call to an unexpected project"] = tc{checkRoutedCalls(append(slices.Clone(splitCalls), confCall{project: "project-a", key: "s|3", tokens: 1}), splitWant), "model call s|3 uploaded to unexpected project \"project-a\""}
	cases["split call with a blank key"] = tc{checkRoutedCalls([]confCall{{project: "project-p", tokens: 3}, splitCalls[1]}, splitWant), "model call with a blank consumer key in project-p"}
	cases["split fixture without calls"] = tc{checkRoutedCalls(splitCalls[:1], map[string][]int64{"project-p": {3}, "project-b": nil}), "fixture expects no model calls in project-b"}
	cases["wrong-project routed record"] = tc{checkRouted(map[string]string{"project-p": "A", "project-b": "A B"}, map[string][]string{"project-p": {"A"}, "project-b": {"B"}}, nil), "A present in project-b=true"}
	cases["dropped canary leaked"] = tc{checkRouted(map[string]string{"project-a": "A C"}, map[string][]string{"project-a": {"A"}}, []string{"C"}), "C leaked to project-a"}
	routed := []confRec{{project: "project-p", attrs: []*commonpb.KeyValue{confKV("session.id", "b")}}, {project: "project-a", attrs: []*commonpb.KeyValue{confKV("session.id", "d")}}}
	cases["canary-free record in the wrong project"] = tc{checkRoutedSessions(routed, sessionOf, map[string]string{"b": "project-b"}, nil), "session b uploaded to project-p, want project-b"}
	cases["canary-free dropped record"] = tc{checkRoutedSessions(routed, sessionOf, map[string]string{"b": "project-p"}, []string{"d"}), "dropped session d uploaded to project-a"}
	blank := append(slices.Clone(routed[:1]), confRec{project: "project-b", attrs: []*commonpb.KeyValue{confKV("other", "x")}})
	cases["record without a session id"] = tc{checkRoutedSessions(blank, sessionOf, map[string]string{"b": "project-p"}, nil), "record of unexpected session \"\" uploaded to project-b"}
	cases["empty files_touched"] = tc{checkFilesTouchedRecords(nil, []string{"edited.go"}), "terma.files.paths = [], want [edited.go]"}
	cases["prompt canary under metadata_only"] = tc{checkUploadedCanaries(confModes[1], "CNRY-P", confSession{prompt: []string{"CNRY-P"}, tool: []string{"CNRY-T"}}, "X"), "metadata_only: prompt canary CNRY-P present=true"}
	cases["tool canary missing under tools_only"] = tc{checkUploadedCanaries(confModes[3], "", confSession{prompt: []string{"CNRY-P"}, tool: []string{"CNRY-T"}}, "X"), "tools_only: tool canary CNRY-T present=false"}
	cases["undeclared canary under metadata_only"] = tc{checkUploadedCanaries(confModes[1], "CNRYXREPLY", confSession{prompt: []string{"CNRYXPROMPT"}, tool: []string{"CNRYXTOOL"}}, "X"), "a CNRYX canary reached the upload"}
	cases["never-uploaded canary"] = tc{checkUploadedCanaries(confModes[2], "CNRY-P CNRY-R", confSession{prompt: []string{"CNRY-P"}, tool: []string{"CNRY-T"}, never: []string{"CNRY-R"}}, "X"), "prompts_only: never-uploaded canary CNRY-R present=true"}
	cases["span without historical"] = tc{checkHistoricalAndPresent([]confRec{{res: []*commonpb.KeyValue{confKV(semconv.TermaSessionHistoricalKey, "true")}, span: &tracepb.Span{}}}), "record without terma.session.historical=true"}
	cases["fixture without canaries"] = tc{checkUploadedCanaries(confModes[0], "", confSession{}, "X"), "session fixture declares no prompt or no tool canary"}
	cases["not historical"] = tc{checkHistoricalAndPresent([]confRec{{res: []*commonpb.KeyValue{confKV(semconv.TermaSessionHistoricalKey, "true")}, attrs: []*commonpb.KeyValue{confKV("session.id", "s")}, log: &logspb.LogRecord{}}}), "record without terma.session.historical=true"}
	cases["nothing uploaded"] = tc{checkHistoricalAndPresent(nil), "no records uploaded"}
	seg := func(cwd string, n int, supp bool) agents.HistorySegment {
		s := agents.HistorySegment{Cwd: cwd, RecordCount: n, NativeLogs: confLogs(nil, &logspb.LogRecord{})}
		if supp {
			s.SupplementalLogs = &logspb.LogsData{}
		}
		return s
	}
	caps := conformanceCaps{signals: []string{sigNativeLogs}, exactPass1Count: true}
	ok := []agents.HistorySegment{seg("/a", 1, false)}
	cases["pass 1 supplemental"] = tc{checkPassContract(caps, nil, []agents.HistorySegment{seg("/a", 1, true)}, ok), "pass 1 emitted supplemental logs"}
	cases["pass cwds differ"] = tc{checkPassContract(caps, nil, []agents.HistorySegment{seg("/b", 1, false)}, ok), "pass 1 cwds /b differ from pass 2 cwds /a"}
	cases["pass count mismatch"] = tc{checkPassContract(caps, nil, []agents.HistorySegment{seg("/a", 2, false)}, ok), "pass 1 counted 2, pass 2 1"}
	cases["segment count mismatch"] = tc{checkPassContract(caps, nil, ok, []agents.HistorySegment{seg("/a", 3, false)}), "pass 2 segment record count 3 != decoded 1"}
	cases["undeclared signal"] = tc{checkPassContract(conformanceCaps{signals: []string{sigNativeLogs, sigNativeTraces}, exactPass1Count: true}, nil, ok, ok), "NativeTraces declared true but emitted false"}
	cases["parent without capability"] = tc{checkPassContract(caps, []agents.HistoryFile{{SessionID: "x", ParentSessionID: "y"}}, ok, ok), "x: ParentSessionID set without fork or subagent capability"}
	cases["one-way parent without fork"] = tc{checkPassContract(conformanceCaps{signals: caps.signals, exactPass1Count: true, subagent: true}, []agents.HistoryFile{{SessionID: "x", ParentSessionID: "y", OneWayParent: true}}, ok, ok), "x: OneWayParent set without fork capability"}
	ftSeg := ok[0]
	ftSeg.SupplementalLogs = confLogs(nil, &logspb.LogRecord{EventName: semconv.TermaFilesTouchedEvent})
	ftSeg.RecordCount = 2
	cases["files touched without capability"] = tc{checkPassContract(conformanceCaps{signals: []string{sigNativeLogs, sigSupplemental}}, nil, []agents.HistorySegment{seg("/a", 2, false)}, []agents.HistorySegment{ftSeg}), "terma.files.touched emitted without the filesTouched capability"}
	for name, c := range cases {
		if !slices.ContainsFunc(c.got, func(v string) bool { return strings.Contains(v, c.want) }) {
			t.Errorf("%s: want a violation containing %q, got %q", name, c.want, c.got)
		}
	}
	for name, v := range map[string][]string{
		"valid call set":     checkModelCallUniqueness([]confCall{{session: "s", key: "s|1", tokens: 42}, {session: "o", key: "o|1", tokens: 1}}, nil, "s", []int64{42}),
		"valid routing":      checkRouted(map[string]string{"project-p": "A", "project-b": "B"}, map[string][]string{"project-p": {"A"}, "project-b": {"B"}}, []string{"C"}),
		"valid sessions":     checkRoutedSessions(routed, sessionOf, map[string]string{"b": "project-p", "d": "project-a"}, nil),
		"valid subagent":     checkSubagentAttribution(good, []confRec{rec("c", confKV("prompt", "BRIEF"))}, childCall, sessionOf, sub),
		"valid shared":       checkSubagentAttribution(sharedGood, nil, sharedCalls, sessionOf, shared),
		"valid split calls":  checkRoutedCalls(splitCalls, splitWant),
		"valid pass":         checkPassContract(caps, nil, ok, ok),
		"valid canaries":     checkUploadedCanaries(confModes[2], "CNRY-P", confSession{prompt: []string{"CNRY-P"}, tool: []string{"CNRY-T"}}, "X"),
		"valid supplemental": checkSupplementalClassification(confLogs(nil, &logspb.LogRecord{EventName: semconv.TermaUserMessageEvent, Attributes: []*commonpb.KeyValue{confKV(semconv.SessionIDKey, "s"), confKV(semconv.TermaMessageTextKey, "hi")}})),
	} {
		if len(v) != 0 {
			t.Errorf("%s: checker rejected valid output: %v", name, v)
		}
	}
}
