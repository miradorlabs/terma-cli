package skillinstall

import (
	"archive/tar"
	"bytes"
	"cmp"
	"compress/gzip"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"path"
	"slices"
	"strings"
	"time"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

const (
	defaultArchiveBaseURL = "https://codeload.github.com"
	skillDocName          = "SKILL.md"
	maxArchiveBytes       = 50 << 20
	maxExtractedBytes     = 20 << 20
	maxSkillFileBytes     = 5 << 20
	maxSkillFiles         = 200
	maxArchiveEntries     = 20000
	maxRedirects          = 5
	httpTimeout           = 30 * time.Second
)

var allowedArchiveHosts = map[string]struct{}{
	"codeload.github.com":           {},
	"github.com":                    {},
	"api.github.com":                {},
	"objects.githubusercontent.com": {},
}

type SkillFile struct {
	RelPath string
	Data    []byte
	Mode    fs.FileMode
}

type Bundle struct {
	Files []SkillFile
}

type archiveEntry struct {
	relPath string
	typeflg byte
	mode    fs.FileMode
	data    []byte
}

func defaultHTTPClient() *http.Client {
	return &http.Client{
		Timeout: httpTimeout,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= maxRedirects {
				return errors.New("too many redirects while downloading skill archive")
			}
			if !strings.EqualFold(req.URL.Scheme, "https") {
				return errors.New("refusing non-HTTPS redirect while downloading skill archive")
			}
			host := strings.ToLower(req.URL.Hostname())
			if _, ok := allowedArchiveHosts[host]; !ok {
				return fmt.Errorf("refusing redirect to untrusted host %q", host)
			}
			return nil
		},
	}
}

func downloadSkillBundle(ctx context.Context, client *http.Client, baseURL string, src Source) (*Bundle, error) {
	if client == nil {
		client = defaultHTTPClient()
	}
	if strings.TrimSpace(baseURL) == "" {
		baseURL = defaultArchiveBaseURL
	}
	archiveURL := fmt.Sprintf("%s/%s/%s/tar.gz/HEAD", strings.TrimRight(baseURL, "/"), src.Owner, src.Repo)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, archiveURL, nil)
	if err != nil {
		return nil, fmt.Errorf("build skill download request: %w", err)
	}
	req.Header.Set("User-Agent", "terma-cli")

	resp, err := client.Do(req)
	if err != nil {
		return nil, fmt.Errorf("download skill archive: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode == http.StatusNotFound {
		return nil, fmt.Errorf("skill repository %s/%s was not found", src.Owner, src.Repo)
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("download skill archive failed with status %d", resp.StatusCode)
	}

	limited := io.LimitReader(resp.Body, maxArchiveBytes+1)
	payload, err := io.ReadAll(limited)
	if err != nil {
		return nil, fmt.Errorf("read skill archive: %w", err)
	}
	if len(payload) > maxArchiveBytes {
		return nil, errors.New("skill archive exceeds maximum allowed download size")
	}

	return extractSkillBundle(bytes.NewReader(payload), src)
}

func extractSkillBundle(r io.Reader, src Source) (*Bundle, error) {
	gz, err := gzip.NewReader(r)
	if err != nil {
		return nil, fmt.Errorf("open skill archive: %w", err)
	}
	defer func() { _ = gz.Close() }()

	tr := tar.NewReader(gz)
	var entries []archiveEntry
	seenEntries := 0
	var totalFileBytes int64

	for {
		hdr, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		if err != nil {
			return nil, fmt.Errorf("read skill archive entry: %w", err)
		}
		seenEntries++
		if seenEntries > maxArchiveEntries {
			return nil, errors.New("skill archive has too many entries")
		}
		if hdr.Typeflag == tar.TypeXGlobalHeader || hdr.Typeflag == tar.TypeXHeader {
			continue
		}
		rel, ok := stripArchiveTopDir(hdr.Name)
		if !ok || rel == "" {
			continue
		}
		if isGitMetaPath(rel) {
			continue
		}

		switch hdr.Typeflag {
		case tar.TypeDir:
			continue
		case tar.TypeReg:
			if hdr.Size < 0 || hdr.Size > maxSkillFileBytes {
				entries = append(entries, archiveEntry{relPath: rel, typeflg: hdr.Typeflag})
				continue
			}
			remaining := (maxArchiveBytes) - totalFileBytes
			if remaining <= 0 {
				return nil, errors.New("skill archive uncompressed content exceeds maximum allowed size")
			}
			readCap := min(int64(maxSkillFileBytes), remaining) + 1
			data, readErr := io.ReadAll(io.LimitReader(tr, readCap))
			if readErr != nil {
				return nil, fmt.Errorf("read archived file %q: %w", rel, readErr)
			}
			totalFileBytes += int64(len(data))
			if totalFileBytes > maxArchiveBytes {
				return nil, errors.New("skill archive uncompressed content exceeds maximum allowed size")
			}
			if len(data) > maxSkillFileBytes {
				entries = append(entries, archiveEntry{relPath: rel, typeflg: hdr.Typeflag})
				continue
			}
			mode := fs.FileMode(0o644)
			if hdr.Mode&0o111 != 0 {
				mode = 0o755
			}
			entries = append(entries, archiveEntry{
				relPath: rel,
				typeflg: tar.TypeReg,
				mode:    mode,
				data:    data,
			})
		default:
			entries = append(entries, archiveEntry{
				relPath: rel,
				typeflg: hdr.Typeflag,
			})
		}
	}

	skillDir, found := selectSkillDir(entries, src)
	if !found {
		return nil, fmt.Errorf("skill %q not found in %s/%s", src.Skill, src.Owner, src.Repo)
	}

	files := make([]SkillFile, 0, 16)
	seenPaths := make(map[string]struct{}, 16)
	var extractedBytes int64
	hasSkillDoc := false

	for _, e := range entries {
		sub, inside := relativeToSkillDir(e.relPath, skillDir)
		if !inside {
			continue
		}
		if e.typeflg != tar.TypeReg {
			return nil, fmt.Errorf("skill %q contains unsupported non-regular entry %q", src.Skill, sub)
		}
		if strings.EqualFold(sub, agents.ManagedSkillMetadataFile) {
			continue
		}
		if e.data == nil {
			return nil, fmt.Errorf("skill file %q exceeds maximum allowed size", sub)
		}
		key := strings.ToLower(sub)
		if _, dup := seenPaths[key]; dup {
			return nil, fmt.Errorf("skill %q contains duplicate file path %q", src.Skill, sub)
		}
		seenPaths[key] = struct{}{}
		if len(files) >= maxSkillFiles {
			return nil, fmt.Errorf("skill %q exceeds maximum file count (%d)", src.Skill, maxSkillFiles)
		}
		extractedBytes += int64(len(e.data))
		if extractedBytes > maxExtractedBytes {
			return nil, fmt.Errorf("skill %q exceeds maximum extracted size", src.Skill)
		}
		if sub == skillDocName {
			hasSkillDoc = true
		}
		files = append(files, SkillFile{
			RelPath: sub,
			Data:    e.data,
			Mode:    e.mode,
		})
	}

	if !hasSkillDoc {
		return nil, fmt.Errorf("skill %q is missing %s", src.Skill, skillDocName)
	}
	slices.SortFunc(files, func(a, b SkillFile) int {
		return cmp.Compare(a.RelPath, b.RelPath)
	})
	return &Bundle{Files: files}, nil
}

type skillCandidate struct {
	dir             string
	frontmatterName string
	depth           int
}

func selectSkillDir(entries []archiveEntry, src Source) (string, bool) {
	var candidates []skillCandidate
	for _, e := range entries {
		if e.typeflg != tar.TypeReg || e.data == nil {
			continue
		}
		if path.Base(e.relPath) != skillDocName {
			continue
		}
		dir := path.Dir(e.relPath)
		if dir == "." {
			dir = ""
		}
		depth := 0
		if dir != "" {
			depth = strings.Count(dir, "/") + 1
		}
		candidates = append(candidates, skillCandidate{
			dir:             dir,
			frontmatterName: parseFrontmatterName(e.data),
			depth:           depth,
		})
	}
	if len(candidates) == 0 {
		return "", false
	}
	slices.SortFunc(candidates, func(a, b skillCandidate) int {
		if c := cmp.Compare(a.depth, b.depth); c != 0 {
			return c
		}
		return cmp.Compare(a.dir, b.dir)
	})

	wantedNames := []string{src.Skill}
	if src.URLSkill != "" && !strings.EqualFold(src.URLSkill, src.Skill) {
		wantedNames = append(wantedNames, src.URLSkill)
	}

	for _, wanted := range wantedNames {
		for _, c := range candidates {
			if strings.EqualFold(c.dir, "skills/"+wanted) {
				return c.dir, true
			}
		}
	}
	for _, wanted := range wantedNames {
		for _, c := range candidates {
			if c.dir != "" && strings.EqualFold(path.Base(c.dir), wanted) {
				return c.dir, true
			}
		}
	}
	for _, wanted := range wantedNames {
		for _, c := range candidates {
			if c.frontmatterName != "" && strings.EqualFold(c.frontmatterName, wanted) {
				return c.dir, true
			}
		}
	}
	if len(candidates) == 1 && candidates[0].dir == "" {
		return "", true
	}
	return "", false
}

func parseFrontmatterName(data []byte) string {
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) < 3 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	for _, line := range lines[1:] {
		trimmed := strings.TrimSpace(line)
		if trimmed == "---" || trimmed == "..." {
			break
		}
		key, val, ok := strings.Cut(trimmed, ":")
		if !ok || !strings.EqualFold(strings.TrimSpace(key), "name") {
			continue
		}
		val = strings.TrimSpace(val)
		val = strings.Trim(val, `"'`)
		return strings.TrimSpace(val)
	}
	return ""
}

func stripArchiveTopDir(name string) (string, bool) {
	if strings.ContainsRune(name, '\x00') {
		return "", false
	}
	normalized := strings.ReplaceAll(name, "\\", "/")
	normalized = strings.TrimPrefix(normalized, "./")
	idx := strings.IndexByte(normalized, '/')
	if idx < 0 {
		return "", false
	}
	rest := normalized[idx+1:]
	if rest == "" {
		return "", false
	}
	cleaned := path.Clean(rest)
	if cleaned == "." || cleaned == ".." || strings.HasPrefix(cleaned, "../") || strings.HasPrefix(cleaned, "/") {
		return "", false
	}
	return cleaned, true
}

func relativeToSkillDir(entryPath, skillDir string) (string, bool) {
	if skillDir == "" {
		return entryPath, true
	}
	prefix := skillDir + "/"
	if !strings.HasPrefix(entryPath, prefix) {
		return "", false
	}
	sub := strings.TrimPrefix(entryPath, prefix)
	if sub == "" || sub == "." || sub == ".." || strings.HasPrefix(sub, "../") || strings.HasPrefix(sub, "/") {
		return "", false
	}
	return sub, true
}

func isGitMetaPath(rel string) bool {
	return rel == ".git" || strings.HasPrefix(rel, ".git/")
}
