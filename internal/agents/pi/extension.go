package pi

import (
	_ "embed"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/agents/internal/relayexport"
	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

//go:embed terma.ts
var extensionTemplate string

const (
	extensionConfigPrefix = "const CONFIG: TermaConfig | null = "
	extensionConfigSuffix = " /* terma:config */"
	extensionConfigMarker = extensionConfigPrefix + "null" + extensionConfigSuffix
)

type extensionConfig struct {
	Version            int               `json:"version"`
	Endpoint           string            `json:"endpoint"`
	Headers            map[string]string `json:"headers,omitempty"`
	AuthCommand        []string          `json:"authCommand,omitempty"`
	IncludePrompts     bool              `json:"includePrompts"`
	IncludeToolContent bool              `json:"includeToolContent"`
	HookCommand        []string          `json:"hookCommand"`
}

var authCommandTail = []string{"relay", "auth-header", "--json"}

func relayExtension(cfg agents.RelayConfig) extensionConfig {
	terma := "terma"
	if len(cfg.HookCommand) > 0 && cfg.HookCommand[0] != "" {
		terma = cfg.HookCommand[0]
	}
	return extensionConfig{Endpoint: cfg.Endpoint, AuthCommand: append([]string{terma}, authCommandTail...),
		IncludePrompts: true, IncludeToolContent: true, HookCommand: cfg.HookCommand}
}

func renderExtension(cfg extensionConfig) (string, error) {
	cfg.Version = 1
	if len(cfg.AuthCommand) > 0 {
		cfg.Version = 2
	}
	if len(cfg.HookCommand) == 0 {
		cfg.HookCommand = []string{"terma", "hook"}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	if !strings.Contains(extensionTemplate, extensionConfigMarker) {
		return "", errors.New("pi extension template has no configuration line")
	}
	return strings.Replace(extensionTemplate, extensionConfigMarker, extensionConfigPrefix+string(data)+extensionConfigSuffix, 1), nil
}

func writeExtension(path string, cfg extensionConfig) (string, error) {
	text, err := renderExtension(cfg)
	if err != nil {
		return "", err
	}
	if data, err := os.ReadFile(path); err == nil && extensionMatches(data, cfg) {
		if relayexport.OthersCanWrite(path) {
			return path, relayexport.WriteOwn(path, data, 0o644)
		}
		return path, nil
	}
	return path, relayexport.WriteOwn(path, []byte(text), 0o644)
}

func extensionMatches(data []byte, want extensionConfig) bool {
	have, ok := readExtensionConfig(data)
	if !ok {
		return false
	}
	if text, err := renderExtension(*have); err != nil || text != string(data) {
		return false
	}
	if len(want.HookCommand) == 0 {
		want.HookCommand = []string{"terma", "hook"}
	}
	return have.Endpoint == want.Endpoint && have.IncludePrompts == want.IncludePrompts && have.IncludeToolContent == want.IncludeToolContent &&
		len(have.Headers) == 0 && len(want.Headers) == 0 &&
		sameCommand(have.HookCommand, want.HookCommand) && sameCommand(have.AuthCommand, want.AuthCommand)
}

func sameCommand(have, want []string) bool {
	if len(have) != len(want) || !slices.Equal(have[min(1, len(have)):], want[min(1, len(want)):]) {
		return false
	}
	if len(have) == 0 {
		return true
	}
	return have[0] == want[0] || (!procinfo.IsNixStorePath(have[0]) && procinfo.SameBinary(have[0], want[0]))
}

func readExtensionConfig(data []byte) (*extensionConfig, bool) {
	_, rest, ok := strings.Cut(string(data), extensionConfigPrefix)
	if !ok {
		return nil, false
	}
	literal, _, ok := strings.Cut(rest, extensionConfigSuffix)
	var cfg extensionConfig
	if !ok || json.Unmarshal([]byte(literal), &cfg) != nil || (cfg.Version != 1 && cfg.Version != 2) || cfg.Endpoint == "" {
		return nil, false
	}
	return &cfg, true
}

func refreshExtension() (string, bool, error) {
	path, err := extensionFile()
	if err != nil {
		return "", false, err
	}
	return relayexport.RefreshTemplate(path, func(data []byte) ([]byte, bool, error) {
		cfg, ok := readExtensionConfig(data)
		if !ok {
			return nil, false, nil
		}
		terma, termaErr := procinfo.AbsExecutable()
		if cfg.Version == 1 && (len(cfg.HookCommand) == 0 || !filepath.IsAbs(cfg.HookCommand[0]) || !procinfo.Runnable(cfg.HookCommand[0])) && termaErr == nil {
			cfg.HookCommand = []string{terma, "hook"}
		}
		if cfg.Version == 2 && termaErr == nil {
			cfg.HookCommand = refreshedCommand(cfg.HookCommand, terma, []string{"hook"})
			cfg.AuthCommand = refreshedCommand(cfg.AuthCommand, terma, authCommandTail)
		}
		text, err := renderExtension(*cfg)
		return []byte(text), err == nil, err
	})
}

func refreshedCommand(cmd []string, terma string, tail []string) []string {
	if len(cmd) == 0 {
		return append([]string{terma}, tail...)
	}
	if !procinfo.Runnable(cmd[0]) || (procinfo.IsNixStorePath(cmd[0]) && !procinfo.IsNixStorePath(terma)) {
		return append([]string{terma}, cmd[1:]...)
	}
	return cmd
}
