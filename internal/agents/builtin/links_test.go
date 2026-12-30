package builtin

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

// What terma left in folders of its own it knows by name only, which says nothing behind a link
// put in such a folder's place: those files stay, and the exporter still goes.
func TestUnconfigureDeletesNothingThroughALinkedFolderOfTermas(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege there")
	}
	token := strings.Repeat("0123456789abcdef", 3)
	for name, linked := range map[string][]string{
		"gemini": {".gemini/extensions/terma", ".gemini/extensions/terma/hooks"},
		"hermes": {".hermes/plugins/terma"},
	} {
		for _, link := range linked {
			t.Run(link, func(t *testing.T) {
				home := t.TempDir()
				t.Setenv("HOME", home)
				t.Setenv("GEMINI_CLI_HOME", "")
				t.Setenv("HERMES_HOME", "")
				t.Setenv("PATH", "")
				a, ok := Agents(t.TempDir()).Find[agents.RelayExporter](name)
				if !ok {
					t.Fatal("no such agent")
				}
				if _, err := a.ConfigureRelay(t.Context(), agents.RelayConfig{Endpoint: "http://127.0.0.1:43180", Token: token}); err != nil {
					t.Fatal(err)
				}
				link, elsewhere := filepath.Join(home, filepath.FromSlash(link)), filepath.Join(home, "elsewhere")
				if err := errors.Join(os.Rename(link, elsewhere), os.Symlink(elsewhere, link)); err != nil {
					t.Fatal(err)
				}
				before := files(t, elsewhere, token)
				result, err := a.UnconfigureRelay(t.Context(), token)
				if err != nil {
					t.Fatal(err)
				}
				if after := files(t, elsewhere, token); len(before) == 0 || strings.Join(after, " ") != strings.Join(before, " ") {
					t.Errorf("behind the link: %v, was %v", after, before)
				}
				if !strings.Contains(strings.Join(result.Notes, " "), "it is a link") {
					t.Errorf("notes do not name the link: %q", result.Notes)
				}
				if ours, _ := a.RelayFiles(token); len(ours) > 0 {
					t.Errorf("%v still sends to the relay", ours)
				}
			})
		}
	}
}

// files are those under dir that do not hold token.
func files(t *testing.T, dir, token string) []string {
	t.Helper()
	var found []string
	err := filepath.WalkDir(dir, func(path string, d os.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		data, err := os.ReadFile(path)
		if !strings.Contains(string(data), token) {
			found = append(found, path)
		}
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return found
}

// The files a developer links from their dotfiles are written through the link.
func TestUnconfigureKeepsDotfilesLinks(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("links need a privilege there")
	}
	token := strings.Repeat("0123456789abcdef", 3)
	for name, file := range map[string]string{"gemini": ".gemini/settings.json", "dsh": ".dsh/cordis.patch.yml"} {
		t.Run(name, func(t *testing.T) {
			home := t.TempDir()
			t.Setenv("HOME", home)
			t.Setenv("GEMINI_CLI_HOME", "")
			t.Setenv("DSH_HOME", "")
			a, ok := Agents(t.TempDir()).Find[agents.RelayExporter](name)
			if !ok {
				t.Fatal("no such agent")
			}
			if _, err := a.ConfigureRelay(t.Context(), agents.RelayConfig{Endpoint: "http://127.0.0.1:43180", Token: token}); err != nil {
				t.Fatal(err)
			}
			link, target := filepath.Join(home, filepath.FromSlash(file)), filepath.Join(home, "dotfile")
			if err := errors.Join(os.Rename(link, target), os.Symlink(target, link)); err != nil {
				t.Fatal(err)
			}
			if _, err := a.UnconfigureRelay(t.Context(), token); err != nil {
				t.Fatal(err)
			}
			if info, err := os.Lstat(link); err != nil || info.Mode()&os.ModeSymlink == 0 {
				t.Errorf("the link is gone: %v", err)
			}
			if data, err := os.ReadFile(target); err != nil || strings.Contains(string(data), "terma") || strings.Contains(string(data), token) {
				t.Errorf("behind the link: %q, %v", data, err)
			}
		})
	}
}
