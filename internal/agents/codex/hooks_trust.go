package codex

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strings"

	toml "github.com/pelletier/go-toml/v2"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/config"
	"github.com/miradorlabs/terma-cli/internal/flock"
	"github.com/miradorlabs/terma-cli/internal/harness"
)

const (
	codexHooksStateTable = "hooks"
	codexHooksStateKey   = "state"
	codexTrustedHashKey  = "trusted_hash"
	codexHookEnabledKey  = "enabled"
)

type hookTrust struct {
	ConfigPath    string
	Entries       int
	Trusted       int
	DisabledKeys  map[string]bool
	TrustedKeys   map[string]bool
	TrustedHashes map[string]string
}

func (t hookTrust) Reviewed() bool { return t.Entries > 0 }

func (c exporter) hookTrustFor(hooksPath string) (hookTrust, error) {
	path, err := c.ConfigPath()
	if err != nil {
		return hookTrust{}, err
	}
	trust := hookTrust{ConfigPath: path}
	f, err := loadTOML(path)
	if err != nil {
		return trust, err
	}
	hooks, _ := f.Doc[codexHooksStateTable].(map[string]any)
	state, _ := hooks[codexHooksStateKey].(map[string]any)
	if len(state) == 0 {
		return trust, nil
	}
	for key, raw := range state {
		name, ok := strings.CutPrefix(key, hooksPath+":")
		if !ok {
			continue
		}
		trust.Entries++
		entry, _ := raw.(map[string]any)
		if hash, ok := entry[codexTrustedHashKey].(string); ok && strings.TrimSpace(hash) != "" {
			trust.Trusted++
			if trust.TrustedKeys == nil {
				trust.TrustedKeys = map[string]bool{}
				trust.TrustedHashes = map[string]string{}
			}
			trust.TrustedKeys[name] = true
			trust.TrustedHashes[name] = hash
		}
		if enabled, ok := entry[codexHookEnabledKey].(bool); ok && !enabled {
			if trust.DisabledKeys == nil {
				trust.DisabledKeys = map[string]bool{}
			}
			trust.DisabledKeys[name] = true
		}
	}
	return trust, nil
}

func approvalPath(hooksPath string) (string, error) {
	if strings.TrimSpace(os.Getenv("CODEX_HOME")) == "" {
		return hooksPath, nil
	}
	home, file := filepath.Split(hooksPath)
	if onWindows {
		abs, err := filepath.Abs(home)
		if err != nil {
			return "", err
		}
		home = abs
	} else if !filepath.IsAbs(home) {
		wd, err := os.Getwd()
		if err != nil {
			return "", err
		}
		if wd, err = filepath.EvalSymlinks(wd); err != nil {
			return "", err
		}
		home = filepath.Join(wd, home)
	}
	home, err := filepath.EvalSymlinks(home)
	if runtime.GOOS == "darwin" {
		home = asOnDisk(home)
	}
	return filepath.Join(home, file), err
}

func asOnDisk(path string) string {
	parent, name := filepath.Dir(path), filepath.Base(path)
	if parent == path {
		return path
	}
	entries, _ := os.ReadDir(parent)
	if !slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == name }) {
		if i := slices.IndexFunc(entries, func(e os.DirEntry) bool { return strings.EqualFold(e.Name(), name) }); i >= 0 {
			name = entries[i].Name()
		}
	}
	return filepath.Join(asOnDisk(parent), name)
}

const codexTrustState = "codex-hook-trust.json"

type codexTrustRecord struct {
	Configs map[string]map[string]string `json:"configs,omitempty"`
}

type trustSync struct{ Approved, Withdrawn int }

func syncHookTrust(dir, configPath, hooksFile string, command func(event string) string, mode agents.HookTrustMode) (trustSync, error) {
	var done trustSync
	statePath := codexTrustStatePath(dir)
	entered := false
	err := flock.Locked(statePath, harness.RecordLockWait, func() error {
		entered = true
		paths, err := pathSpellings(hooksFile)
		if err != nil {
			return err
		}
		ours := func(key string) bool {
			return slices.ContainsFunc(paths, func(p string) bool { return strings.HasPrefix(key, p+":") })
		}
		rec, err := loadCodexTrustRecord(statePath)
		if err != nil {
			return fmt.Errorf("%w: %w", config.ErrStateWrite, err)
		}
		wrote := rec.Configs[configPath]
		if mode == agents.TrustRefresh && !slices.ContainsFunc(slices.Collect(maps.Keys(wrote)), ours) {
			return nil
		}
		if wrote == nil {
			wrote = map[string]string{}
		}
		want := map[string]string{}
		if mode != agents.TrustWithdraw {
			entries, err := ownEntries(hooksFile, command)
			if err != nil {
				return err
			}
			for _, path := range paths {
				for _, e := range entries {
					want[path+":"+e.Key()] = e.Hash
				}
			}
		}

		raw, err := os.ReadFile(configPath)
		if err != nil && !errors.Is(err, fs.ErrNotExist) {
			return fmt.Errorf("read %s: %w", configPath, err)
		}
		doc := map[string]any{}
		if err := toml.Unmarshal(raw, &doc); err != nil {
			return fmt.Errorf("parse %s: %w", configPath, err)
		}
		if doc == nil {
			doc = map[string]any{}
		}
		state, err := trustTable(doc, configPath)
		if err != nil {
			return err
		}

		var changed []string
		for key, hash := range want {
			record, _ := state[key].(map[string]any)
			if enabled, ok := record[codexHookEnabledKey].(bool); ok && !enabled {
				continue
			}
			if record[codexTrustedHashKey] == hash {
				continue
			}
			if record == nil {
				record = map[string]any{}
			}
			record[codexTrustedHashKey] = hash
			state[key] = record
			wrote[key] = hash
			changed = append(changed, key)
			done.Approved++
		}
		for key, hash := range wrote {
			if !ours(key) {
				continue
			}
			if _, keep := want[key]; keep {
				continue
			}
			delete(wrote, key)
			record, _ := state[key].(map[string]any)
			if record[codexTrustedHashKey] != hash {
				continue
			}
			delete(record, codexTrustedHashKey)
			if len(record) == 0 {
				delete(state, key)
			}
			changed = append(changed, key)
			done.Withdrawn++
		}
		if len(changed) > 0 {
			if err := writeTrustRecords(configPath, raw, doc, state, changed); err != nil {
				return err
			}
		}
		if len(wrote) == 0 {
			delete(rec.Configs, configPath)
		} else {
			if rec.Configs == nil {
				rec.Configs = map[string]map[string]string{}
			}
			rec.Configs[configPath] = wrote
		}
		if err := rec.save(statePath); err != nil {
			return fmt.Errorf("%w: %w", config.ErrStateWrite, err)
		}
		return nil
	})
	if err != nil && !entered {
		err = fmt.Errorf("%w: %w", config.ErrStateWrite, err)
	}
	if paths, perr := pathSpellings(hooksFile); perr == nil {
		done.Approved /= len(paths)
		done.Withdrawn /= len(paths)
	}
	return done, err
}

func pathSpellings(path string) ([]string, error) {
	abs, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	paths := []string{abs}
	if dir, err := filepath.EvalSymlinks(filepath.Dir(abs)); err == nil {
		if resolved := filepath.Join(dir, filepath.Base(abs)); resolved != abs {
			paths = append(paths, resolved)
		}
	}
	return paths, nil
}

func trustTable(doc map[string]any, configPath string) (map[string]any, error) {
	hooks, ok := doc[codexHooksStateTable].(map[string]any)
	if _, present := doc[codexHooksStateTable]; present && !ok {
		return nil, fmt.Errorf("%s: %q is not a table", configPath, codexHooksStateTable)
	}
	if hooks == nil {
		hooks = map[string]any{}
		doc[codexHooksStateTable] = hooks
	}
	state, ok := hooks[codexHooksStateKey].(map[string]any)
	if _, present := hooks[codexHooksStateKey]; present && !ok {
		return nil, fmt.Errorf("%s: %s.%s is not a table", configPath, codexHooksStateTable, codexHooksStateKey)
	}
	if state == nil {
		state = map[string]any{}
		hooks[codexHooksStateKey] = state
	}
	return state, nil
}

func writeTrustRecords(configPath string, raw []byte, doc, state map[string]any, keys []string) error {
	slices.Sort(keys)
	out, err := spliceTrustTables(raw, state, keys)
	if err != nil {
		return fmt.Errorf("rewrite %s: %w", configPath, err)
	}
	got := map[string]any{}
	if err := toml.Unmarshal(out, &got); err != nil {
		return fmt.Errorf("rewrite %s: the result does not parse (%w); nothing was written", configPath, err)
	}
	prune(doc)
	prune(got)
	want, err := renderTOMLValue(doc)
	if err != nil {
		return err
	}
	have, err := renderTOMLValue(got)
	if err != nil {
		return err
	}
	if want != have {
		return fmt.Errorf("rewrite %s: the result would change more than Terma's hook approvals; nothing was written", configPath)
	}
	return writeCodexConfig(configPath, out)
}

func prune(doc map[string]any) {
	hooks, _ := doc[codexHooksStateTable].(map[string]any)
	if hooks == nil {
		return
	}
	if state, ok := hooks[codexHooksStateKey].(map[string]any); ok && len(state) == 0 {
		delete(hooks, codexHooksStateKey)
	}
	if len(hooks) == 0 {
		delete(doc, codexHooksStateTable)
	}
}

func spliceTrustTables(raw []byte, state map[string]any, keys []string) ([]byte, error) {
	text := string(raw)
	eol := "\n"
	if strings.Contains(text, "\r\n") {
		eol = "\r\n"
	}
	header := func(key string) string {
		return "[" + codexHooksStateTable + "." + codexHooksStateKey + "." + quoteTOMLString(key) + "]"
	}
	drop := map[string]bool{}
	for _, k := range keys {
		drop[header(k)] = true
	}
	var lines []string
	if text != "" {
		lines = strings.Split(strings.TrimSuffix(text, "\n"), "\n")
	}
	clean := func(line string) string { return strings.TrimRight(line, "\r") }
	var out []string
	for i := 0; i < len(lines); {
		if !drop[strings.TrimSpace(clean(lines[i]))] {
			out = append(out, clean(lines[i]))
			i++
			continue
		}
		for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
			out = out[:len(out)-1]
		}
		for i++; i < len(lines) && !anyHeaderRE.MatchString(clean(lines[i])); i++ {
		}
		if i < len(lines) && len(out) > 0 {
			out = append(out, "")
		}
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	for _, k := range keys {
		record, ok := state[k].(map[string]any)
		if !ok {
			continue
		}
		fields := make([]string, 0, len(record))
		for f := range record {
			fields = append(fields, f)
		}
		slices.Sort(fields)
		if len(out) > 0 {
			out = append(out, "")
		}
		out = append(out, header(k))
		for _, f := range fields {
			v, err := renderTOMLValue(record[f])
			if err != nil {
				return nil, fmt.Errorf("%s.%s: %w", k, f, err)
			}
			out = append(out, quoteTOMLKey(f)+" = "+v)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	return []byte(strings.Join(out, eol) + eol), nil
}

func codexTrustStatePath(dir string) string {
	return filepath.Join(dir, config.SetupDir, codexTrustState)
}

func loadCodexTrustRecord(path string) (*codexTrustRecord, error) {
	rec := &codexTrustRecord{}
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return rec, nil
	}
	if err != nil {
		return nil, err
	}
	if err := json.Unmarshal(b, rec); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	return rec, nil
}

func (rec *codexTrustRecord) save(path string) error {
	if len(rec.Configs) == 0 {
		if err := os.Remove(path); err != nil && !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return config.WriteJSON(path, rec, harness.SettingsMode)
}
