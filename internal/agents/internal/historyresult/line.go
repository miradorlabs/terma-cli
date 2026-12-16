package historyresult

import (
	"bufio"
	"errors"
)

func ReadLine(r *bufio.Reader, scratch *[]byte, limit int) ([]byte, int64, bool, error) {
	frag, err := r.ReadSlice('\n')
	if !errors.Is(err, bufio.ErrBufferFull) {
		return frag, int64(len(frag)), len(frag) > limit, err
	}
	buf := (*scratch)[:0]
	for {
		n := len(buf) + len(frag)
		if n > limit {
			return nil, int64(n), true, err
		}
		if n > cap(buf) && n > 1<<20 {
			grown := make([]byte, len(buf), min(limit, max(4<<20, 2*cap(buf))))
			copy(grown, buf)
			buf = grown
		}
		buf = append(buf, frag...)
		if !errors.Is(err, bufio.ErrBufferFull) {
			*scratch = buf[:0]
			return buf, int64(n), false, err
		}
		frag, err = r.ReadSlice('\n')
	}
}
