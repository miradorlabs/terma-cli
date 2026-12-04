package hookmgr

import (
	"encoding/json"
	"maps"
	"path/filepath"
	"strings"
	"testing"
)

func TestHookCommandsCarryTheirEnvironment(t *testing.T) {
	env := map[string]string{"TERMA_CONFIG_DIR": "/c/it's terma", "TERMA_STATE_DIR": "/s", "XDG_DATA_HOME": "/d", "TERMA_ENV": "dev", "PATH": "/evil"}
	for _, terma := range []string{"/opt/it's/terma", "terma"} {
		cmd := UserHookCommandIn(terma, env)("muse-stop")
		if strings.Contains(cmd, "PATH=") || !strings.Contains(cmd, `TERMA_CONFIG_DIR='/c/it'\''s terma' TERMA_ENV='dev' TERMA_STATE_DIR='/s' XDG_DATA_HOME='/d' `) {
			t.Fatalf("command %s", cmd)
		}
		bin, got, event, bare, ok := parseUserHook(cmd)
		delete(env, "PATH")
		if !ok || bin != terma || event != "muse-stop" || bare != (terma == "terma") || !maps.Equal(got, env) {
			t.Fatalf("parsed %q %v %q %v %v from %s", bin, got, event, bare, ok, cmd)
		}
		env["PATH"] = "/evil"
		if !ownedHookCommand(cmd) {
			t.Fatalf("not recognised as terma's: %s", cmd)
		}
		entry, _ := json.Marshal(map[string]string{"command": cmd})
		if _, removed, err := WithoutTerma(entry); err != nil || !removed {
			t.Fatalf("not removed: %s", cmd)
		}
	}
	if UserHookCommandIn("/opt/terma", nil)("x") != UserHookCommand("/opt/terma")("x") {
		t.Fatal("no environment should give the plain command")
	}
	if _, _, _, _, ok := parseUserHook(`[ -x '/t' ] && EVIL='x' '/t' hook --user muse-stop || true`); ok {
		t.Fatal("parsed a variable terma never sets")
	}
	if _, ok := WindowsHookCommand(`C:\Windows\System32\cmd.exe`, UserHookCommandIn(`C:\terma\terma.exe`, env)("x")); ok {
		t.Fatal("a Windows command for an entry that sets variables")
	}
}

func TestSameHookCommandComparesTheEnvironment(t *testing.T) {
	a := UserHookCommandIn("/opt/terma", map[string]string{"TERMA_CONFIG_DIR": "/a"})("muse-stop")
	b := UserHookCommandIn("/opt/terma", map[string]string{"TERMA_CONFIG_DIR": "/b"})("muse-stop")
	if sameHookCommand(a, b) || !sameHookCommand(a, a) || sameHookCommand(a, UserHookCommand("/opt/terma")("muse-stop")) {
		t.Fatal("an entry with other directories counts as the same")
	}
}

func TestHookEnvNamesOnlyWhatACleanEnvironmentWouldGetWrong(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	cfg, state := filepath.Join(home, ".config", "terma"), filepath.Join(home, ".local", "state", "terma")
	none := func(string) string { return "" }
	for _, tc := range []struct {
		name          string
		config, state string
		getenv        func(string) string
		want          map[string]string
	}{
		{"defaults", cfg, state, none, map[string]string{}},
		{"XDG_CONFIG_HOME only", "/x/terma", state, none, map[string]string{"TERMA_CONFIG_DIR": "/x/terma", "TERMA_STATE_DIR": state}},
		{"one directory for both", "/one", "/one", none, map[string]string{"TERMA_CONFIG_DIR": "/one", "TERMA_STATE_DIR": "/one"}},
		{"state moved", cfg, "/s", none, map[string]string{"TERMA_STATE_DIR": "/s"}},
		{"data and env", cfg, state, func(k string) string {
			return map[string]string{"XDG_DATA_HOME": "/data", "TERMA_ENV": "dev"}[k]
		}, map[string]string{"XDG_DATA_HOME": "/data", "TERMA_ENV": "dev"}},
		{"default data", cfg, state, func(k string) string {
			return map[string]string{"XDG_DATA_HOME": filepath.Join(home, ".local", "share")}[k]
		}, map[string]string{}},
	} {
		if got := HookEnv(tc.config, tc.state, tc.getenv); !maps.Equal(got, tc.want) {
			t.Errorf("%s: %v, want %v", tc.name, got, tc.want)
		}
	}
}

func TestTermaHookEnvReadsTheInstalledEntry(t *testing.T) {
	cmd := UserHookCommandIn("/opt/terma", map[string]string{"XDG_DATA_HOME": "/d", "TERMA_ENV": "dev"})("muse-stop")
	data, _ := json.Marshal(map[string]any{"hooks": map[string]any{"Stop": []any{map[string]any{"hooks": []any{map[string]string{"command": cmd}}}}}})
	got := TermaHookEnv(data)
	if got["XDG_DATA_HOME"] != "/d" || got["TERMA_ENV"] != "dev" {
		t.Fatalf("env %v", got)
	}
	kept := PreservedHookEnv(got, map[string]string{"TERMA_CONFIG_DIR": "/c"})
	if !maps.Equal(kept, map[string]string{"TERMA_CONFIG_DIR": "/c", "XDG_DATA_HOME": "/d", "TERMA_ENV": "dev"}) {
		t.Fatalf("preserved %v", kept)
	}
	if TermaHookEnv([]byte(`{"hooks":{}}`)) != nil {
		t.Fatal("env from a file without terma")
	}
}
