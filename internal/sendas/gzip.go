package sendas

import (
	"bytes"
	"compress/gzip"
	"io"
	"sync"
)

const gzipMinBytes = 1 << 10

var gzipWriters = sync.Pool{New: func() any {
	w, _ := gzip.NewWriterLevel(io.Discard, gzip.BestSpeed)
	return w
}}

func GzipBody(body []byte) ([]byte, bool) {
	if len(body) < gzipMinBytes {
		return body, false
	}
	var buf bytes.Buffer
	buf.Grow(len(body) / 4)
	w := gzipWriters.Get().(*gzip.Writer)
	defer func() {
		w.Reset(io.Discard)
		gzipWriters.Put(w)
	}()
	w.Reset(&buf)
	if _, err := w.Write(body); err != nil {
		return body, false
	}
	if err := w.Close(); err != nil || buf.Len() >= len(body) {
		return body, false
	}
	return buf.Bytes(), true
}
