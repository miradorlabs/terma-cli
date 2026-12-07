package agents

import (
	"path"
	"path/filepath"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/procinfo"
)

type DeclarativeRequest struct {
	Terma    string
	Endpoint string
	Shell    string
}

type DeclarativeFile struct {
	Target  string `json:"target"`
	Format  string `json:"format"`
	Merge   bool   `json:"merge"`
	Content string `json:"content"`
	Note    string `json:"note,omitempty" yaml:"note,omitempty"`
}

type DeclarativeConfig struct {
	Agent string            `json:"agent"`
	Files []DeclarativeFile `json:"files"`
	Notes []string          `json:"notes,omitempty" yaml:"notes,omitempty"`
}

type Declarative interface {
	Agent
	DeclarativeConfig(req DeclarativeRequest) (DeclarativeConfig, error)
}

var bashLoginFiles = []string{".bash_profile", ".bash_login", ".profile"}

func DeclarativeTarget(a Agent, p string) bool {
	d, ok := a.(Declarative)
	if !ok {
		return false
	}
	cfg, err := d.DeclarativeConfig(DeclarativeRequest{Terma: "terma", Endpoint: "http://127.0.0.1:43180"})
	if err != nil {
		return false
	}
	base := filepath.Base(p)
	for _, f := range cfg.Files {
		target := path.Base(f.Target)
		if base == target || (target == ".bashrc" && slices.Contains(bashLoginFiles, base)) {
			return true
		}
	}
	return false
}

func PrintConfigHint(harnesses []string, hookExe, addr string) string {
	args := []string{"terma", "setup", "--print-config", "--harness", strings.Join(harnesses, ",")}
	if hookExe != "" && hookExe != "terma" && !procinfo.IsNixStorePath(hookExe) {
		args = append(args, "--terma", shellWord(hookExe))
	}
	if addr != "" {
		args = append(args, "--relay-addr", shellWord(addr))
	}
	return "`" + strings.Join(args, " ") + "`"
}

func shellWord(s string) string {
	if s != "" && !strings.ContainsFunc(s, func(r rune) bool {
		return (r < 'a' || r > 'z') && (r < 'A' || r > 'Z') && (r < '0' || r > '9') && !strings.ContainsRune("/._-:+@", r)
	}) {
		return s
	}
	return "'" + strings.ReplaceAll(s, "'", `'\''`) + "'"
}
