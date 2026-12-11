package contexttelemetry

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"
)

var (
	xmlSkillBlockRE  = regexp.MustCompile(`(?im)^[ \t]*(?:<skills_instructions>\s*)?<skill(?:\s[^>\r\n]*)?>\s*<name>([^<\r\n]+)</name>`)
	xmlSkillAttrRE   = regexp.MustCompile(`(?im)^[ \t]*<(?:skill|read-skill-result)\b[^>\r\n]*\bname\s*=\s*["']([^"'\r\n]+)["']`)
	commandNameRE    = regexp.MustCompile(`(?im)(?:^|</command-message>)[ \t]*<command-name>([^<\r\n]+)</command-name>`)
	skillNameTagRE   = regexp.MustCompile(`(?im)^[ \t]*<skill-name>([^<\r\n]+)</skill-name>`)
	baseDirSkillRE   = regexp.MustCompile(`(?im)^[ \t]*Base directory for this skill:\s*([^\r\n]+)`)
	slashSkillRE     = regexp.MustCompile(`(?m)^[ \t]*/skill:([A-Za-z0-9][A-Za-z0-9._:/-]*)`)
	skillURIRegex    = regexp.MustCompile(`(?m)^[ \t]*skill://([A-Za-z0-9][A-Za-z0-9._:/-]*)`)
	skillFormatTagRE = regexp.MustCompile(`(?is)<skill-format>\s*true\s*</skill-format>`)
)

func ExtractPromptSkills(text string) []string {
	if text == "" {
		return nil
	}
	var out []string
	add := func(raw string) {
		name := normalizeSkillName(raw)
		if name == "" || slices.Contains(out, name) {
			return
		}
		out = append(out, name)
	}
	for _, m := range xmlSkillBlockRE.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	for _, m := range skillNameTagRE.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	for _, m := range xmlSkillAttrRE.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	if skillFormatTagRE.MatchString(text) {
		for _, m := range commandNameRE.FindAllStringSubmatch(text, -1) {
			add(m[1])
		}
		for _, m := range baseDirSkillRE.FindAllStringSubmatch(text, -1) {
			add(skillNameFromDir(m[1]))
		}
	}
	for _, m := range slashSkillRE.FindAllStringSubmatch(text, -1) {
		add(m[1])
	}
	for _, m := range skillURIRegex.FindAllStringSubmatch(text, -1) {
		add(ExtractSkillFromPath("skill://" + m[1]))
	}
	return out
}

func IsBuiltinSlashCommand(name string) bool {
	switch strings.ToLower(normalizeSkillName(name)) {
	case "add-dir", "agents", "branch", "bug", "clear", "compact", "config",
		"context", "cost", "doctor", "exit", "export", "fast", "fork",
		"help", "hooks", "ide", "init", "install-github-app", "login",
		"logout", "mcp", "memory", "model", "output-style", "permissions",
		"plugin", "quit", "release-notes", "rename", "resume", "rewind",
		"stats", "status", "statusline", "tasks", "terminal-setup",
		"theme", "todos", "upgrade", "usage", "vim":
		return true
	}
	return false
}

func ExtractCommandName(text string) string {
	m := commandNameRE.FindStringSubmatch(text)
	if len(m) < 2 {
		return ""
	}
	name := normalizeSkillName(m[1])
	if name == "" || IsBuiltinSlashCommand(name) {
		return ""
	}
	return name
}

func ExtractBaseDirSkill(text string) string {
	m := baseDirSkillRE.FindStringSubmatch(text)
	if len(m) < 2 {
		return ""
	}
	name := skillNameFromDir(m[1])
	if name == "" || IsBuiltinSlashCommand(name) {
		return ""
	}
	return name
}

func MayCarryToolSkill(toolName string) bool {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	switch lower {
	case "skill", "read_skill", "load_skill", "use_skill", "invoke_skill", "get_skill":
		return true
	}
	return IsFileReadTool(lower)
}

func ExtractToolSkill(toolName string, input any) (string, bool) {
	lower := strings.ToLower(strings.TrimSpace(toolName))
	if !MayCarryToolSkill(lower) {
		return "", false
	}
	m := toStringMap(input)
	switch lower {
	case "skill", "read_skill", "load_skill", "use_skill", "invoke_skill", "get_skill":
		for _, k := range []string{"skill", "skill_name", "skillName", "name", "id"} {
			if s := normalizeSkillName(stringField(m, k)); s != "" {
				return s, true
			}
		}
		for _, k := range []string{"path", "file_path", "filePath", "uri"} {
			if s := ExtractSkillFromPath(stringField(m, k)); s != "" {
				return s, true
			}
		}
		return "", false
	}
	if IsFileReadTool(lower) {
		for _, k := range []string{"file_path", "filePath", "AbsolutePath", "absolute_path", "path", "target_file"} {
			if s := ExtractSkillFromPath(stringField(m, k)); s != "" {
				return s, true
			}
		}
	}
	return "", false
}

func ExtractSkillFromPath(raw string) string {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return ""
	}
	if after, ok := strings.CutPrefix(raw, "skill://"); ok {
		after = strings.TrimLeft(after, "/")
		if seg, _, ok := strings.Cut(after, "/"); ok {
			after = seg
		}
		return normalizeSkillName(after)
	}
	clean := path.Clean(strings.ReplaceAll(raw, "\\", "/"))
	if strings.EqualFold(path.Base(clean), "SKILL.md") {
		dir := path.Dir(clean)
		if !hasSkillsAncestor(path.Dir(dir)) {
			return ""
		}
		return skillNameFromDir(dir)
	}
	return ""
}

func isSkillsDir(seg string) bool {
	return strings.EqualFold(seg, "skills") || strings.EqualFold(seg, ".skills")
}

func hasSkillsAncestor(dir string) bool {
	if isSkillsDir(path.Base(dir)) {
		return true
	}
	parent := path.Dir(dir)
	return parent != dir && isSkillsDir(path.Base(parent))
}

func ExtractSkillFromResultXML(result string) string {
	if result == "" {
		return ""
	}
	if m := xmlSkillAttrRE.FindStringSubmatch(result); len(m) > 1 {
		return normalizeSkillName(m[1])
	}
	return ""
}

func skillNameFromDir(dir string) string {
	clean := path.Clean(strings.ReplaceAll(strings.TrimSpace(dir), "\\", "/"))
	base := path.Base(clean)
	if base == "" || base == "." || base == "/" {
		return ""
	}
	return normalizeSkillName(base)
}

func normalizeSkillName(raw string) string {
	s := strings.TrimSpace(raw)
	s = strings.TrimPrefix(s, "/")
	s = strings.TrimSuffix(s, "/")
	if idx := strings.IndexAny(s, " \t\r\n"); idx >= 0 {
		s = s[:idx]
	}
	if s == "" || s == "." || s == ".." || len(s) > 128 {
		return ""
	}
	return s
}

func toStringMap(input any) map[string]any {
	switch v := input.(type) {
	case nil:
		return nil
	case map[string]any:
		return v
	case json.RawMessage:
		var m map[string]any
		if json.Unmarshal(v, &m) == nil {
			return m
		}
	case []byte:
		var m map[string]any
		if json.Unmarshal(v, &m) == nil {
			return m
		}
	case string:
		var m map[string]any
		if json.Unmarshal([]byte(v), &m) == nil {
			return m
		}
	}
	return nil
}

func stringField(m map[string]any, key string) string {
	if m == nil {
		return ""
	}
	s, _ := m[key].(string)
	return s
}
