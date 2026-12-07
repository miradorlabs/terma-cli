package cli

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/skillinstall"
)

func buildSkillArchive(t *testing.T, skillName, body string) []byte {
	t.Helper()
	var buf bytes.Buffer
	gz := gzip.NewWriter(&buf)
	tw := tar.NewWriter(gz)
	hdr := &tar.Header{
		Name:     "terma-" + skillName + "-abc123/skills/" + skillName + "/SKILL.md",
		Mode:     0o644,
		Size:     int64(len(body)),
		Typeflag: tar.TypeReg,
	}
	if err := tw.WriteHeader(hdr); err != nil {
		t.Fatal(err)
	}
	if _, err := tw.Write([]byte(body)); err != nil {
		t.Fatal(err)
	}
	if err := tw.Close(); err != nil {
		t.Fatal(err)
	}
	if err := gz.Close(); err != nil {
		t.Fatal(err)
	}
	return buf.Bytes()
}

func useSkillArchiveServer(t *testing.T, payload []byte) {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write(payload)
	}))
	t.Cleanup(srv.Close)
	prev := testApp.skillInstaller
	testApp.skillInstaller = &skillinstall.Installer{
		Client:         srv.Client(),
		ArchiveBaseURL: srv.URL,
		Now:            func() time.Time { return time.Date(2026, 4, 10, 12, 0, 0, 0, time.UTC) },
	}
	t.Cleanup(func() { testApp.skillInstaller = prev })
}

func TestToolsInstallSkillContractReplayAndDiscovery(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("contract fixture uses POSIX tilde paths")
	}
	sandboxToolsHome(t)
	useSkillArchiveServer(t, buildSkillArchive(t, "claude-handoff", "# Handoff\n"))

	contract := loadToolsContract(t)
	if len(contract.InstallCases) == 0 {
		t.Fatal("expected at least one installCases entry in tools contract fixture")
	}
	tc := contract.InstallCases[0]

	stdout, stderr, err := termaRun{}.exec(t, tc.Args...)
	if err != nil {
		t.Fatalf("exec %v: %v\nstderr: %s", tc.Args, err, stderr)
	}
	if stderr != "" {
		t.Errorf("unexpected stderr: %q", stderr)
	}
	assertJSONMatchesFixture(t, stdout, tc.Output)

	listStdout, listStderr, err := termaRun{}.exec(t, "tools", "list", "--json")
	if err != nil {
		t.Fatalf("tools list --json after install: %v\nstderr: %s", err, listStderr)
	}
	var listed toolsListOutput
	if err := json.Unmarshal([]byte(listStdout), &listed); err != nil {
		t.Fatal(err)
	}
	for _, agentName := range []string{"claude", "codex"} {
		a := findAgentTools(t, listed.Agents, agentName)
		if len(a.Skills) != 1 {
			t.Fatalf("%s skills = %+v, want 1", agentName, a.Skills)
		}
		if a.Skills[0].Name != "claude-handoff" || !a.Skills[0].Managed || a.Skills[0].SkillVersionID != "ver-handoff-1" {
			t.Fatalf("%s discovered skill = %+v, want managed ver-handoff-1", agentName, a.Skills[0])
		}
	}
}

func TestToolsInstallSkillErrorsAndHumanOutput(t *testing.T) {
	home := sandboxToolsHome(t)
	useSkillArchiveServer(t, buildSkillArchive(t, "review-pr", "# Review\n"))

	_, _, err := termaRun{}.exec(t, "tools", "install", "skill", "--source", "https://skills.sh/acme/repo/review-pr")
	if err == nil || !strings.Contains(err.Error(), "--agent") {
		t.Fatalf("expected missing --agent error, got %v", err)
	}

	_, _, err = termaRun{}.exec(t, "tools", "install", "skill", "--source", "https://skills.sh/acme/repo/review-pr", "--agent", "unknown-agent")
	if err == nil || !strings.Contains(err.Error(), "unsupported agent") {
		t.Fatalf("expected unsupported agent error, got %v", err)
	}

	stdout, stderr, err := termaRun{}.exec(t, "tools", "install", "skill", "--source", "https://skills.sh/acme/repo/review-pr", "--agent", "claude")
	if err != nil {
		t.Fatalf("human install failed: %v\nstderr: %s", err, stderr)
	}
	if !strings.Contains(stdout, "Installed review-pr") || !strings.Contains(stdout, "claude") {
		t.Fatalf("unexpected human output:\n%s", stdout)
	}
	if _, err := os.Stat(filepath.Join(home, ".claude", "skills", "review-pr", "SKILL.md")); err != nil {
		t.Fatalf("SKILL.md not written: %v", err)
	}
}

func TestToolsInstallSkillForceCommaAgentsAndOutputValidation(t *testing.T) {
	home := sandboxToolsHome(t)
	useSkillArchiveServer(t, buildSkillArchive(t, "claude-handoff", "---\nname: claude-handoff\n---\n# Fresh\n"))

	unmanagedDir := filepath.Join(home, ".claude", "skills", "claude-handoff")
	writeToolFixtureFile(t, filepath.Join(unmanagedDir, "SKILL.md"), "# User copy\n")

	if _, _, err := (termaRun{}).exec(t, "tools", "install", "skill",
		"--source", "https://skills.sh/terma/claude-handoff/claude-handoff",
		"--agent", "claude,codex",
		"--output", "yaml",
	); err == nil {
		t.Fatal("expected unsupported --output format error")
	}

	if _, _, err := (termaRun{}).exec(t, "tools", "install", "skill",
		"--source", "https://skills.sh/terma/claude-handoff/claude-handoff",
		"--agent", "claude,codex",
		"--json",
	); err == nil {
		t.Fatal("expected unmanaged collision error without --force")
	}

	out, stderr, err := termaRun{}.exec(t, "tools", "install", "skill",
		"--source", "https://skills.sh/terma/claude-handoff/claude-handoff",
		"--agent", "claude,codex",
		"--force",
		"--output", "json",
	)
	if err != nil {
		t.Fatalf("force install with comma agents failed: %v (stderr=%s)", err, stderr)
	}
	var res skillinstall.Response
	if err := json.Unmarshal([]byte(out), &res); err != nil {
		t.Fatalf("decode json output: %v (raw=%s)", err, out)
	}
	if len(res.Installed) != 2 {
		t.Fatalf("installed count = %d, want 2", len(res.Installed))
	}
}
