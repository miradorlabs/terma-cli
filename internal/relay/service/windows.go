package service

import (
	"maps"
	"regexp"
	"slices"
	"strings"
)

// Windows is the script the Run key starts at logon: terma.exe started directly would open a
// console window at every logon, so wscript starts it hidden.
func Windows(exe string, env map[string]string) string {
	q := func(s string) string { return `"` + strings.ReplaceAll(s, `"`, `""`) + `"` }
	var b strings.Builder
	b.WriteString("' terma's relay at logon: written by `terma relay daemon install`, removed by `terma relay daemon remove`.\r\n")
	b.WriteString("Set shell = CreateObject(\"WScript.Shell\")\r\n")
	b.WriteString("Set env = shell.Environment(\"Process\")\r\n")
	for _, k := range slices.Sorted(maps.Keys(env)) {
		b.WriteString("env(" + q(k) + ") = " + q(env[k]) + "\r\n")
	}
	b.WriteString("shell.Run " + q(`"`+exe+`" relay supervise`) + ", 0, False\r\n")
	return b.String()
}

// isLauncher reports whether data is a script Windows rendered, for whatever terma.
var isLauncher = regexp.MustCompile(`^' terma's relay at logon: [^\r\n]*\r\nSet shell = CreateObject\("WScript\.Shell"\)\r\n` +
	`Set env = shell\.Environment\("Process"\)\r\n(?:env\("[^\r\n]*"\) = "[^\r\n]*"\r\n)*` +
	`shell\.Run """[^\r\n]+"" relay supervise", 0, False\r\n$`).Match
