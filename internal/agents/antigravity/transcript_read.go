package antigravity

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"os"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
	"github.com/miradorlabs/terma-cli/internal/sqliteread"
)

type antigravityPendingPre struct {
	TurnID          string          `json:"turn_id"`
	ModelName       string          `json:"model_name,omitempty"`
	InvocationNum   json.RawMessage `json:"invocation_num,omitempty"`
	InitialNumSteps json.RawMessage `json:"initial_num_steps,omitempty"`
	ExecutionNum    json.RawMessage `json:"execution_num,omitempty"`
}

type antigravityCallState struct {
	Offset              int64                          `json:"offset"`
	Tail                string                         `json:"tail,omitempty"`
	Step                int64                          `json:"step"`
	Results             []string                       `json:"results,omitempty"`
	Batch               bool                           `json:"batch,omitempty"`
	Tainted             bool                           `json:"tainted,omitempty"`
	Before              int64                          `json:"before,omitempty"`
	Clock               int64                          `json:"clock,omitempty"`
	EmittedToolSteps    []int64                        `json:"emitted_tool_steps,omitempty"`
	PendingPre          *antigravityPendingPre         `json:"pending_pre,omitempty"`
	ContextWindow       int64                          `json:"context_window,omitempty"`
	CompactionThreshold int64                          `json:"compaction_threshold,omitempty"`
	Bytes               contexttelemetry.CategoryBytes `json:"bytes"`
	OutcomesOffset      int64                          `json:"outcomes_offset,omitempty"`
	OutcomesTail        string                         `json:"outcomes_tail,omitempty"`
	StepOutcomes        map[int64]bool                 `json:"step_outcomes,omitempty"`
	StepBarriers        map[int64]bool                 `json:"step_barriers,omitempty"`
	DeferredCalls       []antigravityDeferredCalls     `json:"deferred_calls,omitempty"`
	GenMetaNextIdx      int64                          `json:"gen_meta_next_idx,omitempty"`
	GenMetaFileKey      *sqliteread.FileKey            `json:"gen_meta_file_key,omitempty"`
	StepModels          map[int64]string               `json:"step_models,omitempty"`
	Model               string                         `json:"model,omitempty"`
}

type antigravityDeferredCalls struct {
	Offset int64  `json:"offset"`
	Step   int64  `json:"step"`
	TurnID string `json:"turn_id"`
}

const antigravityLineLimit = 8 << 20

type antigravityStep struct {
	StepIndex           *int64                `json:"step_index"`
	Type                string                `json:"type"`
	Status              string                `json:"status"`
	CreatedAt           string                `json:"created_at"`
	Model               string                `json:"model"`
	InputTokens         json.RawMessage       `json:"input_tokens"`
	CacheReadTokens     json.RawMessage       `json:"cache_read_tokens"`
	OutputTokens        json.RawMessage       `json:"output_tokens"`
	ContextWindow       int64                 `json:"context_window"`
	CompactionThreshold int64                 `json:"compaction_threshold"`
	PreTokens           int64                 `json:"pre_tokens"`
	PostTokens          int64                 `json:"post_tokens"`
	Trigger             string                `json:"trigger"`
	Reason              string                `json:"reason"`
	Auto                *bool                 `json:"auto"`
	Summary             string                `json:"summary"`
	Purpose             string                `json:"purpose"`
	CallCategory        string                `json:"call_category"`
	Source              string                `json:"source"`
	ToolCalls           []antigravityToolCall `json:"tool_calls"`
	Content             string                `json:"content"`
	Error               string                `json:"error"`
	toolName            string
	subagentResult      bool
	toolResult          bool
	withheld            bool
	prompt              bool
	offset              int64
}

type antigravityToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

const antigravityTailLen = 256

var antigravityKept = map[string]bool{
	"USER_INPUT":         true,
	"PLANNER_RESPONSE":   true,
	"GENERIC":            true,
	"COMPACTION":         true,
	"CONTEXT_COMPACTION": true,
	"CHECKPOINT":         true,
}

func readAntigravitySteps(ctx context.Context, path string, last antigravityCallState, prompt int64, refuses func(name string, args json.RawMessage) bool, emit func(s antigravityStep) bool) (antigravityCallState, error) {
	f, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		return last, err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return last, err
	}
	if !info.Mode().IsRegular() {
		return last, errors.New("transcript is not a regular file")
	}
	state := last
	if state.Offset > info.Size() || antigravityTail(f, state.Offset) != state.Tail {
		state.Offset = 0
		if state.Before > 0 {
			state.Before = info.Size()
		}
	}
	advance := func(n int64) {
		state.Offset += n
		if state.Before > 0 && state.Offset >= state.Before {
			state.Before = 0
		}
	}
	batch := antigravityBatch{open: state.Batch, tainted: state.Tainted, refuses: refuses}
	stop := func() antigravityCallState {
		state.Batch, state.Tainted = batch.open, batch.judged()
		state.Tail = antigravityTail(f, state.Offset)
		return state
	}
	if _, err := f.Seek(state.Offset, io.SeekStart); err != nil {
		return last, err
	}
	calls := make([]antigravityToolCall, 0, len(state.Results))
	for _, name := range state.Results {
		calls = append(calls, antigravityToolCall{Name: name})
	}
	forget := func() {
		state.Results, calls = nil, nil
		batch.unknown()
	}
	br := bufio.NewReader(f)
	for {
		if ctx.Err() != nil {
			return stop(), nil
		}
		line, n, err := antigravityLine(br)
		if err != nil {
			if errors.Is(err, io.EOF) {
				err = nil
			}
			return stop(), err
		}
		if line == nil {
			forget()
			advance(n)
			continue
		}
		if !bytes.Contains(line, []byte(`"PLANNER_RESPONSE"`)) && !bytes.Contains(line, []byte(`"GENERIC"`)) &&
			!bytes.Contains(line, []byte(`"USER_INPUT"`)) && !bytes.Contains(line, []byte(`"COMPACTION"`)) &&
			!bytes.Contains(line, []byte(`"CONTEXT_COMPACTION"`)) && !bytes.Contains(line, []byte(`"CHECKPOINT"`)) {
			advance(n)
			continue
		}
		var s antigravityStep
		if json.Unmarshal(line, &s) != nil {
			forget()
			advance(n)
			continue
		}
		if s.StepIndex == nil || *s.StepIndex < 0 {
			if s.Type == "PLANNER_RESPONSE" {
				forget()
			}
			advance(n)
			continue
		}
		step := *s.StepIndex
		pending := calls
		planner := s.Type == "PLANNER_RESPONSE"
		switch {
		case planner:
			pending = s.ToolCalls
		case s.Type == "GENERIC":
			if len(pending) > 0 {
				s.toolName = pending[0].Name
				s.subagentResult = pending[0].Name == "invoke_subagent"
				pending = pending[1:]
			}
		}
		if step > state.Step && antigravityKept[s.Type] {
			s.prompt = s.Type == "USER_INPUT" && prompt >= 0 && step == prompt
			if state.Offset >= state.Before || s.prompt {
				s.toolResult = s.Type == "GENERIC" && batch.open
				s.withheld = s.toolResult && batch.isTainted()
				s.offset = state.Offset
				if !emit(s) {
					return stop(), nil
				}
			}
			state.Step = step
		}
		calls = pending
		state.Results = antigravityCallNames(calls)
		if planner {
			batch.begin(s.ToolCalls)
		}
		advance(n)
	}
}

type antigravityBatch struct {
	open    bool
	tainted bool
	pending []antigravityToolCall
	refuses func(name string, args json.RawMessage) bool
}

func (b *antigravityBatch) begin(calls []antigravityToolCall) {
	b.open, b.tainted, b.pending = len(calls) > 0, false, nil
	if b.open {
		b.pending = calls
	}
}

func (b *antigravityBatch) unknown() { b.open, b.tainted, b.pending = true, true, nil }

func (b *antigravityBatch) isTainted() bool {
	if b.pending != nil {
		b.tainted = antigravityCallsRefused(b.pending, b.refuses)
		b.pending = nil
	}
	return b.tainted
}

func (b *antigravityBatch) judged() bool { return b.isTainted() }

func antigravityCallsRefused(calls []antigravityToolCall, refuses func(name string, args json.RawMessage) bool) bool {
	if refuses == nil {
		return len(calls) > 0
	}
	for _, c := range calls {
		if refuses(c.Name, c.Args) {
			return true
		}
	}
	return false
}

func antigravityCallNames(calls []antigravityToolCall) []string {
	var names []string
	for _, c := range calls {
		names = append(names, c.Name)
	}
	return names
}

func antigravityLine(br *bufio.Reader) (line []byte, n int64, err error) {
	over := false
	for {
		chunk, err := br.ReadSlice('\n')
		n += int64(len(chunk))
		if !over && len(line)+len(chunk) <= antigravityLineLimit {
			line = append(line, chunk...)
		} else {
			over, line = true, nil
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case err != nil:
			return nil, 0, err
		case over:
			return nil, n, nil
		}
		return line, n, nil
	}
}

func antigravityTail(f *os.File, offset int64) string {
	if offset <= 0 {
		return ""
	}
	n := min(offset, antigravityTailLen)
	buf := make([]byte, n)
	if _, err := f.ReadAt(buf, offset-n); err != nil {
		return "unreadable"
	}
	sum := sha256.Sum256(buf)
	return hex.EncodeToString(sum[:8])
}

const antigravityMaxOutcomes = 512

func readAntigravityStepOutcomes(path string) map[int64]bool {
	outcomes, _ := readAntigravityStepRuns(path)
	return outcomes
}

func scanAntigravityStepLine(line []byte, outcomes, barriers *map[int64]bool) {
	if line == nil {
		return
	}
	var s struct {
		StepIndex *int64 `json:"step_index"`
		Type      string `json:"type"`
		Status    string `json:"status"`
		Error     string `json:"error"`
	}
	if json.Unmarshal(line, &s) != nil || s.StepIndex == nil || *s.StepIndex < 0 {
		return
	}
	if s.Type == "USER_INPUT" || s.Type == "PLANNER_RESPONSE" || s.Type == "SYSTEM_MESSAGE" {
		if *barriers == nil {
			*barriers = map[int64]bool{}
		}
		(*barriers)[*s.StepIndex] = true
	}
	if s.Type == "USER_INPUT" || s.Type == "PLANNER_RESPONSE" {
		return
	}
	failed := s.Type == "ERROR_MESSAGE" || s.Status == "ERROR" || s.Status == "INVALID" || s.Error != ""
	if !failed && s.Status != "DONE" {
		return
	}
	if *outcomes == nil {
		*outcomes = map[int64]bool{}
	}
	(*outcomes)[*s.StepIndex] = failed
}

func readAntigravityStepRuns(path string) (outcomes, barriers map[int64]bool) {
	f, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		return nil, nil
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return nil, nil
	}
	br := bufio.NewReader(f)
	for {
		line, _, err := antigravityLine(br)
		if err != nil {
			break
		}
		scanAntigravityStepLine(line, &outcomes, &barriers)
	}
	return outcomes, barriers
}

func updateAntigravityStepOutcomes(path string, state *antigravityCallState) map[int64]bool {
	f, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		return state.StepOutcomes
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil || !info.Mode().IsRegular() {
		return state.StepOutcomes
	}
	offset := state.OutcomesOffset
	if offset > info.Size() || antigravityTail(f, offset) != state.OutcomesTail {
		offset = 0
		state.StepOutcomes, state.StepBarriers = nil, nil
	}
	if offset == info.Size() {
		return state.StepOutcomes
	}
	if offset > 0 {
		if _, err := f.Seek(offset, io.SeekStart); err != nil {
			return state.StepOutcomes
		}
	}
	br := bufio.NewReader(f)
	for {
		line, n, err := antigravityLine(br)
		if err != nil {
			break
		}
		offset += n
		scanAntigravityStepLine(line, &state.StepOutcomes, &state.StepBarriers)
	}
	pruneAntigravitySteps(state.StepOutcomes)
	pruneAntigravitySteps(state.StepBarriers)
	state.OutcomesOffset = offset
	state.OutcomesTail = antigravityTail(f, offset)
	return state.StepOutcomes
}

func pruneAntigravitySteps(steps map[int64]bool) {
	if len(steps) <= antigravityMaxOutcomes {
		return
	}
	cutoff := slices.Max(slices.Collect(maps.Keys(steps))) - antigravityMaxOutcomes
	maps.DeleteFunc(steps, func(step int64, _ bool) bool { return step <= cutoff })
}

func readAntigravityPlannerAt(path string, offset, step int64) (antigravityStep, bool) {
	var s antigravityStep
	f, err := os.OpenFile(path, os.O_RDONLY|hookrun.EvidenceOpenFlags, 0)
	if err != nil {
		return s, false
	}
	defer func() { _ = f.Close() }()
	if info, err := f.Stat(); err != nil || !info.Mode().IsRegular() {
		return s, false
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		return s, false
	}
	line, _, err := antigravityLine(bufio.NewReader(f))
	if err != nil || json.Unmarshal(line, &s) != nil {
		return s, false
	}
	s.offset = offset
	return s, s.Type == "PLANNER_RESPONSE" && s.StepIndex != nil && *s.StepIndex == step
}
