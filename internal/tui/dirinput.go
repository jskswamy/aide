package tui

import (
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/homepath"
)

const (
	defaultMaxDirSuggestions = 6
	maxReadDirEntries        = 256
)

// SuggestionItem describes a single autocomplete candidate for DirInput.
type SuggestionItem struct {
	Text        string
	Badge       string
	Blocked     bool
	BlockReason string
}

// SuggestionSource supplies live autocomplete candidates for a raw input query.
type SuggestionSource interface {
	Suggest(query string) []SuggestionItem
}

// PathCandidate describes a filesystem entry returned by SuggestPathEntries.
type PathCandidate struct {
	Text  string
	IsDir bool
}

// SuggestDirectories returns matching directory paths for rawInput along with
// whether the expanded input path currently exists as a directory.
func SuggestDirectories(rawInput, homeDir, cwd string, maxItems int) (suggestions []string, dirExists bool) {
	cands, exists := SuggestPathEntries(rawInput, homeDir, cwd, maxItems, false)
	if len(cands) == 0 {
		return nil, exists
	}
	suggestions = make([]string, len(cands))
	for i, c := range cands {
		suggestions[i] = c.Text
	}
	return suggestions, exists
}

// SuggestPathEntries returns matching filesystem directories (and optionally
// files when includeFiles is true) for rawInput along with whether the expanded
// input path currently exists on disk. Directory reads are bounded to 256
// entries per lookup via File.ReadDir.
func SuggestPathEntries(rawInput, homeDir, cwd string, maxItems int, includeFiles bool) (candidates []PathCandidate, exists bool) {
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
		if includeFiles {
			exists = isExistingPath(expanded)
		} else {
			exists = isExistingDir(expanded)
		}
	}

	scanDir, prefix, displayBase := splitDirSuggestTarget(trimmed, homeDir, cwd)
	f, err := os.Open(scanDir)
	if err != nil {
		return nil, exists
	}
	defer func() { _ = f.Close() }()

	entries, err := f.ReadDir(maxReadDirEntries)
	if err != nil && !errors.Is(err, io.EOF) && len(entries) == 0 {
		return nil, exists
	}
	slices.SortFunc(entries, func(a, b os.DirEntry) int {
		return strings.Compare(a.Name(), b.Name())
	})

	lowerPrefix := strings.ToLower(prefix)
	showHidden := strings.HasPrefix(prefix, ".")
	candidates = make([]PathCandidate, 0, min(len(entries), maxItems))
	for _, entry := range entries {
		name := entry.Name()
		if !showHidden && strings.HasPrefix(name, ".") {
			continue
		}
		isDir, ok := classifyDirEntry(scanDir, entry, includeFiles)
		if !ok {
			continue
		}
		if lowerPrefix != "" && !strings.HasPrefix(strings.ToLower(name), lowerPrefix) {
			continue
		}
		text := displayBase + name
		if isDir {
			text += "/"
		}
		candidates = append(candidates, PathCandidate{
			Text:  text,
			IsDir: isDir,
		})
		if len(candidates) >= maxItems {
			break
		}
	}
	return candidates, exists
}

func expandDirPath(p, homeDir, cwd string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if homeDir != "" {
			return filepath.Clean(homepath.Expand(p, homeDir))
		}
		return p
	}
	if filepath.IsAbs(p) {
		return filepath.Clean(p)
	}
	return filepath.Join(cwd, p)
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

func isExistingPath(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

func classifyDirEntry(parent string, entry os.DirEntry, includeFiles bool) (isDir, ok bool) {
	if entry.IsDir() {
		return true, true
	}
	t := entry.Type()
	if t&os.ModeSymlink != 0 || t == 0 {
		info, err := os.Stat(filepath.Join(parent, entry.Name()))
		if err != nil {
			return false, false
		}
		if info.IsDir() {
			return true, true
		}
		return false, includeFiles && info.Mode().IsRegular()
	}
	return false, includeFiles && t.IsRegular()
}

// DirInput is a textinput with live autosuggest (filesystem paths by default,
// or any domain SuggestionSource) and Tab completion.
type DirInput struct {
	theme             Theme
	homeDir           string
	cwd               string
	maxItems          int
	IncludeFiles      bool
	HideHints         bool
	active            bool
	interacted        bool
	width             int
	input             textinput.Model
	suggestions       []SuggestionItem
	suggestionsHidden bool
	selIdx            int
	dirExists         bool
	errMsg            string
	Validate          func(val string) error
	suggestionSrc     SuggestionSource
	statusBadgeFn     func(val string) string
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
	d.width = w
	FitTextInputWidth(&d.input, w)
}

// SetSuggestionSource installs a custom autocomplete source (nil restores default
// filesystem path suggestions) and immediately refreshes suggestions.
func (d *DirInput) SetSuggestionSource(src SuggestionSource) {
	d.suggestionSrc = src
	d.refreshSuggestions()
}

// SetStatusBadgeFunc installs a custom status badge renderer for the current
// input value. Returning an empty string hides the status badge.
func (d *DirInput) SetStatusBadgeFunc(fn func(val string) string) {
	d.statusBadgeFn = fn
}

// Focus activates the directory input and computes initial suggestions.
func (d *DirInput) Focus(prompt, placeholder string) tea.Cmd {
	d.active = true
	d.interacted = false
	d.errMsg = ""
	d.suggestionsHidden = false
	d.input.Prompt = prompt
	d.input.Placeholder = placeholder
	d.input.SetValue("")
	if d.width > 0 {
		FitTextInputWidth(&d.input, d.width)
	}
	d.refreshSuggestions()
	return d.input.Focus()
}

// Blur deactivates and clears focus from the input.
func (d *DirInput) Blur() {
	d.active = false
	d.interacted = false
	d.errMsg = ""
	d.suggestionsHidden = false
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

// Suggestions returns the currently visible suggestion texts.
func (d DirInput) Suggestions() []string {
	if d.suggestionsHidden || len(d.suggestions) == 0 {
		return nil
	}
	out := make([]string, len(d.suggestions))
	for i, s := range d.suggestions {
		out[i] = s.Text
	}
	return out
}

// SuggestionItems returns the currently visible SuggestionItem entries.
func (d DirInput) SuggestionItems() []SuggestionItem {
	if d.suggestionsHidden || len(d.suggestions) == 0 {
		return nil
	}
	return slices.Clone(d.suggestions)
}

// SuggestionsVisible reports whether autocomplete suggestions are currently shown.
func (d DirInput) SuggestionsVisible() bool {
	return !d.suggestionsHidden && len(d.suggestions) > 0
}

// SelectedIndex returns the currently highlighted suggestion index.
func (d DirInput) SelectedIndex() int {
	return d.selIdx
}

// DirExists reports whether the current path exists on disk (directory, or file
// when IncludeFiles is enabled). Always false when using a custom SuggestionSource.
func (d DirInput) DirExists() bool {
	return d.dirExists
}

// Error returns the current inline validation error message, if any.
func (d DirInput) Error() string {
	return d.errMsg
}

func (d *DirInput) refreshSuggestions() {
	d.suggestionsHidden = false
	d.selIdx = 0
	if d.suggestionSrc != nil {
		d.suggestions = slices.Clone(d.suggestionSrc.Suggest(d.input.Value()))
		d.dirExists = false
		return
	}
	cands, exists := SuggestPathEntries(d.input.Value(), d.homeDir, d.cwd, d.maxItems, d.IncludeFiles)
	d.dirExists = exists
	if len(cands) == 0 {
		d.suggestions = nil
		return
	}
	items := make([]SuggestionItem, len(cands))
	for i, c := range cands {
		items[i] = SuggestionItem{Text: c.Text}
	}
	d.suggestions = items
}

// Update processes keyboard events while active, handling Tab completion,
// two-step Esc, literal Enter submission, and suggestion navigation.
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
			d.interacted = true
			d.errMsg = ""
			d.refreshSuggestions()
		}
		return d, KeyValueSubmit{}, cmd
	}

	switch km.String() {
	case "ctrl+c":
		d.Blur()
		return d, KeyValueSubmit{Cancelled: true}, nil

	case "esc":
		if d.interacted && !d.suggestionsHidden && len(d.suggestions) > 0 {
			d.suggestionsHidden = true
			d.errMsg = ""
			return d, KeyValueSubmit{}, nil
		}
		d.Blur()
		return d, KeyValueSubmit{Cancelled: true}, nil

	case "tab":
		if !d.suggestionsHidden && len(d.suggestions) > 0 {
			d.interacted = true
			idx := min(max(d.selIdx, 0), len(d.suggestions)-1)
			item := d.suggestions[idx]
			if item.Blocked {
				reason := strings.TrimSpace(SanitizeText(item.BlockReason))
				if reason == "" {
					reason = "suggestion is blocked"
				}
				d.errMsg = reason
				return d, KeyValueSubmit{}, nil
			}
			d.SetValue(item.Text)
			d.errMsg = ""
		}
		return d, KeyValueSubmit{}, nil

	case "down", "ctrl+n":
		if len(d.suggestions) > 0 {
			d.interacted = true
			if d.suggestionsHidden {
				d.suggestionsHidden = false
			} else {
				d.selIdx = (d.selIdx + 1) % len(d.suggestions)
			}
			d.errMsg = ""
		}
		return d, KeyValueSubmit{}, nil

	case "up", "shift+tab":
		if len(d.suggestions) > 0 {
			d.interacted = true
			if d.suggestionsHidden {
				d.suggestionsHidden = false
			} else {
				d.selIdx = (d.selIdx - 1 + len(d.suggestions)) % len(d.suggestions)
			}
			d.errMsg = ""
		}
		return d, KeyValueSubmit{}, nil

	case "ctrl+p":
		// Keep ctrl+p unbound for terminal multiplexer prefix safety.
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
		d.interacted = true
		d.refreshSuggestions()
	}
	return d, KeyValueSubmit{}, cmd
}

// View renders the path input line, live status/suggestion line, and any
// active block reason or error banner.
func (d DirInput) View(width int) string {
	if !d.active && d.errMsg == "" {
		return ""
	}
	maxW := max(width, 20)
	var lines []string
	if d.active {
		in := d.input
		FitTextInputWidth(&in, maxW)
		lines = append(lines, Truncate(in.View(), maxW))
		if statusLine := d.renderStatusLine(maxW); statusLine != "" {
			lines = append(lines, statusLine)
		}
		if d.errMsg == "" && !d.suggestionsHidden && len(d.suggestions) > 0 {
			idx := min(max(d.selIdx, 0), len(d.suggestions)-1)
			if item := d.suggestions[idx]; item.Blocked && item.BlockReason != "" {
				lines = append(lines, Banner{Level: BannerWarn, Prefix: "!", Message: SanitizeText(item.BlockReason)}.Render(d.theme, maxW))
			}
		}
	}
	if d.errMsg != "" {
		lines = append(lines, Banner{Level: BannerError, Prefix: "!", Message: d.errMsg}.Render(d.theme, maxW))
	}
	return strings.Join(lines, "\n")
}

func (d DirInput) renderStatusLine(maxW int) string {
	badge := d.renderStatusBadge()

	exitHint := ""
	if !d.HideHints {
		escAction := "Esc:cancel"
		if !d.suggestionsHidden && len(d.suggestions) > 0 {
			escAction = "Esc:hide"
		}
		exitHint = "(" + RenderKeyHints(d.theme, "Enter:apply  "+escAction, max(maxW-16, 12)) + ")"
		if badge != "" {
			exitHint = "  " + exitHint
		}
	}
	if d.suggestionsHidden || len(d.suggestions) == 0 {
		return Truncate(badge+exitHint, maxW)
	}

	// Keep the selected suggestion visible when the list must scroll/start later.
	start := 0
	if d.selIdx > 1 {
		start = d.selIdx
	}
	parts := make([]string, 0, len(d.suggestions)-start)
	for i := start; i < len(d.suggestions); i++ {
		item := d.suggestions[i]
		label := formatSuggestionLabel(item)
		switch {
		case item.Blocked && i == d.selIdx:
			parts = append(parts, d.theme.StatusErr.Render(CursorGlyph+label))
		case item.Blocked:
			parts = append(parts, d.theme.Muted.Render(label))
		case i == d.selIdx:
			parts = append(parts, d.theme.Cursor.Render(CursorGlyph+label))
		default:
			parts = append(parts, d.theme.Muted.Render(label))
		}
	}
	hint := d.theme.KeyBadge.Render("Tab:") + " " + strings.Join(parts, "  ")
	lead := badge + exitHint
	if lead != "" {
		return Truncate(lead+"  "+hint, maxW)
	}
	return Truncate(hint, maxW)
}

func (d DirInput) renderStatusBadge() string {
	if d.statusBadgeFn != nil {
		custom := strings.TrimSpace(SanitizeText(d.statusBadgeFn(d.input.Value())))
		if custom == "" {
			return ""
		}
		lower := strings.ToLower(custom)
		switch {
		case strings.Contains(lower, "blocked"):
			return d.theme.StatusErr.Render(custom)
		case strings.Contains(lower, "exists"):
			return d.theme.StatusOK.Render(custom)
		case strings.Contains(lower, "new path"):
			return d.theme.StatusWarn.Render(custom)
		default:
			return d.theme.StatusInfo.Render(custom)
		}
	}
	if d.suggestionSrc != nil {
		return ""
	}
	if d.dirExists {
		return d.theme.StatusOK.Render("[✓ exists]")
	}
	return d.theme.StatusWarn.Render("[new path]")
}

func formatSuggestionLabel(item SuggestionItem) string {
	label := SanitizeText(item.Text)
	badge := strings.TrimSpace(SanitizeText(item.Badge))
	if badge != "" {
		label += " [" + badge + "]"
	}
	if item.Blocked && !strings.Contains(strings.ToLower(badge), "blocked") {
		label += " [blocked]"
	}
	return label
}
