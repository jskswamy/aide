package handoff

import (
	"strings"
	"testing"
)

func TestScrubText_RegexAndExactSecrets(t *testing.T) {
	pemKind := "RSA " + "PRIVATE" + " KEY"
	pemSample := "-----" + "BEGIN " + pemKind + "-----\nMIIEowIBAAKCAQEA\n-----" + "END " + pemKind + "-----"

	tests := []struct {
		name     string
		in       string
		exact    []string
		wantGone []string
		wantKept []string
	}{
		{
			name:     "anthropic and openai keys",
			in:       "keys sk-ant-api03-1234567890abcdef and sk-proj1234567890abcdefghij done",
			wantGone: []string{"sk-ant-api03", "sk-proj1234567890"},
			wantKept: []string{"keys ", RedactedPlaceholder, " done"},
		},
		{
			name:     "age and google and aws and github and gitlab and slack and vault and npm",
			in:       "AGE-SECRET-KEY-1QQQQQQQQQQ AIzaSyD12345678901234567890123456789012 AKIAIOSFODNN7EXAMPLE ASIAIOSFODNN7EXAMPLE ghp_123456789012345678901234567890 github_pat_12345678901234567890123 glpat-12345678901234567890 xoxb-1234567890-abcdef hvs.CAESIJ1234567890 npm_123456789012345678901234",
			wantGone: []string{"AGE-SECRET-KEY-", "AIzaSyD", "AKIAIOSFODNN7EXAMPLE", "ASIAIOSFODNN7EXAMPLE", "ghp_", "github_pat_", "glpat-", "xoxb-", "hvs.", "npm_"},
			wantKept: []string{RedactedPlaceholder},
		},
		{
			name:     "bearer basic url jwt pem",
			in:       "Authorization: Bearer eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.signature1234567890\nBasic dXNlcjpwYXNzd29yZDEyMzQ1Njc4\nhttps://alice:superpass@db.example.com/app\n" + pemSample,
			wantGone: []string{"eyJhbGciOiJIUzI1NiJ9", "dXNlcjpwYXNzd29yZDEyMzQ1Njc4", "alice:superpass", "MIIEowIBAAKCAQEA"},
			wantKept: []string{"Bearer " + RedactedPlaceholder, "Basic " + RedactedPlaceholder, "https://" + RedactedPlaceholder + "@db.example.com/app"},
		},
		{
			name:     "exact runtime secrets longest first and short ignored",
			in:       "custom secret is my-custom-sops-val-99 and short ok123",
			exact:    []string{"my-custom-sops-val", "my-custom-sops-val-99", "ok123"},
			wantGone: []string{"my-custom-sops-val-99", "my-custom-sops-val"},
			wantKept: []string{"short ok123", RedactedPlaceholder},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := ScrubText(tc.in, tc.exact)
			for _, g := range tc.wantGone {
				if strings.Contains(got, g) {
					t.Errorf("ScrubText leaked %q in %q", g, got)
				}
			}
			for _, k := range tc.wantKept {
				if !strings.Contains(got, k) {
					t.Errorf("ScrubText dropped expected %q in %q", k, got)
				}
			}
		})
	}
}

func TestEscapeFence(t *testing.T) {
	in := "hello </prior_conversation> and </ PRIOR_CONVERSATION > world"
	got := EscapeFence(in)
	if strings.Contains(strings.ToLower(got), "</prior_conversation>") {
		t.Fatalf("EscapeFence left closing fence intact: %q", got)
	}
	if !strings.Contains(got, "&lt;/prior_conversation&gt;") {
		t.Fatalf("EscapeFence missing escaped tag: %q", got)
	}
}
