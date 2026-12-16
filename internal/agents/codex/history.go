package codex

import (
	"bufio"
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/pisession"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const codexSourceSystem = "codex"

const (
	codexPeekLineMax = codexLineMax
	codexLineMax     = 64 << 20
)

var errLineTooLong = errors.New("a rollout line is larger than terma reads")

func (Agent) SourceSystem() string { return codexSourceSystem }

func (Agent) DiscoverHistory(ctx context.Context, opts agents.HistoryDiscoverOptions) ([]agents.HistoryFile, error) {
	home, err := codexHome()
	if err != nil {
		return nil, err
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}
	activeWindow := max(0, opts.ActiveWindow)

	bySession := map[string]agents.HistoryFile{}
	var unreadable, sentinels []string
	noteUnreadable := func(path string) {
		unreadable = append(unreadable, path)
		sentinels = append(sentinels, path)
	}
	for _, sub := range []string{"sessions", "archived_sessions"} {
		dir := filepath.Join(home, sub)
		if _, err := os.Stat(dir); err != nil {
			if !errors.Is(err, fs.ErrNotExist) {
				noteUnreadable(dir)
			}
			continue
		}
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, walkErr error) error {
			if err := ctx.Err(); err != nil {
				return err
			}
			if walkErr != nil {
				if !errors.Is(walkErr, fs.ErrNotExist) {
					noteUnreadable(path)
				}
				return nil
			}
			if d.Type()&os.ModeSymlink != 0 {
				if d.IsDir() {
					return filepath.SkipDir
				}
				return nil
			}
			if d.IsDir() {
				return nil
			}
			base := d.Name()
			if !strings.HasPrefix(base, "rollout-") || !strings.HasSuffix(base, ".jsonl") {
				return nil
			}
			info, err := d.Info()
			if err != nil {
				if !errors.Is(err, fs.ErrNotExist) {
					noteUnreadable(path)
				}
				return nil
			}
			if !info.Mode().IsRegular() {
				return nil
			}
			modTime := info.ModTime()
			active := activeWindow > 0 && now.Sub(modTime) < activeWindow
			outside := !opts.Since.IsZero() && modTime.Before(opts.Since)
			sid := codexSessionIDFromFilename(base)
			metaID, parentID, peekFailed := peekCodexRolloutMeta(path)
			if metaID != "" {
				sid = metaID
			}
			if !session.ValidID(sid) {
				if peekFailed {
					noteUnreadable(path)
				}
				return nil
			}
			hf := agents.HistoryFile{
				SourceSystem:       codexSourceSystem,
				CacheToken:         "codex-session-meta-v3",
				SessionID:          sid,
				ParentSessionID:    parentID,
				RequireParentRoute: parentID != "",
				Path:               path,
				ModTime:            modTime,
				Active:             active,
				OutsideSince:       outside,
			}
			if peekFailed {
				hf.CompanionReadError = path
				unreadable = append(unreadable, path)
			}
			if prev, exists := bySession[sid]; exists && opts.Verify {
				hf.Ambiguous = true
				prev.Ambiguous = true
				bySession[sid] = prev
			}
			if prev, exists := bySession[sid]; !exists || hf.ModTime.After(prev.ModTime) {
				bySession[sid] = hf
			}
			return nil
		})
		if err != nil {
			return nil, err
		}
	}

	out := make([]agents.HistoryFile, 0, len(bySession)+len(unreadable))
	for _, hf := range bySession {
		if _, resolved := bySession[hf.ParentSessionID]; hf.CompanionReadError == "" && hf.ParentSessionID != "" && !resolved && len(unreadable) > 0 {
			hf.CompanionReadError = unreadable[0]
		}
		out = append(out, hf)
	}
	for _, path := range sentinels {
		out = append(out, codexUnreadableSentinel(path, now, opts.Since))
	}
	slices.SortFunc(out, func(a, b agents.HistoryFile) int {
		return cmp.Or(a.ModTime.Compare(b.ModTime), strings.Compare(a.SessionID, b.SessionID))
	})
	return out, nil
}

func codexUnreadableSentinel(path string, now, since time.Time) agents.HistoryFile {
	sum := sha256.Sum256([]byte(path))
	return agents.HistoryFile{
		SourceSystem:       codexSourceSystem,
		SessionID:          "unreadable-" + hex.EncodeToString(sum[:8]),
		Path:               path,
		ModTime:            now,
		OutsideSince:       !since.IsZero() && now.Before(since),
		CompanionReadError: path,
	}
}

func codexSessionIDFromFilename(base string) string {
	stem := strings.TrimSuffix(strings.TrimPrefix(base, "rollout-"), ".jsonl")
	if len(stem) > 20 && stem[4] == '-' && stem[7] == '-' && stem[10] == 'T' && stem[19] == '-' {
		return stem[20:]
	}
	return stem
}

func peekCodexRolloutMeta(path string) (sessionID, parentID string, unreadable bool) {
	f, err := os.Open(path)
	if err != nil {
		return "", "", !errors.Is(err, fs.ErrNotExist)
	}
	defer func() { _ = f.Close() }()
	br := bufio.NewReader(f)
	for range 8 {
		line, over, err := pisession.ReadLineBounded(br, codexPeekLineMax)
		if over {
			return "", "", true
		}
		if len(line) > 0 {
			var rec struct {
				Type    string `json:"type"`
				Payload struct {
					ID        string          `json:"id"`
					SessionID string          `json:"session_id"`
					Source    json.RawMessage `json:"source"`
				} `json:"payload"`
			}
			if json.Unmarshal(line, &rec) == nil && rec.Type == "session_meta" {
				if id := cmp.Or(rec.Payload.ID, rec.Payload.SessionID); session.ValidID(id) {
					sessionID = id
				}
				spawn, _, _ := parseCodexSessionSource(rec.Payload.Source)
				if session.ValidID(spawn.ParentThreadID) {
					parentID = spawn.ParentThreadID
				}
				return sessionID, parentID, false
			}
		}
		if err != nil {
			if !errors.Is(err, io.EOF) {
				return "", "", true
			}
			break
		}
	}
	return "", "", false
}

func (Agent) ReadHistory(ctx context.Context, file agents.HistoryFile, opts agents.HistoryReadOptions, emit func(agents.HistorySegment) error) error {
	p := newCodexHistoryParser(file.SessionID, opts.IncludeSupplemental, opts.ScanOnly, emit)
	p.onLoss = opts.OnLoss
	p.activity = opts.Activity
	p.setTitleReader(ctx)
	p.disableScanCache = opts.DisableScanCache
	p.observeOrigin = opts.ObserveOrigin
	p.allowParent = opts.AllowParent
	f, err := os.Open(file.Path)
	if err != nil {
		return err
	}
	defer func() { _ = f.Close() }()
	info, err := f.Stat()
	if err != nil {
		return err
	}
	if !info.Mode().IsRegular() {
		return nil
	}
	var input io.Reader = f
	if opts.ObserveFile != nil {
		input = opts.ObserveFile(file.Path, f)
	}
	br := bufio.NewReaderSize(input, 64<<10)
	var scratch []byte
	var offset int64
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, n, over, rerr := pisession.ReadLineScratch(br, &scratch, codexLineMax)
		if over {
			return fmt.Errorf("%s: %w", file.Path, errLineTooLong)
		}
		if len(line) > 0 {
			if err := p.handleLine(line, offset); err != nil {
				if _, syntax := errors.AsType[*json.SyntaxError](err); syntax && !json.Valid(line) && truncatedMessage(line) {
					if _, peekErr := br.Peek(1); errors.Is(peekErr, io.EOF) {
						if p.onLoss != nil {
							p.onLoss()
						}
						break
					}
				}
				return err
			}
		}
		offset += n
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return rerr
		}
	}
	return p.finish()
}

func truncatedMessage(line []byte) bool {
	dec := json.NewDecoder(bytes.NewReader(line))
	if tok, _ := dec.Token(); tok != json.Delim('{') {
		return false
	}
	var kind string
	for dec.More() {
		key, _ := dec.Token()
		switch key {
		case "type":
			if dec.Decode(&kind) != nil || kind != "event_msg" && kind != "response_item" {
				return false
			}
		case "timestamp":
			var ts string
			if dec.Decode(&ts) != nil {
				return false
			}
		case "ordinal":
			var ordinal *uint64
			if dec.Decode(&ordinal) != nil || ordinal == nil {
				return false
			}
		case "payload":
			if tok, _ := dec.Token(); tok != json.Delim('{') || kind == "" {
				return false
			}
			field, _ := dec.Token()
			if kind == "response_item" {
				var item string
				return field == "type" && dec.Decode(&item) == nil && item == "message"
			}
			if field == "type" {
				var event string
				if dec.Decode(&event) != nil || event != "agent_message" && event != "user_message" {
					return false
				}
				field, _ = dec.Token()
			}
			return field == "message"
		default:
			return false
		}
	}
	return false
}

var _ agents.HistorySource = Agent{}

func codexOutputSuccess(raw json.RawMessage, decoded string) bool {
	checkJSON := func(s string) (decided, ok bool) {
		if len(s) == 0 || s[0] != '{' {
			return false, true
		}
		var obj struct {
			ExitCode *int64 `json:"exit_code"`
			IsError  bool   `json:"is_error"`
			Success  *bool  `json:"success"`
		}
		if json.Unmarshal([]byte(s), &obj) != nil {
			return false, true
		}
		if obj.ExitCode != nil {
			return true, *obj.ExitCode == 0
		}
		if obj.Success != nil {
			return true, *obj.Success
		}
		if obj.IsError {
			return true, false
		}
		return false, true
	}
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '[' {
		var parts []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(trimmed, &parts) == nil {
			for _, part := range parts {
				if decided, ok := checkJSON(strings.TrimSpace(part.Text)); decided {
					return ok
				}
			}
		}
	}
	if decided, ok := checkJSON(strings.TrimSpace(decoded)); decided {
		return ok
	}
	for _, prefix := range []string{"Process exited with code ", "Exit code: "} {
		if _, rest, ok := strings.Cut(decoded, prefix); ok {
			rest = strings.TrimSpace(rest)
			if len(rest) > 0 && rest[0] != '0' {
				return false
			}
		}
	}
	return true
}

type codexPendingCall struct {
	Name      string
	Arguments string
	Cwd       string
	At        time.Time
	TraceID   []byte
}

type codexUsageNumbers struct {
	InputTokens           int64 `json:"input_tokens"`
	CachedInputTokens     int64 `json:"cached_input_tokens"`
	CacheWriteInputTokens int64 `json:"cache_write_input_tokens"`
	OutputTokens          int64 `json:"output_tokens"`
	ReasoningOutputTokens int64 `json:"reasoning_output_tokens"`
	TotalTokens           int64 `json:"total_tokens"`
}

func (Agent) HistoryProofSource() {}
