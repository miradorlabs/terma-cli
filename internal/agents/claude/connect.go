package claude

import (
	"errors"
	"fmt"
	"maps"
	"slices"

	"github.com/miradorlabs/terma-cli/internal/harness"
	"github.com/miradorlabs/terma-cli/internal/hooks/hookmgr"
)

func (c exporter) Connect(e harness.Exporter, clearConflicts bool) error {
	if e.HelperPath != "" && c.helperCommand != "" {
		return errors.New("an OTLP headers helper file and command are both set")
	}
	env := c.render(e)
	settings := map[string]string{}
	if e.HelperPath != "" {
		settings[claudeOtelHeadersHelper] = e.HelperPath
	}
	if c.helperCommand != "" {
		settings[claudeOtelHeadersHelper] = c.helperCommand
	}

	path, err := c.ConfigPath()
	if err != nil {
		return err
	}
	s, err := loadSettings(path)
	if err != nil {
		return err
	}
	previousJournal, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil {
		return err
	}
	beforeEnv := maps.Clone(s.env)
	beforeHelper := stringSetting(s.root, claudeOtelHeadersHelper)

	cleared := map[string]string{}
	clearedSettings := map[string]string{}
	if clearConflicts {
		for _, conflict := range claudeConflicts(c.dir, c.targetGOOS(), s.env, s.root, e, c.layer()) {
			if !conflict.Clearable {
				continue
			}
			if conflict.Key == harness.EnvOTLPEndpoint {
				continue
			}
			if conflict.Key == claudeOtelHeadersHelper {
				delete(s.root, claudeOtelHeadersHelper)
				clearedSettings[claudeOtelHeadersHelper] = conflict.Value
				continue
			}
			if value, ok := s.env[conflict.Key]; ok {
				cleared[conflict.Key] = value
			}
			delete(s.env, conflict.Key)
			if conflict.Key == claudeBetaTracingEndpoint {
				if value, ok := s.env[claudeBetaTracingDetailed]; ok {
					cleared[claudeBetaTracingDetailed] = value
				}
				delete(s.env, claudeBetaTracingDetailed)
			}
		}
	}

	for _, key := range c.managedKeys() {
		if _, rendered := env[key]; rendered {
			continue
		}
		value, present := s.env[key]
		if !present {
			continue
		}
		restore := value
		if previousJournal != nil {
			if installed, ok := previousJournal.Installed[key]; ok && installed == value {
				restore = ""
				if prior := previousJournal.Previous[key]; prior != nil {
					restore = *prior
				}
			}
		}
		if key == harness.EnvOTLPHeaders && c.helperCommand != "" && restore == "Authorization=Bearer "+e.APIKey {
			restore = ""
		}
		if restore != "" {
			cleared[key] = restore
		}
		delete(s.env, key)
	}

	j := harness.NewJournal(c.Name(), path, s.env, env, cleared, clearedSettings, previousJournal)
	j.ProjectID = e.ProjectID
	for _, key := range c.managedKeys() {
		if _, rendered := env[key]; !rendered {
			delete(j.Installed, key)
			delete(j.Previous, key)
		}
	}
	for key, value := range settings {
		j.InstalledSettings[key] = value
		current := stringSetting(s.root, key)
		if previousJournal != nil {
			if priorInstalled, owned := previousJournal.InstalledSettings[key]; owned && (current == priorInstalled || (key == claudeOtelHeadersHelper && sameRelayHelper(priorInstalled, current))) {
				j.PreviousSettings[key] = harness.CloneString(previousJournal.PreviousSettings[key])
				continue
			}
		}
		if current != "" && !isOwnRelayHelperSyntax(current) && !harness.IsOwnHelper(c.dir, current) {
			current := current
			j.PreviousSettings[key] = &current
		} else {
			j.PreviousSettings[key] = nil
		}
	}

	s.merge(env)
	for key, value := range settings {
		encoded, err := hookmgr.MarshalJSON(value, "", "")
		if err != nil {
			return err
		}
		s.root[key] = encoded
	}
	_, inlineKey := env[harness.EnvOTLPHeaders]
	afterHelper := stringSetting(s.root, claudeOtelHeadersHelper)
	helperMatches := afterHelper == beforeHelper || (c.helperCommand != "" && sameRelayHelper(beforeHelper, afterHelper))
	unchanged := s.existed && maps.Equal(s.env, beforeEnv) && (!inlineKey || s.mode&0o077 == 0) && helperMatches
	if _, ok := settings[claudeOtelHeadersHelper]; ok && unchanged {
		j.InstalledSettings[claudeOtelHeadersHelper] = beforeHelper
	}

	if e.HelperPath != "" {
		if err := harness.WriteHelper(e.HelperPath, e.APIKey); err != nil {
			return err
		}
	}

	if err := j.Save(c.dir); err != nil {
		return err
	}
	defer harness.PruneJournals(c.dir)
	if unchanged {
		return nil
	}
	if err := s.save(inlineKey); err != nil {
		var rollbackErr error
		if previousJournal != nil {
			rollbackErr = previousJournal.Save(c.dir)
		} else {
			rollbackErr = harness.DeleteJournal(c.dir, c.Name(), path)
		}
		if rollbackErr != nil {
			return fmt.Errorf("write settings: %w (also failed to restore telemetry journal: %w)", err, rollbackErr)
		}
		return err
	}
	return nil
}

func (c exporter) Disconnect() (harness.DisconnectResult, error) {
	path, err := c.ConfigPath()
	if err != nil {
		return harness.DisconnectResult{}, err
	}
	j, err := harness.LoadJournal(c.dir, c.Name(), path)
	if err != nil {
		return harness.DisconnectResult{}, err
	}
	if j == nil && c.root == "" {
		return harness.DisconnectResult{}, nil
	}
	s, err := loadSettings(path)
	if err != nil {
		return harness.DisconnectResult{}, err
	}

	var result harness.DisconnectResult
	var remaining *harness.Journal
	switch {
	case j != nil:
		result, remaining = j.Apply(s.env)
		for key, installed := range j.InstalledSettings {
			current := stringSetting(s.root, key)
			if current != installed {
				if current != "" {
					result.Skipped = append(result.Skipped, key)
					remaining.InstalledSettings[key] = installed
					remaining.PreviousSettings[key] = harness.CloneString(j.PreviousSettings[key])
				}
				continue
			}
			if key == claudeOtelHeadersHelper && harness.IsOwnHelper(c.dir, installed) {
				if err := harness.DeleteHelper(installed); err != nil {
					return result, err
				}
			}
			if prior := j.PreviousSettings[key]; prior != nil && (key != claudeOtelHeadersHelper || !isOwnRelayHelperSyntax(*prior)) {
				encoded, err := hookmgr.MarshalJSON(*prior, "", "")
				if err != nil {
					return result, err
				}
				s.root[key] = encoded
				result.Restored++
			} else {
				delete(s.root, key)
				result.Removed++
			}
		}
		for key, value := range j.ClearedSettings {
			if key == claudeOtelHeadersHelper && isOwnRelayHelperSyntax(value) {
				continue
			}
			if _, taken := s.root[key]; taken {
				result.Skipped = append(result.Skipped, key)
				remaining.ClearedSettings[key] = value
				continue
			}
			encoded, err := hookmgr.MarshalJSON(value, "", "")
			if err != nil {
				return result, err
			}
			s.root[key] = encoded
			result.Restored++
		}
	case c.root != "":
		var rendered []string
		for _, key := range c.managedKeys() {
			if value, ok := s.env[key]; ok && renderedByTerma(key, value) {
				rendered = append(rendered, key)
			}
		}
		result.Removed = s.remove(rendered)
		result.Unjournaled = result.Removed > 0
	}

	slices.Sort(result.Skipped)
	result.Skipped = slices.Compact(result.Skipped)
	defer harness.PruneJournals(c.dir)
	if result.Removed > 0 || result.Restored > 0 {
		if err := s.save(false); err != nil {
			return result, err
		}
	}

	if j == nil {
		return result, nil
	}
	if remaining != nil && !remaining.Empty() {
		return result, remaining.Save(c.dir)
	}
	return result, harness.DeleteJournal(c.dir, c.Name(), path)
}
