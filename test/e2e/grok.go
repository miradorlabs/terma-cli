package e2e

import (
	"bytes"
	"cmp"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
)

const grokPackage = "@xai-official/grok"

const grokModel = "fake-m"

func forEachGrok(t *testing.T, run func(t *testing.T, b Binary)) {
	t.Helper()
	if !Enabled() {
		t.Skip("live tests run only with TERMA_E2E=1")
	}
	skipUnlessSelected(t, "grok")
	spec := cmp.Or(os.Getenv("TERMA_E2E_GROK_VERSIONS"), "installed")
	builds := resolve(t, "grok", spec, func() ([]string, error) { return npmReleases(grokPackage) }, ensureGrok)
	if len(builds) == 0 {
		Record(t.Name(), "not run", "grok is not installed")
		t.Skip("grok is not installed")
	}
	for _, b := range builds {
		t.Run(b.Label(), func(t *testing.T) { scenarioOfBuild(t, b); run(t, b) })
	}
}

func ensureGrok(version string) (string, error) {
	if err := CheckPathName("grok version", version); err != nil {
		return "", err
	}
	home, err := filepath.Abs(filepath.Join(versionsDir(), "grok", version, "install-home"))
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(home, 0o700); err != nil {
		return "", err
	}
	return ensureNpmBuild("grok", grokPackage, "grok", "HOME="+home, "GROK_HOME="+filepath.Join(home, ".grok"))(version)
}

func (sb *Sandbox) grokHome() string { return filepath.Join(sb.Home, ".grok") }

func (sb *Sandbox) UseGrok(b Binary, url string) {
	if err := linkBinary(b.Path, sb.pathDir(), "grok"); err != nil {
		sb.T.Fatal(err)
	}
	sb.ExtraEnv = append(sb.ExtraEnv, "GROK_HOME="+sb.grokHome(), "GROK_CLAUDE_HOOKS_ENABLED=0", "GROK_CURSOR_HOOKS_ENABLED=0",
		"GROK_CLAUDE_MCPS_ENABLED=0", "GROK_CURSOR_MCPS_ENABLED=0", "GROK_DISABLE_AUTOUPDATER=1")
	sb.writeAbs(filepath.Join(sb.grokHome(), "config.toml"), `[models]
default = "`+grokModel+`"

[model.`+grokModel+`]
model = "`+grokModel+`"
base_url = "`+url+`/v1"
api_key = "synthetic"
context_window = 128000

[features]
remote_fetch = false
`)
}

func (sb *Sandbox) GrokRun(b Binary, dir, prompt string) string {
	t := sb.T
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), scenarioTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, b.Path, "-p", prompt, "-m", grokModel, "--always-approve", "--output-format", "json")
	cmd.Dir = dir
	cmd.Env = sb.termaEnv()
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Run(); err != nil {
		t.Fatalf("grok -p: %v\n%s", err, out.String())
	}
	return out.String()
}
