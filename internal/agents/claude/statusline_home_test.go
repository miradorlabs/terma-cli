package claude

import (
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"testing"
)

func homeWithStatusLine(t *testing.T) (exporter, string) {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("USERPROFILE", home)
	t.Setenv("CLAUDE_CONFIG_DIR", "")
	if err := os.MkdirAll(filepath.Join(home, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(home, ".claude", "settings.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exporter{dir: filepath.Join(home, "terma")}
	if changed, err := c.InstallStatusLine(); err != nil || !changed {
		t.Fatalf("install %v %v", changed, err)
	}
	return c, home
}

func assertNoProjectOverride(t *testing.T, c exporter, cwd string) {
	t.Helper()
	st, err := c.StatusLineState(cwd)
	if err != nil || !st.Installed {
		t.Fatalf("state %+v err %v", st, err)
	}
	project := filepath.Join(cwd, ".claude", "settings.json")
	if slices.Contains(st.Overrides, project) {
		t.Fatalf("the user's own settings were reported as overriding themselves: %q", st.Overrides)
	}
}

func TestStatusLineFromHomeIsNotItsOwnOverride(t *testing.T) {
	c, home := homeWithStatusLine(t)
	assertNoProjectOverride(t, c, home)
}

func TestStatusLineConfigDirInsideTheProjectIsNotAnOverride(t *testing.T) {
	cwd := t.TempDir()
	t.Setenv("CLAUDE_CONFIG_DIR", filepath.Join(cwd, ".claude"))
	if err := os.MkdirAll(filepath.Join(cwd, ".claude"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cwd, ".claude", "settings.json"), []byte(`{}`), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exporter{dir: filepath.Join(cwd, "terma")}
	if changed, err := c.InstallStatusLine(); err != nil || !changed {
		t.Fatalf("install %v %v", changed, err)
	}
	assertNoProjectOverride(t, c, cwd)
}

func TestStatusLineFromASymlinkToHomeIsNotAnOverride(t *testing.T) {
	c, home := homeWithStatusLine(t)
	link := filepath.Join(t.TempDir(), "home-link")
	if err := os.Symlink(home, link); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink: %v", err)
		}
		t.Fatal(err)
	}
	assertNoProjectOverride(t, c, link)
}

func TestStatusLineFromHomeWithLinkedSettingsIsNotAnOverride(t *testing.T) {
	c, home := homeWithStatusLine(t)
	settings := filepath.Join(home, ".claude", "settings.json")
	data, err := os.ReadFile(settings)
	if err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(t.TempDir(), "settings.json")
	if err := os.WriteFile(target, data, 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(settings); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, settings); err != nil {
		if runtime.GOOS == "windows" {
			t.Skipf("symlink: %v", err)
		}
		t.Fatal(err)
	}
	assertNoProjectOverride(t, c, home)
}

func TestStatusLineLocalSettingsInHomeStillOverride(t *testing.T) {
	c, home := homeWithStatusLine(t)
	local := filepath.Join(home, ".claude", "settings.local.json")
	if err := os.WriteFile(local, []byte(`{"statusLine":{"type":"command","command":"echo mine"}}`), 0o644); err != nil {
		t.Fatal(err)
	}
	st, err := c.StatusLineState(home)
	if err != nil || !slices.Contains(st.Overrides, local) {
		t.Fatalf("settings.local.json in home was not reported: %+v err %v", st.Overrides, err)
	}
	if slices.Contains(st.Overrides, filepath.Join(home, ".claude", "settings.json")) {
		t.Fatalf("the user's own settings were reported: %q", st.Overrides)
	}
}
