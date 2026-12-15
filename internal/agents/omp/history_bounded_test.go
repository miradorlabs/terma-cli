package omp

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

func TestOmpJSONLReaderFailsClosedOnAnOversizedLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "s.jsonl")
	body := `{"type":"session","id":"s"}` + "\n" + `{"pad":"` + string(bytes.Repeat([]byte("a"), ompLineMax)) + `"}` + "\n"
	if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	lines := 0
	err := readOmpJSONLLines(context.Background(), path, func([]byte) error { lines++; return nil })
	if !errors.Is(err, errLineTooLong) {
		t.Fatalf("err = %v, want errLineTooLong", err)
	}
	if lines != 1 {
		t.Errorf("handled %d lines before the oversized one, want 1", lines)
	}
}
