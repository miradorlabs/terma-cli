package shellrc

import (
	"errors"
	"io/fs"
	"os"
	"regexp"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/config"
)

var ErrNoShell = errors.New("terma writes shell functions for zsh, bash and fish only")

var launcherName = regexp.MustCompile(`^[a-z][a-z0-9_-]*$`)

func LaunchersOff() bool {
	return os.Getenv("TERMA_SHELL_LAUNCHERS") == "0"
}

func launcherMarkers(name string) (begin, end string) {
	return "# >>> terma launch " + name + " >>>", "# <<< terma launch " + name + " <<<"
}

func (rc RC) LauncherBlock(name string) string {
	begin, end := launcherMarkers(name)
	note := "# Runs " + name + " through terma, which adds its telemetry settings; without terma it runs as before."
	var body string
	if rc.Shell == "fish" {
		body = "if not functions -q " + name + "\n" +
			"    function " + name + "\n" +
			"        if command -q terma\n" +
			"            terma launch " + name + " -- $argv\n" +
			"        else\n" +
			"            command " + name + " $argv\n" +
			"        end\n" +
			"    end\n" +
			"end"
	} else {
		body = `case "$(command -v ` + name + ` 2>/dev/null)" in
/* | "") eval '` + name + `() {
  if command -v terma >/dev/null 2>&1; then
    terma launch ` + name + ` -- "$@"
  else
    command ` + name + ` "$@"
  fi
}' ;;
esac`
	}
	return begin + "\n" + note + "\n" + body + "\n" + end + "\n"
}

func InstallLauncher(name string) ([]string, error) {
	return editLaunchers(name, true)
}

func RemoveLauncher(name string) ([]string, error) {
	changed, err := editLaunchers(name, false)
	if errors.Is(err, ErrNoShell) {
		return nil, nil
	}
	return changed, err
}

func LauncherInstalled(name string) bool {
	rc, ok := ShellRC()
	if !ok || len(rc.Paths) == 0 {
		return false
	}
	for i, path := range rc.Paths {
		data, err := os.ReadFile(path)
		if err != nil {
			return false
		}
		if _, _, found := cutLauncher(string(data), name); !found && (i == 0 || rc.Shell != "bash" || !sourcesBashrc(data)) {
			return false
		}
	}
	return true
}

var bashrcSource = regexp.MustCompile(`(?m)^(?:[ \t]*if[ \t]+\[\[?[ \t]+-[efrs][ \t]+["']?(?:~|\$HOME|\$\{HOME\})/\.bashrc["']?[ \t]+\]\]?[ \t]*;[ \t]*then[ \t]+|[ \t]*\[\[?[ \t]+-[efrs][ \t]+["']?(?:~|\$HOME|\$\{HOME\})/\.bashrc["']?[ \t]+\]\]?[ \t]*&&[ \t]*)?(?:\.|source)[ \t]+["']?(?:~|\$HOME|\$\{HOME\})/\.bashrc["']?[ \t]*(?:;.*)?$`)

func sourcesBashrc(data []byte) bool {
	return bashrcSource.Match(data)
}

func loginSourcesBashrc(path, name string) bool {
	data, err := os.ReadFile(path)
	if err != nil || !sourcesBashrc(data) {
		return false
	}
	_, _, found := cutLauncher(string(data), name)
	return !found
}

func editLaunchers(name string, install bool) ([]string, error) {
	if !launcherName.MatchString(name) {
		return nil, errors.New("shellrc: " + name + " cannot name a shell function")
	}
	rc, ok := ShellRC()
	if !ok {
		return nil, ErrNoShell
	}
	var changed []string
	var roErrs []error
	for i, path := range rc.Paths {
		if install && i > 0 && rc.Shell == "bash" && len(roErrs) == 0 && loginSourcesBashrc(path, name) {
			continue
		}
		did, err := editLauncher(path, name, rc.LauncherBlock(name), install)
		if _, ok := config.ReadOnlyErrors(err); ok {
			roErrs = append(roErrs, err)
			continue
		}
		if err != nil {
			return changed, errors.Join(append(roErrs, err)...)
		}
		if did {
			changed = append(changed, path)
		}
	}
	return changed, errors.Join(roErrs...)
}

func editLauncher(path, name, block string, install bool) (bool, error) {
	writePath, _, err := config.ResolveWritePath(path)
	if err != nil {
		return false, err
	}
	mode := fs.FileMode(0o644)
	data, err := os.ReadFile(writePath)
	switch {
	case errors.Is(err, fs.ErrNotExist):
		if !install {
			return false, nil
		}
	case err != nil:
		return false, err
	default:
		if info, err := os.Stat(writePath); err == nil {
			mode = info.Mode().Perm()
		}
	}
	before := string(data)
	head, tail, found := cutLauncher(before, name)
	var after string
	switch {
	case install && found:
		after = head + block + tail
	case install:
		after = before
		if after != "" && !strings.HasSuffix(after, "\n") {
			after += "\n"
		}
		if after != "" {
			after += "\n"
		}
		after += block
	case found:
		if strings.HasSuffix(head, "\n\n") {
			head = strings.TrimSuffix(head, "\n")
		}
		after = head + tail
	default:
		return false, nil
	}
	if after == before {
		return false, nil
	}
	if err := config.WriteExternalFile(path, writePath, []byte(after), mode); err != nil {
		return false, err
	}
	return true, nil
}

func cutLauncher(text, name string) (head, tail string, found bool) {
	begin, end := launcherMarkers(name)
	start := -1
	for at := 0; at < len(text); {
		line, next := text[at:], len(text)
		if nl := strings.IndexByte(line, '\n'); nl >= 0 {
			line, next = line[:nl], at+nl+1
		}
		switch line {
		case begin:
			start = at
		case end:
			if start >= 0 {
				return text[:start], text[next:], true
			}
		}
		at = next
	}
	return text, "", false
}
