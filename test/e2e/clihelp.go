package e2e

import (
	"bufio"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
)

var (
	helpCommandsRE     = regexp.MustCompile(`(?i)^\s*(commands|subcommands|available (?:sub)?commands)\s*:?\s*$`)
	argparseCommandsRE = regexp.MustCompile(`^\s*\{([A-Za-z0-9_,-]+)\}`)
)

func HelpCommands(help, program string) []string {
	var out []string
	add := func(name string) {
		if name != "" && name != "help" && !strings.ContainsAny(name[:1], "-<[*{") && !slices.Contains(out, name) {
			out = append(out, name)
		}
	}
	sc := bufio.NewScanner(strings.NewReader(help))
	in, indent := false, -1
	var argparse []string
	for sc.Scan() {
		line := sc.Text()
		if m := argparseCommandsRE.FindStringSubmatch(line); m != nil && argparse == nil {
			argparse = strings.Split(m[1], ",")
		}
		if helpCommandsRE.MatchString(line) {
			in, indent = true, -1
			continue
		}
		if !in || strings.TrimSpace(line) == "" {
			continue
		}
		if line[0] != ' ' && line[0] != '\t' {
			in = false
			continue
		}
		at := len(line) - len(strings.TrimLeft(line, " \t"))
		if indent < 0 {
			indent = at
		}
		if at != indent {
			continue
		}
		fields := strings.Fields(line)
		name := fields[0]
		if (name == program || name == filepath.Base(program)) && len(fields) > 1 {
			name = fields[1]
		}
		name, _, _ = strings.Cut(strings.TrimSuffix(name, ","), "|")
		add(name)
	}
	if len(out) == 0 {
		for _, name := range argparse {
			add(name)
		}
	}
	return out
}

const helpWorkers = 6

func RecordHelpTree(t *testing.T, b Binary, env []string, program string) {
	t.Helper()
	recordHelpBoth(t, b, env)
	p := profileOf(t, b)
	profilesMu.Lock()
	top := p.Help["--help"]
	profilesMu.Unlock()
	subs := make(chan string)
	var wg sync.WaitGroup
	for range helpWorkers {
		wg.Go(func() {
			for sub := range subs {
				recordHelpBoth(t, b, env, sub)
			}
		})
	}
	for _, sub := range HelpCommands(top, program) {
		subs <- sub
	}
	close(subs)
	wg.Wait()
}

func recordHelpBoth(t *testing.T, b Binary, env []string, cmd ...string) {
	t.Helper()
	long := strings.Join(append(append([]string{}, cmd...), "--help"), " ")
	short := strings.Join(append(append([]string{}, cmd...), "-h"), " ")
	RecordHelp(t, b, env, append(append([]string{}, cmd...), "--help")...)
	RecordHelp(t, b, env, append(append([]string{}, cmd...), "-h")...)
	p := profileOf(t, b)
	profilesMu.Lock()
	defer profilesMu.Unlock()
	if p.Help[short] == p.Help[long] {
		delete(p.Help, short)
	}
}
