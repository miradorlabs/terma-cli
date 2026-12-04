package codex

import (
	"cmp"
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/servinghost"
	"github.com/miradorlabs/terma-cli/internal/semconv"
)

const codexOpenAIProvider = "openai"

var codexLocalProviders = []string{"ollama", "lmstudio", "oss"}

var codexCloudProviders = map[string]string{
	"amazon-bedrock":         semconv.TermaServingBackendAwsBedrock,
	"amazon-bedrock-runtime": semconv.TermaServingBackendAwsBedrock,
	"gcp":                    semconv.TermaServingBackendGoogleVertex,
}

type codexRoutes struct {
	readable      bool
	openAIBaseURL string
	baseURLs      map[string]string
}

func readCodexRoutes() codexRoutes {
	path, err := (exporter{}).ConfigPath()
	if err != nil {
		return codexRoutes{}
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return codexRoutes{readable: true}
	}
	if err != nil {
		return codexRoutes{}
	}
	var doc struct {
		OpenAIBaseURL  string `toml:"openai_base_url"`
		ModelProviders map[string]struct {
			BaseURL string `toml:"base_url"`
		} `toml:"model_providers"`
	}
	if unmarshalTOMLLenient(data, &doc) != nil {
		return codexRoutes{}
	}
	routes := codexRoutes{readable: true, openAIBaseURL: strings.TrimSpace(doc.OpenAIBaseURL), baseURLs: map[string]string{}}
	for id, p := range doc.ModelProviders {
		routes.baseURLs[id] = strings.TrimSpace(p.BaseURL)
	}
	return routes
}

func (c codexRoutes) backend(provider string) string {
	if slices.Contains(codexLocalProviders, provider) {
		return semconv.TermaServingBackendPrivate
	}
	if provider == "" || !c.readable {
		return ""
	}
	if provider == codexOpenAIProvider {
		if c.openAIBaseURL == "" {
			return semconv.TermaServingBackendOpenai
		}
		return codexBaseURLBackend(c.openAIBaseURL)
	}
	if cloud, ok := codexCloudProviders[provider]; ok {
		base := c.baseURLs[provider]
		if base == "" {
			return cloud
		}
		if b := codexBaseURLBackend(base); b == "" || b == cloud {
			return b
		}
		return semconv.TermaServingBackendPrivate
	}
	return codexBaseURLBackend(c.baseURLs[provider])
}

var codexHostBackends = map[servinghost.Kind]string{
	servinghost.OpenAI:    semconv.TermaServingBackendOpenai,
	servinghost.Azure:     semconv.TermaServingBackendAzureOpenai,
	servinghost.Bedrock:   semconv.TermaServingBackendAwsBedrock,
	servinghost.Vertex:    semconv.TermaServingBackendGoogleVertex,
	servinghost.GooglePSC: semconv.TermaServingBackendGoogleVertex,
}

func codexBaseURLBackend(raw string) string {
	kind, ok := servinghost.Of(raw)
	if !ok {
		return ""
	}
	return cmp.Or(codexHostBackends[kind], semconv.TermaServingBackendPrivate)
}

func codexSessionProvider(line []byte) string {
	var meta struct {
		Payload struct {
			ModelProvider string `json:"model_provider"`
		} `json:"payload"`
	}
	if json.Unmarshal(line, &meta) != nil {
		return ""
	}
	return meta.Payload.ModelProvider
}
