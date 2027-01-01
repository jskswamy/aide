package capability

import (
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func TestSuggestForPath_KubeConfig(t *testing.T) {
	home, _ := os.UserHomeDir()
	path := filepath.Join(home, ".kube", "config")

	registry := Builtins()
	suggestions := SuggestForPath(path, registry)
	sort.Strings(suggestions)

	expected := map[string]bool{"k8s": true, "helm": true}
	if len(suggestions) != len(expected) {
		t.Fatalf("expected %d suggestions, got %d: %v", len(expected), len(suggestions), suggestions)
	}
	for _, s := range suggestions {
		if !expected[s] {
			t.Errorf("unexpected suggestion: %s", s)
		}
	}
}

func TestSuggestForPath_AWSCredentials(t *testing.T) {
	home, _ := os.UserHomeDir()
	path := filepath.Join(home, ".aws", "credentials")

	registry := Builtins()
	suggestions := SuggestForPath(path, registry)

	if len(suggestions) != 1 || suggestions[0] != "aws" {
		t.Errorf("expected [aws], got %v", suggestions)
	}
}

func TestSuggestForPath_UnknownPath(t *testing.T) {
	path := "/some/random/unknown/path"

	registry := Builtins()
	suggestions := SuggestForPath(path, registry)

	if len(suggestions) != 0 {
		t.Errorf("expected no suggestions, got %v", suggestions)
	}
}

func TestSuggestForPath_IncludesWritablePaths(t *testing.T) {
	home, _ := os.UserHomeDir()
	path := filepath.Join(home, ".mytools", "data")

	registry := map[string]Capability{
		"mytools": {
			Name:     "mytools",
			Writable: []string{"~/.mytools"},
		},
	}
	suggestions := SuggestForPath(path, registry)

	if len(suggestions) != 1 || suggestions[0] != "mytools" {
		t.Errorf("expected [mytools], got %v", suggestions)
	}
}

func TestSuggestForPath_TrailingSlashBoundary(t *testing.T) {
	home, _ := os.UserHomeDir()
	registry := map[string]Capability{
		"tangled": {
			Name:     "tangled",
			Readable: []string{"~/.config/tangled/"},
			Writable: []string{"~/.local/state/tangled/", "~/.cache/tangled/"},
		},
	}

	for _, match := range []string{
		filepath.Join(home, ".config", "tangled"),
		filepath.Join(home, ".config", "tangled", "config.toml"),
		filepath.Join(home, ".local", "state", "tangled"),
		filepath.Join(home, ".local", "state", "tangled", "secrets.json"),
	} {
		if got := SuggestForPath(match, registry); len(got) != 1 || got[0] != "tangled" {
			t.Errorf("SuggestForPath(%q) = %v, want [tangled]", match, got)
		}
	}

	for _, nonMatch := range []string{
		filepath.Join(home, ".local", "state", "tangled-other"),
		filepath.Join(home, ".local", "state", "tangled-other", "secrets.json"),
		filepath.Join(home, ".config", "tangled2", "config.toml"),
	} {
		if got := SuggestForPath(nonMatch, registry); len(got) != 0 {
			t.Errorf("SuggestForPath(%q) = %v, want empty (no sibling prefix leak)", nonMatch, got)
		}
	}
}
