package cli

import (
	"bytes"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"github.com/spf13/cobra"
)

var primaryCommands = []string{
	"doctor", "history", "projects", "setup", "teardown", "update",
}

var advancedCommands = []string{
	"agents", "auth", "coach", "config", "hook", "launch", "nate", "relay", "route", "spool", "status", "tools", "version",
}

func commandNamed(root *cobra.Command, name string) *cobra.Command {
	for _, c := range root.Commands() {
		if c.Name() == name {
			return c
		}
	}
	return nil
}

func TestHelpListsOnlyThePrimaryCommands(t *testing.T) {
	var visible []string
	for _, c := range testApp.NewRootCommand().Commands() {
		if c.IsAvailableCommand() && c.Name() != "help" && c.Name() != "completion" {
			visible = append(visible, c.Name())
		}
	}
	slices.Sort(visible)
	if !slices.Equal(visible, primaryCommands) {
		t.Fatalf("`terma --help` lists\n  %v\nwant\n  %v\nA new command is advanced unless a developer needs it day to day: give it `Hidden: true` and add it to advancedCommands.", visible, primaryCommands)
	}

	listing, _, err := termaRun{}.exec(t, "--help")
	if err != nil {
		t.Fatal(err)
	}
	if i := strings.Index(listing, "Available Commands:"); i >= 0 {
		listing = listing[i:]
	}
	if j := strings.Index(listing, "Flags:"); j >= 0 {
		listing = listing[:j]
	}
	for _, name := range append(slices.Clone(advancedCommands), "completion") {
		if regexp.MustCompile(`(?m)^\s+` + regexp.QuoteMeta(name) + `\s`).MatchString(listing) {
			t.Errorf("`terma --help` lists the advanced command %q:\n%s", name, listing)
		}
	}
}

func TestAdvancedCommandsAreHiddenNotRemoved(t *testing.T) {
	useConfigDir(t, t.TempDir())
	root := testApp.NewRootCommand()
	var known []string
	for _, c := range root.Commands() {
		known = append(known, c.Name())
	}
	for _, name := range advancedCommands {
		c := commandNamed(root, name)
		if c == nil {
			t.Errorf("%q is gone; it was meant to be hidden, not removed (have %v)", name, known)
			continue
		}
		if !c.Hidden {
			t.Errorf("%q is advanced and must be `Hidden: true`", name)
		}
		if out, err := runTerma(t, name, "--help"); err != nil || out == "" {
			t.Errorf("`terma %s --help` = %v, output %q", name, err, out)
		}
	}
	for _, name := range known {
		if name == "help" || name == "completion" {
			continue
		}
		if !slices.Contains(primaryCommands, name) && !slices.Contains(advancedCommands, name) {
			t.Errorf("%q is in neither primaryCommands nor advancedCommands", name)
		}
	}
}

var namedCommand = regexp.MustCompile("`terma ([a-z][a-z-]*)[^`\n]*`")

var unquotedCommand = regexp.MustCompile(`(?:Fix:\s*"|[Ww]ith: )terma ([a-z][a-z-]*)`)

func TestEveryCommandAMessageNamesExists(t *testing.T) {
	root := testApp.NewRootCommand()
	exists := map[string]bool{"help": true, "completion": true}
	for _, c := range root.Commands() {
		exists[c.Name()] = true
		for _, alias := range c.Aliases {
			exists[alias] = true
		}
	}
	shipped := func(path string) bool {
		switch {
		case strings.HasSuffix(path, ".go"):
			return !strings.HasSuffix(path, "_test.go")
		case strings.HasSuffix(path, ".md"):
			return true
		}
		return false
	}
	for _, dir := range []string{filepath.Join("..", "..", "cmd"), "..", filepath.Join("..", "..", "docs"), filepath.Join("..", "..", "README.md")} {
		err := filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
			if err != nil {
				return err
			}
			if d.IsDir() || !shipped(path) || agentPhraseSource(path) {
				return nil
			}
			data, err := os.ReadFile(path)
			if err != nil {
				return err
			}
			for i, line := range strings.Split(string(data), "\n") {
				if !strings.Contains(line, "terma ") {
					continue
				}
				named := append(namedCommand.FindAllStringSubmatch(line, -1), unquotedCommand.FindAllStringSubmatch(line, -1)...)
				for _, m := range named {
					if !exists[m[1]] {
						t.Errorf("%s:%d tells someone to run `terma %s`, which is not a command: %s", path, i+1, m[1], strings.TrimSpace(line))
					}
				}
			}
			return nil
		})
		if err != nil {
			t.Fatal(err)
		}
	}
}

func TestCompletionIsHiddenNotRemoved(t *testing.T) {
	out, err := runTerma(t, "completion", "zsh")
	if err != nil || !strings.Contains(out, "compdef") {
		t.Fatalf("`terma completion zsh` = %v, output %.200q", err, out)
	}
}

func TestDesktopGrantIsAHiddenSetupFlag(t *testing.T) {
	setup := commandNamed(testApp.NewRootCommand(), "setup")
	flag := setup.Flags().Lookup("desktop-grant")
	if flag == nil || !flag.Hidden {
		t.Fatalf("setup's --desktop-grant = %+v, want a hidden flag", flag)
	}
	help, _, err := termaRun{}.exec(t, "setup", "--help")
	if err != nil || strings.Contains(help, "desktop-grant") {
		t.Fatalf("`terma setup --help` shows --desktop-grant (%v):\n%s", err, help)
	}
}

var accountModelPattern = regexp.MustCompile(`(?i)personal|organi[sz]ation|default project|workspace|--org\b|your project\b|projects? (already|rejected|collects)`)

func TestHelpHidesHowAccountsAreOrganized(t *testing.T) {
	var walk func(c *cobra.Command)
	walk = func(c *cobra.Command) {
		if found := accountModelPattern.FindString(c.Short + "\n" + c.Long + "\n" + c.UsageString()); found != "" {
			t.Errorf("`%s --help` mentions %q", c.CommandPath(), found)
		}
		for _, sub := range c.Commands() {
			walk(sub)
		}
	}
	walk(testApp.NewRootCommand())
}

func TestSetupHelpDoesNotRecommendTheRetiredRelease(t *testing.T) {
	help, err := runTerma(t, "setup", "--help")
	if err != nil || !strings.Contains(strings.Join(strings.Fields(help), " "), "your user profile, which your session data goes to") || strings.Contains(help, "0.3") {
		t.Fatalf("`terma setup --help` does not say where session data goes, or names terma 0.3 (%v):\n%s", err, help)
	}
}

var hiddenEnvHelpPattern = regexp.MustCompile(`(?i)\b(?:TERMA_ENV|dev)\b|--env\b|local\s+env|env\S*[^\n]*\blocal\b|dev\.terma\.ai`)

func TestHelpHidesInternalEnvironments(t *testing.T) {
	root := testApp.NewRootCommand()
	for _, name := range []string{"env", "api-url", "auth-url", "app-url", "otlp-url"} {
		flag := root.PersistentFlags().Lookup(name)
		if flag == nil || !flag.Hidden {
			t.Fatalf("root persistent flag --%s = %+v, want a hidden flag", name, flag)
		}
	}
	var walk func(*cobra.Command)
	walk = func(cmd *cobra.Command) {
		var buf bytes.Buffer
		cmd.SetOut(&buf)
		cmd.SetErr(&buf)
		if err := cmd.Help(); err != nil {
			t.Errorf("`%s --help`: %v", cmd.CommandPath(), err)
		} else if m := hiddenEnvHelpPattern.FindString(buf.String()); m != "" {
			t.Errorf("`%s --help` mentions hidden environment (%q):\n%s", cmd.CommandPath(), m, buf.String())
		}
		for _, sub := range cmd.Commands() {
			if sub.Name() == "help" || sub.Name() == "completion" {
				continue
			}
			walk(sub)
		}
	}
	walk(root)
}

var agentPhraseSources = []string{"internal/notifications/mute.go"}

func agentPhraseSource(path string) bool {
	abs, err := filepath.Abs(path)
	return err == nil && slices.ContainsFunc(agentPhraseSources, func(src string) bool { return strings.HasSuffix(filepath.ToSlash(abs), "/"+src) })
}

var hiddenCommandSources = []string{
	"internal/cli/coach.go", "internal/cli/config.go", "internal/relay/service/windows.go",
}

func TestMessagesNameOnlyPrimaryCommands(t *testing.T) {
	root := filepath.Join("..", "..")
	for _, src := range hiddenCommandSources {
		if _, err := os.Stat(filepath.Join(root, src)); err != nil {
			t.Errorf("hiddenCommandSources names %s: %v", src, err)
		}
	}
	err := filepath.WalkDir(filepath.Join(root, "internal"), func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() || !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		rel, _ := filepath.Rel(root, path)
		rel = filepath.ToSlash(rel)
		if slices.Contains(hiddenCommandSources, rel) || agentPhraseSource(path) {
			return nil
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		for i, line := range strings.Split(string(data), "\n") {
			if !strings.Contains(line, "terma ") || strings.HasPrefix(strings.TrimSpace(line), "//") {
				continue
			}
			named := append(namedCommand.FindAllStringSubmatch(line, -1), unquotedCommand.FindAllStringSubmatch(line, -1)...)
			for _, m := range named {
				if !slices.Contains(primaryCommands, m[1]) && m[1] != "hook" && m[1] != "login" {
					t.Errorf("%s:%d tells someone to run `terma %s`, which is not one of %v: %s", rel, i+1, m[1], primaryCommands, strings.TrimSpace(line))
				}
			}
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
}
