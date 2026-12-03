package routing

import (
	"encoding/json"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/miradorlabs/terma-cli/internal/config"
)

type grammarCase struct {
	Entry  string `json:"entry"`
	Server string `json:"server"`
	CLI    string `json:"cli"`
}

func TestEntryGrammarSharedWithServer(t *testing.T) {
	raw, err := os.ReadFile("testdata/entry_grammar.json")
	if err != nil {
		t.Fatal(err)
	}
	var table struct {
		Cases []grammarCase `json:"cases"`
	}
	if err := json.Unmarshal(raw, &table); err != nil {
		t.Fatal(err)
	}
	if len(table.Cases) == 0 {
		t.Fatal("the table has no cases")
	}
	kinds := map[string]bool{"exact": true, "wildcard": true, "refused": true}
	seen := map[string]bool{}
	for _, c := range table.Cases {
		if !kinds[c.Server] || !kinds[c.CLI] {
			t.Errorf("%q: server %q and cli %q must each be exact, wildcard or refused", c.Entry, c.Server, c.CLI)
		}
		dup := c.Entry
		if c.Server != "refused" {
			dup = "stored:" + strings.ToLower(c.Entry)
		}
		if seen[dup] {
			t.Errorf("%q is listed twice", c.Entry)
		}
		seen[dup] = true
		if got := reading(c.Entry, true); got != c.CLI {
			t.Errorf("ParseEntry(%q) reads %s, the table says %s", c.Entry, got, c.CLI)
		}
		if !strings.Contains(c.Entry, "*") {
			if got, with := reading(c.Entry, false), reading(c.Entry, true); got != with {
				t.Errorf("ParseEntry(%q) without wildcards reads %s, with them %s", c.Entry, got, with)
			}
		}
		if c.Server != "refused" && c.CLI == "refused" {
			t.Errorf("%q: the server stores it, so the CLI must read it", c.Entry)
		}
		if c.Server != "refused" && (c.Server == "wildcard") != (c.CLI == "wildcard") {
			t.Errorf("%q: the server reads it as %s and the CLI as %s", c.Entry, c.Server, c.CLI)
		}
		admits(t, c)
	}
}

func reading(entry string, wildcards bool) string {
	e, ok := ParseEntry(entry, wildcards)
	switch {
	case !ok:
		return "refused"
	case e.Wildcard():
		return "wildcard"
	default:
		return "exact"
	}
}

func admits(t *testing.T, c grammarCase) {
	t.Helper()
	for _, wildcards := range []bool{true, false} {
		p := config.Policy{Mode: config.ModeRepo, Repositories: []string{c.Entry}, Wildcards: wildcards,
			ProjectID: "project", FetchedAt: time.Now()}
		admitted := func(origin string) bool { return p.Admits(config.Repository{Origin: origin}) }
		e, _ := ParseEntry(c.Entry, wildcards)
		prefix := Normalize(strings.TrimSuffix(strings.TrimSpace(c.Entry), "/*"))
		switch {
		case !wildcards && strings.Contains(c.Entry, "*"):
			if admitted(prefix+"/any") || admitted(prefix) || admitted(Normalize(c.Entry)) {
				t.Errorf("%q: a 1.x policy admits a repository by it", c.Entry)
			}
		case c.CLI == "refused":
			if !p.AdmitsNone() || admitted(Normalize(c.Entry)) {
				t.Errorf("%q (wildcards %v): refused, but Admits takes it", c.Entry, wildcards)
			}
		case c.CLI == "exact":
			if !admitted(e.Key()) || admitted(e.Key()+"/more") {
				t.Errorf("%q (wildcards %v): Admits does not take it as exactly %s", c.Entry, wildcards, e.Key())
			}
		default:
			if !admitted(prefix+"/any") || !admitted(prefix+"/any/deeper") || admitted(prefix) {
				t.Errorf("%q: Admits does not take it as every repository under %s", c.Entry, prefix)
			}
		}
	}
}
