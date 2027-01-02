package cli

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/spool"
)

func TestTextOnlyCommandsRefuseAnotherFormat(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	for _, command := range []string{"status", "doctor", "spool flush"} {
		for _, format := range []string{"json", "yaml", "csv", "nope"} {
			out, err := runTerma(t, append(strings.Fields(command), "-o", format)...)
			if err == nil || !strings.Contains(err.Error(), format) || out != "" {
				t.Errorf("terma %s -o %s = %v:\n%s", command, format, err, out)
			}
		}
		if _, err := runTerma(t, append(strings.Fields(command), "-o", "table")...); err != nil && strings.Contains(err.Error(), "supports") {
			t.Errorf("terma %s -o table = %v", command, err)
		}
	}
}

func TestUnknownSubcommandsFail(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	for _, command := range []string{"history nope", "relay daemon bogus", "config bogus", "spool bogus", "tools bogus", "auth bogus"} {
		if out, err := runTerma(t, strings.Fields(command)...); err == nil || !strings.Contains(err.Error(), "unknown command") {
			t.Errorf("terma %s = %v:\n%s", command, err, out)
		}
	}
	for _, command := range []string{"history", "relay daemon", "history --help"} {
		if out, err := runTerma(t, strings.Fields(command)...); err != nil || !strings.Contains(out, "Available Commands") {
			t.Errorf("terma %s = %v:\n%s", command, err, out)
		}
	}
}

func TestConfigSetRefusesAURLTermaCannotUse(t *testing.T) {
	setupMachine(t, newFakeAuth(t))
	if err := config.UpdateProfile(testApp.dir, "default", func(*config.Profile) {}); err != nil {
		t.Fatal(err)
	}
	before, err := os.ReadFile(config.Path(testApp.dir))
	if err != nil {
		t.Fatal(err)
	}
	for _, flag := range []string{"--api-url", "--auth-url", "--app-url", "--otlp-url"} {
		for _, bad := range []string{"ftp://x", "file:///etc/passwd", "terma", "http://example.com"} {
			if out, err := runTerma(t, "config", "set", flag, bad); err == nil {
				t.Errorf("config set %s %s was accepted:\n%s", flag, bad, out)
			}
			if after, _ := os.ReadFile(config.Path(testApp.dir)); string(after) != string(before) {
				t.Fatalf("config set %s %s was saved:\n%s", flag, bad, after)
			}
		}
	}
	for _, good := range []string{"https://terma.example", "http://localhost:8080"} {
		if out, err := runTerma(t, "config", "set", "--api-url", good); err != nil {
			t.Errorf("config set --api-url %s = %v:\n%s", good, err, out)
		}
	}
}

func TestStatusSaysWhatIsHeldForAnotherSignIn(t *testing.T) {
	f := newFakeAuth(t)
	setupMachine(t, f)
	if out, err := runTerma(t, "setup", "--harness", "codex"); err != nil {
		t.Fatalf("setup: %v\n%s", err, out)
	}
	cfg, err := testApp.loadConfig()
	if err != nil {
		t.Fatal(err)
	}
	events := filepath.Join(testApp.stateDir, spool.Dir, spool.EventsFile)
	mine, other := `{"name":"x","account":"`+cfg.Account+`"}`+"\n", `{"name":"x","account":"someone-else"}`+"\n"
	for _, tc := range []struct{ queue, want string }{
		{other + other, "2 event(s) queued, held until the sign-in that recorded them is back"},
		{mine + other, "2 event(s) queued, 1 held until the sign-in that recorded them is back, the rest sent with your sign-in"},
		{mine, "1 event(s) queued, sent with your sign-in"},
		{"", "0 event(s) queued, sent with your sign-in"},
	} {
		put(t, events, tc.queue)
		out, err := runTerma(t, "status")
		if err != nil || !strings.Contains(out, tc.want+"\n") {
			t.Errorf("status = %v, want %q:\n%s", err, tc.want, out)
		}
	}
}
