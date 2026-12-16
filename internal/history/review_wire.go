package history

import (
	"crypto/sha256"
	"encoding/binary"
	"errors"
	"fmt"
	"hash"
	"math"
	"net/http"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/miradorlabs/terma-cli/internal/agents"
)

const (
	reviewHeader  = "X-Terma-History-Upload"
	sessionHeader = "X-Terma-History-Session"
	endPath       = "/v1/historical/uploads/end"
	endLength     = 78
)

var errInventory = errors.New("invalid history upload inventory")

type reviewPart struct {
	run                          uuid.UUID
	source                       string
	chain                        [32]byte
	index, total, attempt, chunk uint32
	last                         bool
	home                         [32]byte
}

func reviewHome(run uuid.UUID, source, root string) ([32]byte, error) {
	h := sha256.New()
	h.Write(run[:])
	for _, s := range []string{source, root} {
		if s == "" || len(s) > 512 || !utf8.ValidString(s) {
			return [32]byte{}, errInventory
		}
		h.Write(binary.BigEndian.AppendUint32(nil, uint32(len(s))))
		h.Write([]byte(s))
	}
	var out [32]byte
	h.Sum(out[:0])
	return out, nil
}

func reviewSource(source string) bool {
	if len(source) == 0 || len(source) > 255 {
		return false
	}
	for _, b := range []byte(source) {
		if b < 'a' || b > 'z' {
			return false
		}
	}
	return true
}

func proofSource(src agents.HistorySource) bool {
	_, ok := src.(interface{ HistoryProofSource() })
	return ok
}

func validRun(id uuid.UUID) bool { return id.Version() == 7 && id.Variant() == uuid.RFC4122 }

func (p reviewPart) header() (string, error) {
	if !validRun(p.run) || p.index == 0 || !reviewSource(p.source) || p.total != 0 && p.index > p.total || p.attempt == 0 {
		return "", errInventory
	}
	last := 0
	if p.last {
		last = 1
	}
	header := fmt.Sprintf("2/%s/%s/%d/%d/%d/%d/%d/%x/%x", p.run, p.source, p.index, p.total, p.attempt, p.chunk, last, p.home, p.chain)
	if len(header) > 256 {
		return "", errInventory
	}
	return header, nil
}

type disposition int

const (
	pending disposition = iota
	sent
	skipped
	failed
	untracked
	uncertain
)

type closeBuilder struct {
	run    uuid.UUID
	source string
	counts [7]uint32
	digest hash.Hash
	next   uint64
}

func newClose(run uuid.UUID, source string, total, excluded uint64) (*closeBuilder, error) {
	if !validRun(run) || !reviewSource(source) || total > math.MaxUint32 || excluded > math.MaxUint32 {
		return nil, errInventory
	}
	return &closeBuilder{run: run, source: source, counts: [7]uint32{0: uint32(total), 6: uint32(excluded)}, digest: sha256.New(), next: 1}, nil
}

func (c *closeBuilder) add(index uint32, result disposition) error {
	if uint64(index) != c.next || index > c.counts[0] || result < sent || result > uncertain {
		return errInventory
	}
	c.counts[result]++
	c.next++
	if result == sent {
		c.digest.Write(binary.BigEndian.AppendUint32(nil, index))
	}
	return nil
}

func (c *closeBuilder) finish() ([]byte, error) {
	if c.next != uint64(c.counts[0])+1 {
		return nil, errInventory
	}
	b := make([]byte, 1, endLength+len(c.source))
	b[0] = 2
	b = append(b, c.run[:]...)
	b = append(b, byte(len(c.source)))
	b = append(b, c.source...)
	for _, v := range c.counts {
		b = binary.BigEndian.AppendUint32(b, v)
	}
	return c.digest.Sum(b), nil
}

func singleHeader(h http.Header, k string) string {
	vs := h.Values(k)
	if len(vs) != 1 {
		return ""
	}
	return vs[0]
}

type reviewAck struct {
	tracked, witness, ambiguous bool
}

func dataAck(r postResult) reviewAck {
	if r.status != http.StatusOK || inspectSuccess(r.status, r.body) != nil {
		return reviewAck{ambiguous: true}
	}
	switch singleHeader(r.headers, reviewHeader) {
	case "untracked":
		return reviewAck{ambiguous: len(r.headers.Values(sessionHeader)) != 0}
	case "2":
		switch singleHeader(r.headers, sessionHeader) {
		case "0":
			return reviewAck{tracked: true}
		case "1":
			return reviewAck{tracked: true, witness: true}
		}
		return reviewAck{ambiguous: true}
	}
	return reviewAck{ambiguous: len(r.headers.Values(reviewHeader)) != 0 || len(r.headers.Values(sessionHeader)) != 0}
}

func endAck(r postResult) bool {
	return r.status == http.StatusNoContent && len(r.body) == 0 && singleHeader(r.headers, reviewHeader) == "2"
}
