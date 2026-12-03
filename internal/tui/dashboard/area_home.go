package dashboard

import (
	"fmt"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

var homeZoneSeq uint64

// HomeNavTarget describes the target area and sub-section selected from HomeModel.
type HomeNavTarget struct {
	area           Area
	profSection    profileSection
	profFocusRight bool
	capSection     capSection
	provFocus      provFocusPane
}

type homeCard struct {
	key      string
	title    string
	subtitle string
	badge    string
	target   HomeNavTarget
}

// HomeModel implements AreaHome (0:Home) with a self-explanatory 7-card menu.
type HomeModel struct {
	state *dashboardState
	theme tui.Theme

	cards       []homeCard
	filtered    []int
	cursor      int
	offset      int
	filtering   bool
	filterInput textinput.Model

	summaryAgent  string
	summaryMode   string
	summaryProfs  int
	summaryCaps   int
	summaryPrefix string

	zonePrefix string
	width      int
	height     int
}

// NewHomeModel builds the AreaHome sub-model.
func NewHomeModel(state *dashboardState, theme tui.Theme) HomeModel {
	tui.EnsureZoneManager()
	ti := textinput.New()
	ti.Prompt = "/ "
	ti.Placeholder = "filter menu..."
	theme.ApplyTextInputStyles(&ti)

	m := HomeModel{
		state:       state,
		theme:       theme,
		filterInput: ti,
		zonePrefix:  fmt.Sprintf("hm-%d-", atomic.AddUint64(&homeZoneSeq, 1)),
		width:       76,
		height:      18,
	}
	m.SyncFromState()
	return m
}

// SyncFromState refreshes the status summary banner and menu card badges.
func (m *HomeModel) SyncFromState() {
	agent := "unset"
	mode := "Standard"
	profCount := 0
	capCount := 0
	gwCount := 0
	secretStore := ""
	netMode := "outbound"
	ruleCount := 0
	prefix := config.DefaultPrefixKey

	if cfg := m.state.cfg; cfg != nil {
		profCount = len(cfg.Contexts)
		ruleCount = len(cfg.NeverAllow) + len(cfg.NeverAllowEnv)

		profName := cfg.DefaultContext
		if profName == "" {
			profName = "default"
		}
		if ctx, ok := cfg.Contexts[profName]; ok {
			agent = nonEmpty(ctx.Agent, "unset")
			if ctx.Yolo != nil && *ctx.Yolo {
				mode = "Autonomous"
			}
			capCount = len(ctx.Capabilities)
			gwCount = len(ctx.Gateways)
			secretStore = ctx.Secret
			if ctx.Sandbox != nil {
				switch {
				case ctx.Sandbox.Disabled:
					netMode = "disabled"
				case ctx.Sandbox.Inline != nil && ctx.Sandbox.Inline.Network != nil && ctx.Sandbox.Inline.Network.Mode != "":
					netMode = ctx.Sandbox.Inline.Network.Mode
				}
			}
		}

		if rc, err := aidectx.Resolve(cfg, m.state.cwd, aidectx.GitRemotes(m.state.cwd)); err == nil && rc != nil {
			prefix = nonEmpty(rc.Preferences.Prefix, config.DefaultPrefixKey)
		} else {
			pref := config.ResolvePreferences(cfg.Preferences, nil)
			prefix = nonEmpty(pref.Prefix, config.DefaultPrefixKey)
		}
	}

	m.summaryAgent = agent
	m.summaryMode = mode
	m.summaryProfs = profCount
	m.summaryCaps = capCount
	m.summaryPrefix = prefix

	secBadge := "age wizard"
	if secretStore != "" {
		secBadge = "store: " + secretStore
	}
	sbBadge := netMode
	if ruleCount > 0 {
		sbBadge = fmt.Sprintf("%s, %d rules", netMode, ruleCount)
	}

	m.cards = []homeCard{
		{
			key:      "1",
			title:    "1. Onboarding, Secrets & Age Key",
			subtitle: "Guided wizard to enroll a YubiKey or local age key, default agent, and encrypted API tokens",
			badge:    secBadge,
			target:   HomeNavTarget{area: AreaOnboarding},
		},
		{
			key:      "2",
			title:    "2. Default Agent & Profiles",
			subtitle: "Choose your default AI agent (claude, agy, codex) and customize profile permissions",
			badge:    fmt.Sprintf("%d profiles", profCount),
			target:   HomeNavTarget{area: AreaProfiles, profSection: profSecIdentity},
		},
		{
			key:      "3",
			title:    "3. Capabilities & Tool Packs",
			subtitle: "Enable or create reusable tool & credential packs (git, github, aws, k8s, gcp)",
			badge:    fmt.Sprintf("%d enabled", capCount),
			target:   HomeNavTarget{area: AreaCapabilities, capSection: capSecBrowse},
		},
		{
			key:      "4",
			title:    "4. Skillshare, MCP & Doctor",
			subtitle: "Sync skills, MCP servers, plugins & hooks, and auto-fix setup warnings (Doctor)",
			badge:    "Prefix: " + prefix,
			target:   HomeNavTarget{area: AreaProvision, provFocus: provPaneDoctor},
		},
		{
			key:      "5",
			title:    "5. Usage & Spend",
			subtitle: "Inspect daily, session, and per-model ccusage spend across profiles",
			badge:    "ccusage",
			target:   HomeNavTarget{area: AreaUsage},
		},
		{
			key:      "6",
			title:    "6. Sandbox, Guards & Network",
			subtitle: "Inspect or allow extra writable folders, network domains, and seatbelt guards",
			badge:    sbBadge,
			target:   HomeNavTarget{area: AreaCapabilities, capSection: capSecGuardsNet},
		},
		{
			key:      "7",
			title:    "7. LLM Gateways & Routing",
			subtitle: "Configure LLM gateways (anthropic, openai, openrouter, bedrock, vertex, ollama, custom URL)",
			badge:    fmt.Sprintf("%d configured", gwCount),
			target:   HomeNavTarget{area: AreaProfiles, profSection: profSecGateways, profFocusRight: true},
		},
	}
	m.rebuildFiltered()
	m.clampCursor()
}

// SetSize updates viewport dimensions.
func (m *HomeModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	m.filterInput.SetWidth(max(m.width-6, 10))
	m.ensureVisible()
}

// IsCapturingInput reports whether the menu filter input is focused.
func (m HomeModel) IsCapturingInput() bool {
	return m.filtering
}

// HandleEsc clears any active filter without quitting.
func (m *HomeModel) HandleEsc() bool {
	if m.filtering || m.filterInput.Value() != "" {
		m.filtering = false
		m.filterInput.Blur()
		m.filterInput.SetValue("")
		m.rebuildFiltered()
		m.clampCursor()
		return true
	}
	return false
}

// Update processes keyboard and mouse navigation on the Home menu.
func (m HomeModel) Update(msg tea.Msg) (HomeModel, *HomeNavTarget, tea.Cmd) {
	switch mm := msg.(type) {
	case tea.MouseWheelMsg:
		if m.filtering {
			return m, nil, nil
		}
		switch mm.Button {
		case tea.MouseWheelUp:
			m.moveCursor(-1)
		case tea.MouseWheelDown:
			m.moveCursor(1)
		default:
		}
		return m, nil, nil
	case tea.MouseClickMsg:
		if m.filtering {
			return m, nil, nil
		}
		if mm.Button == tea.MouseLeft && zone.DefaultManager != nil && m.zonePrefix != "" {
			end := min(m.offset+m.visibleCards(), len(m.filtered))
			for i := m.offset; i < end; i++ {
				if zone.Get(m.zonePrefix + strconv.Itoa(i)).InBounds(mm) {
					m.cursor = i
					m.ensureVisible()
					t := m.cards[m.filtered[i]].target
					return m, &t, nil
				}
			}
		}
		return m, nil, nil
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.filtering {
			prev := m.filterInput.Value()
			var cmd tea.Cmd
			m.filterInput, cmd = m.filterInput.Update(msg)
			if m.filterInput.Value() != prev {
				m.rebuildFiltered()
				m.cursor = 0
				m.offset = 0
			}
			return m, nil, cmd
		}
		return m, nil, nil
	}

	if m.filtering {
		switch km.String() {
		case "esc":
			m.HandleEsc()
			return m, nil, nil
		case "enter":
			m.filtering = false
			m.filterInput.Blur()
			return m, nil, nil
		default:
			prev := m.filterInput.Value()
			var cmd tea.Cmd
			m.filterInput, cmd = m.filterInput.Update(km)
			if m.filterInput.Value() != prev {
				m.rebuildFiltered()
				m.cursor = 0
				m.offset = 0
			}
			return m, nil, cmd
		}
	}

	switch s := km.String(); s {
	case "up", "k":
		m.moveCursor(-1)
	case "down", "j":
		m.moveCursor(1)
	case "pgup":
		m.moveCursor(-max(m.visibleCards()-1, 1))
	case "pgdown":
		m.moveCursor(max(m.visibleCards()-1, 1))
	case "enter", "space", " ":
		if m.cursor >= 0 && m.cursor < len(m.filtered) {
			t := m.cards[m.filtered[m.cursor]].target
			m.filterInput.SetValue("")
			m.rebuildFiltered()
			return m, &t, nil
		}
	case "g":
		m.cursor = 0
		m.clampCursor()
	case "G":
		m.cursor = max(len(m.filtered)-1, 0)
		m.clampCursor()
	case "/":
		m.filtering = true
		return m, nil, m.filterInput.Focus()
	default:
		if idx := slices.IndexFunc(m.cards, func(c homeCard) bool { return c.key == s }); idx >= 0 {
			t := m.cards[idx].target
			m.filterInput.SetValue("")
			m.rebuildFiltered()
			return m, &t, nil
		}
	}
	return m, nil, nil
}

func (m HomeModel) summaryLines(maxW int) []string {
	summary := fmt.Sprintf("Default Agent: %s (%s) • Profiles: %d • Capabilities: %d • Prefix: %s",
		m.summaryAgent, m.summaryMode, m.summaryProfs, m.summaryCaps, m.summaryPrefix)
	if lipgloss.Width(summary) > maxW {
		summary = fmt.Sprintf("Default Agent: %s (%s)  Profiles: %d  Caps: %d  Prefix: %s",
			m.summaryAgent, m.summaryMode, m.summaryProfs, m.summaryCaps, m.summaryPrefix)
	}
	return tui.WrapText(summary, maxW)
}

func (m HomeModel) visibleCards() int {
	maxW := max(m.width, 16)
	// Header (1) + wrapped summary banner + optional divider (1) + optional filter (1) + footer (1).
	overhead := 1 + len(m.summaryLines(maxW)) + 1
	if m.height >= 22 {
		overhead++
	}
	if m.filtering || m.filterInput.Value() != "" {
		overhead++
	}
	avail := max(m.height-overhead, 2)
	return max(avail/2, 1)
}

func (m *HomeModel) moveCursor(delta int) {
	if len(m.filtered) == 0 {
		m.cursor = 0
		m.offset = 0
		return
	}
	m.cursor += delta
	m.clampCursor()
}

func (m *HomeModel) clampCursor() {
	if len(m.filtered) == 0 {
		m.cursor = 0
		m.offset = 0
		return
	}
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor >= len(m.filtered) {
		m.cursor = len(m.filtered) - 1
	}
	m.ensureVisible()
}

func (m *HomeModel) ensureVisible() {
	vis := m.visibleCards()
	if m.cursor < m.offset {
		m.offset = m.cursor
	}
	if m.cursor >= m.offset+vis {
		m.offset = m.cursor - vis + 1
	}
	if m.offset < 0 {
		m.offset = 0
	}
}

func (m *HomeModel) rebuildFiltered() {
	q := strings.ToLower(strings.TrimSpace(m.filterInput.Value()))
	m.filtered = m.filtered[:0]
	for i, c := range m.cards {
		if q == "" ||
			strings.Contains(strings.ToLower(c.title), q) ||
			strings.Contains(strings.ToLower(c.subtitle), q) ||
			strings.Contains(strings.ToLower(c.badge), q) {
			m.filtered = append(m.filtered, i)
		}
	}
}

// View renders the AreaHome summary banner and 2-line rich menu cards.
func (m HomeModel) View(width, height int) string {
	maxW := max(width, 16)
	m.width = maxW
	if height > 0 {
		m.height = height
		m.ensureVisible()
	}
	var lines []string

	lines = append(lines, formatSectionHeader(m.theme, "Home — Configure aide", maxW))

	for _, wl := range m.summaryLines(maxW) {
		lines = append(lines, m.theme.StatusInfo.Render(wl))
	}
	if m.height >= 22 {
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
	}

	if m.filtering {
		lines = append(lines, m.filterInput.View())
	} else if q := m.filterInput.Value(); q != "" {
		lines = append(lines, m.theme.Muted.Render(tui.Truncate("filter: "+q+" (Esc clear)", maxW)))
	}

	if len(m.filtered) == 0 {
		lines = append(lines, m.theme.Muted.Render(tui.Truncate("(no matching menu items)", maxW)))
	} else {
		vis := m.visibleCards()
		end := min(m.offset+vis, len(m.filtered))
		usedLines := countRenderedLines(lines)
		for i := m.offset; i < end; i++ {
			c := m.cards[m.filtered[i]]
			prefix := "  "
			titleStyle := m.theme.Title
			if i == m.cursor {
				prefix = "> "
				titleStyle = m.theme.Cursor
			}

			badgeStr := ""
			if c.badge != "" && maxW >= 44 {
				badgeStr = "[" + c.badge + "]"
			}
			leftTitle := prefix + c.title
			leftW := lipgloss.Width(leftTitle)
			badgeW := lipgloss.Width(badgeStr)
			var line1 string
			if !m.theme.NoColor && badgeStr != "" && leftW+2+badgeW <= maxW {
				badgeStyle := m.theme.StatusInfo
				if i == m.cursor {
					badgeStyle = m.theme.KeyBadge
				}
				line1 = titleStyle.Render(leftTitle) + strings.Repeat(" ", maxW-leftW-badgeW) + badgeStyle.Render(badgeStr)
			} else {
				line1Text := leftTitle
				if badgeStr != "" && leftW+2+badgeW <= maxW {
					line1Text += strings.Repeat(" ", maxW-leftW-badgeW) + badgeStr
				}
				line1 = titleStyle.Render(tui.Truncate(line1Text, maxW))
			}
			line2 := m.theme.Muted.Render(tui.Truncate("    "+c.subtitle, maxW))
			card := line1 + "\n" + line2
			if zone.DefaultManager != nil && m.zonePrefix != "" && (m.height <= 0 || usedLines+2 <= m.height) {
				card = zone.Mark(m.zonePrefix+strconv.Itoa(i), card)
			}
			lines = append(lines, card)
			usedLines += 2
		}
	}

	lines = append(lines, tui.RenderKeyHints(m.theme, "↑/↓:select  Enter/1-7/click:open  /:filter  0-5/Tab:areas  q:quit", maxW))
	return strings.Join(lines, "\n")
}
