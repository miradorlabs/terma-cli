package history

import (
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"errors"
)

var errCheckpointMismatch = errors.New("the session replayed differently from its saved upload checkpoint")

type checkpointState struct {
	acked  int
	hash   string
	target int
	stamp  string
}

func (cp checkpointState) withDefaults(version string) checkpointState {
	if cp.target <= 0 {
		return checkpointState{target: TargetChunkBytes, stamp: version}
	}
	return cp
}

func nextChainHash(prev [32]byte, path string, body []byte) [32]byte {
	h := sha256.New()
	h.Write(prev[:])
	var n [4]byte
	binary.BigEndian.PutUint32(n[:], uint32(len(path)))
	h.Write(n[:])
	h.Write([]byte(path))
	binary.BigEndian.PutUint32(n[:], uint32(len(body)))
	h.Write(n[:])
	h.Write(body)
	var out [32]byte
	copy(out[:], h.Sum(nil))
	return out
}

type chunkCheckpointer struct {
	resumeAcked int
	resumeHash  string
	index       int
	running     [32]byte
}

func newChunkCheckpointer(cp checkpointState) *chunkCheckpointer {
	if cp.hash == "" {
		cp.acked = 0
	}
	return &chunkCheckpointer{resumeAcked: max(0, cp.acked), resumeHash: cp.hash}
}

func (c *chunkCheckpointer) observe(ch Chunk) (bool, error) {
	c.running = nextChainHash(c.running, ch.Path, ch.Body)
	if c.index >= c.resumeAcked {
		return false, nil
	}
	if c.index == c.resumeAcked-1 && hex.EncodeToString(c.running[:]) != c.resumeHash {
		return false, errCheckpointMismatch
	}
	c.index++
	return true, nil
}

func (c *chunkCheckpointer) acked() (int, string) {
	c.index++
	return c.index, hex.EncodeToString(c.running[:])
}

func (c *chunkCheckpointer) verifyEOF() error {
	if c.resumeAcked > 0 && c.index < c.resumeAcked {
		return errCheckpointMismatch
	}
	return nil
}
