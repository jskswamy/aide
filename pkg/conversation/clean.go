package conversation

import (
	"cmp"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"unicode"
)

const (
	helperSandboxAdvisorPrompt = "You are the aide sandbox configuration advisor."
	helperConvSearchPrompt     = "You are the aide conversation search assistant."
	subagentSpawnedPrompt      = "You are a subagent spawned by another session."
)

var (
	ansiEscapeRE = regexp.MustCompile(`\x1b\[[0-9;?]*[ -/]*[@-~]|\x1b\][^\x07\x1b]*(?:\x07|\x1b\\)`)

	piSkillBlockRE          = regexp.MustCompile(`(?is)<skill\b[^>]*\bname=["']([^"']+)["'][^>]*>[\s\S]*?(?:</skill>|$)`)
	codexSkillBlockRE       = regexp.MustCompile(`(?is)<skill>\s*<name>([^<]+)</name>[\s\S]*?(?:</skill>|$)`)
	agyUserRequestRE        = regexp.MustCompile(`(?is)<USER_REQUEST>([\s\S]*?)(?:</USER_REQUEST>|$)`)
	agyAdditionalMetaRE     = regexp.MustCompile(`(?is)<ADDITIONAL_METADATA>[\s\S]*?(?:</ADDITIONAL_METADATA>|$)`)
	agyUserSettingsRE       = regexp.MustCompile(`(?is)(?:The following is a <USER_SETTINGS_CHANGE>[^\n]*\s*)?<USER_SETTINGS_CHANGE>[\s\S]*?(?:</USER_SETTINGS_CHANGE>|$)`)
	agyEphemeralMsgRE       = regexp.MustCompile(`(?is)(?:The following is an? <EPHEMERAL_MESSAGE>[^\n]*\s*)?<EPHEMERAL_MESSAGE>[\s\S]*?(?:</EPHEMERAL_MESSAGE>|$)`)
	agySystemMessageRE      = regexp.MustCompile(`(?is)(?:The following is a <SYSTEM_MESSAGE>[^\n]*\s*)?<SYSTEM_MESSAGE>[\s\S]*?(?:</SYSTEM_MESSAGE>|$)`)
	localCommandCaveatRE    = regexp.MustCompile(`(?is)<local-command-caveat\b[^>]*>[\s\S]*?(?:</local-command-caveat>|$)`)
	localCommandStdoutRE    = regexp.MustCompile(`(?is)<local-command-stdout\b[^>]*>[\s\S]*?(?:</local-command-stdout>|$)`)
	localCommandStderrRE    = regexp.MustCompile(`(?is)<local-command-stderr\b[^>]*>[\s\S]*?(?:</local-command-stderr>|$)`)
	systemReminderRE        = regexp.MustCompile(`(?is)<system-reminder\b[^>]*>[\s\S]*?(?:</system-reminder>|$)`)
	taskNotificationRE      = regexp.MustCompile(`(?is)<task-notification\b[^>]*>[\s\S]*?(?:</task-notification>|$)`)
	environmentContextRE    = regexp.MustCompile(`(?is)<environment_context\b[^>]*>[\s\S]*?(?:</environment_context>|$)`)
	userInstructionsRE      = regexp.MustCompile(`(?is)<user_instructions\b[^>]*>[\s\S]*?(?:</user_instructions>|$)`)
	permissionsInstrRE      = regexp.MustCompile(`(?is)<permissions instructions\b[^>]*>[\s\S]*?(?:</permissions instructions>|$)`)
	collaborationModeRE     = regexp.MustCompile(`(?is)<collaboration_mode\b[^>]*>[\s\S]*?(?:</collaboration_mode>|$)`)
	ideWrapperRE            = regexp.MustCompile(`(?is)<ide_[a-z0-9_-]+\b[^>]*>[\s\S]*?(?:</ide_[a-z0-9_-]+>|$)`)
	claudeSkillPreambleRE   = regexp.MustCompile(`(?is)^\s*Base directory for this skill:\s+\S+[\s\S]*$`)
	commandNameRE           = regexp.MustCompile(`(?is)<command-name\b[^>]*>([\s\S]*?)(?:</command-name>|$)`)
	commandMessageRE        = regexp.MustCompile(`(?is)<command-message\b[^>]*>([\s\S]*?)(?:</command-message>|$)`)
	commandArgsRE           = regexp.MustCompile(`(?is)<command-args\b[^>]*>([\s\S]*?)(?:</command-args>|$)`)
	mdHeadingRE             = regexp.MustCompile(`(?m)^[ \t]*#{1,6}[ \t]+`)
	mdCodeFenceLangRE       = regexp.MustCompile("(?m)```[a-zA-Z0-9_+-]+(?:\\s+|$)")
	mdCodeFenceBareRE       = regexp.MustCompile("```")
	mdLinkRE                = regexp.MustCompile(`\[([^\[\]\n]+)\]\(([^()\s]+)\)`)
	mdDoubleCodeRE          = regexp.MustCompile("``([^`]+)``")
	mdInlineCodeRE          = regexp.MustCompile("`([^`]+)`")
	mdBoldRE                = regexp.MustCompile(`\*\*([^\s*/](?:[^*]*[^\s*])?)\*\*`)
	residualWrapperXMLTagRE = regexp.MustCompile(`(?i)</?(?:local-command-[a-z-]+|system-reminder|command-name|command-message|command-args|skill|task-notification|task-id|tool-use-id|output-file|user_request|additional_metadata|user_settings_change|ephemeral_message|system_message|plan|environment_context|user_instructions|permissions instructions|collaboration_mode|ide_[a-z0-9_-]+|truncated|br)\b[^>]*>`)
)

// cleanTurnText unwraps harness/IDE protocol wrappers without truncating length
// or stripping markdown backticks/`**`, so ScrubText always sees intact secrets.
func cleanTurnText(raw string) string {
	if raw == "" {
		return ""
	}
	if !strings.ContainsRune(raw, '<') {
		if claudeSkillPreambleRE.MatchString(raw) {
			return ""
		}
		return strings.TrimSpace(raw)
	}

	s := raw

	// Pi / OMP <skill name="...">...</skill> (including unclosed <skill> at chunk boundary).
	s = replaceSubmatch(piSkillBlockRE, s, func(sub string) string {
		if name := strings.TrimSpace(sub); name != "" {
			return " /skill:" + name + " "
		}
		return " "
	})

	// Codex <skill><name>...</name>...</skill> (including unclosed <skill>).
	s = replaceSubmatch(codexSkillBlockRE, s, func(sub string) string {
		if name := strings.TrimSpace(sub); name != "" {
			return " $" + name + " "
		}
		return " "
	})

	// Antigravity (agy) metadata/system wrappers & <USER_REQUEST> unwrapping.
	s = agySystemMessageRE.ReplaceAllString(s, " ")
	s = agyAdditionalMetaRE.ReplaceAllString(s, " ")
	s = agyUserSettingsRE.ReplaceAllString(s, " ")
	s = agyEphemeralMsgRE.ReplaceAllString(s, " ")
	s = replaceSubmatch(agyUserRequestRE, s, func(sub string) string {
		return " " + sub + " "
	})

	// Claude / Codex / IDE wrapper blocks.
	s = localCommandCaveatRE.ReplaceAllString(s, " ")
	s = localCommandStdoutRE.ReplaceAllString(s, " ")
	s = localCommandStderrRE.ReplaceAllString(s, " ")
	s = systemReminderRE.ReplaceAllString(s, " ")
	s = taskNotificationRE.ReplaceAllString(s, " ")
	s = environmentContextRE.ReplaceAllString(s, " ")
	s = userInstructionsRE.ReplaceAllString(s, " ")
	s = permissionsInstrRE.ReplaceAllString(s, " ")
	s = collaborationModeRE.ReplaceAllString(s, " ")
	s = ideWrapperRE.ReplaceAllString(s, " ")

	// Normalize Claude <command-name>, <command-message>, <command-args> into "/x y".
	s = normalizeCommandTags(s)

	// Strip residual unpaired wrapper tags only (preserving arbitrary prose angle brackets).
	s = residualWrapperXMLTagRE.ReplaceAllString(s, " ")

	// Strip Claude skill body preamble ("Base directory for this skill: ...").
	s = claudeSkillPreambleRE.ReplaceAllString(s, "")

	return strings.TrimSpace(s)
}

// CleanSnippet unwraps any remaining protocol wrappers idempotently, flattens
// markdown formatting, strips ANSI/control characters, collapses whitespace to
// a single line, and truncates to maxRunes runes. Callers must pass text that
// has already been scrubbed via ScrubText.
func CleanSnippet(scrubbed string, maxRunes int) string {
	if maxRunes <= 0 || scrubbed == "" {
		return ""
	}
	s := cleanTurnText(scrubbed)
	if s == "" {
		return ""
	}
	s = ansiEscapeRE.ReplaceAllString(s, "")
	s = mdHeadingRE.ReplaceAllString(s, "")
	s = mdCodeFenceLangRE.ReplaceAllString(s, " ")
	s = mdCodeFenceBareRE.ReplaceAllString(s, " ")
	s = mdLinkRE.ReplaceAllString(s, "$1")
	s = mdDoubleCodeRE.ReplaceAllString(s, "$1")
	s = mdInlineCodeRE.ReplaceAllString(s, "$1")
	s = mdBoldRE.ReplaceAllString(s, "$1")
	return collapseAndTruncateRunes(s, maxRunes)
}

// SanitizeTitle unwraps wrappers, flattens markdown, strips ANSI/control chars,
// collapses whitespace, and caps output at MaxTitleRunes runes. Callers must
// pass text already scrubbed via ScrubText.
func SanitizeTitle(scrubbed string) string {
	return CleanSnippet(scrubbed, MaxTitleRunes)
}

// SanitizeControlChars strips all ANSI escape sequences and non-printable C0/C1
// control runes (including \r, \n, \t, ESC, BEL, NUL) from untrusted text.
func SanitizeControlChars(raw string) string {
	if raw == "" {
		return ""
	}
	s := ansiEscapeRE.ReplaceAllString(raw, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || !unicode.IsPrint(r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// sanitizeTurnText strips ANSI escapes and unsafe control runes while preserving
// newlines, tabs, markdown headings, lists, and code blocks for ReadTurns output.
func sanitizeTurnText(raw string) string {
	if raw == "" {
		return ""
	}
	s := ansiEscapeRE.ReplaceAllString(raw, "")
	var b strings.Builder
	b.Grow(len(s))
	for _, r := range s {
		if r == '\n' || r == '\t' {
			b.WriteRune(r)
			continue
		}
		if r == '\r' {
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || !unicode.IsPrint(r) {
			continue
		}
		b.WriteRune(r)
	}
	return strings.TrimSpace(b.String())
}

// SanitizePath strips ANSI escapes and control runes from an untrusted path
// while preserving legitimate spaces, then normalizes with filepath.Clean.
// Returns "" if empty after sanitization.
func SanitizePath(raw string) string {
	cleaned := SanitizeControlChars(raw)
	if cleaned == "" {
		return ""
	}
	return filepath.Clean(cleaned)
}

// IsValidSessionID reports whether id is a safe single-segment ASCII session
// token of 1–128 bytes matching [a-zA-Z0-9._-]+, rejecting ".", "..", and
// leading "-".
func IsValidSessionID(id string) bool {
	if len(id) == 0 || len(id) > 128 || id == "." || id == ".." || id[0] == '-' {
		return false
	}
	for i := range len(id) {
		c := id[i]
		ok := (c >= 'a' && c <= 'z') ||
			(c >= 'A' && c <= 'Z') ||
			(c >= '0' && c <= '9') ||
			c == '.' || c == '_' || c == '-'
		if !ok {
			return false
		}
	}
	return true
}

func collapseAndTruncateRunes(s string, maxRunes int) string {
	var b strings.Builder
	b.Grow(min(len(s), maxRunes*2))
	prevSpace := true
	runes := 0
	for _, r := range s {
		if r == '\r' || r == '\n' || r == '\t' || unicode.IsSpace(r) {
			if !prevSpace && runes < maxRunes {
				b.WriteByte(' ')
				runes++
				prevSpace = true
			}
			continue
		}
		if r < 0x20 || r == 0x7f || (r >= 0x80 && r <= 0x9f) || !unicode.IsPrint(r) {
			continue
		}
		if runes >= maxRunes {
			break
		}
		b.WriteRune(r)
		runes++
		prevSpace = false
	}
	return strings.TrimSpace(b.String())
}

func replaceSubmatch(re *regexp.Regexp, s string, repl func(sub string) string) string {
	matches := re.FindAllStringSubmatchIndex(s, -1)
	if len(matches) == 0 {
		return s
	}
	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for _, m := range matches {
		b.WriteString(s[last:m[0]])
		sub := ""
		if len(m) >= 4 && m[2] >= 0 && m[3] >= 0 {
			sub = s[m[2]:m[3]]
		}
		b.WriteString(repl(sub))
		last = m[1]
	}
	b.WriteString(s[last:])
	return b.String()
}

func normalizeCommandTags(s string) string {
	if !containsFoldASCII(s, "<command-") {
		return s
	}
	nameMatches := commandNameRE.FindAllStringSubmatchIndex(s, -1)
	msgMatches := commandMessageRE.FindAllStringSubmatchIndex(s, -1)
	argMatches := commandArgsRE.FindAllStringSubmatchIndex(s, -1)
	if len(nameMatches) == 0 && len(msgMatches) == 0 && len(argMatches) == 0 {
		return s
	}

	firstSub := func(matches [][]int) string {
		for _, m := range matches {
			if len(m) >= 4 && m[2] >= 0 && m[3] >= 0 {
				if v := strings.TrimSpace(s[m[2]:m[3]]); v != "" {
					return v
				}
			}
		}
		return ""
	}
	cmd := firstSub(nameMatches)
	if cmd == "" {
		cmd = firstSub(msgMatches)
	}
	if cmd != "" && !strings.HasPrefix(cmd, "/") {
		cmd = "/" + cmd
	}
	args := firstSub(argMatches)
	var norm string
	switch {
	case cmd != "" && args != "":
		norm = cmd + " " + args
	case cmd != "":
		norm = cmd
	default:
		norm = args
	}

	type span struct{ start, end int }
	spans := make([]span, 0, len(nameMatches)+len(msgMatches)+len(argMatches))
	for _, m := range nameMatches {
		spans = append(spans, span{start: m[0], end: m[1]})
	}
	for _, m := range msgMatches {
		spans = append(spans, span{start: m[0], end: m[1]})
	}
	for _, m := range argMatches {
		spans = append(spans, span{start: m[0], end: m[1]})
	}
	slices.SortFunc(spans, func(a, b span) int {
		return cmp.Compare(a.start, b.start)
	})

	var b strings.Builder
	b.Grow(len(s))
	last := 0
	for i, sp := range spans {
		if sp.start < last {
			continue
		}
		b.WriteString(s[last:sp.start])
		if i == 0 && norm != "" {
			b.WriteByte(' ')
			b.WriteString(norm)
			b.WriteByte(' ')
		} else {
			b.WriteByte(' ')
		}
		last = sp.end
	}
	b.WriteString(s[last:])
	return b.String()
}

func containsFoldASCII(s, lowerNeedle string) bool {
	if len(lowerNeedle) == 0 || len(s) < len(lowerNeedle) {
		return false
	}
	first := lowerNeedle[0]
	firstUpper := first
	if first >= 'a' && first <= 'z' {
		firstUpper = first - ('a' - 'A')
	}
	limit := len(s) - len(lowerNeedle)
	for i := 0; i <= limit; i++ {
		c := s[i]
		if c != first && c != firstUpper {
			continue
		}
		if strings.EqualFold(s[i:i+len(lowerNeedle)], lowerNeedle) {
			return true
		}
	}
	return false
}

// isUUIDLike reports whether s matches canonical 8-4-4-4-12 hexadecimal UUID form.
func isUUIDLike(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := range len(s) {
		c := s[i]
		if i == 8 || i == 13 || i == 18 || i == 23 {
			if c != '-' {
				return false
			}
			continue
		}
		isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
		if !isHex {
			return false
		}
	}
	return true
}

// isHelperPrompt reports whether unwrapped user prose starts with one of aide's
// internal helper prompts.
func isHelperPrompt(clean string) bool {
	t := strings.TrimSpace(clean)
	return strings.HasPrefix(t, helperSandboxAdvisorPrompt) ||
		strings.HasPrefix(t, helperConvSearchPrompt)
}

// isSubagentPrompt reports whether unwrapped user prose starts with OpenCode's
// subagent preamble.
func isSubagentPrompt(clean string) bool {
	return strings.HasPrefix(strings.TrimSpace(clean), subagentSpawnedPrompt)
}

// isTrivialPingMessage reports whether a user turn is a throwaway greeting,
// lifecycle/setup slash command, vim quit token, bare shell path, or interrupt marker.
func isTrivialPingMessage(s string) bool {
	trimmed := strings.TrimSpace(s)
	if trimmed == "" {
		return true
	}
	lower := strings.ToLower(trimmed)
	switch lower {
	case "[request interrupted by user]",
		"[request interrupted by user for tool use]",
		"request interrupted by user":
		return true
	case "/bin/zsh", "/bin/bash", "/bin/sh",
		"/usr/bin/zsh", "/usr/bin/bash", "/usr/bin/fish",
		"/opt/homebrew/bin/zsh", "/opt/homebrew/bin/bash", "/opt/homebrew/bin/fish",
		"/run/current-system/sw/bin/zsh", "/run/current-system/sw/bin/bash",
		"zsh", "bash", "sh", "fish":
		return true
	case "/clear", "/model", "/compact", "/login", "/logout",
		"/status", "/cost", "/doctor", "/help", "/exit",
		"/quit", "/plugin", "/plugins", "/mcp", "/effort", "/resume",
		":q", ":q!", ":wq", ":wq!", ":x":
		return true
	}
	if strings.HasPrefix(trimmed, "/") {
		return false
	}
	cleaned := strings.TrimFunc(trimmed, func(r rune) bool {
		return unicode.IsPunct(r) || unicode.IsSpace(r)
	})
	switch strings.ToLower(cleaned) {
	case "hi", "hello", "hey", "yo", "test", "ping", "exit", "quit":
		return true
	default:
		return false
	}
}

type sessionTurnStats struct {
	userTurnCount      int
	assistantTurnCount int
	hasSubstantiveUser bool
	firstRawUser       string
}

func recordUserTurn(stats *sessionTurnStats, clean string) {
	if clean == "" {
		return
	}
	if stats.firstRawUser == "" {
		stats.firstRawUser = clean
	}
	stats.userTurnCount++
	if !isTrivialPingMessage(clean) {
		stats.hasSubstantiveUser = true
	}
}

func recordAssistantTurn(stats *sessionTurnStats, clean string) {
	if clean == "" {
		return
	}
	stats.assistantTurnCount++
}

// isExcludedSession applies ghost, trivial-ping, and internal helper exclusion
// rules for List (never called by LookupMeta).
func isExcludedSession(s Session, stats sessionTurnStats) bool {
	if isHelperPrompt(stats.firstRawUser) || isHelperPrompt(s.FirstUserSnippet) {
		return true
	}
	// Reject 0-turn ghost sessions unconditionally, even with an explicit title.
	if stats.userTurnCount == 0 && stats.assistantTurnCount == 0 {
		return true
	}
	// For 1–2 turn trivial-only sessions:
	// - always reject when assistantTurnCount == 0 (e.g. /clear forks inheriting customTitle)
	// - when assistantTurnCount > 0, reject unless ExplicitTitle is true and non-UUID/non-trivial.
	if stats.userTurnCount <= 2 && !stats.hasSubstantiveUser {
		if stats.assistantTurnCount == 0 {
			return true
		}
		if !s.ExplicitTitle {
			return true
		}
		t := strings.TrimSpace(s.Title)
		if t == "" || t == s.SessionID || isUUIDLike(t) || isTrivialPingMessage(t) {
			return true
		}
	}
	return false
}

func shouldReplaceFirstPrompt(current, candidate string) bool {
	if candidate == "" {
		return false
	}
	if current == "" {
		return true
	}
	return isTrivialPingMessage(current) && !isTrivialPingMessage(candidate)
}

func updateLastTurn(lastSnippet, lastRole *string, candidate, role string) {
	if candidate == "" {
		return
	}
	if *lastSnippet == "" || !isTrivialPingMessage(candidate) {
		*lastSnippet = candidate
		*lastRole = role
	}
}

type searchBodyBuilder struct {
	buf   strings.Builder
	runes int
	last  string
}

func searchBodyHeadCap(hasTail bool) int {
	if hasTail {
		return MaxSearchBodyRunes * 3 / 4
	}
	return MaxSearchBodyRunes
}

func (b *searchBodyBuilder) appendTurn(clean, firstPrompt string, maxRunes int) {
	if clean == "" || b.runes >= maxRunes || clean == firstPrompt || clean == b.last || isTrivialPingMessage(clean) {
		return
	}
	if b.buf.Len() > 0 {
		b.buf.WriteByte(' ')
		b.runes++
	}
	remaining := maxRunes - b.runes
	if remaining <= 0 {
		return
	}
	written := 0
	for _, r := range clean {
		if written >= remaining {
			break
		}
		b.buf.WriteRune(r)
		written++
	}
	b.runes += written
	b.last = clean
}

func (b *searchBodyBuilder) string() string {
	return b.buf.String()
}
