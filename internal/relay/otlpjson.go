package relay

import (
	"bytes"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
)

const (
	maxEscapedIDKeyLen = 12 * 6
	maxEscapedIDValLen = 32 * 6
)

func hexIDsToBase64(body []byte) []byte {
	if !bytes.Contains(body, []byte(`Id"`)) && bytes.IndexByte(body, '\\') < 0 {
		return body
	}
	var out []byte
	last := 0
	n := len(body)
	for i := 0; i < n; {
		if body[i] != '"' {
			i++
			continue
		}
		keyStart := i + 1
		keyEnd, escaped, ok := scanJSONString(body, i)
		if !ok {
			return body
		}
		keyQuote := i
		i = keyEnd + 1
		if !escaped {
			if !isOTLPIDKey(body[keyStart:keyEnd]) {
				continue
			}
		}
		j := skipJSONSpace(body, i)
		if j >= n || body[j] != ':' {
			continue
		}
		if escaped && !isEscapedOTLPIDKey(body[keyQuote:keyEnd+1], body[keyStart:keyEnd]) {
			continue
		}
		j = skipJSONSpace(body, j+1)
		if j >= n || body[j] != '"' {
			continue
		}
		valStart := j + 1
		valEnd, valEscaped, ok := scanJSONString(body, j)
		if !ok {
			return body
		}
		i = valEnd + 1
		hexBytes, ok := candidateHexBytes(body[j:valEnd+1], body[valStart:valEnd], valEscaped)
		if !ok {
			continue
		}
		var raw [16]byte
		rawLen, err := hex.Decode(raw[:], hexBytes)
		if err != nil || (rawLen != 8 && rawLen != 16) {
			continue
		}
		if out == nil {
			out = make([]byte, 0, len(body))
		}
		var b64 [24]byte
		base64.StdEncoding.Encode(b64[:], raw[:rawLen])
		b64Len := base64.StdEncoding.EncodedLen(rawLen)
		out = append(out, body[last:valStart]...)
		out = append(out, b64[:b64Len]...)
		last = valEnd
	}
	if out == nil {
		return body
	}
	out = append(out, body[last:]...)
	return out
}

func isEscapedOTLPIDKey(quoted, inner []byte) bool {
	if len(inner) > maxEscapedIDKeyLen || !bytes.Contains(inner, []byte(`\u`)) {
		return false
	}
	var s string
	if json.Unmarshal(quoted, &s) != nil {
		return false
	}
	return isOTLPIDKey([]byte(s))
}

func candidateHexBytes(quoted, inner []byte, escaped bool) ([]byte, bool) {
	if !escaped {
		if len(inner) != 16 && len(inner) != 32 {
			return nil, false
		}
		return inner, true
	}
	if len(inner) > maxEscapedIDValLen || !bytes.Contains(inner, []byte(`\u`)) {
		return nil, false
	}
	var s string
	if json.Unmarshal(quoted, &s) != nil || (len(s) != 16 && len(s) != 32) {
		return nil, false
	}
	return []byte(s), true
}

func sanitizeJSONForProto(body []byte) ([]byte, error) {
	var doc any
	if err := json.Unmarshal(body, &doc); err != nil {
		return nil, err
	}
	clean, err := json.Marshal(doc)
	if err != nil {
		return nil, err
	}
	return hexIDsToBase64(clean), nil
}

func isOTLPIDKey(k []byte) bool {
	switch len(k) {
	case 6:
		return string(k) == "spanId"
	case 7:
		return string(k) == "traceId"
	case 12:
		return string(k) == "parentSpanId"
	default:
		return false
	}
}

func scanJSONString(b []byte, quote int) (end int, escaped, ok bool) {
	for i := quote + 1; i < len(b); i++ {
		switch b[i] {
		case '\\':
			escaped = true
			i++
		case '"':
			return i, escaped, true
		}
	}
	return 0, escaped, false
}

func skipJSONSpace(b []byte, i int) int {
	for i < len(b) {
		switch b[i] {
		case ' ', '\t', '\n', '\r':
			i++
		default:
			return i
		}
	}
	return i
}
