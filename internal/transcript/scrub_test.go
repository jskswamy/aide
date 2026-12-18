package transcript

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestScrubText_RegexAndExactSecrets(t *testing.T) {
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
		"github=ghp_1234567890abcdefghijkl",
		"url=https://user:pass1234@example.com/repo",
		"aws=AKIAIOSFODNN7EXAMPLE",
		"age=AGE-SECRET-KEY-1QYQSPQ9Q8Q7Q6Q5Q4Q3",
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
		"ghp_1234567890abcdefghijkl",
		"user:pass1234",
		"AKIAIOSFODNN7EXAMPLE",
		"AGE-SECRET-KEY-1QYQSPQ9Q8Q7Q6Q5Q4Q3",
	} {
		if strings.Contains(got, leaked) {
			t.Errorf("secret %q leaked in scrubbed output:\n%s", leaked, got)
		}
	}
	if !strings.Contains(got, "Authorization: Bearer "+RedactedPlaceholder) {
		t.Errorf("expected Bearer prefix preserved, got:\n%s", got)
	}
	if !strings.Contains(got, "https://"+RedactedPlaceholder+"@example.com/repo") {
		t.Errorf("expected credential URL host preserved, got:\n%s", got)
	}
}

func TestSanitizers_StripANSIAndControlChars(t *testing.T) {
	raw := "\x1b[31mFix\x1b[0m \x1b]0;title\x07\tlogin\n\rbug\x00\x7f"
	if got := SanitizeControlChars(raw); got != "Fix  loginbug" {
		t.Errorf("SanitizeControlChars = %q, want %q", got, "Fix  loginbug")
	}
	if got := SanitizeTitle(raw); got != "Fix login bug" {
		t.Errorf("SanitizeTitle = %q, want %q", got, "Fix login bug")
	}
	long := strings.Repeat("a", 200)
	if got := SanitizeTitle(long); len([]rune(got)) != MaxTitleRunes {
		t.Errorf("SanitizeTitle rune len = %d, want %d", len([]rune(got)), MaxTitleRunes)
	}
	if got := SanitizeSnippet(long, 32); len([]rune(got)) != 32 {
		t.Errorf("SanitizeSnippet rune len = %d, want 32", len([]rune(got)))
	}
	if got := SanitizePath("/tmp/foo\x1b[32m/bar/../baz\n"); got != filepath.Clean("/tmp/foo/baz") {
		t.Errorf("SanitizePath = %q, want %q", got, filepath.Clean("/tmp/foo/baz"))
	}
}

func TestOpenRegularInRoot_RegularAndSymlinkRefusal(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ok.jsonl"), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(dir, "ok.jsonl"), filepath.Join(dir, "link.jsonl")); err != nil {
		t.Fatal(err)
	}

	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	f, info, err := OpenRegularInRoot(root, "ok.jsonl")
	if err != nil {
		t.Fatalf("OpenRegularInRoot(ok.jsonl) unexpected error: %v", err)
	}
	_ = f.Close()
	if !info.Mode().IsRegular() || info.Size() != 3 {
		t.Errorf("unexpected FileInfo: mode=%v size=%d", info.Mode(), info.Size())
	}

	if f2, _, err := OpenRegularInRoot(root, "link.jsonl"); err == nil {
		_ = f2.Close()
		t.Fatal("OpenRegularInRoot(link.jsonl) succeeded; want symlink refusal")
	}
}
