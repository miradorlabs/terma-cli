package historyresult

import (
	"bufio"
	"encoding/json"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"unicode/utf8"
)

func TestUnambiguous(t *testing.T) {
	for _, raw := range []string{`{"id":"a","ID":"b"}`, `{"t":{"a":1,"\u0061":2}}`, `"\ud801"`, `"\udc00"`, `"\u0000"`, `"\ud800\u0061"`, "\"\xff\"", `[{`} {
		if Unambiguous([]byte(raw)) {
			t.Error("accepted unsafe token")
		}
	}
	for _, raw := range []string{`{"x":"\ud83e\udd89","y":"�"}`, `[{"a":"\\u0000"},{"a":"\\udc00"}]`, `{"{":"\"}:","nested":[{},{}]}`} {
		if !Unambiguous([]byte(raw)) {
			t.Error("refused valid token")
		}
	}
}

func FuzzHistoryResultToken(f *testing.F) {
	for _, s := range []string{"", "\x00", "🦉", "\n", "\xff", `\u0000`, `\ud800`, `[{"x":1,"x":2}]`} {
		f.Add(s)
	}
	f.Fuzz(func(t *testing.T, s string) {
		if Unambiguous([]byte(s)) && (!utf8.ValidString(s) || !json.Valid([]byte(s))) {
			t.Fatal("unsafe input admitted")
		}
		if !utf8.ValidString(s) {
			return
		}
		raw, _ := json.Marshal(s)
		if Unambiguous(raw) == strings.ContainsRune(s, 0) {
			t.Fatal("escaped text policy")
		}
	})
}

func TestLineBoundary(t *testing.T) {
	const limit = 2 << 20
	for _, n := range []int{63, 64, 65, limit - 1, limit, limit + 1} {
		br := bufio.NewReaderSize(strings.NewReader(strings.Repeat("x", n-1)+"\nnext"), 64)
		var scratch []byte
		line, size, over, err := ReadLine(br, &scratch, limit)
		if over != (n > limit) {
			t.Fatalf("oversize at %d", n)
		}
		if over {
			continue
		}
		if err != nil || size != int64(n) || len(line) != n || line[n-1] != '\n' {
			t.Fatal("line boundary")
		}
		line, size, over, _ = ReadLine(br, &scratch, limit)
		if string(line) != "next" || size != 4 || over {
			t.Fatal("offset drift")
		}
	}
}

func TestTargetAdmission(t *testing.T) {
	cwd := t.TempDir()
	outside := t.TempDir()
	path := filepath.Join(cwd, "f")
	other := filepath.Join(outside, "f")
	for _, p := range []string{path, other} {
		if err := os.WriteFile(p, nil, 0600); err != nil {
			t.Fatal(err)
		}
	}
	admit := AdmitPath(func(base, target string, dir bool) bool {
		if base != cwd || !filepath.IsAbs(target) {
			t.Fatal("unresolved path")
		}
		if _, err := os.Stat(target); err != nil {
			return false
		}
		return !dir || target == cwd || target == path
	})
	local := (&url.URL{Scheme: "file", Host: "localhost", Path: filepath.ToSlash(cwd)}).String()
	if filepath.VolumeName(cwd) != "" {
		local = "file://localhost/" + filepath.ToSlash(cwd)
	}
	for _, tc := range []struct {
		name, args, command string
		want                bool
	}{
		{"Read", `{"file_path":"f"}`, "", true},
		{"NotebookRead", `{"notebook_path":"f","path":"f"}`, local, true},
		{"read_file", fmt.Sprintf(`{"filePath":"f","path":%q}`, other), "", false},
		{"view_file", fmt.Sprintf(`{"AbsolutePath":%q}`, other), "", false},
		{"Grep", `{"paths":["f","missing"]}`, "", false},
		{"Glob", `{"path":"f"}`, "", true},
		{"LS", `{"path":"."}`, "", true},
		{"Read", `{"file_path":"missing"}`, "", false},
		{"Read", `{}`, "", false},
		{"Read", `{"path":"a/../f"}`, "", false},
		{"Read", `{"path":"f","path":"f"}`, "", false},
		{"Read", `{"path":"f","workdir":null}`, "", false},
		{"Read", `{"path":"f","cwd":"."}`, outside, false},
		{"shell", `{"workdir":"file://remote/x"}`, "", false},
		{"shell", `{}`, "file:///x/%2e%2e/x", false},
		{"shell", `{}`, "file:///x?query", false},
		{"shell", `{}`, local, true},
	} {
		if admit.Allows(cwd, tc.name, tc.args, tc.command) != tc.want {
			t.Errorf("unexpected %s target admission, want %t", tc.name, tc.want)
		}
	}
	var none AdmitPath
	if none.Allows(cwd, "read", `{"path":"f"}`, "") || !none.Allows(cwd, "Grep", `{}`, "") || !none.Allows(cwd, "Glob", `{"path":"."}`, "") {
		t.Fatal("missing check or recovered cwd")
	}
	if os.Symlink(other, filepath.Join(cwd, "link")) == nil && admit.Allows(cwd, "Read", `{"path":"link"}`, "") {
		t.Fatal("accepted foreign symlink parent")
	}
}

func TestResultPartStream(t *testing.T) {
	raw := []byte(`[null,{"ignored":{"text":"nested"}},{"te\u0078t":"a","TYPE":"text"},{"text":null},{"type":"text","text":" 🦉 "},{"text":[]},{"type":"text","text":"b"}]`)
	var got TextJoiner
	if !Unambiguous(raw) || !VisitParts(raw, func(part TextPart) {
		if part.Type == "text" && part.TextKind == '"' {
			got.Add(part.Text, "\n")
		}
	}) || got.String() != "a\n 🦉 \nb" {
		t.Fatal("invalid streamed text sequence")
	}
	for _, bad := range []string{`[{"text":"ok"},{"text":"x","TEXT":"y"}]`, `[{"type":"ok"},{"ty\u0070e":"text","type":"x"}]`, `[{"text":"x"},{"text":"\u0000"}]`} {
		if Unambiguous([]byte(bad)) {
			t.Error("ambiguous part accepted")
		}
	}
}

func FuzzResultPartStream(f *testing.F) {
	for _, seed := range []string{`[{"text":"one","type":"text"},{"text":"two"}]`, `[null,{"TEXT":"\ud83e\udd89"}]`, `[{"text":{"text":"nested"}},3]`, `[]`} {
		f.Add(seed)
	}
	f.Fuzz(func(t *testing.T, raw string) {
		if len(raw) > 65536 || !strings.HasPrefix(raw, "[") || !Unambiguous([]byte(raw)) {
			return
		}
		var parts []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal([]byte(raw), &parts) != nil {
			return
		}
		var want strings.Builder
		for _, p := range parts {
			want.WriteString(p.Text)
		}
		var got TextJoiner
		if !VisitParts([]byte(raw), func(part TextPart) { got.Add(part.Text, "") }) || got.String() != want.String() {
			t.Fatal("streamed text differs from decoded array")
		}
	})
}
