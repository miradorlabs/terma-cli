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

func TestHistoryUploadV1(t *testing.T) {
	var fixtures struct {
		Run, Source, Root, Home string
		Requests                []struct{ Path, Header string }
		Ends                    []struct {
			Name                                                         string
			Total, Sent, Skipped, Failed, Untracked, Uncertain, Excluded uint32
			Indices                                                      []uint32
			Body                                                         string `json:"body_hex"`
		}
	}
	raw, err := os.ReadFile("../../testdata/history_upload_v1.json")
	if err != nil {
		t.Fatal(err)
	}
	if err = json.Unmarshal(raw, &fixtures); err != nil {
		t.Fatal(err)
	}
	id := uuid.MustParse(fixtures.Run)
	home, err := reviewHome(id, fixtures.Source, fixtures.Root)
	if err != nil || hex.EncodeToString(home[:]) != fixtures.Home {
		t.Fatal("wrong home", err)
	}
	paths := []string{otlpLogsPath, otlpTracesPath, otlpLogsPath}
	if len(fixtures.Requests) != 3 || len(fixtures.Ends) != 6 {
		t.Fatal("missing vectors")
	}
	for i, v := range fixtures.Requests {
		p := reviewPart{id, 1, 4, 1, uint32(i), i == 2, home}
		got, err := p.header()
		if err != nil || got != v.Header || paths[i] != v.Path {
			t.Errorf("part %d mismatch: %s %v", i, got, err)
		}
	}
	for _, v := range fixtures.Ends {
		t.Run(v.Name, func(t *testing.T) {
			c, err := newClose(id, uint64(v.Total), uint64(v.Excluded))
			if err != nil {
				t.Fatal(err)
			}
			rest := []uint32{skipped: v.Skipped, failed: v.Failed, untracked: v.Untracked, uncertain: v.Uncertain}
			for n := uint32(1); n <= v.Total; n++ {
				d := sent
				if !slices.Contains(v.Indices, n) {
					for d = skipped; d <= uncertain && rest[d] == 0; d++ {
					}
					rest[d]--
				}
				if err := c.add(n, d); err != nil {
					t.Fatal(err)
				}
			}
			b, err := c.finish()
			if err != nil || len(b) != endLength || hex.EncodeToString(b) != v.Body || c.counts[sent] != v.Sent {
				t.Fatalf("close mismatch %x %v", b, err)
			}
			if v.Name == "partial" {
				wrong := sha256.Sum256([]byte{0, 0, 0, 1, 0, 0, 0, 2})
				if slices.Equal(b[45:], wrong[:]) {
					t.Fatal("wrong positions")
				}
			}
		})
	}
	if _, err := newClose(id, math.MaxUint32+1, 0); err == nil {
		t.Fatal("overflow")
	}
	if _, err := newClose(uuid.New(), 1, 0); err == nil {
		t.Fatal("version")
	}
	c, _ := newClose(id, 1, 0)
	if c.add(1, pending) == nil || c.add(2, sent) == nil {
		t.Fatal("missing outcome or position")
	}
	if _, err := c.finish(); err == nil {
		t.Fatal("incomplete")
	}
}

func TestReviewAck(t *testing.T) {
	h := make(http.Header)
	r := postResult{headers: h, status: 200}
	for _, value := range [][]string{nil, {""}, {"0"}, {"1", "1"}, {"2"}, {"1, 1"}, {"untracked"}, {" 1"}} {
		h[http.CanonicalHeaderKey(reviewHeader)] = value
		h.Set(sessionHeader, "1")
		if dataAck(r).tracked {
			t.Fatalf("accepted %q", value)
		}
		r.status = 204
		if endAck(r) {
			t.Fatalf("accepted end %q", value)
		}
		r.status = 200
	}
	h.Set(reviewHeader, "1")
	for _, value := range [][]string{nil, {"1", "0"}, {"2"}, {"1, 1"}} {
		h[http.CanonicalHeaderKey(sessionHeader)] = value
		if a := dataAck(r); a.tracked || !a.ambiguous {
			t.Fatal(value)
		}
	}
	for _, bit := range []string{"0", "1"} {
		h.Set(sessionHeader, bit)
		if a := dataAck(r); !a.tracked || a.witness != (bit == "1") {
			t.Fatal(bit)
		}
	}
	for _, body := range [][]byte{{0xff}, {10, 2, 8, 1}} {
		r.body = body
		if dataAck(r).tracked {
			t.Fatal("malformed or partial")
		}
	}
	r.status = 204
	if endAck(r) || dataAck(r).tracked {
		t.Fatal("nonempty or wrong status")
	}
	r.body = nil
	if !endAck(r) || dataAck(r).tracked {
		t.Fatal("wrong ack kind")
	}
}
