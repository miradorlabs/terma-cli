//go:build windows

package tooldiscovery

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func createJunction(t *testing.T, link, target string) {
	t.Helper()
	cmd := exec.Command("cmd", "/c", "mklink", "/J", link, target)
	out, err := cmd.CombinedOutput()
	if err != nil {
		t.Fatalf("mklink /J %q %q failed: %v (%s)", link, target, err, string(out))
	}
}

func TestWindowsJunctionHomeFollowedAndExtraRootRejected(t *testing.T) {
	base := t.TempDir()
	realHome := filepath.Join(base, "real-home")
	homeJunction := filepath.Join(base, "home-junction")

	writeFile(t, filepath.Join(realHome, ".claude", "skills", "win-skill", "SKILL.md"), "# win\n")
	writeFile(t, filepath.Join(realHome, ".claude.json"), `{"mcpServers":{"win-mcp":{"command":"bin"}}}`)
	createJunction(t, homeJunction, realHome)

	t.Setenv("USERPROFILE", homeJunction)
	t.Setenv("HOME", homeJunction)

	res := Inspect(Spec{
		Agent:      "claude",
		ConfigDir:  filepath.Join(homeJunction, ".claude"),
		SkillsDirs: []string{filepath.Join(homeJunction, ".claude", "skills")},
		JSONMCP:    []JSONMCPSource{{Path: filepath.Join(homeJunction, ".claude.json"), Key: "mcpServers"}},
	})
	if !res.Writable {
		t.Fatalf("Inspect(junction USERPROFILE) writable=false (%q), want true", res.ReadOnlyReason)
	}
	if len(res.Skills) != 1 || res.Skills[0].Name != "win-skill" {
		t.Fatalf("Inspect(junction USERPROFILE) skills = %+v, want win-skill", res.Skills)
	}
	if len(res.MCPServers) != 1 || res.MCPServers[0].Name != "win-mcp" {
		t.Fatalf("Inspect(junction USERPROFILE) mcp = %+v, want win-mcp", res.MCPServers)
	}

	realExtra := filepath.Join(base, "real-extra")
	extraJunction := filepath.Join(base, "extra-junction")
	writeFile(t, filepath.Join(realExtra, "skills", "ext-skill", "SKILL.md"), "# ext\n")
	writeFile(t, filepath.Join(realExtra, "mcp.json"), `{"mcpServers":{"ext-mcp":{"command":"bin"}}}`)
	createJunction(t, extraJunction, realExtra)

	resExtra := Inspect(Spec{
		Agent:      "custom",
		ConfigDir:  extraJunction,
		ExtraRoots: []string{extraJunction},
		SkillsDirs: []string{filepath.Join(extraJunction, "skills")},
		JSONMCP:    []JSONMCPSource{{Path: filepath.Join(extraJunction, "mcp.json"), Key: "mcpServers"}},
	})
	if resExtra.Writable || !strings.Contains(resExtra.ReadOnlyReason, "outside trusted") {
		t.Fatalf("Inspect(junction extra root) = %+v, want non-writable outside trusted", resExtra)
	}
	if len(resExtra.Skills) != 0 || len(resExtra.MCPServers) != 0 {
		t.Fatalf("Inspect(junction extra root) leaked tools: %+v", resExtra)
	}

	targetDrive := `Z:\`
	if strings.EqualFold(filepath.VolumeName(base), "Z:") {
		targetDrive = `Y:\`
	}
	remoteJunction := filepath.Join(base, "remote-home-junction")
	createJunction(t, remoteJunction, targetDrive+"remote-home")
	t.Cleanup(func() { _ = os.Remove(remoteJunction) })

	var checkedTargetDrive bool
	orig := isRemoteDrive
	isRemoteDrive = func(root string) bool {
		if strings.EqualFold(root, targetDrive) {
			checkedTargetDrive = true
			return true
		}
		return false
	}
	t.Cleanup(func() { isRemoteDrive = orig })
	t.Setenv("USERPROFILE", remoteJunction)
	t.Setenv("HOME", remoteJunction)

	if entry, ok := openHomeRoot(remoteJunction); ok {
		if entry.handle != nil {
			entry.handle.close()
		}
		t.Fatalf("openHomeRoot admitted junction pointing to simulated remote drive %q", targetDrive)
	}
	if !checkedTargetDrive {
		t.Fatalf("expected openHomeRoot to evaluate isRemoteDrive for junction target drive %q", targetDrive)
	}
}
