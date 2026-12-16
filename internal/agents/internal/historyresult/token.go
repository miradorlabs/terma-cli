package historyresult

import (
	"bytes"
	"encoding/json"
	"strconv"
	"strings"
	"unicode/utf8"
)

const SegmentBytes = 4 << 20
const MaxClosed = 65536

type LineToken []byte

func (v *LineToken) UnmarshalJSON(raw []byte) error {
	*v = raw
	return nil
}

func Unambiguous(raw []byte) bool {
	if !utf8.Valid(raw) || !json.Valid(raw) {
		return false
	}
	var objects []map[string]bool
	depth := 0
	for len(raw) > 0 {
		i := bytes.IndexAny(raw, "{}\"")
		if i < 0 {
			break
		}
		raw = raw[i:]
		switch raw[0] {
		case '{':
			if depth == len(objects) {
				objects = append(objects, make(map[string]bool))
			}
			depth++
		case '}':
			depth--
			if len(objects[depth]) > 32 {
				objects[depth] = make(map[string]bool)
			} else {
				clear(objects[depth])
			}
		case '"':
			end := stringEnd(raw)
			if end < 0 {
				return false
			}
			tail := bytes.TrimLeft(raw[end+1:], " \t\r\n")
			if len(tail) > 0 && tail[0] == ':' {
				var key string
				switch string(raw[1:end]) {
				case "text":
					key = "TEXT"
				case "type":
					key = "TYPE"
				default:
					if json.Unmarshal(raw[:end+1], &key) != nil {
						return false
					}
					key = strings.ToUpper(strings.ToLower(key))
				}
				keys := objects[depth-1]
				if keys[key] {
					return false
				}
				keys[key] = true
			}
			raw = raw[end:]
		}
		raw = raw[1:]
	}
	return true
}

func stringEnd(raw []byte) int {
	for i := 1; i < len(raw); {
		n := bytes.IndexAny(raw[i:], "\\\"")
		if n < 0 {
			return -1
		}
		i += n
		if raw[i] == '"' {
			return i
		}
		if raw[i+1] != 'u' {
			i += 2
			continue
		}
		u, _ := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
		i += 6
		switch {
		case u == 0 || u >= 0xdc00 && u <= 0xdfff:
			return -1
		case u >= 0xd800 && u <= 0xdbff:
			if len(raw)-i < 6 || raw[i] != '\\' || raw[i+1] != 'u' {
				return -1
			}
			low, _ := strconv.ParseUint(string(raw[i+2:i+6]), 16, 16)
			if low < 0xdc00 || low > 0xdfff {
				return -1
			}
			i += 6
		}
	}
	return -1
}
