package contract

import (
	"os"
	"testing"

	"github.com/miradorlabs/terma-cli/internal/agents/agentstest"
)

func TestMain(m *testing.M) { os.Exit(agentstest.RunWithCommand(m, "grok", "grok 1.0.92 (test)")) }
