package tui

import (
	"os"
	"path/filepath"
	"slices"
	"testing"
)

func TestBuildEditorCommand_EmptyFile(t *testing.T) {
	t.Setenv("AIDE_SANDBOX", "")
	if cmd := BuildEditorCommand("   ", 10); cmd != nil {
		t.Fatalf("expected nil cmd for blank file, got %v", cmd)
	}
}

func TestBuildEditorCommand_RefusesInsideSandbox(t *testing.T) {
	t.Setenv("AIDE_SANDBOX", "on")
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "vim")
	if cmd := BuildEditorCommand("/tmp/config.yaml", 12); cmd != nil {
		t.Fatalf("expected nil cmd inside sandbox, got %v", cmd)
	}
	if cmd := OpenEditorCmd("/tmp/config.yaml", 12); cmd != nil {
		t.Fatalf("expected nil tea.Cmd inside sandbox, got %v", cmd)
	}
}

func TestBuildEditorCommand_EditorsAndFlagGuard(t *testing.T) {
	t.Setenv("AIDE_SANDBOX", "")
	relFile := "-dash.yaml"
	absFile, err := filepath.Abs(relFile)
	if err != nil {
		t.Fatal(err)
	}

	tests := []struct {
		name     string
		visual   string
		editor   string
		file     string
		line     int
		wantPath string
		wantArgs []string
	}{
		{
			name:     "default vi with line and double-dash",
			file:     relFile,
			line:     12,
			wantArgs: []string{"vi", "+12", "--", absFile},
		},
		{
			name:     "VISUAL takes precedence over EDITOR with quoted path",
			visual:   `"/Applications/Visual Studio Code.app/bin/code" --wait`,
			editor:   "nano",
			file:     relFile,
			line:     7,
			wantArgs: []string{"/Applications/Visual Studio Code.app/bin/code", "--wait", "--goto", absFile + ":7"},
		},
		{
			name:     "nvim without line includes double-dash",
			editor:   "nvim -u NONE",
			file:     relFile,
			line:     0,
			wantArgs: []string{"nvim", "-u", "NONE", "--", absFile},
		},
		{
			name:     "helix uses double-dash and file:line",
			editor:   "hx",
			file:     relFile,
			line:     42,
			wantArgs: []string{"hx", "--", absFile + ":42"},
		},
		{
			name:     "subl uses double-dash and file:line",
			editor:   "subl",
			file:     relFile,
			line:     10,
			wantArgs: []string{"subl", "--", absFile + ":10"},
		},
		{
			name:     "zed uses --goto without line",
			editor:   "zed",
			file:     relFile,
			line:     0,
			wantArgs: []string{"zed", "--goto", absFile},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("VISUAL", tc.visual)
			t.Setenv("EDITOR", tc.editor)
			cmd := BuildEditorCommand(tc.file, tc.line)
			if cmd == nil {
				t.Fatal("expected non-nil command")
			}
			if !slices.Equal(cmd.Args, tc.wantArgs) {
				t.Fatalf("cmd.Args = %v, want %v", cmd.Args, tc.wantArgs)
			}
		})
	}
}

func TestBuildEditorCommand_RefusesSymlinkOrNonRegularProjectConfig(t *testing.T) {
	t.Setenv("AIDE_SANDBOX", "")
	t.Setenv("VISUAL", "")
	t.Setenv("EDITOR", "vim")

	dir := t.TempDir()
	outside := filepath.Join(dir, "outside.txt")
	if err := os.WriteFile(outside, []byte("secret"), 0o600); err != nil {
		t.Fatal(err)
	}

	// Symlinked .aide.yaml -> nil.
	symProj := filepath.Join(dir, ".aide.yaml")
	if err := os.Symlink(outside, symProj); err != nil {
		t.Fatal(err)
	}
	if cmd := BuildEditorCommand(symProj, 3); cmd != nil {
		t.Fatalf("expected nil cmd for symlinked .aide.yaml, got %v", cmd)
	}

	// Missing .aide.yaml -> nil.
	missingDir := filepath.Join(dir, "missing")
	if err := os.MkdirAll(missingDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if cmd := BuildEditorCommand(filepath.Join(missingDir, ".aide.yaml"), 1); cmd != nil {
		t.Fatalf("expected nil cmd for missing .aide.yaml, got %v", cmd)
	}

	// Directory named .aide.yaml -> nil.
	dirProj := filepath.Join(dir, "sub", ".aide.yaml")
	if err := os.MkdirAll(dirProj, 0o755); err != nil {
		t.Fatal(err)
	}
	if cmd := BuildEditorCommand(dirProj, 1); cmd != nil {
		t.Fatalf("expected nil cmd for directory .aide.yaml, got %v", cmd)
	}

	// Regular .aide.yaml -> allowed.
	regDir := filepath.Join(dir, "regular")
	if err := os.MkdirAll(regDir, 0o755); err != nil {
		t.Fatal(err)
	}
	regProj := filepath.Join(regDir, ".aide.yaml")
	if err := os.WriteFile(regProj, []byte("capabilities: []\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	cmd := BuildEditorCommand(regProj, 5)
	if cmd == nil {
		t.Fatal("expected non-nil cmd for regular .aide.yaml")
	}
	wantArgs := []string{"vim", "+5", "--", regProj}
	if !slices.Equal(cmd.Args, wantArgs) {
		t.Fatalf("cmd.Args = %v, want %v", cmd.Args, wantArgs)
	}
}
