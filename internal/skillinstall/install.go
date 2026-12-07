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

type InstalledResult struct {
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
	Installed      []InstalledResult `json:"installed"`
}

type Installer struct {
	Client         *http.Client
	ArchiveBaseURL string
	Now            func() time.Time
}

func (i *Installer) Install(ctx context.Context, req Request) (Response, error) {
	src, err := ParseSource(req.Source, req.Skill)
	if err != nil {
		return Response{}, err
	}
	targets, err := validateTargets(req.Targets, src.Skill, req.Force)
	if err != nil {
		return Response{}, err
	}

	bundle, err := downloadSkillBundle(ctx, i.Client, i.ArchiveBaseURL, src)
	if err != nil {
		return Response{}, err
	}

	nowFn := i.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	versionID := strings.TrimSpace(req.VersionID)
	meta := agents.ManagedSkillMetadata{
		SchemaVersion:  agents.ManagedSkillMetadataVersion,
		SourceURL:      src.CanonicalURL,
		SkillName:      src.Skill,
		SkillVersionID: versionID,
		InstalledAt:    nowFn().UTC().Format(time.RFC3339),
	}
	metaBytes, err := json.MarshalIndent(meta, "", "  ")
	if err != nil {
		return Response{}, fmt.Errorf("encode managed skill metadata: %w", err)
	}
	metaBytes = append(metaBytes, '\n')

	installed := make([]InstalledResult, 0, len(targets))
	for _, target := range targets {
		dest := filepath.Join(target.SkillsDir, src.Skill)
		if err := installToTarget(target.SkillsDir, dest, bundle, metaBytes, req.Force); err != nil {
			return Response{}, fmt.Errorf("install skill for %s: %w", target.Agent, err)
		}
		installed = append(installed, InstalledResult{
			Agent:          target.Agent,
			Path:           output.TildePath(dest),
			Managed:        true,
			SkillVersionID: versionID,
		})
	}

	return Response{
		SchemaVersion:  InstallSchemaVersion,
		Skill:          src.Skill,
		SourceURL:      src.CanonicalURL,
		SkillVersionID: versionID,
		Installed:      installed,
	}, nil
}

func validateTargets(raw []Target, skillName string, force bool) ([]Target, error) {
	if len(raw) == 0 {
		return nil, errors.New("at least one target agent is required")
	}
	seen := map[string]struct{}{}
	targets := make([]Target, 0, len(raw))
	for _, t := range raw {
		name := strings.TrimSpace(t.Agent)
		if name == "" {
			return nil, errors.New("target agent name must not be empty")
		}
		if _, dup := seen[name]; dup {
			continue
		}
		seen[name] = struct{}{}
		if !t.Writable {
			reason := strings.TrimSpace(t.ReadOnlyReason)
			if reason == "" {
				reason = "skills directory is read-only"
			}
			return nil, fmt.Errorf("%s cannot install skills: %s", name, reason)
		}
		if strings.TrimSpace(t.SkillsDir) == "" {
			return nil, fmt.Errorf("%s has no writable skills directory", name)
		}
		if err := preflightDestination(filepath.Join(t.SkillsDir, skillName), force); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
		t.Agent = name
		targets = append(targets, t)
	}
	slices.SortFunc(targets, func(a, b Target) int {
		return cmp.Compare(a.Agent, b.Agent)
	})
	return targets, nil
}

func preflightDestination(dest string, force bool) error {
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
	if force || isManagedSkillDir(dest) {
		return nil
	}
	return fmt.Errorf("%s already exists and is not managed by terma (pass --force to replace)", output.TildePath(dest))
}

func isManagedSkillDir(dir string) bool {
	metaPath := filepath.Join(dir, agents.ManagedSkillMetadataFile)
	info, err := os.Lstat(metaPath)
	if err != nil || !info.Mode().IsRegular() {
		return false
	}
	data, err := os.ReadFile(metaPath)
	if err != nil {
		return false
	}
	var meta agents.ManagedSkillMetadata
	if err := json.Unmarshal(data, &meta); err != nil {
		return false
	}
	return meta.SchemaVersion == agents.ManagedSkillMetadataVersion
}

func installToTarget(skillsDir, dest string, bundle *Bundle, metaBytes []byte, force bool) error {
	if err := os.MkdirAll(skillsDir, 0o755); err != nil {
		return fmt.Errorf("create skills directory: %w", err)
	}
	if err := preflightDestination(dest, force); err != nil {
		return err
	}

	staging, err := os.MkdirTemp(skillsDir, ".terma-skill-install-*")
	if err != nil {
		return fmt.Errorf("create staging directory: %w", err)
	}
	cleanupStaging := true
	defer func() {
		if cleanupStaging {
			_ = os.RemoveAll(staging)
		}
	}()

	for _, f := range bundle.Files {
		relOS := filepath.FromSlash(f.RelPath)
		targetPath := filepath.Join(staging, relOS)
		if !isWithinDir(staging, targetPath) {
			return fmt.Errorf("refusing unsafe file path %q", f.RelPath)
		}
		if err := os.MkdirAll(filepath.Dir(targetPath), 0o755); err != nil {
			return fmt.Errorf("create directory for %q: %w", f.RelPath, err)
		}
		if err := os.WriteFile(targetPath, f.Data, f.Mode); err != nil {
			return fmt.Errorf("write %q: %w", f.RelPath, err)
		}
	}
	metaPath := filepath.Join(staging, agents.ManagedSkillMetadataFile)
	if err := os.WriteFile(metaPath, metaBytes, 0o644); err != nil {
		return fmt.Errorf("write managed metadata: %w", err)
	}

	_, statErr := os.Lstat(dest)
	if errors.Is(statErr, os.ErrNotExist) {
		if err := os.Rename(staging, dest); err != nil {
			return fmt.Errorf("activate skill directory: %w", err)
		}
		cleanupStaging = false
		return nil
	}
	if statErr != nil {
		return fmt.Errorf("inspect destination: %w", statErr)
	}

	backupPath, err := reserveBackupPath(skillsDir)
	if err != nil {
		return fmt.Errorf("prepare replacement backup: %w", err)
	}
	if err := os.Rename(dest, backupPath); err != nil {
		return fmt.Errorf("move existing skill aside: %w", err)
	}
	if err := os.Rename(staging, dest); err != nil {
		_ = os.Rename(backupPath, dest)
		return fmt.Errorf("activate replacement skill: %w", err)
	}
	cleanupStaging = false
	_ = os.RemoveAll(backupPath)
	return nil
}

func reserveBackupPath(skillsDir string) (string, error) {
	dir, err := os.MkdirTemp(skillsDir, ".terma-skill-backup-*")
	if err != nil {
		return "", err
	}
	if err := os.Remove(dir); err != nil {
		return "", err
	}
	return dir, nil
}

func isWithinDir(root, target string) bool {
	rel, err := filepath.Rel(root, target)
	if err != nil {
		return false
	}
	return rel != "." && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}
