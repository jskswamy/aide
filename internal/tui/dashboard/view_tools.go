package dashboard

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

type toolsModel struct {
	state       *dashboardState
	theme       tui.Theme
	category    ToolCategory
	showDetails bool
	list        tui.FilterList
	registry    map[string]capability.Capability
	errMsg      string
	infoMsg     string
	zonePrefix  string
	width       int
	height      int
}

func newToolsModel(state *dashboardState, theme tui.Theme) toolsModel {
	fl := tui.NewFilterList(theme, nil)
	fl.HideDescription = true
	fl.EmptyText = "(no matching tools & integrations)"
	return toolsModel{
		state:      state,
		theme:      theme,
		list:       fl,
		zonePrefix: "tools-",
		width:      76,
		height:     18,
	}
}

func (m *toolsModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	m.list.SetSize(m.width, max(m.height-8, 3))
}

func (m toolsModel) IsCapturingInput() bool {
	return m.list.IsFiltering()
}

func (m *toolsModel) HandleEsc() bool {
	if m.list.IsFiltering() || m.list.FilterValue() != "" {
		m.list.ClearFilter()
		return true
	}
	return false
}

func classifyToolCategory(name string, isCustom bool) string {
	if isCustom {
		return "Custom"
	}
	switch name {
	case "aws", "gcp", "azure", "digitalocean", "oci", "k8s", "helm", "terraform", "vault":
		return "Cloud"
	case "docker", "ssh", "gpg", "clipboard", "gpu", "network", "rex", "herdr", "tmux", "wezterm", "zellij", "kitty", "terminal-browser", "rtk", "skillshare":
		return "System"
	default:
		return "Dev"
	}
}

func (m *toolsModel) SelectTool(name string) {
	m.category = ToolCatAll
	for i, it := range m.list.Items() {
		if it.ID == name {
			m.list.SetCursor(i)
			return
		}
	}
}

func (m *toolsModel) SyncFromState(activeProfile string) {
	cfg := m.state.draftConfig()
	if cfg == nil {
		m.registry = capability.Builtins()
		m.list.SetItems(nil)
		return
	}
	m.registry = capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
	var enabledCaps []string
	if ctx, ok := cfg.Contexts[activeProfile]; ok {
		enabledCaps = ctx.Capabilities
	}

	names := slices.Sorted(maps.Keys(m.registry))
	var items []tui.ListItem
	for _, name := range names {
		c := m.registry[name]
		_, isCustom := cfg.Capabilities[name]
		enabled := slices.Contains(enabledCaps, name)
		if c.IsRetired() && !enabled && !isCustom {
			continue
		}
		cat := classifyToolCategory(name, isCustom)
		switch m.category {
		case ToolCatEnabled:
			if !enabled {
				continue
			}
		case ToolCatCloud:
			if cat != "Cloud" {
				continue
			}
		case ToolCatDev:
			if cat != "Dev" {
				continue
			}
		case ToolCatSystem:
			if cat != "System" {
				continue
			}
		case ToolCatCustom:
			if !isCustom {
				continue
			}
		case ToolCatAll, toolCatCount:
		}

		badge := cat
		if capability.IsHighAccess(c, isCustom) {
			badge = "High Access · " + cat
		}
		items = append(items, tui.ListItem{
			ID:          name,
			Title:       name,
			Description: c.Description,
			Badge:       badge,
			Checkable:   true,
			Selected:    enabled,
		})
	}
	m.list.SetItems(items)
}

func (m *toolsModel) toggleSelected(activeProfile string) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	it, ok := m.list.SelectedItem()
	if !ok {
		return
	}
	capName := it.ID
	var nowEnabled bool
	if err := m.state.mutateProfile(activeProfile, func(c *config.Context) error {
		if slices.Contains(c.Capabilities, capName) {
			c.Capabilities = slices.DeleteFunc(slices.Clone(c.Capabilities), func(s string) bool { return s == capName })
			nowEnabled = false
		} else {
			c.Capabilities = append(slices.Clone(c.Capabilities), capName)
			slices.Sort(c.Capabilities)
			nowEnabled = true
		}
		return nil
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	if nowEnabled {
		m.infoMsg = fmt.Sprintf("Enabled %s on %s", capName, activeProfile)
	} else {
		m.infoMsg = fmt.Sprintf("Disabled %s on %s", capName, activeProfile)
	}
	m.SyncFromState(activeProfile)
}

func (m *toolsModel) deleteSelectedCustom(activeProfile string) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	it, ok := m.list.SelectedItem()
	if !ok {
		return
	}
	cfg := m.state.draftConfig()
	if cfg == nil {
		return
	}
	if _, isCustom := cfg.Capabilities[it.ID]; !isCustom {
		m.errMsg = fmt.Sprintf("%q is a built-in tool and cannot be deleted", it.ID)
		return
	}
	if refs := customCapReferrers(cfg, it.ID); len(refs) > 0 {
		m.errMsg = fmt.Sprintf("cannot delete custom tool %q: used by %s", it.ID, strings.Join(refs, ", "))
		return
	}
	if err := m.state.mutateStage(func(draft *config.Config) error {
		delete(draft.Capabilities, it.ID)
		if len(draft.Capabilities) == 0 {
			draft.Capabilities = nil
		}
		return nil
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Deleted custom tool %q", it.ID)
	m.SyncFromState(activeProfile)
}

func (m toolsModel) Update(msg tea.Msg, activeProfile string) (toolsModel, tea.Cmd) {
	if mm, ok := msg.(tea.MouseMsg); ok {
		if !m.list.IsFiltering() {
			if idx, clicked := tui.ClickedSectionPill(m.zonePrefix, int(toolCatCount), mm); clicked {
				m.category = ToolCategory(idx)
				m.SyncFromState(activeProfile)
				return m, nil
			}
			if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if zone.Get(m.zonePrefix + "new-custom").InBounds(mm) {
					return m, func() tea.Msg { return openNewToolModalMsg{} }
				}
				if zone.Get(m.zonePrefix + "toggle-details").InBounds(mm) {
					m.showDetails = !m.showDetails
					return m, nil
				}
				if zone.Get(m.zonePrefix + "toggle-sel").InBounds(mm) {
					m.toggleSelected(activeProfile)
					return m, nil
				}
				if zone.Get(m.zonePrefix + "delete-custom").InBounds(mm) {
					m.deleteSelectedCustom(activeProfile)
					return m, nil
				}
			}
		}
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.list, toggled, cmd = m.list.Update(mm)
		if toggled != nil {
			m.toggleSelected(activeProfile)
		}
		return m, cmd
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.list.IsFiltering() {
			var cmd tea.Cmd
			m.list, _, cmd = m.list.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	if !m.list.IsFiltering() {
		switch km.String() {
		case "[":
			m.category = (m.category - 1 + toolCatCount) % toolCatCount
			m.SyncFromState(activeProfile)
			return m, nil
		case "]":
			m.category = (m.category + 1) % toolCatCount
			m.SyncFromState(activeProfile)
			return m, nil
		case "c", "n", "+":
			return m, func() tea.Msg { return openNewToolModalMsg{} }
		case " ", "space":
			m.toggleSelected(activeProfile)
			return m, nil
		case "enter", "i":
			m.showDetails = !m.showDetails
			return m, nil
		case "D", "x":
			m.deleteSelectedCustom(activeProfile)
			return m, nil
		}
	}

	prevIdx := m.list.Cursor()
	var cmd tea.Cmd
	m.list, _, cmd = m.list.Update(km)
	if m.list.Cursor() != prevIdx {
		m.errMsg = ""
	}
	return m, cmd
}

func (m toolsModel) View(width, height int, activeProfile string) string {
	maxW := max(width, 16)
	cfg := m.state.draftConfig()

	newBtn := m.theme.KeyBadge.Render("[+ New Custom (c)]")
	if zone.DefaultManager != nil {
		newBtn = zone.Mark(m.zonePrefix+"new-custom", newBtn)
	}
	head := formatSectionHeader(m.theme, "Tools & Integrations › "+activeProfile, max(maxW-20, 12))
	var lines []string
	lines = append(lines, joinLR(head, newBtn, maxW))
	lines = append(lines, m.theme.Muted.Render(tui.Truncate("Toggle built-in tools for "+activeProfile+", or create reusable custom tools shared across all profiles.", maxW)))

	pills := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		ZonePrefix:   m.zonePrefix,
		Names:        []string{"All", "Enabled", "Cloud", "Dev", "System", "Custom"},
		CompactNames: []string{"All", "On", "Cloud", "Dev", "Sys", "Cust"},
		TightNames:   []string{"All", "On", "Cld", "Dev", "Sys", "Cst"},
		Active:       int(m.category),
		Hints:        []string{"([/])"},
	}, maxW)
	lines = append(lines, pills)

	if m.errMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW))
	} else if m.infoMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW))
	}

	availH := max(height-countRenderedLines(lines)-1, 3)

	if maxW >= 74 && availH >= 6 {
		leftW := min(max((maxW*2)/5, 26), 38)
		rightW := max(maxW-leftW-1, 24)
		paneH := max(availH-2, 2)
		fl := m.list
		fl.SetSize(max(leftW-4, 16), paneH)
		leftBox := m.theme.Panel.Width(leftW).Render(clampBody(fl.View(), max(leftW-4, 16), paneH))
		rightContent := clampBody(m.renderInspector(cfg, activeProfile, max(rightW-4, 16), paneH), max(rightW-4, 16), paneH)
		rightBox := m.theme.Panel.Width(rightW).Render(rightContent)
		lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, leftBox, " ", rightBox))
	} else {
		listH := max(availH-4, 2)
		fl := m.list
		fl.SetSize(maxW, listH)
		lines = append(lines, fl.View())
		if m.showDetails {
			lines = append(lines, tui.RenderDivider(m.theme, maxW))
			lines = append(lines, m.renderInspector(cfg, activeProfile, maxW, max(availH-listH-1, 2)))
		}
	}

	lines = append(lines, tui.RenderKeyHints(m.theme, "j/k:move  Space:toggle  Enter/i:folders & env  /:search  [/]:category  c:+new custom  D:delete custom", maxW))
	return strings.Join(lines, "\n")
}

func (m toolsModel) renderInspector(cfg *config.Config, activeProfile string, w, h int) string {
	it, ok := m.list.SelectedItem()
	if !ok || cfg == nil {
		return m.theme.Muted.Render("(select a tool)")
	}
	res, err := capability.ResolveOne(it.ID, m.registry)
	if err != nil {
		return m.theme.StatusErr.Render("Resolution error: " + err.Error())
	}
	c := m.registry[it.ID]
	_, isCustom := cfg.Capabilities[it.ID]
	high := capability.IsHighAccess(c, isCustom)

	kindLabel := "Built-in"
	if isCustom {
		kindLabel = "Custom"
	}
	riskBadge := "[Safe]"
	if !m.theme.NoColor {
		riskBadge = m.theme.StatusOK.Render("[Safe]")
	}
	if high {
		if m.theme.NoColor {
			riskBadge = "[High Access]"
		} else {
			riskBadge = m.theme.StatusErr.Render("[High Access]")
		}
	}

	var lines []string
	lines = append(lines, joinLR(m.theme.Title.Render(tui.Truncate(it.ID+" ("+kindLabel+")", max(w-14, 10))), riskBadge, w))
	if c.Description != "" {
		lines = append(lines, tui.WrapText(c.Description, w)...)
	}

	users := capabilityUsers(cfg, it.ID)
	usedByVal := "none"
	if len(users) > 0 {
		usedByVal = strings.Join(users, ", ")
	}
	lines = append(lines, m.theme.Title.Render("Used by: ")+m.theme.Text.Render(tui.Truncate(usedByVal, max(w-10, 10))))

	toggleLbl := "[Enable on " + activeProfile + "]"
	if it.Selected {
		toggleLbl = "[Disable on " + activeProfile + "]"
	}
	detailsLbl := "[Show folders & env ▾]"
	if m.showDetails {
		detailsLbl = "[Hide folders & env ▴]"
	}
	if m.theme.NoColor {
		detailsLbl = "[Show folders & env v]"
		if m.showDetails {
			detailsLbl = "[Hide folders & env ^]"
		}
	}
	if zone.DefaultManager != nil {
		toggleLbl = zone.Mark(m.zonePrefix+"toggle-sel", m.theme.KeyBadge.Render(toggleLbl))
		detailsLbl = zone.Mark(m.zonePrefix+"toggle-details", m.theme.StatusInfo.Render(detailsLbl))
	}
	btnRow := toggleLbl + " " + detailsLbl
	if isCustom {
		delLbl := "[Delete]"
		if zone.DefaultManager != nil {
			delLbl = zone.Mark(m.zonePrefix+"delete-custom", m.theme.StatusErr.Render(delLbl))
		}
		btnRow += " " + delLbl
	}
	lines = append(lines, tui.Truncate(btnRow, w))

	if m.showDetails {
		lines = append(lines, tui.RenderDivider(m.theme, w))
		if high {
			lines = append(lines, m.theme.StatusWarn.Render(tui.Truncate("! Elevated host access granted when enabled.", w)))
		}
		lines = appendFieldWrapped(lines, m.theme, "Read-only folders: ", nonEmpty(strings.Join(tildeSlice(res.Readable, m.state.homeDir), ", "), "(none)"), w)
		lines = appendFieldWrapped(lines, m.theme, "Writable folders:  ", nonEmpty(strings.Join(tildeSlice(res.Writable, m.state.homeDir), ", "), "(none)"), w)
		if len(res.Deny) > 0 {
			lines = appendFieldWrapped(lines, m.theme, "Blocked folders:   ", strings.Join(tildeSlice(res.Deny, m.state.homeDir), ", "), w)
		}
		lines = appendFieldWrapped(lines, m.theme, "Allowed env vars:  ", nonEmpty(strings.Join(res.EnvAllow, ", "), "(none)"), w)
		if len(res.EnableGuard) > 0 {
			protLabels := make([]string, len(res.EnableGuard))
			for i, g := range res.EnableGuard {
				protLabels[i] = guardPlainLabel(g)
			}
			lines = appendFieldWrapped(lines, m.theme, "Protections:       ", strings.Join(protLabels, ", "), w)
		}
		if res.NetworkMode != "" {
			lines = appendFieldWrapped(lines, m.theme, "Network:           ", res.NetworkMode, w)
		}
	}
	if len(lines) > h {
		lines = lines[:h]
	}
	return strings.Join(lines, "\n")
}

func appendFieldWrapped(lines []string, theme tui.Theme, label, val string, wrapW int) []string {
	labelW := lipgloss.Width(label)
	wrapped := tui.WrapText(strings.TrimSpace(val), max(wrapW-labelW, 12))
	if len(wrapped) == 0 {
		return append(lines, theme.Title.Render(label))
	}
	for i, w := range wrapped {
		if i == 0 {
			lines = append(lines, theme.Title.Render(label)+theme.Text.Render(w))
		} else {
			lines = append(lines, "  "+theme.Text.Render(w))
		}
	}
	return lines
}

func capabilityUsers(cfg *config.Config, capName string) []string {
	if cfg == nil {
		return nil
	}
	var users []string
	for _, profName := range sortedMapKeys(cfg.Contexts) {
		if slices.Contains(cfg.Contexts[profName].Capabilities, capName) {
			users = append(users, profName)
		}
	}
	return users
}

func customCapReferrers(cfg *config.Config, capName string) []string {
	if cfg == nil {
		return nil
	}
	var refs []string
	for _, profName := range capabilityUsers(cfg, capName) {
		refs = append(refs, "profile "+profName)
	}
	for _, otherName := range sortedMapKeys(cfg.Capabilities) {
		if otherName == capName {
			continue
		}
		def := cfg.Capabilities[otherName]
		if def.Extends == capName || slices.Contains(def.Combines, capName) {
			refs = append(refs, "custom tool "+otherName)
		}
	}
	return refs
}

func tildeSlice(paths []string, home string) []string {
	if len(paths) == 0 || home == "" {
		return paths
	}
	out := make([]string, len(paths))
	for i, p := range paths {
		out[i] = homepath.Tilde(p, home)
	}
	return out
}
