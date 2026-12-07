package skillinstall

import (
	"archive/tar"
	"bytes"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"
)

const (
	defaultArchiveBaseURL    = "https://codeload.github.com"
	maxArchiveBytes          = 50 * 1024 * 1024
	maxUncompressedScanBytes = 256 * 1024 * 1024
	maxExtractedBytes        = 20 * 1024 * 1024
	maxSkillFileBytes        = 5 * 1024 * 1024
	maxSkillMetadataBytes    = 256 * 1024
	maxArchiveEntries        = 20_000
	maxSkillFiles            = 500
	maxRedirects             = 5
	defaultHTTPTimeout       = 45 * time.Second
)

type BundleFetcher interface {
	Fetch(ctx context.Context, src Source) (*SkillBundle, error)
}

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

type GitHubBundleFetcher struct {
	Client         *http.Client
	ArchiveBaseURL string
}

func (f *GitHubBundleFetcher) Fetch(ctx context.Context, src Source) (*SkillBundle, error) {
	baseURL := strings.TrimRight(f.ArchiveBaseURL, "/")
	if baseURL == "" {
		baseURL = defaultArchiveBaseURL
	}
	archiveURL := fmt.Sprintf("%s/%s/%s/tar.gz/HEAD", baseURL, src.Owner, src.Repo)

	client := f.Client
	if client == nil {
		client = newSafeHTTPClient()
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodGet, archiveURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build archive request: %w", err)
	}
	req.Header.Set("User-Agent", "terma-cli")
	req.Header.Set("Accept", "application/gzip, application/octet-stream")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download skill repository %s/%s: %w", src.Owner, src.Repo, err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("download skill repository %s/%s: repository not found or private (HTTP 404)", src.Owner, src.Repo)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download skill repository %s/%s: unexpected HTTP status %d", src.Owner, src.Repo, resp.StatusCode)
	}

	payload, err := io.ReadAll(io.LimitReader(resp.Body, maxArchiveBytes+1))
	if err != nil {
		return nil, fmt.Errorf("read skill archive: %w", err)
	}
	if int64(len(payload)) > maxArchiveBytes {
		return nil, fmt.Errorf("skill archive exceeds maximum allowed size of %d bytes", maxArchiveBytes)
	}

	return extractSkillBundle(payload, src)
}

func newSafeHTTPClient() *http.Client {
	return &http.Client{
		Timeout: defaultHTTPTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects while downloading skill archive")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("refused non-https redirect while downloading skill archive")
			}
			if port := req.URL.Port(); port != "" && port != "443" {
				return fmt.Errorf("refused redirect to non-standard port %q while downloading skill archive", port)
			}
			if !isTrustedArchiveHost(req.URL.Hostname()) {
				return fmt.Errorf("refused redirect to untrusted host %q", req.URL.Hostname())
			}
			return nil
		},
	}
}

func isTrustedArchiveHost(host string) bool {
	return strings.EqualFold(strings.TrimSpace(host), "codeload.github.com")
}

func extractSkillBundle(payload []byte, src Source) (*SkillBundle, error) {
	candidates, oversized, topDir, err := scanSkillCandidates(payload)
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

	files, err := extractSelectedSkillDir(payload, skillDir)
	if err != nil {
		return nil, err
	}
	if err := validateBundlePathTree(files); err != nil {
		return nil, err
	}

	slices.SortFunc(files, func(a, b skillFile) int {
		return strings.Compare(a.RelPath, b.RelPath)
	})

	return &SkillBundle{
		Files:         files,
		CommitSHA:     extractCommitSHAFromTopDir(topDir, src.Repo),
		ContentSHA256: computeBundleDigest(files),
	}, nil
}

type oversizedSkill struct {
	rel             string
	frontmatterName string
}

func scanSkillCandidates(payload []byte) ([]skillCandidate, []oversizedSkill, string, error) {
	gz, err := gzip.NewReader(bytes.NewReader(payload))
	if err != nil {
		return nil, nil, "", fmt.Errorf("open gzip archive: %w", err)
	}
	defer func() { _ = gz.Close() }()

	limited := newLimitedStream(gz, maxUncompressedScanBytes)
	tr := tar.NewReader(limited)

	var candidates []skillCandidate
	var oversized []oversizedSkill
	var topDir string
	seenDirs := map[string]struct{}{}
	entryCount := 0
	var scannedPayload int64

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, nil, "", fmt.Errorf("read tar archive: %w", err)
		}
		if isTarMetadataHeader(hdr.Typeflag) {
			continue
		}
		entryCount++
		if entryCount > maxArchiveEntries {
			return nil, nil, "", fmt.Errorf("skill archive exceeds maximum entry count (%d)", maxArchiveEntries)
		}
		if hdr.Size < 0 || hdr.Size > maxUncompressedScanBytes {
			return nil, nil, "", errors.New("skill archive entry size exceeds maximum allowed scan limit")
		}
		scannedPayload += hdr.Size
		if scannedPayload > maxUncompressedScanBytes {
			return nil, nil, "", errors.New("skill archive uncompressed content exceeds maximum scan limit")
		}

		dirRoot, rel, err := validateArchiveEntryPath(hdr.Name)
		if err != nil {
			return nil, nil, "", err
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
				return nil, nil, "", fmt.Errorf("read %q from archive: %w", rel, err)
			}
			oversized = append(oversized, oversizedSkill{
				rel:             rel,
				frontmatterName: parseFrontmatterName(prefix),
			})
			continue
		}
		data, err := io.ReadAll(io.LimitReader(tr, maxSkillMetadataBytes+1))
		if err != nil {
			return nil, nil, "", fmt.Errorf("read %q from archive: %w", rel, err)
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
		return nil, nil, "", errors.New("skill archive uncompressed content exceeds maximum scan limit")
	}
	return candidates, oversized, topDir, nil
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

func extractSelectedSkillDir(payload []byte, skillDir string) ([]skillFile, error) {
	gz, err := gzip.NewReader(bytes.NewReader(payload))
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
