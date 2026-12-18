package pi

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/semconv"
)

func TestPiResolveWindowsPathMatchesPi(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("testdata", "resolve_paths_windows.json"))
	if err != nil {
		t.Fatal(err)
	}
	var oracle struct {
		Cwd, Home string
		Cases     []struct{ Input, Resolved string }
	}
	if err := json.Unmarshal(data, &oracle); err != nil {
		t.Fatal(err)
	}
	for _, c := range oracle.Cases {
		if got := resolvePiPath(c.Input, oracle.Cwd, oracle.Home); got != c.Resolved {
			t.Errorf("resolvePiPath(%q) = %q, want %q", c.Input, got, c.Resolved)
		}
	}
	for in, want := range map[string]string{
		`\rooted\r.txt`:           `C:\rooted\r.txt`,
		"/usr/x.txt":              `C:\usr\x.txt`,
		`\\server\share\x.txt`:    "",
		"//server/share/x.txt":    "",
		"D:drive-relative.txt":    "",
		"file:///C:/a%5cb":        "",
		"file:///C:/a%2Fb":        "",
		"file:///home/x.txt":      "",
		"file://host/C:/x.txt":    "",
		"file:///C:/x/../y.txt?q": `C:\y.txt`,
	} {
		if got := resolvePiPath(in, oracle.Cwd, oracle.Home); got != want {
			t.Errorf("resolvePiPath(%q) = %q, want %q", in, got, want)
		}
	}
	if got := resolvePiPath("~/x.txt", oracle.Cwd, "/home/user"); got != "" {
		t.Errorf("a POSIX home under a Windows cwd = %q", got)
	}
	if got := resolvePiPath("x.txt", `C:/Users/user/work/repo`, oracle.Home); got != `C:\Users\user\work\repo\x.txt` {
		t.Errorf("a forward-slash Windows cwd = %q", got)
	}
	if got := filesOfPiTool("edit", "/c/Users/user/a.go", oracle.Cwd, oracle.Home); got != `C:\Users\user\a.go` {
		t.Errorf("a Git Bash path an edit names = %q", got)
	}
}

func TestPiHistoryRecordsWindowsEdits(t *testing.T) {
	t.Parallel()
	path := hWrite(t, t.TempDir(),
		`{"type":"session","version":3,"id":"`+hSID+`","timestamp":"2026-11-27T15:34:35.858Z","cwd":"C:\\Users\\me\\repo"}`,
		`{"type":"message","id":"u1","parentId":null,"timestamp":"2026-11-27T15:34:35.944Z","message":{"role":"user","content":"hi"}}`,
		`{"type":"message","id":"a1","parentId":"u1","timestamp":"2026-11-27T15:34:35.983Z","message":{"role":"assistant","content":[{"type":"toolCall","id":"c1","name":"write","arguments":{"path":"src\\a.go","content":"x"}},{"type":"toolCall","id":"c2","name":"edit","arguments":{"path":"/c/Users/me/repo/b.go"}}],"provider":"fake","model":"m","stopReason":"toolUse","timestamp":1795793675954}}`,
		`{"type":"message","id":"t1","parentId":"a1","timestamp":"2026-11-27T15:34:35.989Z","message":{"role":"toolResult","toolCallId":"c1","toolName":"write","content":[],"isError":false,"durationMs":2,"timestamp":1795793675989}}`,
		`{"type":"message","id":"t2","parentId":"t1","timestamp":"2026-11-27T15:34:35.990Z","message":{"role":"toolResult","toolCallId":"c2","toolName":"edit","content":[],"isError":false,"durationMs":2,"timestamp":1795793675990}}`,
	)
	out, err := hRead(t, path, hSID, true)
	if err != nil {
		t.Fatal(err)
	}
	var touched []string
	for _, r := range out.supp {
		if r.EventName != semconv.TermaFilesTouchedEvent {
			continue
		}
		for _, v := range hAttr(r.Attributes, semconv.TermaFilesPathsKey).GetArrayValue().GetValues() {
			touched = append(touched, v.GetStringValue())
		}
	}
	if want := []string{`C:\Users\me\repo\src\a.go`, `C:\Users\me\repo\b.go`}; !slices.Equal(touched, want) {
		t.Errorf("touched = %q, want %q", touched, want)
	}
}
