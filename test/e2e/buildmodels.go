package e2e

import (
	"fmt"
	"os"
)

var modelBuilds = map[string]func(version string) (string, error){
	"claude": ensureClaude,
	"codex":  func(version string) (string, error) { return ensureCodexExecutable(version, "codex") },
}

func ScansModels(harness string) bool { return modelBuilds[harness] != nil }

func BuildModels(harness, version string) ([]string, error) {
	ensure := modelBuilds[harness]
	if ensure == nil {
		return nil, fmt.Errorf("%s: no model scan", harness)
	}
	path, err := ensure(version)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	models := ModelsIn(data, harness)
	if len(models) == 0 {
		return nil, fmt.Errorf("%s %s: its executable names no model", harness, version)
	}
	return models, nil
}
