package skillinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"
)

const (
	maxUncompressedScanBytes = 1024 * 1024 * 1024
	maxExtractedBytes        = 20 * 1024 * 1024
	maxSkillFileBytes        = 5 * 1024 * 1024
	maxSkillMetadataBytes    = 256 * 1024
	maxArchiveEntries        = 50_000
	maxSkillFiles            = 500
)

type SkillBundle struct {
	Files         []skillFile
	CommitSHA     string
	ContentSHA256 string
}

type skillFile struct {
	RelPath string
	Mode    int64
	Content []byte
}

func extractSkillBundle(payload []byte, src Source) (*SkillBundle, error) {
	return extractSkillBundleFromReadSeeker(bytes.NewReader(payload), src)
}

func extractSkillBundleFromReadSeeker(rs io.ReadSeeker, src Source) (*SkillBundle, error) {
	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind skill archive: %w", err)
	}
	candidates, oversized, topDir, paxCommitSHA, err := scanSkillCandidates(rs)
	if err != nil {
		return nil, err
	}

	skillDir, err := selectSkillDir(candidates, src)
	if err != nil {
		if matched := matchingOversizedSkillDir(oversized, src); matched != "" {
			return nil, fmt.Errorf("SKILL.md at %q exceeds maximum metadata size (%d bytes)", matched, maxSkillMetadataBytes)
		}
		return nil, err
	}

	if _, err := rs.Seek(0, io.SeekStart); err != nil {
		return nil, fmt.Errorf("rewind skill archive: %w", err)
	}
	files, err := extractSelectedSkillDir(rs, skillDir)
	if err != nil {
		return nil, err
	}
	if err := validateBundlePathTree(files); err != nil {
		return nil, err
	}

	slices.SortFunc(files, func(a, b skillFile) int {
		return strings.Compare(a.RelPath, b.RelPath)
	})

	commitSHA := paxCommitSHA
	if commitSHA == "" {
		commitSHA = extractCommitSHAFromTopDir(topDir, src.Repo)
	}

	return &SkillBundle{
		Files:         files,
		CommitSHA:     commitSHA,
		ContentSHA256: computeBundleDigest(files),
	}, nil
}

type oversizedSkill struct {
	rel             string
	frontmatterName string
}

func scanSkillCandidates(r io.Reader) ([]skillCandidate, []oversizedSkill, string, string, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, nil, "", "", fmt.Errorf("open gzip archive: %w", err)
	}
	defer func() { _ = gz.Close() }()

	limited := newLimitedStream(gz, maxUncompressedScanBytes)
	tr := tar.NewReader(limited)

	var candidates []skillCandidate
	var oversized []oversizedSkill
	var topDir string
	var commitSHA string
	seenDirs := map[string]struct{}{}
	entryCount := 0
	var scannedPayload int64

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, "", "", fmt.Errorf("read tar archive: %w", err)
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader {
			if commitSHA == "" {
				commitSHA = extractCommitSHAFromPAX(hdr.PAXRecords)
			}
			continue
		}
		if isTarMetadataHeader(hdr.Typeflag) {
			continue
		}
		entryCount++
		if entryCount > maxArchiveEntries {
			return nil, nil, "", "", fmt.Errorf("skill archive exceeds maximum entry count (%d)", maxArchiveEntries)
		}
		if hdr.Size < 0 || hdr.Size > maxUncompressedScanBytes {
			return nil, nil, "", "", errors.New("skill archive entry size exceeds maximum allowed scan limit")
		}
		scannedPayload += hdr.Size
		if scannedPayload > maxUncompressedScanBytes {
			return nil, nil, "", "", errors.New("skill archive uncompressed content exceeds maximum scan limit")
		}

		dirRoot, rel, err := validateArchiveEntryPath(hdr.Name)
		if err != nil {
			return nil, nil, "", "", err
		}
		if dirRoot != "" && topDir == "" {
			topDir = dirRoot
		}
		if rel == "" || isGitPath(rel) {
			continue
		}
		if hdr.Typeflag != tar.TypeReg {
			continue
		}
		if !strings.EqualFold(path.Base(rel), "SKILL.md") {
			continue
		}
		if hdr.Size > maxSkillMetadataBytes {
			prefix, err := io.ReadAll(io.LimitReader(tr, maxSkillMetadataBytes))
			if err != nil {
				return nil, nil, "", "", fmt.Errorf("read %q from archive: %w", rel, err)
			}
			oversized = append(oversized, oversizedSkill{
				rel:             rel,
				frontmatterName: parseFrontmatterName(prefix),
			})
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxSkillMetadataBytes+1))
		if err != nil {
			return nil, nil, "", "", fmt.Errorf("read %q from archive: %w", rel, err)
		}
		if int64(len(data)) > maxSkillMetadataBytes {
			oversized = append(oversized, oversizedSkill{
				rel:             rel,
				frontmatterName: parseFrontmatterName(data[:maxSkillMetadataBytes]),
			})
			continue
		}

		dir := path.Dir(rel)
		if dir == "." {
			dir = ""
		}
		if _, dup := seenDirs[dir]; dup {
			continue
		}
		seenDirs[dir] = struct{}{}
		candidates = append(candidates, skillCandidate{
			dir:             dir,
			frontmatterName: parseFrontmatterName(data),
		})
	}
	if limited.exceeded {
		return nil, nil, "", "", errors.New("skill archive uncompressed content exceeds maximum scan limit")
	}
	return candidates, oversized, topDir, commitSHA, nil
}

func matchingOversizedSkillDir(oversized []oversizedSkill, src Source) string {
	for _, o := range oversized {
		if o.frontmatterName != "" && strings.EqualFold(o.frontmatterName, src.Skill) {
			return o.rel
		}
		dir := path.Dir(o.rel)
		if dir == "." {
			if strings.EqualFold(src.Repo, src.Skill) {
				return o.rel
			}
			continue
		}
		if strings.EqualFold(dir, "skills/"+src.Skill) || strings.EqualFold(path.Base(dir), src.Skill) {
			return o.rel
		}
	}
	return ""
}

func extractSelectedSkillDir(r io.Reader, skillDir string) ([]skillFile, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("open gzip archive: %w", err)
	}
	defer func() { _ = gz.Close() }()

	limited := newLimitedStream(gz, maxUncompressedScanBytes)
	tr := tar.NewReader(limited)

	var files []skillFile
	var extractedBytes int64
	seenLower := map[string]struct{}{}
	hasSkillMD := false

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read tar archive: %w", err)
		}
		if isTarMetadataHeader(hdr.Typeflag) {
			continue
		}
		if hdr.Size < 0 || hdr.Size > maxUncompressedScanBytes {
			return nil, errors.New("skill archive entry size exceeds maximum allowed scan limit")
		}

		_, rel, err := validateArchiveEntryPath(hdr.Name)
		if err != nil {
			return nil, err
		}
		if rel == "" {
			continue
		}
		sub, inside := relativeToSkillDir(rel, skillDir)
		if !inside || sub == "" || isGitPath(sub) {
			continue
		}
		if err := validateSkillSubpath(sub, hdr.Name); err != nil {
			return nil, err
		}
		skipMeta, err := checkManagedMetadataPath(sub)
		if err != nil {
			return nil, err
		}
		if skipMeta {
			continue
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
			if hdr.Size > maxSkillFileBytes {
				return nil, fmt.Errorf("skill file %q exceeds maximum file size of %d bytes", sub, maxSkillFileBytes)
			}
			if len(files) >= maxSkillFiles {
				return nil, fmt.Errorf("skill contains more than %d files", maxSkillFiles)
			}
			lower := strings.ToLower(sub)
			if _, dup := seenLower[lower]; dup {
				return nil, fmt.Errorf("skill contains duplicate path %q", sub)
			}
			seenLower[lower] = struct{}{}

			data, err := io.ReadAll(io.LimitReader(tr, maxSkillFileBytes+1))
			if err != nil {
				return nil, fmt.Errorf("read %q from archive: %w", sub, err)
			}
			if int64(len(data)) > maxSkillFileBytes {
				return nil, fmt.Errorf("skill file %q exceeds maximum file size of %d bytes", sub, maxSkillFileBytes)
			}
			extractedBytes += int64(len(data))
			if extractedBytes > maxExtractedBytes {
				return nil, fmt.Errorf("skill content exceeds maximum extracted size of %d bytes", maxExtractedBytes)
			}

			mode := int64(0o644)
			if hdr.Mode&0o111 != 0 {
				mode = 0o755
			}
			if strings.EqualFold(sub, "SKILL.md") {
				hasSkillMD = true
			}
			files = append(files, skillFile{
				RelPath: sub,
				Mode:    mode,
				Content: data,
			})
		default:
			return nil, fmt.Errorf("skill contains unsupported archive entry %q (type %q)", sub, string(hdr.Typeflag))
		}
	}
	if limited.exceeded {
		return nil, errors.New("skill archive uncompressed content exceeds maximum scan limit")
	}
	if !hasSkillMD {
		return nil, errors.New("extracted skill directory does not contain SKILL.md")
	}
	return files, nil
}
