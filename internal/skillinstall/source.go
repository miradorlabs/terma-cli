package skillinstall

import (
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strings"
)

var (
	repoSegmentPattern = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,99}$`)
	skillSlugPattern   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`)
)

type Source struct {
	Owner        string
	Repo         string
	Skill        string
	URLSkill     string
	CanonicalURL string
}

func ParseSource(rawSource, rawSkill string) (Source, error) {
	source := strings.TrimSpace(rawSource)
	if source == "" {
		return Source{}, errors.New("skill source is required")
	}

	var owner, repo, urlSkill string
	if strings.Contains(source, "://") {
		u, err := url.Parse(source)
		if err != nil {
			return Source{}, fmt.Errorf("invalid skill source URL: %w", err)
		}
		if !strings.EqualFold(u.Scheme, "https") {
			return Source{}, errors.New("skill source URL must use https")
		}
		if !strings.EqualFold(u.Hostname(), "skills.sh") || u.Port() != "" {
			return Source{}, errors.New("skill source URL must be on skills.sh")
		}
		if u.User != nil || u.RawQuery != "" || u.Fragment != "" {
			return Source{}, errors.New("skill source URL must not include credentials, query parameters, or fragments")
		}
		parts := splitPathSegments(u.Path)
		if len(parts) != 2 && len(parts) != 3 {
			return Source{}, errors.New("skill source URL must be https://skills.sh/<owner>/<repo> or https://skills.sh/<owner>/<repo>/<skill>")
		}
		owner, repo = parts[0], parts[1]
		if len(parts) == 3 {
			urlSkill = parts[2]
		}
	} else {
		if strings.ContainsAny(source, " \t\r\n?#") {
			return Source{}, errors.New("skill source must be https://skills.sh/<owner>/<repo>[/<skill>] or <owner>/<repo>")
		}
		parts := splitPathSegments(source)
		if len(parts) != 2 && len(parts) != 3 {
			return Source{}, errors.New("skill source must be https://skills.sh/<owner>/<repo>[/<skill>] or <owner>/<repo>")
		}
		owner, repo = parts[0], parts[1]
		if len(parts) == 3 {
			urlSkill = parts[2]
		}
	}

	if !isValidRepoSegment(owner) || !isValidRepoSegment(repo) {
		return Source{}, errors.New("skill source has an invalid repository owner or name")
	}
	if urlSkill != "" && !isValidSkillSlug(urlSkill) {
		return Source{}, errors.New("skill source has an invalid skill name")
	}

	skill := strings.TrimSpace(rawSkill)
	if skill == "" {
		skill = urlSkill
	}
	if skill == "" {
		return Source{}, errors.New("skill name is required via --skill or the source URL")
	}
	if !isValidSkillSlug(skill) {
		return Source{}, fmt.Errorf("invalid skill name %q", skill)
	}

	canonical := fmt.Sprintf("https://skills.sh/%s/%s/%s", owner, repo, skill)
	if urlSkill == "" {
		canonical = fmt.Sprintf("https://skills.sh/%s/%s", owner, repo)
	}

	return Source{
		Owner:        owner,
		Repo:         repo,
		Skill:        skill,
		URLSkill:     urlSkill,
		CanonicalURL: canonical,
	}, nil
}

func splitPathSegments(raw string) []string {
	trimmed := strings.Trim(raw, "/")
	if trimmed == "" {
		return nil
	}
	parts := strings.Split(trimmed, "/")
	for _, part := range parts {
		if part == "" {
			return nil
		}
	}
	return parts
}

func isValidRepoSegment(s string) bool {
	if s == "." || s == ".." || strings.Contains(s, "..") {
		return false
	}
	return repoSegmentPattern.MatchString(s)
}

func isValidSkillSlug(s string) bool {
	if s == "." || s == ".." || strings.Contains(s, "..") {
		return false
	}
	return skillSlugPattern.MatchString(s)
}
