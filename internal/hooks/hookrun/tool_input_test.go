package hookrun

import (
	"encoding/json"
	"io"
	"reflect"
	"runtime"
	"strings"
	"testing"
)

type toolPayload struct {
	SessionID string          `json:"session_id"`
	Count     json.RawMessage `json:"count"`
	Input     json.RawMessage `json:"tool_input"`
	Edits     []struct {
		File string `json:"file"`
	} `json:"edits"`
}

func big(n int) string { return strings.Repeat("x", n) }

func TestReadToolInputKeepsTheNamedFieldsOfALargePayload(t *testing.T) {
	t.Parallel()
	for name, payload := range map[string]string{
		"content first":    `{"tool_input":{"Content":"` + big(MaxInput) + `","Path":"/w/a.go"},"count":12,"edits":[{"file":"b.go"}],"session_id":"s1"}`,
		"content last":     `{"session_id":"s1","count":12,"edits":[{"file":"b.go"}],"tool_input":{"Path":"/w/a.go","Content":"` + big(MaxInput) + `"}}`,
		"escapes":          `{"junk":"` + strings.Repeat(`\"}\\`, MaxInput/4) + `","session_id":"s1","count":12,"edits":[{"file":"b.go"}],"tool_input":{"Path":"\/w\/a\u002ego"}}`,
		"many short lines": `{"session_id":"s1","count":12,"response":{"lines":[` + strings.Repeat(`{"Path":"x","n":[1,true,null,-2.5e3]},`, MaxInput/32) + `{}]},"edits":[{"file":"b.go","old":[[]]}],"tool_input":{"Path":"/w/a.go"}}`,
		"spaced":           " {\n\"session_id\" : \"s1\" , \"count\" : 12 , \"edits\" : [ { \"file\" : \"b.go\" } , { } ] , \"tool_input\" : { \"Path\" : \"/w/a.go\" } }" + strings.Repeat(" ", MaxInput),
	} {
		in, err := ReadToolInput[toolPayload](strings.NewReader(payload), "path")
		if err != nil {
			t.Errorf("%s: %v", name, err)
			continue
		}
		var input map[string]string
		if err := json.Unmarshal(in.Input, &input); err != nil || !reflect.DeepEqual(input, map[string]string{"Path": "/w/a.go"}) {
			t.Errorf("%s: tool input = %s, %v", name, in.Input, err)
		}
		if in.SessionID != "s1" || string(in.Count) != "12" || len(in.Edits) == 0 || in.Edits[0].File != "b.go" {
			t.Errorf("%s: got %q %s %v", name, in.SessionID, in.Count, in.Edits)
		}
	}
}

func TestReadToolInputKeepsPatchHeadersPastTheTextLimit(t *testing.T) {
	t.Parallel()
	body := strings.Repeat("+a line of the file\n", MaxInput/16)
	patch := "*** Begin Patch\n*** Add File: a.go\n" + body + "*** Update File: b \"q\".go\n" + body + "  *** Delete File: c.go\r\n+" + big(MaxInput) + "\n*** Move to: d.go\n*** " + big(2*maxToolLine) + "\n*** End Patch"
	raw, _ := json.Marshal(map[string]any{"session_id": "s1", "tool_input": patch})
	in, err := ReadToolInput[toolPayload](strings.NewReader(string(raw)))
	if err != nil {
		t.Fatal(err)
	}
	var got string
	if err := json.Unmarshal(in.Input, &got); err != nil {
		t.Fatal(err)
	}
	if len(got) > maxToolText+2*maxToolLine {
		t.Errorf("kept %d bytes of the patch", len(got))
	}
	var heads []string
	for line := range strings.SplitSeq(got, "\n") {
		if strings.HasPrefix(strings.TrimSpace(line), "*** ") {
			heads = append(heads, strings.TrimSpace(line))
		}
	}
	want := []string{"*** Begin Patch", "*** Add File: a.go", `*** Update File: b "q".go`, "*** Delete File: c.go", "*** Move to: d.go", "*** End Patch"}
	if !reflect.DeepEqual(heads, want) {
		t.Errorf("headers = %q, want %q", heads, want)
	}
}

func TestReadToolInputCutsOneLongLine(t *testing.T) {
	t.Parallel()
	in, err := ReadToolInput[toolPayload](strings.NewReader(`{"session_id":"` + big(MaxInput) + `\n*** Add File: a.go","count":1}`))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(in.SessionID, "xxx") || !strings.HasSuffix(in.SessionID, "x\n*** Add File: a.go") || len(in.SessionID) > maxToolText+2*maxToolLine {
		t.Errorf("kept %d bytes", len(in.SessionID))
	}
}

func TestReadToolInputRefusesWhatItCannotRead(t *testing.T) {
	t.Parallel()
	junk := `{"junk":"` + big(MaxInput) + `",`
	for name, payload := range map[string]string{
		"cut short":        junk + `"session_id":"s1"`,
		"cut in a string":  junk + `"session_id":"s`,
		"trailing value":   junk + `"session_id":"s1"}{}`,
		"missing colon":    junk + `"session_id" "s1"}`,
		"trailing comma":   junk + `"session_id":"s1",}`,
		"missing value":    junk + `"session_id":}`,
		"nested too deep":  junk + `"a":` + strings.Repeat("[", 1<<20),
		"too many kept":    `{"edits":[` + strings.Repeat(`{"file":"some/path/to/a/file.go"},`, MaxInput/32) + `{}]}`,
		"not valid number": junk + `"count":1x}`,
	} {
		if in, err := ReadToolInput[toolPayload](strings.NewReader(payload)); err == nil {
			t.Errorf("%s: accepted as %+v", name, in)
		}
	}
	if _, err := ReadToolInput[toolPayload](nil); err == nil {
		t.Error("a nil reader was accepted")
	}
}

type repeated struct {
	n    int64
	byte byte
}

func (r *repeated) Read(p []byte) (int, error) {
	for i := range p {
		p[i] = r.byte
	}
	r.n += int64(len(p))
	return len(p), nil
}

func TestReadToolInputBoundsItsReadAndItsMemory(t *testing.T) {
	src := &repeated{byte: 'x'}
	var before, after runtime.MemStats
	runtime.ReadMemStats(&before)
	_, err := ReadToolInput[toolPayload](io.MultiReader(strings.NewReader(`{"junk":"`), src))
	runtime.ReadMemStats(&after)
	if err == nil || !strings.Contains(err.Error(), "too large") {
		t.Errorf("err = %v, want too large", err)
	}
	if src.n > maxToolInput {
		t.Errorf("read %d bytes, want at most %d", src.n, maxToolInput)
	}
	if got := after.TotalAlloc - before.TotalAlloc; got > 64<<20 {
		t.Errorf("allocated %d bytes for a payload it skipped", got)
	}
}

func FuzzKeepFieldsMatchesUnmarshal(f *testing.F) {
	for _, s := range []string{
		`{"session_id":"a\\","count":1,"tool_input":{"path":"x","y":[{}]},"edits":[{"file":"f"},null]}`,
		`{"SESSION_ID":"a","x":{"session_id":"b"}}`, `[]`, `null`, `{"session_id":"\ud83d\ude00\"\n"} `, `{"a":"\\\"","edits":[]}`,
	} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		var want, got toolPayload
		if !strings.HasPrefix(strings.TrimSpace(s), "{") || json.Unmarshal([]byte(s), &want) != nil {
			return
		}
		keep := map[string]bool{"path": true}
		jsonNames(reflect.TypeFor[toolPayload](), keep)
		out, err := keepFields(strings.NewReader(s), keep)
		if err != nil {
			t.Fatalf("%q: %v", s, err)
		}
		if err := json.Unmarshal(out, &got); err != nil {
			t.Fatalf("%q became %q: %v", s, out, err)
		}
		if got.SessionID != want.SessionID || !strings.ContainsAny(string(want.Count), "{[\"") && string(got.Count) != string(want.Count) || !reflect.DeepEqual(got.Edits, want.Edits) {
			t.Fatalf("%q: got %+v, want %+v", s, got, want)
		}
	})
}
