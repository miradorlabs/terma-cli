package relayexport

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

func TestOwnHeaders(t *testing.T) {
	for data, own := range map[string]bool{
		"// Terma telemetry plugin for OpenCode.\nx":                                                       true,
		"// Terma telemetry plugin for OpenCode.\r\nx":                                                     true,
		"// Terma extension for OMP.\nx":                                                                   true,
		"// Terma extension for Pi (@earendil-works/pi-coding-agent).\nx":                                  true,
		"// Terma telemetry extension for omp.\nx":                                                         true,
		"// Terma extension for Pi (@earendil-works/pi-coding-agent) and omp (oh-my-pi, Pi's fork,\n// x)": true,
		"// Terma integration for our team\nx":                                                             false,
		"// Terma extension for OMP. Our copy.\nx":                                                         false,
		"// mine\n// Terma extension for OMP.\nx":                                                          false,
		"": false,
	} {
		if got := HasOwnHeader([]byte(data)); got != own {
			t.Errorf("HasOwnHeader(%q) = %v", data, got)
		}
	}
}

func TestRefreshLeavesAFolderAtThePluginPathAlone(t *testing.T) {
	path := filepath.Join(t.TempDir(), "terma.js")
	if err := os.Mkdir(path, 0o755); err != nil {
		t.Fatal(err)
	}
	_, changed, err := RefreshTemplate(path, func(data []byte) ([]byte, bool, error) { return bytes.ToUpper(data), true, nil })
	if changed || err != nil {
		t.Errorf("changed=%v err=%v", changed, err)
	}
}
