// Package tui provides shared BubbleTea, Bubbles, and Lipgloss primitives,
// adaptive theming, and reusable UI widgets for aide's mid-session modal and
// standalone dashboard.
package tui

import (
	"io"
	"os"
	"strings"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	"github.com/charmbracelet/lipgloss"
	"github.com/jskswamy/aide/internal/tui/darkbg"
	"github.com/muesli/termenv"
)

// ThemeOptions configures how NewTheme constructs a Theme.
type ThemeOptions struct {
	// NoColor forces ASCII monochrome rendering when true. If nil, NewTheme
	// honors the NO_COLOR environment variable (any non-empty value).
	NoColor *bool
	// DarkBackground overrides automatic light/dark background detection when
	// non-nil. Automatic detection uses COLORFGBG and never sends OSC 11 queries.
	DarkBackground *bool
	// ColorProfile overrides the Lipgloss/termenv color profile when NoColor is
	// false. Useful when Output is a custom io.Writer (such as sessionhost's
	// modalOutputWriter) instead of an *os.File TTY.
	ColorProfile *termenv.Profile
	// Output is the writer passed to lipgloss.NewRenderer. Defaults to io.Discard.
	Output io.Writer
}

// Theme holds a dedicated Lipgloss renderer and semantic styles shared across
// modal and dashboard views.
type Theme struct {
	NoColor  bool
	IsDark   bool
	Renderer *lipgloss.Renderer

	// Structural & Modal Chrome
	ModalBox      lipgloss.Style
	Backdrop      lipgloss.Style
	Panel         lipgloss.Style
	PanelFocused  lipgloss.Style
	Header        lipgloss.Style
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

// DefaultTheme returns a Theme constructed with environment-detected options.
func DefaultTheme() Theme {
	return NewTheme()
}

// NewOutputTheme constructs a Theme bound to out, promoting ASCII color
// profiles to ANSI when NO_COLOR is unset and TERM != "dumb".
func NewOutputTheme(out io.Writer) Theme {
	opts := ThemeOptions{Output: out}
	if os.Getenv("NO_COLOR") == "" {
		prof := EnvColorProfile()
		if prof == termenv.Ascii && os.Getenv("TERM") != "dumb" {
			prof = termenv.ANSI
		}
		dark := DetectDarkBackground()
		opts.ColorProfile = &prof
		opts.DarkBackground = &dark
	}
	return NewTheme(opts)
}

// EnvColorProfile determines the terminal color profile from environment
// variables (NO_COLOR, CLICOLOR_FORCE, COLORTERM, TERM) without probing stdin
// or requiring Output to be an *os.File TTY.
func EnvColorProfile() termenv.Profile {
	if os.Getenv("NO_COLOR") != "" {
		return termenv.Ascii
	}
	if os.Getenv("GOOGLE_CLOUD_SHELL") == "true" {
		return termenv.TrueColor
	}
	term := os.Getenv("TERM")
	colorTerm := strings.ToLower(os.Getenv("COLORTERM"))
	switch colorTerm {
	case "24bit", "truecolor":
		if strings.HasPrefix(term, "screen") && os.Getenv("TERM_PROGRAM") != "tmux" {
			return termenv.ANSI256
		}
		return termenv.TrueColor
	case "yes", "true":
		return termenv.ANSI256
	}
	switch term {
	case "alacritty", "contour", "rio", "wezterm", "xterm-ghostty", "xterm-kitty":
		return termenv.TrueColor
	case "linux", "xterm":
		return termenv.ANSI
	case "dumb":
		return termenv.Ascii
	}
	if strings.Contains(term, "256color") {
		return termenv.ANSI256
	}
	if strings.Contains(term, "color") || strings.Contains(term, "ansi") {
		return termenv.ANSI
	}
	if forced := os.Getenv("CLICOLOR_FORCE"); forced != "" && forced != "0" {
		return termenv.ANSI
	}
	if term != "" {
		return termenv.ANSI
	}
	return termenv.Ascii
}

// DetectDarkBackground inspects COLORFGBG safely without sending OSC 11 queries
// to the terminal (preventing stdin read races with PTY supervisors).
func DetectDarkBackground() bool {
	return darkbg.DetectFromEnv()
}

// NewTheme builds a Theme using opts, respecting NO_COLOR and adaptive
// light/dark palettes without mutating Lipgloss's global default renderer.
func NewTheme(opts ...ThemeOptions) Theme {
	var opt ThemeOptions
	if len(opts) > 0 {
		opt = opts[0]
	}

	noColor := os.Getenv("NO_COLOR") != ""
	if opt.NoColor != nil {
		noColor = *opt.NoColor
	}

	out := opt.Output
	if out == nil {
		out = io.Discard
	}

	var r *lipgloss.Renderer
	switch {
	case noColor:
		r = lipgloss.NewRenderer(out, termenv.WithProfile(termenv.Ascii))
		r.SetColorProfile(termenv.Ascii)
	case opt.ColorProfile != nil:
		r = lipgloss.NewRenderer(out, termenv.WithProfile(*opt.ColorProfile))
		r.SetColorProfile(*opt.ColorProfile)
	default:
		r = lipgloss.NewRenderer(out)
	}

	isDark := DetectDarkBackground()
	if opt.DarkBackground != nil {
		isDark = *opt.DarkBackground
	}
	r.SetHasDarkBackground(isDark)

	t := Theme{
		NoColor:  noColor,
		IsDark:   isDark,
		Renderer: r,
	}

	if noColor {
		t.ModalBox = r.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1)
		t.Backdrop = r.NewStyle().Faint(true)
		t.Panel = r.NewStyle().Border(lipgloss.RoundedBorder()).Padding(0, 1)
		t.PanelFocused = r.NewStyle().Border(lipgloss.ThickBorder()).Padding(0, 1)
		t.Header = r.NewStyle().Bold(true)
		t.SectionHeader = r.NewStyle().Bold(true).Underline(true)
		t.Footer = r.NewStyle().Faint(true)

		t.TabActive = r.NewStyle().Bold(true).Reverse(true).Padding(0, 1)
		t.TabInactive = r.NewStyle().Faint(true).Padding(0, 1)
		t.TabBadge = r.NewStyle().Bold(true)

		t.Title = r.NewStyle().Bold(true)
		t.Text = r.NewStyle()
		t.Muted = r.NewStyle().Faint(true)
		t.Cursor = r.NewStyle().Bold(true).Reverse(true)
		t.KeyBadge = r.NewStyle().Bold(true)
		t.KeyDesc = r.NewStyle().Faint(true)
		t.PillWarn = r.NewStyle().Bold(true).Reverse(true)
		t.PillAccent = r.NewStyle().Bold(true)
		t.StatusOK = r.NewStyle().Bold(true)
		t.StatusWarn = r.NewStyle().Bold(true)
		t.StatusErr = r.NewStyle().Bold(true).Reverse(true)
		t.StatusInfo = r.NewStyle().Bold(true)

		t.DiffAdded = r.NewStyle().Bold(true)
		t.DiffRemoved = r.NewStyle().Faint(true)
		t.DiffChanged = r.NewStyle().Bold(true)
		t.DiffUnchanged = r.NewStyle().Faint(true)
		return t
	}

	ansiRed := lipgloss.ANSIColor(1)
	ansiGreen := lipgloss.ANSIColor(2)
	ansiYellow := lipgloss.ANSIColor(3)
	ansiBlue := lipgloss.ANSIColor(4)
	ansiCyan := lipgloss.ANSIColor(6)
	ansiGray := lipgloss.ANSIColor(8)

	t.ModalBox = r.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ansiBlue).
		Padding(0, 1)
	t.Backdrop = r.NewStyle().Faint(true).Foreground(ansiGray)
	t.Panel = r.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ansiGray).
		Padding(0, 1)
	t.PanelFocused = r.NewStyle().
		Border(lipgloss.RoundedBorder()).
		BorderForeground(ansiBlue).
		Padding(0, 1)
	t.Header = r.NewStyle().Bold(true).Foreground(ansiBlue)
	t.SectionHeader = r.NewStyle().Bold(true).Foreground(ansiBlue)
	t.Footer = r.NewStyle().Faint(true).Foreground(ansiGray)

	t.TabActive = r.NewStyle().Bold(true).Foreground(ansiBlue).Reverse(true).Padding(0, 1)
	t.TabInactive = r.NewStyle().Faint(true).Padding(0, 1)
	t.TabBadge = r.NewStyle().Bold(true).Foreground(ansiYellow)

	t.Title = r.NewStyle().Bold(true)
	t.Text = r.NewStyle()
	t.Muted = r.NewStyle().Faint(true)
	t.Cursor = r.NewStyle().Bold(true).Foreground(ansiCyan)
	t.KeyBadge = r.NewStyle().Bold(true).Foreground(ansiCyan)
	t.KeyDesc = r.NewStyle().Faint(true)
	t.PillWarn = r.NewStyle().Bold(true).Foreground(ansiYellow).Reverse(true)
	t.PillAccent = r.NewStyle().Bold(true).Foreground(ansiCyan).Reverse(true)
	t.StatusOK = r.NewStyle().Bold(true).Foreground(ansiGreen)
	t.StatusWarn = r.NewStyle().Bold(true).Foreground(ansiYellow)
	t.StatusErr = r.NewStyle().Bold(true).Foreground(ansiRed)
	t.StatusInfo = r.NewStyle().Bold(true).Foreground(ansiCyan)

	t.DiffAdded = r.NewStyle().Foreground(ansiGreen)
	t.DiffRemoved = r.NewStyle().Foreground(ansiRed)
	t.DiffChanged = r.NewStyle().Foreground(ansiYellow)
	t.DiffUnchanged = r.NewStyle().Faint(true)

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

// ApplyViewportStyles updates a bubbles/viewport.Model to inherit the theme's
// NO_COLOR profile and adaptive palette.
func (t Theme) ApplyViewportStyles(m *viewport.Model) {
	if m == nil {
		return
	}
	m.Style = t.Text
}

// ApplyTextInputStyles updates a bubbles/textinput.Model to inherit the
// theme's renderer, NO_COLOR profile, and adaptive palette.
func (t Theme) ApplyTextInputStyles(m *textinput.Model) {
	if m == nil {
		return
	}
	m.PromptStyle = t.KeyBadge
	m.TextStyle = t.Text
	m.PlaceholderStyle = t.Muted
	m.CompletionStyle = t.Muted
	if t.Renderer != nil {
		m.Cursor.Style = t.Renderer.NewStyle()
		m.Cursor.TextStyle = t.Text
		if !t.NoColor {
			m.Cursor.Style = t.Cursor
		}
	}
}
