package tui

import (
	"os"
	"path/filepath"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
)

const defaultMaxDirSuggestions = 6

// SuggestDirectories returns matching directory paths for rawInput along with
// whether the expanded input path currently exists as a directory.
func SuggestDirectories(rawInput, homeDir, cwd string, maxItems int) (suggestions []string, dirExists bool) {
	if homeDir == "" {
		homeDir, _ = os.UserHomeDir()
	}
	if cwd == "" {
		cwd = "."
	}
	if maxItems <= 0 {
		maxItems = defaultMaxDirSuggestions
	}

	trimmed := strings.TrimSpace(rawInput)
	if trimmed != "" {
		expanded := expandDirPath(trimmed, homeDir, cwd)
		dirExists = isExistingDir(expanded)
	}

	scanDir, prefix, displayBase := splitDirSuggestTarget(trimmed, homeDir, cwd)
	entries, err := os.ReadDir(scanDir)
	if err != nil {
		return nil, dirExists
	}

	lowerPrefix := strings.ToLower(prefix)
	showHidden := strings.HasPrefix(prefix, ".")
	suggestions = make([]string, 0, min(len(entries), maxItems))
	for _, entry := range entries {
		name := entry.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		if !isDirEntry(scanDir, entry) {
			continue
		}
		if lowerPrefix != "" && !strings.HasPrefix(strings.ToLower(name), lowerPrefix) {
			continue
		}
		suggestions = append(suggestions, displayBase+name+"/")
		if len(suggestions) >= maxItems {
			break
		}
	}
	return suggestions, dirExists
}

func expandDirPath(p, homeDir, cwd string) string {
	switch {
	case p == "~":
		if homeDir != "" {
			return homeDir
		}
		return p
	case strings.HasPrefix(p, "~/"):
		if homeDir != "" {
			return filepath.Join(homeDir, p[2:])
		}
		return p
	case filepath.IsAbs(p):
		return filepath.Clean(p)
	default:
		return filepath.Join(cwd, p)
	}
}

func splitDirSuggestTarget(trimmed, homeDir, cwd string) (scanDir, prefix, displayBase string) {
	if trimmed == "" {
		return cwd, "", ""
	}
	if trimmed == "~" {
		if homeDir != "" {
			return homeDir, "", "~/"
		}
		return cwd, "~", ""
	}
	idx := strings.LastIndexAny(trimmed, "/\\")
	if idx < 0 {
		return cwd, trimmed, ""
	}
	rawDir := trimmed[:idx+1]
	prefix = trimmed[idx+1:]
	displayBase = rawDir
	switch {
	case strings.HasPrefix(rawDir, "~/"):
		if homeDir != "" {
			scanDir = filepath.Join(homeDir, rawDir[2:])
		} else {
			scanDir = rawDir
		}
	case filepath.IsAbs(rawDir):
		scanDir = filepath.Clean(rawDir)
	default:
		scanDir = filepath.Join(cwd, rawDir)
	}
	return scanDir, prefix, displayBase
}

func isExistingDir(path string) bool {
	info, err := os.Stat(path)
	return err == nil && info.IsDir()
}

func isDirEntry(parent string, entry os.DirEntry) bool {
	if entry.IsDir() {
		return true
	}
	if entry.Type()&os.ModeSymlink != 0 {
		return isExistingDir(filepath.Join(parent, entry.Name()))
	}
	return false
}

// DirInput is a path textinput with live filesystem directory autosuggest and Tab completion.
type DirInput struct {
	theme       Theme
	homeDir     string
	cwd         string
	maxItems    int
	active      bool
	input       textinput.Model
	suggestions []string
	selIdx      int
	dirExists   bool
	errMsg      string
	Validate    func(val string) error
}

// NewDirInput constructs a DirInput rooted at homeDir and cwd.
func NewDirInput(theme Theme, homeDir, cwd string) DirInput {
	ti := textinput.New()
	theme.ApplyTextInputStyles(&ti)
	return DirInput{
		theme:    theme,
		homeDir:  homeDir,
		cwd:      cwd,
		maxItems: defaultMaxDirSuggestions,
		input:    ti,
	}
}

// SetTheme updates the widget's theme.
func (d *DirInput) SetTheme(theme Theme) {
	d.theme = theme
	d.theme.ApplyTextInputStyles(&d.input)
}

// SetWidth configures input display width.
func (d *DirInput) SetWidth(w int) {
	d.input.SetWidth(max(w-12, 12))
}

// Focus activates the directory input and computes initial suggestions.
func (d *DirInput) Focus(prompt, placeholder string) tea.Cmd {
	d.active = true
	d.errMsg = ""
	d.input.Prompt = prompt
	d.input.Placeholder = placeholder
	d.input.SetValue("")
	d.refreshSuggestions()
	return d.input.Focus()
}

// Blur deactivates and clears focus from the input.
func (d *DirInput) Blur() {
	d.active = false
	d.errMsg = ""
	d.input.Blur()
}

// Focused reports whether the input is actively capturing keyboard input.
func (d DirInput) Focused() bool {
	return d.active
}

// Value returns the current raw text value.
func (d DirInput) Value() string {
	return d.input.Value()
}

// SetValue updates the input text, moves cursor to end, and refreshes suggestions.
func (d *DirInput) SetValue(v string) {
	d.input.SetValue(v)
	d.input.CursorEnd()
	d.refreshSuggestions()
}

// Suggestions returns the current directory suggestions.
func (d DirInput) Suggestions() []string {
	return slices.Clone(d.suggestions)
}

// SelectedIndex returns the currently highlighted suggestion index.
func (d DirInput) SelectedIndex() int {
	return d.selIdx
}

// DirExists reports whether the current path exists on disk as a directory.
func (d DirInput) DirExists() bool {
	return d.dirExists
}

// Error returns the current inline validation error message, if any.
func (d DirInput) Error() string {
	return d.errMsg
}

func (d *DirInput) refreshSuggestions() {
	d.suggestions, d.dirExists = SuggestDirectories(d.input.Value(), d.homeDir, d.cwd, d.maxItems)
	d.selIdx = 0
}

// Update processes keyboard events while active, handling Tab completion and suggestion navigation.
func (d DirInput) Update(msg tea.Msg) (DirInput, KeyValueSubmit, tea.Cmd) {
	if !d.active {
		return d, KeyValueSubmit{}, nil
	}
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		prev := d.input.Value()
		var cmd tea.Cmd
		d.input, cmd = d.input.Update(msg)
		if d.input.Value() != prev {
			d.errMsg = ""
			d.refreshSuggestions()
		}
		return d, KeyValueSubmit{}, cmd
	}

	switch km.String() {
	case "esc", "ctrl+c":
		d.Blur()
		return d, KeyValueSubmit{Cancelled: true}, nil

	case "tab":
		if len(d.suggestions) > 0 {
			idx := min(max(d.selIdx, 0), len(d.suggestions)-1)
			d.SetValue(d.suggestions[idx])
			d.errMsg = ""
		}
		return d, KeyValueSubmit{}, nil

	case "down", "ctrl+n":
		if len(d.suggestions) > 0 {
			d.selIdx = (d.selIdx + 1) % len(d.suggestions)
		}
		return d, KeyValueSubmit{}, nil

	case "up", "ctrl+p":
		if len(d.suggestions) > 0 {
			d.selIdx = (d.selIdx - 1 + len(d.suggestions)) % len(d.suggestions)
		}
		return d, KeyValueSubmit{}, nil

	case "enter":
		v := strings.TrimSpace(d.input.Value())
		if d.Validate != nil {
			if err := d.Validate(v); err != nil {
				d.errMsg = err.Error()
				return d, KeyValueSubmit{}, nil
			}
		}
		d.Blur()
		return d, KeyValueSubmit{Submitted: true, Value: v}, nil

	default:
	}

	d.errMsg = ""
	prev := d.input.Value()
	var cmd tea.Cmd
	d.input, cmd = d.input.Update(km)
	if d.input.Value() != prev {
		d.refreshSuggestions()
	}
	return d, KeyValueSubmit{}, cmd
}

// View renders the path input line, live existence/suggestion status line, and any error banner.
func (d DirInput) View(width int) string {
	if !d.active && d.errMsg == "" {
		return ""
	}
	maxW := max(width, 20)
	var lines []string
	if d.active {
		lines = append(lines, Truncate(d.input.View(), maxW))
		lines = append(lines, d.renderStatusLine(maxW))
	}
	if d.errMsg != "" {
		lines = append(lines, Banner{Level: BannerError, Prefix: "!", Message: d.errMsg}.Render(d.theme, maxW))
	}
	return strings.Join(lines, "\n")
}

func (d DirInput) renderStatusLine(maxW int) string {
	badge := d.theme.StatusWarn.Render("[new path]")
	if d.dirExists {
		badge = d.theme.StatusOK.Render("[✓ exists]")
	}
	exitHint := "  (" + RenderKeyHints(d.theme, "Enter:apply  Esc:cancel", max(maxW-16, 12)) + ")"
	if len(d.suggestions) == 0 {
		return Truncate(badge+exitHint, maxW)
	}

	// Keep the selected suggestion visible when the list must scroll/start later.
	start := 0
	if d.selIdx > 1 {
		start = d.selIdx
	}
	parts := make([]string, 0, len(d.suggestions)-start)
	for i := start; i < len(d.suggestions); i++ {
		if i == d.selIdx {
			parts = append(parts, d.theme.Cursor.Render("▸ "+d.suggestions[i]))
		} else {
			parts = append(parts, d.theme.Muted.Render(d.suggestions[i]))
		}
	}
	hint := d.theme.KeyBadge.Render("Tab:") + " " + strings.Join(parts, "  ")
	return Truncate(badge+exitHint+"  "+hint, maxW)
}
