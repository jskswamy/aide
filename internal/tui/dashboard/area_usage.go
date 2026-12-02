package dashboard

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/usage"
	zone "github.com/lrstanley/bubblezone"
)

var usageZoneSeq uint64

// UsageModel implements Area 5 (Usage & Spend).
type UsageModel struct {
	state *dashboardState
	deps  Deps
	theme tui.Theme

	scope        UsageScope
	profileList  []string
	profileIdx   int
	viewMode     UsageViewMode
	loading      bool
	loaded       bool
	confirmSetup bool
	report       UsageReport
	loadErr      string
	infoMsg      string
	viewport     viewport.Model
	zonePrefix   string
	width        int
	height       int
}

// NewUsageModel constructs Area 5's BubbleTea sub-model.
func NewUsageModel(state *dashboardState, deps Deps, theme tui.Theme) UsageModel {
	tui.EnsureZoneManager()
	if deps.LoadUsage == nil {
		deps.LoadUsage = DefaultUsageLoader(state.configDir, state.cwd, state.homeDir)
	}
	if deps.SetupUsage == nil {
		deps.SetupUsage = usage.SetupPiStores
	}
	vp := viewport.New(60, 12)
	theme.ApplyViewportStyles(&vp)
	m := UsageModel{
		state:      state,
		deps:       deps,
		theme:      theme,
		scope:      UsageScopeAll,
		viewport:   vp,
		zonePrefix: fmt.Sprintf("usg-%d-", atomic.AddUint64(&usageZoneSeq, 1)),
		width:      76,
		height:     18,
	}
	m.SyncFromState()
	return m
}

// Init asynchronously fetches ccusage data.
func (m UsageModel) Init() tea.Cmd {
	return m.loadUsageCmd()
}

// EnsureLoaded triggers a ccusage fetch if not yet loaded.
func (m *UsageModel) EnsureLoaded() tea.Cmd {
	if m.loaded || m.loading {
		return nil
	}
	return m.loadUsageCmd()
}

// SyncFromState refreshes the profile list from state.cfg.
func (m *UsageModel) SyncFromState() {
	if m.state.cfg == nil {
		m.profileList = nil
		return
	}
	m.profileList = slices.Sorted(maps.Keys(m.state.cfg.Contexts))
	if m.profileIdx >= len(m.profileList) {
		m.profileIdx = 0
	}
}

// SetSize updates viewport dimensions.
func (m *UsageModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	m.viewport.Width = m.width
	m.viewport.Height = max(m.height-5, 2)
	m.syncViewport()
}

// IsCapturingInput reports whether a confirmation prompt is active.
func (m UsageModel) IsCapturingInput() bool {
	return m.confirmSetup
}

// HandleEsc clears confirmation prompt without quitting.
func (m *UsageModel) HandleEsc() bool {
	if m.confirmSetup {
		m.confirmSetup = false
		return true
	}
	return false
}

// Update handles ccusage load results and keyboard shortcuts.
func (m UsageModel) Update(msg tea.Msg) (UsageModel, tea.Cmd) {
	switch msg := msg.(type) {
	case usageLoadedMsg:
		m.loading = false
		m.loaded = true
		if msg.err != nil {
			m.loadErr = msg.err.Error()
		} else {
			m.loadErr = ""
			m.report = msg.report
		}
		m.syncViewport()
		return m, nil

	case usageSetupDoneMsg:
		m.confirmSetup = false
		if msg.err != nil {
			m.loadErr = msg.err.Error()
		} else {
			m.loadErr = ""
			m.infoMsg = "Updated ccusage Pi named stores"
		}
		return m, m.loadUsageCmd()
	}

	if mm, isMouse := msg.(tea.MouseMsg); isMouse {
		if m.confirmSetup {
			return m, nil
		}
		switch mm.Button {
		case tea.MouseButtonWheelUp:
			m.viewport.ScrollUp(1)
		case tea.MouseButtonWheelDown:
			m.viewport.ScrollDown(1)
		case tea.MouseButtonLeft:
			if mm.Action == tea.MouseActionPress && zone.DefaultManager != nil && m.zonePrefix != "" {
				for i := range 3 {
					if zone.Get(m.zonePrefix + "view-" + strconv.Itoa(i)).InBounds(mm) {
						m.viewMode = UsageViewMode(i)
						m.syncViewport()
						return m, nil
					}
				}
				if zone.Get(m.zonePrefix + "scope-all").InBounds(mm) {
					m.scope = UsageScopeAll
					return m, m.loadUsageCmd()
				}
				if zone.Get(m.zonePrefix + "scope-cycle").InBounds(mm) {
					m.cycleScope()
					return m, m.loadUsageCmd()
				}
				for i := range m.profileList {
					if zone.Get(m.zonePrefix + "scope-" + strconv.Itoa(i)).InBounds(mm) {
						m.scope = UsageScopeProfile
						m.profileIdx = i
						return m, m.loadUsageCmd()
					}
				}
			}
		default:
		}
		return m, nil
	}

	km, ok := msg.(tea.KeyMsg)
	if !ok {
		return m, nil
	}

	if m.confirmSetup {
		if km.Type == tea.KeyEsc {
			m.confirmSetup = false
			return m, nil
		}
		if km.Type == tea.KeyRunes {
			switch strings.ToLower(string(km.Runes)) {
			case "y":
				m.confirmSetup = false
				setupFn := m.deps.SetupUsage
				cfg := m.state.cfg
				home := m.state.homeDir
				return m, func() tea.Msg {
					var out bytes.Buffer
					err := setupFn(cfg, home, strings.NewReader("y\n"), &out, true, false)
					return usageSetupDoneMsg{err: err}
				}
			case "n":
				m.confirmSetup = false
				return m, nil
			}
		}
		return m, nil
	}

	switch km.Type {
	case tea.KeyLeft:
		m.viewMode = (m.viewMode + 2) % 3
		m.syncViewport()
		return m, nil
	case tea.KeyRight:
		m.viewMode = (m.viewMode + 1) % 3
		m.syncViewport()
		return m, nil
	case tea.KeyRunes:
		switch string(km.Runes) {
		case "[", "h":
			m.viewMode = (m.viewMode + 2) % 3
			m.syncViewport()
			return m, nil
		case "]", "l":
			m.viewMode = (m.viewMode + 1) % 3
			m.syncViewport()
			return m, nil
		case "p":
			m.cycleScope()
			return m, m.loadUsageCmd()
		case "m":
			m.viewMode = (m.viewMode + 1) % 3
			m.syncViewport()
			return m, nil
		case "s":
			m.confirmSetup = true
			return m, nil
		case "r":
			return m, m.loadUsageCmd()
		case "j":
			m.viewport.ScrollDown(1)
			return m, nil
		case "k":
			m.viewport.ScrollUp(1)
			return m, nil
		}
	case tea.KeyUp:
		m.viewport.ScrollUp(1)
		return m, nil
	case tea.KeyDown:
		m.viewport.ScrollDown(1)
		return m, nil
	case tea.KeyPgUp:
		m.viewport.PageUp()
		return m, nil
	case tea.KeyPgDown:
		m.viewport.PageDown()
		return m, nil
	default:
	}

	return m, nil
}

func (m *UsageModel) cycleScope() {
	if len(m.profileList) == 0 {
		m.scope = UsageScopeAll
		return
	}
	if m.scope == UsageScopeAll {
		m.scope = UsageScopeProfile
		m.profileIdx = 0
		return
	}
	if m.profileIdx+1 < len(m.profileList) {
		m.profileIdx++
		return
	}
	m.scope = UsageScopeAll
}

func (m UsageModel) selectedProfile() string {
	if m.scope == UsageScopeAll {
		return ""
	}
	if m.profileIdx >= 0 && m.profileIdx < len(m.profileList) {
		return m.profileList[m.profileIdx]
	}
	return m.state.profileHint
}

func (m *UsageModel) loadUsageCmd() tea.Cmd {
	m.loading = true
	fn := m.deps.LoadUsage
	scope := m.scope
	prof := m.selectedProfile()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		rep, err := fn(ctx, scope, prof)
		return usageLoadedMsg{report: rep, err: err}
	}
}

func (m *UsageModel) syncViewport() {
	m.viewport.SetContent(strings.Join(m.buildBodyLines(max(m.width, 16)), "\n"))
}

// View renders the Usage & Spend dashboard area.
func (m UsageModel) View(width, height int) string {
	maxW := max(width, 16)
	var lines []string
	lines = append(lines, formatSectionHeader(m.theme, "Usage & Spend (ccusage)", maxW))

	if m.confirmSetup {
		lines = append(lines, tui.Banner{
			Level:   tui.BannerAction,
			Prefix:  "?",
			Message: "Configure ccusage Pi named stores for isolated profiles?",
			Hint:    "y:confirm  n/Esc:cancel",
		}.Render(m.theme, maxW))
		return strings.Join(lines, "\n")
	}

	lines = append(lines, m.renderViewPills(maxW))
	lines = append(lines, m.renderScopePills(maxW))
	if height >= 12 {
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
	}

	if m.infoMsg != "" {
		lines = append(lines, m.theme.StatusInfo.Render(tui.Truncate(m.infoMsg, maxW)))
	}
	usedLines := len(lines) + 1 // +1 for footer
	m.viewport.Width = maxW
	m.viewport.Height = max(height-usedLines, 2)
	m.viewport.SetContent(strings.Join(m.buildBodyLines(maxW), "\n"))
	lines = append(lines, m.viewport.View())
	lines = append(lines, tui.RenderKeyHints(m.theme, "p/click:scope  m/click:view  s:setup Pi  r:refresh  j/k:scroll", maxW))
	return strings.Join(lines, "\n")
}

func (m UsageModel) renderViewPills(maxW int) string {
	modeNames := []string{"Daily", "Sessions", "Models"}
	var pills []string
	for i, name := range modeNames {
		var rendered string
		switch {
		case m.theme.NoColor && UsageViewMode(i) == m.viewMode:
			rendered = "[" + name + "]"
		case m.theme.NoColor:
			rendered = " " + name + " "
		case UsageViewMode(i) == m.viewMode:
			rendered = m.theme.TabActive.Padding(0, 1).Render(name)
		default:
			rendered = m.theme.TabInactive.Padding(0, 1).Render(name)
		}
		if zone.DefaultManager != nil && m.zonePrefix != "" {
			rendered = zone.Mark(m.zonePrefix+"view-"+strconv.Itoa(i), rendered)
		}
		pills = append(pills, rendered)
	}
	prefix := m.theme.Muted.Render("View: ")
	hint := " " + m.theme.Muted.Render("(m / click)")
	line := prefix + strings.Join(pills, " ") + hint
	if lipgloss.Width(line) <= maxW {
		return line
	}
	lineNoHint := prefix + strings.Join(pills, " ")
	if lipgloss.Width(lineNoHint) <= maxW {
		return lineNoHint
	}
	return tui.Truncate(lineNoHint, maxW)
}

func (m UsageModel) renderScopePills(maxW int) string {
	markPill := func(id, text string, active bool) string {
		var rendered string
		switch {
		case m.theme.NoColor && active:
			rendered = "[" + text + "]"
		case m.theme.NoColor:
			rendered = " " + text + " "
		case active:
			rendered = m.theme.TabActive.Padding(0, 1).Render(text)
		default:
			rendered = m.theme.TabInactive.Padding(0, 1).Render(text)
		}
		if zone.DefaultManager != nil && m.zonePrefix != "" {
			rendered = zone.Mark(m.zonePrefix+id, rendered)
		}
		return rendered
	}

	prefix := m.theme.Muted.Render("Scope: ")
	allPill := markPill("scope-all", "All Profiles", m.scope == UsageScopeAll)
	pills := []string{allPill}
	for i, p := range m.profileList {
		active := m.scope == UsageScopeProfile && i == m.profileIdx
		pills = append(pills, markPill("scope-"+strconv.Itoa(i), p, active))
	}
	hint := " " + m.theme.Muted.Render("(p / click)")
	line := prefix + strings.Join(pills, " ") + hint
	if lipgloss.Width(line) <= maxW {
		return line
	}
	lineNoHint := prefix + strings.Join(pills, " ")
	if lipgloss.Width(lineNoHint) <= maxW {
		return lineNoHint
	}
	// Compact fallback when there are many profiles.
	activeProf := nonEmpty(m.selectedProfile(), "default")
	if m.scope == UsageScopeProfile {
		compact := prefix + allPill + " " + markPill("scope-cycle", "Profile: "+activeProf, true)
		if lipgloss.Width(compact) <= maxW {
			return compact
		}
	}
	return tui.Truncate(lineNoHint, maxW)
}

func (m UsageModel) buildBodyLines(maxW int) []string {
	var lines []string
	switch {
	case m.loading:
		lines = append(lines, m.theme.Muted.Render(tui.Truncate("  loading ccusage...", maxW)))
		return lines
	case m.loadErr != "":
		errText := m.loadErr
		if strings.Contains(errText, "signal: killed") || strings.Contains(errText, "deadline exceeded") {
			errText = "ccusage timed out reading token usage logs (press r to retry)"
		}
		lines = append(lines, tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: errText}.Render(m.theme, maxW))
		return lines
	case m.report.Unavailable != "":
		unavail := m.report.Unavailable
		if strings.Contains(unavail, "signal: killed") || strings.Contains(unavail, "deadline exceeded") {
			unavail = "ccusage timed out reading token usage logs (press r to retry)"
		}
		lines = append(lines, tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: unavail}.Render(m.theme, maxW))
		return lines
	}

	summary := fmt.Sprintf("Total: $%.2f  (%s tokens: %s in / %s out / %s cache)",
		m.report.TotalCostUSD,
		formatCount(m.report.TotalTokens),
		formatCount(m.report.InputTokens),
		formatCount(m.report.OutputTokens),
		formatCount(m.report.CacheTokens),
	)
	if lipgloss.Width(summary) > maxW {
		summary = fmt.Sprintf("Total: $%.2f  (%s tok: %s in / %s out / %s cache)",
			m.report.TotalCostUSD,
			formatCount(m.report.TotalTokens),
			formatCount(m.report.InputTokens),
			formatCount(m.report.OutputTokens),
			formatCount(m.report.CacheTokens),
		)
	}
	lines = append(lines, m.theme.StatusOK.Render(tui.Truncate(summary, maxW)))
	for _, w := range m.report.Warnings {
		lines = append(lines, m.theme.StatusWarn.Render(tui.Truncate("Warning: "+w, maxW)))
	}

	switch m.viewMode {
	case UsageViewDaily:
		if len(m.report.Days) == 0 {
			lines = append(lines, m.theme.Muted.Render(tui.Truncate("  (no daily rows)", maxW)))
		} else {
			lines = append(lines, m.theme.Title.Render(tui.Truncate("  DATE        COST       TOKENS          MODELS", maxW)))
			for _, d := range m.report.Days {
				if m.theme.NoColor {
					row := fmt.Sprintf("  %-10s  $%8.2f  %14s tok  %s", d.Date, d.TotalCostUSD, formatCount(d.TotalTokens), strings.Join(d.Models, ","))
					lines = append(lines, m.theme.Text.Render(tui.Truncate(row, maxW)))
				} else {
					dateCol := m.theme.Text.Render(fmt.Sprintf("  %-10s  ", d.Date))
					costCol := m.theme.StatusInfo.Render(fmt.Sprintf("$%8.2f", d.TotalCostUSD))
					tokCol := m.theme.Text.Render(fmt.Sprintf("  %14s tok  ", formatCount(d.TotalTokens)))
					modCol := m.theme.Muted.Render(strings.Join(d.Models, ","))
					lines = append(lines, tui.Truncate(dateCol+costCol+tokCol+modCol, maxW))
				}
			}
		}
	case UsageViewSessions:
		if len(m.report.Sessions) == 0 {
			lines = append(lines, m.theme.Muted.Render(tui.Truncate("  (no session breakdown available from ccusage)", maxW)))
		} else {
			lines = append(lines, m.theme.Title.Render(tui.Truncate("  SESSION                     COST       TOKENS          LAST ACTIVITY", maxW)))
		}
		for _, s := range m.report.Sessions {
			shortID := tui.Truncate(s.SessionID, 26)
			if m.theme.NoColor {
				row := fmt.Sprintf("  %-26s  $%8.2f  %14s tok  %s", shortID, s.TotalCostUSD, formatCount(s.TotalTokens), s.LastActivity)
				lines = append(lines, m.theme.Text.Render(tui.Truncate(row, maxW)))
			} else {
				idCol := m.theme.Text.Render(fmt.Sprintf("  %-26s  ", shortID))
				costCol := m.theme.StatusInfo.Render(fmt.Sprintf("$%8.2f", s.TotalCostUSD))
				tokCol := m.theme.Text.Render(fmt.Sprintf("  %14s tok  ", formatCount(s.TotalTokens)))
				actCol := m.theme.Muted.Render(s.LastActivity)
				lines = append(lines, tui.Truncate(idCol+costCol+tokCol+actCol, maxW))
			}
		}
	case UsageViewModels:
		if len(m.report.Models) == 0 {
			lines = append(lines, m.theme.Muted.Render(tui.Truncate("  (no per-model breakdown available)", maxW)))
		} else {
			lines = append(lines, m.theme.Title.Render(tui.Truncate("  MODEL                       COST       TOKENS          ACTIVE DAYS", maxW)))
		}
		for _, mod := range m.report.Models {
			shortMod := tui.Truncate(mod.Model, 26)
			daysLabel := fmt.Sprintf("(%d days)", mod.Days)
			if mod.Days == 1 {
				daysLabel = "(1 day)"
			}
			if m.theme.NoColor {
				row := fmt.Sprintf("  %-26s  $%8.2f  %14s tok  %s", shortMod, mod.TotalCostUSD, formatCount(mod.TotalTokens), daysLabel)
				lines = append(lines, m.theme.Text.Render(tui.Truncate(row, maxW)))
			} else {
				modCol := m.theme.Text.Render(fmt.Sprintf("  %-26s  ", shortMod))
				costCol := m.theme.StatusInfo.Render(fmt.Sprintf("$%8.2f", mod.TotalCostUSD))
				tokCol := m.theme.Text.Render(fmt.Sprintf("  %14s tok  ", formatCount(mod.TotalTokens)))
				daysCol := m.theme.Muted.Render(daysLabel)
				lines = append(lines, tui.Truncate(modCol+costCol+tokCol+daysCol, maxW))
			}
		}
	}
	return lines
}

// DefaultUsageLoader returns a usage loader that invokes ccusage daily --json
// (and best-effort ccusage session --json) scoped via internal/usage.
func DefaultUsageLoader(configDir, cwd, homeDir string) func(ctx context.Context, scope UsageScope, profile string) (UsageReport, error) {
	return func(ctx context.Context, scope UsageScope, profile string) (UsageReport, error) {
		rep, err := usage.LoadReport(ctx, configDir, cwd, homeDir, scope == UsageScopeAll, profile, true)
		return fromUsageReport(rep, scope), err
	}
}

// ParseCCUsageDailyJSON parses `ccusage daily --json` output into a UsageReport.
func ParseCCUsageDailyJSON(raw []byte, scope UsageScope, profile string) (UsageReport, error) {
	rep, err := usage.ParseCCUsageDailyJSON(raw, scope == UsageScopeAll, profile)
	if err != nil {
		return UsageReport{}, err
	}
	return fromUsageReport(rep, scope), nil
}

// ParseCCUsageSessionJSON parses `ccusage session --json` output.
func ParseCCUsageSessionJSON(raw []byte) ([]UsageSession, error) {
	sessions, err := usage.ParseCCUsageSessionJSON(raw)
	if err != nil {
		return nil, err
	}
	out := make([]UsageSession, 0, len(sessions))
	for _, s := range sessions {
		out = append(out, UsageSession{
			SessionID:    s.SessionID,
			LastActivity: s.LastActivity,
			Models:       s.Models,
			TotalTokens:  s.TotalTokens,
			TotalCostUSD: s.TotalCostUSD,
		})
	}
	return out, nil
}

func fromUsageReport(r usage.Report, scope UsageScope) UsageReport {
	out := UsageReport{
		Scope:        scope,
		ProfileName:  r.Scope.Profile,
		TotalCostUSD: r.TotalCostUSD,
		InputTokens:  r.InputTokens,
		OutputTokens: r.OutputTokens,
		CacheTokens:  r.CacheTokens,
		TotalTokens:  r.TotalTokens,
		Warnings:     r.Warnings,
		Unavailable:  r.Unavailable,
	}
	for _, d := range r.Days {
		out.Days = append(out.Days, UsageDay{
			Date:         d.Period,
			Models:       d.Models,
			InputTokens:  d.InputTokens,
			OutputTokens: d.OutputTokens,
			CacheTokens:  d.CacheTokens,
			TotalTokens:  d.TotalTokens,
			TotalCostUSD: d.TotalCostUSD,
		})
	}
	for _, s := range r.Sessions {
		out.Sessions = append(out.Sessions, UsageSession{
			SessionID:    s.SessionID,
			LastActivity: s.LastActivity,
			Models:       s.Models,
			TotalTokens:  s.TotalTokens,
			TotalCostUSD: s.TotalCostUSD,
		})
	}
	for _, m := range r.Models {
		out.Models = append(out.Models, UsageModelEntry{
			Model:        m.Model,
			Days:         m.Days,
			TotalTokens:  m.TotalTokens,
			TotalCostUSD: m.TotalCostUSD,
		})
	}
	return out
}

func formatCount(n int64) string {
	return usage.FormatCount(n)
}
