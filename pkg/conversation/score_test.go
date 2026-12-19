package conversation

import (
	"strings"
	"testing"
	"time"
)

func TestScoreAndFilter_RankingAndBlank(t *testing.T) {
	t0 := time.Date(2026, 12, 1, 10, 0, 0, 0, time.UTC)
	sessions := []Session{
		{SessionID: "body", Harness: "claude", Workspace: "/work/other", Title: "Misc", SearchBody: "deep kubernetes rollout notes", UpdatedAt: t0},
		{SessionID: "snip", Harness: "pi", Workspace: "/work/other", Title: "Misc", FirstUserSnippet: "debug kubernetes deployment", UpdatedAt: t0},
		{SessionID: "ws", Harness: "omp", Workspace: "/work/kubernetes", Title: "Misc", UpdatedAt: t0},
		{SessionID: "title", Harness: "agy", Workspace: "/work/other", Title: "Kubernetes migration plan", UpdatedAt: t0},
	}

	// Blank query returns unchanged slice.
	if got := Filter(sessions, "   "); len(got) != len(sessions) || got[0].SessionID != "body" {
		t.Fatalf("blank Filter should return unchanged slice, got %+v", got)
	}
	blankScored := Score(sessions, "")
	if len(blankScored) != len(sessions) || blankScored[0].Score != 0 {
		t.Fatalf("blank Score unexpected: %+v", blankScored)
	}

	scored := Score(sessions, "kubernetes")
	if len(scored) != 4 {
		t.Fatalf("expected 4 matches, got %d", len(scored))
	}
	wantOrder := []string{"title", "ws", "snip", "body"}
	for i, want := range wantOrder {
		if scored[i].Session.SessionID != want {
			t.Errorf("rank %d = %s, want %s (scores=%+v)", i, scored[i].Session.SessionID, want, scored)
		}
	}
	if scored[3].MatchExcerpt == "" {
		t.Error("expected MatchExcerpt populated for body-only match")
	}

	filtered := Filter(sessions, "kubernetes")
	if len(filtered) != 4 || filtered[0].SessionID != "title" {
		t.Errorf("Filter mismatch: %+v", filtered)
	}
}

func TestScore_TypoMultiTokenAndExcerpt(t *testing.T) {
	longBody := strings.Repeat("alpha beta gamma ", 20) + "targettoken " + strings.Repeat("delta epsilon ", 20)
	sessions := []Session{
		{SessionID: "typo", Harness: "claude", Title: "Refactoring auth middleware", Workspace: "/work/app"},
		{SessionID: "unicode", Harness: "claude", Title: "résumé parser", Workspace: "/work/app"},
		{SessionID: "bodylong", Harness: "codex", Title: "Notes", SearchBody: longBody},
		{SessionID: "phrase", Harness: "claude", Title: "auth flow review", Workspace: "/work/auth-flow"},
	}

	// 1-edit transposition/substitution on >= 5 rune token.
	typo := Score(sessions, "midleware")
	if len(typo) != 1 || typo[0].Session.SessionID != "typo" {
		t.Errorf("expected typo match for midleware, got %+v", typo)
	}
	if !withinOneEdit("résuem", "résume") || !withinOneEdit("réusmé", "résumé") || withinOneEdit("abc", "abd") {
		t.Error("withinOneEdit edge case mismatch")
	}

	// Multi-token exact phrase beats separate match.
	multi := Score(sessions, "auth flow")
	if len(multi) == 0 || multi[0].Session.SessionID != "phrase" {
		t.Errorf("expected phrase match first, got %+v", multi)
	}

	// Long SearchBody excerpt includes ellipses and token.
	body := Score(sessions, "targettoken")
	if len(body) != 1 {
		t.Fatalf("expected 1 body match, got %d", len(body))
	}
	if !strings.Contains(body[0].MatchExcerpt, "targettoken") || !strings.HasPrefix(body[0].MatchExcerpt, "…") {
		t.Errorf("unexpected MatchExcerpt: %q", body[0].MatchExcerpt)
	}
}
