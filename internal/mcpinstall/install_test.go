package mcpinstall

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const testURL = "https://mcp.example.test/mcp"

func jsonTarget(path string) Target {
	return Target{
		Agent:    "alpha",
		Writable: true,
		Install: &agents.MCPInstallTarget{
			Path:     path,
			Format:   agents.MCPInstallFormatJSON,
			Keys:     []string{"mcpServers"},
			URLField: "url",
			Extra:    map[string]any{"type": "http"},
			SignIn:   "alpha mcp login {name}",
		},
	}
}

func tomlTarget(path string) Target {
	return Target{
		Agent:    "beta",
		Writable: true,
		Install:  &agents.MCPInstallTarget{Path: path, Format: agents.MCPInstallFormatTOML, URLField: "url"},
	}
}

func install(t *testing.T, targets ...Target) (Response, error) {
	t.Helper()
	return Install(Request{Name: "terma", URL: testURL, Targets: targets})
}

func write(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

func read(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func TestInstallWritesEachFileInItsOwnStyle(t *testing.T) {
	cases := []struct {
		name, file, before, want string
		target                   func(string) Target
	}{
		{
			name: "a missing JSON file is created", file: "new/mcp.json", target: jsonTarget,
			want: "{\n  \"mcpServers\": {\n    \"terma\": {\n      \"type\": \"http\",\n      \"url\": \"" + testURL + "\"\n    }\n  }\n}\n",
		},
		{
			name: "an indented JSON file keeps its indent and its other servers", file: "mcp.json", target: jsonTarget,
			before: "{\n\t\"theme\": \"dark\",\n\t\"mcpServers\": {\n\t\t\"other\": {\"command\": \"npx\"}\n\t}\n}\n",
			want:   "{\n\t\"theme\": \"dark\",\n\t\"mcpServers\": {\n\t\t\"other\": {\"command\": \"npx\"},\n\t\t\"terma\": {\n\t\t\t\"type\": \"http\",\n\t\t\t\"url\": \"" + testURL + "\"\n\t\t}\n\t}\n}\n",
		},
		{
			name: "a compact JSON file stays compact", file: "mcp.json", target: jsonTarget,
			before: `{"mcpServers":{"other":{"url":"https://other.example.test/mcp"}}}`,
			want:   `{"mcpServers":{"other":{"url":"https://other.example.test/mcp"},"terma":{"type":"http","url":"` + testURL + `"}}}` + "\n",
		},
		{
			name: "comments and a trailing comma survive", file: "mcp.jsonc", target: jsonTarget,
			before: "{\n  // mine\n  \"theme\": \"x\",\n  // tail\n}\n",
			want:   "{\n  // mine\n  \"theme\": \"x\",\n  // tail\n  \"mcpServers\": {\n    \"terma\": {\n      \"type\": \"http\",\n      \"url\": \"" + testURL + "\"\n    }\n  }\n}\n",
		},
		{
			name: "a null server map is replaced", file: "mcp.json", target: jsonTarget,
			before: "{\"mcpServers\": null}\n",
			want:   "{\"mcpServers\": {\"terma\":{\"type\":\"http\",\"url\":\"" + testURL + "\"}}}\n",
		},
		{
			name: "a missing TOML file is created", file: "new/config.toml", target: tomlTarget,
			want: "[mcp_servers.terma]\nurl = \"" + testURL + "\"\n",
		},
		{
			name: "a TOML file keeps what it has", file: "config.toml", target: tomlTarget,
			before: "model = \"m\"\n\n[mcp_servers.other]\ncommand = \"npx\"\n\n[tui]\nx = 1",
			want:   "model = \"m\"\n\n[mcp_servers.other]\ncommand = \"npx\"\n\n[tui]\nx = 1\n\n[mcp_servers.terma]\nurl = \"" + testURL + "\"\n",
		},
		{
			name: "a CRLF TOML file keeps its line endings", file: "config.toml", target: tomlTarget,
			before: "model = \"m\"\r\n",
			want:   "model = \"m\"\r\n\r\n[mcp_servers.terma]\r\nurl = \"" + testURL + "\"\r\n",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), tc.file)
			if tc.before != "" {
				write(t, path, tc.before)
			}
			res, err := install(t, tc.target(path))
			if err != nil {
				t.Fatal(err)
			}
			if got := read(t, path); got != tc.want {
				t.Fatalf("file =\n%q\nwant\n%q", got, tc.want)
			}
			if len(res.Installed) != 1 || res.Installed[0].Status != StatusInstalled {
				t.Fatalf("installed = %+v, want one installed target", res.Installed)
			}
			again, err := install(t, tc.target(path))
			if err != nil {
				t.Fatal(err)
			}
			if again.Installed[0].Status != StatusAlreadyInstalled || read(t, path) != tc.want {
				t.Fatalf("second run = %+v, want already_installed and an untouched file", again.Installed)
			}
		})
	}
}

func TestInstallReportsTheServerAndHowToSignIn(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	res, err := install(t, jsonTarget(path))
	if err != nil {
		t.Fatal(err)
	}
	if res.SchemaVersion != InstallSchemaVersion || res.Server != "terma" || res.URL != testURL {
		t.Fatalf("response = %+v", res)
	}
	if got := res.Installed[0]; got.Agent != "alpha" || got.SignIn != "alpha mcp login terma" {
		t.Fatalf("installed = %+v", got)
	}
	if runtime.GOOS != "windows" {
		info, err := os.Stat(path)
		if err != nil {
			t.Fatal(err)
		}
		if info.Mode().Perm() != 0o600 {
			t.Fatalf("new file mode = %v, want 0600", info.Mode().Perm())
		}
	}
}

func TestInstallUsesANestedServerMapWhenTheFileHasOne(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	write(t, path, `{"mcp":{"servers":{"other":{"type":"remote","url":"https://other.example.test/mcp"}}}}`)
	target := jsonTarget(path)
	target.Install.Keys = []string{"mcp"}
	target.Install.NestedKey = "servers"
	if _, err := install(t, target); err != nil {
		t.Fatal(err)
	}
	want := `{"mcp":{"servers":{"other":{"type":"remote","url":"https://other.example.test/mcp"},"terma":{"type":"http","url":"` + testURL + `"}}}}` + "\n"
	if got := read(t, path); got != want {
		t.Fatalf("file = %q, want %q", got, want)
	}
}

func TestInstallWritesNothingUnlessEveryAgentCanBeUpdated(t *testing.T) {
	cases := []struct {
		name, file, before, wantErr string
		target                      func(string) Target
		mutate                      func(*Target)
	}{
		{name: "a different JSON server holds the name", file: "mcp.json", target: jsonTarget, before: `{"mcpServers":{"terma":{"url":"https://elsewhere.example.test/mcp"}}}`, wantErr: "different MCP server"},
		{name: "a different TOML server holds the name", file: "config.toml", target: tomlTarget, before: "[mcp_servers.terma]\ncommand = \"npx\"\n", wantErr: "different MCP server"},
		{name: "the JSON does not parse", file: "mcp.json", target: jsonTarget, before: `{"mcpServers": `, wantErr: "not valid JSON"},
		{name: "the JSON is not an object", file: "mcp.json", target: jsonTarget, before: `[]`, wantErr: "expected a JSON object"},
		{name: "the server map is not an object", file: "mcp.json", target: jsonTarget, before: `{"mcpServers": []}`, wantErr: "is not an object"},
		{name: "the TOML does not parse", file: "config.toml", target: tomlTarget, before: "[mcp_servers\n", wantErr: "not valid TOML"},
		{name: "the TOML servers are an inline table", file: "config.toml", target: tomlTarget, before: "mcp_servers = { other = { command = \"npx\" } }\n", wantErr: "add it by hand"},
		{name: "the agent is read-only", file: "mcp.json", target: jsonTarget, mutate: func(tg *Target) { tg.Writable, tg.ReadOnlyReason = false, "managed by Nix" }, wantErr: "managed by Nix"},
		{name: "the agent has no install target", file: "mcp.json", target: jsonTarget, mutate: func(tg *Target) { tg.Install = nil }, wantErr: "not supported"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			good := filepath.Join(dir, "good.json")
			bad := filepath.Join(dir, tc.file)
			if tc.before != "" {
				write(t, bad, tc.before)
			}
			target := tc.target(bad)
			if tc.mutate != nil {
				tc.mutate(&target)
			}
			_, err := install(t, jsonTarget(good), target)
			if err == nil || !strings.Contains(err.Error(), tc.wantErr) {
				t.Fatalf("err = %v, want one containing %q", err, tc.wantErr)
			}
			if _, statErr := os.Stat(good); statErr == nil {
				t.Fatal("the first agent was written although the second could not be")
			}
			if tc.before != "" && read(t, bad) != tc.before {
				t.Fatal("the refused file was changed")
			}
		})
	}
}

func TestInstallTreatsATrailingSlashAsTheSameServer(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	before := `{"mcpServers":{"terma":{"serverUrl":"` + testURL + `/"}}}`
	write(t, path, before)
	res, err := install(t, jsonTarget(path))
	if err != nil {
		t.Fatal(err)
	}
	if res.Installed[0].Status != StatusAlreadyInstalled || read(t, path) != before {
		t.Fatalf("installed = %+v, want already_installed and an untouched file", res.Installed)
	}
}

func TestInstallNeedsAnAgent(t *testing.T) {
	if _, err := install(t); err == nil || !strings.Contains(err.Error(), "--agent") {
		t.Fatalf("err = %v, want the --agent hint", err)
	}
}

func TestInstallKeepsCRLFAndAByteOrderMarkInJSON(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	write(t, path, "\xEF\xBB\xBF{\r\n  \"theme\": \"x\"\r\n}\r\n")
	if _, err := install(t, jsonTarget(path)); err != nil {
		t.Fatal(err)
	}
	want := "\xEF\xBB\xBF{\r\n  \"theme\": \"x\",\r\n  \"mcpServers\": {\r\n    \"terma\": {\r\n      \"type\": \"http\",\r\n      \"url\": \"" + testURL + "\"\r\n    }\r\n  }\r\n}\r\n"
	if got := read(t, path); got != want {
		t.Fatalf("file = %q, want %q", got, want)
	}
}

func TestInstallDoesNotMistakeAServerNamedLikeTheNestedMap(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	write(t, path, `{"mcp":{"servers":{"type":"local","command":["npx"]}}}`)
	target := jsonTarget(path)
	target.Install.Keys = []string{"mcp"}
	target.Install.NestedKey = "servers"
	if _, err := install(t, target); err != nil {
		t.Fatal(err)
	}
	want := `{"mcp":{"servers":{"type":"local","command":["npx"]},"terma":{"type":"http","url":"` + testURL + `"}}}` + "\n"
	if got := read(t, path); got != want {
		t.Fatalf("file = %q, want %q", got, want)
	}
}

func TestInstallUsesTheLastOfDuplicateKeys(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	write(t, path, `{"mcpServers":{"a":{"url":"https://a.example.test/mcp"}},"mcpServers":{}}`)
	if _, err := install(t, jsonTarget(path)); err != nil {
		t.Fatal(err)
	}
	want := `{"mcpServers":{"a":{"url":"https://a.example.test/mcp"}},"mcpServers":{"terma":{"type":"http","url":"` + testURL + `"}}}` + "\n"
	if got := read(t, path); got != want {
		t.Fatalf("file = %q, want %q", got, want)
	}
}

func TestInstallLooksInTheAgentsOtherConfigFile(t *testing.T) {
	dir := t.TempDir()
	main, other := filepath.Join(dir, "config.jsonc"), filepath.Join(dir, "config.json")
	target := func() Target {
		tg := jsonTarget(main)
		tg.Install.OtherPaths = []string{other}
		return tg
	}
	write(t, main, "{}\n")

	write(t, other, `{"mcpServers":{"terma":{"url":"`+testURL+`"}}}`)
	res, err := install(t, target())
	if err != nil {
		t.Fatal(err)
	}
	if got := res.Installed[0]; got.Status != StatusAlreadyInstalled || !strings.HasSuffix(got.Path, "config.json") {
		t.Fatalf("installed = %+v, want already_installed in the other file", got)
	}
	if read(t, main) != "{}\n" {
		t.Fatal("a second entry was written beside the existing one")
	}

	write(t, other, `{"mcpServers":{"terma":{"url":"https://elsewhere.example.test/mcp"}}}`)
	if _, err := install(t, target()); err == nil || !strings.Contains(err.Error(), "config.json: a different MCP server") {
		t.Fatalf("err = %v, want a refusal naming the other file", err)
	}

	write(t, other, `{"mcpServers": `)
	if _, err := install(t, target()); err != nil {
		t.Fatalf("an unreadable other file blocked the install: %v", err)
	}
}

func TestInstallWritesThroughASymlinkAndKeepsTheMode(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("symlinks and POSIX modes")
	}
	dir := t.TempDir()
	target, link := filepath.Join(dir, "dotfiles", "mcp.json"), filepath.Join(dir, "mcp.json")
	write(t, target, "{}\n")
	if err := os.Chmod(target, 0o640); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, link); err != nil {
		t.Fatal(err)
	}
	if _, err := install(t, jsonTarget(link)); err != nil {
		t.Fatal(err)
	}
	if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
		t.Fatalf("the symlink was replaced: %v %v", info, err)
	}
	info, err := os.Stat(target)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode().Perm() != 0o640 || !strings.Contains(read(t, target), testURL) {
		t.Fatalf("target mode = %v, content = %q", info.Mode().Perm(), read(t, target))
	}
}

func TestInstallRefusesAFileThatChangedSinceItWasRead(t *testing.T) {
	path := filepath.Join(t.TempDir(), "mcp.json")
	write(t, path, "{}\n")
	p, err := prepare(jsonTarget(path), "terma", testURL)
	if err != nil {
		t.Fatal(err)
	}
	write(t, path, "{\"theme\": \"x\"}\n")
	if err := p.write(); err == nil || !strings.Contains(err.Error(), "changed while") {
		t.Fatalf("err = %v, want a refusal to overwrite the newer file", err)
	}
	if got := read(t, path); got != "{\"theme\": \"x\"}\n" {
		t.Fatalf("the newer file was overwritten: %q", got)
	}

	missing := filepath.Join(t.TempDir(), "mcp.json")
	p, err = prepare(jsonTarget(missing), "terma", testURL)
	if err != nil {
		t.Fatal(err)
	}
	write(t, missing, "{}\n")
	if err := p.write(); err == nil || !strings.Contains(err.Error(), "changed while") {
		t.Fatalf("err = %v, want a refusal to replace a file that appeared", err)
	}
}

func TestInstallNamesWhatWasAlreadyUpdatedWhenALaterWriteFails(t *testing.T) {
	if runtime.GOOS == "windows" || os.Getuid() == 0 {
		t.Skip("needs POSIX directory permissions")
	}
	dir := t.TempDir()
	first := filepath.Join(dir, "first.json")
	locked := filepath.Join(dir, "locked")
	second := filepath.Join(locked, "second.json")
	write(t, second, "{}\n")
	if err := os.Chmod(locked, 0o555); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o755) })
	_, err := install(t, jsonTarget(first), jsonTarget(second))
	if err == nil || !strings.Contains(err.Error(), "already updated: ") || !strings.Contains(err.Error(), "first.json") {
		t.Fatalf("err = %v, want it to name the file already updated", err)
	}
}
