package codex

import (
	"regexp"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/tomledit"
)

type tomlFile = tomledit.File

const otelTable = "otel"

var anyHeaderRE = regexp.MustCompile(`^\s*\[`)

func loadTOML(path string) (*tomlFile, error) { return tomledit.Load(path, otelTable) }

func renderTOMLValue(v any) (string, error) { return tomledit.Render(v) }

func parseTOMLValue(text string) (any, error) { return tomledit.Parse(text) }

func quoteTOMLKey(k string) string { return tomledit.QuoteKey(k) }

func quoteTOMLString(s string) string { return tomledit.QuoteString(s) }

func tomlTypeName(v any) string { return tomledit.TypeName(v) }

func unmarshalTOMLLenient(data []byte, v any) error { return tomledit.Unmarshal(data, v) }
