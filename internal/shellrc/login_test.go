package shellrc

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const homeManagerProfile = "# include .profile if it exists\n[[ -f ~/.profile ]] && . ~/.profile\n\n# include .bashrc if it exists\n[[ -f ~/.bashrc ]] && . ~/.bashrc\n"

func TestALoginFileThatSourcesBashrcNeedsNoBlock(t *testing.T) {
	home := rcSandbox(t, "bash")
	bashrc := filepath.Join(home, ".bashrc")
	profile := filepath.Join(home, ".bash_profile")
	if err := os.WriteFile(bashrc, []byte("export EDITOR=vim\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, []byte(homeManagerProfile), 0o644); err != nil {
		t.Fatal(err)
	}
	changed, err := InstallLauncher("agentx")
	if err != nil || !slices.Equal(changed, []string{bashrc}) {
		t.Fatalf("install changed %v, %v; want .bashrc alone", changed, err)
	}
	if data, _ := os.ReadFile(profile); string(data) != homeManagerProfile {
		t.Fatalf(".bash_profile, which sources .bashrc, was edited:\n%s", data)
	}
	if !LauncherInstalled("agentx") {
		t.Fatal("a login file that sources .bashrc does not count as set up")
	}
}

func TestRemovalStillCleansALoginFileThatSourcesBashrc(t *testing.T) {
	home := rcSandbox(t, "bash")
	bashrc := filepath.Join(home, ".bashrc")
	profile := filepath.Join(home, ".bash_profile")
	block := RC{Shell: "bash"}.LauncherBlock("agentx")
	if err := os.WriteFile(bashrc, []byte(block), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(profile, []byte(homeManagerProfile+"\n"+block), 0o644); err != nil {
		t.Fatal(err)
	}
	removed, err := RemoveLauncher("agentx")
	if err != nil || !slices.Equal(removed, []string{bashrc, profile}) {
		t.Fatalf("remove changed %v, %v", removed, err)
	}
	if data, _ := os.ReadFile(profile); strings.Contains(string(data), "terma launch") {
		t.Fatalf("an older block stayed in .bash_profile:\n%s", data)
	}
}
