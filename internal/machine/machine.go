package machine

import (
	"net"
	"os"
	"strings"
	"sync"
)

var (
	mu    sync.Mutex
	local string
)

func Name() string {
	mu.Lock()
	defer mu.Unlock()
	if local == "" {
		local = localName()
	}
	return pick(local, os.Hostname)
}

func pick(local string, hostname func() (string, error)) string {
	name := local
	if name == "" {
		name, _ = hostname()
	}
	return short(name)
}

func short(name string) string {
	if net.ParseIP(name) != nil {
		return name
	}
	if first, _, found := strings.Cut(name, "."); found && first != "" {
		return first
	}
	return name
}
