package dashboard

import (
	"bytes"
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/usageview"
	"github.com/jskswamy/aide/internal/usage"
)

// usageModel drives the Usage & Cost route (`system/usage`) by embedding the
// shared usageview dashboard synced to the SPA's activeProfile.
type usageModel struct {
	state *dashboardState
	theme tui.Theme
	view  usageview.Model
}

func newUsageModel(state *dashboardState, deps Deps, theme tui.Theme, initialProfile string) usageModel {
	loadFn := deps.LoadUsage
	if loadFn == nil {
		loadFn = DefaultUsageLoader(state.stateDir, state.configDir, state.homeDir)
	}
	setupFn := deps.SetupUsage
	if setupFn == nil {
		setupFn = usage.SetupPiStores
	}

	initialCfg := state.baselineConfig()
	profiles, interval := usageConfigValues(initialCfg)
	cfgDir := state.configDir
	homeDir := state.homeDir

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

	initialScope := usage.Scope{Kind: usage.ScopeAll}
	if initialProfile != "" {
		initialScope = usage.Scope{Kind: usage.ScopeProfile, Profile: initialProfile}
	}

	uv := usageview.New(usageview.Config{
		Mode:                 usageview.ModeEmbedded,
		Theme:                theme,
		StateDir:             state.stateDir,
		ConfigDir:            state.configDir,
		HomeDir:              state.homeDir,
		InitialScope:         initialScope,
		ProfileList:          profiles,
		RefreshInterval:      interval,
		HideHeader:           true,
		SubTabBracketsOnly:   true,
		DisableProfileSwitch: true,
		LoadUsage:            loadFn,
		LoadProfiles:         deps.LoadUsageProfiles,
		OnSetupPi:            onSetupPi,
	})
	return usageModel{
		state: state,
		theme: theme,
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

func (m usageModel) Init() tea.Cmd {
	return m.view.Init()
}

func (m *usageModel) EnsureLoaded() tea.Cmd {
	return m.view.EnsureLoaded()
}

func (m *usageModel) SetActive(active bool) tea.Cmd {
	return m.view.SetActive(active)
}

func (m *usageModel) SyncFromState(activeProfile string) tea.Cmd {
	profiles, interval := usageConfigValues(m.state.baselineConfig())
	m.view.SyncProfiles(profiles, interval)
	cur := m.view.Scope()
	if activeProfile != "" && cur.Kind == usage.ScopeProfile && cur.Profile != activeProfile {
		return m.view.SetScope(usage.Scope{Kind: usage.ScopeProfile, Profile: activeProfile})
	}
	if activeProfile != "" && cur.Kind == usage.ScopeProfile && !slices.Contains(profiles, cur.Profile) {
		return m.view.SetScope(usage.Scope{Kind: usage.ScopeAll})
	}
	return nil
}

func (m *usageModel) Invalidate(activeProfile string) tea.Cmd {
	cmd := m.SyncFromState(activeProfile)
	inv := m.view.Invalidate()
	if cmd != nil && inv != nil {
		return tea.Batch(cmd, inv)
	}
	if cmd != nil {
		return cmd
	}
	return inv
}

func (m *usageModel) SetSize(w, h int) {
	m.view.SetSize(w, h)
}

func (m usageModel) IsCapturingInput() bool {
	return m.view.IsCapturingInput()
}

func (m *usageModel) HandleEsc() bool {
	return m.view.HandleEsc()
}

func (m usageModel) Update(msg tea.Msg, activeProfile string) (usageModel, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && !m.view.IsCapturingInput() && km.String() == "P" {
		if m.view.Scope().Kind == usage.ScopeAll && activeProfile != "" {
			return m, m.view.SetScope(usage.Scope{Kind: usage.ScopeProfile, Profile: activeProfile})
		}
		return m, m.view.SetScope(usage.Scope{Kind: usage.ScopeAll})
	}
	var cmd tea.Cmd
	m.view, cmd = m.view.Update(msg)
	return m, cmd
}

func (m usageModel) View(width, height int, activeProfile string) string {
	maxW := max(width, 16)
	scopeLabel := nonEmpty(activeProfile, "All Profiles")
	if m.view.Scope().Kind == usage.ScopeAll {
		scopeLabel = "All Profiles"
	}
	headerLines := renderHeadingBar(m.theme, "Usage & Cost › "+scopeLabel, maxW)
	hdrH := len(headerLines)
	lines := append([]string(nil), headerLines...)
	if m.state != nil && m.state.stage != nil && m.state.stage.Dirty() {
		n := len(m.state.stage.Diff())
		banner := tui.Banner{
			Level:   tui.BannerInfo,
			Prefix:  "i",
			Message: fmt.Sprintf("Usage scopes reflect saved disk config — %d unsaved change(s) pending (w)", n),
		}.Render(m.theme, maxW)
		if banner != "" {
			lines = append(lines, banner)
			hdrH += strings.Count(banner, "\n") + 1
		}
	}
	innerH := max(height-hdrH, 1)
	lines = append(lines, m.view.View(width, innerH))
	return strings.Join(lines, "\n")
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
