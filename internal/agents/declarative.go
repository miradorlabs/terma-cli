package agents

import (
	"path"
	"path/filepath"
	"slices"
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
