package grok

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	onWindows = false
	os.Exit(m.Run())
}
