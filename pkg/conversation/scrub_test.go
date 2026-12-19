package conversation

import (
	"strings"
	"testing"
)

func TestScrubText_RegexAndExactSecrets(t *testing.T) {
	if got := ScrubText("", []string{"secret-value-123"}); got != "" {
		t.Fatalf("expected empty output, got %q", got)
	}
	exact := []string{
		"short7!", // < MinExactSecretLen (8), must not be scrubbed
		"my-super-secret-value",
		"my-super-secret", // shorter prefix must not split longer secret
	}
	in := strings.Join([]string{
		"short7!",
		"exact=my-super-secret-value",
		"Authorization: Bearer abcdefghijklmnop1234",
		"anthropic=sk-ant-api03-1234567890abcdef",
		"openai=sk-1234567890abcdefghijkl",
		"google=AIzaSyA1234567890abcdefghijklmno123456",
		"github=ghp_1234567890abcdefghijkl",
		"ghfine=github_pat_1234567890abcdefghijkl",
		"gitlab=glpat-1234567890abcdefghijkl",
		"slack=xoxb-1234567890-abcdef",
		"vault=hvs.1234567890abcdef",
		"npm=npm_1234567890abcdefghijkl",
		"url=https://user:pass1234@example.com/repo",
		"aws=AKIAIOSFODNN7EXAMPLE",
		"age=AGE-SECRET-KEY-1QYQSPQ9Q8Q7Q6Q5Q4Q3",
		"jwt=eyJhbGciOiJIUzI1NiJ9.eyJzdWIiOiIxMjM0NTY3ODkwIn0.abcdefghijklmno",
		"-----BEGIN " + "RSA PRIVATE KEY-----\nabc\n-----END " + "RSA PRIVATE KEY-----",
	}, "\n")

	got := ScrubText(in, exact)
	if !strings.Contains(got, "short7!") {
		t.Errorf("short secret (< MinExactSecretLen) was unexpectedly scrubbed: %q", got)
	}
	for _, leaked := range []string{
		"my-super-secret-value",
		"abcdefghijklmnop1234",
		"sk-ant-api03-1234567890abcdef",
		"sk-1234567890abcdefghijkl",
		"AIzaSyA1234567890abcdefghijklmno123456",
		"ghp_1234567890abcdefghijkl",
		"github_pat_1234567890abcdefghijkl",
		"glpat-1234567890abcdefghijkl",
		"xoxb-1234567890-abcdef",
		"hvs.1234567890abcdef",
		"npm_1234567890abcdefghijkl",
		"user:pass1234",
		"AKIAIOSFODNN7EXAMPLE",
		"AGE-SECRET-KEY-1QYQSPQ9Q8Q7Q6Q5Q4Q3",
		"eyJhbGciOiJIUzI1NiJ9",
		"BEGIN " + "RSA PRIVATE KEY",
	} {
		if strings.Contains(got, leaked) {
			t.Errorf("secret %q leaked in scrubbed output:\n%s", leaked, got)
		}
	}
	if strings.Contains(got, RedactedPlaceholder+"-value") {
		t.Errorf("shorter prefix split longer secret:\n%s", got)
	}
	if !strings.Contains(got, "Authorization: Bearer "+RedactedPlaceholder) {
		t.Errorf("expected Bearer prefix preserved, got:\n%s", got)
	}
	if !strings.Contains(got, "https://"+RedactedPlaceholder+"@example.com/repo") {
		t.Errorf("expected credential URL host preserved, got:\n%s", got)
	}
}

func TestScrubBeforeTruncate_StraddlesBoundaryAndMarkdown(t *testing.T) {
	exact := "tok`mid**end-secret-99"
	for _, boundary := range []int{MaxTitleRunes, MaxSnippetRunes} {
		prefix := strings.Repeat("x", boundary-6)
		raw := prefix + " " + exact + " trailing"
		scrubbed := ScrubText(cleanTurnText(raw), []string{exact, "tok`mid"})
		shaped := CleanSnippet(scrubbed, boundary)
		if strings.Contains(shaped, "tok") || strings.Contains(shaped, "secret-99") {
			t.Errorf("boundary %d leaked part of secret: %q", boundary, shaped)
		}
	}
	// API key straddling rune 360.
	raw := strings.Repeat("a", MaxSnippetRunes-8) + " sk-ant-api03-1234567890abcdef9999"
	shaped := CleanSnippet(ScrubText(cleanTurnText(raw), nil), MaxSnippetRunes)
	if strings.Contains(shaped, "sk-ant-") {
		t.Errorf("API key prefix leaked at snippet boundary: %q", shaped)
	}
}
