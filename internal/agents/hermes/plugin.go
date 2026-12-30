package hermes

import (
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

// Hermes has no usable OpenTelemetry export and its shell hooks do not fire in its TUI,
// so terma's plugin is its exporter and calls `terma hook hermes-*`.

//go:embed plugin/__init__.py
var hermesPluginTemplate string

//go:embed plugin/plugin.yaml
var hermesPluginManifest string

// pluginFile is the plugin's code, which holds the relay's token.
const (
	pluginFile   = "__init__.py"
	manifestFile = "plugin.yaml"
	cacheDir     = "__pycache__"
)

const hermesConfigMarker = "CONFIG_JSON = None  # terma:config"

type pluginConfig struct {
	Version            int               `json:"version"`
	Endpoint           string            `json:"endpoint"`
	Headers            map[string]string `json:"headers"`
	IncludePrompts     bool              `json:"includePrompts"`
	IncludeToolContent bool              `json:"includeToolContent"`
	HookCommand        []string          `json:"hookCommand"`
}

// home is Hermes's configuration directory: HERMES_HOME, else ~/.hermes.
func home() (string, error) {
	if d := os.Getenv("HERMES_HOME"); d != "" {
		return d, nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, ".hermes"), nil
}

func pluginDir() (string, error) {
	home, err := home()
	if err != nil {
		return "", err
	}
	return filepath.Join(home, "plugins", "terma"), nil
}

// renderPlugin splices cfg in as a JSON string literal: Go's quoting of it is valid Python too.
func renderPlugin(cfg pluginConfig) (string, error) {
	cfg.Version = 1
	if len(cfg.HookCommand) == 0 {
		cfg.HookCommand = []string{"terma", "hook"}
	}
	data, err := json.Marshal(cfg)
	if err != nil {
		return "", err
	}
	if !strings.Contains(hermesPluginTemplate, hermesConfigMarker) {
		return "", errors.New("hermes plugin template has no configuration line")
	}
	return strings.Replace(hermesPluginTemplate, hermesConfigMarker, "CONFIG_JSON = "+strconv.Quote(string(data))+"  # terma:config", 1), nil
}

// writePlugin writes terma's plugin and returns its directory, private to this user
// since it holds the relay's token.
func writePlugin(cfg pluginConfig) (string, error) {
	dir, err := pluginDir()
	if err != nil {
		return "", err
	}
	text, err := renderPlugin(cfg)
	if err != nil {
		return "", err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return "", err
	}
	if err := config.WriteFileAtomic(filepath.Join(dir, manifestFile), []byte(hermesPluginManifest), 0o600); err != nil {
		return "", err
	}
	return dir, config.WriteFileAtomic(filepath.Join(dir, pluginFile), []byte(text), 0o600)
}

// enablePlugin runs `hermes plugins enable`, the supported writer of plugins.enabled;
// stdin is closed, which declines its tool-override question (the plugin overrides none).
func enablePlugin(ctx context.Context) error {
	bin, err := exec.LookPath("hermes")
	if err != nil {
		return errors.New("hermes is not on PATH: enable the plugin with `hermes plugins enable terma`")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "plugins", "enable", "terma")
	cmd.Stdin = nil
	if out, err := cmd.CombinedOutput(); err != nil {
		return errors.New("hermes plugins enable terma: " + err.Error() + ": " + strings.TrimSpace(string(out)))
	}
	return nil
}

// disablePlugin turns terma's plugin off in Hermes, before its files go.
func disablePlugin(ctx context.Context) error {
	bin, err := exec.LookPath("hermes")
	if err != nil {
		return errors.New("hermes is not on PATH")
	}
	ctx, cancel := context.WithTimeout(ctx, 60*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bin, "plugins", "disable", "terma")
	cmd.Stdin = nil
	// Not what it prints: a traceback can quote the plugin, or a key of the developer's.
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("`hermes plugins disable terma`: %w", err)
	}
	return nil
}
