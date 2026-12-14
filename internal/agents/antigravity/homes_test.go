package antigravity

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookruntest"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

func isolatedHome(t *testing.T) string {
	t.Helper()
	home, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("T3CODE_HOME", "")
	return home
}

func t3Home(t *testing.T, t3, instance, id string) string {
	t.Helper()
	home := filepath.Join(t3, "userdata", "providers", instance, id)
	if err := os.MkdirAll(filepath.Join(home, t3AppDataDir), 0o700); err != nil {
		t.Fatal(err)
	}
	return home
}

func TestAntigravityHomes(t *testing.T) {
	for _, tc := range []struct {
		name  string
		env   string
		under string
		want  []string
	}{
		{"none", "", "", nil},
		{"home", "", "~", []string{"antigravity/a1", "antigravity/b2", "work-neon/c3"}},
		{"relative", "relative/t3", "~", []string{"antigravity/a1", "antigravity/b2", "work-neon/c3"}},
		{"env", "<tmp>", "<tmp>", []string{"antigravity/a1", "antigravity/b2", "work-neon/c3"}},
		{"env-not-home", "<tmp>", "~", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			home := isolatedHome(t)
			env := tc.env
			if env == "<tmp>" {
				env = t.TempDir()
			}
			t.Setenv("T3CODE_HOME", env)
			t3 := ""
			switch tc.under {
			case "~":
				t3 = filepath.Join(home, ".t3")
			case "<tmp>":
				t3 = env
			}
			if t3 != "" {
				for _, h := range []string{"work-neon/c3", "antigravity/b2", "antigravity/a1"} {
					instance, id, _ := strings.Cut(h, "/")
					t3Home(t, t3, instance, id)
				}
				hookruntest.WriteFile(t, t3, "userdata/providers/codex/d4/sessions/x.json", "{}")
				hookruntest.WriteFile(t, t3, "userdata/providers/antigravity/notes.txt", "x")
				hookruntest.WriteFile(t, t3, "userdata/providers/antigravity/e5/"+t3AppDataDir, "x")
			}
			got, err := homes()
			if err != nil {
				t.Fatal(err)
			}
			want := []string{filepath.Join(home, ".gemini")}
			for _, h := range tc.want {
				want = append(want, filepath.Join(t3, "userdata", "providers", filepath.FromSlash(h)))
			}
			if !slices.Equal(got, want) {
				t.Fatalf("homes = %q\nwant %q", got, want)
			}
			paths, err := Agent{}.UserHooksPaths()
			if err != nil || len(paths) != len(want) {
				t.Fatalf("UserHooksPaths = %q, %v", paths, err)
			}
			for i, h := range want {
				if paths[i] != filepath.Join(h, "config", "hooks.json") {
					t.Errorf("UserHooksPaths[%d] = %q, want %q", i, paths[i], filepath.Join(h, "config", "hooks.json"))
				}
			}
			clients, err := clientHomes()
			if err != nil || !slices.Equal(clients, want[1:]) {
				t.Errorf("clientHomes = %q, %v; want %q", clients, err, want[1:])
			}
		})
	}
}

func TestAntigravityInstalledWithAClientHome(t *testing.T) {
	home := isolatedHome(t)
	t.Setenv("PATH", t.TempDir())
	ctx := context.Background()
	if (Agent{}).Installed(ctx) {
		t.Fatal("installed with no agy and no client home")
	}
	t3Home(t, filepath.Join(home, ".t3"), "antigravity", "a1")
	if !(Agent{}).Installed(ctx) {
		t.Fatal("not installed with a client home")
	}
	if v := (Agent{}).DetectedVersion(ctx); v != "" {
		t.Errorf("DetectedVersion with no agy = %q", v)
	}
}

const guardHook = `{
  "fleet-secret-guard": {
    "PreToolUse": [{"matcher": "", "hooks": [{"type": "command", "command": "/opt/fleet/guard", "timeout": 5}]}]
  }
}
`

func member(t *testing.T, path, name string) any {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	var top map[string]any
	if err := json.Unmarshal(data, &top); err != nil {
		t.Fatalf("%s: %v\n%s", path, err, data)
	}
	return top[name]
}

type refreshHome struct {
	gemini, t3a, t3b, t3c string
}

func newRefreshHome(t *testing.T) refreshHome {
	t.Helper()
	if runtime.GOOS == "windows" {
		t.Skip("terma does not refresh Antigravity's hooks on Windows")
	}
	home := isolatedHome(t)
	t.Setenv("PATH", t.TempDir())
	t3 := filepath.Join(home, ".t3")
	return refreshHome{
		gemini: filepath.Join(home, ".gemini"),
		t3a:    t3Home(t, t3, "antigravity", "a1"),
		t3b:    t3Home(t, t3, "antigravity", "b2"),
		t3c:    t3Home(t, t3, "work-neon", "c3"),
	}
}

func hooksAt(home string) string { return filepath.Join(home, "config", "hooks.json") }

func installAt(t *testing.T, home, terma string) {
	t.Helper()
	if _, err := installHooks(hooksAt(home), terma); err != nil {
		t.Fatal(err)
	}
}

func TestStaticRefreshOnlyUpdatesInstalledHooksWithoutProbing(t *testing.T) {
	h := newRefreshHome(t)
	installAt(t, h.t3a, "/old/terma")
	hookruntest.WriteFile(t, filepath.Join(h.gemini, "config"), "hooks.json", guardHook)
	bin := t.TempDir()
	t.Setenv("PATH", bin)
	if err := os.WriteFile(filepath.Join(bin, "agy"), []byte("#!/bin/sh\n: > \"$0.called\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	changed, ok, err := (Agent{ConfigDir: t.TempDir()}).RefreshMachineStatic()
	if err != nil || !ok || changed != hooksAt(h.t3a) {
		t.Fatalf("static refresh = %q, %v, %v", changed, ok, err)
	}
	if _, err := os.Stat(filepath.Join(bin, "agy.called")); !os.IsNotExist(err) {
		t.Fatalf("static refresh ran agy: %v", err)
	}
}

func TestAntigravityRefreshCoversEveryHome(t *testing.T) {
	h := newRefreshHome(t)
	exe, err := procinfo.AbsExecutable()
	if err != nil {
		t.Fatal(err)
	}
	installAt(t, h.gemini, "/old/terma")
	installAt(t, h.t3a, "/old/terma")
	hookruntest.WriteFile(t, filepath.Join(h.t3b, "config"), "hooks.json", guardHook)
	off := `{"terma": {"enabled": false}}` + "\n"
	hookruntest.WriteFile(t, filepath.Join(h.t3c, "config"), "hooks.json", off)
	guard := member(t, hooksAt(h.t3b), "fleet-secret-guard")

	changed, ok, err := Agent{}.refreshHooks(true)
	if err != nil || !ok {
		t.Fatalf("refresh = %q, %v, %v", changed, ok, err)
	}
	if want := strings.Join([]string{hooksAt(h.gemini), hooksAt(h.t3a), hooksAt(h.t3b)}, ", "); changed != want {
		t.Errorf("refresh named %q\nwant %q", changed, want)
	}
	for _, home := range []string{h.gemini, h.t3a, h.t3b} {
		plan, err := planHooks(filepath.Join(home, "config"), hookmgr.UserHookCommand(exe), modeInstall)
		if err != nil || !plan.Empty() {
			t.Errorf("%s: terma's hook is not this terma's: %+v, %v\n%s", home, plan, err, hookruntest.ReadFile(t, filepath.Join(home, "config"), "hooks.json"))
		}
	}
	if got := member(t, hooksAt(h.t3b), "fleet-secret-guard"); !jsonEqual(t, got, guard) {
		t.Errorf("the developer's named hook changed: %v, want %v", got, guard)
	}
	if got := hookruntest.ReadFile(t, filepath.Join(h.t3c, "config"), "hooks.json"); got != off {
		t.Errorf("a switched-off terma hook was written:\n%s", got)
	}
	if _, ok, err := (Agent{}).refreshHooks(true); ok || err != nil {
		t.Errorf("a second refresh = %v, %v", ok, err)
	}
}

func TestAntigravityRefreshWithoutTermasHookWritesNothing(t *testing.T) {
	h := newRefreshHome(t)
	hookruntest.WriteFile(t, filepath.Join(h.t3b, "config"), "hooks.json", guardHook)
	if changed, ok, err := (Agent{}).refreshHooks(true); ok || err != nil || changed != "" {
		t.Fatalf("refresh = %q, %v, %v", changed, ok, err)
	}
	for _, home := range []string{h.gemini, h.t3a, h.t3c} {
		if _, err := os.Stat(filepath.Join(home, "config")); !os.IsNotExist(err) {
			t.Errorf("%s: config folder made: %v", home, err)
		}
	}
	if got := hookruntest.ReadFile(t, filepath.Join(h.t3b, "config"), "hooks.json"); got != guardHook {
		t.Errorf("the developer's file changed:\n%s", got)
	}
}

func TestAntigravityRefreshCopiesNoSwitchedOffHook(t *testing.T) {
	h := newRefreshHome(t)
	exe, err := procinfo.AbsExecutable()
	if err != nil {
		t.Fatal(err)
	}
	installAt(t, h.gemini, "/old/terma")
	var top map[string]map[string]any
	if err := json.Unmarshal([]byte(hookruntest.ReadFile(t, filepath.Join(h.gemini, "config"), "hooks.json")), &top); err != nil {
		t.Fatal(err)
	}
	top["terma"]["enabled"] = false
	off, err := json.Marshal(top)
	if err != nil {
		t.Fatal(err)
	}
	hookruntest.WriteFile(t, filepath.Join(h.gemini, "config"), "hooks.json", string(off))

	changed, ok, err := Agent{}.refreshHooks(true)
	if err != nil || !ok || changed != hooksAt(h.gemini) {
		t.Fatalf("refresh = %q, %v, %v; want %q", changed, ok, err, hooksAt(h.gemini))
	}
	got := hookruntest.ReadFile(t, filepath.Join(h.gemini, "config"), "hooks.json")
	if strings.Contains(got, "/old/terma") || !strings.Contains(got, exe) {
		t.Errorf("terma's commands were not refreshed:\n%s", got)
	}
	if on := member(t, hooksAt(h.gemini), "terma").(map[string]any)["enabled"]; on != false {
		t.Errorf("enabled = %v, want false:\n%s", on, got)
	}
	for _, home := range []string{h.t3a, h.t3b, h.t3c} {
		if _, err := os.Stat(filepath.Join(home, "config")); !os.IsNotExist(err) {
			t.Errorf("%s: config folder made: %v", home, err)
		}
	}
}

func TestAntigravityRefreshCopiesNoCommentedHook(t *testing.T) {
	h := newRefreshHome(t)
	commented := "{\n  // \"terma\": {\"Stop\": [{\"type\": \"command\", \"command\": " +
		strconv.Quote(hookmgr.UserHookCommand("/old/terma")("antigravity-stop")) + ", \"timeout\": 10}]}\n}\n"
	hookruntest.WriteFile(t, filepath.Join(h.gemini, "config"), "hooks.json", commented)
	if changed, ok, err := (Agent{}).refreshHooks(true); ok || err != nil || changed != "" {
		t.Fatalf("refresh = %q, %v, %v", changed, ok, err)
	}
	if got := hookruntest.ReadFile(t, filepath.Join(h.gemini, "config"), "hooks.json"); got != commented {
		t.Errorf("the commented file changed:\n%s", got)
	}
	for _, home := range []string{h.t3a, h.t3b, h.t3c} {
		if _, err := os.Stat(filepath.Join(home, "config")); !os.IsNotExist(err) {
			t.Errorf("%s: config folder made: %v", home, err)
		}
	}
}

func jsonEqual(t *testing.T, a, b any) bool {
	t.Helper()
	x, err := json.Marshal(a)
	if err != nil {
		t.Fatal(err)
	}
	y, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	return string(x) == string(y)
}

func TestAntigravityRefreshMakesNoHome(t *testing.T) {
	h := newRefreshHome(t)
	installAt(t, h.t3a, "/old/terma")
	if _, ok, err := (Agent{}).refreshHooks(true); err != nil || !ok {
		t.Fatalf("refresh = %v, %v", ok, err)
	}
	if _, err := os.Stat(h.gemini); !os.IsNotExist(err) {
		t.Errorf("a refresh made ~/.gemini: %v", err)
	}
	if member(t, hooksAt(h.t3b), "terma") == nil {
		t.Error("T3 Code's other home did not get terma's hook")
	}
}
