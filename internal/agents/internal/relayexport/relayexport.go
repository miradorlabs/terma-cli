// Package relayexport is what the agents' relay exporters share.
package relayexport

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

// Native points an agent's own OTLP exporter at the relay with all content; the relay
// withholds it per the team's policy.
func Native(h harness.Harness, cfg agents.RelayConfig) (agents.RelayResult, error) {
	return agents.RelayResult{}, h.Connect(harness.Exporter{Endpoint: cfg.Endpoint, APIKey: cfg.Token, Signals: harness.AllSignals}, true)
}

// Unnative undoes Native, restoring the agent's own exporter settings from its journal, and
// names any it did not restore because they changed since. Settings that are another terma
// setup's, or this one's with its token damaged, stay: setups write some of the same values, so
// the journal cannot tell them apart. byHand says how to undo what stays.
func Unnative(h harness.Harness, token, byHand string) (agents.RelayResult, error) {
	path, err := h.ConfigPath()
	if err != nil {
		return agents.RelayResult{}, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return agents.RelayResult{}, nil
	}
	if err != nil {
		return agents.RelayResult{}, err
	}
	owned := HoldsToken(data, token)
	if !owned && Relayed(data) {
		return Leave(path, byHand), nil
	}
	result, err := h.Disconnect()
	if err != nil {
		return agents.RelayResult{}, err
	}
	var out agents.RelayResult
	if result.Removed+result.Restored+len(result.Skipped) == 0 {
		if owned {
			out.Notes = []string{Unrecorded(path, byHand)}
		}
		return out, nil
	}
	if result.Removed+result.Restored > 0 {
		out.Paths = []string{path}
	}
	for _, key := range result.Skipped {
		out.Notes = append(out.Notes, fmt.Sprintf("Did not restore %s in %s: it was changed after setup. Check it holds what you want.",
			key, output.TildePath(path)))
	}
	return out, nil
}

// relayAuth is how terma's exporters authenticate to a relay: a token setup generates, in a
// header or leading the endpoint's path, or the command 0.4 has Claude Code run for one.
var relayAuth = regexp.MustCompile(`(?:Bearer |://[^/\s"']+/)[0-9a-f]{48}\b| relay auth-header `)

// Relayed reports whether data authenticates to a terma relay, this setup's or another's; a
// collector of the developer's own on this machine is not one.
func Relayed(data []byte) bool { return relayAuth.Match(data) }

// Unrecorded is the note for settings that are this setup's while what they were before it is
// not known any more.
func Unrecorded(path, byHand string) string {
	return "Left " + output.TildePath(path) + " as it is: it still sends to this setup's relay, which is gone, and the record of what was there before setup is lost. To undo it, " + byHand + "."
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
		return Leave(path, "delete it"), nil
	}
	if err := os.Remove(path); err != nil {
		return agents.RelayResult{}, err
	}
	return agents.RelayResult{Paths: []string{path}}, nil
}

// Leave is the result for a file that cannot be told to be this setup's. byHand undoes what
// terma wrote there. The note quotes nothing from the file, whose endpoint can hold a token.
func Leave(path, byHand string) agents.RelayResult {
	return agents.RelayResult{Left: true, Notes: []string{"Left " + output.TildePath(path) +
		" as it is: it does not hold this setup's relay token. If terma wrote it, " + byHand + "."}}
}

// Holds reports whether the file at path holds token (HoldsToken).
func Holds(path, token string) (bool, error) {
	data, err := os.ReadFile(path)
	return err == nil && HoldsToken(data, token), err
}

// HoldsToken is the one proof that what terma wrote is this setup's: data holds token, whole,
// and it is one setup generates.
func HoldsToken(data []byte, token string) bool {
	return config.ValidRelayToken(token) && slices.Contains(tokens.FindAllString(string(data), -1), token)
}

// tokens finds whole runs of what a token is made of.
var tokens = regexp.MustCompile(`[0-9A-Za-z]+`)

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
