package codex

import (
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"path"
	"path/filepath"
	"strings"
	"time"

	logspb "go.opentelemetry.io/proto/otlp/logs/v1"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func codexCommandText(argv []string) string {
	if len(argv) == 3 && (argv[1] == "-lc" || argv[1] == "-c") {
		switch path.Base(argv[0]) {
		case "bash", "sh", "zsh", "dash", "fish":
			return argv[2]
		}
	}
	return strings.Join(argv, " ")
}

func codexPreview(output string, limit int) (string, bool) {
	text, cut := cutUTF8(output, limit)
	if cut {
		text += "\n[... telemetry preview truncated ...]"
	}
	return text, cut
}

func codexToolSuccess(name string, raw json.RawMessage, out string) bool {
	if name == "exec" {
		line, _, _ := strings.Cut(out, "\n")
		switch strings.TrimSpace(line) {
		case "Script completed":
			return true
		case "Script failed":
			return false
		}
	}
	return codexOutputSuccess(raw, out)
}

type codexCommandPreview struct {
	wrapper string
	seconds float64
	record  *logspb.LogRecord
	exit    int64
	hash    [32]byte
}

func (p *codexHistoryParser) rememberCommand(body string, seconds float64, exit *int64) {
	p.command = nil
	if exit == nil || seconds < 0 || len(p.segNative) == 0 || len(p.pendingCalls) != 1 {
		return
	}
	for id, call := range p.pendingCalls {
		if call.Name == "exec" && p.itemSeq == call.StartSeq+1 {
			p.command = &codexCommandPreview{wrapper: id, seconds: seconds, record: p.segNative[len(p.segNative)-1], exit: *exit, hash: sha256.Sum256([]byte(body))}
		}
	}
}

func (p *codexHistoryParser) completeCommand(id, wrapper string) {
	cmd := p.command
	if cmd == nil || cmd.wrapper != id {
		return
	}
	p.command = nil
	_, printed, ok := strings.Cut(wrapper, "\nOutput:\n\n")
	var result struct {
		Chunk   string   `json:"chunk_id"`
		Seconds *float64 `json:"wall_time_seconds"`
		Exit    *int64   `json:"exit_code"`
		Tokens  *int64   `json:"original_token_count"`
		Output  *string  `json:"output"`
	}
	if !ok || json.Unmarshal([]byte(printed), &result) != nil || result.Seconds == nil || result.Tokens == nil {
		return
	}
	if len(result.Chunk) != 6 || strings.Trim(result.Chunk, "0123456789abcdef") != "" {
		return
	}
	if result.Output == nil || *result.Tokens != (int64(len(*result.Output))+3)/4 {
		return
	}
	if result.Exit == nil || *result.Exit != cmd.exit || sha256.Sum256([]byte(*result.Output)) != cmd.hash {
		return
	}
	const format = "Chunk ID: %s\nWall time: %.4f seconds\nProcess exited with code %d\nOriginal token count: %d\nOutput:\n%s"
	text, cut := codexPreview(fmt.Sprintf(format, result.Chunk, max(cmd.seconds, *result.Seconds), cmd.exit, *result.Tokens, *result.Output), codexContentLimit)
	for i, kv := range cmd.record.Attributes {
		switch kv.Key {
		case "output":
			cmd.record.Attributes[i] = cStrKV("output", text)
		case "output_truncated":
			cmd.record.Attributes[i] = cBoolKV("output_truncated", cut)
		}
	}
}

type codexCommand struct {
	Source           string   `json:"source"`
	Command          []string `json:"command"`
	ExitCode         *int64   `json:"exit_code"`
	FormattedOutput  string   `json:"formatted_output"`
	AggregatedOutput string   `json:"aggregated_output"`
	Duration         *struct {
		Secs  int64 `json:"secs"`
		Nanos int64 `json:"nanos"`
	} `json:"duration"`
}

func (item codexCommand) succeeded(status string) bool {
	return status == "completed" && item.ExitCode != nil && *item.ExitCode == 0
}

func (p *codexHistoryParser) emitCommand(id, status string, item codexCommand, call codexPendingCall, ts time.Time) error {
	argsJSON, _ := json.Marshal(map[string]string{"cmd": codexCommandText(item.Command)})
	body := cmp.Or(item.FormattedOutput, item.AggregatedOutput)
	success := status == "completed"
	var header string
	durMs, seconds := int64(-1), -1.0
	if d := item.Duration; d != nil {
		durMs = d.Secs*1000 + d.Nanos/1e6
		seconds = float64(d.Secs) + float64(d.Nanos)/1e9
		header = fmt.Sprintf("Wall time: %.4f seconds\n", seconds)
	}
	if item.ExitCode != nil {
		success = item.Source == "unified_exec_startup" || *item.ExitCode == 0
		header += fmt.Sprintf("Process exited with code %d\n", *item.ExitCode)
	}
	if header != "" {
		header += "Output:\n"
	}
	p.bytes.AddTools("", int64(len(argsJSON)))
	p.bytes.AddToolResult("", "exec_command", int64(len(body)))
	const missingLabels = len("Chunk ID: 000000\nOriginal token count: \n")
	const transcriptOutputLimit = 64 << 10
	tokenDigits := 6
	if len(body) >= transcriptOutputLimit {
		tokenDigits = 20
	}
	const shortHeader = len("Wall time: 0.0000 seconds\nProcess exited with code 0\nOutput:\n")
	limit := codexContentLimit - missingLabels - tokenDigits - max(0, shortHeader-len(header))
	out, committed := body, item.succeeded(status)
	if !committed {
		out, committed = agents.CommitOutput(body)
	}
	if _, ok := p.commitInput(call.Arguments, p.itemCwd); committed {
		p.addCommit(codexCommandText(item.Command), out, call.Name != "exec_command" || ok, ts)
	}
	if err := p.emitToolResult(id, "exec_command", string(argsJSON), header+body, limit, success, durMs, p.traceBytes, ts); err != nil {
		return err
	}
	p.rememberCommand(body, seconds, item.ExitCode)
	return nil
}

func (p *codexHistoryParser) emitMCP(raw json.RawMessage, id, status string, ms int64, ts time.Time) error {
	var pl struct {
		Item struct {
			Server    string
			Tool      string
			Arguments json.RawMessage
			Result    struct{ Content []struct{ Type, Text string } }
			Error     struct{ Message string }
		}
	}
	if err := json.Unmarshal(raw, &pl); err != nil {
		return err
	}
	item := pl.Item
	body := item.Error.Message
	if status == "completed" {
		var lines []string
		for _, block := range item.Result.Content {
			if block.Type == "text" {
				lines = append(lines, block.Text)
			}
		}
		body = strings.Join(lines, "\n")
	}
	out := body
	if ms >= 0 && body != "" {
		out = fmt.Sprintf("Wall time: %.4f seconds\nOutput:\n%s", float64(ms)/1000, body)
	}
	p.bytes.AddTools("", int64(len(item.Arguments)))
	p.bytes.AddToolResult("", item.Tool, int64(len(body)))
	return p.emitToolResult(id, item.Tool, string(item.Arguments), out, codexContentLimit, status == "completed", ms, p.traceBytes, ts, cStrKV("mcp_server", item.Server), cStrKV("tool_namespace", "mcp__"+item.Server))
}

func (p *codexHistoryParser) recordCommit(args, out string, ts time.Time) {
	header, body, ok := strings.Cut(out, "\nOutput:\n")
	if !ok || len(header) > 512 || !strings.Contains("\n"+header+"\n", "\nProcess exited with code 0\n") && !strings.HasPrefix(header+"\n", "Exit code: 0\n") {
		if body, ok = agents.CommitOutput(body); !ok {
			return
		}
	}
	cmd, ok := p.commitInput(args, p.cwd)
	p.addCommit(cmp.Or(cmd, args), body, ok, ts)
}

func (p *codexHistoryParser) dropResult(call codexPendingCall, hadCall bool, ts time.Time) error {
	if hadCall && call.Name == "exec_command" && !p.scanOnly {
		p.addCommit(call.Arguments, "", false, ts)
	}
	return nil
}

func (p *codexHistoryParser) commitInput(args, cwd string) (string, bool) {
	var input struct {
		Cmd     string `json:"cmd"`
		Workdir string `json:"workdir"`
	}
	if json.Unmarshal([]byte(args), &input) != nil || ambiguousCodexCwd(input.Workdir) {
		return "", false
	}
	if input.Workdir == "" {
		return input.Cmd, true
	}
	if filepath.IsLocal(input.Workdir) && !strings.HasPrefix(input.Workdir, "file://") {
		input.Workdir = filepath.Join(p.cwd, input.Workdir)
	}
	location := codexHistoryParser{cwd: p.cwd}
	dir, ok := location.resultCwd(input.Workdir)
	return input.Cmd, ok && dir == cwd
}

func (p *codexHistoryParser) addCommit(cmd, body string, verified bool, ts time.Time) {
	if !verified {
		body = ""
	}
	if strings.Contains(cmd, "commit") {
		p.segGit = append(p.segGit, agents.HistoryGit{Tool: codexTool, Command: cmd, Output: body, At: ts})
	}
}
