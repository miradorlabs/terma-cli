package skillinstall

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
	"unicode"
)

const (
	skillsShHost    = "skills.sh"
	wwwSkillsShHost = "www.skills.sh"
	maxVersionLen   = 256
)

var (
	repoSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	skillSlugPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

type Source struct {
	Owner        string
	Repo         string
	Skill        string
	CanonicalURL string
}

func ParseSource(rawSource, rawSkill string) (Source, error) {
	trimmedSource := strings.TrimSpace(rawSource)
	if trimmedSource == "" {
		return Source{}, errors.New("skill source is required")
	}

	var owner, repo, urlSkill string
	if strings.Contains(trimmedSource, "://") {
		parsed, err := url.Parse(trimmedSource)
		if err != nil {
			return Source{}, fmt.Errorf("invalid skill source URL: %w", err)
		}
		if !strings.EqualFold(parsed.Scheme, "https") {
			return Source{}, errors.New("skill source URL must use https")
		}
		if !isSkillsShHost(parsed.Hostname()) {
			return Source{}, fmt.Errorf("unsupported skill source host %q: only %s is supported", parsed.Hostname(), skillsShHost)
		}
		if parsed.Port() != "" || parsed.User != nil {
			return Source{}, errors.New("skill source URL must not include credentials or a custom port")
		}
		if parsed.RawQuery != "" || parsed.Fragment != "" {
			return Source{}, errors.New("skill source URL must not include query parameters or fragments")
		}
		parts, err := splitPathSegments(parsed.Path)
		if err != nil {
			return Source{}, err
		}
		if len(parts) < 2 || len(parts) > 3 {
			return Source{}, errors.New("skill source URL must have path /<owner>/<repo> or /<owner>/<repo>/<skill>")
		}
		owner, repo = parts[0], parts[1]
		if strings.EqualFold(owner, "site") {
			return Source{}, fmt.Errorf("website-hosted skills (%s) are not supported yet", trimmedSource)
		}
		if len(parts) == 3 {
			urlSkill = parts[2]
		}
	} else {
		if strings.HasPrefix(trimmedSource, "/") || strings.HasSuffix(trimmedSource, "/") || strings.Contains(trimmedSource, "\\") {
			return Source{}, errors.New("skill source must be an https://skills.sh URL or <owner>/<repo>[/<skill>]")
		}
		parts, err := splitPathSegments(trimmedSource)
		if err != nil {
			return Source{}, err
		}
		if len(parts) < 2 || len(parts) > 3 {
			return Source{}, errors.New("skill source must be an https://skills.sh URL or <owner>/<repo>[/<skill>]")
		}
		owner, repo = parts[0], parts[1]
		if len(parts) == 3 {
			urlSkill = parts[2]
		}
	}

	if !isValidRepoSegment(owner) {
		return Source{}, fmt.Errorf("invalid repository owner %q", owner)
	}
	if !isValidRepoSegment(repo) {
		return Source{}, fmt.Errorf("invalid repository name %q", repo)
	}

	explicitSkill := strings.TrimSpace(rawSkill)
	if urlSkill != "" && explicitSkill != "" && !strings.EqualFold(urlSkill, explicitSkill) {
		return Source{}, fmt.Errorf("skill %q conflicts with skill %q in source URL", explicitSkill, urlSkill)
	}

	skill := explicitSkill
	if skill == "" {
		skill = urlSkill
	}
	if skill == "" {
		return Source{}, errors.New("skill name is required via --skill or the source URL")
	}
	if !isValidSkillSlug(skill) {
		return Source{}, fmt.Errorf("invalid skill name %q", skill)
	}
	if urlSkill != "" && !isValidSkillSlug(urlSkill) {
		return Source{}, fmt.Errorf("invalid skill name %q in source URL", urlSkill)
	}

	canonicalURL := fmt.Sprintf("https://%s/%s/%s/%s", skillsShHost, owner, repo, skill)
	return Source{
		Owner:        owner,
		Repo:         repo,
		Skill:        skill,
		CanonicalURL: canonicalURL,
	}, nil
}

func ValidateVersionID(raw string) (string, error) {
	trimmed := strings.TrimSpace(raw)
	if len(trimmed) > maxVersionLen {
		return "", fmt.Errorf("version-id exceeds maximum length of %d bytes", maxVersionLen)
	}
	for _, r := range trimmed {
		if unicode.IsControl(r) {
			return "", errors.New("version-id must not contain control characters")
		}
	}
	return trimmed, nil
}

func splitPathSegments(raw string) ([]string, error) {
	trimmed := strings.Trim(raw, "/")
	if trimmed == "" {
		return nil, errors.New("skill source path is empty")
	}
	rawParts := strings.Split(trimmed, "/")
	parts := make([]string, 0, len(rawParts))
	for _, seg := range rawParts {
		if seg == "" || seg == "." || seg == ".." {
			return nil, fmt.Errorf("invalid path segment %q in skill source", seg)
		}
		parts = append(parts, seg)
	}
	return parts, nil
}

func isSkillsShHost(host string) bool {
	return strings.EqualFold(host, skillsShHost) || strings.EqualFold(host, wwwSkillsShHost)
}

func isValidRepoSegment(s string) bool {
	return s != "." && s != ".." && !strings.HasSuffix(s, ".") && repoSegmentPattern.MatchString(s)
}

func isValidSkillSlug(s string) bool {
	if s == "." || s == ".." || strings.HasSuffix(s, ".") || !skillSlugPattern.MatchString(s) {
		return false
	}
	return !isWindowsReservedName(s)
}

func isWindowsReservedName(s string) bool {
	base, _, _ := strings.Cut(strings.ToUpper(s), ".")
	switch base {
	case "CON", "PRN", "AUX", "NUL",
		"COM1", "COM2", "COM3", "COM4", "COM5", "COM6", "COM7", "COM8", "COM9",
		"LPT1", "LPT2", "LPT3", "LPT4", "LPT5", "LPT6", "LPT7", "LPT8", "LPT9":
		return true
	default:
		return false
	}
}

func sourcesMatch(existingSourceURL, skillName, expectedSourceURL string) bool {
	existing := strings.TrimSpace(existingSourceURL)
	expected := strings.TrimSpace(expectedSourceURL)
	if expected == "" {
		return true
	}
	if existing == "" {
		return false
	}
	if strings.EqualFold(existing, expected) {
		return true
	}
	a, errA := ParseSource(existing, skillName)
	b, errB := ParseSource(expected, skillName)
	if errA != nil || errB != nil {
		return false
	}
	return strings.EqualFold(a.Owner, b.Owner) &&
		strings.EqualFold(a.Repo, b.Repo) &&
		strings.EqualFold(a.Skill, b.Skill)
}
