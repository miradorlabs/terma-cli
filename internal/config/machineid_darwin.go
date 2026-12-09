package config

import (
	"context"
	"os/exec"
	"regexp"
	"strings"
	"time"
)

const machineIDTimeout = 2 * time.Second

var ioPlatformUUIDPattern = regexp.MustCompile(`"IOPlatformUUID"\s*=\s*"([^"]+)"`)

func platformMachineID() string {
	ctx, cancel := context.WithTimeout(context.Background(), machineIDTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/ioreg", "-rd1", "-c", "IOPlatformExpertDevice").Output()
	if err != nil {
		return ""
	}
	return parseIOPlatformUUID(string(out))
}

func parseIOPlatformUUID(out string) string {
	m := ioPlatformUUIDPattern.FindStringSubmatch(out)
	if len(m) < 2 {
		return ""
	}
	return strings.TrimSpace(m[1])
}
