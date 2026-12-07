package tooldiscovery

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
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

	got := DiscoverSkills([]string{primaryDir, sharedDir}, false)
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

	got := DiscoverSkills([]string{filepath.Join(home, ".claude", "skills")}, false)
	if got == nil || len(got) != 0 {
		t.Fatalf("DiscoverSkills(missing) = %#v, want empty non-nil slice", got)
	}
}

func TestDiscoverSkillsRecursiveNestedAndDepthBound(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	skillsDir := filepath.Join(home, ".pi", "agent", "skills")
	writeFile(t, filepath.Join(skillsDir, "flat", "SKILL.md"), "# flat\n")
	writeFile(t, filepath.Join(skillsDir, "flat", "nested-inside-skill", "SKILL.md"), "# ignored child\n")
	writeFile(t, filepath.Join(skillsDir, "team", "release", "SKILL.md"), "# release\n")
	writeFile(t, filepath.Join(skillsDir, "org", "backend", "migrate", "SKILL.md"), "# migrate\n")
	writeFile(t, filepath.Join(skillsDir, ".hidden", "secret", "SKILL.md"), "# hidden\n")

	tooDeep := skillsDir
	for range maxSkillScanDepth + 2 {
		tooDeep = filepath.Join(tooDeep, "d")
	}
	writeFile(t, filepath.Join(tooDeep, "SKILL.md"), "# too deep\n")

	got := DiscoverSkills([]string{skillsDir}, true)
	want := []agents.Skill{
		{Name: "flat", Path: filepath.Join("~", ".pi", "agent", "skills", "flat")},
		{Name: "migrate", Path: filepath.Join("~", ".pi", "agent", "skills", "org", "backend", "migrate")},
		{Name: "release", Path: filepath.Join("~", ".pi", "agent", "skills", "team", "release")},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DiscoverSkills(recursive) = %+v, want %+v", got, want)
	}

	gotFlat := DiscoverSkills([]string{skillsDir}, false)
	wantFlat := []agents.Skill{
		{Name: "flat", Path: filepath.Join("~", ".pi", "agent", "skills", "flat")},
	}
	if !reflect.DeepEqual(gotFlat, wantFlat) {
		t.Fatalf("DiscoverSkills(flat) = %+v, want %+v", gotFlat, wantFlat)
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
    "has space": {
      "command": "spaced-mcp"
    },
    "@scope/srv": {
      "type": "http",
      "url": "https://scoped.example.com/mcp"
    },
    "mystery": {
      "foo": "bar"
    },
    "null-entry": null,
    "bad-entry": "not-an-object",
  }
}`)

	got, status := DiscoverJSONMCP(cfgPath, "mcpServers")
	if status != agents.ConfigStatusOK {
		t.Fatalf("status = %q, want %q", status, agents.ConfigStatusOK)
	}
	wantSrc := filepath.Join("~", ".claude.json")
	want := []agents.MCPServer{
		{Name: "@scope/srv", Transport: agents.TransportHTTP, Source: wantSrc, Writable: true, Managed: false},
		{Name: "alpha-stdio", Transport: agents.TransportStdio, Source: wantSrc, Writable: true, Managed: false},
		{Name: "beta-sse", Transport: agents.TransportSSE, Source: wantSrc, Writable: true, Managed: false},
		{Name: "delta-array-cmd", Transport: agents.TransportStdio, Source: wantSrc, Writable: true, Managed: false},
		{Name: "epsilon-remote", Transport: agents.TransportHTTP, Source: wantSrc, Writable: true, Managed: false},
		{Name: "gamma-explicit-sse", Transport: agents.TransportSSE, Source: wantSrc, Writable: true, Managed: false},
		{Name: "has space", Transport: agents.TransportStdio, Source: wantSrc, Writable: true, Managed: false},
		{Name: "mystery", Transport: agents.TransportUnknown, Source: wantSrc, Writable: true, Managed: false},
		{Name: "zebra-http", Transport: agents.TransportHTTP, Source: wantSrc, Writable: true, Managed: false},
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

	got, status := DiscoverTOMLMCP(cfgPath)
	if status != agents.ConfigStatusOK {
		t.Fatalf("status = %q, want %q", status, agents.ConfigStatusOK)
	}
	wantSrc := filepath.Join("~", ".codex", "config.toml")
	want := []agents.MCPServer{
		{Name: "context7", Transport: agents.TransportStdio, Source: wantSrc, Writable: true, Managed: false},
		{Name: "empty_table", Transport: agents.TransportUnknown, Source: wantSrc, Writable: true, Managed: false},
		{Name: "events", Transport: agents.TransportSSE, Source: wantSrc, Writable: true, Managed: false},
		{Name: "sentry", Transport: agents.TransportHTTP, Source: wantSrc, Writable: true, Managed: false},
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

func TestMCPServerNameValidationAllowsRealNamesAndRejectsInvalid(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	overlong := strings.Repeat("a", maxMCPServerNameLen+1)
	cfgPath := filepath.Join(home, "mcp.json")
	writeFile(t, cfgPath, `{
  "mcpServers": {
    "plain": {"type": "http", "url": "https://plain.example.com/mcp"},
    "has space": {"command": "space-bin"},
    "@scope/srv": {"type": "http", "url": "https://scoped.example.com/mcp"},
    "": {"command": "empty"},
    "   ": {"command": "whitespace"},
    "bad\nname": {"command": "newline"},
    "bad\u0000name": {"command": "nul"},
    "`+overlong+`": {"command": "too-long"}
  }
}`)

	got, status := DiscoverJSONMCP(cfgPath, "mcpServers")
	if status != agents.ConfigStatusOK {
		t.Fatalf("status = %q, want %q", status, agents.ConfigStatusOK)
	}
	wantSrc := filepath.Join("~", "mcp.json")
	want := []agents.MCPServer{
		{Name: "@scope/srv", Transport: agents.TransportHTTP, Source: wantSrc, Writable: true},
		{Name: "has space", Transport: agents.TransportStdio, Source: wantSrc, Writable: true},
		{Name: "plain", Transport: agents.TransportHTTP, Source: wantSrc, Writable: true},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("DiscoverJSONMCP = %+v, want %+v", got, want)
	}
}

func TestJSONCNestingDepthGuardPreventsStackOverflowAndReportsMalformed(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	deepBrackets := filepath.Join(home, "deep-brackets.json")
	writeFile(t, deepBrackets, strings.Repeat("[", 100000)+strings.Repeat("]", 100000))
	if got, status := DiscoverJSONMCP(deepBrackets, "mcpServers"); got == nil || len(got) != 0 || status != agents.ConfigStatusMalformed {
		t.Fatalf("deep brackets = (%#v, %q), want (empty, %q)", got, status, agents.ConfigStatusMalformed)
	}

	deepBraces := filepath.Join(home, "deep-braces.json")
	writeFile(t, deepBraces, strings.Repeat("{", 100000))
	if got, status := DiscoverJSONMCP(deepBraces, "mcpServers"); got == nil || len(got) != 0 || status != agents.ConfigStatusMalformed {
		t.Fatalf("deep braces = (%#v, %q), want (empty, %q)", got, status, agents.ConfigStatusMalformed)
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
	got, status := DiscoverJSONMCP(bracketsInStringsAndComments, "mcpServers")
	want := []agents.MCPServer{{Name: "linear", Transport: agents.TransportHTTP, Source: filepath.Join("~", "safe-brackets.jsonc"), Writable: true}}
	if status != agents.ConfigStatusOK || !reflect.DeepEqual(got, want) {
		t.Fatalf("safe brackets in strings/comments = (%+v, %q), want (%+v, %q)", got, status, want, agents.ConfigStatusOK)
	}
}

func TestConfigStatusMalformedMissingTooLargeAndExclusive(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	if got, status := DiscoverJSONMCP(filepath.Join(home, "absent.json"), "mcpServers"); len(got) != 0 || status != agents.ConfigStatusMissing {
		t.Errorf("missing JSON = (%+v, %q), want (empty, missing)", got, status)
	}

	badJSON := filepath.Join(home, "bad.json")
	writeFile(t, badJSON, `{not valid json`)
	if got, status := DiscoverJSONMCP(badJSON, "mcpServers"); len(got) != 0 || status != agents.ConfigStatusMalformed {
		t.Errorf("bad JSON = (%+v, %q), want (empty, malformed)", got, status)
	}

	badTOML := filepath.Join(home, "bad.toml")
	writeFile(t, badTOML, `[mcp_servers.broken`)
	if got, status := DiscoverTOMLMCP(badTOML); len(got) != 0 || status != agents.ConfigStatusMalformed {
		t.Errorf("bad TOML = (%+v, %q), want (empty, malformed)", got, status)
	}

	wrongShapeJSON := filepath.Join(home, "shape.json")
	writeFile(t, wrongShapeJSON, `{"mcpServers": ["not", "an", "object"]}`)
	if got, status := DiscoverJSONMCP(wrongShapeJSON, "mcpServers"); len(got) != 0 || status != agents.ConfigStatusMalformed {
		t.Errorf("wrong shape JSON = (%+v, %q), want (empty, malformed)", got, status)
	}

	wrongShapeTOML := filepath.Join(home, "shape.toml")
	writeFile(t, wrongShapeTOML, `mcp_servers = "not-a-table"`)
	if got, status := DiscoverTOMLMCP(wrongShapeTOML); len(got) != 0 || status != agents.ConfigStatusMalformed {
		t.Errorf("wrong shape TOML = (%+v, %q), want (empty, malformed)", got, status)
	}

	hugeJSON := filepath.Join(home, "huge.json")
	hugePayload := bytes.Repeat([]byte(" "), maxMCPConfigBytes+64)
	if err := os.WriteFile(hugeJSON, hugePayload, 0o600); err != nil {
		t.Fatal(err)
	}
	if got, status := DiscoverJSONMCP(hugeJSON, "mcpServers"); len(got) != 0 || status != agents.ConfigStatusTooLarge {
		t.Errorf("huge JSON = (%+v, %q), want (empty, too_large)", got, status)
	}

	keys := []string{"mcpServers", "mcp_servers"}
	canonical := filepath.Join(home, "canonical.json")
	writeFile(t, canonical, `{"mcpServers":{"docs":{"type":"streamable-http","url":"https://docs.example.com/mcp"}}}`)
	got, status := DiscoverJSONMCPExclusive(canonical, keys)
	want := []agents.MCPServer{{Name: "docs", Transport: agents.TransportHTTP, Source: filepath.Join("~", "canonical.json"), Writable: true}}
	if status != agents.ConfigStatusOK || !reflect.DeepEqual(got, want) {
		t.Fatalf("canonical exclusive = (%+v, %q), want (%+v, ok)", got, status, want)
	}

	both := filepath.Join(home, "both.json")
	writeFile(t, both, `{"mcpServers":{"a":{"command":"a"}},"mcp_servers":{"b":{"command":"b"}}}`)
	if gotBoth, statusBoth := DiscoverJSONMCPExclusive(both, keys); len(gotBoth) != 0 || statusBoth != agents.ConfigStatusMalformed {
		t.Fatalf("both keys present = (%+v, %q), want (empty, malformed)", gotBoth, statusBoth)
	}
}

func TestNetworkPathsAndRemoteMappedDrivesRejected(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	orig := isRemoteDrive
	t.Cleanup(func() { isRemoteDrive = orig })
	isRemoteDrive = func(root string) bool {
		return strings.EqualFold(root, `Z:\`)
	}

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
		`Z:\config`,
		`z:/config/skills`,
		`\\?\Z:\config`,
		`//?/Z:/config`,
		`\\.\Z:\config`,
		`\??\Z:\config`,
		`\??\UNC\server\share\config`,
	}
	for _, p := range networkPaths {
		if !IsNetworkPath(p) {
			t.Errorf("IsNetworkPath(%q) = false, want true", p)
		}
		ok, kind, reason := CheckDirWritable(p)
		if ok || kind != agents.ReadOnlyKindNetworkPath || !strings.Contains(reason, "network path") {
			t.Errorf("CheckDirWritable(%q) = (%v, %q, %q), want (false, network_path, ...)", p, ok, kind, reason)
		}
		if skills := DiscoverSkills([]string{p}, false); len(skills) != 0 {
			t.Errorf("DiscoverSkills(%q) = %+v, want empty", p, skills)
		}
		if mcps, status := DiscoverJSONMCP(p, "mcpServers"); len(mcps) != 0 || status != agents.ConfigStatusUnreadable {
			t.Errorf("DiscoverJSONMCP(%q) = (%+v, %q), want (empty, unreadable)", p, mcps, status)
		}
		if mcps, status := DiscoverTOMLMCP(p); len(mcps) != 0 || status != agents.ConfigStatusUnreadable {
			t.Errorf("DiscoverTOMLMCP(%q) = (%+v, %q), want (empty, unreadable)", p, mcps, status)
		}
		res := Inspect(Spec{
			Agent:      "test-agent",
			ConfigDir:  p,
			SkillsDirs: []string{p},
			MCPSources: []MCPSource{{Path: p, Format: MCPFormatJSON, Key: "mcpServers"}},
		})
		if res.SkillsWritable || res.MCPWritable || res.SkillsReadOnlyKind != agents.ReadOnlyKindNetworkPath || res.MCPReadOnlyKind != agents.ReadOnlyKindNetworkPath || res.ConfigStatus != agents.ConfigStatusUnreadable {
			t.Errorf("Inspect(%q) = %+v, want network_path unreadable result", p, res)
		}
	}

	for _, local := range []string{
		`/Users/alice/.config`,
		`C:\Users\alice\.config`,
		`\\?\C:\Users\alice\.config`,
		`\??\C:\Users\alice\.config`,
	} {
		if IsNetworkPath(local) {
			t.Errorf("IsNetworkPath(%q) = true, want false", local)
		}
	}
}

func TestCheckDirAndFileWritableEdgeCases(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	ok, kind, reason := CheckDirWritable(filepath.Join(home, ".claude", "skills"))
	if !ok || kind != "" || reason != "" {
		t.Fatalf("CheckDirWritable(missing under writable parent) = (%v, %q, %q), want (true, \"\", \"\")", ok, kind, reason)
	}

	skillsPath := filepath.Join(home, ".claude", "skills")
	writeFile(t, skillsPath, "not a directory")
	ok, kind, reason = CheckDirWritable(skillsPath)
	if ok || kind != agents.ReadOnlyKindNotADirectory || !strings.Contains(reason, "not a directory") {
		t.Fatalf("CheckDirWritable(file) = (%v, %q, %q), want (false, not_a_directory, ...)", ok, kind, reason)
	}

	dirAsConfig := filepath.Join(home, ".codex", "config.toml")
	if err := os.MkdirAll(dirAsConfig, 0o755); err != nil {
		t.Fatal(err)
	}
	ok, kind, reason = CheckFileWritable(dirAsConfig)
	if ok || kind != agents.ReadOnlyKindNotAFile || !strings.Contains(reason, "not a regular file") {
		t.Fatalf("CheckFileWritable(dir) = (%v, %q, %q), want (false, not_a_file, ...)", ok, kind, reason)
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

func TestDiscoverSkillsRecursiveDoesNotStarveWhenRootExceedsEntryCap(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)

	skillsDir := filepath.Join(home, ".pi", "agent", "skills")
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		t.Fatal(err)
	}

	const (
		numDummy = maxSkillScanEntries - 46
		numValid = 100
	)
	for i := range numValid {
		writeFile(t, filepath.Join(skillsDir, fmt.Sprintf("skill-%04d", i), "SKILL.md"), "# skill\n")
	}
	for i := range numDummy {
		f, err := os.OpenFile(filepath.Join(skillsDir, fmt.Sprintf("dummy-%04d.txt", i)), os.O_CREATE|os.O_WRONLY, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		if err := f.Close(); err != nil {
			t.Fatal(err)
		}
	}

	got := DiscoverSkills([]string{skillsDir}, true)
	minExpected := maxSkillScanEntries - numDummy
	if len(got) < minExpected || len(got) > numValid {
		t.Fatalf("DiscoverSkills(recursive on %d-entry root) returned %d skills, want in [%d, %d]", numDummy+numValid, len(got), minExpected, numValid)
	}
}

func TestDriveRelativePathsRejectedConsistently(t *testing.T) {
	orig := isRemoteDrive
	t.Cleanup(func() { isRemoteDrive = orig })
	isRemoteDrive = func(string) bool { return false }

	cases := []string{
		`C:config`,
		`C:`,
		`d:sub\file.json`,
	}
	for _, p := range cases {
		if ok, kind, _ := CheckDirWritable(p); ok || kind != agents.ReadOnlyKindUnavailable {
			t.Errorf("CheckDirWritable(%q) = (%v, %q), want (false, unavailable)", p, ok, kind)
		}
		if ok, kind, _ := CheckFileWritable(p); ok || kind != agents.ReadOnlyKindUnavailable {
			t.Errorf("CheckFileWritable(%q) = (%v, %q), want (false, unavailable)", p, ok, kind)
		}
		if data, status := ReadSafeFile(p); data != nil || status != agents.ConfigStatusUnreadable {
			t.Errorf("ReadSafeFile(%q) = (%v, %q), want (nil, unreadable)", p, data, status)
		}
		if mcps, status := DiscoverJSONMCP(p, "mcpServers"); len(mcps) != 0 || status != agents.ConfigStatusUnreadable {
			t.Errorf("DiscoverJSONMCP(%q) = (%+v, %q), want (empty, unreadable)", p, mcps, status)
		}
		if skills := DiscoverSkills([]string{p}, true); len(skills) != 0 {
			t.Errorf("DiscoverSkills(%q) = %+v, want empty", p, skills)
		}
	}
}

func TestDiscoverSkillsReadsManagedMetadataAndIgnoresMalformed(t *testing.T) {
	root := t.TempDir()
	managedDir := filepath.Join(root, "managed-skill")
	if err := os.MkdirAll(managedDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managedDir, "SKILL.md"), []byte("# Managed\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(managedDir, agents.ManagedSkillMetadataFile), []byte(`{"schema_version":1,"source_url":"https://skills.sh/a/b","skill_name":"managed-skill","skill_version_id":"v-99"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	badDir := filepath.Join(root, "bad-meta-skill")
	if err := os.MkdirAll(badDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, "SKILL.md"), []byte("# Bad\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(badDir, agents.ManagedSkillMetadataFile), []byte(`{"schema_version":99,"skill_version_id":"future"}`), 0o644); err != nil {
		t.Fatal(err)
	}

	for _, recursive := range []bool{false, true} {
		got := DiscoverSkills([]string{root}, recursive)
		if len(got) != 2 {
			t.Fatalf("recursive=%v got %d skills: %+v", recursive, len(got), got)
		}
		if got[0].Name != "bad-meta-skill" || got[0].Managed || got[0].SkillVersionID != "" {
			t.Fatalf("recursive=%v bad-meta-skill = %+v, want unmanaged", recursive, got[0])
		}
		if got[1].Name != "managed-skill" || !got[1].Managed || got[1].SkillVersionID != "v-99" {
			t.Fatalf("recursive=%v managed-skill = %+v, want managed v-99", recursive, got[1])
		}
	}
}

func TestDiscoverSkillsSymlinkedDirIsNotManaged(t *testing.T) {
	base := t.TempDir()
	realSkill := filepath.Join(base, "real-skill")
	if err := os.MkdirAll(realSkill, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realSkill, "SKILL.md"), []byte("# Skill\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	meta := `{"schema_version":1,"source_url":"https://skills.sh/acme/repo/linked","skill_name":"linked","skill_version_id":"v1","installed_at":"2026-04-20T00:00:00Z"}`
	if err := os.WriteFile(filepath.Join(realSkill, agents.ManagedSkillMetadataFile), []byte(meta), 0o644); err != nil {
		t.Fatal(err)
	}
	skillsRoot := filepath.Join(base, "skills")
	if err := os.MkdirAll(skillsRoot, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realSkill, filepath.Join(skillsRoot, "linked")); err != nil {
		t.Fatal(err)
	}
	found := DiscoverSkills([]string{skillsRoot}, false)
	if len(found) != 1 || found[0].Name != "linked" {
		t.Fatalf("unexpected discovered skills: %+v", found)
	}
	if found[0].Managed {
		t.Fatalf("expected symlinked skill dir to report managed=false, got %+v", found[0])
	}
}

func TestDiscoverSkillsSkipsTermaTempDirectories(t *testing.T) {
	dir := t.TempDir()
	for _, rel := range []string{
		filepath.Join("good-skill", "SKILL.md"),
		filepath.Join(agents.ManagedSkillTempPrefix+"stage-123", "SKILL.md"),
		filepath.Join(agents.ManagedSkillTempPrefix+"backup-456", "old", "SKILL.md"),
	} {
		full := filepath.Join(dir, rel)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("# skill\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	for _, recursive := range []bool{false, true} {
		got := DiscoverSkills([]string{dir}, recursive)
		if len(got) != 1 || got[0].Name != "good-skill" {
			t.Fatalf("recursive=%v: expected only good-skill, got %+v", recursive, got)
		}
	}
}
