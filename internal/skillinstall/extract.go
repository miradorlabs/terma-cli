package skillinstall

import (
	"archive/tar"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"path"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents"
)

type skillCandidate struct {
	dir             string
	frontmatterName string
}

type limitedStream struct {
	r        io.Reader
	limit    int64
	read     int64
	exceeded bool
}

func newLimitedStream(r io.Reader, limit int64) *limitedStream {
	return &limitedStream{r: r, limit: limit}
}

func (l *limitedStream) Read(p []byte) (int, error) {
	if l.read >= l.limit {
		var probe [1]byte
		n, err := l.r.Read(probe[:])
		if n > 0 {
			l.exceeded = true
			return 0, errors.New("skill archive uncompressed content exceeds maximum scan limit")
		}
		if err != nil {
			return 0, err
		}
		return 0, io.EOF
	}
	remaining := l.limit - l.read
	if int64(len(p)) > remaining {
		p = p[:remaining]
	}
	n, err := l.r.Read(p)
	l.read += int64(n)
	return n, err
}

func isTarMetadataHeader(typeflag byte) bool {
	return typeflag == tar.TypeXHeader || typeflag == tar.TypeXGlobalHeader || typeflag == tar.TypeGNULongName || typeflag == tar.TypeGNULongLink
}

func validateArchiveEntryPath(raw string) (string, string, error) {
	if raw == "" {
		return "", "", errors.New("archive contains an empty path")
	}
	if strings.ContainsRune(raw, 0) {
		return "", "", fmt.Errorf("archive contains NUL byte in path %q", raw)
	}
	if strings.HasPrefix(raw, "/") || strings.HasPrefix(raw, "\\") || strings.ContainsRune(raw, '\\') {
		return "", "", fmt.Errorf("archive contains unsafe path %q", raw)
	}
	trimmed := raw
	for strings.HasPrefix(trimmed, "./") {
		trimmed = strings.TrimPrefix(trimmed, "./")
	}
	trimmed = strings.TrimSuffix(trimmed, "/")
	if trimmed == "" || trimmed == "." {
		return "", "", nil
	}
	segments := strings.Split(trimmed, "/")
	for i, seg := range segments {
		if seg == "" || seg == "." || seg == ".." {
			return "", "", fmt.Errorf("archive contains invalid path segment in %q", raw)
		}
		if i == 0 && strings.ContainsRune(seg, ':') {
			return "", "", fmt.Errorf("archive contains unsafe path %q", raw)
		}
	}
	topDir := segments[0]
	if len(segments) == 1 {
		return topDir, "", nil
	}
	return topDir, strings.Join(segments[1:], "/"), nil
}

func extractCommitSHAFromPAX(records map[string]string) string {
	if len(records) == 0 {
		return ""
	}
	comment := strings.TrimSpace(records["comment"])
	if !isHexSHA40(comment) {
		return ""
	}
	return strings.ToLower(comment)
}

func extractCommitSHAFromTopDir(topDir, repo string) string {
	prefix := repo + "-"
	if len(topDir) <= len(prefix) || !strings.EqualFold(topDir[:len(prefix)], prefix) {
		return ""
	}
	suffix := topDir[len(prefix):]
	if !isHexSHA40(suffix) {
		return ""
	}
	return strings.ToLower(suffix)
}

func isHexSHA40(s string) bool {
	if len(s) != 40 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c < '0' || c > '9') && (c < 'a' || c > 'f') && (c < 'A' || c > 'F') {
			return false
		}
	}
	return true
}

func validateSkillSubpath(sub, raw string) error {
	for _, seg := range strings.Split(sub, "/") {
		if strings.ContainsRune(seg, ':') || strings.HasSuffix(seg, ".") || strings.HasSuffix(seg, " ") || isWindowsReservedName(seg) {
			return fmt.Errorf("skill archive contains unsafe path segment %q in %q", seg, raw)
		}
	}
	return nil
}

func relativeToSkillDir(relPath, skillDir string) (string, bool) {
	if skillDir == "" {
		return relPath, true
	}
	if relPath == skillDir {
		return "", false
	}
	prefix := skillDir + "/"
	if !strings.HasPrefix(relPath, prefix) {
		return "", false
	}
	return strings.TrimPrefix(relPath, prefix), true
}

func isGitPath(rel string) bool {
	for _, seg := range strings.Split(rel, "/") {
		if strings.EqualFold(seg, ".git") {
			return true
		}
	}
	return false
}

func checkManagedMetadataPath(sub string) (skip bool, err error) {
	segments := strings.Split(sub, "/")
	for i, seg := range segments {
		if !strings.EqualFold(seg, agents.ManagedSkillMetadataFile) {
			continue
		}
		if i < len(segments)-1 {
			return false, fmt.Errorf("skill archive contains unsafe nested path under %s: %q", agents.ManagedSkillMetadataFile, sub)
		}
		return true, nil
	}
	return false, nil
}

func validateBundlePathTree(files []skillFile) error {
	fileKeys := make(map[string]struct{}, len(files))
	dirKeys := make(map[string]struct{})
	for _, f := range files {
		lower := strings.ToLower(f.RelPath)
		fileKeys[lower] = struct{}{}
		cur := path.Dir(lower)
		for cur != "." && cur != "/" && cur != "" {
			dirKeys[cur] = struct{}{}
			cur = path.Dir(cur)
		}
	}
	for k := range fileKeys {
		if _, collision := dirKeys[k]; collision {
			return fmt.Errorf("skill archive has colliding file and directory path %q", k)
		}
	}
	return nil
}

func computeBundleDigest(files []skillFile) string {
	h := sha256.New()
	for _, f := range files {
		fmt.Fprintf(h, "%s\x00%d\x00", f.RelPath, len(f.Content))
		h.Write(f.Content)
	}
	return hex.EncodeToString(h.Sum(nil))
}

func selectSkillDir(candidates []skillCandidate, src Source) (string, error) {
	wanted := src.Skill
	slices.SortFunc(candidates, func(a, b skillCandidate) int {
		return strings.Compare(a.dir, b.dir)
	})

	matchOne := func(matches []string) (string, bool, error) {
		if len(matches) == 0 {
			return "", false, nil
		}
		if len(matches) == 1 {
			return matches[0], true, nil
		}
		labels := make([]string, len(matches))
		for i, m := range matches {
			if m == "" {
				labels[i] = "."
			} else {
				labels[i] = m
			}
		}
		return "", false, fmt.Errorf("skill %q is ambiguous in %s/%s (found at %s)", wanted, src.Owner, src.Repo, strings.Join(labels, ", "))
	}

	var tier1 []string
	for _, c := range candidates {
		if strings.EqualFold(c.dir, "skills/"+wanted) {
			tier1 = append(tier1, c.dir)
		}
	}
	if dir, ok, err := matchOne(tier1); ok || err != nil {
		return dir, err
	}

	var tier2 []string
	for _, c := range candidates {
		if c.dir != "" && strings.EqualFold(path.Base(c.dir), wanted) {
			tier2 = append(tier2, c.dir)
		}
	}
	if dir, ok, err := matchOne(tier2); ok || err != nil {
		return dir, err
	}

	var tier3 []string
	for _, c := range candidates {
		if c.frontmatterName != "" && strings.EqualFold(c.frontmatterName, wanted) {
			tier3 = append(tier3, c.dir)
		}
	}
	if dir, ok, err := matchOne(tier3); ok || err != nil {
		return dir, err
	}

	if len(candidates) == 1 && candidates[0].dir == "" && candidates[0].frontmatterName == "" && strings.EqualFold(src.Repo, wanted) {
		return "", nil
	}
	return "", fmt.Errorf("skill %q not found in %s/%s", wanted, src.Owner, src.Repo)
}

func parseFrontmatterName(content []byte) string {
	text := strings.TrimPrefix(string(content), "\xef\xbb\xbf")
	text = strings.ReplaceAll(text, "\r\n", "\n")
	lines := strings.Split(text, "\n")
	if len(lines) == 0 || strings.TrimSpace(lines[0]) != "---" {
		return ""
	}
	foundName := ""
	closed := false
	for _, line := range lines[1:] {
		trimmedRight := strings.TrimRight(line, " \t")
		if trimmedRight == "---" || trimmedRight == "..." {
			closed = true
			break
		}
		if len(line) > 0 && (line[0] == ' ' || line[0] == '\t') {
			continue
		}
		key, val, ok := strings.Cut(line, ":")
		if !ok {
			continue
		}
		if strings.EqualFold(strings.TrimSpace(key), "name") && foundName == "" {
			foundName = parseYAMLScalar(val)
		}
	}
	if !closed {
		return ""
	}
	return foundName
}

func parseYAMLScalar(raw string) string {
	val := strings.TrimSpace(raw)
	if val == "" {
		return ""
	}
	if len(val) >= 2 && (val[0] == '"' || val[0] == '\'') {
		q := val[0]
		if end := strings.IndexByte(val[1:], q); end >= 0 {
			return strings.TrimSpace(val[1 : 1+end])
		}
		return ""
	}
	if idx := strings.Index(val, " #"); idx >= 0 {
		val = val[:idx]
	} else if idx := strings.Index(val, "\t#"); idx >= 0 {
		val = val[:idx]
	}
	return strings.TrimSpace(val)
}
