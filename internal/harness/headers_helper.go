package harness

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/account/serverkey"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/project"
)

func HelpersDir(dir string) string { return filepath.Join(dir, "helpers") }

func HelperFilePath(dir string, h Harness, projectID string) (string, error) {
	if !project.ValidID(projectID) {
		return "", fmt.Errorf("invalid project id %q: expected letters, digits, dot, dash or underscore", projectID)
	}
	return filepath.Join(HelpersDir(dir), h.Name()+"-otel-"+projectID), nil
}

var helperKeyRE = serverkey.Pattern

func WriteHelper(path, key string) error {
	if strings.ContainsAny(key, `'"\$`+"`\n") {
		return errors.New("key contains characters that cannot be embedded in a helper script")
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return fmt.Errorf("create %s: %w", filepath.Dir(path), err)
	}
	script := fmt.Sprintf(`#!/bin/sh
# Written by terma. The agent runs this to fetch the Authorization header
# for its OTLP export, so the key never sits in its settings file. Managed
# by terma; do not edit.
echo '{"Authorization": "Bearer %s"}'
`, key)
	return config.WriteFileAtomic(path, []byte(script), 0o700)
}

func KeyFromHelper(path string) string {
	data, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	return helperKeyRE.FindString(string(data))
}

func DeleteHelper(path string) error {
	if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	return nil
}

func IsOwnHelper(dir, value string) bool {
	abs, err := filepath.Abs(strings.TrimSpace(value))
	if err != nil {
		return false
	}
	return strings.HasPrefix(abs, HelpersDir(dir)+string(filepath.Separator))
}
