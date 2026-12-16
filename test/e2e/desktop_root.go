package e2e

import (
	"bytes"
	"context"
	"encoding/xml"
	"fmt"
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

const envAllowRootChanges = "TERMA_E2E_ALLOW_ROOT_CHANGES"

func rootChangesAllowed() (bool, string) {
	switch {
	case os.Getenv(envAllowRootChanges) == "1":
		return true, ""
	case os.Getenv("GITHUB_ACTIONS") == "true" && os.Getenv("RUNNER_ENVIRONMENT") == "github-hosted":
		return true, ""
	}
	return false, "only a GitHub-hosted runner (GITHUB_ACTIONS=true, RUNNER_ENVIRONMENT=github-hosted) or a throwaway machine (" +
		envAllowRootChanges + "=1) has its machine-wide state changed as root; a developer's machine runs eslogger and lsof under sudo, nothing else"
}

func rootCommand(args ...string) (*exec.Cmd, error) {
	if ok, why := rootChangesAllowed(); !ok {
		return nil, fmt.Errorf("refusing sudo %s: %s", strings.Join(args, " "), why)
	}
	return desktopCmd("sudo", append([]string{"-n"}, args...)...), nil
}

func rootCmd(t testing.TB, args ...string) *exec.Cmd {
	t.Helper()
	cmd, err := rootCommand(args...)
	if err != nil {
		t.Fatal(err)
	}
	return cmd
}

func desktopCmd(name string, args ...string) *exec.Cmd {
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	time.AfterFunc(90*time.Second, cancel)
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = 2 * time.Second
	return cmd
}

func sudoWrite(t *testing.T, path string, data []byte) {
	t.Helper()
	cmd := rootCmd(t, "sh", "-c", `mkdir -p "$(dirname "$1")" && cat > "$1" && chmod 644 "$1"`, "sh", path)
	cmd.Stdin = bytes.NewReader(data)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("write %s: %v: %s", path, err, out)
	}
	t.Cleanup(func() { _ = rootCmd(t, "rm", "-f", path).Run() })
}

func trustProxyCA(t *testing.T, p *EgressProxy) {
	t.Helper()
	const keychain = "/Library/Keychains/System.keychain"
	if out, err := rootCmd(t, "security", "add-trusted-cert", "-d", "-r", "trustRoot", "-k", keychain, p.CAFile).CombinedOutput(); err != nil {
		t.Fatalf("trust the proxy's CA: %v: %s", err, out)
	}
	t.Cleanup(func() {
		_ = rootCmd(t, "security", "remove-trusted-cert", "-d", p.CAFile).Run()
		_ = rootCmd(t, "security", "delete-certificate", "-c", egressCAName, keychain).Run()
	})
}

func plistXML(values map[string]any) []byte {
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>` + "\n" +
		`<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">` + "\n" +
		`<plist version="1.0">` + "\n<dict>\n")
	for _, k := range slices.Sorted(func(yield func(string) bool) {
		for k := range values {
			if !yield(k) {
				return
			}
		}
	}) {
		b.WriteString("\t<key>")
		_ = xml.EscapeText(&b, []byte(k))
		b.WriteString("</key>\n")
		switch v := values[k].(type) {
		case bool:
			if v {
				b.WriteString("\t<true/>\n")
			} else {
				b.WriteString("\t<false/>\n")
			}
		default:
			b.WriteString("\t<string>")
			_ = xml.EscapeText(&b, []byte(fmt.Sprint(v)))
			b.WriteString("</string>\n")
		}
	}
	b.WriteString("</dict>\n</plist>\n")
	return []byte(b.String())
}

const egressCAName = "terma e2e egress CA"
