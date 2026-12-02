package modal

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"time"

	"github.com/charmbracelet/bubbles/viewport"
	tea "github.com/charmbracelet/bubbletea"
	"github.com/charmbracelet/lipgloss"
	"github.com/jskswamy/aide/internal/diag"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/usage"
)

type usageLoadedMsg struct {
	report UsageReport
	err    error
}

type diagnoseDoneMsg struct {
	res DiagnoseResult
}

// DefaultUsageLoader returns a Tab 3 usage loader invoking ccusage daily --json
// with aide profile environment scoping, ScrubEnv, IsolatePiStores, and a 5s timeout.
func DefaultUsageLoader(configDir, cwd, homeDir string) func(ctx context.Context, scope UsageScope, profile string) (UsageReport, error) {
	return func(ctx context.Context, scope UsageScope, profile string) (UsageReport, error) {
		rep, err := usage.LoadReport(ctx, configDir, cwd, homeDir, scope == UsageScopeAll, profile, false)
		return fromUsageReport(rep, scope), err
	}
}

// ParseCCUsageJSON parses ccusage daily --json output into a UsageReport.
func ParseCCUsageJSON(raw []byte, scope UsageScope, profile string) (UsageReport, error) {
	rep, err := usage.ParseCCUsageDailyJSON(raw, scope == UsageScopeAll, profile)
	if err != nil {
		return UsageReport{}, err
	}
	return fromUsageReport(rep, scope), nil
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
	return out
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
type UsageModel struct {
	draft          *DraftState
	deps           UsageDeps
	theme          tui.Theme
	scope          UsageScope
	loading        bool
	report         UsageReport
	loadErr        string
	diagRunning    bool
	lastDiag       *DiagnoseResult
	viewport       viewport.Model
	scrollOffset   int
	sized          bool
	lastRenderSize *atomic.Uint64
}

// NewUsageModel creates Tab 3's sub-model backed by draft and deps.
func NewUsageModel(draft *DraftState, deps UsageDeps, theme tui.Theme) UsageModel {
	vp := viewport.New(60, 12)
	theme.ApplyViewportStyles(&vp)
	m := UsageModel{
		draft:          draft,
		deps:           deps,
		theme:          theme,
		scope:          UsageScopeProfile,
		loading:        deps.LoadUsage != nil,
		viewport:       vp,
		lastRenderSize: &atomic.Uint64{},
	}
	m.scrollBy(0)
	return m
}

// Init asynchronously loads usage data for the active profile.
func (m UsageModel) Init() tea.Cmd {
	return m.loadUsageCmd()
}

// SetTheme updates styles on the model and viewport.
func (m *UsageModel) SetTheme(theme tui.Theme) {
	m.theme = theme
	m.theme.ApplyViewportStyles(&m.viewport)
}

// IsCapturingInput reports false because Tab 3 uses single-key shortcuts only.
func (m UsageModel) IsCapturingInput() bool {
	return false
}

// UpdateTab implements TabModel for polymorphic modal hosting.
func (m UsageModel) UpdateTab(msg tea.Msg) (TabModel, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next, cmd
}

// Update handles async load/diagnose completions and keyboard actions.
func (m UsageModel) Update(msg tea.Msg) (UsageModel, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.sized = true
		maxW := max(msg.Width, 20)
		maxH := max(msg.Height, 4)
		m.viewport.Width = maxW
		m.viewport.Height = max(maxH-2, 1)
		m.scrollBy(0)
		return m, nil
	case usageLoadedMsg:
		m.loading = false
		if msg.err != nil {
			m.loadErr = msg.err.Error()
		} else {
			m.loadErr = ""
			m.report = msg.report
		}
		m.scrollOffset = 0
		m.scrollBy(0)
		return m, nil
	case diagnoseDoneMsg:
		m.diagRunning = false
		cp := msg.res
		m.lastDiag = &cp
		m.scrollBy(0)
		return m, nil
	case tea.KeyMsg:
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
			case "p":
				if m.scope == UsageScopeProfile {
					m.scope = UsageScopeAll
				} else {
					m.scope = UsageScopeProfile
				}
				return m, m.loadUsageCmd()
			case "d":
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
		default:
		}
	case tea.MouseMsg:
		switch msg.Button {
		case tea.MouseButtonWheelUp:
			m.scrollBy(-1)
		case tea.MouseButtonWheelDown:
			m.scrollBy(1)
		default:
		}
		return m, nil
	}
	return m, nil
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
	rendered := splitRenderedLines(m.buildBodyLines(w))
	maxOffset := max(len(rendered)-h, 0)
	cur := min(max(m.scrollOffset, 0), maxOffset)
	m.scrollOffset = min(max(cur+delta, 0), maxOffset)
	m.viewport.Width = w
	m.viewport.Height = h
	m.viewport.SetContent(strings.Join(rendered, "\n"))
	m.viewport.SetYOffset(m.scrollOffset)
}

func (m *UsageModel) loadUsageCmd() tea.Cmd {
	if m.deps.LoadUsage == nil {
		return nil
	}
	m.loading = true
	fn := m.deps.LoadUsage
	scope := m.scope
	profile := ""
	if m.draft != nil {
		profile = m.draft.Baseline.Profile
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), 6*time.Second)
		defer cancel()
		rep, err := fn(ctx, scope, profile)
		return usageLoadedMsg{report: rep, err: err}
	}
}

// View renders Tab 3 safely within width x height.
func (m UsageModel) View(width, height int) string {
	maxW := max(width, 20)
	maxH := max(height, 4)

	header := m.theme.SectionHeader.Render(tui.Truncate("Usage & Diagnostics", maxW))
	footer := tui.RenderKeyHints(m.theme, "p:toggle profile/--all  d:diagnose (no restart)  j/k:scroll", maxW)

	rendered := splitRenderedLines(m.buildBodyLines(maxW))
	bodyH := max(maxH-2, 1)
	if m.lastRenderSize != nil {
		m.lastRenderSize.Store(packRenderSize(maxW, bodyH))
	}
	if len(rendered) <= bodyH {
		out := append([]string{header}, rendered...)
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
	return header + "\n" + vp.View() + "\n" + footer
}

func (m UsageModel) buildBodyLines(maxW int) []string {
	var lines []string

	// 1. Usage summary
	scopeLabel := "Profile: " + nonEmptyStr(m.profileName(), "default")
	if m.scope == UsageScopeAll {
		scopeLabel = "All profiles (--all)"
	}
	lines = append(lines, m.theme.Title.Render(tui.Truncate("ccusage ("+scopeLabel+")", maxW)))
	switch {
	case m.loading:
		lines = append(lines, m.theme.Muted.Render(tui.Truncate("  loading ccusage...", maxW)))
	case m.loadErr != "":
		errText := m.loadErr
		if strings.Contains(errText, "signal: killed") || strings.Contains(errText, "deadline exceeded") {
			errText = "ccusage timed out reading token usage logs (press r or reopen to retry)"
		}
		lines = append(lines, tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: errText}.Render(m.theme, maxW))
	case m.report.Unavailable != "":
		unavail := m.report.Unavailable
		if strings.Contains(unavail, "signal: killed") || strings.Contains(unavail, "deadline exceeded") {
			unavail = "ccusage timed out reading token usage logs (press r or reopen to retry)"
		}
		lines = append(lines, tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: unavail}.Render(m.theme, maxW))
	default:
		summary := fmt.Sprintf("  Total: $%.2f  (%s tokens: %s in / %s out)",
			m.report.TotalCostUSD,
			formatCount(m.report.TotalTokens),
			formatCount(m.report.InputTokens),
			formatCount(m.report.OutputTokens),
		)
		if lipgloss.Width(summary) > maxW {
			summary = fmt.Sprintf("  Total: $%.2f  (%s tok: %s in / %s out)",
				m.report.TotalCostUSD,
				formatCount(m.report.TotalTokens),
				formatCount(m.report.InputTokens),
				formatCount(m.report.OutputTokens),
			)
		}
		lines = append(lines, m.theme.StatusOK.Render(tui.Truncate(summary, maxW)))
		start := 0
		if len(m.report.Days) > 4 {
			start = len(m.report.Days) - 4
		}
		for _, day := range m.report.Days[start:] {
			models := strings.Join(day.Models, ",")
			row := fmt.Sprintf("  %s  $%.2f  %s tok  %s", day.Date, day.TotalCostUSD, formatCount(day.TotalTokens), models)
			lines = append(lines, m.theme.Muted.Render(tui.Truncate(row, maxW)))
		}
	}

	// 2. Diagnose status (zero-restart)
	if m.diagRunning {
		lines = append(lines, m.theme.StatusInfo.Render(tui.Truncate("Diagnose: writing redacted report (no restart)...", maxW)))
	} else if m.lastDiag != nil {
		if m.lastDiag.Err != nil {
			lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: "Diagnose failed: " + m.lastDiag.Err.Error()}.Render(m.theme, maxW))
		} else if m.lastDiag.Path != "" {
			lines = append(lines, m.theme.StatusOK.Render(tui.Truncate("Diagnose wrote (0600, redacted): "+m.lastDiag.Path, maxW)))
		}
	}

	// 3. Live effective policy & scrubbed/exposed env inspector (names/status only)
	lines = append(lines, tui.RenderDivider(m.theme, maxW))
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

func (m UsageModel) profileName() string {
	if m.draft != nil {
		if m.draft.Inspect != nil && m.draft.Inspect.Effective.Profile != "" {
			return m.draft.Inspect.Effective.Profile
		}
		return m.draft.Baseline.Profile
	}
	return ""
}

func formatCount(n int64) string {
	return usage.FormatCount(n)
}
