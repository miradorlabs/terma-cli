package pisession

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
)

type Dialect int

const (
	DialectUnknown Dialect = iota
	DialectPi
	DialectOMP
	DialectConflict
)

const (
	headerBudget = 1 << 20
	maxHeadLines = 8
	maxLineBytes = 256 << 10
	maxScanLines = 256
)

var ErrHeaderTooLarge = errors.New("session header exceeds 1 MiB")

type Header struct {
	Type           string `json:"type"`
	Version        int    `json:"version"`
	ID             string `json:"id"`
	Title          string `json:"title"`
	Timestamp      string `json:"timestamp"`
	Cwd            string `json:"cwd"`
	ParentSession  string `json:"parentSession"`
	ContinuationOf string `json:"continuationOf"`
}

type Info struct {
	Header  Header
	Dialect Dialect
}

var ompHeaderKeys = []string{"title", "titleSource", "origin", "additionalDirectories", "continuationOf", "previousSessionFiles", "providerPromptCacheKey", "taskPromptCacheKey"}

var ompEntryTypes = map[string]bool{
	"session_init": true, "title_change": true, "model_usage": true, "mode_change": true,
	"service_tier_change": true, "ttsr_injection": true, "credential_pin": true, "reset_boundary": true,
}

var piEntryTypes = map[string]bool{"session_info": true, "usage": true, "context_edit": true}

func Inspect(path string, fullScan bool) (Info, error) {
	f, err := os.Open(path)
	if err != nil {
		return Info{}, err
	}
	defer func() { _ = f.Close() }()
	return inspect(bufio.NewReaderSize(f, 64<<10), fullScan, false)
}

func ReadHeader(path string) (Header, error) {
	f, err := os.Open(path)
	if err != nil {
		return Header{}, err
	}
	defer func() { _ = f.Close() }()
	info, err := inspect(bufio.NewReaderSize(f, 64<<10), false, true)
	return info.Header, err
}

func inspect(br *bufio.Reader, fullScan, headerOnly bool) (Info, error) {
	var info Info
	var sawPi, sawOMP bool
	used := 0
	found := false
	for range maxHeadLines {
		line, over, err := ReadLineBounded(br, headerBudget-used)
		used += len(line)
		if over {
			return Info{}, ErrHeaderTooLarge
		}
		if hdr, raw, ok := parseHeader(line); ok {
			info.Header = hdr
			sawOMP = sawOMP || hasAnyKey(raw, ompHeaderKeys)
			found = true
		} else if isTitleSlot(line) {
			sawOMP = true
		}
		if found || err != nil {
			if err != nil && !errors.Is(err, io.EOF) {
				return Info{}, err
			}
			break
		}
		if used >= headerBudget {
			return Info{}, ErrHeaderTooLarge
		}
	}
	if !found || headerOnly {
		info.Dialect = classify(sawPi, sawOMP)
		return info, nil
	}
	for range maxScanLines {
		if !fullScan && (sawPi || sawOMP) {
			break
		}
		line, over, err := ReadLineBounded(br, maxLineBytes)
		if !over {
			p, o := markers(line)
			sawPi, sawOMP = sawPi || p, sawOMP || o
		}
		if err != nil {
			break
		}
	}
	info.Dialect = classify(sawPi, sawOMP)
	return info, nil
}

func classify(sawPi, sawOMP bool) Dialect {
	switch {
	case sawPi && sawOMP:
		return DialectConflict
	case sawPi:
		return DialectPi
	case sawOMP:
		return DialectOMP
	}
	return DialectUnknown
}

func parseHeader(line []byte) (Header, map[string]json.RawMessage, bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return Header{}, nil, false
	}
	var hdr Header
	if json.Unmarshal(line, &hdr) != nil || hdr.Type != "session" {
		return Header{}, nil, false
	}
	var raw map[string]json.RawMessage
	_ = json.Unmarshal(line, &raw)
	return hdr, raw, true
}

func isTitleSlot(line []byte) bool {
	var kind struct {
		Type string `json:"type"`
	}
	return json.Unmarshal(bytes.TrimSpace(line), &kind) == nil && kind.Type == "title"
}

func hasAnyKey(m map[string]json.RawMessage, keys []string) bool {
	for _, k := range keys {
		if _, ok := m[k]; ok {
			return true
		}
	}
	return false
}

type probeUsage struct {
	Reasoning       json.RawMessage `json:"reasoning"`
	ReasoningTokens json.RawMessage `json:"reasoningTokens"`
	Cost            *struct {
		TotalFromProvider json.RawMessage `json:"totalFromProvider"`
	} `json:"cost"`
}

type probeLine struct {
	Type          string          `json:"type"`
	Runtime       json.RawMessage `json:"runtime"`
	Model         json.RawMessage `json:"model"`
	ModelID       json.RawMessage `json:"modelId"`
	FromExtension json.RawMessage `json:"fromExtension"`
	TokensAfter   json.RawMessage `json:"tokensAfter"`
	Method        json.RawMessage `json:"method"`
	SystemMessage json.RawMessage `json:"systemMessage"`
	Usage         json.RawMessage `json:"usage"`
	Message       *struct {
		Role          string          `json:"role"`
		Duration      json.RawMessage `json:"duration"`
		TTFT          json.RawMessage `json:"ttft"`
		CompletedAt   json.RawMessage `json:"completedAt"`
		UpstreamModel json.RawMessage `json:"upstreamModel"`
		RawStopReason json.RawMessage `json:"rawStopReason"`
		DurationMs    json.RawMessage `json:"durationMs"`
		NestedCalls   json.RawMessage `json:"nestedCalls"`
		Usage         *probeUsage     `json:"usage"`
	} `json:"message"`
}

func markers(line []byte) (pi, omp bool) {
	line = bytes.TrimSpace(line)
	if len(line) == 0 || line[0] != '{' {
		return false, false
	}
	var p probeLine
	if json.Unmarshal(line, &p) != nil {
		return false, false
	}
	if p.Type == "title" || ompEntryTypes[p.Type] || isObject(p.Runtime) {
		omp = true
	}
	if piEntryTypes[p.Type] {
		pi = true
	}
	switch p.Type {
	case "model_change":
		omp = omp || p.Model != nil
		pi = pi || p.ModelID != nil
	case "compaction":
		omp = omp || p.FromExtension != nil || p.TokensAfter != nil || p.Method != nil
		pi = pi || p.SystemMessage != nil || p.Usage != nil
	case "message":
		m := p.Message
		if m == nil {
			break
		}
		switch m.Role {
		case "assistant":
			omp = omp || m.Duration != nil || m.TTFT != nil || m.CompletedAt != nil || m.UpstreamModel != nil ||
				(m.Usage != nil && m.Usage.ReasoningTokens != nil)
			pi = pi || m.RawStopReason != nil || (m.Usage != nil && m.Usage.Reasoning != nil) ||
				(m.Usage != nil && m.Usage.Cost != nil && m.Usage.Cost.TotalFromProvider != nil) ||
				(m.DurationMs != nil && m.Duration == nil)
		case "toolResult":
			pi = pi || m.NestedCalls != nil
		}
	}
	return pi, omp
}

func isObject(raw json.RawMessage) bool {
	raw = bytes.TrimSpace(raw)
	return len(raw) > 0 && raw[0] == '{'
}

func ReadLineBounded(r *bufio.Reader, limit int) (line []byte, oversized bool, err error) {
	line, _, oversized, err = ReadLineBoundedCount(r, limit)
	return line, oversized, err
}

func ReadLineBoundedCount(r *bufio.Reader, limit int) (line []byte, bytesRead int64, oversized bool, err error) {
	var buf []byte
	for {
		frag, ferr := r.ReadSlice('\n')
		bytesRead += int64(len(frag))
		if !oversized {
			if len(buf)+len(frag) > limit {
				oversized = true
				buf = nil
			} else {
				buf = append(buf, frag...)
			}
		}
		if ferr == nil {
			return buf, bytesRead, oversized, nil
		}
		if !errors.Is(ferr, bufio.ErrBufferFull) {
			return buf, bytesRead, oversized, ferr
		}
	}
}

func ReadLineScratch(r *bufio.Reader, scratch *[]byte, limit int) (line []byte, bytesRead int64, oversized bool, err error) {
	frag, err := r.ReadSlice('\n')
	bytesRead = int64(len(frag))
	if !errors.Is(err, bufio.ErrBufferFull) {
		if len(frag) > limit {
			return nil, bytesRead, true, err
		}
		return frag, bytesRead, false, err
	}
	buf := append((*scratch)[:0], frag...)
	for errors.Is(err, bufio.ErrBufferFull) {
		frag, err = r.ReadSlice('\n')
		bytesRead += int64(len(frag))
		if oversized {
			continue
		}
		if len(buf)+len(frag) > limit {
			oversized, buf = true, nil
			continue
		}
		buf = append(buf, frag...)
	}
	if cap(buf) <= 1<<20 {
		*scratch = buf[:0]
	} else {
		*scratch = nil
	}
	if oversized {
		return nil, bytesRead, true, err
	}
	return buf, bytesRead, false, err
}
