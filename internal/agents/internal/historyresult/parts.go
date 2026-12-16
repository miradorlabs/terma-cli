package historyresult

import (
	"bytes"
	"encoding/json/jsontext"
	"strings"
)

type TextPart struct {
	Type, Text   string
	Typed, Other bool
	TextKind     jsontext.Kind
}

func VisitParts(raw []byte, visit func(TextPart)) bool {
	d := jsontext.NewDecoder(bytes.NewBuffer(raw), jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))
	if start, err := d.ReadToken(); err != nil || start.Kind() != '[' {
		return false
	}
	valid := true
	for d.PeekKind() != ']' {
		if d.PeekKind() != '{' {
			if d.PeekKind() != 'n' {
				valid = false
			}
			if d.SkipValue() != nil {
				return false
			}
			continue
		}
		part, err := readPart(d)
		if err != nil {
			return false
		}
		visit(part)
	}
	return valid
}

func readPart(d *jsontext.Decoder) (TextPart, error) {
	var part TextPart
	if _, err := d.ReadToken(); err != nil {
		return part, err
	}
	for d.PeekKind() != '}' {
		key, err := d.ReadToken()
		if err != nil {
			return part, err
		}
		name := key.String()
		isText := strings.EqualFold(name, "text")
		switch {
		case isText:
			part.TextKind = d.PeekKind()
		case strings.EqualFold(name, "type"):
			part.Typed = true
		default:
			part.Other = true
			if err := d.SkipValue(); err != nil {
				return part, err
			}
			continue
		}
		if d.PeekKind() != '"' {
			if err := d.SkipValue(); err != nil {
				return part, err
			}
			continue
		}
		value, err := d.ReadToken()
		if err != nil {
			return part, err
		}
		if isText {
			part.Text = value.String()
		} else {
			part.Type = value.String()
		}
	}
	_, err := d.ReadToken()
	return part, err
}

type TextJoiner struct {
	first  string
	joined strings.Builder
}

func (j *TextJoiner) Add(text, separator string) {
	if text == "" {
		return
	}
	if j.first == "" && j.joined.Len() == 0 {
		j.first = text
		return
	}
	if j.first != "" {
		j.joined.Grow(len(j.first) + len(separator) + len(text))
		j.joined.WriteString(j.first)
		j.first = ""
	}
	j.joined.WriteString(separator)
	j.joined.WriteString(text)
}

func (j *TextJoiner) String() string {
	if j.first != "" {
		return j.first
	}
	return j.joined.String()
}
