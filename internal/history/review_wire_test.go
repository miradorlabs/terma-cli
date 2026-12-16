//go:build historyupload_qa

package history

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"math"
	"net/http"
	"os"
	"slices"
	"testing"

	"github.com/google/uuid"
)

type uploadVectors struct {
	Source, Root, Run string
	Runs              map[string]string
	Data              [][]any
	Fixed             [][]any `json:"positive_total"`
	Ends              [][]any
	Claude            []json.RawMessage `json:"claude_jsonl"`
	Codex             []json.RawMessage `json:"codex_jsonl"`
	Extension         []json.RawMessage `json:"codex_extension"`
}

func readVectors(t *testing.T) uploadVectors {
	t.Helper()
	b, err := os.ReadFile("testdata/vectors-49.json")
	if err != nil {
		t.Fatal(err)
	}
	var v uploadVectors
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatal(err)
	}
	return v
}

func TestUploadV2Wire(t *testing.T) {
	v := readVectors(t)
	for _, rows := range [][][]any{v.Data, v.Fixed} {
		var chain [32]byte
		for _, r := range rows {
			u := func(i int) uint32 { return uint32(r[i].(float64)) }
			body, err := hex.DecodeString(r[6].(string))
			if err != nil {
				t.Fatal(err)
			}
			leaf := nextChainHash([32]byte{}, r[5].(string), body)
			if hex.EncodeToString(leaf[:]) != r[7] {
				t.Fatal("leaf mismatch")
			}
			chain = sha256.Sum256(append(chain[:], leaf[:]...))
			run := uuid.MustParse(v.Run)
			home, err := reviewHome(run, v.Source, v.Root)
			if err != nil {
				t.Fatal(err)
			}
			p := reviewPart{run: run, source: v.Source, home: home, index: u(0), total: u(1), attempt: u(2), chunk: u(3), last: u(4) == 1, chain: chain}
			if h, err := p.header(); err != nil || h != r[8] {
				t.Fatal("header mismatch", err)
			}
			p.index = 0
			if _, err := p.header(); err == nil {
				t.Fatal("zero rank")
			}
		}
	}
	for _, r := range v.Ends {
		t.Run(r[0].(string), func(t *testing.T) {
			source := r[1].(string)
			id := uuid.MustParse(v.Runs[source])
			c, err := newClose(id, source, uint64(r[2].(float64)), uint64(r[8].(float64)))
			if err != nil {
				t.Fatal(err)
			}
			d := skipped
			for i := uint32(1); i <= c.counts[0]; i++ {
				result := sent
				if !slices.Contains(r[9].([]any), any(float64(i))) {
					for d <= uncertain && c.counts[d] == uint32(r[2+d].(float64)) {
						d++
					}
					result = d
				}
				if err := c.add(i, result); err != nil {
					t.Fatal(err)
				}
			}
			b, err := c.finish()
			if err != nil || hex.EncodeToString(b) != r[10] {
				t.Fatal("end mismatch", err)
			}
			n := endNotice{body: b, run: id.String(), source: source}
			if !n.valid() {
				t.Fatal("valid end rejected")
			}
			for j := range b {
				n.body = b[:j]
				if n.valid() {
					t.Fatal("truncated end accepted")
				}
			}
			n.body = append(b, 0)
			if n.valid() {
				t.Fatal("trailing data")
			}
		})
	}
	if _, err := newClose(uuid.MustParse(v.Run), "codex", math.MaxUint32+1, 0); err == nil {
		t.Fatal("overflow")
	}
	if _, err := newClose(uuid.Nil, "codex", 0, 0); err == nil {
		t.Fatal("invalid UUID")
	}
	for _, headers := range []http.Header{{}, {reviewHeader: {"2", "2"}, sessionHeader: {"1"}}, {reviewHeader: {"1"}, sessionHeader: {"1"}}, {reviewHeader: {"2"}, sessionHeader: {"0", "1"}}, {reviewHeader: {"untracked"}}} {
		if dataAck(postResult{status: 200, headers: headers}).tracked {
			t.Fatal("invalid ACK")
		}
	}
}
