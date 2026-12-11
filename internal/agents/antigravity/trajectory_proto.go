package antigravity

import (
	"cmp"
	"math"
	"strings"
	"unicode/utf8"

	"google.golang.org/protobuf/encoding/protowire"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookrun"
)

const (
	genMetaModelInfoField    protowire.Number = 1
	genMetaStepIndicesField  protowire.Number = 2
	genMetaBaseModelField    protowire.Number = 19
	genMetaModelVariantField protowire.Number = 21
)

func parseAntigravityGenMeta(b []byte) (steps []int64, model string) {
	var baseModel, variantModel string
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return steps, resolveAntigravityModel(baseModel, variantModel)
		}
		b = b[n:]
		switch {
		case num == genMetaModelInfoField && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return steps, resolveAntigravityModel(baseModel, variantModel)
			}
			base, variant := parseAntigravityGenMetaInner(v)
			baseModel = cmp.Or(base, baseModel)
			variantModel = cmp.Or(variant, variantModel)
			b = b[m:]
		case num == genMetaStepIndicesField && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return steps, resolveAntigravityModel(baseModel, variantModel)
			}
			for len(v) > 0 {
				step, k := protowire.ConsumeVarint(v)
				if k < 0 {
					break
				}
				if step <= math.MaxInt64 && len(steps) < antigravityGenMetaMaxSteps {
					steps = append(steps, int64(step))
				}
				v = v[k:]
			}
			b = b[m:]
		case num == genMetaStepIndicesField && typ == protowire.VarintType:
			step, m := protowire.ConsumeVarint(b)
			if m < 0 {
				return steps, resolveAntigravityModel(baseModel, variantModel)
			}
			if step <= math.MaxInt64 && len(steps) < antigravityGenMetaMaxSteps {
				steps = append(steps, int64(step))
			}
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return steps, resolveAntigravityModel(baseModel, variantModel)
			}
			b = b[m:]
		}
	}
	return steps, resolveAntigravityModel(baseModel, variantModel)
}

func parseAntigravityGenMetaInner(b []byte) (base, variant string) {
	for len(b) > 0 {
		num, typ, n := protowire.ConsumeTag(b)
		if n < 0 {
			return base, variant
		}
		b = b[n:]
		switch {
		case (num == genMetaBaseModelField || num == genMetaModelVariantField) && typ == protowire.BytesType:
			v, m := protowire.ConsumeBytes(b)
			if m < 0 {
				return base, variant
			}
			if s := cleanAntigravityModel(v); s != "" {
				if num == genMetaModelVariantField {
					variant = s
				} else {
					base = s
				}
			}
			b = b[m:]
		default:
			m := protowire.ConsumeFieldValue(num, typ, b)
			if m < 0 {
				return base, variant
			}
			b = b[m:]
		}
	}
	return base, variant
}

func cleanAntigravityModel(v []byte) string {
	if !utf8.Valid(v) {
		return ""
	}
	s := strings.TrimSpace(string(v))
	if !hookrun.ShortLabel(s) {
		return ""
	}
	return s
}

func resolveAntigravityModel(base, variant string) string {
	baseID := isAntigravityModelID(base)
	variantID := isAntigravityModelID(variant)
	if baseID {
		if variantID {
			if suffix, ok := strings.CutPrefix(variant, base+"-"); ok && normalizeAntigravityEffort(suffix) != "" {
				return variant
			}
			return base
		}
		if !hasAntigravityEffortSuffix(base) {
			if effort := antigravityLabelEffort(variant); effort != "" {
				return base + "-" + effort
			}
		}
		return base
	}
	if variantID {
		return variant
	}
	return ""
}

func isAntigravityModelID(s string) bool {
	if s == "" || !hookrun.ShortLabel(s) {
		return false
	}
	hasLetter := false
	for i := range len(s) {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z':
			hasLetter = true
		case c >= '0' && c <= '9', c == '-', c == '_', c == '.', c == '/', c == ':':
		default:
			return false
		}
	}
	return hasLetter
}

func hasAntigravityEffortSuffix(id string) bool {
	i := strings.LastIndexByte(id, '-')
	if i <= 0 || i+1 >= len(id) {
		return false
	}
	return normalizeAntigravityEffort(id[i+1:]) != ""
}

func antigravityLabelEffort(label string) string {
	for end := len(label); end > 0; {
		closeIdx := strings.LastIndexByte(label[:end], ')')
		if closeIdx < 0 {
			return ""
		}
		openIdx := strings.LastIndexByte(label[:closeIdx], '(')
		if openIdx < 0 {
			return ""
		}
		if effort := normalizeAntigravityEffort(label[openIdx+1 : closeIdx]); effort != "" {
			return effort
		}
		end = openIdx
	}
	return ""
}

func normalizeAntigravityEffort(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "minimal":
		return "minimal"
	case "low":
		return "low"
	case "medium", "med":
		return "medium"
	case "high":
		return "high"
	case "xhigh", "extra high", "extra-high", "very high":
		return "xhigh"
	case "max":
		return "max"
	default:
		return ""
	}
}
