package modal

import (
	"context"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/diag"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/usageview"
	"github.com/jskswamy/aide/internal/usage"
)

var modalUsageZoneSeq uint64

// UsageSubMode selects between the embedded usage dashboard and the session
// diagnostics/policy inspector inside modal Tab 3.
type UsageSubMode int

const (
	// UsageSubUsage renders the shared 4-view usageview dashboard.
	UsageSubUsage UsageSubMode = iota
	// UsageSubDiagnostics renders Effective Policy, Env Inspector, and d:diagnose.
	UsageSubDiagnostics
)

type diagnoseDoneMsg struct {
	res DiagnoseResult
}

// DefaultUsageLoader returns a Tab 3 cache-backed usage loader wired to
// usage.LoadCachedOrRefresh.
func DefaultUsageLoader(stateDir, configDir, homeDir string) usage.LoadUsageFunc {
	return func(ctx context.Context, scope usage.Scope, forceRefresh bool) usage.CacheResult {
		var cfg *config.Config
		if configDir != "" {
			cfg, _ = config.LoadQuiet(configDir, "")
		}
		interval := config.DefaultUsageRefreshInterval
		if cfg != nil {
			var enabled bool
			interval, enabled = cfg.UsageRefreshInterval()
			if !enabled {
				interval = 0
			}
		}
		return usage.LoadCachedOrRefresh(ctx, usage.LoadOptions{
			StateDir:        stateDir,
			ConfigDir:       configDir,
			HomeDir:         homeDir,
			Config:          cfg,
			Scope:           scope,
			ForceRefresh:    forceRefresh,
			RefreshInterval: interval,
		})
	}
}

// DefaultDiagnoseWriter returns a Tab 3 zero-restart diagnose writer that
// ensures <cacheDir> has mode 0700 and the report file has mode 0600.
func DefaultDiagnoseWriter(cacheDir string, buildReport func(context.Context) (string, error)) func(ctx context.Context) (DiagnoseResult, error) {
	return func(ctx context.Context) (DiagnoseResult, error) {
		if buildReport == nil {
			return DiagnoseResult{Err: fmt.Errorf("diagnose builder unavailable")}, nil
		}
		body, err := buildReport(ctx)
		if err != nil {
			return DiagnoseResult{Err: err}, nil
		}
		w := &diag.Writer{
			CacheDir: cacheDir,
			MkdirAll: func(p string, _ os.FileMode) error {
				if mkErr := os.MkdirAll(p, 0o700); mkErr != nil {
					return mkErr
				}
				return os.Chmod(filepath.Clean(p), 0o700) // #nosec G302 -- diagnose cache directory requires 0700 permissions (F30)
			},
		}
		path, writeErr := w.Write(body, io.Discard)
		if writeErr != nil {
			return DiagnoseResult{Err: writeErr}, nil
		}
		return DiagnoseResult{Path: path}, nil
	}
}

// UsageModel is the BubbleTea sub-model for Tab 3 (Usage & Diagnostics).
// It embeds the shared usageview.Model in ModeEmbedded and provides a
// Diagnostics sub-mode for Effective Policy, Env Inspector, and d:diagnose.
type UsageModel struct {
	draft          *DraftState
	deps           UsageDeps
	theme          tui.Theme
	zonePrefix     string
	subMode        UsageSubMode
	hasLoader      bool
	usageView      usageview.Model
	diagRunning    bool
	lastDiag       *DiagnoseResult
	viewport       viewport.Model
	scrollOffset   int
	sized          bool
	lastRenderSize *atomic.Uint64
}

// NewUsageModel creates Tab 3's sub-model backed by draft and deps.
// It starts inactive and unloaded so opening Tab 1 never triggers usage spawns.
func NewUsageModel(draft *DraftState, deps UsageDeps, theme tui.Theme) UsageModel {
	tui.EnsureZoneManager()
	profile := nonEmptyStr(resolveModalProfileName(draft), config.DefaultProfileName)
	var homeDir string
	if draft != nil {
		homeDir = draft.HomeDir
	}

	profiles, cfgInterval := loadModalUsageProfiles(deps.ConfigDir, profile)
	interval := deps.RefreshInterval
	if interval == 0 {
		interval = cfgInterval
	}

	loadFn := deps.LoadUsage
	hasLoader := loadFn != nil
	if loadFn == nil {
		// Keep zero-deps unit tests side-effect-free without spawning ccusage.
		loadFn = func(context.Context, usage.Scope, bool) usage.CacheResult {
			return usage.CacheResult{State: usage.CacheMiss}
		}
	}

	uv := usageview.New(usageview.Config{
		Mode:            usageview.ModeEmbedded,
		Theme:           theme,
		StateDir:        deps.StateDir,
		ConfigDir:       deps.ConfigDir,
		HomeDir:         homeDir,
		InitialScope:    usage.Scope{Kind: usage.ScopeProfile, Profile: profile},
		ProfileList:     profiles,
		RefreshInterval: interval,
		LoadUsage:       loadFn,
		Now:             deps.Now,
		IsInFlight:      deps.IsInFlight,
		StatSnapshot:    deps.StatSnapshot,
	})

	vp := viewport.New(60, 12)
	theme.ApplyViewportStyles(&vp)
	m := UsageModel{
		draft:          draft,
		deps:           deps,
		theme:          theme,
		zonePrefix:     fmt.Sprintf("mu-%d-", atomic.AddUint64(&modalUsageZoneSeq, 1)),
		subMode:        UsageSubUsage,
		hasLoader:      hasLoader,
		usageView:      uv,
		viewport:       vp,
		lastRenderSize: &atomic.Uint64{},
	}
	m.scrollBy(0)
	return m
}

func resolveModalProfileName(draft *DraftState) string {
	if draft == nil {
		return ""
	}
	if draft.Inspect != nil && draft.Inspect.Effective.Profile != "" {
		return draft.Inspect.Effective.Profile
	}
	return draft.Baseline.Profile
}

func loadModalUsageProfiles(configDir, activeProfile string) ([]string, time.Duration) {
	interval := config.DefaultUsageRefreshInterval
	var profiles []string
	if configDir != "" {
		if cfg, err := config.LoadQuiet(configDir, ""); err == nil && cfg != nil {
			if d, enabled := cfg.UsageRefreshInterval(); enabled {
				interval = d
			} else {
				interval = 0
			}
			profiles = slices.Sorted(maps.Keys(cfg.Contexts))
		}
	}
	if len(profiles) == 0 && activeProfile != "" {
		profiles = []string{activeProfile}
	}
	return profiles, interval
}

// Init asynchronously loads usage data for the active scope without mutating
// the value receiver.
func (m UsageModel) Init() tea.Cmd {
	if !m.hasLoader {
		return nil
	}
	return m.usageView.Init()
}

// SetActive toggles whether Tab 3 is currently visible. Inactive Tab 3 pauses
// background polling ticks; activating Tab 3 triggers lazy initial loading.
func (m *UsageModel) SetActive(active bool) tea.Cmd {
	if !m.hasLoader {
		return nil
	}
	return m.usageView.SetActive(active)
}

// SetTheme updates styles on both the embedded usage dashboard and diagnostics viewport.
func (m *UsageModel) SetTheme(theme tui.Theme) {
	m.theme = theme
	m.usageView.SetTheme(theme)
	m.theme.ApplyViewportStyles(&m.viewport)
}

// IsCapturingInput delegates to usageview while in Usage sub-mode so active
// session filters or help overlays capture keys before modal shortcuts.
func (m UsageModel) IsCapturingInput() bool {
	if m.subMode == UsageSubUsage {
		return m.usageView.IsCapturingInput()
	}
	return false
}

// HandleEsc clears active usageview filters/overlays before the modal closes.
func (m *UsageModel) HandleEsc() bool {
	if m.subMode == UsageSubUsage {
		return m.usageView.HandleEsc()
	}
	return false
}

// SubMode returns the active Tab 3 sub-mode (Usage or Diagnostics).
func (m UsageModel) SubMode() UsageSubMode {
	return m.subMode
}

// CanConsumeEnter reports true when Tab 3 is on the Usage Sessions view where
// Enter toggles the selected session's detail drawer.
func (m UsageModel) CanConsumeEnter() bool {
	return m.subMode == UsageSubUsage && m.usageView.ActiveView() == usageview.ViewSessions
}

// UpdateTab implements TabModel for polymorphic modal hosting.
func (m UsageModel) UpdateTab(msg tea.Msg) (TabModel, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next, cmd
}

// Update handles async usage/diagnose messages, sub-mode switching, and input.
func (m UsageModel) Update(msg tea.Msg) (UsageModel, tea.Cmd) {
	if usageview.IsUsageMsg(msg) {
		var cmd tea.Cmd
		m.usageView, cmd = m.usageView.Update(msg)
		return m, cmd
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.sized = true
		maxW := max(msg.Width, 20)
		maxH := max(msg.Height, 4)
		m.viewport.Width = maxW
		m.viewport.Height = max(maxH-3, 1)
		m.scrollBy(0)
		var cmd tea.Cmd
		inner := tea.WindowSizeMsg{Width: maxW, Height: max(maxH-1, 6)}
		m.usageView, cmd = m.usageView.Update(inner)
		return m, cmd

	case diagnoseDoneMsg:
		m.diagRunning = false
		cp := msg.res
		m.lastDiag = &cp
		m.scrollBy(0)
		return m, nil

	case tea.MouseMsg:
		if idx, ok := tui.ClickedSectionPill(m.zonePrefix, 2, msg); ok {
			m.subMode = UsageSubMode(idx)
			m.scrollOffset = 0
			return m, nil
		}
		if m.subMode == UsageSubUsage {
			var cmd tea.Cmd
			m.usageView, cmd = m.usageView.Update(msg)
			return m, cmd
		}
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.scrollBy(-1)
		case tea.MouseButtonWheelDown:
			m.scrollBy(1)
		default:
		}
		return m, nil

	case tea.KeyMsg:
		if msg.Type == tea.KeyRunes && !m.IsCapturingInput() {
			switch string(msg.Runes) {
			case "D":
				if m.subMode == UsageSubUsage {
					m.subMode = UsageSubDiagnostics
					m.scrollOffset = 0
				} else {
					m.subMode = UsageSubUsage
				}
				return m, nil
			case "d":
				// Preserve F30 quick-diagnose on Tab 3 unless Trends owns 'd' (Daily).
				if m.subMode == UsageSubDiagnostics || m.usageView.ActiveView() != usageview.ViewTrends {
					m.subMode = UsageSubDiagnostics
					m.scrollOffset = 0
					return m.triggerDiagnose()
				}
			}
		}
		if m.subMode == UsageSubUsage {
			var cmd tea.Cmd
			m.usageView, cmd = m.usageView.Update(msg)
			return m, cmd
		}
		return m.handleDiagnosticsKey(msg)
	}

	if m.subMode == UsageSubUsage {
		var cmd tea.Cmd
		m.usageView, cmd = m.usageView.Update(msg)
		return m, cmd
	}
	return m, nil
}

func (m UsageModel) handleDiagnosticsKey(msg tea.KeyMsg) (UsageModel, tea.Cmd) {
	switch msg.Type {
	case tea.KeyUp:
		m.scrollBy(-1)
		return m, nil
	case tea.KeyPgUp:
		m.scrollBy(-m.pageStep())
		return m, nil
	case tea.KeyDown:
		m.scrollBy(1)
		return m, nil
	case tea.KeyPgDown:
		m.scrollBy(m.pageStep())
		return m, nil
	case tea.KeyRunes:
		switch string(msg.Runes) {
		case "j":
			m.scrollBy(1)
			return m, nil
		case "k":
			m.scrollBy(-1)
			return m, nil
		}
	default:
	}
	return m, nil
}

func (m UsageModel) triggerDiagnose() (UsageModel, tea.Cmd) {
	if m.diagRunning || m.deps.RunDiagnose == nil {
		return m, nil
	}
	m.diagRunning = true
	fn := m.deps.RunDiagnose
	return m, func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		res, err := fn(ctx)
		if err != nil && res.Err == nil {
			res.Err = err
		}
		return diagnoseDoneMsg{res: res}
	}
}

func packRenderSize(w, h int) uint64 {
	if w < 20 {
		w = 20
	} else if w > math.MaxInt32 {
		w = math.MaxInt32
	}
	if h < 1 {
		h = 1
	} else if h > math.MaxInt32 {
		h = math.MaxInt32
	}
	return (uint64(w) << 32) | uint64(h)
}

func unpackRenderSize(packed uint64) (int, int) {
	hi := (packed >> 32) & 0x7fffffff
	lo := packed & 0x7fffffff
	return int(hi), int(lo)
}

func resolveRenderDimensions(lastRenderSize *atomic.Uint64, sized bool, vpW, vpH int) (int, int) {
	if lastRenderSize != nil {
		if packed := lastRenderSize.Load(); packed != 0 {
			return unpackRenderSize(packed)
		}
	}
	if sized && vpH > 0 {
		w := vpW
		if w <= 0 {
			w = 60
		}
		return w, vpH
	}
	return 60, 8
}

func (m UsageModel) renderDimensions() (int, int) {
	return resolveRenderDimensions(m.lastRenderSize, m.sized, m.viewport.Width, m.viewport.Height)
}

func (m UsageModel) pageStep() int {
	_, h := m.renderDimensions()
	if h > 1 {
		return h - 1
	}
	return 5
}

func (m *UsageModel) scrollBy(delta int) {
	w, h := m.renderDimensions()
	rendered := splitRenderedLines(m.buildDiagnosticsLines(w))
	maxOffset := max(len(rendered)-h, 0)
	cur := min(max(m.scrollOffset, 0), maxOffset)
	m.scrollOffset = min(max(cur+delta, 0), maxOffset)
	m.viewport.Width = w
	m.viewport.Height = h
	m.viewport.SetContent(strings.Join(rendered, "\n"))
	m.viewport.SetYOffset(m.scrollOffset)
}

// View renders Tab 3 safely within width x height.
func (m UsageModel) View(width, height int) string {
	maxW := max(width, 20)
	maxH := max(height, 4)

	subBar := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		ZonePrefix:   m.zonePrefix,
		Names:        []string{"Usage", "Diagnostics"},
		CompactNames: []string{"Usage", "Diag"},
		TightNames:   []string{"Use", "Diag"},
		Active:       int(m.subMode),
		Hints:        []string{"(D / click)"},
		MinPrefixW:   56,
	}, maxW)

	if m.subMode == UsageSubUsage {
		if !m.hasLoader && m.deps.LoadUsage == nil && m.zonePrefix == "" {
			// Zero-value UsageModel fallback (no panic in zero-value tests).
			return subBar
		}
		innerH := max(maxH-1, 6)
		return subBar + "\n" + m.usageView.View(maxW, innerH)
	}

	footer := tui.RenderKeyHints(m.theme, "D:usage  d:diagnose (no restart)  j/k:scroll", maxW)
	rendered := splitRenderedLines(m.buildDiagnosticsLines(maxW))
	bodyH := max(maxH-2, 1)
	if m.lastRenderSize != nil {
		m.lastRenderSize.Store(packRenderSize(maxW, bodyH))
	}
	if len(rendered) <= bodyH {
		out := append([]string{subBar}, rendered...)
		out = append(out, footer)
		if len(out) > maxH {
			out = out[:maxH]
		}
		return strings.Join(out, "\n")
	}

	maxOffset := len(rendered) - bodyH
	offset := min(max(m.scrollOffset, 0), maxOffset)
	vp := m.viewport
	vp.Width = maxW
	vp.Height = bodyH
	vp.SetContent(strings.Join(rendered, "\n"))
	vp.SetYOffset(offset)
	return subBar + "\n" + vp.View() + "\n" + footer
}

func (m UsageModel) buildDiagnosticsLines(maxW int) []string {
	var lines []string

	// 1. Diagnose status (zero-restart)
	if m.diagRunning {
		lines = append(lines, m.theme.StatusInfo.Render(tui.Truncate("Diagnose: writing redacted report (no restart)...", maxW)))
	} else if m.lastDiag != nil {
		if m.lastDiag.Err != nil {
			lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: "Diagnose failed: " + m.lastDiag.Err.Error()}.Render(m.theme, maxW))
		} else if m.lastDiag.Path != "" {
			lines = append(lines, m.theme.StatusOK.Render(tui.Truncate("Diagnose wrote (0600, redacted): "+m.lastDiag.Path, maxW)))
		}
	}

	// 2. Live effective policy & scrubbed/exposed env inspector (names/status only)
	lines = append(lines, m.theme.Title.Render(tui.Truncate("Effective Policy & Env Inspector", maxW)))
	if m.draft != nil && m.draft.Inspect != nil {
		eff := m.draft.Inspect.Effective
		sbStatus := "sandbox active"
		if eff.SandboxDisabled {
			sbStatus = "sandbox disabled"
		}
		harnessName := nonEmptyStr(eff.Harness, nonEmptyStr(m.draft.Baseline.Harness, "unknown"))
		lines = append(lines, m.theme.Text.Render(tui.Truncate(
			fmt.Sprintf("  %s | harness=%s | gw=%s | %s | net=%s",
				nonEmptyStr(eff.Profile, "default"),
				harnessName,
				nonEmptyStr(eff.Gateway, "default"),
				sbStatus,
				nonEmptyStr(eff.NetworkMode, "outbound"),
			),
			maxW,
		)))

		renderField := func(prefix, val string, valStyle lipgloss.Style) string {
			if m.theme.NoColor {
				return valStyle.Render(tui.Truncate(prefix+val, maxW))
			}
			return tui.Truncate(m.theme.Title.Render(prefix)+valStyle.Render(val), maxW)
		}
		appendWrappedField := func(label, val string) {
			prefix := "  " + label
			for i, wLine := range wrapIndentedLine("  ", label+val, maxW) {
				if !m.theme.NoColor && i == 0 {
					if rest, ok := strings.CutPrefix(wLine, prefix); ok {
						lines = append(lines, tui.Truncate(m.theme.Title.Render(prefix)+m.theme.Text.Render(rest), maxW))
						continue
					}
				}
				lines = append(lines, m.theme.Text.Render(wLine))
			}
		}

		var capNames []string
		for _, c := range eff.ActiveCaps {
			capNames = append(capNames, c.Name)
		}
		if maxW >= 60 {
			appendWrappedField("Caps: ", nonEmptyStr(strings.Join(capNames, ", "), "none"))
			appendWrappedField("Guards: ", nonEmptyStr(strings.Join(eff.ActiveGuards, ", "), "none"))
		} else {
			lines = append(lines, renderField("  Caps: ", nonEmptyStr(strings.Join(capNames, ", "), "none"), m.theme.Text))
			lines = append(lines, renderField("  Guards: ", nonEmptyStr(strings.Join(eff.ActiveGuards, ", "), "none"), m.theme.Text))
		}
		denyCount := len(eff.DeniedPaths) + len(m.draft.NeverAllow)
		if len(eff.ReadablePaths) > 0 || len(eff.WritablePaths) > 0 || denyCount > 0 {
			lines = append(lines, renderField(
				"  Paths: ",
				fmt.Sprintf("%d RO / %d RW / %d deny", len(eff.ReadablePaths), len(eff.WritablePaths), denyCount),
				m.theme.Muted,
			))
		}
		if len(m.draft.NeverAllow) > 0 && maxW >= 60 {
			var shortNever []string
			for _, p := range m.draft.NeverAllow {
				shortNever = append(shortNever, homepath.Tilde(p, m.draft.HomeDir))
			}
			appendWrappedField("Never-Allow Paths: ", strings.Join(shortNever, ", "))
		}

		exposed := "none"
		if len(eff.EnvNames) > 0 {
			exposed = strings.Join(eff.EnvNames, ", ")
		}
		appendWrappedField("Exposed Env (names only): ", exposed)

		refNames := "none"
		if len(eff.SecretRefNames) > 0 {
			refNames = strings.Join(eff.SecretRefNames, ", ") + " (redacted)"
		}
		appendWrappedField("SOPS Secret Refs: ", refNames)
	}

	return lines
}

func wrapIndentedLine(indent, text string, maxW int) []string {
	full := indent + text
	if len([]rune(full)) <= maxW {
		return []string{full}
	}
	if maxW <= len(indent)+20 {
		wrapped := tui.WrapText(full, maxW)
		for i := range wrapped {
			wrapped[i] = tui.Truncate(wrapped[i], maxW)
		}
		return wrapped
	}
	wrapped := tui.WrapText(text, maxW-len(indent))
	out := make([]string, 0, len(wrapped))
	for _, line := range wrapped {
		out = append(out, tui.Truncate(indent+line, maxW))
	}
	return out
}

func splitRenderedLines(lines []string) []string {
	var out []string
	for _, l := range lines {
		out = append(out, strings.Split(l, "\n")...)
	}
	return out
}
