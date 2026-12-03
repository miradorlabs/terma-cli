//go:build windows

package cli

import (
	"testing"
	"time"
)

func opencodeSessions(*testing.T, string, string, string, time.Time) {}

func opencodeSecrets() []string { return nil }
