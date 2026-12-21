// Package tui provides shared BubbleTea, Bubbles, and Lipgloss primitives,
// adaptive theming, and reusable UI widgets for aide's mid-session modal,
// usage view, and standalone dashboard.
package tui

import (
	"os"

	"charm.land/bubbles/v2/textarea"
	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/colorprofile"
)

// ThemeOptions configures how NewTheme constructs a Theme.
type ThemeOptions struct {
	// NoColor forces ASCII monochrome rendering when true. If nil, NewTheme
	// honors the NO_COLOR environment variable (any non-empty value).
	NoColor *bool
}

// Theme holds semantic Lipgloss v2 styles shared across modal, usage, and
// dashboard views.
type Theme struct {
	NoColor     bool
	initialized bool

	// Structural & Modal Chrome
	ModalBox      lipgloss.Style
	Backdrop      lipgloss.Style
	Panel         lipgloss.Style
	PanelFocused  lipgloss.Style
	Header        lipgloss.Style
	HeadingBar    lipgloss.Style
	SubheadingBar lipgloss.Style
	SectionHeader lipgloss.Style
	Footer        lipgloss.Style

	// Tab Bar
	TabActive   lipgloss.Style
	TabInactive lipgloss.Style
	TabBadge    lipgloss.Style

	// Text & Badges
	Title      lipgloss.Style
	Text       lipgloss.Style
	Muted      lipgloss.Style
	Cursor     lipgloss.Style
	KeyBadge   lipgloss.Style
	KeyDesc    lipgloss.Style
	PillWarn   lipgloss.Style
	PillAccent lipgloss.Style
	StatusOK   lipgloss.Style
	StatusWarn lipgloss.Style
	StatusErr  lipgloss.Style
	StatusInfo lipgloss.Style

	// Diff Styles
	DiffAdded     lipgloss.Style
	DiffRemoved   lipgloss.Style
	DiffChanged   lipgloss.Style
	DiffUnchanged lipgloss.Style
}

// IsZero reports whether the Theme is uninitialized (zero value).
func (t Theme) IsZero() bool {
	return !t.initialized
}

// DefaultTheme returns a Theme constructed with environment-detected options.
func DefaultTheme() Theme {
	return NewTheme()
}

// EnvColorProfile determines the terminal color profile from environment
// variables (NO_COLOR, COLORTERM, TERM, CLICOLOR_FORCE) without probing stdin
// or requiring Output to be an *os.File TTY.
func EnvColorProfile() colorprofile.Profile {
	if os.Getenv("NO_COLOR") != "" {
		return colorprofile.Ascii
	}
	prof := colorprofile.Env(os.Environ())
	if prof < colorprofile.ANSI && os.Getenv("TERM") != "dumb" {
		prof = colorprofile.ANSI
	}
	return prof
}

// NewTheme builds a Theme using opts, respecting NO_COLOR and standard ANSI
// colors that adapt automatically to the terminal's palette.
func NewTheme(opts ...ThemeOptions) Theme {
	var opt ThemeOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	noColor := os.Getenv("NO_COLOR") != ""
	if opt.NoColor != nil {
		noColor = *opt.NoColor
	}

	t := Theme{
		NoColor:     noColor,
		initialized: true,
	}

	if noColor {
		t.ModalBox = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1)
		t.Backdrop = lipgloss.NewStyle().Faint(true)
		t.Panel = lipgloss.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1)
		t.PanelFocused = lipgloss.NewStyle().Border(lipgloss.ThickBorder()).Padding(0, 1)
		t.Header = lipgloss.NewStyle().Bold(true)
		t.HeadingBar = lipgloss.NewStyle().Bold(true)
		t.SubheadingBar = lipgloss.NewStyle().Bold(true)
		t.SectionHeader = lipgloss.NewStyle().Bold(true)
		t.Footer = lipgloss.NewStyle().Faint(true)

		t.TabActive = lipgloss.NewStyle().Bold(true).Padding(0, 1)
		t.TabInactive = lipgloss.NewStyle().Faint(true).Padding(0, 1)
		t.TabBadge = lipgloss.NewStyle().Bold(true)

		t.Title = lipgloss.NewStyle().Bold(true)
		t.Text = lipgloss.NewStyle()
		t.Muted = lipgloss.NewStyle().Faint(true)
		t.Cursor = lipgloss.NewStyle().Bold(true)
		t.KeyBadge = lipgloss.NewStyle().Bold(true)
		t.KeyDesc = lipgloss.NewStyle().Faint(true)
		t.PillWarn = lipgloss.NewStyle().Bold(true)
		t.PillAccent = lipgloss.NewStyle().Bold(true)
		t.StatusOK = lipgloss.NewStyle().Bold(true)
		t.StatusWarn = lipgloss.NewStyle().Bold(true)
		t.StatusErr = lipgloss.NewStyle().Bold(true)
		t.StatusInfo = lipgloss.NewStyle().Bold(true)

		t.DiffAdded = lipgloss.NewStyle().Bold(true)
		t.DiffRemoved = lipgloss.NewStyle().Faint(true)
		t.DiffChanged = lipgloss.NewStyle().Bold(true)
		t.DiffUnchanged = lipgloss.NewStyle().Faint(true)
		return t
	}

	ansiRed := lipgloss.ANSIColor(1)
	ansiGreen := lipgloss.ANSIColor(2)
	ansiYellow := lipgloss.ANSIColor(3)
	ansiCyan := lipgloss.ANSIColor(6)
	ansiGray := lipgloss.ANSIColor(8)
	ansiBrightBlue := lipgloss.ANSIColor(12)

	t.ModalBox = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ansiGray).
		Padding(0, 1)
	t.Backdrop = lipgloss.NewStyle().Faint(true).Foreground(ansiGray)
	t.Panel = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ansiGray).
		Padding(0, 1)
	t.PanelFocused = lipgloss.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ansiCyan).
		Padding(0, 1)
	t.Header = lipgloss.NewStyle().Bold(true).Foreground(ansiBrightBlue)
	t.HeadingBar = lipgloss.NewStyle().Bold(true).Foreground(ansiBrightBlue)
	t.SubheadingBar = lipgloss.NewStyle().Bold(true).Foreground(ansiCyan)
	t.SectionHeader = lipgloss.NewStyle().Bold(true).Foreground(ansiCyan)
	t.Footer = lipgloss.NewStyle().Foreground(ansiGray)

	t.TabActive = lipgloss.NewStyle().Bold(true).Foreground(ansiBrightBlue).Padding(0, 1)
	t.TabInactive = lipgloss.NewStyle().Foreground(ansiGray).Padding(0, 1)
	t.TabBadge = lipgloss.NewStyle().Bold(true).Foreground(ansiYellow)

	t.Title = lipgloss.NewStyle().Bold(true)
	t.Text = lipgloss.NewStyle()
	t.Muted = lipgloss.NewStyle().Foreground(ansiGray)
	t.Cursor = lipgloss.NewStyle().Bold(true).Foreground(ansiBrightBlue)
	t.KeyBadge = lipgloss.NewStyle().Bold(true).Foreground(ansiCyan)
	t.KeyDesc = lipgloss.NewStyle().Foreground(ansiGray)
	t.PillWarn = lipgloss.NewStyle().Bold(true).Foreground(ansiYellow)
	t.PillAccent = lipgloss.NewStyle().Bold(true).Foreground(ansiCyan)
	t.StatusOK = lipgloss.NewStyle().Bold(true).Foreground(ansiGreen)
	t.StatusWarn = lipgloss.NewStyle().Bold(true).Foreground(ansiYellow)
	t.StatusErr = lipgloss.NewStyle().Bold(true).Foreground(ansiRed)
	t.StatusInfo = lipgloss.NewStyle().Bold(true).Foreground(ansiCyan)

	t.DiffAdded = lipgloss.NewStyle().Foreground(ansiGreen)
	t.DiffRemoved = lipgloss.NewStyle().Foreground(ansiRed)
	t.DiffChanged = lipgloss.NewStyle().Foreground(ansiYellow)
	t.DiffUnchanged = lipgloss.NewStyle().Foreground(ansiGray)

	return t
}

// ListStyles holds style tokens for FilterList and scrollable list views.
type ListStyles struct {
	Title       lipgloss.Style
	Item        lipgloss.Style
	Selected    lipgloss.Style
	Locked      lipgloss.Style
	Badge       lipgloss.Style
	FilterInput lipgloss.Style
	Empty       lipgloss.Style
}

// ApplyListStyles populates a ListStyles struct from the Theme so list widgets
// inherit the theme's NO_COLOR profile and adaptive palette.
func (t Theme) ApplyListStyles(s *ListStyles) {
	if s == nil {
		return
	}
	s.Title = t.Title
	s.Item = t.Text
	s.Selected = t.Cursor
	s.Locked = t.Muted
	s.Badge = t.StatusInfo
	s.FilterInput = t.KeyBadge
	s.Empty = t.Muted
}

// ApplyViewportStyles updates a bubbles/v2/viewport.Model to inherit the
// theme's NO_COLOR profile and adaptive palette.
func (t Theme) ApplyViewportStyles(m *viewport.Model) {
	if m == nil {
		return
	}
	m.Style = t.Text
}

// ApplyTextInputStyles updates a bubbles/v2/textinput.Model to inherit the
// theme's NO_COLOR profile and adaptive palette with a visible virtual cursor.
func (t Theme) ApplyTextInputStyles(m *textinput.Model) {
	if m == nil {
		return
	}
	m.SetVirtualCursor(true)
	state := textinput.StyleState{
		Text:        t.Text,
		Placeholder: t.Muted,
		Suggestion:  t.Muted,
		Prompt:      t.KeyBadge,
	}
	styles := m.Styles()
	styles.Focused = state
	styles.Blurred = state
	if t.NoColor {
		styles.Cursor.Color = lipgloss.NoColor{}
	} else {
		styles.Cursor.Color = lipgloss.ANSIColor(6)
	}
	m.SetStyles(styles)
}

// ApplyTextAreaStyles updates a bubbles/v2/textarea.Model to inherit the
// theme's NO_COLOR profile and adaptive zero-background palette with a visible
// virtual cursor.
func (t Theme) ApplyTextAreaStyles(m *textarea.Model) {
	if m == nil {
		return
	}
	m.SetVirtualCursor(true)
	state := textarea.StyleState{
		Base:        lipgloss.NewStyle(),
		Text:        t.Text,
		Placeholder: t.Muted,
		Prompt:      t.KeyBadge,
		CursorLine:  lipgloss.NewStyle(),
		EndOfBuffer: lipgloss.NewStyle(),
	}
	styles := m.Styles()
	styles.Focused = state
	styles.Blurred = state
	styles.Cursor.Blink = false
	if t.NoColor {
		styles.Cursor.Color = lipgloss.NoColor{}
	} else {
		styles.Cursor.Color = lipgloss.ANSIColor(6)
	}
	m.SetStyles(styles)
}
