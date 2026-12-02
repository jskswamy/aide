package dashboard

import (
	"bytes"
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	tea "github.com/charmbracelet/bubbletea"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/usageview"
	"github.com/jskswamy/aide/internal/usage"
)

// UsageModel implements Area 5 (Usage & Spend) by embedding the shared
// usageview dashboard in ModeEmbedded.
type UsageModel struct {
	state *dashboardState
	view  usageview.Model
}

// NewUsageModel constructs Area 5's BubbleTea sub-model.
func NewUsageModel(state *dashboardState, deps Deps, theme tui.Theme) UsageModel {
	loadFn := deps.LoadUsage
	if loadFn == nil {
		loadFn = DefaultUsageLoader(state.stateDir, state.configDir, state.homeDir)
	}
	setupFn := deps.SetupUsage
	if setupFn == nil {
		setupFn = usage.SetupPiStores
	}

	profiles, interval := usageConfigValues(state.cfg)
	cfgDir := state.configDir
	homeDir := state.homeDir
	initialCfg := state.cfg

	onSetupPi := func() error {
		cfg := initialCfg
		if cfgDir != "" {
			if fresh, err := config.LoadQuiet(cfgDir, ""); err == nil && fresh != nil {
				cfg = fresh
			}
		}
		var out bytes.Buffer
		return setupFn(cfg, homeDir, strings.NewReader("y\n"), &out, true, false)
	}

	uv := usageview.New(usageview.Config{
		Mode:            usageview.ModeEmbedded,
		Theme:           theme,
		StateDir:        state.stateDir,
		ConfigDir:       state.configDir,
		HomeDir:         state.homeDir,
		InitialScope:    usage.Scope{Kind: usage.ScopeAll},
		ProfileList:     profiles,
		RefreshInterval: interval,
		LoadUsage:       loadFn,
		LoadProfiles:    deps.LoadUsageProfiles,
		OnSetupPi:       onSetupPi,
	})
	return UsageModel{
		state: state,
		view:  uv,
	}
}

func usageConfigValues(cfg *config.Config) ([]string, time.Duration) {
	if cfg == nil {
		return nil, config.DefaultUsageRefreshInterval
	}
	interval, enabled := cfg.UsageRefreshInterval()
	if !enabled {
		interval = 0
	}
	return slices.Sorted(maps.Keys(cfg.Contexts)), interval
}

// Init asynchronously loads cached usage data.
func (m UsageModel) Init() tea.Cmd {
	return m.view.Init()
}

// EnsureLoaded triggers a usage load if not yet loaded.
func (m *UsageModel) EnsureLoaded() tea.Cmd {
	return m.view.EnsureLoaded()
}

// SetActive toggles whether Area 5 is currently visible, pausing background
// polling ticks when inactive and re-checking snapshots on activation.
func (m *UsageModel) SetActive(active bool) tea.Cmd {
	return m.view.SetActive(active)
}

// SyncFromState refreshes the profile list and usage refresh interval from state.cfg.
func (m *UsageModel) SyncFromState() {
	profiles, interval := usageConfigValues(m.state.cfg)
	m.view.SyncProfiles(profiles, interval)
}

// Invalidate resets loaded usage state after configuration changes (such as
// onboarding apply) and triggers a reload if Area 5 is active.
func (m *UsageModel) Invalidate() tea.Cmd {
	m.SyncFromState()
	return m.view.Invalidate()
}

// SetSize updates the embedded usageview dimensions.
func (m *UsageModel) SetSize(w, h int) {
	m.view.SetSize(w, h)
}

// IsCapturingInput reports whether text filtering, help, or Pi setup
// confirmation is active inside Area 5.
func (m UsageModel) IsCapturingInput() bool {
	return m.view.IsCapturingInput()
}

// HandleEsc clears active filter, help overlay, or setup confirmation without
// leaving Area 5.
func (m *UsageModel) HandleEsc() bool {
	return m.view.HandleEsc()
}

// Update routes messages into the embedded usageview model.
func (m UsageModel) Update(msg tea.Msg) (UsageModel, tea.Cmd) {
	var cmd tea.Cmd
	m.view, cmd = m.view.Update(msg)
	return m, cmd
}

// View renders the embedded Usage & Spend dashboard area.
func (m UsageModel) View(width, height int) string {
	return m.view.View(width, height)
}

// DefaultUsageLoader returns a cache-backed usage loader wired to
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
