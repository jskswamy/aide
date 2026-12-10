package tui

import (
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
)

// BuildEditorCommand constructs an *exec.Cmd to open file (optionally at line)
// in the user's configured $VISUAL / $EDITOR (falling back to "vi"). It
// resolves file to an absolute path and guards positional file arguments with
// "--" on terminal editors so unusual filenames cannot be parsed as flags.
func BuildEditorCommand(file string, line int) *exec.Cmd {
	if os.Getenv("AIDE_SANDBOX") == "on" {
		return nil
	}
	file = strings.TrimSpace(file)
	if file == "" {
		return nil
	}
	if abs, err := filepath.Abs(file); err == nil {
		file = abs
	}
	if filepath.Base(file) == ".aide.yaml" {
		if fi, err := os.Lstat(file); err != nil || fi.Mode()&os.ModeSymlink != 0 || !fi.Mode().IsRegular() {
			return nil
		}
	}
	if strings.HasPrefix(file, "-") {
		file = "./" + file
	}

	raw := strings.TrimSpace(os.Getenv("VISUAL"))
	if raw == "" {
		raw = strings.TrimSpace(os.Getenv("EDITOR"))
	}
	if raw == "" {
		raw = "vi"
	}
	parts := splitCommandFields(raw)
	if len(parts) == 0 {
		parts = []string{"vi"}
	}

	bin := parts[0]
	args := append([]string(nil), parts[1:]...)
	base := filepath.Base(bin)

	switch base {
	case "code", "code-insiders", "codium", "cursor", "windsurf", "zed":
		target := file
		if line > 0 {
			target = fmt.Sprintf("%s:%d", file, line)
		}
		args = append(args, "--goto", target)
	case "subl", "hx", "helix":
		target := file
		if line > 0 {
			target = fmt.Sprintf("%s:%d", file, line)
		}
		args = append(args, "--", target)
	case "vi", "vim", "nvim", "nano", "emacs", "emacsclient", "kak", "micro":
		if line > 0 {
			args = append(args, fmt.Sprintf("+%d", line))
		}
		args = append(args, "--", file)
	default:
		args = append(args, file)
	}

	return exec.Command(bin, args...) // #nosec G204 -- user-configured VISUAL/EDITOR
}

// OpenEditorCmd returns a Bubble Tea command that spawns the user's editor for
// file (at line when > 0) and emits an 'r' reload keypress on completion.
func OpenEditorCmd(file string, line int) tea.Cmd {
	cmd := BuildEditorCommand(file, line)
	if cmd == nil {
		return nil
	}
	return tea.ExecProcess(cmd, func(error) tea.Msg {
		return tea.KeyPressMsg{Code: 'r', Text: "r"}
	})
}

func splitCommandFields(s string) []string {
	var fields []string
	var cur strings.Builder
	inToken := false
	var quote rune

	for _, r := range s {
		if quote != 0 {
			if r == quote {
				quote = 0
				continue
			}
			cur.WriteRune(r)
			continue
		}
		switch r {
		case '"', '\'':
			quote = r
			inToken = true
		case ' ', '\t', '\n', '\r':
			if inToken {
				fields = append(fields, cur.String())
				cur.Reset()
				inToken = false
			}
		default:
			cur.WriteRune(r)
			inToken = true
		}
	}
	if inToken {
		fields = append(fields, cur.String())
	}
	return fields
}
