package ui

import "testing"

func TestProvenanceTag(t *testing.T) {
	cases := []struct {
		reason string
		want   string
	}{
		{"consent:granted", "detected"},
		{"consent:stable", "detected"},
		{"yaml-pin", "pinned"},
		{"cli-override", "--variant"},
		{"default:no-evidence", "default"},
		{"default:declined", "default"},
		{"default:skipped", "default"},
		{"default:non-interactive", "default"},
		{"unknown-reason", ""},
		{"", ""},
	}
	for _, tc := range cases {
		t.Run(tc.reason, func(t *testing.T) {
			got := ProvenanceTag(tc.reason)
			if got != tc.want {
				t.Errorf("ProvenanceTag(%q) = %q; want %q", tc.reason, got, tc.want)
			}
		})
	}
}

func TestSanitizeIcon(t *testing.T) {
	tests := []struct {
		input string
		want  string
	}{
		{"🤖", "🤖"},                    // normal emoji: pass through
		{"💼", "💼"},                    // normal emoji: pass through
		{"\x1b[2J", "[2J"},            // ANSI clear screen: ESC stripped, leaving [2J
		{"🤖\n fake warning", "🤖 fa"},  // newline injection: stripped, then capped at 4
		{"abc\x00def", "abcd"},        // null byte stripped, capped at 4
		{"12345", "1234"},             // capped at 4 runes
		{"", ""},                      // empty: pass through
		{"\x1b]0;hacked\x07", "]0;h"}, // terminal title escape: ESC/BEL stripped, capped at 4
	}
	for _, tt := range tests {
		t.Run(tt.input, func(t *testing.T) {
			got := SanitizeIcon(tt.input)
			if got != tt.want {
				t.Errorf("SanitizeIcon(%q) = %q, want %q", tt.input, got, tt.want)
			}
		})
	}
}

func TestCredentialSummary(t *testing.T) {
	t.Run("login auth mode", func(t *testing.T) {
		got := CredentialSummary([]CredentialInfo{{Name: "github", Env: []string{"GITHUB_TOKEN"}}}, "login")
		want := "native login (no API keys)"
		if got != want {
			t.Errorf("CredentialSummary(login) = %q; want %q", got, want)
		}
	})

	t.Run("mixed credentials omits gateway", func(t *testing.T) {
		creds := []CredentialInfo{
			{Name: "github", Env: []string{"GITHUB_TOKEN"}},
			{Name: "corp", URL: "https://gw.example", Env: []string{"CORP_KEY"}},
			{Name: "gw", IsGateway: true, Env: []string{"ANTHROPIC_AUTH_TOKEN"}},
		}
		got := CredentialSummary(creds, "")
		want := "github (GITHUB_TOKEN), corp → https://gw.example (CORP_KEY)"
		if got != want {
			t.Errorf("CredentialSummary(mixed) = %q; want %q", got, want)
		}
	})

	t.Run("credential without env", func(t *testing.T) {
		got := CredentialSummary([]CredentialInfo{{Name: "plain"}}, "api")
		if got != "plain" {
			t.Errorf("CredentialSummary(no env) = %q; want %q", got, "plain")
		}
	})

	t.Run("source labels", func(t *testing.T) {
		cases := []struct {
			source  string
			profile string
			want    string
		}{
			{"flag", "work", "--gateway"},
			{"repo", "work", "repo preference"},
			{"profile", "work", "profile work"},
			{"picker", "work", "picked at launch"},
			{"no-candidates", "work", "no gateways marked"},
			{"custom", "work", "custom"},
		}
		for _, tc := range cases {
			if got := SourceLabel(tc.source, tc.profile); got != tc.want {
				t.Errorf("SourceLabel(%q, %q) = %q; want %q", tc.source, tc.profile, got, tc.want)
			}
		}
	})
}
