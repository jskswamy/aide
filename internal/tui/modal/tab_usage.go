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
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/diag"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/usageview"
	"github.com/jskswamy/aide/internal/usage"
)

const (
	modalUsageLoadTimeout    = 35 * time.Second
	modalUsageFastPoll       = time.Second
	modalUsageIdlePoll       = 30 * time.Second
	modalUsagePollSafetyCap  = 45 * time.Second
	modalUsageUnlockDebounce = 2
)

type usageLoadedMsg struct {
	gen      uint64
	scopeKey string
	forced   bool
	res      usage.CacheResult
}

type usageTickMsg struct {
	gen  uint64
	fast bool
}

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
type UsageModel struct {
	draft              *DraftState
	deps               UsageDeps
	theme              tui.Theme
	scope              usage.Scope
	active             bool
	loaded             bool
	refreshing         bool
	forceInFlight      bool
	gen                uint64
	refreshRequestedAt time.Time
	unlockedStreak     int
	lastModTime        time.Time
	lastSize           int64
	result             usage.CacheResult
	diagRunning        bool
	lastDiag           *DiagnoseResult
	viewport           viewport.Model
	scrollOffset       int
	sized              bool
	lastRenderSize     *atomic.Uint64
}

// NewUsageModel creates Tab 3's sub-model backed by draft and deps.
// It starts inactive and unloaded so opening Tab 1 never triggers usage spawns.
func NewUsageModel(draft *DraftState, deps UsageDeps, theme tui.Theme) UsageModel {
	vp := viewport.New(60, 12)
	theme.ApplyViewportStyles(&vp)
	m := UsageModel{
		draft:          draft,
		deps:           deps,
		theme:          theme,
		scope:          usage.Scope{Kind: usage.ScopeProfile},
		viewport:       vp,
		lastRenderSize: &atomic.Uint64{},
	}
	m.scope = m.currentScope()
	m.scrollBy(0)
	return m
}

// Init asynchronously loads usage data for the active scope without mutating
// the value receiver.
func (m UsageModel) Init() tea.Cmd {
	return m.makeLoadCmd(m.gen, m.currentScope(), false)
}

// SetActive toggles whether Tab 3 is currently visible. Inactive Tab 3 pauses
// background polling ticks; activating Tab 3 triggers lazy initial loading or
// checks whether the cached snapshot changed on disk.
func (m *UsageModel) SetActive(active bool) tea.Cmd {
	was := m.active
	m.active = active
	if !active || was {
		return nil
	}
	if m.deps.LoadUsage == nil {
		return nil
	}
	if !m.loaded {
		return m.reloadScope(false)
	}
	if m.snapshotChangedOnDisk() || m.snapshotDueForRefresh() || m.refreshing {
		return m.reloadScope(false)
	}
	return m.scheduleTick(false)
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

// Update handles async load/tick/diagnose completions and keyboard actions.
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
		if msg.gen != m.gen || msg.scopeKey != m.currentScope().Key() {
			return m, nil
		}
		m.loaded = true
		m.result = msg.res
		m.lastModTime = msg.res.SnapshotModTime
		m.lastSize = msg.res.SnapshotSize
		if msg.res.Refreshing {
			if !m.refreshing {
				m.refreshRequestedAt = m.now().UTC()
			}
			m.refreshing = true
			if msg.forced {
				m.forceInFlight = true
			}
			m.unlockedStreak = 0
		} else {
			m.refreshing = false
			m.forceInFlight = false
			m.unlockedStreak = 0
		}
		m.scrollBy(0)
		if !m.active {
			return m, nil
		}
		return m, m.scheduleTick(m.refreshing)

	case usageTickMsg:
		if !m.active || msg.gen != m.gen {
			return m, nil
		}
		return m.handlePollTick()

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
				if m.scope.Kind == usage.ScopeAll {
					m.scope = usage.Scope{Kind: usage.ScopeProfile, Profile: m.profileName()}
				} else {
					m.scope = usage.Scope{Kind: usage.ScopeAll}
				}
				m.scrollOffset = 0
				return m, m.reloadScope(false)
			case "r":
				return m, m.reloadScope(true)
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

func (m UsageModel) handlePollTick() (UsageModel, tea.Cmd) {
	if !m.refreshing {
		if m.snapshotChangedOnDisk() || m.snapshotDueForRefresh() {
			return m, m.reloadScope(false)
		}
		return m, m.scheduleTick(false)
	}

	if m.snapshotChangedOnDisk() {
		return m, m.reloadScope(false)
	}

	if snap := m.result.Snapshot; snap != nil && !m.refreshRequestedAt.IsZero() {
		if (!snap.UpdatedAt.IsZero() && snap.UpdatedAt.After(m.refreshRequestedAt)) ||
			(!snap.LastAttemptAt.IsZero() && snap.LastAttemptAt.After(m.refreshRequestedAt)) {
			m.refreshing = false
			m.forceInFlight = false
			m.unlockedStreak = 0
			return m, m.scheduleTick(false)
		}
	}

	if !m.refreshRequestedAt.IsZero() && m.now().UTC().Sub(m.refreshRequestedAt) >= modalUsagePollSafetyCap {
		m.refreshing = false
		m.forceInFlight = false
		m.unlockedStreak = 0
		return m, m.reloadScope(false)
	}

	if m.isInFlight() {
		m.unlockedStreak = 0
		return m, m.scheduleTick(true)
	}
	m.unlockedStreak++
	if m.unlockedStreak >= modalUsageUnlockDebounce {
		m.refreshing = false
		m.forceInFlight = false
		m.unlockedStreak = 0
		return m, m.reloadScope(false)
	}
	return m, m.scheduleTick(true)
}

func (m UsageModel) now() time.Time {
	if m.deps.Now != nil {
		return m.deps.Now()
	}
	return time.Now()
}

func (m UsageModel) isInFlight() bool {
	if m.deps.StateDir == "" {
		return false
	}
	cacheDir := usage.CacheDir(m.deps.StateDir)
	if m.deps.IsInFlight != nil {
		return m.deps.IsInFlight(cacheDir)
	}
	return usage.IsRefreshInFlight(cacheDir)
}

func (m UsageModel) snapshotChangedOnDisk() bool {
	if m.deps.StateDir == "" {
		return false
	}
	cacheDir := usage.CacheDir(m.deps.StateDir)
	statFn := m.deps.StatSnapshot
	if statFn == nil {
		statFn = usage.StatSnapshot
	}
	mt, sz, ok := statFn(cacheDir, m.currentScope())
	if !ok {
		return false
	}
	return !mt.Equal(m.lastModTime) || sz != m.lastSize
}

func (m UsageModel) effectiveRefreshInterval() time.Duration {
	if m.deps.RefreshInterval > 0 {
		return m.deps.RefreshInterval
	}
	if m.deps.ConfigDir != "" {
		if cfg, err := config.LoadQuiet(m.deps.ConfigDir, ""); err == nil && cfg != nil {
			interval, enabled := cfg.UsageRefreshInterval()
			if !enabled {
				return 0
			}
			return interval
		}
	}
	return 0
}

func (m UsageModel) snapshotDueForRefresh() bool {
	interval := m.effectiveRefreshInterval()
	if interval <= 0 || m.result.State == usage.CacheUnavailable {
		return false
	}
	now := m.now().UTC()
	snap := m.result.Snapshot
	if snap != nil && !snap.LastAttemptAt.IsZero() && now.Sub(snap.LastAttemptAt) < usage.AutoRetryCooldown {
		return false
	}
	if snap == nil || snap.UpdatedAt.IsZero() {
		return true
	}
	return now.Sub(snap.UpdatedAt) > interval
}

func (m *UsageModel) reloadScope(forceRefresh bool) tea.Cmd {
	if m.deps.LoadUsage == nil {
		return nil
	}
	m.gen++
	m.unlockedStreak = 0
	if forceRefresh {
		m.refreshing = true
		m.forceInFlight = true
		m.refreshRequestedAt = m.now().UTC()
	}
	return m.makeLoadCmd(m.gen, m.currentScope(), forceRefresh)
}

func (m UsageModel) makeLoadCmd(gen uint64, scope usage.Scope, forceRefresh bool) tea.Cmd {
	if m.deps.LoadUsage == nil {
		return nil
	}
	fn := m.deps.LoadUsage
	scopeKey := scope.Key()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), modalUsageLoadTimeout)
		defer cancel()
		res := fn(ctx, scope, forceRefresh)
		return usageLoadedMsg{
			gen:      gen,
			scopeKey: scopeKey,
			forced:   forceRefresh,
			res:      res,
		}
	}
}

func (m UsageModel) scheduleTick(fast bool) tea.Cmd {
	d := modalUsageIdlePoll
	if fast {
		d = modalUsageFastPoll
	}
	gen := m.gen
	return tea.Tick(d, func(time.Time) tea.Msg {
		return usageTickMsg{gen: gen, fast: fast}
	})
}

func (m UsageModel) currentScope() usage.Scope {
	if m.scope.Kind == usage.ScopeAll {
		return usage.Scope{Kind: usage.ScopeAll}
	}
	return usage.Scope{Kind: usage.ScopeProfile, Profile: nonEmptyStr(m.profileName(), config.DefaultProfileName)}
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

// View renders Tab 3 safely within width x height.
func (m UsageModel) View(width, height int) string {
	maxW := max(width, 20)
	maxH := max(height, 4)

	header := m.theme.SectionHeader.Render(tui.Truncate("Usage & Diagnostics", maxW))
	footer := tui.RenderKeyHints(m.theme, "p:scope  r:refresh  d:diagnose (no restart)  j/k:scroll", maxW)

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
	now := m.now()

	// 1. Compact cached Usage section
	scope := m.currentScope()
	scopeLabel := "Profile: " + nonEmptyStr(scope.Profile, config.DefaultProfileName)
	if scope.Kind == usage.ScopeAll {
		scopeLabel = "All profiles (--all)"
	}
	badge := m.freshnessBadge(now)
	titleText := "ccusage (" + scopeLabel + ")"
	if badge != "" {
		gap := max(maxW-lipgloss.Width(titleText)-lipgloss.Width(badge), 2)
		if lipgloss.Width(titleText)+gap+lipgloss.Width(badge) <= maxW {
			lines = append(lines, m.theme.Title.Render(titleText)+strings.Repeat(" ", gap)+m.theme.Muted.Render(badge))
		} else {
			lines = append(lines, m.theme.Title.Render(tui.Truncate(titleText+" · "+badge, maxW)))
		}
	} else {
		lines = append(lines, m.theme.Title.Render(tui.Truncate(titleText, maxW)))
	}

	snap := m.result.Snapshot
	switch {
	case m.deps.LoadUsage == nil:
		lines = append(lines, m.theme.Muted.Render(tui.Truncate("  usage loader unavailable", maxW)))
	case !m.loaded:
		lines = append(lines, m.theme.Muted.Render(tui.Truncate("  loading cached usage...", maxW)))
	case m.result.State == usage.CacheUnavailable && snap != nil && snap.Report.Unavailable != "":
		lines = append(lines, tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: snap.Report.Unavailable}.Render(m.theme, maxW))
	case m.result.State == usage.CacheMiss:
		switch {
		case m.refreshing:
			lines = append(lines, m.theme.StatusInfo.Render(tui.Truncate("  Refreshing usage data in the background...", maxW)))
		case snap != nil && snap.LastError != "":
			lines = append(lines, tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: "Usage refresh failed: " + snap.LastError + " (press r to retry)"}.Render(m.theme, maxW))
		default:
			lines = append(lines, m.theme.Muted.Render(tui.Truncate("  No cached usage data yet (press r to load)", maxW)))
		}
	default:
		var rep usage.Report
		if snap != nil {
			rep = snap.Report
		}
		kpis := usageview.ComputeKPIs(rep, now)
		cacheHit := usageview.FormatCacheHit(rep.InputTokens, rep.CacheCreate, rep.CacheRead, m.theme.NoColor)
		kpiLine := fmt.Sprintf("  Today %s · 7d %s · Total %s (%s tok · %s)",
			usageview.FormatUSD(kpis[0].CostUSD),
			usageview.FormatUSD(kpis[1].CostUSD),
			usageview.FormatUSD(rep.TotalCostUSD),
			usageview.CompactTokens(rep.TotalTokens),
			cacheHit,
		)
		lines = append(lines, m.theme.StatusOK.Render(tui.Truncate(kpiLine, maxW)))

		if blkBar := usageview.RenderActiveBlockBar(m.theme, rep.ActiveBlock, now, maxW); blkBar != "" {
			lines = append(lines, blkBar)
		}

		_, vals := usageview.ZeroFilledDailySeries(rep.Days, now, 14, true)
		spark := usageview.RenderSparkline(m.theme, vals)
		if spark != "" {
			lines = append(lines, tui.Truncate(m.theme.Muted.Render("  14d: ")+spark, maxW))
		}

		for _, w := range rep.Warnings {
			lines = append(lines, m.theme.StatusWarn.Render(tui.Truncate("  Warning: "+w, maxW)))
		}

		start := 0
		if len(rep.Days) > 4 {
			start = len(rep.Days) - 4
		}
		for _, day := range rep.Days[start:] {
			models := strings.Join(day.Models, ",")
			row := fmt.Sprintf("  %s  %s  %s tok  %s", day.Period, usageview.FormatUSD(day.TotalCostUSD), formatCount(day.TotalTokens), models)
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

func (m UsageModel) freshnessBadge(now time.Time) string {
	if !m.loaded {
		return ""
	}
	snap := m.result.Snapshot
	switch m.result.State {
	case usage.CacheUnavailable:
		return "! unavailable"
	case usage.CacheMiss:
		if m.refreshing {
			return "refreshing..."
		}
		if snap != nil && snap.LastError != "" {
			return "! refresh failed"
		}
		return "not cached"
	case usage.CacheFresh, usage.CacheStale:
		if snap == nil || snap.UpdatedAt.IsZero() {
			return ""
		}
		ts := snap.UpdatedAt.In(now.Location()).Format("15:04")
		if m.refreshing && (m.result.State == usage.CacheStale || m.forceInFlight) {
			return "Updated @ " + ts + " · refreshing..."
		}
		if snap.LastError != "" {
			return "Updated @ " + ts + " · ! failed"
		}
		return "Updated @ " + ts
	default:
		return ""
	}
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
