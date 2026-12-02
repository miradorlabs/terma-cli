package service

import (
	"html"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
)

const StopWindow = 3 * time.Minute

const RestartWait = StopWindow + 5*time.Second

func Launchd(label, exe, logPath string, env map[string]string) string {
	esc := html.EscapeString
	var b strings.Builder
	b.WriteString(`<?xml version="1.0" encoding="UTF-8"?>
<!DOCTYPE plist PUBLIC "-//Apple//DTD PLIST 1.0//EN" "http://www.apple.com/DTDs/PropertyList-1.0.dtd">
<plist version="1.0">
<dict>
  <key>Label</key><string>` + esc(label) + `</string>
  <key>ProgramArguments</key>
  <array>
    <string>` + esc(exe) + `</string><string>relay</string><string>run</string><string>--service</string><string>--idle</string><string>0</string><string>--quiet</string>
  </array>
  <key>EnvironmentVariables</key>
  <dict>
`)
	for _, k := range slices.Sorted(maps.Keys(env)) {
		b.WriteString("    <key>" + esc(k) + "</key><string>" + esc(env[k]) + "</string>\n")
	}
	b.WriteString(`  </dict>
  <key>RunAtLoad</key><true/>
  <key>KeepAlive</key><dict><key>SuccessfulExit</key><false/></dict>
  <key>ThrottleInterval</key><integer>5</integer>
  <key>ExitTimeOut</key><integer>` + strconv.Itoa(int(StopWindow/time.Second)) + `</integer>
  <key>ProcessType</key><string>Background</string>
  <key>StandardOutPath</key><string>` + esc(logPath) + `</string>
  <key>StandardErrorPath</key><string>` + esc(logPath) + `</string>
</dict>
</plist>
`)
	return b.String()
}
