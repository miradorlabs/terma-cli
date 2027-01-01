package hookrun

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"strings"
)

const (
	maxToolInput  = 256 << 20
	maxToolText   = 1 << 20
	maxToolLine   = 8 << 10
	maxToolKey    = 256
	maxToolNest   = 1000
	patchHeadMark = "*** "
)

var errInputTooLarge = errors.New("hook input too large")

func ReadToolInput[T any](r io.Reader, nested ...string) (*T, error) {
	in, _, err := ReadReducedToolInput[T](r, nested...)
	return in, err
}

func ReadReducedToolInput[T any](r io.Reader, nested ...string) (in *T, reduced bool, err error) {
	if r == nil {
		return nil, false, errors.New("no hook input")
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxInput+1))
	if err != nil {
		return nil, false, err
	}
	if reduced = len(data) > MaxInput; reduced {
		keep := map[string]bool{}
		jsonNames(reflect.TypeFor[T](), keep)
		for _, name := range nested {
			keep[strings.ToLower(name)] = true
		}
		rest := &io.LimitedReader{R: r, N: maxToolInput - int64(len(data))}
		data, err = keepFields(io.MultiReader(bytes.NewReader(data), rest), keep)
		if rest.N <= 0 {
			err = errInputTooLarge
		}
		if err != nil {
			return nil, false, fmt.Errorf("parse large hook input: %w", err)
		}
	}
	in = new(T)
	if err := json.Unmarshal(data, in); err != nil {
		return nil, false, fmt.Errorf("parse hook input: %w", err)
	}
	return in, reduced, nil
}

func jsonNames(t reflect.Type, into map[string]bool) {
	for t.Kind() == reflect.Pointer || t.Kind() == reflect.Slice {
		t = t.Elem()
	}
	if t.Kind() != reflect.Struct {
		return
	}
	for f := range t.Fields() {
		if name, _, _ := strings.Cut(f.Tag.Get("json"), ","); name != "" && name != "-" {
			into[strings.ToLower(name)] = true
			jsonNames(f.Type, into)
		}
	}
}

type fieldKeeper struct {
	in   *bufio.Reader
	out  []byte
	keep map[string]bool
	esc  [6]byte
}

func keepFields(r io.Reader, keep map[string]bool) ([]byte, error) {
	k := &fieldKeeper{in: bufio.NewReaderSize(r, 64<<10), keep: keep}
	if err := k.value(true, 0); err != nil {
		if errors.Is(err, io.EOF) {
			err = io.ErrUnexpectedEOF
		}
		return nil, err
	}
	switch b, err := k.token(); {
	case err == nil:
		return nil, fmt.Errorf("unexpected %q after the payload", b)
	case !errors.Is(err, io.EOF):
		return nil, err
	}
	return k.out, nil
}

func (k *fieldKeeper) token() (byte, error) {
	for {
		b, err := k.in.ReadByte()
		if err != nil || !jsonSpace(b) {
			return b, err
		}
	}
}

func jsonSpace(b byte) bool { return b == ' ' || b == '\n' || b == '\r' || b == '\t' }

func (k *fieldKeeper) write(kept bool, b ...byte) error {
	if !kept {
		return nil
	}
	if len(k.out)+len(b) > MaxInput {
		return errInputTooLarge
	}
	k.out = append(k.out, b...)
	return nil
}

func (k *fieldKeeper) value(kept bool, depth int) error {
	if depth > maxToolNest {
		return errors.New("hook input nests too deeply")
	}
	b, err := k.token()
	if err != nil {
		return err
	}
	switch b {
	case '{':
		return k.object(kept, depth)
	case '[':
		return k.array(kept, depth)
	case '"':
		if kept {
			return k.text()
		}
		return k.skipText()
	}
	return k.scalar(kept, b)
}

func (k *fieldKeeper) object(kept bool, depth int) error {
	if err := k.write(kept, '{'); err != nil {
		return err
	}
	wrote := false
	for first := true; ; first = false {
		b, err := k.token()
		if err != nil {
			return err
		}
		if b == '}' && first {
			break
		}
		if b != '"' {
			return fmt.Errorf("unexpected %q where a field name belongs", b)
		}
		name, known, err := k.name()
		if err != nil {
			return err
		}
		if b, err = k.token(); err != nil {
			return err
		} else if b != ':' {
			return fmt.Errorf("unexpected %q after a field name", b)
		}
		wanted := kept && known
		if wanted && wrote {
			name = append([]byte{','}, name...)
		}
		if err := k.write(wanted, append(name, ':')...); err != nil {
			return err
		}
		wrote = wrote || wanted
		if err := k.value(wanted, depth+1); err != nil {
			return err
		}
		if b, err = k.token(); err != nil {
			return err
		} else if b == '}' {
			break
		} else if b != ',' {
			return fmt.Errorf("unexpected %q after a field", b)
		}
	}
	return k.write(kept, '}')
}

func (k *fieldKeeper) name() (raw []byte, known bool, err error) {
	raw = []byte{'"'}
	for {
		unit, err := k.unit()
		if err != nil {
			return nil, false, err
		}
		if len(raw) <= maxToolKey {
			raw = append(raw, unit...)
		}
		if unit[0] == '"' {
			break
		}
	}
	var name string
	if len(raw) > maxToolKey || json.Unmarshal(raw, &name) != nil {
		return nil, false, nil
	}
	return raw, k.keep[strings.ToLower(name)], nil
}

func (k *fieldKeeper) array(kept bool, depth int) error {
	if err := k.write(kept, '['); err != nil {
		return err
	}
	b, err := k.token()
	if err != nil {
		return err
	}
	if b != ']' {
		if err := k.in.UnreadByte(); err != nil {
			return err
		}
		for b != ']' {
			if err := k.value(kept, depth+1); err != nil {
				return err
			}
			if b, err = k.token(); err != nil {
				return err
			}
			if b != ',' && b != ']' {
				return fmt.Errorf("unexpected %q after an array element", b)
			}
			if b == ',' {
				if err := k.write(kept, ','); err != nil {
					return err
				}
			}
		}
	}
	return k.write(kept, ']')
}

func (k *fieldKeeper) scalar(kept bool, b byte) error {
	for n := 0; ; n++ {
		if b == ',' || b == '}' || b == ']' || jsonSpace(b) {
			if n == 0 {
				return fmt.Errorf("unexpected %q where a value belongs", b)
			}
			return k.in.UnreadByte()
		}
		if err := k.write(kept, b); err != nil {
			return err
		}
		var err error
		if b, err = k.in.ReadByte(); err != nil {
			return err
		}
	}
}

func (k *fieldKeeper) unit() ([]byte, error) {
	b, err := k.in.ReadByte()
	if err != nil {
		return nil, err
	}
	k.esc[0] = b
	if b != '\\' {
		return k.esc[:1], nil
	}
	if k.esc[1], err = k.in.ReadByte(); err != nil {
		return nil, err
	}
	if k.esc[1] != 'u' {
		return k.esc[:2], nil
	}
	_, err = io.ReadFull(k.in, k.esc[2:])
	return k.esc[:], err
}

func (k *fieldKeeper) skipText() error {
	for {
		chunk, err := k.in.ReadSlice('"')
		if err != nil && !errors.Is(err, bufio.ErrBufferFull) {
			return err
		}
		slashes := len(chunk)
		if err == nil {
			slashes--
		}
		end := slashes
		for slashes > 0 && chunk[slashes-1] == '\\' {
			slashes--
		}
		escaping := (end-slashes)%2 == 1
		if err == nil && !escaping {
			return nil
		}
		if err != nil && escaping {
			if _, err := k.in.ReadByte(); err != nil {
				return err
			}
		}
	}
}

func (k *fieldKeeper) text() error {
	if err := k.write(true, '"'); err != nil {
		return err
	}
	start := len(k.out)
	line, cut := start, false
	for {
		unit, err := k.unit()
		if err != nil {
			return err
		}
		late := line-start > maxToolText
		ends := unit[0] == '"'
		breaks := string(unit) == "\\n"
		if (ends || breaks) && late && !patchHead(k.out[line:]) {
			k.out, cut = k.out[:line], true
		}
		if ends {
			return k.write(true, '"')
		}
		if !cut || breaks && !late {
			if err := k.write(true, unit...); err != nil {
				return err
			}
		}
		switch {
		case breaks:
			line, cut = len(k.out), false
		case late && len(k.out)-line > maxToolLine:
			k.out, cut = k.out[:line], true
		case !late && len(k.out)-start > maxToolText+maxToolLine:
			cut = true
		}
	}
}

func patchHead(line []byte) bool {
	return bytes.HasPrefix(bytes.TrimLeft(line, " \t"), []byte(patchHeadMark))
}
