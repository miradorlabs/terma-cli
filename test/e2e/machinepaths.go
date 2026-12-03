package e2e

import (
	"regexp"
	"strings"
)

const pathChars = `[^/\s"'=:;,|&()]`

var (
	suiteAppRE   = regexp.MustCompile(`(?:<[a-z-]+>|(?:/` + pathChars + `+)+)/test/e2e/versions/` + pathChars + `+/` + pathChars + `+/` + pathChars + `+\.app\b`)
	dataVolumeRE = regexp.MustCompile(`/System/Volumes/Data(/(?:Users|home|opt|usr/local|Applications|private/var/folders)/)`)
	checkoutRE   = regexp.MustCompile(`(?:/Users|/home)/` + pathChars + `+/work/[^/\s"'=:;,|&()_]` + pathChars + `*/[^/\s"'=:;,|&()_]` + pathChars + `*`)
	xcodeDevRE   = regexp.MustCompile(`/Applications/Xcode` + pathChars + `*\.app/Contents/Developer\b`)
	xcodeAppRE   = regexp.MustCompile(`/Applications/Xcode` + pathChars + `*\.app\b`)
	installedRE  = regexp.MustCompile(`(/home/linuxbrew/\.linuxbrew|/home/linuxbrew|/opt/homebrew|/usr/local/Cellar|/usr/local/opt|/usr/local/lib/node_modules)([^\s"'=:;,|&()<>]*)`)
	homeRE       = regexp.MustCompile(`/(?:Users|home)/` + pathChars + `+`)
	userTempRE   = regexp.MustCompile(`(?:/private)?/var/folders/[0-9a-z_]{2}/[0-9a-z_+]{16,}(/T\b)?`)
)

func MachinePaths(s string) string {
	if !strings.Contains(s, "/") {
		return s
	}
	s = dataVolumeRE.ReplaceAllString(s, "$1")
	s = suiteAppRE.ReplaceAllString(s, "<app>")
	s = checkoutRE.ReplaceAllString(s, "<checkout>")
	s = xcodeDevRE.ReplaceAllString(s, "<xcode>")
	s = xcodeAppRE.ReplaceAllString(s, "<xcode-app>")
	s = installedRE.ReplaceAllStringFunc(s, func(m string) string {
		sub := installedRE.FindStringSubmatch(m)
		if sub[2] != "" && sub[2][0] != '/' {
			return m
		}
		return installedName(sub[2])
	})
	s = userTempRE.ReplaceAllStringFunc(s, func(m string) string {
		if strings.HasSuffix(m, "/T") {
			return "<tmp>"
		}
		return "<tmp>/.."
	})
	return homeRE.ReplaceAllStringFunc(s, func(m string) string {
		if !isHome(m) {
			return m
		}
		return "<home>"
	})
}

var machineMarks = []string{"/Users/", "/home/runner", "/home/linuxbrew", "/opt/homebrew", "/usr/local/Cellar",
	"/usr/local/opt", "/usr/local/lib/node_modules", "/Applications/Xcode", "/test/e2e/versions/",
	"/System/Volumes/Data/"}

func MachinePathsMayApply(s string) bool {
	for _, m := range machineMarks {
		if strings.Contains(s, m) {
			return true
		}
	}
	return strings.Contains(s, "/home/") && strings.Contains(s, "/work/") || userTemp(s) != ""
}

func userTemp(s string) string {
	if !strings.Contains(s, "/var/folders/") {
		return ""
	}
	return userTempRE.FindString(s)
}

func isHome(dir string) bool {
	if name, ok := strings.CutPrefix(dir, "/Users/"); ok {
		return name != "Shared"
	}
	return dir == "/home/runner"
}

func installedName(rest string) string {
	segs := strings.Split(strings.Trim(rest, "/"), "/")
	switch {
	case rest == "" || rest == "/":
		return "<machine>"
	case len(segs) >= 2 && (segs[len(segs)-2] == "bin" || segs[len(segs)-2] == "sbin"):
		return segs[len(segs)-1]
	}
	return "<machine>/" + segs[len(segs)-1]
}

var machineLeaks = []string{"/Users/", "/opt/homebrew", "/Applications/Xcode", "/usr/local/Cellar", "/home/runner", "/home/linuxbrew"}

func MachineLeak(s string) string {
	if userTemp(s) != "" {
		return "/var/folders"
	}
	for _, l := range machineLeaks {
		for at := strings.Index(s, l); at >= 0; {
			if !strings.HasPrefix(s[at:], "/Users/Shared") {
				return l
			}
			next := strings.Index(s[at+1:], l)
			if next < 0 {
				break
			}
			at += 1 + next
		}
	}
	return ""
}
