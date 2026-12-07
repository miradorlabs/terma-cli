package skillinstall

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
	"github.com/miradorlabs/terma-cli/internal/ui/output"
)

const InstallSchemaVersion = 1

type Target struct {
	Agent          string
	SkillsDir      string
	Writable       bool
	ReadOnlyReason string
}

type Request struct {
	Source    string
	Skill     string
	VersionID string
	Force     bool
	Targets   []Target
}

type InstalledTarget struct {
	Agent          string `json:"agent"`
	Path           string `json:"path"`
	Managed        bool   `json:"managed"`
	SkillVersionID string `json:"skill_version_id"`
}

type Response struct {
	SchemaVersion  int               `json:"schema_version"`
	Skill          string            `json:"skill"`
	SourceURL      string            `json:"source_url"`
	SkillVersionID string            `json:"skill_version_id"`
	Installed      []InstalledTarget `json:"installed"`
}

type Installer struct {
	Fetcher        BundleFetcher
	Client         *http.Client
	ArchiveBaseURL string
	Now            func() time.Time
}

type stagedTarget struct {
	target     Target
	dest       string
	stagingDir string
}

type activatedTarget struct {
	dest      string
	backupDir string
	hadBackup bool
}

func (inst *Installer) Install(ctx context.Context, req Request) (Response, error) {
	src, err := ParseSource(req.Source, req.Skill)
	if err != nil {
		return Response{}, err
	}
	versionID, err := ValidateVersionID(req.VersionID)
	if err != nil {
		return Response{}, err
	}
	targets, err := validateTargets(req.Targets, src.Skill, src.CanonicalURL, req.Force)
	if err != nil {
		return Response{}, err
	}

	bundle, err := inst.bundleFetcher().Fetch(ctx, src)
	if err != nil {
		return Response{}, err
	}

	nowFn := inst.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	meta := agents.ManagedSkillMetadata{
		SchemaVersion:  agents.ManagedSkillMetadataVersion,
		SourceURL:      src.CanonicalURL,
		SkillName:      src.Skill,
		SkillVersionID: versionID,
		InstalledAt:    nowFn().UTC().Format(time.RFC3339),
		CommitSHA:      bundle.CommitSHA,
		ContentSHA256:  bundle.ContentSHA256,
	}

	staged, err := stageAllTargets(targets, src.Skill, bundle, meta)
	if err != nil {
		return Response{}, err
	}

	installed, err := activateAllTargets(staged, src.Skill, src.CanonicalURL, versionID, req.Force)
	if err != nil {
		return Response{}, err
	}

	slices.SortFunc(installed, func(a, b InstalledTarget) int {
		return cmp.Compare(a.Agent, b.Agent)
	})

	return Response{
		SchemaVersion:  InstallSchemaVersion,
		Skill:          src.Skill,
		SourceURL:      src.CanonicalURL,
		SkillVersionID: versionID,
		Installed:      installed,
	}, nil
}

func (inst *Installer) bundleFetcher() BundleFetcher {
	if inst.Fetcher != nil {
		return inst.Fetcher
	}
	return &GitHubBundleFetcher{
		Client:         inst.Client,
		ArchiveBaseURL: inst.ArchiveBaseURL,
	}
}

func validateTargets(raw []Target, skillName, expectedSourceURL string, force bool) ([]Target, error) {
	if len(raw) == 0 {
		return nil, errors.New("at least one target agent is required")
	}
	seenAgent := make(map[string]struct{}, len(raw))
	seenDir := make(map[string]string, len(raw))
	out := make([]Target, 0, len(raw))

	for _, t := range raw {
		agent := strings.TrimSpace(t.Agent)
		if agent == "" {
			return nil, errors.New("target agent name is required")
		}
		if _, dup := seenAgent[agent]; dup {
			continue
		}
		seenAgent[agent] = struct{}{}

		if !t.Writable {
			reason := strings.TrimSpace(t.ReadOnlyReason)
			if reason == "" {
				reason = fmt.Sprintf("%s skills directory is read-only", agent)
			}
			return nil, fmt.Errorf("cannot install skill for %s: %s", agent, reason)
		}
		skillsDir := strings.TrimSpace(t.SkillsDir)
		if skillsDir == "" {
			return nil, fmt.Errorf("cannot install skill for %s: skills directory is unavailable", agent)
		}
		if !filepath.IsAbs(skillsDir) {
			return nil, fmt.Errorf("cannot install skill for %s: skills directory %q must be an absolute path", agent, skillsDir)
		}
		cleanDir := filepath.Clean(skillsDir)
		dirKey := canonicalDirKey(cleanDir)
		if prevAgent, dupDir := seenDir[dirKey]; dupDir {
			return nil, fmt.Errorf("agents %s and %s resolve to the same skills directory %q", prevAgent, agent, cleanDir)
		}
		seenDir[dirKey] = agent

		dest := filepath.Join(cleanDir, skillName)
		if err := preflightDestination(dest, skillName, expectedSourceURL, force); err != nil {
			return nil, fmt.Errorf("cannot install skill for %s: %w", agent, err)
		}
		t.Agent = agent
		t.SkillsDir = cleanDir
		out = append(out, t)
	}
	return out, nil
}

func canonicalDirKey(cleanDir string) string {
	if resolved, err := filepath.EvalSymlinks(cleanDir); err == nil {
		return filepath.Clean(resolved)
	}
	var suffix []string
	cur := cleanDir
	for {
		parent := filepath.Dir(cur)
		if parent == cur {
			return cleanDir
		}
		suffix = append(suffix, filepath.Base(cur))
		if resolved, err := filepath.EvalSymlinks(parent); err == nil {
			parts := make([]string, 0, len(suffix)+1)
			parts = append(parts, filepath.Clean(resolved))
			for i := len(suffix) - 1; i >= 0; i-- {
				parts = append(parts, suffix[i])
			}
			return filepath.Clean(filepath.Join(parts...))
		}
		cur = parent
	}
}

func preflightDestination(dest, skillName, expectedSourceURL string, force bool) error {
	info, err := os.Lstat(dest)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("inspect %s: %w", output.TildePath(dest), err)
	}
	if info.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("%s is a symlink and will not be overwritten", output.TildePath(dest))
	}
	if !info.IsDir() {
		return fmt.Errorf("%s exists and is not a directory", output.TildePath(dest))
	}
	if force {
		return nil
	}
	meta, ok := agents.ReadManagedSkillMetadata(dest, skillName)
	if !ok {
		return fmt.Errorf("%s already exists and is not managed by terma (re-run with --force to replace)", output.TildePath(dest))
	}
	existingSrc := strings.TrimSpace(meta.SourceURL)
	if existingSrc != "" && expectedSourceURL != "" && !strings.EqualFold(existingSrc, strings.TrimSpace(expectedSourceURL)) {
		return fmt.Errorf("%s is managed by terma from %s (re-run with --force to replace with %s)", output.TildePath(dest), existingSrc, expectedSourceURL)
	}
	return nil
}

func stageAllTargets(targets []Target, skillName string, bundle *SkillBundle, meta agents.ManagedSkillMetadata) ([]stagedTarget, error) {
	staged := make([]stagedTarget, 0, len(targets))
	cleanup := func() {
		for _, s := range staged {
			_ = removeAllWritable(s.stagingDir)
		}
	}

	for _, t := range targets {
		if err := os.MkdirAll(t.SkillsDir, 0o755); err != nil {
			cleanup()
			return nil, fmt.Errorf("create skills directory %s: %w", output.TildePath(t.SkillsDir), err)
		}
		stagingDir, err := stageBundleDir(t.SkillsDir, bundle, meta)
		if err != nil {
			cleanup()
			return nil, fmt.Errorf("stage skill for %s: %w", t.Agent, err)
		}
		staged = append(staged, stagedTarget{
			target:     t,
			dest:       filepath.Join(t.SkillsDir, skillName),
			stagingDir: stagingDir,
		})
	}
	return staged, nil
}

func stageBundleDir(skillsDir string, bundle *SkillBundle, meta agents.ManagedSkillMetadata) (string, error) {
	staging, err := os.MkdirTemp(skillsDir, agents.ManagedSkillTempPrefix+"stage-*")
	if err != nil {
		return "", fmt.Errorf("create staging directory: %w", err)
	}
	ok := false
	defer func() {
		if !ok {
			_ = removeAllWritable(staging)
		}
	}()

	if err := os.Chmod(staging, 0o755); err != nil {
		return "", fmt.Errorf("set staging directory permissions: %w", err)
	}

	for _, f := range bundle.Files {
		dst := filepath.Join(staging, filepath.FromSlash(f.RelPath))
		if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
			return "", fmt.Errorf("create directory for %s: %w", f.RelPath, err)
		}
		if err := os.WriteFile(dst, f.Content, os.FileMode(f.Mode)); err != nil {
			return "", fmt.Errorf("write %s: %w", f.RelPath, err)
		}
	}

	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return "", fmt.Errorf("encode managed skill metadata: %w", err)
	}
	metaBytes = append(metaBytes, '\n')
	if err := os.WriteFile(filepath.Join(staging, agents.ManagedSkillMetadataFile), metaBytes, 0o644); err != nil {
		return "", fmt.Errorf("write %s: %w", agents.ManagedSkillMetadataFile, err)
	}

	ok = true
	return staging, nil
}

func activateAllTargets(staged []stagedTarget, skillName, expectedSourceURL, versionID string, force bool) ([]InstalledTarget, error) {
	activated := make([]activatedTarget, 0, len(staged))
	installed := make([]InstalledTarget, 0, len(staged))

	rollback := func(remaining []stagedTarget) []string {
		for _, r := range remaining {
			_ = removeAllWritable(r.stagingDir)
		}
		var stranded []string
		for i := len(activated) - 1; i >= 0; i-- {
			a := activated[i]
			_ = removeAllWritable(a.dest)
			if a.hadBackup {
				backupOld := filepath.Join(a.backupDir, "old")
				if os.Rename(backupOld, a.dest) == nil {
					_ = removeAllWritable(a.backupDir)
				} else {
					stranded = append(stranded, output.TildePath(backupOld))
				}
			}
		}
		return stranded
	}

	formatRollbackErr := func(base error, stranded []string) error {
		if len(stranded) == 0 {
			return base
		}
		return fmt.Errorf("%w (previous copy preserved at %s)", base, strings.Join(stranded, ", "))
	}

	for idx, s := range staged {
		if err := preflightDestination(s.dest, skillName, expectedSourceURL, force); err != nil {
			stranded := rollback(staged[idx:])
			return nil, formatRollbackErr(fmt.Errorf("cannot install skill for %s: %w", s.target.Agent, err), stranded)
		}

		var backupDir string
		hadBackup := false
		if _, statErr := os.Lstat(s.dest); statErr == nil {
			bdir, err := os.MkdirTemp(s.target.SkillsDir, agents.ManagedSkillTempPrefix+"backup-*")
			if err != nil {
				stranded := rollback(staged[idx:])
				return nil, formatRollbackErr(fmt.Errorf("create backup directory for %s: %w", s.target.Agent, err), stranded)
			}
			if err := os.Rename(s.dest, filepath.Join(bdir, "old")); err != nil {
				_ = removeAllWritable(bdir)
				stranded := rollback(staged[idx:])
				return nil, formatRollbackErr(fmt.Errorf("back up existing skill for %s: %w", s.target.Agent, err), stranded)
			}
			backupDir = bdir
			hadBackup = true
		} else if !errors.Is(statErr, os.ErrNotExist) {
			stranded := rollback(staged[idx:])
			return nil, formatRollbackErr(fmt.Errorf("inspect %s: %w", output.TildePath(s.dest), statErr), stranded)
		}

		if err := os.Rename(s.stagingDir, s.dest); err != nil {
			var stranded []string
			if hadBackup {
				backupOld := filepath.Join(backupDir, "old")
				if os.Rename(backupOld, s.dest) == nil {
					_ = removeAllWritable(backupDir)
				} else {
					stranded = append(stranded, output.TildePath(backupOld))
				}
			}
			stranded = append(stranded, rollback(staged[idx:])...)
			return nil, formatRollbackErr(fmt.Errorf("install skill into %s: %w", output.TildePath(s.dest), err), stranded)
		}

		activated = append(activated, activatedTarget{
			dest:      s.dest,
			backupDir: backupDir,
			hadBackup: hadBackup,
		})
		installed = append(installed, InstalledTarget{
			Agent:          s.target.Agent,
			Path:           output.TildePath(s.dest),
			Managed:        true,
			SkillVersionID: versionID,
		})
	}

	for _, a := range activated {
		if a.hadBackup {
			_ = removeAllWritable(a.backupDir)
		}
	}

	return installed, nil
}

func removeAllWritable(root string) error {
	err := os.RemoveAll(root)
	if err == nil {
		return nil
	}
	_ = filepath.WalkDir(root, func(p string, d os.DirEntry, walkErr error) error {
		if walkErr != nil {
			return nil
		}
		if d.IsDir() {
			_ = os.Chmod(p, 0o700)
		} else if d.Type().IsRegular() {
			_ = os.Chmod(p, 0o600)
		}
		return nil
	})
	return os.RemoveAll(root)
}
