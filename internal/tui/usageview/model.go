package usageview

import (
	"context"
	"fmt"
	"io"
	"math"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/colorprofile"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/usage"
	zone "github.com/lrstanley/bubblezone/v2"
)

var usageViewZoneSeq uint64

const (
	fastPollInterval    = time.Second
	idlePollInterval    = 30 * time.Second
	maxFastPollDuration = 45 * time.Second
	loadCmdTimeout      = 35 * time.Second
)

// Mode controls standalone vs embedded keybindings and chrome.
type Mode int

const (
	// ModeStandalone powers bare `aide usage` (enables 1-4 view hotkeys and q/Esc quit).
	ModeStandalone Mode = iota
	// ModeEmbedded powers `aide config` Area 5 and the `Ctrl+]` modal Tab 3
	// (disables 1-4 and q so parent shells keep top-level tab/quit bindings).
	ModeEmbedded
)

// ViewKind selects one of the four usage dashboard views.
type ViewKind int

// Supported usage dashboard views.
const (
	ViewOverview ViewKind = iota
	ViewTrends
	ViewBreakdown
	ViewSessions
)

// TrendGranularity selects Daily, Weekly, or Monthly in Trends view.
type TrendGranularity int

// Supported trend granularities.
const (
	GranularityDaily TrendGranularity = iota
	GranularityWeekly
	GranularityMonthly
)

// BreakdownMode selects By Agent, By Model, or By Profile in Breakdown view.
type BreakdownMode int

// Supported breakdown modes.
const (
	BreakdownAgent BreakdownMode = iota
	BreakdownModel
	BreakdownProfile
)

// SessionSort selects session sort order in Sessions view.
type SessionSort int

// Supported session sort orders.
const (
	SortByCost SessionSort = iota
	SortByTokens
	SortByRecent
)

// LoadProfilesFunc loads per-profile cached summaries (and triggers --all-profiles refresh if needed).
type LoadProfilesFunc func(ctx context.Context, forceRefresh bool) (summaries []usage.ProfileSummary, refreshing bool)

// Config configures New.
type Config struct {
	Mode                 Mode
	Theme                tui.Theme
	StateDir             string
	ConfigDir            string
	HomeDir              string
	InitialScope         usage.Scope
	ProfileList          []string
	RefreshInterval      time.Duration
	ForceInitialRefresh  bool
	HideHeader           bool
	SubTabBracketsOnly   bool
	DisableProfileSwitch bool
	LoadUsage            usage.LoadUsageFunc
	LoadProfiles         LoadProfilesFunc
	Spawner              usage.BackgroundSpawner
	OnSetupPi            func() error
	Now                  func() time.Time
	IsInFlight           func(cacheDir string) bool
	StatSnapshot         func(cacheDir string, scope usage.Scope) (time.Time, int64, bool)
}

// RunConfig configures the standalone alt-screen runner.
type RunConfig struct {
	Config
	Input  io.Reader
	Output io.Writer
}

type usageMsg interface {
	isUsageViewMsg()
}

type loadDoneMsg struct {
	gen      uint64
	scopeKey string
	forced   bool
	res      usage.CacheResult
}

func (loadDoneMsg) isUsageViewMsg() {}

type profilesDoneMsg struct {
	gen        uint64
	summaries  []usage.ProfileSummary
	refreshing bool
}

func (profilesDoneMsg) isUsageViewMsg() {}

type pollTickMsg struct {
	gen  uint64
	fast bool
}

func (pollTickMsg) isUsageViewMsg() {}

type setupPiDoneMsg struct {
	err error
}

func (setupPiDoneMsg) isUsageViewMsg() {}

// IsUsageMsg reports whether msg belongs to usageview so parent TUI shells
// (dashboard) can route async load and tick messages unconditionally even while
// another area is active.
func IsUsageMsg(msg tea.Msg) bool {
	_, ok := msg.(usageMsg)
	return ok
}

// Model is the BubbleTea model for the shared 4-view usage dashboard.
type Model struct {
	cfg                    Config
	theme                  tui.Theme
	zonePrefix             string
	useDefaultLoadUsage    bool
	useDefaultLoadProfiles bool

	active              bool
	width               int
	height              int
	view                ViewKind
	granularity         TrendGranularity
	metricTokens        bool // false = Cost ($), true = Tokens
	breakdown           BreakdownMode
	sessionSort         SessionSort
	sessionCursor       int
	expandedSession     sessionKey
	hasExpandedSession  bool
	filtering           bool
	filterInput         textinput.Model
	filterQuery         string
	showHelp            bool
	confirmSetup        bool
	infoMsg             string
	setupErr            string

	scope               usage.Scope
	lastProfile         string
	profileList         []string
	profileIdx          int
	gen                 uint64
	loaded              bool
	refreshing          bool
	forceInFlight       bool
	refreshRequestedAt  time.Time
	unlockedStreak      int
	lastModTime         time.Time
	lastSize            int64
	result              usage.CacheResult
	profileSummaries    []usage.ProfileSummary
	profilesLoaded      bool
	profilesRefreshing  bool

	viewport            viewport.Model
	scrollOffset        int
	lastRenderSize      *atomic.Uint64
	profileSpawnPending *atomic.Int64
}

// New constructs a usageview Model. ModeStandalone starts active=true;
// ModeEmbedded starts active=false until the parent calls SetActive(true).
func New(cfg Config) Model {
	tui.EnsureZoneManager()
	if cfg.Theme.IsZero() {
		cfg.Theme = tui.DefaultTheme()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.IsInFlight == nil {
		cfg.IsInFlight = usage.IsRefreshInFlight
	}
	if cfg.StatSnapshot == nil {
		cfg.StatSnapshot = usage.StatSnapshot
	}
	pendingSince := &atomic.Int64{}
	useDefaultUsage := cfg.LoadUsage == nil
	useDefaultProfiles := cfg.LoadProfiles == nil
	if useDefaultUsage {
		cfg.LoadUsage = defaultLoadUsage(cfg)
	}
	if useDefaultProfiles {
		cfg.LoadProfiles = defaultLoadProfiles(cfg, pendingSince)
	}

	vp := viewport.New(viewport.WithWidth(76), viewport.WithHeight(16))
	cfg.Theme.ApplyViewportStyles(&vp)

	fi := textinput.New()
	fi.Placeholder = "filter by session, agent, project, or model..."
	fi.Prompt = "/ "
	fi.CharLimit = 96
	cfg.Theme.ApplyTextInputStyles(&fi)

	scope := cfg.InitialScope
	if scope.Kind == "" {
		scope = usage.Scope{Kind: usage.ScopeAll}
	}
	profIdx := 0
	lastProfile := ""
	if scope.Kind == usage.ScopeProfile {
		lastProfile = scope.Profile
		for i, p := range cfg.ProfileList {
			if p == scope.Profile {
				profIdx = i
				break
			}
		}
	}

	return Model{
		cfg:                    cfg,
		theme:                  cfg.Theme,
		zonePrefix:             fmt.Sprintf("uv-%d-", atomic.AddUint64(&usageViewZoneSeq, 1)),
		useDefaultLoadUsage:    useDefaultUsage,
		useDefaultLoadProfiles: useDefaultProfiles,
		active:                 cfg.Mode == ModeStandalone,
		width:                  80,
		height:                 24,
		scope:                  scope,
		lastProfile:            lastProfile,
		profileList:            append([]string(nil), cfg.ProfileList...),
		profileIdx:             profIdx,
		filterInput:            fi,
		viewport:               vp,
		lastRenderSize:         &atomic.Uint64{},
		profileSpawnPending:    pendingSince,
	}
}

// DefaultUsageLoader returns a cache-backed usage loader wired to
// usage.LoadCachedOrRefresh using the refresh interval from configDir.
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

func defaultLoadUsage(cfg Config) usage.LoadUsageFunc {
	return func(ctx context.Context, scope usage.Scope, forceRefresh bool) usage.CacheResult {
		return usage.LoadCachedOrRefresh(ctx, usage.LoadOptions{
			StateDir:        cfg.StateDir,
			ConfigDir:       cfg.ConfigDir,
			HomeDir:         cfg.HomeDir,
			Scope:           scope,
			ForceRefresh:    forceRefresh,
			RefreshInterval: cfg.RefreshInterval,
			Spawner:         cfg.Spawner,
			Now:             cfg.Now,
		})
	}
}

func readProfilesSummary(cfg Config) []usage.ProfileSummary {
	var loadedCfg *config.Config
	if cfg.ConfigDir != "" {
		loadedCfg, _ = config.LoadQuiet(cfg.ConfigDir, "")
	}
	now := time.Now()
	if cfg.Now != nil {
		now = cfg.Now()
	}
	return usage.LoadProfileSummariesAt(cfg.StateDir, loadedCfg, cfg.HomeDir, now)
}

func defaultLoadProfiles(cfg Config, pendingSince *atomic.Int64) LoadProfilesFunc {
	return func(_ context.Context, forceRefresh bool) ([]usage.ProfileSummary, bool) {
		summaries := readProfilesSummary(cfg)
		now := time.Now().UTC()
		if cfg.Now != nil {
			now = cfg.Now().UTC()
		}
		inFlight := cfg.StateDir != "" && cfg.IsInFlight != nil && cfg.IsInFlight(usage.CacheDir(cfg.StateDir))
		pending := isProfileSpawnPending(pendingSince, summaries, now)
		needsAutoSpawn := false
		if !forceRefresh && cfg.RefreshInterval > 0 {
			for _, s := range summaries {
				if (s.State == usage.CacheMiss || s.State == usage.CacheStale) &&
					(s.LastAttemptAt.IsZero() || now.Sub(s.LastAttemptAt) >= usage.AutoRetryCooldown) {
					needsAutoSpawn = true
					break
				}
			}
		}
		refreshing := inFlight || pending
		if cfg.StateDir != "" && (forceRefresh || (needsAutoSpawn && !inFlight && !pending)) {
			spawner := cfg.Spawner
			if spawner == nil {
				spawner = usage.DefaultBackgroundSpawner
			}
			if err := spawner(usage.SpawnOptions{
				ConfigDir:    cfg.ConfigDir,
				StateDir:     cfg.StateDir,
				HomeDir:      cfg.HomeDir,
				AllProfiles:  true,
				ForceRefresh: forceRefresh,
			}); err == nil {
				if pendingSince != nil {
					pendingSince.Store(now.UnixNano())
				}
				refreshing = true
			}
		}
		return summaries, refreshing
	}
}

func isProfileSpawnPending(pendingSince *atomic.Int64, summaries []usage.ProfileSummary, now time.Time) bool {
	if pendingSince == nil {
		return false
	}
	ns := pendingSince.Load()
	if ns <= 0 {
		return false
	}
	spawnedAt := time.Unix(0, ns).UTC()
	if now.Sub(spawnedAt) >= maxFastPollDuration {
		pendingSince.CompareAndSwap(ns, 0)
		return false
	}
	for _, s := range summaries {
		updatedBefore := s.UpdatedAt.IsZero() || s.UpdatedAt.Before(spawnedAt)
		attemptedBefore := s.LastAttemptAt.IsZero() || s.LastAttemptAt.Before(spawnedAt)
		if updatedBefore && attemptedBefore {
			return true
		}
	}
	pendingSince.CompareAndSwap(ns, 0)
	return false
}

// Run launches standalone `aide usage` as a full-screen alt-screen BubbleTea program.
func Run(ctx context.Context, cfg RunConfig) error {
	if ctx == nil {
		ctx = context.Background()
	}
	in := cfg.Input
	if in == nil {
		in = os.Stdin
	}
	out := cfg.Output
	if out == nil {
		out = os.Stdout
	}
	tui.EnsureZoneManager()
	if cfg.Theme.IsZero() {
		cfg.Theme = tui.DefaultTheme()
	}
	prof := tui.EnvColorProfile()
	if cfg.Theme.NoColor {
		prof = colorprofile.Ascii
	}
	cfg.Mode = ModeStandalone
	m := New(cfg.Config)
	prog := tea.NewProgram(
		standaloneWrapper{model: m},
		tea.WithContext(ctx),
		tea.WithInput(in),
		tea.WithOutput(out),
		tea.WithColorProfile(prof),
	)
	_, err := prog.Run()
	return err
}

type standaloneWrapper struct {
	model Model
}

func (w standaloneWrapper) Init() tea.Cmd { return w.model.Init() }
func (w standaloneWrapper) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := w.model.Update(msg)
	w.model = next
	return w, cmd
}
func (w standaloneWrapper) View() tea.View {
	v := tea.NewView(zone.Scan(w.model.View(w.model.width, w.model.height)))
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}

// Init schedules the initial snapshot load without mutating the value receiver.
func (m Model) Init() tea.Cmd {
	return m.makeLoadCmd(m.gen, m.scope, m.cfg.ForceInitialRefresh)
}

// EnsureLoaded triggers an initial load if not yet loaded.
func (m *Model) EnsureLoaded() tea.Cmd {
	if m.loaded {
		return nil
	}
	return m.reloadScope(false)
}

// ActiveView returns the currently selected usageview sub-view.
func (m Model) ActiveView() ViewKind {
	return m.view
}

// Scope returns the currently selected usage scope.
func (m Model) Scope() usage.Scope {
	return m.scope
}

// SetScope updates the active usage scope and schedules a snapshot load.
func (m *Model) SetScope(s usage.Scope) tea.Cmd {
	next, cmd := m.setScope(s)
	*m = next
	return cmd
}

// SetTheme updates the theme applied to usageview and its viewport.
func (m *Model) SetTheme(theme tui.Theme) {
	m.theme = theme
	m.cfg.Theme = theme
	m.theme.ApplyViewportStyles(&m.viewport)
}

// SetActive toggles whether this view is currently visible; inactive views
// pause tick rescheduling and re-check snapshots on activation.
func (m *Model) SetActive(active bool) tea.Cmd {
	was := m.active
	m.active = active
	if !active || was {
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

// SetSize updates the viewport width and height.
func (m *Model) SetSize(w, h int) {
	m.width = max(w, 20)
	m.height = max(h, 6)
	m.viewport.SetWidth(m.width)
	m.viewport.SetHeight(max(m.height-6, 2))
}

// SetHostProfile updates the remembered host profile so DisableProfileSwitch
// scope pills and All Profiles toggles reflect the host's active profile.
func (m *Model) SetHostProfile(profile string) {
	m.lastProfile = profile
}

// SyncProfiles updates the configured profile list and refresh interval,
// rebuilding default cache loaders so updated interval/off settings apply immediately.
func (m *Model) SyncProfiles(profiles []string, refreshInterval time.Duration) {
	m.profileList = append([]string(nil), profiles...)
	m.cfg.RefreshInterval = refreshInterval
	if m.useDefaultLoadUsage {
		m.cfg.LoadUsage = defaultLoadUsage(m.cfg)
	}
	if m.useDefaultLoadProfiles {
		m.cfg.LoadProfiles = defaultLoadProfiles(m.cfg, m.profileSpawnPending)
	}
	if m.profileIdx >= len(m.profileList) {
		m.profileIdx = 0
	}
	if !m.cfg.DisableProfileSwitch && m.lastProfile != "" && len(m.profileList) > 0 && !slices.Contains(m.profileList, m.lastProfile) {
		m.lastProfile = ""
	}
}

// Invalidate resets loaded state and immediately reloads if active.
func (m *Model) Invalidate() tea.Cmd {
	m.loaded = false
	m.profilesLoaded = false
	if m.active {
		return m.reloadScope(false)
	}
	return nil
}

// IsCapturingInput reports whether text input, help, or setup confirmation is active.
func (m Model) IsCapturingInput() bool {
	return m.filtering || m.confirmSetup || m.showHelp
}

// HandleEsc clears active filter, help overlay, or Pi setup confirmation.
func (m *Model) HandleEsc() bool {
	if m.confirmSetup {
		m.confirmSetup = false
		return true
	}
	if m.showHelp {
		m.showHelp = false
		return true
	}
	if m.filtering {
		m.filtering = false
		m.filterInput.Blur()
		m.filterInput.SetValue("")
		m.filterQuery = ""
		m.sessionCursor = 0
		return true
	}
	if m.filterQuery != "" {
		m.filterQuery = ""
		m.filterInput.SetValue("")
		m.sessionCursor = 0
		return true
	}
	return false
}

// Update handles BubbleTea messages.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.SetSize(msg.Width, msg.Height)
		return m, nil

	case loadDoneMsg:
		if msg.gen != m.gen || msg.scopeKey != m.scope.Key() {
			return m, nil
		}
		m.loaded = true
		m.applyResult(msg.res)
		if msg.res.Refreshing {
			m.refreshing = true
			if msg.forced {
				m.forceInFlight = true
			}
			if m.refreshRequestedAt.IsZero() {
				m.refreshRequestedAt = m.cfg.Now().UTC()
			}
			m.unlockedStreak = 0
		} else {
			m.refreshing = false
			m.forceInFlight = false
			m.unlockedStreak = 0
		}
		if !m.active {
			return m, nil
		}
		return m, m.scheduleTick(m.refreshing)

	case profilesDoneMsg:
		if msg.gen != m.gen {
			return m, nil
		}
		m.profilesLoaded = true
		m.profileSummaries = msg.summaries
		m.profilesRefreshing = msg.refreshing
		if msg.refreshing {
			m.refreshing = true
			if m.refreshRequestedAt.IsZero() {
				m.refreshRequestedAt = m.cfg.Now().UTC()
			}
			m.unlockedStreak = 0
		}
		if !m.active {
			return m, nil
		}
		return m, m.scheduleTick(m.refreshing || m.profilesRefreshing)

	case setupPiDoneMsg:
		m.confirmSetup = false
		if msg.err != nil {
			m.setupErr = msg.err.Error()
			m.infoMsg = ""
			return m, nil
		}
		m.setupErr = ""
		m.infoMsg = "Updated ccusage Pi named stores"
		return m, m.reloadScope(true)

	case pollTickMsg:
		if msg.gen != m.gen || !m.active {
			return m, nil
		}
		return m.handlePollTick(msg.fast)

	case tea.MouseMsg:
		return m.handleMouse(msg)

	case tea.PasteMsg:
		if m.filtering {
			prev := m.filterInput.Value()
			var cmd tea.Cmd
			m.filterInput, cmd = m.filterInput.Update(msg)
			if m.filterInput.Value() != prev {
				m.filterQuery = strings.TrimSpace(m.filterInput.Value())
				m.sessionCursor = 0
			}
			return m, cmd
		}
		return m, nil

	case tea.KeyPressMsg:
		return m.handleKey(msg)
	}
	return m, nil
}

func (m Model) handlePollTick(fast bool) (Model, tea.Cmd) {
	onByProfile := m.view == ViewBreakdown && m.breakdown == BreakdownProfile && m.scope.Kind == usage.ScopeAll

	if !fast {
		if m.snapshotChangedOnDisk() || m.snapshotDueForRefresh() {
			if onByProfile {
				return m, tea.Batch(m.reloadScope(false), m.loadProfilesCmd(false))
			}
			return m, m.reloadScope(false)
		}
		if onByProfile && m.profilesDueForRefresh() {
			return m, m.loadProfilesCmd(false)
		}
		return m, m.scheduleTick(false)
	}

	// Fast 1s polling while a refresh is in flight.
	changed := m.snapshotChangedOnDisk()
	if changed {
		res := m.cfg.LoadUsage(context.Background(), m.scope, false)
		m.applyResult(res)
		if m.snapshotAdvancedPastRequest(res.Snapshot) {
			m.refreshing = false
			m.forceInFlight = false
			m.unlockedStreak = 0
			m.refreshRequestedAt = time.Time{}
			if onByProfile {
				m.refreshProfilesReadOnly()
			}
			return m, m.scheduleTick(m.profilesRefreshing)
		}
	}

	if onByProfile {
		m.refreshProfilesReadOnly()
	}

	inFlight := m.cfg.IsInFlight(usage.CacheDir(m.cfg.StateDir))
	if !inFlight {
		m.unlockedStreak++
	} else {
		m.unlockedStreak = 0
	}

	timedOut := !m.refreshRequestedAt.IsZero() && m.cfg.Now().UTC().Sub(m.refreshRequestedAt) >= maxFastPollDuration
	if m.unlockedStreak >= 2 || timedOut {
		// One final read before dropping back to idle 30s tick.
		res := m.cfg.LoadUsage(context.Background(), m.scope, false)
		m.applyResult(res)
		if onByProfile {
			m.refreshProfilesReadOnly()
		}
		m.refreshing = false
		m.profilesRefreshing = false
		if m.profileSpawnPending != nil {
			m.profileSpawnPending.Store(0)
		}
		m.forceInFlight = false
		m.unlockedStreak = 0
		m.refreshRequestedAt = time.Time{}
		return m, m.scheduleTick(false)
	}
	return m, m.scheduleTick(true)
}

// refreshProfilesReadOnly refreshes m.profileSummaries from disk without
// launching additional background workers during fast 1s polling.
func (m *Model) refreshProfilesReadOnly() {
	if m.useDefaultLoadProfiles {
		m.profileSummaries = readProfilesSummary(m.cfg)
		m.profilesLoaded = true
		return
	}
	if m.cfg.LoadProfiles != nil && !m.profilesRefreshing {
		summaries, profRef := m.cfg.LoadProfiles(context.Background(), false)
		m.profileSummaries = summaries
		m.profilesLoaded = true
		m.profilesRefreshing = profRef
	}
}

func (m Model) snapshotDueForRefresh() bool {
	if m.cfg.RefreshInterval <= 0 || m.result.State == usage.CacheUnavailable {
		return false
	}
	now := m.cfg.Now().UTC()
	snap := m.result.Snapshot
	if snap != nil && !snap.LastAttemptAt.IsZero() && now.Sub(snap.LastAttemptAt) < usage.AutoRetryCooldown {
		return false
	}
	if snap == nil || snap.UpdatedAt.IsZero() {
		return true
	}
	return now.Sub(snap.UpdatedAt) > m.cfg.RefreshInterval
}

func (m Model) profilesDueForRefresh() bool {
	if m.cfg.RefreshInterval <= 0 {
		return false
	}
	if !m.profilesLoaded {
		return true
	}
	now := m.cfg.Now().UTC()
	for _, s := range m.profileSummaries {
		if !s.LastAttemptAt.IsZero() && now.Sub(s.LastAttemptAt) < usage.AutoRetryCooldown {
			continue
		}
		if s.State == usage.CacheMiss || s.State == usage.CacheStale ||
			s.UpdatedAt.IsZero() || now.Sub(s.UpdatedAt) > m.cfg.RefreshInterval {
			return true
		}
	}
	return false
}

func (m Model) snapshotChangedOnDisk() bool {
	if m.cfg.StateDir == "" {
		return false
	}
	mt, sz, ok := m.cfg.StatSnapshot(usage.CacheDir(m.cfg.StateDir), m.scope)
	if !ok {
		return false
	}
	return !mt.Equal(m.lastModTime) || sz != m.lastSize
}

func (m Model) snapshotAdvancedPastRequest(snap *usage.CachedSnapshot) bool {
	if snap == nil || m.refreshRequestedAt.IsZero() {
		return false
	}
	return (!snap.UpdatedAt.IsZero() && !snap.UpdatedAt.Before(m.refreshRequestedAt)) ||
		(!snap.LastAttemptAt.IsZero() && !snap.LastAttemptAt.Before(m.refreshRequestedAt))
}

func (m Model) handleMouse(msg tea.MouseMsg) (Model, tea.Cmd) {
	if m.confirmSetup || m.showHelp || m.filtering {
		return m, nil
	}
	switch mm := msg.(type) {
	case tea.MouseWheelMsg:
		switch mm.Button {
		case tea.MouseWheelUp:
			m.scrollBy(-3)
		case tea.MouseWheelDown:
			m.scrollBy(3)
		default:
		}
	case tea.MouseClickMsg:
		if mm.Button != tea.MouseLeft || zone.DefaultManager == nil || m.zonePrefix == "" {
			return m, nil
		}
		if idx, ok := tui.ClickedSectionPill(m.zonePrefix, 4, mm); ok {
			return m.setView(ViewKind(idx))
		}
		if zone.Get(m.zonePrefix + "scope-all").InBounds(mm) {
			if m.cfg.DisableProfileSwitch && m.scope.Kind == usage.ScopeAll && m.lastProfile != "" {
				return m.setScope(usage.Scope{Kind: usage.ScopeProfile, Profile: m.lastProfile})
			}
			return m.setScope(usage.Scope{Kind: usage.ScopeAll})
		}
		if m.cfg.DisableProfileSwitch {
			if zone.Get(m.zonePrefix + "scope-active").InBounds(mm) {
				if m.scope.Kind == usage.ScopeAll && m.lastProfile != "" {
					return m.setScope(usage.Scope{Kind: usage.ScopeProfile, Profile: m.lastProfile})
				}
			}
		} else {
			if zone.Get(m.zonePrefix + "scope-cycle").InBounds(mm) {
				m.cycleScope()
				return m, m.reloadScope(false)
			}
			for i, p := range m.profileList {
				if zone.Get(m.zonePrefix + "scope-" + strconv.Itoa(i)).InBounds(mm) {
					m.profileIdx = i
					return m.setScope(usage.Scope{Kind: usage.ScopeProfile, Profile: p})
				}
			}
		}
	}
	return m, nil
}

func (m Model) handleKey(km tea.KeyPressMsg) (Model, tea.Cmd) {
	if m.confirmSetup {
		switch strings.ToLower(km.String()) {
		case "esc":
			m.confirmSetup = false
			return m, nil
		case "y":
			m.confirmSetup = false
			fn := m.cfg.OnSetupPi
			if fn == nil {
				return m, nil
			}
			return m, func() tea.Msg { return setupPiDoneMsg{err: fn()} }
		case "n":
			m.confirmSetup = false
			return m, nil
		}
		return m, nil
	}

	if m.showHelp {
		switch km.String() {
		case "esc", "?", "q":
			m.showHelp = false
		}
		return m, nil
	}

	if m.filtering {
		switch km.String() {
		case "esc":
			m.HandleEsc()
			return m, nil
		case "enter":
			m.filtering = false
			m.filterInput.Blur()
			m.filterQuery = strings.TrimSpace(m.filterInput.Value())
			m.sessionCursor = 0
			return m, nil
		default:
			// Forward all other keys to the filter textinput.
		}
		var cmd tea.Cmd
		m.filterInput, cmd = m.filterInput.Update(km)
		m.filterQuery = strings.TrimSpace(m.filterInput.Value())
		m.sessionCursor = 0
		return m, cmd
	}

	switch km.String() {
	case "ctrl+c":
		if m.cfg.Mode == ModeStandalone {
			return m, tea.Quit
		}
	case "esc":
		if m.HandleEsc() {
			return m, nil
		}
		if m.cfg.Mode == ModeStandalone {
			return m, tea.Quit
		}
	case "[":
		return m.setView((m.view + 3) % 4)
	case "]":
		return m.setView((m.view + 1) % 4)
	case "left", "h":
		if !m.cfg.SubTabBracketsOnly {
			return m.setView((m.view + 3) % 4)
		}
	case "right", "l":
		if !m.cfg.SubTabBracketsOnly {
			return m.setView((m.view + 1) % 4)
		}
	case "up", "k":
		return m.moveCursor(-1), nil
	case "down", "j":
		return m.moveCursor(1), nil
	case "pgup":
		_, vpH := m.renderBodySize()
		m.scrollBy(-max(vpH-1, 1))
		return m, nil
	case "pgdown":
		_, vpH := m.renderBodySize()
		m.scrollBy(max(vpH-1, 1))
		return m, nil
	case "enter":
		if m.view == ViewSessions {
			m.toggleExpandedSession()
		}
		return m, nil
	case "q":
		if m.cfg.Mode == ModeStandalone {
			return m, tea.Quit
		}
	case "1":
		if m.cfg.Mode == ModeStandalone {
			return m.setView(ViewOverview)
		}
	case "2":
		if m.cfg.Mode == ModeStandalone {
			return m.setView(ViewTrends)
		}
	case "3":
		if m.cfg.Mode == ModeStandalone {
			return m.setView(ViewBreakdown)
		}
	case "4":
		if m.cfg.Mode == ModeStandalone {
			return m.setView(ViewSessions)
		}
	case "p":
		if !m.cfg.DisableProfileSwitch {
			m.cycleScope()
			return m, m.reloadScope(false)
		}
		return m, nil
	case "P":
		if m.cfg.DisableProfileSwitch {
			if m.scope.Kind == usage.ScopeAll && m.lastProfile != "" {
				return m.setScope(usage.Scope{Kind: usage.ScopeProfile, Profile: m.lastProfile})
			}
			return m.setScope(usage.Scope{Kind: usage.ScopeAll})
		}
		return m, nil
	case "r":
		m.infoMsg = ""
		m.setupErr = ""
		if m.view == ViewBreakdown && m.breakdown == BreakdownProfile && m.scope.Kind == usage.ScopeAll {
			return m, tea.Batch(m.reloadScope(true), m.loadProfilesCmd(true))
		}
		return m, m.reloadScope(true)
	case "s":
		if m.cfg.OnSetupPi != nil {
			m.confirmSetup = true
		}
		return m, nil
	case "?":
		m.showHelp = true
		return m, nil
	case "d":
		if m.view == ViewTrends {
			m.granularity = GranularityDaily
			m.scrollOffset = 0
		}
		return m, nil
	case "w":
		if !m.cfg.SubTabBracketsOnly && m.view == ViewTrends {
			m.granularity = GranularityWeekly
			m.scrollOffset = 0
		}
		return m, nil
	case "W":
		if m.cfg.SubTabBracketsOnly && m.view == ViewTrends {
			m.granularity = GranularityWeekly
			m.scrollOffset = 0
		}
		return m, nil
	case "m":
		switch m.view {
		case ViewTrends:
			m.granularity = GranularityMonthly
			m.scrollOffset = 0
		case ViewBreakdown:
			m.breakdown = BreakdownModel
			m.scrollOffset = 0
		default:
			// No-op on Overview/Sessions.
		}
		return m, nil
	case "$", "t":
		if m.view == ViewTrends {
			m.metricTokens = !m.metricTokens
		}
		return m, nil
	case "a":
		if m.view == ViewBreakdown {
			m.breakdown = BreakdownAgent
			m.scrollOffset = 0
		}
		return m, nil
	case "c":
		if m.view == ViewBreakdown {
			if m.scope.Kind != usage.ScopeAll {
				if m.cfg.DisableProfileSwitch {
					m.infoMsg = "By Profile comparison is available in All Profiles scope (press P)"
				} else {
					m.infoMsg = "By Profile comparison is available in All Profiles scope (press p)"
				}
				return m, nil
			}
			m.breakdown = BreakdownProfile
			m.scrollOffset = 0
			return m, m.loadProfilesCmd(false)
		}
		return m, nil
	case "o":
		if m.view == ViewSessions {
			m.sessionSort = (m.sessionSort + 1) % 3
			m.sessionCursor = 0
			m.scrollOffset = 0
		}
		return m, nil
	case "/":
		if m.view == ViewSessions {
			m.filtering = true
			m.filterInput.Focus()
			return m, textinput.Blink
		}
		return m, nil
	default:
		// Ignore unhandled keys.
	}
	return m, nil
}

func packRenderSize(w, h int) uint64 {
	if w < 20 {
		w = 20
	} else if w > math.MaxInt32 {
		w = math.MaxInt32
	}
	if h < 2 {
		h = 2
	} else if h > math.MaxInt32 {
		h = math.MaxInt32
	}
	return (uint64(w) << 32) | uint64(h)
}

func (m Model) renderBodySize() (int, int) {
	if m.lastRenderSize != nil {
		if packed := m.lastRenderSize.Load(); packed != 0 {
			w := int((packed >> 32) & 0x7fffffff)
			h := int(packed & 0x7fffffff)
			return max(w, 20), max(h, 2)
		}
	}
	return max(m.width, 20), max(m.height-6, 2)
}

func (m *Model) scrollBy(delta int) {
	w, h := m.renderBodySize()
	total := len(m.buildBodyLines(w))
	maxOffset := max(total-h, 0)
	cur := min(max(m.scrollOffset, 0), maxOffset)
	m.scrollOffset = min(max(cur+delta, 0), maxOffset)
}

func (m Model) moveCursor(delta int) Model {
	if m.view == ViewSessions {
		sess := m.filteredSortedSessions()
		if len(sess) == 0 {
			m.sessionCursor = 0
			m.scrollOffset = 0
			return m
		}
		m.sessionCursor = min(max(m.sessionCursor+delta, 0), len(sess)-1)
		m.ensureSessionCursorVisible()
		return m
	}
	m.scrollBy(delta)
	return m
}

func (m *Model) ensureSessionCursorVisible() {
	w, vpH := m.renderBodySize()
	groups := m.groupedSessions()
	if len(groups) == 0 {
		m.scrollOffset = 0
		return
	}
	// Compute exact body line index of the selected session row and its drawer,
	// accounting for non-selectable folder headers.
	lineIdx := 0
	if m.result.Snapshot != nil {
		lineIdx += len(m.result.Snapshot.Report.Warnings)
	}
	lineIdx++ // Sessions title line
	if m.filtering || m.filterQuery != "" {
		lineIdx++ // filter input / banner
	}
	lineIdx++ // column header line

	rowStart, rowEnd := lineIdx, lineIdx
	idx := 0
	found := false
	for _, g := range groups {
		groupHeaderLine := lineIdx
		lineIdx++ // folder header row
		for j, s := range g.Sessions {
			extra := 0
			if m.isSessionExpanded(s) {
				if s.Project != "" {
					extra++ // Folder:
				}
				extra++ // Session ID:
				if len(s.ModelBreakdowns) == 0 {
					extra++
				} else {
					extra += len(s.ModelBreakdowns)
				}
			}
			if idx == m.sessionCursor {
				rowStart = lineIdx
				if j == 0 {
					rowStart = groupHeaderLine
				}
				rowEnd = lineIdx + extra
				found = true
				break
			}
			lineIdx += 1 + extra
			idx++
		}
		if found {
			break
		}
	}

	total := len(m.buildBodyLines(w))
	maxOffset := max(total-vpH, 0)
	off := min(max(m.scrollOffset, 0), maxOffset)
	if rowStart < off {
		off = rowStart
	} else if rowEnd >= off+vpH {
		off = min(rowEnd-vpH+1, rowStart)
	}
	m.scrollOffset = min(max(off, 0), maxOffset)
}

func (m *Model) toggleExpandedSession() {
	sess := m.filteredSortedSessions()
	if m.sessionCursor < 0 || m.sessionCursor >= len(sess) {
		return
	}
	key := sessionKeyFor(sess[m.sessionCursor])
	if m.hasExpandedSession && m.expandedSession == key {
		m.expandedSession = sessionKey{}
		m.hasExpandedSession = false
	} else {
		m.expandedSession = key
		m.hasExpandedSession = true
	}
	m.ensureSessionCursorVisible()
}

func (m Model) isSessionExpanded(s usage.Session) bool {
	return m.hasExpandedSession && sessionKeyFor(s) == m.expandedSession
}

func (m Model) setView(v ViewKind) (Model, tea.Cmd) {
	if m.view != v {
		m.scrollOffset = 0
	}
	m.view = v
	if v == ViewBreakdown && m.breakdown == BreakdownProfile {
		if m.scope.Kind != usage.ScopeAll {
			m.breakdown = BreakdownAgent
			return m, nil
		}
		if !m.profilesLoaded || m.profilesDueForRefresh() {
			return m, m.loadProfilesCmd(false)
		}
	}
	return m, nil
}

func (m *Model) resetPosition() {
	m.scrollOffset = 0
	m.sessionCursor = 0
	m.expandedSession = sessionKey{}
	m.hasExpandedSession = false
}

// applyResult updates the cached report while preserving the user's scroll
// offset and selected session row across automatic and manual refreshes.
func (m *Model) applyResult(res usage.CacheResult) {
	prevCursor := m.sessionCursor
	var prevKey sessionKey
	var hasPrevKey bool
	if prevCursor > 0 || m.hasExpandedSession {
		if prevSess := m.filteredSortedSessions(); prevCursor >= 0 && prevCursor < len(prevSess) {
			prevKey = sessionKeyFor(prevSess[prevCursor])
			hasPrevKey = true
		}
	}

	m.result = res
	m.lastModTime = res.SnapshotModTime
	m.lastSize = res.SnapshotSize

	sess := m.filteredSortedSessions()
	switch {
	case len(sess) == 0:
		m.sessionCursor = 0
	case hasPrevKey:
		found := -1
		for i, s := range sess {
			if sessionKeyFor(s) == prevKey {
				found = i
				break
			}
		}
		if found >= 0 {
			m.sessionCursor = found
			if m.view == ViewSessions {
				m.ensureSessionCursorVisible()
			}
		} else {
			m.sessionCursor = min(max(prevCursor, 0), len(sess)-1)
		}
	default:
		m.sessionCursor = min(max(prevCursor, 0), len(sess)-1)
	}

	if m.lastRenderSize != nil && m.lastRenderSize.Load() != 0 {
		m.scrollBy(0)
	}
}

func (m Model) setScope(s usage.Scope) (Model, tea.Cmd) {
	if m.scope != s {
		m.resetPosition()
	}
	m.scope = s
	if s.Kind == usage.ScopeProfile && s.Profile != "" {
		m.lastProfile = s.Profile
		for i, p := range m.profileList {
			if p == s.Profile {
				m.profileIdx = i
				break
			}
		}
	}
	if s.Kind != usage.ScopeAll && m.breakdown == BreakdownProfile {
		m.breakdown = BreakdownAgent
	}
	return m, m.reloadScope(false)
}

func (m *Model) cycleScope() {
	prev := m.scope
	if len(m.profileList) == 0 {
		m.scope = usage.Scope{Kind: usage.ScopeAll}
		if m.scope != prev {
			m.resetPosition()
		}
		return
	}
	switch {
	case m.scope.Kind == usage.ScopeAll:
		m.profileIdx = 0
		m.scope = usage.Scope{Kind: usage.ScopeProfile, Profile: m.profileList[0]}
	case m.profileIdx+1 < len(m.profileList):
		m.profileIdx++
		m.scope = usage.Scope{Kind: usage.ScopeProfile, Profile: m.profileList[m.profileIdx]}
	default:
		m.scope = usage.Scope{Kind: usage.ScopeAll}
	}
	if m.scope.Kind == usage.ScopeProfile && m.scope.Profile != "" {
		m.lastProfile = m.scope.Profile
	}
	if m.scope != prev {
		m.resetPosition()
	}
	if m.scope.Kind != usage.ScopeAll && m.breakdown == BreakdownProfile {
		m.breakdown = BreakdownAgent
	}
}

func (m *Model) reloadScope(forceRefresh bool) tea.Cmd {
	m.gen++
	m.unlockedStreak = 0
	if forceRefresh {
		m.forceInFlight = true
		m.refreshRequestedAt = m.cfg.Now().UTC()
	}
	return m.makeLoadCmd(m.gen, m.scope, forceRefresh)
}

func (m Model) makeLoadCmd(gen uint64, scope usage.Scope, forceRefresh bool) tea.Cmd {
	fn := m.cfg.LoadUsage
	scopeKey := scope.Key()
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadCmdTimeout)
		defer cancel()
		res := fn(ctx, scope, forceRefresh)
		return loadDoneMsg{gen: gen, scopeKey: scopeKey, forced: forceRefresh, res: res}
	}
}

func (m *Model) loadProfilesCmd(forceRefresh bool) tea.Cmd {
	fn := m.cfg.LoadProfiles
	if fn == nil {
		return nil
	}
	gen := m.gen
	if forceRefresh {
		m.refreshRequestedAt = m.cfg.Now().UTC()
		m.unlockedStreak = 0
	}
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(context.Background(), loadCmdTimeout)
		defer cancel()
		summaries, refreshing := fn(ctx, forceRefresh)
		return profilesDoneMsg{gen: gen, summaries: summaries, refreshing: refreshing}
	}
}

func (m Model) scheduleTick(fast bool) tea.Cmd {
	d := idlePollInterval
	if fast {
		d = fastPollInterval
	}
	gen := m.gen
	return tea.Tick(d, func(time.Time) tea.Msg {
		return pollTickMsg{gen: gen, fast: fast}
	})
}
