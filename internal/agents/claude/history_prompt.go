package claude

import (
	"bytes"
	"encoding/json"
	"slices"
	"strings"

	"github.com/miradorlabs/terma-cli/internal/agents/internal/contexttelemetry"
)

type claudeUserTextKind uint8

const (
	claudeUserPrompt claudeUserTextKind = iota
	claudeUserCustomCommand
	claudeUserBuiltinCommand
	claudeUserSkip
)

type claudeUserRow struct {
	rawBytes    int64
	displayText string
	cmdName     string
	skills      []string
	sawBuiltin  bool
}

type claudeMetaContent struct {
	skillText string
	rawBytes  int64
	isCaveat  bool
}

var claudeLocalOutputTags = []string{
	"local-command-stdout", "local-command-stderr", "local-command-caveat",
	"bash-stdout", "bash-stderr", "bash-exit-code",
}

var claudeInterruptMarkers = []string{
	"[Request interrupted by user]",
	"[Request interrupted by user for tool use]",
	"[Request interrupted: the session ended before this agent finished. Nobody asked it to stop.]",
	"[This turn ended before it finished.]",
}

var claudeLocalBuiltinCommands = []string{"btw", "effort", "reload-plugins"}

func classifyClaudeUserString(raw json.RawMessage, afterCaveat bool) claudeUserRow {
	var text string
	if json.Unmarshal(raw, &text) != nil || strings.TrimSpace(text) == "" {
		return claudeUserRow{}
	}
	return classifyClaudeUserTexts([]string{text}, afterCaveat)
}

func classifyClaudeUserBlocks(blocks []claudeContentBlock, afterCaveat bool) claudeUserRow {
	var texts []string
	for _, blk := range blocks {
		if blk.Type == "text" && strings.TrimSpace(blk.Text) != "" {
			texts = append(texts, blk.Text)
		}
	}
	return classifyClaudeUserTexts(texts, afterCaveat)
}

func classifyClaudeUserTexts(texts []string, afterCaveat bool) claudeUserRow {
	var row claudeUserRow
	var display, surviving []string
	for _, text := range texts {
		row.rawBytes += int64(len(text))
		kind, shown, cmd := classifyClaudeUserText(text, afterCaveat)
		switch kind {
		case claudeUserSkip:
			continue
		case claudeUserBuiltinCommand:
			row.sawBuiltin = true
			continue
		case claudeUserCustomCommand:
			if row.cmdName == "" {
				row.cmdName = cmd
			}
		}
		display = append(display, shown)
		surviving = append(surviving, text)
	}
	row.displayText = strings.Join(display, "\n")
	row.skills = contexttelemetry.ExtractPromptSkills(strings.Join(surviving, "\n"))
	return row
}

func classifyClaudeUserText(text string, afterCaveat bool) (claudeUserTextKind, string, string) {
	if isClaudeInterruptMarker(text) || isClaudeLocalCommandOutput(text) {
		return claudeUserSkip, "", ""
	}
	name, args, ok := parseClaudeCommandEnvelope(text)
	if !ok {
		return claudeUserPrompt, text, ""
	}
	if afterCaveat || isClaudeBuiltinCommand(name) {
		return claudeUserBuiltinCommand, "", ""
	}
	if args == "" {
		return claudeUserCustomCommand, "/" + name, name
	}
	return claudeUserCustomCommand, "/" + name + " " + args, name
}

func extractClaudeMetaContent(raw json.RawMessage) claudeMetaContent {
	_, n := extractClaudeTextBytes(raw)
	meta := claudeMetaContent{rawBytes: n}
	var texts []string
	trimmed := bytes.TrimSpace(raw)
	switch {
	case len(trimmed) == 0:
	case trimmed[0] == '"':
		var text string
		if json.Unmarshal(trimmed, &text) == nil {
			texts = append(texts, text)
		}
	case trimmed[0] == '[':
		var blocks []claudeContentBlock
		if json.Unmarshal(trimmed, &blocks) == nil {
			for _, blk := range blocks {
				if blk.Text != "" {
					texts = append(texts, blk.Text)
				}
			}
		}
	}
	var kept []string
	sawText, allCaveat := false, true
	for _, text := range texts {
		if strings.TrimSpace(text) != "" {
			sawText = true
			allCaveat = allCaveat && isClaudeLocalCommandCaveat(text)
		}
		if !isClaudeLocalCommandOutput(text) {
			kept = append(kept, text)
		}
	}
	meta.isCaveat = sawText && allCaveat
	meta.skillText = strings.Join(kept, "\n")
	return meta
}

func isClaudeBuiltinCommand(name string) bool {
	return contexttelemetry.IsBuiltinSlashCommand(name) || slices.Contains(claudeLocalBuiltinCommands, strings.ToLower(name))
}

func parseClaudeCommandEnvelope(text string) (string, string, bool) {
	rest := strings.TrimSpace(text)
	var name, args string
	sawName, sawMessage := false, false
	for rest != "" && !strings.HasPrefix(rest, "<command-args>") {
		ok := false
		switch {
		case !sawName && strings.HasPrefix(rest, "<command-name>"):
			name, rest, ok = cutClaudeTag(rest, "command-name")
			sawName = true
		case !sawMessage && strings.HasPrefix(rest, "<command-message>"):
			_, rest, ok = cutClaudeTag(rest, "command-message")
			sawMessage = true
		}
		if !ok {
			return "", "", false
		}
		rest = strings.TrimSpace(rest)
	}
	if !sawName {
		return "", "", false
	}
	if rest != "" {
		const closeTag = "</command-args>"
		inner := strings.TrimPrefix(rest, "<command-args>")
		if !strings.HasSuffix(inner, closeTag) {
			return "", "", false
		}
		first, last := strings.Index(inner, closeTag), len(inner)-len(closeTag)
		if first != last {
			mid := inner[first+len(closeTag) : last]
			if hasClaudeTagPair(mid, "command-name") || strings.Contains(mid, "<command-args>") {
				return "", "", false
			}
		}
		args = inner[:last]
	}
	name = strings.TrimPrefix(strings.TrimSpace(name), "/")
	if name == "" || name == "." || name == ".." || len(name) > 128 ||
		strings.HasPrefix(name, "/") || strings.HasSuffix(name, "/") || strings.ContainsAny(name, " \t\r\n<>") {
		return "", "", false
	}
	return name, strings.TrimSpace(args), true
}

func cutClaudeTag(text, tag string) (string, string, bool) {
	return strings.Cut(strings.TrimPrefix(text, "<"+tag+">"), "</"+tag+">")
}

func hasClaudeTagPair(text, tag string) bool {
	_, after, ok := strings.Cut(text, "<"+tag+">")
	return ok && strings.Contains(after, "</"+tag+">")
}

func isClaudeLocalCommandOutput(text string) bool {
	t := strings.TrimSpace(text)
	return t != "" &&
		slices.ContainsFunc(claudeLocalOutputTags, func(tag string) bool { return strings.HasPrefix(t, "<"+tag+">") }) &&
		slices.ContainsFunc(claudeLocalOutputTags, func(tag string) bool { return strings.HasSuffix(t, "</"+tag+">") })
}

func isClaudeLocalCommandCaveat(text string) bool {
	t := strings.TrimSpace(text)
	return strings.HasPrefix(t, "<local-command-caveat>") && strings.HasSuffix(t, "</local-command-caveat>")
}

func isClaudeInterruptMarker(text string) bool {
	return slices.Contains(claudeInterruptMarkers, strings.TrimSpace(text))
}

func (p *claudeHistoryParser) setCaveat(agentID string, on bool) {
	if !on {
		delete(p.afterCaveat, agentID)
		return
	}
	if p.afterCaveat == nil {
		p.afterCaveat = map[string]bool{}
	}
	p.afterCaveat[agentID] = true
}

func (p *claudeHistoryParser) consumeCaveat(agentID string) bool {
	on := p.afterCaveat[agentID]
	delete(p.afterCaveat, agentID)
	return on
}
