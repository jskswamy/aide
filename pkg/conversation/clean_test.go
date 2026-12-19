package conversation

import (
	"path/filepath"
	"strings"
	"testing"
)

func TestCleanTurnText_Wrappers(t *testing.T) {
	if got := cleanTurnText(""); got != "" {
		t.Fatalf("expected empty, got %q", got)
	}
	if got := cleanTurnText("Base directory for this skill: /tmp/foo\nrest"); got != "" {
		t.Fatalf("expected skill preamble stripped, got %q", got)
	}
	if got := cleanTurnText("plain `code` **bold**"); got != "plain `code` **bold**" {
		t.Fatalf("cleanTurnText must preserve markdown, got %q", got)
	}

	raw := strings.Join([]string{
		"The following is a <SYSTEM_MESSAGE> not sent by user.\n<SYSTEM_MESSAGE>\ninternal\n</SYSTEM_MESSAGE>",
		"<ADDITIONAL_METADATA>meta</ADDITIONAL_METADATA>",
		"<USER_SETTINGS_CHANGE>changed</USER_SETTINGS_CHANGE>",
		"<EPHEMERAL_MESSAGE>eph</EPHEMERAL_MESSAGE>",
		"<local-command-caveat>cav</local-command-caveat>",
		"<local-command-stdout>out</local-command-stdout>",
		"<local-command-stderr>err</local-command-stderr>",
		"<system-reminder>rem</system-reminder>",
		"<task-notification>tn</task-notification>",
		"<environment_context>env</environment_context>",
		"<user_instructions>ui</user_instructions>",
		"<permissions instructions>pi</permissions instructions>",
		"<collaboration_mode>cm</collaboration_mode>",
		"<ide_selection>sel</ide_selection>",
		"<USER_REQUEST>Fix `auth` bug</USER_REQUEST>",
	}, "\n")
	if got := cleanTurnText(raw); got != "Fix `auth` bug" {
		t.Errorf("cleanTurnText = %q, want %q", got, "Fix `auth` bug")
	}

	skillPi := `<skill name="review">body</skill> check diff`
	if got := cleanTurnText(skillPi); strings.Join(strings.Fields(got), " ") != "/skill:review check diff" {
		t.Errorf("pi skill = %q", got)
	}
	skillCodex := `<skill><name>deploy</name>body</skill>`
	if got := cleanTurnText(skillCodex); got != "$deploy" {
		t.Errorf("codex skill = %q", got)
	}
	cmd := `<command-name>model</command-name><command-message>ignored</command-message><command-args>sonnet</command-args>`
	if got := cleanTurnText(cmd); got != "/model sonnet" {
		t.Errorf("command tags = %q, want %q", got, "/model sonnet")
	}
	cmdMsgOnly := `<command-message>status</command-message>`
	if got := cleanTurnText(cmdMsgOnly); got != "/status" {
		t.Errorf("command message = %q, want %q", got, "/status")
	}
}

func TestCleanSnippetAndTitle(t *testing.T) {
	if got := CleanSnippet("hello", 0); got != "" {
		t.Errorf("expected empty for maxRunes=0, got %q", got)
	}
	if got := CleanSnippet("<system-reminder>only</system-reminder>", 40); got != "" {
		t.Errorf("expected empty for wrapper-only, got %q", got)
	}
	raw := "## Heading\nUse [docs](https://example.com) and `foo` or ``bar`` **bold**\n```go\nx := 1\n```"
	got := CleanSnippet(raw, 200)
	if got != "Heading Use docs and foo or bar bold x := 1" {
		t.Errorf("CleanSnippet = %q", got)
	}
	long := strings.Repeat("a", 250)
	if got := SanitizeTitle(long); len([]rune(got)) != MaxTitleRunes {
		t.Errorf("SanitizeTitle rune len = %d, want %d", len([]rune(got)), MaxTitleRunes)
	}
}

func TestSanitizers_ControlCharsTurnTextAndPath(t *testing.T) {
	raw := "\x1b[31mFix\x1b[0m \x1b]0;title\x07\tlogin\n\rbug\x00\x7f\u0085"
	if got := SanitizeControlChars(raw); got != "Fix loginbug" {
		t.Errorf("SanitizeControlChars = %q, want %q", got, "Fix loginbug")
	}
	turn := "\x1b[31m# Title\x1b[0m\n\t- item\r\n\x00end"
	if got := sanitizeTurnText(turn); got != "# Title\n\t- item\nend" {
		t.Errorf("sanitizeTurnText = %q", got)
	}
	if got := SanitizePath("/tmp/my dir\x1b[32m/bar/../baz\n"); got != filepath.Clean("/tmp/my dir/baz") {
		t.Errorf("SanitizePath = %q, want %q", got, filepath.Clean("/tmp/my dir/baz"))
	}
	if got := SanitizePath("\x00\n"); got != "" {
		t.Errorf("SanitizePath empty = %q, want empty", got)
	}
}

func TestIsValidSessionID(t *testing.T) {
	valid := []string{
		"a",
		"550e8400-e29b-41d4-a716-446655440000",
		"ses_abc123.XYZ",
		strings.Repeat("a", 128),
	}
	for _, id := range valid {
		if !IsValidSessionID(id) {
			t.Errorf("expected valid session id: %q", id)
		}
	}
	invalid := []string{
		"",
		".",
		"..",
		"-leading",
		"a/b",
		`a\b`,
		"has space",
		"bad\x00id",
		"café",
		strings.Repeat("a", 129),
	}
	for _, id := range invalid {
		if IsValidSessionID(id) {
			t.Errorf("expected invalid session id: %q", id)
		}
	}
}

func TestGhostTrivialAndHelperRules(t *testing.T) {
	if !isUUIDLike("550e8400-e29b-41d4-a716-446655440000") {
		t.Error("expected UUID match")
	}
	if isUUIDLike("not-a-uuid") || isUUIDLike("550e8400-e29b-41d4-a716-44665544000g") {
		t.Error("unexpected UUID match")
	}
	if !isHelperPrompt("You are the aide sandbox configuration advisor. Help me.") {
		t.Error("expected helper prompt match")
	}
	if !isSubagentPrompt("You are a subagent spawned by another session. Do X.") {
		t.Error("expected subagent prompt match")
	}
	for _, ping := range []string{"", "hi", "Hello!", "/clear", "/mcp", "/effort", ":q!", "/bin/zsh", "[Request interrupted by user]"} {
		if !isTrivialPingMessage(ping) {
			t.Errorf("expected trivial ping: %q", ping)
		}
	}
	if isTrivialPingMessage("/review src/main.go") || isTrivialPingMessage("Explain goroutines") {
		t.Error("substantive message misclassified as trivial")
	}

	// 0-turn ghost rejected even with explicit title.
	if !isExcludedSession(Session{SessionID: "s1", Title: "My Chat", ExplicitTitle: true}, sessionTurnStats{}) {
		t.Error("expected 0-turn ghost excluded")
	}
	// /clear fork with 0 assistant replies rejected even with explicit title.
	var clearFork sessionTurnStats
	recordUserTurn(&clearFork, "/clear")
	if !isExcludedSession(Session{SessionID: "s1", Title: "Renamed", ExplicitTitle: true}, clearFork) {
		t.Error("expected 0-assistant trivial session excluded")
	}
	// 1-turn trivial ping with assistant reply rejected if auto-titled.
	recordAssistantTurn(&clearFork, "cleared")
	if !isExcludedSession(Session{SessionID: "s1", Title: "Auto Title", ExplicitTitle: false}, clearFork) {
		t.Error("expected auto-titled 1-turn ping excluded")
	}
	// 1-turn trivial ping with assistant reply rescued by non-UUID, non-trivial ExplicitTitle.
	if isExcludedSession(Session{SessionID: "s1", Title: "Important Notes", ExplicitTitle: true}, clearFork) {
		t.Error("expected explicit non-trivial titled session with reply accepted")
	}
	// UUID explicit title does NOT rescue trivial ping.
	if !isExcludedSession(Session{SessionID: "s1", Title: "550e8400-e29b-41d4-a716-446655440000", ExplicitTitle: true}, clearFork) {
		t.Error("expected UUID-titled trivial ping excluded")
	}
	// Helper prompt excluded even with substantive turns.
	var helper sessionTurnStats
	recordUserTurn(&helper, helperConvSearchPrompt+" query")
	recordAssistantTurn(&helper, "result")
	if !isExcludedSession(Session{SessionID: "s1", Title: "Helper", ExplicitTitle: true}, helper) {
		t.Error("expected helper prompt session excluded")
	}

	if !shouldReplaceFirstPrompt("/mcp", "Fix bug") || shouldReplaceFirstPrompt("Fix bug", "Other") {
		t.Error("shouldReplaceFirstPrompt mismatch")
	}
	var lastSnip, lastRole string
	updateLastTurn(&lastSnip, &lastRole, "Substantive reply", RoleAssistant)
	updateLastTurn(&lastSnip, &lastRole, "hi", RoleUser)
	if lastSnip != "Substantive reply" || lastRole != RoleAssistant {
		t.Errorf("updateLastTurn overwritten by ping: %q %q", lastSnip, lastRole)
	}

	var b searchBodyBuilder
	capRunes := searchBodyHeadCap(true)
	if capRunes != MaxSearchBodyRunes*3/4 || searchBodyHeadCap(false) != MaxSearchBodyRunes {
		t.Error("searchBodyHeadCap mismatch")
	}
	b.appendTurn("first", "first", 10)
	b.appendTurn("hi", "first", 10)
	b.appendTurn("abcdef", "first", 10)
	b.appendTurn("abcdef", "first", 10)
	b.appendTurn("123456", "first", 10)
	if got := b.string(); got != "abcdef 123" {
		t.Errorf("searchBodyBuilder = %q, want %q", got, "abcdef 123")
	}
}
