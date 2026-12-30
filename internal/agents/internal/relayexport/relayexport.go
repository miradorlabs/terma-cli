// Package relayexport is what the agents' relay exporters share.
package relayexport

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

// Native points an agent's own OTLP exporter at the relay with all content; the relay
// withholds it per the team's policy.
func Native(h harness.Harness, cfg agents.RelayConfig) (agents.RelayResult, error) {
	return agents.RelayResult{}, h.Connect(harness.Exporter{Endpoint: cfg.Endpoint, APIKey: cfg.Token, Signals: harness.AllSignals}, true)
}

// Unnative undoes Native, restoring the agent's own exporter settings from its journal,
// and names any it did not restore because they changed since. Settings that export with
// another token than this setup's belong to whoever set them up since, and stay: two setups
// write some of the same values, so the journal cannot tell them apart.
func Unnative(h harness.Harness, token string) (agents.RelayResult, error) {
	if st, err := h.Status(); err == nil && st.Connected && token != "" {
		if owned, err := Holds(st.ConfigPath, token); err == nil && !owned {
			return agents.RelayResult{Notes: []string{"Left " + output.TildePath(st.ConfigPath) + " as it is: it exports to " + st.Endpoint + " with a token that is not this setup's. Undo that by hand if terma wrote it."}}, nil
		}
	}
	result, err := h.Disconnect()
	if err != nil || result.Removed+result.Restored+len(result.Skipped) == 0 {
		return agents.RelayResult{}, err
	}
	path, err := h.ConfigPath()
	if err != nil {
		return agents.RelayResult{}, err
	}
	var out agents.RelayResult
	if result.Removed+result.Restored > 0 {
		out.Paths = []string{path}
	}
	for _, key := range result.Skipped {
		out.Notes = append(out.Notes, fmt.Sprintf("Did not restore %s in %s: it was changed after setup. Check it holds what you want.",
			key, output.TildePath(path)))
	}
	return out, nil
}

// RemoveOwn deletes the file terma wrote as an agent's relay exporter, which
// holds the relay's token. One that does not is the developer's, or another setup's sharing
// this home, and stays with a note.
func RemoveOwn(path, token string) (agents.RelayResult, error) {
	owned, err := Holds(path, token)
	if errors.Is(err, fs.ErrNotExist) {
		return agents.RelayResult{}, nil
	}
	if err != nil {
		return agents.RelayResult{}, err
	}
	if !owned {
		return agents.RelayResult{Notes: []string{LeftAlone(path)}}, nil
	}
	if err := os.Remove(path); err != nil {
		return agents.RelayResult{}, err
	}
	return agents.RelayResult{Paths: []string{path}}, nil
}

// LeftAlone is the note for a file that cannot be told to be this setup's.
func LeftAlone(path string) string {
	return "Left " + output.TildePath(path) + " in place: it does not hold this setup's relay token. Delete it if terma wrote it."
}

// Holds reports whether the file at path holds token.
func Holds(path, token string) (bool, error) {
	data, err := os.ReadFile(path)
	return err == nil && token != "" && bytes.Contains(data, []byte(token)), err
}

// NativePointed reports whether h's exporter sends to the relay at addr.
func NativePointed(h harness.Harness, addr string) bool {
	st, err := h.Status()
	if err != nil || !st.Connected {
		return false
	}
	ep := strings.TrimRight(st.Endpoint, "/")
	return ep == "http://"+addr || strings.HasPrefix(ep, "http://"+addr+"/")
}

// Headers authenticate an extension's exports to the relay.
func Headers(cfg agents.RelayConfig) map[string]string {
	return map[string]string{"Authorization": "Bearer " + cfg.Token}
}

// Own is embedded by an agent whose relay exporter is terma's own extension, which no
// settings file can say is pointed at the relay.
type Own struct{}

// RelayPointed is unknown: the exporter is terma's own.
func (Own) RelayPointed(string) (bool, bool) { return false, false }
