package codex

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/historyresult"
)

func TestCodexSettingsOutputTypes(t *testing.T) {
	a, b := t.TempDir(), t.TempDir()
	for _, field := range []string{"formatted_output", "aggregated_output"} {
		for _, value := range []string{`{}`, `42`, `null`, `"ok"`} {
			for _, first := range []bool{true, false} {
				item := `"item":{"` + field + `":` + value + `}`
				settings := `"type":"thread_settings_applied","thread_settings":{"cwd":` + jsonText(b) + `}`
				if first {
					item, settings = settings, item
				}
				lines := []string{
					`{"type":"session_meta","payload":{"cwd":` + jsonText(a) + `}}`,
					`{"type":"event_msg","payload":{` + item + "," + settings + `}}`,
					`{"type":"event_msg","payload":{"type":"user_message","message":"later"}}`,
					`{"type":"response_item","payload":{"type":"function_call","call_id":"c","name":"exec_command","arguments":"{}"}}`,
					`{"type":"response_item","payload":{"type":"function_call_output","call_id":"c","output":"later"}}`,
				}
				path := writeCodexRollout(t, t.TempDir(), "rollout-ctx.jsonl", strings.Join(lines, "\n"), 0600)
				for _, scan := range []bool{true, false} {
					var old, moved int
					err := (Agent{}).ReadHistory(t.Context(), agents.HistoryFile{SessionID: "ctx", Path: path}, agents.HistoryReadOptions{ScanOnly: scan}, func(s agents.HistorySegment) error {
						if s.Cwd == b {
							moved += s.RecordCount
						} else {
							old += s.RecordCount
						}
						return nil
					})
					valid := value == "null" || value[0] == '"'
					if old != 0 || valid != (err == nil) || valid && moved != 3 || !valid && moved != 0 {
						t.Errorf("field=%s settingsFirst=%t scan=%t valid=%t error=%t old=%d moved=%d", field, first, scan, valid, err != nil, old, moved)
					}
				}
			}
		}
	}
}

func TestCodexResultRootedTargets(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(repo, "docs")
	file := filepath.Join(dir, "f")
	if err := os.Mkdir(dir, 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, nil, 0600); err != nil {
		t.Fatal(err)
	}
	admit := historyresult.AdmitPath(func(cwd, target string, isDir bool) bool {
		return cwd == repo && (isDir && (target == repo || target == dir) || !isDir && target == file)
	})
	check := func(label, directory, path string, want bool) {
		t.Helper()
		workdir := jsonText(map[string]string{"workdir": directory})
		search := jsonText(map[string]string{"path": directory})
		read := jsonText(map[string]string{"path": path})
		for kind, got := range map[string]bool{
			"workdir": admit.Allows(repo, "exec_command", workdir, ""),
			"command": admit.Allows(repo, "exec_command", "{}", directory),
			"search":  admit.Allows(repo, "grep", search, ""),
			"read":    admit.Allows(repo, "read_file", read, ""),
		} {
			if got != want {
				t.Errorf("%s %s allowed=%t", label, kind, got)
			}
		}
	}
	check("relative", "docs", filepath.Join("docs", "f"), true)
	check("absolute", dir, file, true)
	check("URL", fileURL(dir), fileURL(file), true)
	check("root", filepath.VolumeName(repo)+string(filepath.Separator), filepath.VolumeName(repo)+filepath.FromSlash("/docs/f"), false)
	if runtime.GOOS == "windows" {
		check("slash", "/", "/docs/f", false)
		check("backslash", `\`, `\docs\f`, false)
		check("rooted directory", `\docs`, `\docs/f`, false)
		check("drive relative", `C:docs`, `C:docs\f`, false)
		check("other drive", `Q:\docs`, `Q:\docs\f`, false)
	}
}
