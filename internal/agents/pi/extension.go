package pi

import (
	_ "embed"
	"encoding/json"
	"errors"
	"path/filepath"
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
	Headers            map[string]string `json:"headers"`
	IncludePrompts     bool              `json:"includePrompts"`
	IncludeToolContent bool              `json:"includeToolContent"`
	HookCommand        []string          `json:"hookCommand"`
}

func relayExtension(cfg agents.RelayConfig) extensionConfig {
	return extensionConfig{Endpoint: cfg.Endpoint, Headers: relayexport.Headers(cfg),
		IncludePrompts: true, IncludeToolContent: true, HookCommand: cfg.HookCommand}
}

func renderExtension(cfg extensionConfig) (string, error) {
	cfg.Version = 1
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
	return path, relayexport.WriteOwn(path, []byte(text), 0o600)
}

func readExtensionConfig(data []byte) (*extensionConfig, bool) {
	_, rest, ok := strings.Cut(string(data), extensionConfigPrefix)
	if !ok {
		return nil, false
	}
	literal, _, ok := strings.Cut(rest, extensionConfigSuffix)
	var cfg extensionConfig
	if !ok || json.Unmarshal([]byte(literal), &cfg) != nil || cfg.Version != 1 || cfg.Endpoint == "" {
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
		if len(cfg.HookCommand) == 0 || !filepath.IsAbs(cfg.HookCommand[0]) || !executable(cfg.HookCommand[0]) {
			if terma, err := procinfo.AbsExecutable(); err == nil {
				cfg.HookCommand = []string{terma, "hook"}
			}
		}
		text, err := renderExtension(*cfg)
		return []byte(text), err == nil, err
	})
}
