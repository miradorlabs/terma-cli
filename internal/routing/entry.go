package routing

import "github.com/miradorlabs/terma-cli/internal/config"

type Entry = config.Entry

func ParseEntry(raw string, wildcards bool) (Entry, bool) { return config.ParseEntry(raw, wildcards) }

func Normalize(s string) string { return config.Normalize(s) }

func Owner(repo string) string { return config.Owner(repo) }
