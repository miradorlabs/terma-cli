package tooldiscovery

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestDiscoverSkillsFiltersAndSorts(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	skillsDir := filepath.Join(home, ".claude", "skills")
	writeFile(t, filepath.Join(skillsDir, "zeta", "SKILL.md"), "# zeta\n")
	writeFile(t, filepath.Join(skillsDir, "alpha", "SKILL.md"), "# alpha\n")
	writeFile(t, filepath.Join(skillsDir, ".system", "SKILL.md"), "# hidden\n")
	writeFile(t, filepath.Join(skillsDir, ".hidden-skill", "SKILL.md"), "# hidden\n")
	writeFile(t, filepath.Join(skillsDir, "not-a-skill", "README.md"), "# readme\n")
	writeFile(t, filepath.Join(skillsDir, "stray-file.md"), "# file\n")
	if err := os.MkdirAll(filepath.Join(skillsDir, "dir-as-skill-md", "SKILL.md"), 0o755); err != nil {
		t.Fatal(err)
	}

	got := DiscoverSkills(skillsDir, AllowedRoots(filepath.Dir(skillsDir)))
	want := []agents.Skill{
		{Name: "alpha", Path: filepath.Join("~", ".claude", "skills", "alpha"), Managed: false, SkillVersionID: ""},
		{Name: "zeta", Path: filepath.Join("~", ".claude", "skills", "zeta"), Managed: false, SkillVersionID: ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DiscoverSkills = %+v, want %+v", got, want)
	}
}

func TestDiscoverSkillsMissingDirReturnsNonNilEmptySlice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	got := DiscoverSkills(filepath.Join(home, ".claude", "skills"), AllowedRoots(home))
	if got == nil || len(got) != 0 {
		t.Fatalf("DiscoverSkills(missing) = %#v, want empty non-nil slice", got)
	}
}

func TestDiscoverJSONMCPAndRedaction(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	secrets := []string{
		"SUPER_SECRET_API_KEY_12345",
		"Bearer top-secret-jwt-token",
		"https://alice:hunter2@mcp.internal.example/v1/mcp?token=query_secret",
		"--password=cli_arg_secret",
		"CUSTOM_SECRET_HEADER_VALUE",
		"sk-live-secret-env-value",
	}

	cfgPath := filepath.Join(home, ".claude.json")
	writeFile(t, cfgPath, `{
  // JSONC comment should be tolerated
  "mcpServers": {
    "zebra-http": {
      "type": "streamable-http",
      "url": "https://alice:hunter2@mcp.internal.example/v1/mcp?token=query_secret",
      "headers": {
        "Authorization": "Bearer top-secret-jwt-token",
        "X-Secret": "CUSTOM_SECRET_HEADER_VALUE"
      }
    },
    "alpha-stdio": {
      "command": "npx",
      "args": ["-y", "@example/mcp", "--password=cli_arg_secret"],
      "env": {
        "API_KEY": "SUPER_SECRET_API_KEY_12345",
        "TOKEN": "sk-live-secret-env-value"
      }
    },
    "beta-sse": {
      "url": "https://mcp.example.com/events/sse"
    },
    "gamma-explicit-sse": {
      "type": "sse",
      "url": "https://mcp.example.com/stream"
    },
    "delta-array-cmd": {
      "type": "local",
      "command": ["node", "server.js", "--password=cli_arg_secret"]
    },
    "epsilon-remote": {
      "type": "remote",
      "url": "https://remote.example.com/rpc"
    },
    "mystery": {
      "foo": "bar"
    },
    "null-entry": null,
    "bad-entry": "not-an-object",
  }
}`)

	got := DiscoverJSONMCP(cfgPath, "mcpServers", AllowedRoots(home))
	want := []agents.MCPServer{
		{Name: "alpha-stdio", Transport: agents.TransportStdio, Managed: false},
		{Name: "beta-sse", Transport: agents.TransportSSE, Managed: false},
		{Name: "delta-array-cmd", Transport: agents.TransportStdio, Managed: false},
		{Name: "epsilon-remote", Transport: agents.TransportHTTP, Managed: false},
		{Name: "gamma-explicit-sse", Transport: agents.TransportSSE, Managed: false},
		{Name: "mystery", Transport: agents.TransportUnknown, Managed: false},
		{Name: "zebra-http", Transport: agents.TransportHTTP, Managed: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DiscoverJSONMCP = %+v, want %+v", got, want)
	}

	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range secrets {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("JSON output leaked secret %q: %s", secret, encoded)
		}
	}
}

func TestDiscoverTOMLMCPAndRedaction(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	secrets := []string{
		"TOML_SECRET_ENV_VALUE",
		"Bearer toml-secret-header-token",
		"https://bob:tomlpass@mcp.example.org/mcp?api_key=toml_query_secret",
		"--api-key=toml_arg_secret",
		"MY_SECRET_ENV_VAR_NAME",
	}

	cfgPath := filepath.Join(home, ".codex", "config.toml")
	writeFile(t, cfgPath, `
model = "o3"

[mcp_servers.sentry]
url = "https://bob:tomlpass@mcp.example.org/mcp?api_key=toml_query_secret"
bearer_token_env_var = "MY_SECRET_ENV_VAR_NAME"
http_headers = { Authorization = "Bearer toml-secret-header-token" }

[mcp_servers.context7]
command = "npx"
args = ["-y", "@upstash/context7-mcp", "--api-key=toml_arg_secret"]

[mcp_servers.context7.env]
API_KEY = "TOML_SECRET_ENV_VALUE"

[mcp_servers.events]
url = "https://mcp.example.org/v1/sse"

[mcp_servers.empty_table]
`)

	got := DiscoverTOMLMCP(cfgPath, AllowedRoots(filepath.Dir(cfgPath)))
	want := []agents.MCPServer{
		{Name: "context7", Transport: agents.TransportStdio, Managed: false},
		{Name: "empty_table", Transport: agents.TransportUnknown, Managed: false},
		{Name: "events", Transport: agents.TransportSSE, Managed: false},
		{Name: "sentry", Transport: agents.TransportHTTP, Managed: false},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DiscoverTOMLMCP = %+v, want %+v", got, want)
	}

	encoded, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	for _, secret := range secrets {
		if strings.Contains(string(encoded), secret) {
			t.Errorf("TOML MCP output leaked secret %q: %s", secret, encoded)
		}
	}
}

func TestMalformedConfigsHandledGracefully(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	roots := AllowedRoots(home)

	badJSON := filepath.Join(home, "bad.json")
	writeFile(t, badJSON, `{not valid json`)
	if got := DiscoverJSONMCP(badJSON, "mcpServers", roots); got == nil || len(got) != 0 {
		t.Errorf("bad JSON = %#v, want empty non-nil slice", got)
	}

	badTOML := filepath.Join(home, "bad.toml")
	writeFile(t, badTOML, `[mcp_servers.broken`)
	if got := DiscoverTOMLMCP(badTOML, roots); got == nil || len(got) != 0 {
		t.Errorf("bad TOML = %#v, want empty non-nil slice", got)
	}

	wrongShapeJSON := filepath.Join(home, "shape.json")
	writeFile(t, wrongShapeJSON, `{"mcpServers": ["not", "an", "object"]}`)
	if got := DiscoverJSONMCP(wrongShapeJSON, "mcpServers", roots); got == nil || len(got) != 0 {
		t.Errorf("wrong shape JSON = %#v, want empty non-nil slice", got)
	}

	wrongShapeTOML := filepath.Join(home, "shape.toml")
	writeFile(t, wrongShapeTOML, `mcp_servers = "not-a-table"`)
	if got := DiscoverTOMLMCP(wrongShapeTOML, roots); got == nil || len(got) != 0 {
		t.Errorf("wrong shape TOML = %#v, want empty non-nil slice", got)
	}
}

func TestCheckDirWritableNonExistentUnderWritableParent(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	ok, reason := CheckDirWritable(filepath.Join(home, ".claude", "skills"))
	if !ok || reason != "" {
		t.Fatalf("CheckDirWritable = (%v, %q), want (true, \"\")", ok, reason)
	}
}

func TestCheckDirWritableRegularFileBlocksDir(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	skillsPath := filepath.Join(home, ".claude", "skills")
	writeFile(t, skillsPath, "not a directory")
	ok, reason := CheckDirWritable(skillsPath)
	if ok || !strings.Contains(reason, "not a directory") {
		t.Fatalf("CheckDirWritable(file) = (%v, %q), want (false, not a directory)", ok, reason)
	}
}

func TestInferTransportHandlesMalformedCredentialURLSafely(t *testing.T) {
	got := inferTransport("", "", false, "https://user:p%zzword@mcp.example.com/api")
	if got != agents.TransportHTTP {
		t.Fatalf("inferTransport(bad percent url) = %q, want %q", got, agents.TransportHTTP)
	}
	if got := inferTransport("unknown-type", "", false, ""); got != agents.TransportUnknown {
		t.Fatalf("inferTransport(unknown) = %q, want %q", got, agents.TransportUnknown)
	}
}

func TestAllowedSymlinkTargetAcceptsNixStore(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("Nix store paths are POSIX")
	}
	if !isAllowedSymlinkTarget("/nix/store/0123456789abc-skills/pdf-tools", nil) {
		t.Fatal("Nix store path was rejected as symlink target")
	}
}
