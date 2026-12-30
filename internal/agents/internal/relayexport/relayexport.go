// Package relayexport is what the agents' relay exporters share.
package relayexport

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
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
	if result.Removed+result.Restored+len(result.Skipped)+len(result.Withheld) == 0 {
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
	for _, key := range result.Withheld {
		out.Notes = append(out.Notes, fmt.Sprintf("Did not put the earlier %s back in %s: the file has an endpoint setup did not write, which would get it. Setup's record in terma's config folder still has it.",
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

// RemoveOwn deletes the file terma wrote as an agent's relay exporter, which holds the relay's
// token. One that does not is the developer's, or another setup's sharing this home, and stays
// with a note, as does one that was changed since.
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
	if note, err := LeaveChanged(path, "delete it"); note != "" || err != nil {
		return agents.RelayResult{Notes: []string{note}}, err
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

// LinkedFolder is the first of folders that is a link in the place of one terma made. No name
// proves whose a file behind it is.
func LinkedFolder(folders ...string) (string, bool) {
	for _, folder := range folders {
		if info, err := os.Lstat(folder); err == nil && info.Mode()&os.ModeSymlink != 0 {
			return folder, true
		}
	}
	return "", false
}

// LeaveLinked is the note for the files behind the link at folder.
func LeaveLinked(folder string) string {
	return "Left the files in " + output.TildePath(folder) + ": it is a link, so they can be another's. Delete them if terma wrote them."
}

// RemoveGenerated deletes the files below dir, a folder terma made in one it made too, that own
// recognises by what they hold, then the folders that are empty. files are their paths,
// slash-separated. What stays has a note.
func RemoveGenerated(dir string, own func(file string, data []byte) bool, files ...string) (agents.RelayResult, error) {
	folders := []string{filepath.Dir(dir), dir}
	for _, file := range files {
		if sub := filepath.Join(dir, filepath.Dir(filepath.FromSlash(file))); !slices.Contains(folders, sub) {
			folders = append(folders, sub)
		}
	}
	if link, linked := LinkedFolder(folders...); linked {
		return agents.RelayResult{Notes: []string{LeaveLinked(link)}}, nil
	}
	result := agents.RelayResult{Paths: []string{dir}}
	for _, file := range files {
		path := filepath.Join(dir, filepath.FromSlash(file))
		data, err := os.ReadFile(path)
		if errors.Is(err, fs.ErrNotExist) {
			continue
		}
		if err != nil {
			return agents.RelayResult{}, err
		}
		if !own(file, data) {
			result.Notes = append(result.Notes, "Left "+output.TildePath(path)+" as it is: it was changed after setup. Delete it if you do not need it.")
			continue
		}
		if err := os.Remove(path); err != nil {
			return agents.RelayResult{}, err
		}
	}
	for _, folder := range slices.Backward(folders[1:]) {
		_ = os.Remove(folder) // stays when it holds anything else
	}
	return result, nil
}

// Holds reports whether the file at path holds token (HoldsToken).
func Holds(path, token string) (bool, error) {
	data, err := os.ReadFile(path)
	return err == nil && HoldsToken(data, token), err
}

// Files sorts the files at paths that authenticate to a terma relay: ours with token, others
// with another setup's.
func Files(token string, paths ...string) (ours, others []string) {
	for _, path := range paths {
		data, err := os.ReadFile(path)
		switch {
		case err != nil || slices.Contains(ours, path) || slices.Contains(others, path):
		case HoldsToken(data, token):
			ours = append(ours, path)
		case Relayed(data):
			others = append(others, path)
		}
	}
	return ours, others
}

// NativeFiles is Files for h's settings, where it finds them now and where its journals under
// terma's config directory dir say setup wrote them.
func NativeFiles(h harness.Harness, dir, token string) (ours, others []string) {
	paths := harness.JournaledPaths(dir, h.Name())
	if path, err := h.ConfigPath(); err == nil {
		paths = append(paths, path)
	}
	return Files(token, paths...)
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
