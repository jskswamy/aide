package dashboard

import (
	"errors"
	"path/filepath"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/usageview"
	zone "github.com/lrstanley/bubblezone/v2"
)

type dashboardState struct {
	configDir    string
	configPath   string
	stateDir     string
	cwd          string
	homeDir      string
	version      string
	profileHint  string
	forceInit    bool
	cfg          *config.Config
	configExists bool
	loadErr      string
	statusMsg    string
	errMsg       string
}

func newDashboardState(cfg Config) *dashboardState {
	s := &dashboardState{
		configDir:   cfg.ConfigDir,
		configPath:  filepath.Join(cfg.ConfigDir, "config.yaml"),
		stateDir:    cfg.StateDir,
		cwd:         cfg.CWD,
		homeDir:     cfg.HomeDir,
		version:     cfg.Version,
		profileHint: cfg.ProfileHint,
		forceInit:   cfg.ForceInit,
	}
	s.reload()
	return s
}

func (s *dashboardState) reload() {
	s.configExists = config.HasConfigFiles(s.configDir)

	loaded, err := config.Load(s.configDir, s.cwd)
	if err != nil {
		s.loadErr = err.Error()
		s.cfg = config.FailedLoad(err)
		return
	}
	s.loadErr = ""
	s.cfg = loaded
}

func (s *dashboardState) saveConfig() error {
	if s.cfg == nil {
		return errors.New("configuration not loaded")
	}
	if err := config.ValidateForWrite(s.cfg, s.homeDir); err != nil {
		return err
	}
	if err := config.WriteConfigTo(s.cfg, s.configPath); err != nil {
		return err
	}
	s.reload()
	return nil
}

// Model is the top-level BubbleTea model for aide's standalone dashboard.
type Model struct {
	cfg    Config
	theme  tui.Theme
	state  *dashboardState
	tabBar tui.TabBar
	width  int
	height int

	home         HomeModel
	onboarding   OnboardingModel
	profiles     ProfilesModel
	capabilities CapabilitiesModel
	provision    ProvisionModel
	usage        UsageModel
}

// NewModel builds the dashboard Model from cfg.
func NewModel(cfg Config) Model {
	tui.EnsureZoneManager()
	cfg = normalizeConfig(cfg)
	theme := buildDashboardTheme()
	state := newDashboardState(cfg)

	tabs := []tui.TabItem{
		{ID: string(AreaHome), Label: "Home", Shortcut: "0"},
		{ID: string(AreaOnboarding), Label: "Onboarding", Shortcut: "1"},
		{ID: string(AreaProfiles), Label: "Profiles", Shortcut: "2"},
		{ID: string(AreaCapabilities), Label: "Capabilities", Shortcut: "3"},
		{ID: string(AreaProvision), Label: "Provision & Doctor", Shortcut: "4"},
		{ID: string(AreaUsage), Label: "Usage", Shortcut: "5"},
	}
	tb := tui.NewTabBar(theme, tabs)

	initial := resolveInitialArea(cfg.InitialArea, state.configExists, cfg.Embedded)
	tb.SelectByID(string(initial))

	m := Model{
		cfg:          cfg,
		theme:        theme,
		state:        state,
		tabBar:       tb,
		width:        cfg.Cols,
		height:       cfg.Rows,
		home:         NewHomeModel(state, theme),
		onboarding:   NewOnboardingModel(state, cfg.Deps, theme),
		profiles:     NewProfilesModel(state, theme),
		capabilities: NewCapabilitiesModel(state, theme),
		provision:    NewProvisionModel(state, cfg.Deps, theme),
		usage:        NewUsageModel(state, cfg.Deps, theme),
	}
	_ = m.usage.SetActive(initial == AreaUsage)
	m.propagateSize()
	return m
}

func resolveInitialArea(requested Area, configExists, embedded bool) Area {
	switch requested {
	case AreaHome, AreaOnboarding, AreaProfiles, AreaCapabilities, AreaProvision, AreaUsage:
		return requested
	case AreaAuto:
		if !configExists {
			return AreaOnboarding
		}
		if embedded {
			return AreaProfiles
		}
		return AreaHome
	default:
		if !configExists {
			return AreaOnboarding
		}
		if embedded {
			return AreaProfiles
		}
		return AreaHome
	}
}

// ActiveArea returns the currently selected dashboard Area.
func (m Model) ActiveArea() Area {
	if it, ok := m.tabBar.ActiveItem(); ok {
		return Area(it.ID)
	}
	return AreaProfiles
}

// Init kicks off initial async loading for the active area and age discovery.
func (m Model) Init() tea.Cmd {
	cmds := []tea.Cmd{m.onboarding.Init()}
	switch m.ActiveArea() {
	case AreaProvision:
		cmds = append(cmds, m.provision.Init())
	case AreaUsage:
		cmds = append(cmds, m.usage.Init())
	case AreaAuto, AreaHome, AreaOnboarding, AreaProfiles, AreaCapabilities:
		// Loaded lazily when opened or synced on demand.
	}
	return tea.Batch(cmds...)
}

// Update routes messages, top-level navigation, and area actions.
func (m Model) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	if usageview.IsUsageMsg(msg) {
		var cmd tea.Cmd
		m.usage, cmd = m.usage.Update(msg)
		return m, cmd
	}

	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		if msg.Width > 0 {
			m.width = msg.Width
		}
		if msg.Height > 0 {
			m.height = msg.Height
		}
		m.propagateSize()
		return m, nil

	case configReloadedMsg:
		m.state.reload()
		m.syncAllAreas()
		return m, nil

	case onboardAgeLoadedMsg, onboardAppliedMsg:
		var cmd tea.Cmd
		m.onboarding, cmd = m.onboarding.Update(msg)
		if applied, ok := msg.(onboardAppliedMsg); ok && applied.err == nil {
			m.state.reload()
			m.provision.loaded = false
			m.syncAllAreas()
			if invCmd := m.usage.Invalidate(); invCmd != nil {
				return m, tea.Batch(cmd, invCmd)
			}
		}
		return m, cmd

	case provisionLoadedMsg, provisionAppliedMsg, doctorLoadedMsg, doctorFixDoneMsg:
		var cmd tea.Cmd
		m.provision, cmd = m.provision.Update(msg)
		return m, cmd

	case tea.MouseMsg:
		if !m.isCapturingInput() {
			if _, clicked := m.tabBar.HandleMouse(msg); clicked {
				return m, m.onAreaActivated()
			}
		}
		return m.updateActiveArea(msg)

	case tea.PasteMsg:
		if m.isCapturingInput() {
			return m.updateActiveArea(msg)
		}
		return m, nil

	case tea.KeyPressMsg:
		if msg.String() == "ctrl+c" {
			return m, tea.Quit
		}
		if m.isCapturingInput() {
			return m.updateActiveArea(msg)
		}

		if msg.String() == "esc" {
			if m.handleActiveEsc() {
				return m, nil
			}
			if !m.cfg.Embedded && m.ActiveArea() != AreaHome {
				return m, m.selectArea(AreaHome)
			}
			return m, tea.Quit
		}

		switch s := msg.String(); s {
		case "tab":
			m.tabBar.Next()
			return m, m.onAreaActivated()
		case "shift+tab":
			m.tabBar.Prev()
			return m, m.onAreaActivated()
		case "backspace":
			if m.ActiveArea() != AreaHome {
				return m, m.selectArea(AreaHome)
			}
		case "ctrl+r":
			m.state.reload()
			m.state.statusMsg = "Reloaded configuration"
			m.state.errMsg = ""
			m.profiles.dirty = false
			m.profiles.infoMsg = ""
			m.profiles.errMsg = ""
			m.capabilities.dirty = false
			m.capabilities.infoMsg = ""
			m.capabilities.errMsg = ""
			m.syncAllAreas()
			return m, m.onAreaActivated()
		case "q":
			return m, tea.Quit
		case "0":
			return m, m.selectArea(AreaHome)
		case "1", "2", "3", "4", "5":
			if m.ActiveArea() != AreaHome {
				if m.ActiveArea() == AreaCapabilities && m.capabilities.HandlesDigit(s) {
					return m.updateActiveArea(msg)
				}
				switch s {
				case "1":
					return m, m.selectArea(AreaOnboarding)
				case "2":
					return m, m.selectArea(AreaProfiles)
				case "3":
					return m, m.selectArea(AreaCapabilities)
				case "4":
					return m, m.selectArea(AreaProvision)
				case "5":
					return m, m.selectArea(AreaUsage)
				}
			}
		}
		return m.updateActiveArea(msg)
	}

	return m.updateActiveArea(msg)
}

func (m *Model) selectArea(area Area) tea.Cmd {
	if !m.tabBar.SelectByID(string(area)) {
		return nil
	}
	return m.onAreaActivated()
}

func (m *Model) applyHomeNav(nav HomeNavTarget) tea.Cmd {
	if !m.tabBar.SelectByID(string(nav.area)) {
		return nil
	}
	switch nav.area {
	case AreaProfiles:
		m.profiles.section = nav.profSection
		m.profiles.focusRight = nav.profFocusRight
	case AreaCapabilities:
		m.capabilities.section = nav.capSection
	case AreaProvision:
		m.provision.focus = nav.provFocus
	default:
	}
	return m.onAreaActivated()
}

func (m *Model) onAreaActivated() tea.Cmd {
	m.state.errMsg = ""
	if m.ActiveArea() != AreaUsage {
		_ = m.usage.SetActive(false)
	}
	switch m.ActiveArea() {
	case AreaHome:
		m.home.SyncFromState()
	case AreaOnboarding:
		m.onboarding.SyncFromState()
		if !m.onboarding.ageLoaded {
			return m.onboarding.Init()
		}
	case AreaProfiles:
		m.profiles.SyncFromState()
	case AreaCapabilities:
		m.capabilities.SyncFromState()
	case AreaProvision:
		m.provision.SyncFromState()
		return m.provision.EnsureLoaded()
	case AreaUsage:
		m.usage.SyncFromState()
		if cmd := m.usage.SetActive(true); cmd != nil {
			return cmd
		}
		return m.usage.EnsureLoaded()
	case AreaAuto:
	}
	return nil
}

func (m *Model) syncAllAreas() {
	m.home.SyncFromState()
	m.onboarding.SyncFromState()
	m.profiles.SyncFromState()
	m.capabilities.SyncFromState()
	m.provision.SyncFromState()
	m.usage.SyncFromState()
}

func (m *Model) propagateSize() {
	innerW, innerH := m.bodySize()
	m.home.SetSize(innerW, innerH)
	m.onboarding.SetSize(innerW, innerH)
	m.profiles.SetSize(innerW, innerH)
	m.capabilities.SetSize(innerW, innerH)
	m.provision.SetSize(innerW, innerH)
	m.usage.SetSize(innerW, innerH)
}

func (m Model) bodySize() (int, int) {
	w := max(m.width, 16)
	h := max(m.height, 8)
	// Header (1) + TabBar (1) + Footer (1) + panel border (2 when bordered).
	chrome := 3
	if w >= 24 {
		w = max(w-6, 16)
		chrome += 2
	}
	return w, max(h-chrome, 3)
}

func (m Model) isCapturingInput() bool {
	switch m.ActiveArea() {
	case AreaHome:
		return m.home.IsCapturingInput()
	case AreaOnboarding:
		return m.onboarding.IsCapturingInput()
	case AreaProfiles:
		return m.profiles.IsCapturingInput()
	case AreaCapabilities:
		return m.capabilities.IsCapturingInput()
	case AreaProvision:
		return m.provision.IsCapturingInput()
	case AreaUsage:
		return m.usage.IsCapturingInput()
	case AreaAuto:
		return false
	default:
		return false
	}
}

func (m *Model) handleActiveEsc() bool {
	switch m.ActiveArea() {
	case AreaHome:
		return m.home.HandleEsc()
	case AreaOnboarding:
		return m.onboarding.HandleEsc()
	case AreaProfiles:
		return m.profiles.HandleEsc()
	case AreaCapabilities:
		return m.capabilities.HandleEsc()
	case AreaProvision:
		return m.provision.HandleEsc()
	case AreaUsage:
		return m.usage.HandleEsc()
	case AreaAuto:
		return false
	default:
		return false
	}
}

func (m Model) updateActiveArea(msg tea.Msg) (tea.Model, tea.Cmd) {
	var cmd tea.Cmd
	switch m.ActiveArea() {
	case AreaHome:
		var nav *HomeNavTarget
		m.home, nav, cmd = m.home.Update(msg)
		if nav != nil {
			return m, m.applyHomeNav(*nav)
		}
	case AreaOnboarding:
		m.onboarding, cmd = m.onboarding.Update(msg)
	case AreaProfiles:
		m.profiles, cmd = m.profiles.Update(msg)
	case AreaCapabilities:
		m.capabilities, cmd = m.capabilities.Update(msg)
	case AreaProvision:
		m.provision, cmd = m.provision.Update(msg)
	case AreaUsage:
		m.usage, cmd = m.usage.Update(msg)
	case AreaAuto:
	}
	return m, cmd
}

// View renders the full-screen 5-area dashboard safely within m.width x m.height.
func (m Model) View() tea.View {
	maxW := max(m.width, 16)
	maxH := max(m.height, 8)

	headerLeft := "aide config"
	if m.cfg.Embedded {
		headerLeft = "aide dashboard (Ctrl+O)"
	}
	if m.state.version != "" {
		headerLeft += " " + m.state.version
	}
	cfgStatus := "config: " + m.state.configDir
	if !m.state.configExists {
		cfgStatus = "uninitialized (" + m.state.configDir + ")"
	}
	if m.profiles.Dirty() || m.capabilities.Dirty() {
		cfgStatus += " [unsaved]"
	}
	headerText := tui.Truncate(headerLeft+"  "+cfgStatus, maxW)
	header := m.theme.Header.Render(headerText)
	tabLine := tui.Truncate(m.tabBar.View(maxW), maxW)

	var bannerLines []string
	switch {
	case m.state.loadErr != "":
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.state.loadErr}.Render(m.theme, maxW)
		if b != "" {
			bannerLines = append(bannerLines, strings.Split(b, "\n")...)
		}
	case m.state.errMsg != "":
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.state.errMsg}.Render(m.theme, maxW)
		if b != "" {
			bannerLines = append(bannerLines, strings.Split(b, "\n")...)
		}
	case m.state.statusMsg != "":
		b := tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.state.statusMsg}.Render(m.theme, maxW)
		if b != "" {
			bannerLines = append(bannerLines, strings.Split(b, "\n")...)
		}
	}

	footerText := "0:home  1-5/Tab:areas  Ctrl+R:reload  q/Ctrl+C:quit"
	if m.cfg.Embedded {
		footerText = "0-5/Tab:areas  q/Esc/Ctrl+C:back to modal"
	}
	footer := tui.RenderKeyHints(m.theme, footerText, maxW)

	overhead := 3 + len(bannerLines)
	if maxW >= 24 {
		overhead += 2
	}
	bodyH := max(maxH-overhead, 1)
	bodyW := maxW
	contentW := maxW
	if maxW >= 24 {
		contentW = max(maxW-6, 16)
		bodyW = min(contentW+4, maxW)
	}

	var body string
	switch m.ActiveArea() {
	case AreaHome:
		body = m.home.View(contentW, bodyH)
	case AreaOnboarding:
		body = m.onboarding.View(contentW, bodyH)
	case AreaProfiles:
		body = m.profiles.View(contentW, bodyH)
	case AreaCapabilities:
		body = m.capabilities.View(contentW, bodyH)
	case AreaProvision:
		body = m.provision.View(contentW, bodyH)
	case AreaUsage:
		body = m.usage.View(contentW, bodyH)
	case AreaAuto:
		body = m.home.View(contentW, bodyH)
	}

	body = clampLines(body, contentW, bodyH)

	var lines []string
	lines = append(lines, header, tabLine)
	lines = append(lines, bannerLines...)
	if maxW >= 24 {
		panel := m.theme.PanelFocused.Width(bodyW).Render(body)
		lines = append(lines, strings.Split(panel, "\n")...)
	} else {
		lines = append(lines, strings.Split(body, "\n")...)
	}
	lines = append(lines, footer)

	for i := range lines {
		if lipgloss.Width(lines[i]) > maxW {
			lines[i] = tui.Truncate(lines[i], maxW)
		}
	}
	if len(lines) > maxH {
		lines = lines[:maxH]
	}
	out := strings.Join(lines, "\n")
	if zone.DefaultManager != nil {
		out = zone.Scan(out)
	}
	v := tea.NewView(out)
	if m.cfg.UseAltScreen && !m.cfg.Embedded {
		v.AltScreen = true
	}
	if m.cfg.UseAltScreen || m.cfg.Embedded {
		v.MouseMode = tea.MouseModeCellMotion
	}
	if m.cfg.Embedded {
		v.DisableBracketedPasteMode = true
	}
	return v
}

func clampLines(s string, width, height int) string {
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if len(raw) > height {
		raw = raw[:height]
	}
	for i := range raw {
		if lipgloss.Width(raw[i]) > width {
			raw[i] = tui.Truncate(raw[i], width)
		}
	}
	for len(raw) < height {
		raw = append(raw, "")
	}
	return strings.Join(raw, "\n")
}

func countRenderedLines(lines []string) int {
	total := 0
	for _, l := range lines {
		total += strings.Count(l, "\n") + 1
	}
	return total
}

func clampBodyHeight(s string, maxLines int) string {
	if maxLines <= 0 {
		return ""
	}
	raw := strings.Split(strings.ReplaceAll(s, "\r\n", "\n"), "\n")
	if len(raw) > maxLines {
		raw = raw[:maxLines]
	}
	return strings.Join(raw, "\n")
}

func clampBody(s string, maxW, maxLines int) string {
	clamped := strings.Split(clampBodyHeight(s, maxLines), "\n")
	for i := range clamped {
		if lipgloss.Width(clamped[i]) > maxW {
			clamped[i] = tui.Truncate(clamped[i], maxW)
		}
	}
	return strings.Join(clamped, "\n")
}

func nonEmpty(val, fallback string) string {
	if strings.TrimSpace(val) == "" {
		return fallback
	}
	return val
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		p := strings.TrimSpace(part)
		if p != "" {
			out = append(out, p)
		}
	}
	return out
}

func formatSectionHeader(theme tui.Theme, title string, width int) string {
	return theme.SectionHeader.Render(tui.Truncate(title, width))
}

func renderSectionPills(theme tui.Theme, zonePrefix string, names []string, active int, suffix string, maxW int) string {
	var hints []string
	if suffix != "" {
		hints = append(hints, suffix)
		if strings.Contains(suffix, "f:pane") {
			hints = append(hints, "(←/→  f:pane)")
		}
		hints = append(hints, "(←/→)")
	}
	return tui.RenderSectionPills(theme, tui.SectionPillsSpec{
		ZonePrefix: zonePrefix,
		Names:      names,
		Active:     active,
		Hints:      hints,
	}, maxW)
}

func clickedSectionPill(zonePrefix string, count int, msg tea.MouseMsg) (int, bool) {
	return tui.ClickedSectionPill(zonePrefix, count, msg)
}
