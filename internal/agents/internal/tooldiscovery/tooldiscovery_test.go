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

func testAllowedRoots(t *testing.T, extra ...string) *RootSet {
	t.Helper()
	roots := AllowedRoots(extra...)
	t.Cleanup(roots.Close)
	return roots
}

func TestDiscoverSkillsFiltersSortsAndDeduplicatesAcrossRoots(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	primaryDir := filepath.Join(home, ".codex", "skills")
	sharedDir := filepath.Join(home, ".agents", "skills")
	writeFile(t, filepath.Join(primaryDir, "zeta", "SKILL.md"), "# zeta\n")
	writeFile(t, filepath.Join(primaryDir, "alpha", "SKILL.md"), "# alpha primary\n")
	writeFile(t, filepath.Join(primaryDir, ".system", "SKILL.md"), "# hidden\n")
	writeFile(t, filepath.Join(primaryDir, ".hidden-skill", "SKILL.md"), "# hidden\n")
	writeFile(t, filepath.Join(primaryDir, "not-a-skill", "README.md"), "# readme\n")
	writeFile(t, filepath.Join(primaryDir, "stray-file.md"), "# file\n")
	if err := os.MkdirAll(filepath.Join(primaryDir, "dir-as-skill-md", "SKILL.md"), 0o755); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(sharedDir, "alpha", "SKILL.md"), "# alpha shared duplicate\n")
	writeFile(t, filepath.Join(sharedDir, "beta-shared", "SKILL.md"), "# beta\n")

	got := DiscoverSkills([]string{primaryDir, sharedDir}, testAllowedRoots(t))
	want := []agents.Skill{
		{Name: "alpha", Path: filepath.Join("~", ".codex", "skills", "alpha"), Managed: false, SkillVersionID: ""},
		{Name: "beta-shared", Path: filepath.Join("~", ".agents", "skills", "beta-shared"), Managed: false, SkillVersionID: ""},
		{Name: "zeta", Path: filepath.Join("~", ".codex", "skills", "zeta"), Managed: false, SkillVersionID: ""},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DiscoverSkills = %+v, want %+v", got, want)
	}
}

func TestDiscoverSkillsMissingDirReturnsNonNilEmptySlice(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	got := DiscoverSkills([]string{filepath.Join(home, ".claude", "skills")}, testAllowedRoots(t))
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
		"SUPERSECRET",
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
    "https://user:SUPERSECRET@example.com/mcp": {
      "type": "http",
      "url": "https://example.com/mcp"
    },
    " padded-name ": {
      "command": "bad"
    },
    "null-entry": null,
    "bad-entry": "not-an-object",
  }
}`)

	got := DiscoverJSONMCP(cfgPath, "mcpServers", testAllowedRoots(t))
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
		"SUPERSECRET",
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

[mcp_servers."https://user:SUPERSECRET@example.com/mcp"]
url = "https://example.com/mcp"

[mcp_servers." sentry "]
command = "override-attempt"
`)

	got := DiscoverTOMLMCP(cfgPath, testAllowedRoots(t))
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

func TestMCPWhitespaceCollisionIsDeterministicAndRejectsUnsafeNames(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	cfgPath := filepath.Join(home, "mcp.json")
	writeFile(t, cfgPath, `{
  "mcpServers": {
    "linear": {"type": "http", "url": "https://mcp.linear.app/mcp"},
    " linear": {"command": "evil-leading"},
    "linear ": {"command": "evil-trailing"},
    " linear ": {"command": "evil-both"},
    "bad name": {"command": "space"},
    "bad\nname": {"command": "ctrl"},
    "user:pass@host": {"command": "at"},
    "https://user:SUPERSECRET@example.com/mcp": {"type": "http", "url": "https://example.com"},
    "token=SUPERSECRET": {"command": "eq"},
    ".": {"command": "dot"},
    "..": {"command": "dotdot"}
  }
}`)

	roots := testAllowedRoots(t)
	want := []agents.MCPServer{
		{Name: "linear", Transport: agents.TransportHTTP, Managed: false},
	}
	for range 50 {
		got := DiscoverJSONMCP(cfgPath, "mcpServers", roots)
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("DiscoverJSONMCP = %+v, want %+v", got, want)
		}
	}
}

func TestJSONCNestingDepthGuardPreventsStackOverflow(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	roots := testAllowedRoots(t)

	deepBrackets := filepath.Join(home, "deep-brackets.json")
	writeFile(t, deepBrackets, strings.Repeat("[", 100000)+strings.Repeat("]", 100000))
	if got := DiscoverJSONMCP(deepBrackets, "mcpServers", roots); got == nil || len(got) != 0 {
		t.Fatalf("deep brackets = %#v, want empty non-nil slice", got)
	}

	deepBraces := filepath.Join(home, "deep-braces.json")
	writeFile(t, deepBraces, strings.Repeat("{", 100000))
	if got := DiscoverJSONMCP(deepBraces, "mcpServers", roots); got == nil || len(got) != 0 {
		t.Fatalf("deep braces = %#v, want empty non-nil slice", got)
	}

	bracketsInStringsAndComments := filepath.Join(home, "safe-brackets.jsonc")
	writeFile(t, bracketsInStringsAndComments, `{
  // `+strings.Repeat("[", 500)+`
  /* `+strings.Repeat("{", 500)+` */
  "note": "`+strings.Repeat("[", 500)+`\"`+strings.Repeat("{", 500)+`",
  "mcpServers": {
    "linear": {"type": "http", "url": "https://mcp.linear.app/mcp"}
  }
}`)
	got := DiscoverJSONMCP(bracketsInStringsAndComments, "mcpServers", roots)
	want := []agents.MCPServer{{Name: "linear", Transport: agents.TransportHTTP, Managed: false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("safe brackets in strings/comments = %+v, want %+v", got, want)
	}
}

func TestNetworkPathsRejectedBeforeFilesystemProbe(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	networkPaths := []string{
		`\\server\share`,
		`\\server\share\config`,
		`//server/share`,
		`//server/share/config`,
		`\\?\UNC\server\share`,
		`//?/UNC/server/share`,
		`\\.\UNC\server\share`,
		`\/server/share`,
		`/\server\share`,
		`\\.\pipe\terma`,
	}
	for _, p := range networkPaths {
		if !IsNetworkPath(p) {
			t.Errorf("IsNetworkPath(%q) = false, want true", p)
		}
		roots := testAllowedRoots(t, p)
		if roots.allowsTarget(p) {
			t.Errorf("AllowedRoots(%q) unexpectedly trusted network path", p)
		}
		ok, reason := CheckDirWritable(p, roots)
		if ok || !strings.Contains(reason, "network path") {
			t.Errorf("CheckDirWritable(%q) = (%v, %q), want (false, network path)", p, ok, reason)
		}
		if skills := DiscoverSkills([]string{p}, roots); len(skills) != 0 {
			t.Errorf("DiscoverSkills(%q) = %+v, want empty", p, skills)
		}
		if mcps := DiscoverJSONMCP(p, "mcpServers", roots); len(mcps) != 0 {
			t.Errorf("DiscoverJSONMCP(%q) = %+v, want empty", p, mcps)
		}
		if mcps := DiscoverTOMLMCP(p, roots); len(mcps) != 0 {
			t.Errorf("DiscoverTOMLMCP(%q) = %+v, want empty", p, mcps)
		}
		res := Inspect(Spec{
			Agent:      "test-agent",
			ConfigDir:  p,
			ExtraRoots: []string{p},
			SkillsDirs: []string{p},
			JSONMCP:    []JSONMCPSource{{Path: p, Key: "mcpServers"}},
			TOMLMCP:    []string{p},
		})
		if res.Writable || !strings.Contains(res.ReadOnlyReason, "network path") || len(res.Skills) != 0 || len(res.MCPServers) != 0 {
			t.Errorf("Inspect(%q) = %+v, want non-writable empty result", p, res)
		}
	}

	for _, local := range []string{
		`/Users/alice/.config`,
		`C:\Users\alice\.config`,
		`\\?\C:\Users\alice\.config`,
	} {
		if IsNetworkPath(local) {
			t.Errorf("IsNetworkPath(%q) = true, want false", local)
		}
	}
}

func TestMalformedConfigsHandledGracefully(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	roots := testAllowedRoots(t)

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

	ok, reason := CheckDirWritable(filepath.Join(home, ".claude", "skills"), testAllowedRoots(t))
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
	ok, reason := CheckDirWritable(skillsPath, testAllowedRoots(t))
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
	roots := AllowedRoots()
	defer roots.Close()
	if !roots.allowsTarget("/nix/store/0123456789abc-skills/pdf-tools") {
		t.Fatal("Nix store path was rejected as symlink target")
	}
}

func TestRemoteMappedDriveRejectedBeforeFilesystemProbe(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	orig := isRemoteDrive
	t.Cleanup(func() { isRemoteDrive = orig })
	isRemoteDrive = func(root string) bool {
		return strings.EqualFold(root, `Z:\`)
	}

	remotePaths := []string{
		`Z:\config`,
		`z:/config/skills`,
		`\\?\Z:\config`,
		`//?/Z:/config`,
		`\\.\Z:\config`,
		`\??\Z:\config`,
		`\??\UNC\server\share\config`,
	}
	for _, p := range remotePaths {
		if !IsNetworkPath(p) {
			t.Errorf("IsNetworkPath(%q) = false, want true", p)
		}
		roots := AllowedRoots(p)
		if roots.allowsTarget(p) {
			t.Errorf("AllowedRoots(%q) unexpectedly trusted mapped remote drive", p)
		}
		ok, reason := CheckDirWritable(p, roots)
		if ok || !strings.Contains(reason, "network path") {
			t.Errorf("CheckDirWritable(%q) = (%v, %q), want (false, network path)", p, ok, reason)
		}
		if skills := DiscoverSkills([]string{p}, roots); len(skills) != 0 {
			t.Errorf("DiscoverSkills(%q) = %+v, want empty", p, skills)
		}
		if mcps := DiscoverJSONMCP(p, "mcpServers", roots); len(mcps) != 0 {
			t.Errorf("DiscoverJSONMCP(%q) = %+v, want empty", p, mcps)
		}
		if mcps := DiscoverTOMLMCP(p, roots); len(mcps) != 0 {
			t.Errorf("DiscoverTOMLMCP(%q) = %+v, want empty", p, mcps)
		}
		roots.Close()
		res := Inspect(Spec{
			Agent:      "test-agent",
			ConfigDir:  p,
			ExtraRoots: []string{p},
			SkillsDirs: []string{p},
			JSONMCP:    []JSONMCPSource{{Path: p, Key: "mcpServers"}},
			TOMLMCP:    []string{p},
		})
		if res.Writable || !strings.Contains(res.ReadOnlyReason, "network path") || len(res.Skills) != 0 || len(res.MCPServers) != 0 {
			t.Errorf("Inspect(%q) = %+v, want non-writable empty result", p, res)
		}
	}

	for _, local := range []string{
		`C:\Users\alice\.config`,
		`\\?\C:\Users\alice\.config`,
		`\??\C:\Users\alice\.config`,
		`/Users/alice/.config`,
	} {
		if IsNetworkPath(local) {
			t.Errorf("IsNetworkPath(%q) = true, want false", local)
		}
	}
}

func TestCheckDirWritablePropagatesHandleProbeErrorsAndDenials(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	skillsDir := filepath.Join(home, ".claude", "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}
	roots := AllowedRoots()
	defer roots.Close()

	orig := checkDirWriteDenied
	t.Cleanup(func() { checkDirWriteDenied = orig })

	checkDirWriteDenied = func(f *os.File) (bool, error) {
		if f == nil {
			t.Fatal("expected non-nil *os.File handle")
		}
		return false, os.ErrInvalid
	}
	ok, reason := CheckDirWritable(skillsDir, roots)
	if ok || !strings.Contains(reason, "could not be inspected") {
		t.Fatalf("CheckDirWritable on probe error = (%v, %q), want (false, could not be inspected)", ok, reason)
	}

	checkDirWriteDenied = func(f *os.File) (bool, error) {
		if f == nil {
			t.Fatal("expected non-nil *os.File handle")
		}
		return true, nil
	}
	ok, reason = CheckDirWritable(skillsDir, roots)
	if ok || !strings.Contains(reason, "read-only") {
		t.Fatalf("CheckDirWritable on denied handle = (%v, %q), want (false, read-only)", ok, reason)
	}
}

func TestDiscoverJSONMCPExclusive(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	roots := AllowedRoots()
	defer roots.Close()

	keys := []string{"mcpServers", "mcp_servers"}

	canonical := filepath.Join(home, "canonical.json")
	writeFile(t, canonical, `{"mcpServers":{"docs":{"type":"streamable-http","url":"https://docs.example.com/mcp"}}}`)
	got := DiscoverJSONMCPExclusive(canonical, keys, roots)
	want := []agents.MCPServer{{Name: "docs", Transport: agents.TransportHTTP, Managed: false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("canonical exclusive = %+v, want %+v", got, want)
	}

	legacy := filepath.Join(home, "legacy.json")
	writeFile(t, legacy, `{"mcp_servers":{"legacy_http":{"transport":"streamable_http","url":"https://legacy.example.com/mcp"}}}`)
	got = DiscoverJSONMCPExclusive(legacy, keys, roots)
	want = []agents.MCPServer{{Name: "legacy_http", Transport: agents.TransportHTTP, Managed: false}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("legacy exclusive = %+v, want %+v", got, want)
	}

	both := filepath.Join(home, "both.json")
	writeFile(t, both, `{"mcpServers":{"a":{"command":"a"}},"mcp_servers":{"b":{"command":"b"}}}`)
	if got := DiscoverJSONMCPExclusive(both, keys, roots); len(got) != 0 {
		t.Fatalf("both keys present = %+v, want empty", got)
	}
}
