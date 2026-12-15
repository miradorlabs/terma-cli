package pi

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/pisession"
	"github.com/miradorlabs/terma-cli/internal/session"
)

const maxLine = 32 << 20

var errUnverifiedFork = errors.New("the session a Pi fork came from cannot be read, so what it copied cannot be told apart")

type forkProvenance struct {
	sourceID string
	ids      map[string]bool
}

func loadForkProvenance(ctx context.Context, source string, headerTimeOK bool) (*forkProvenance, error) {
	if !headerTimeOK || !filepath.IsAbs(source) {
		return nil, errUnverifiedFork
	}
	before, err := os.Lstat(source)
	if err != nil || !before.Mode().IsRegular() {
		return nil, errUnverifiedFork
	}
	f, err := os.Open(source)
	if err != nil {
		return nil, errUnverifiedFork
	}
	defer func() { _ = f.Close() }()
	if after, err := f.Stat(); err != nil || !os.SameFile(before, after) {
		return nil, errUnverifiedFork
	}
	prov := &forkProvenance{ids: map[string]bool{}}
	br := bufio.NewReaderSize(f, 64<<10)
	for {
		if ctx.Err() != nil {
			return nil, ctx.Err()
		}
		line, over, rerr := pisession.ReadLineBounded(br, maxLine)
		if over {
			return nil, errUnverifiedFork
		}
		if trimmed := bytes.TrimSpace(line); len(trimmed) > 0 {
			if !prov.take(trimmed) {
				return nil, errUnverifiedFork
			}
		}
		if rerr != nil {
			if !errors.Is(rerr, io.EOF) || prov.sourceID == "" {
				return nil, errUnverifiedFork
			}
			return prov, nil
		}
	}
}

func (p *forkProvenance) take(line []byte) bool {
	var e struct {
		Type string          `json:"type"`
		ID   json.RawMessage `json:"id"`
	}
	if line[0] != '{' || json.Unmarshal(line, &e) != nil {
		return false
	}
	id, ok := jsonString(e.ID)
	if !ok {
		return false
	}
	if p.sourceID == "" {
		if e.Type != "session" || !session.ValidID(id) {
			return false
		}
		p.sourceID = id
		return true
	}
	if id != "" {
		p.ids[id] = true
	}
	return true
}

func forkCacheToken(source string) string {
	if source == "" {
		return ""
	}
	if !filepath.IsAbs(source) {
		return "fork\x00" + source + "\x00relative"
	}
	fi, err := os.Lstat(source)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		return "fork\x00" + source + "\x00missing"
	case err != nil || !fi.Mode().IsRegular():
		return "fork\x00" + source + "\x00unreadable"
	}
	return fmt.Sprintf("fork\x00%s\x00%d\x00%d", source, fi.Size(), fi.ModTime().UnixNano())
}

func jsonString(raw json.RawMessage) (string, bool) {
	if len(raw) == 0 {
		return "", true
	}
	var s string
	if raw[0] != '"' || json.Unmarshal(raw, &s) != nil {
		return "", false
	}
	return s, true
}
