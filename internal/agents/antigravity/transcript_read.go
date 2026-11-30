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
	"os"
)

type antigravityCallState struct {
	Offset  int64    `json:"offset"`
	Tail    string   `json:"tail,omitempty"`
	Step    int64    `json:"step"`
	Results []string `json:"results,omitempty"`
	Batch   bool     `json:"batch,omitempty"`
	Tainted bool     `json:"tainted,omitempty"`
	Before  int64    `json:"before,omitempty"`
	Clock   int64    `json:"clock,omitempty"`
}

const antigravityLineLimit = 8 << 20

type antigravityStep struct {
	StepIndex       *int64                `json:"step_index"`
	Type            string                `json:"type"`
	Status          string                `json:"status"`
	CreatedAt       string                `json:"created_at"`
	Model           string                `json:"model"`
	InputTokens     json.RawMessage       `json:"input_tokens"`
	CacheReadTokens json.RawMessage       `json:"cache_read_tokens"`
	OutputTokens    json.RawMessage       `json:"output_tokens"`
	ToolCalls       []antigravityToolCall `json:"tool_calls"`
	Content         string                `json:"content"`
	subagentResult  bool
	toolResult      bool
	withheld        bool
	prompt          bool
}

type antigravityToolCall struct {
	Name string          `json:"name"`
	Args json.RawMessage `json:"args"`
}

const antigravityTailLen = 256

var antigravityKept = map[string]bool{"USER_INPUT": true, "PLANNER_RESPONSE": true, "GENERIC": true}

func readAntigravitySteps(ctx context.Context, path string, last antigravityCallState, prompt int64, refuses func(name string, args json.RawMessage) bool, emit func(s antigravityStep) bool) (antigravityCallState, error) {
	f, err := os.Open(path)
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
			state.Results = nil
			batch.unknown()
			advance(n)
			continue
		}
		if !bytes.Contains(line, []byte(`"PLANNER_RESPONSE"`)) && !bytes.Contains(line, []byte(`"GENERIC"`)) &&
			!bytes.Contains(line, []byte(`"USER_INPUT"`)) {
			advance(n)
			continue
		}
		var s antigravityStep
		if json.Unmarshal(line, &s) != nil {
			state.Results = nil
			batch.unknown()
			advance(n)
			continue
		}
		if s.StepIndex == nil || *s.StepIndex < 0 {
			if s.Type == "PLANNER_RESPONSE" {
				state.Results = nil
				batch.unknown()
			}
			advance(n)
			continue
		}
		step := *s.StepIndex
		results := state.Results
		planner := s.Type == "PLANNER_RESPONSE"
		switch {
		case planner:
			results = nil
			for _, c := range s.ToolCalls {
				results = append(results, c.Name)
			}
		case s.Type == "GENERIC":
			if len(results) > 0 {
				s.subagentResult = results[0] == "invoke_subagent"
				results = results[1:]
			}
		}
		if step > state.Step && antigravityKept[s.Type] {
			s.prompt = s.Type == "USER_INPUT" && prompt >= 0 && step == prompt
			if state.Offset >= state.Before || s.prompt {
				s.toolResult = s.Type == "GENERIC" && batch.open
				s.withheld = s.toolResult && batch.isTainted()
				if !emit(s) {
					return stop(), nil
				}
			}
			state.Step = step
		}
		state.Results = results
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
