package hookrun

import (
	"encoding/json"
	"errors"
	"io"
	"math"
	"os"
	"strings"
	"time"
)

type FundingEvidence struct {
	Source     string
	Status     string
	SourceTime time.Time
	Attrs      map[string]any
	Cwd        string `json:"-"`
}

const EvidenceFileLimit = 2 << 20

type evidenceLabelMatcher struct{}

func (evidenceLabelMatcher) MatchString(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	for i := range len(s) {
		switch c := s[i]; {
		case c >= 'a' && c <= 'z', c >= 'A' && c <= 'Z', c >= '0' && c <= '9', c == '_', c == '.', c == ':', c == '-':
		default:
			return false
		}
	}
	return true
}

var EvidenceLabel evidenceLabelMatcher

func ReadEvidenceJSON(path string) (map[string]json.RawMessage, string) {
	st, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, "missing"
	}
	if err != nil {
		return nil, "unreadable"
	}
	if !st.Mode().IsRegular() {
		return nil, "unsupported"
	}
	if st.Size() > EvidenceFileLimit {
		return nil, "oversized"
	}
	f, err := os.OpenFile(path, os.O_RDONLY|EvidenceOpenFlags, 0)
	if err != nil {
		return nil, "unreadable"
	}
	defer f.Close()
	data, err := io.ReadAll(io.LimitReader(f, EvidenceFileLimit+1))
	if err != nil {
		return nil, "unreadable"
	}
	if len(data) > EvidenceFileLimit {
		return nil, "oversized"
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(data, &doc) != nil || doc == nil {
		return nil, "malformed"
	}
	return doc, "present"
}

func CopyEvidenceString(dst map[string]any, doc map[string]json.RawMessage, from, to string) {
	var value string
	if json.Unmarshal(doc[from], &value) == nil && EvidenceLabel.MatchString(value) {
		dst[to] = value
	}
}

func CopyEvidenceBool(dst map[string]any, doc map[string]json.RawMessage, from, to string) {
	var value *bool
	if json.Unmarshal(doc[from], &value) == nil && value != nil {
		dst[to] = *value
	}
}

func CopyEvidenceNumber(dst map[string]any, doc map[string]json.RawMessage, from, to string, maxValue float64, integer bool) {
	var n *float64
	if json.Unmarshal(doc[from], &n) == nil && n != nil && !math.IsNaN(*n) && !math.IsInf(*n, 0) && *n >= 0 && *n <= maxValue && (!integer || math.Trunc(*n) == *n) {
		dst[to] = *n
	}
}

func ValidEmail(s string) bool {
	if len(s) < 3 || len(s) > 254 {
		return false
	}
	at := strings.IndexByte(s, '@')
	if at <= 0 || at >= len(s)-1 || strings.IndexByte(s[at+1:], '.') < 0 {
		return false
	}
	for _, c := range s {
		if c <= ' ' || c == '"' || c == ',' {
			return false
		}
	}
	return true
}

func ValidCreditBalance(s string) bool {
	if len(s) == 0 || len(s) > 128 {
		return false
	}
	dots, digits := 0, 0
	for _, c := range s {
		if c == '.' {
			dots++
		} else if c >= '0' && c <= '9' {
			digits++
		} else {
			return false
		}
	}
	return dots <= 1 && digits > 0
}
