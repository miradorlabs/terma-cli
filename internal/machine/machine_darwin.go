package machine

import (
	"context"
	"os/exec"
	"strings"
	"time"
)

func localName() string { return firstSet(scutil) }

func firstSet(get func(key string) string) string {
	for _, key := range []string{"HostName", "LocalHostName"} {
		if v := get(key); v != "" {
			return v
		}
	}
	return ""
}

func scutil(key string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, "/usr/sbin/scutil", "--get", key).Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
