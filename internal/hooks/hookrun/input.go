package hookrun

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
)

const MaxInput = 4 << 20

func ReadInput[T any](r io.Reader) (*T, error) {
	if r == nil {
		return nil, errors.New("no hook input")
	}
	data, err := io.ReadAll(io.LimitReader(r, MaxInput+1))
	if err != nil {
		return nil, err
	}
	if len(data) > MaxInput {
		return nil, errors.New("hook input too large")
	}
	var in T
	if err := json.Unmarshal(data, &in); err != nil {
		return nil, fmt.Errorf("parse hook input: %w", err)
	}
	return &in, nil
}

func JSONNumber(raw json.RawMessage, integer bool) (float64, bool, bool) {
	if len(raw) == 0 || string(raw) == "null" {
		return 0, false, false
	}
	var value float64
	if json.Unmarshal(raw, &value) != nil || math.IsNaN(value) || math.IsInf(value, 0) || value < 0 || value > 9007199254740991 || (integer && math.Trunc(value) != value) {
		return 0, true, false
	}
	return value, true, true
}
