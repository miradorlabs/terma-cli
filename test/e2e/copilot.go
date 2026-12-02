package e2e

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

func CopilotBinaries(t *testing.T) []Binary {
	t.Helper()
	spec := cmp.Or(os.Getenv("TERMA_E2E_COPILOT_VERSIONS"), "last1")
	return resolve(t, "copilot", spec, func() ([]string, error) { return npmReleases("@github/copilot") }, ensureCopilot)
}

func forEachCopilot(t *testing.T, run func(t *testing.T, b Binary)) {
	t.Helper()
	if !Enabled() {
		t.Skip("live tests run only with TERMA_E2E=1")
	}
	if os.Getenv("COPILOT_GITHUB_TOKEN") == "" {
		t.Skip("no COPILOT_GITHUB_TOKEN: Copilot CLI runs only against GitHub's service")
	}
	builds := CopilotBinaries(t)
	if len(builds) == 0 {
		t.Skip("no Copilot CLI build to test")
	}
	for _, b := range builds {
		t.Run(b.Label(), func(t *testing.T) { scenarioOfBuild(t, b); run(t, b) })
	}
}

func ensureCopilot(version string) (string, error) {
	dir := filepath.Join(versionsDir(), "copilot", version)
	bin := filepath.Join(dir, "node_modules", ".bin", "copilot")
	if _, err := os.Stat(bin); err == nil {
		return abs(bin), nil
	}
	ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "npm", "install", "--silent", "--no-audit", "--no-fund", "--prefix", dir, "@github/copilot@"+version)
	cmd.Env = installEnv()
	if out, err := cmd.CombinedOutput(); err != nil {
		return "", fmt.Errorf("npm install @github/copilot@%s: %v\n%s", version, err, out)
	}
	return abs(bin), nil
}

func (sb *Sandbox) UseCopilot(b Binary) {
	t := sb.T
	t.Helper()
	if err := os.Symlink(b.Path, filepath.Join(strings.TrimSuffix(sb.binDir(), ":"), "copilot")); err != nil {
		t.Fatal(err)
	}
	sb.ExtraEnv = append(sb.ExtraEnv, "COPILOT_GITHUB_TOKEN="+os.Getenv("COPILOT_GITHUB_TOKEN"),
		"COPILOT_HOME="+filepath.Join(sb.Home, ".copilot"), "SHELL=/bin/zsh")
	sb.SetupAgents = append(sb.SetupAgents, "copilot")
	sb.RelayAgents = append(sb.RelayAgents, "copilot")
	sb.Setup(nil, "--project", sb.ProjectID, "--harness", sb.setupList())
	sb.Receiver.Reset()
}

var copilotResume = regexp.MustCompile(`--resume=([0-9a-f-]{36})`)

func (sb *Sandbox) CopilotTools(session string) string {
	data, err := os.ReadFile(filepath.Join(sb.Home, ".copilot", "session-state", session, "events.jsonl"))
	if err != nil {
		return "no session log: " + err.Error()
	}
	var seen []string
	for line := range strings.SplitSeq(string(data), "\n") {
		var ev struct {
			Type string `json:"type"`
			Data struct {
				ToolName string `json:"toolName"`
				Model    string `json:"model"`
			} `json:"data"`
		}
		if json.Unmarshal([]byte(line), &ev) != nil {
			continue
		}
		if name := cmp.Or(ev.Data.ToolName, ev.Data.Model); name != "" && !slices.Contains(seen, ev.Type+"="+name) {
			seen = append(seen, ev.Type+"="+name)
		}
	}
	return strings.Join(seen, ", ")
}

func (sb *Sandbox) CopilotRun(dir, prompt string) (session, output string) {
	t := sb.T
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
	defer cancel()
	terma := filepath.Join(strings.TrimSuffix(sb.binDir(), ":"), "terma")
	cmd := exec.CommandContext(ctx, terma, "launch", "copilot", "--", "-p", prompt, "--allow-all-tools", "--no-color")
	cmd.Dir = dir
	cmd.Env = sb.termaEnv()
	cmd.Stdin = nil
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("copilot -p: %v\n%s", err, tail(out.String(), 3000))
	}
	if m := copilotResume.FindStringSubmatch(out.String()); m != nil {
		session = m[1]
	}
	return session, out.String()
}

const copilotAttempts = 3

func CopilotRunTool(t *testing.T, setup func() (*Sandbox, string), ran func(*Sandbox) bool) (sb *Sandbox, session, output string) {
	t.Helper()
	for attempt := 1; ; attempt++ {
		var prompt string
		sb, prompt = setup()
		session, output = sb.CopilotRun(sb.Repo, prompt)
		if ran(sb) {
			return sb, session, output
		}
		tools := sb.CopilotTools(session)
		if attempt == copilotAttempts {
			t.Fatalf("in %d sessions the model never ran the tool the prompt asks for; the last ran %s:\n%s", attempt, tools, tail(output, 2000))
		}
		t.Logf("session %d: the model answered without running the tool the prompt asks for (it ran %s); starting again in a fresh sandbox", attempt, tools)
		sb.StopRelay()
	}
}

func fileIn(name string) func(*Sandbox) bool {
	return func(sb *Sandbox) bool {
		_, err := os.Stat(filepath.Join(sb.Repo, name))
		return err == nil
	}
}
