package seatbelt

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPath_Directory(t *testing.T) {
	dir := t.TempDir()
	got := Path(dir)
	want := `(subpath "` + dir + `")`
	if got != want {
		t.Errorf("Path(%q) = %q, want %q", dir, got, want)
	}
}

func TestPath_File(t *testing.T) {
	dir := t.TempDir()
	f := filepath.Join(dir, "test.txt")
	if err := os.WriteFile(f, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	got := Path(f)
	want := `(literal "` + f + `")`
	if got != want {
		t.Errorf("Path(%q) = %q, want %q", f, got, want)
	}
}

func TestHomeSubpath(t *testing.T) {
	got := HomeSubpath("/home/user", ".config/gh")
	want := `(subpath "/home/user/.config/gh")`
	if got != want {
		t.Errorf("HomeSubpath = %q, want %q", got, want)
	}
}

func TestHomeLiteral(t *testing.T) {
	got := HomeLiteral("/home/user", ".bashrc")
	want := `(literal "/home/user/.bashrc")`
	if got != want {
		t.Errorf("HomeLiteral = %q, want %q", got, want)
	}
}

func TestHomePrefix(t *testing.T) {
	got := HomePrefix("/home/user", ".config/")
	want := `(prefix "/home/user/.config")`
	if got != want {
		t.Errorf("HomePrefix = %q, want %q", got, want)
	}
}

func TestExpandGlobs_NoGlob(t *testing.T) {
	got := ExpandGlobs([]string{"/tmp/foo"})
	if len(got) != 1 || got[0] != "/tmp/foo" {
		t.Errorf("expected [/tmp/foo], got %v", got)
	}
}

func TestExpandGlobs_WithGlob(t *testing.T) {
	dir := t.TempDir()
	// Create some files matching a glob pattern
	for _, name := range []string{"a.txt", "b.txt", "c.log"} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
	}

	patterns := []string{
		filepath.Join(dir, "*.txt"),
		"/some/literal/path",
	}
	got := ExpandGlobs(patterns)

	// Should have 2 expanded txt files + 1 literal path
	if len(got) != 3 {
		t.Fatalf("expected 3 results, got %d: %v", len(got), got)
	}
	if got[len(got)-1] != "/some/literal/path" {
		t.Errorf("last entry should be literal path, got %q", got[len(got)-1])
	}
}

func TestExpandGlobs_NoMatch(t *testing.T) {
	dir := t.TempDir()
	// Glob that matches nothing
	got := ExpandGlobs([]string{filepath.Join(dir, "*.xyz")})
	if len(got) != 0 {
		t.Errorf("expected empty result for non-matching glob, got %v", got)
	}
}

func TestExpandGlobs_Nil(t *testing.T) {
	got := ExpandGlobs(nil)
	if len(got) != 0 {
		t.Errorf("expected empty result for nil input, got %v", got)
	}
}

func TestPathPrimitives(t *testing.T) {
	if got := ExpandHome("~/foo/", "/Users/alice"); got != "/Users/alice/foo/" {
		t.Errorf("ExpandHome(~/foo/) = %q, want /Users/alice/foo/", got)
	}
	if got := ExpandHome("~", "/Users/alice"); got != "/Users/alice" {
		t.Errorf("ExpandHome(~) = %q, want /Users/alice", got)
	}
	if got := ExpandHome("/abs/path", "/Users/alice"); got != "/abs/path" {
		t.Errorf("ExpandHome(/abs/path) = %q, want /abs/path", got)
	}
	if got := ExpandHome("~/foo", ""); got == "~/foo" {
		t.Errorf("ExpandHome(~/foo, empty home) = %q, expected expansion via UserHomeDir", got)
	}
	if got := ResolveOrSelf("/nonexistent/seatbelt/path/xyz"); got != "/nonexistent/seatbelt/path/xyz" {
		t.Errorf("ResolveOrSelf(nonexistent) = %q, want unchanged", got)
	}
	if !IsUnderDir("/Users/alice", "/Users/alice") {
		t.Error("expected /Users/alice under /Users/alice")
	}
	if !IsUnderDir("/Users/alice/sub", "/Users/alice") {
		t.Error("expected /Users/alice/sub under /Users/alice")
	}
	if IsUnderDir("/Users/alice-other", "/Users/alice") {
		t.Error("expected /Users/alice-other not under /Users/alice")
	}

	home := ResolveOrSelf(t.TempDir())
	realDir := filepath.Join(home, "real")
	if err := os.MkdirAll(realDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if resolved, changed, underHome := ResolveWidening(realDir, home); changed || !underHome || resolved != realDir {
		t.Errorf("ResolveWidening(realDir) = (%q, %v, %v), want (%q, false, true)", resolved, changed, underHome, realDir)
	}
	linkDir := filepath.Join(home, "link")
	if err := os.Symlink(realDir, linkDir); err != nil {
		t.Fatal(err)
	}
	resolved, changed, underHome := ResolveWidening(linkDir, home)
	if !changed || !underHome || resolved != realDir {
		t.Errorf("ResolveWidening = (%q, %v, %v), want (%q, true, true)", resolved, changed, underHome, realDir)
	}

	missingUnderLink := filepath.Join(linkDir, "sub", "missing.yaml")
	if got := ResolveNearest(missingUnderLink); got != filepath.Join(realDir, "sub", "missing.yaml") {
		t.Errorf("ResolveNearest(%q) = %q, want %q", missingUnderLink, got, filepath.Join(realDir, "sub", "missing.yaml"))
	}
	if got := ResolveNearest("/nonexistent/root/missing.yaml"); got != "/nonexistent/root/missing.yaml" {
		t.Errorf("ResolveNearest(nonexistent) = %q", got)
	}

	if base, ok := SplitSubtreePath(missingUnderLink + "/"); !ok || base != missingUnderLink {
		t.Errorf("SplitSubtreePath(trailing slash) = (%q, %v), want (%q, true)", base, ok, missingUnderLink)
	}
	if base, ok := SplitSubtreePath(missingUnderLink + "/**"); !ok || base != missingUnderLink {
		t.Errorf("SplitSubtreePath(/**) = (%q, %v), want (%q, true)", base, ok, missingUnderLink)
	}
	if _, ok := SplitSubtreePath("/"); ok {
		t.Error("SplitSubtreePath(/) should be false")
	}
	if _, ok := SplitSubtreePath("/**"); ok {
		t.Error("SplitSubtreePath(/**) should be false")
	}
	wantSubpath := `(subpath "` + filepath.Join(realDir, "sub", "missing.yaml") + `")`
	if got := Path(missingUnderLink + "/"); got != wantSubpath {
		t.Errorf("Path(trailing /) = %q, want %q", got, wantSubpath)
	}
	if got := Path(missingUnderLink + "/**"); got != wantSubpath {
		t.Errorf("Path(/**) = %q, want %q", got, wantSubpath)
	}
	expanded := ExpandGlobs([]string{missingUnderLink + "/**"})
	if len(expanded) != 1 || expanded[0] != missingUnderLink+"/**" {
		t.Errorf("ExpandGlobs(/**) = %v, want preserved subtree pattern", expanded)
	}
}

func TestQuoteSBPL_AndEscaping(t *testing.T) {
	if q, ok := QuoteSBPL(`/tmp/a"b\c`); !ok || q != `"/tmp/a\"b\\c"` {
		t.Errorf(`QuoteSBPL(quote+backslash) = (%q, %v), want ("\"/tmp/a\\\"b\\\\c\"", true)`, q, ok)
	}
	if q, ok := QuoteSBPL("/tmp/café"); !ok || q != `"/tmp/café"` {
		t.Errorf("QuoteSBPL(utf8) = (%q, %v), want preserved UTF-8", q, ok)
	}
	for _, bad := range []string{"/tmp/a\x00b", "/tmp/a\rb", "/tmp/a\nb"} {
		if q, ok := QuoteSBPL(bad); ok || q != "" {
			t.Errorf("QuoteSBPL(%q) = (%q, %v), want (\"\", false)", bad, q, ok)
		}
		if got := Path(bad); got != "" {
			t.Errorf("Path(%q) = %q, want empty", bad, got)
		}
		if got := Path(bad + "/"); got != "" {
			t.Errorf("Path(%q) = %q, want empty", bad+"/", got)
		}
		if got := HomeSubpath(bad, ".ssh"); got != "" {
			t.Errorf("HomeSubpath(%q) = %q, want empty", bad, got)
		}
		if got := HomeLiteral("/home/user", bad); got != "" {
			t.Errorf("HomeLiteral(%q) = %q, want empty", bad, got)
		}
		if got := HomePrefix("/home/user", bad); got != "" {
			t.Errorf("HomePrefix(%q) = %q, want empty", bad, got)
		}
		for _, r := range []Rule{
			AllowSubpath(bad, "file-read*"),
			DenySubpath(bad, "file-write*"),
			AllowLiteral(bad, "file-read*"),
			DenyLiteral(bad, "file-read-data"),
		} {
			if s := r.String(); s != "" {
				t.Errorf("rule builder for %q emitted %q, want empty", bad, s)
			}
		}
	}

	dir := t.TempDir()
	quotedFile := filepath.Join(dir, `evil"name\here`)
	if err := os.WriteFile(quotedFile, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	gotPath := Path(quotedFile)
	if !strings.Contains(gotPath, `evil\"name\\here`) {
		t.Errorf("Path(%q) = %q, expected escaped quote and backslash", quotedFile, gotPath)
	}
	gotSub := Path(filepath.Join(dir, `sub"dir`) + "/")
	if !strings.Contains(gotSub, `sub\"dir`) {
		t.Errorf("Path(subtree with quote) = %q, expected escaped quote", gotSub)
	}
	if gotHome := HomeSubpath(`/home/al"ice`, `sub\dir`); gotHome != `(subpath "/home/al\"ice/sub\\dir")` {
		t.Errorf("HomeSubpath escaped = %q", gotHome)
	}
}

func TestSplitSubtreePath_EdgeCases(t *testing.T) {
	if base, ok := SplitSubtreePath("/tmp/work/**/"); !ok || base != "/tmp/work" {
		t.Errorf("SplitSubtreePath(/tmp/work/**/) = (%q, %v), want (/tmp/work, true)", base, ok)
	}
	if base, ok := SplitSubtreePath("~/work/**/"); !ok || base != "~/work" {
		t.Errorf("SplitSubtreePath(~/work/**/) = (%q, %v), want (~/work, true)", base, ok)
	}
	for _, rootLike := range []string{"/", "/**", "/**/", "//**"} {
		if base, ok := SplitSubtreePath(rootLike); ok || base != "" {
			t.Errorf("SplitSubtreePath(%q) = (%q, %v), want (\"\", false)", rootLike, base, ok)
		}
	}
}
