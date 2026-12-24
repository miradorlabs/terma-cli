package e2e

import (
	"bufio"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

const (
	desktopProject = "55555555-5555-4555-8555-555555555555"
	anotherUser    = "99999999-9999-4999-8999-999999999999"
)

func TestDesktopGrant(t *testing.T) {
	track(t)
	sb := New(t, Isolated, WithProject(desktopProject))
	credsPath := filepath.Join(sb.TermaConfig, "user-credentials.json")
	if err := os.Remove(credsPath); err != nil {
		t.Fatal(err)
	}
	sb.editProfile("default", func(p map[string]any) { delete(p, "organization_id") })

	delegate := func(request map[string]any) string {
		challenge, _ := request["challenge"].(string)
		label, _ := request["label"].(string)
		if len(challenge) != 43 || !strings.HasSuffix(label, " (via Terma Desktop)") {
			t.Fatalf("request = %v, want a challenge and the desktop label", request)
		}
		code, err := sb.account.Delegate(challenge, label)
		if err != nil {
			t.Fatal(err)
		}
		return code
	}

	sb.account.RefuseDelegation("NOT_DELEGABLE")
	_, rest, err := sb.desktopSetup(accountUser, func(request map[string]any) string {
		challenge, _ := request["challenge"].(string)
		label, _ := request["label"].(string)
		if _, err := sb.account.Delegate(challenge, label); err == nil || !strings.Contains(err.Error(), "403 PERMISSION_DENIED NOT_DELEGABLE") {
			t.Fatalf("delegate for a session that may not delegate: %v", err)
		}
		return ""
	})
	if code, ok := exitCode(err); !ok || code != 1 || !strings.Contains(rest, `{"error":{"code":"grant_no_code"`) {
		t.Fatalf("NOT_DELEGABLE: exit %v, output:\n%s", err, rest)
	}
	sb.account.RefuseDelegation("")

	first, rest, err := sb.desktopSetup(anotherUser, delegate)
	if code, ok := exitCode(err); !ok || code != 1 || !strings.Contains(rest, `{"error":{"code":"grant_identity_mismatch"`) {
		t.Fatalf("another user's code: first line %v, exit %v, output:\n%s", first, err, rest)
	}
	if _, err := os.Stat(credsPath); !os.IsNotExist(err) {
		t.Fatalf("another user's sign-in was kept: %v", err)
	}
	if delegated, other := sb.account.RevokedDelegated(); delegated != 1 || other != 0 {
		t.Fatalf("another user's session was not signed out: %d delegated sessions and %d others revoked", delegated, other)
	}

	sb.Receiver.Reset()
	first, rest, err = sb.desktopSetup(accountUser, delegate)
	if err != nil {
		t.Fatalf("terma setup --desktop-grant: %v\n%s", err, rest)
	}
	beats := sb.Receiver.WaitLogs(10*time.Second, func(l LogRecord) bool { return l.EventName == "terma.relay.heartbeat" })
	if len(beats) == 0 {
		t.Fatal("setup's check-in reached no ingest")
	}
	if b := beats[0]; b.Authorization != personBearer() || b.Project != desktopProject || b.Resource["terma.installation.id"] != accountInstallation {
		t.Errorf("setup's check-in went with %q naming project %q, resource %v", b.Authorization, b.Project, b.Resource)
	}
	if _, ok := first["challenge"]; !ok || sb.account.delegations.Load() != 2 {
		t.Fatalf("first line = %v after %d delegations", first, sb.account.delegations.Load())
	}
	for _, secret := range []string{userCodePrefix, userRefreshPrefix, userAccessPrefix} {
		if strings.Contains(rest, secret) {
			t.Fatalf("setup printed a code or a token:\n%s", rest)
		}
	}
	creds, err := os.ReadFile(credsPath)
	if err != nil || !strings.Contains(string(creds), "(via Terma Desktop)") || !strings.Contains(string(creds), accountUser) ||
		!strings.Contains(string(creds), desktopSession) || strings.Contains(string(creds), accountOrg) {
		t.Fatalf("user-credentials.json = %s, %v", creds, err)
	}
	if org := sb.profileOrganization("default"); org != accountOrg {
		t.Fatalf("config.json's profile is in organization %q, want --org %s", org, accountOrg)
	}
	if doctor := sb.doctor(); !strings.Contains(doctor, "signed in through Terma Desktop") {
		t.Fatalf("doctor does not name the desktop sign-in:\n%s", doctor)
	}

	again, rest, err := sb.desktopSetup(accountUser, func(map[string]any) string {
		t.Fatal("a stored sign-in for the same user asked for a grant")
		return ""
	})
	if err != nil || again["reused"] != true || sb.account.delegations.Load() != 2 {
		t.Fatalf("second run: first line %v, %d delegations, %v\n%s", again, sb.account.delegations.Load(), err, rest)
	}
}

func exitCode(err error) (int, bool) {
	var exit *exec.ExitError
	if !errors.As(err, &exit) {
		return 0, false
	}
	return exit.ExitCode(), true
}

func (sb *Sandbox) desktopSetup(user string, grant func(request map[string]any) string) (map[string]any, string, error) {
	sb.T.Helper()
	first, rest, err := sb.grantSetup(user, accountOrg, grant, "--org", accountOrg, "--project", sb.ProjectID, "--harness", "claude")
	if err == nil && sb.waitRelay(5*time.Second) {
		sb.StopRelay()
	}
	return first, rest, err
}

func (sb *Sandbox) grantSetup(user, org string, grant func(request map[string]any) string, args ...string) (map[string]any, string, error) {
	sb.T.Helper()
	first, out, err := sb.tryGrantSetup(user, org, grant, args...)
	if first == nil {
		sb.T.Fatalf("setup answered no JSON: %v:\n%s", err, out)
	}
	return first, out, err
}

func (sb *Sandbox) tryGrantSetup(user, org string, grant func(request map[string]any) string, args ...string) (map[string]any, string, error) {
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sb.Terma, append([]string{"setup", "-y", "--desktop-grant", "--insecure-storage",
		"--relay-service", "off", "--relay-addr", sb.relayAddr}, args...)...)
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = sb.Repo
	cmd.Env = sb.termaEnv()
	var stderr strings.Builder
	cmd.Stderr = &stderr
	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, "", err
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		return nil, "", err
	}
	if err := cmd.Start(); err != nil {
		return nil, "", err
	}
	if _, err := io.WriteString(stdin, `{"user_id":"`+user+`","org_id":"`+org+`"}`+"\n"); err != nil {
		_ = cmd.Wait()
		return nil, stderr.String(), err
	}
	lines := bufio.NewReader(stdout)
	line, err := lines.ReadString('\n')
	var first map[string]any
	if err != nil || json.Unmarshal([]byte(line), &first) != nil {
		return nil, line + stderr.String(), cmp.Or(cmd.Wait(), errors.New("the first line is not JSON"))
	}
	if _, asked := first["challenge"]; asked {
		if code := grant(first); code != "" {
			if _, err := io.WriteString(stdin, `{"code":"`+code+`"}`+"\n"); err != nil {
				_ = cmd.Wait()
				return nil, stderr.String(), err
			}
		}
	}
	_ = stdin.Close()
	rest, _ := io.ReadAll(lines)
	err = cmd.Wait()
	return first, string(rest) + stderr.String(), err
}

func (sb *Sandbox) doctor() string {
	sb.T.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, sb.Terma, "doctor")
	cmd.WaitDelay = 2 * time.Second
	cmd.Dir = sb.Repo
	cmd.Env = sb.termaEnv()
	out, _ := cmd.CombinedOutput()
	return string(out)
}
