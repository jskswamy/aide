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
	listScroll  scrollState
	inspScroll  scrollState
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
		if mw, isWheel := mm.(tea.MouseWheelMsg); isWheel && zone.DefaultManager != nil && zone.Get(m.zonePrefix+"insp-box").InBounds(mm) {
			inspBlocks := m.renderInspectorBlocks(m.state.draftConfig(), activeProfile, m.inspectorWidth())
			total, _, _, _ := measureBlocks(inspBlocks)
			visH := m.inspectorVisHeight()
			switch mw.Button {
			case tea.MouseWheelUp:
				m.inspScroll.scrollBy(-2, total, visH)
			case tea.MouseWheelDown:
				m.inspScroll.scrollBy(2, total, visH)
			default:
			}
			return m, nil
		}
		if !m.list.IsFiltering() {
			if idx, clicked := tui.ClickedSectionPill(m.zonePrefix, int(toolCatCount), mm); clicked {
				m.category = ToolCategory(idx)
				m.listScroll.reset()
				m.inspScroll.reset()
				m.SyncFromState(activeProfile)
				return m, nil
			}
			if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if zone.Get(m.zonePrefix + "new-custom").InBounds(mm) {
					return m, func() tea.Msg { return openNewToolModalMsg{} }
				}
				if zone.Get(m.zonePrefix + "toggle-details").InBounds(mm) {
					m.showDetails = !m.showDetails
					m.inspScroll.reset()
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
				if idx, hit := clickedListBlockIndex(m.zonePrefix+"item-", len(m.list.FilteredItems()), mm); hit {
					if idx == m.list.Cursor() {
						m.toggleSelected(activeProfile)
					} else {
						m.list.SetCursor(idx)
						m.inspScroll.reset()
						m.syncListScroll()
					}
					return m, nil
				}
			}
		}
		prevIdx := m.list.Cursor()
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.list, toggled, cmd = m.list.Update(mm)
		if toggled != nil {
			m.toggleSelected(activeProfile)
		}
		if m.list.Cursor() != prevIdx {
			m.inspScroll.reset()
		}
		m.syncListScroll()
		return m, cmd
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.list.IsFiltering() {
			var cmd tea.Cmd
			m.list, _, cmd = m.list.Update(msg)
			m.syncListScroll()
			return m, cmd
		}
		return m, nil
	}

	if !m.list.IsFiltering() {
		switch km.String() {
		case "[":
			m.category = (m.category - 1 + toolCatCount) % toolCatCount
			m.listScroll.reset()
			m.inspScroll.reset()
			m.SyncFromState(activeProfile)
			return m, nil
		case "]":
			m.category = (m.category + 1) % toolCatCount
			m.listScroll.reset()
			m.inspScroll.reset()
			m.SyncFromState(activeProfile)
			return m, nil
		case "c", "n", "+":
			return m, func() tea.Msg { return openNewToolModalMsg{} }
		case " ", "space":
			m.toggleSelected(activeProfile)
			return m, nil
		case "enter", "i":
			m.showDetails = !m.showDetails
			m.inspScroll.reset()
			return m, nil
		case "D", "x":
			m.deleteSelectedCustom(activeProfile)
			return m, nil
		case "J":
			inspBlocks := m.renderInspectorBlocks(m.state.draftConfig(), activeProfile, m.inspectorWidth())
			total, _, _, _ := measureBlocks(inspBlocks)
			m.inspScroll.scrollBy(2, total, m.inspectorVisHeight())
			return m, nil
		case "K":
			inspBlocks := m.renderInspectorBlocks(m.state.draftConfig(), activeProfile, m.inspectorWidth())
			total, _, _, _ := measureBlocks(inspBlocks)
			m.inspScroll.scrollBy(-2, total, m.inspectorVisHeight())
			return m, nil
		case "pgup", "ctrl+u":
			inspBlocks := m.renderInspectorBlocks(m.state.draftConfig(), activeProfile, m.inspectorWidth())
			total, _, _, _ := measureBlocks(inspBlocks)
			visH := m.inspectorVisHeight()
			if total > visH {
				m.inspScroll.scrollBy(-max(visH/2, 2), total, visH)
				return m, nil
			}
		case "pgdown", "ctrl+d":
			inspBlocks := m.renderInspectorBlocks(m.state.draftConfig(), activeProfile, m.inspectorWidth())
			total, _, _, _ := measureBlocks(inspBlocks)
			visH := m.inspectorVisHeight()
			if total > visH {
				m.inspScroll.scrollBy(max(visH/2, 2), total, visH)
				return m, nil
			}
		}
	}

	prevIdx := m.list.Cursor()
	var cmd tea.Cmd
	m.list, _, cmd = m.list.Update(km)
	if m.list.Cursor() != prevIdx {
		m.errMsg = ""
		m.inspScroll.reset()
	}
	m.syncListScroll()
	return m, cmd
}

const toolsHints = "j/k:move  Space:toggle  Enter/i:folders & env  /:search  [/]:category  c:+new custom  D:delete custom  PgUp/PgDn:scroll details"

func (m toolsModel) inspectorWidth() int {
	maxW := max(m.width, 16)
	if maxW >= 82 {
		leftW := min(max((maxW*2)/5, 30), 38)
		rightW := max(maxW-leftW-1, 24)
		return max(rightW-4, 16)
	}
	return maxW
}

func (m toolsModel) inspectorVisHeight() int {
	availH := max(m.height-7, 4)
	if m.width >= 82 {
		return max(availH-2, 3)
	}
	listH := min(max(availH/2, 4), 8)
	if m.showDetails && availH < 18 {
		listH = min(4, max(availH/3, 3))
	}
	return max(availH-listH-1, 3)
}

func (m *toolsModel) syncListScroll() {
	maxW := max(m.width, 16)
	listW := maxW
	var visH int
	if maxW >= 82 && m.height >= 12 {
		leftW := min(max((maxW*2)/5, 30), 38)
		listW = max(leftW-4, 16)
		visH = max(m.height-9, 2)
	} else {
		availH := max(m.height-7, 4)
		visH = min(max(availH/2, 4), 8)
	}
	blocks := renderWrappedListBlocks(m.list, m.theme, m.zonePrefix, listW, false)
	m.listScroll.syncCursor(blocks, visH)
}

func (m toolsModel) View(width, height int, activeProfile string) string {
	maxW := max(width, 16)
	maxH := max(height, 4)
	cfg := m.state.draftConfig()

	var top []bodyBlock
	top = append(top, bodyBlock{lines: renderHeadingBar(m.theme, "Tools & Integrations › "+activeProfile, maxW)})

	newBtn := m.theme.KeyBadge.Render("[+ New Custom (c)]")
	sub := "Toggle built-in tools for " + activeProfile + ", or create reusable custom tools shared across all profiles."
	if lipgloss.Width(sub)+2+lipgloss.Width(newBtn) <= maxW {
		if zone.DefaultManager != nil {
			newBtn = zone.Mark(m.zonePrefix+"new-custom", newBtn)
		}
		top = append(top, bodyBlock{lines: []string{joinLR(m.theme.Muted.Render(sub), newBtn, maxW)}})
	} else {
		for _, wl := range wrapPathOrText(sub, maxW, maxW) {
			top = append(top, bodyBlock{lines: []string{m.theme.Muted.Render(wl)}})
		}
		top = append(top, bodyBlock{lines: []string{tui.Truncate(newBtn, maxW)}, zoneID: m.zonePrefix + "new-custom"})
	}

	pills := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		ZonePrefix:   m.zonePrefix,
		Names:        []string{"All", "Enabled", "Cloud", "Dev", "System", "Custom"},
		CompactNames: []string{"All", "On", "Cloud", "Dev", "Sys", "Cust"},
		TightNames:   []string{"All", "On", "Cld", "Dev", "Sys", "Cst"},
		Active:       int(m.category),
		Hints:        []string{"([/])"},
	}, maxW)
	top = append(top, bodyBlock{lines: []string{pills}})

	if m.errMsg != "" {
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	} else if m.infoMsg != "" {
		b := tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	}

	footerLines := renderKeyHintsWrapped(m.theme, toolsHints, maxW)
	topH := 0
	for _, tb := range top {
		topH += len(tb.lines)
	}
	availH := maxH - topH - len(footerLines)

	// Side-by-side mode on wide canvases.
	if maxW >= 82 && availH >= 8 {
		leftW := min(max((maxW*2)/5, 30), 38)
		rightW := max(maxW-leftW-1, 24)
		paneH := max(availH-2, 2)
		leftInner := max(leftW-4, 16)
		rightInner := max(rightW-4, 16)

		listBlocks := renderWrappedListBlocks(m.list, m.theme, m.zonePrefix, leftInner, false)
		lTotal, lSelStart, lSelEnd, lHasSel := measureBlocks(listBlocks)
		lOff := min(max(m.listScroll.offset, 0), max(lTotal-paneH, 0))
		if !m.listScroll.manualScroll && lHasSel {
			lOff = ensureRangeOffset(lOff, lSelStart, lSelEnd, lTotal, paneH)
		}
		leftVisH := paneH
		lBadge := formatScrollBadge(m.theme, lOff, paneH, lTotal)
		if lBadge != "" && paneH >= 3 {
			leftVisH = paneH - 1
			lOff = ensureRangeOffset(lOff, lSelStart, lSelEnd, lTotal, leftVisH)
		}
		leftLines := sliceAndMarkBlocks(listBlocks, lOff, leftVisH)
		if lBadge != "" && paneH >= 3 {
			leftLines = append(leftLines, m.theme.Muted.Render(formatScrollBadge(m.theme, lOff, leftVisH, lTotal)))
		}
		leftBox := m.theme.Panel.Width(leftW).Render(strings.Join(leftLines, "\n"))

		inspBlocks := m.renderInspectorBlocks(cfg, activeProfile, rightInner)
		rTotal, _, _, _ := measureBlocks(inspBlocks)
		rVisH := paneH
		rBadge := formatScrollBadge(m.theme, m.inspScroll.offset, paneH, rTotal)
		if rBadge != "" && paneH >= 3 {
			rVisH = paneH - 1
		}
		rOff := min(max(m.inspScroll.offset, 0), max(rTotal-rVisH, 0))
		rightLines := sliceAndMarkBlocks(inspBlocks, rOff, rVisH)
		if rBadge != "" && paneH >= 3 {
			rightLines = append(rightLines, m.theme.Muted.Render(formatScrollBadge(m.theme, rOff, rVisH, rTotal)))
		}
		rightBox := m.theme.Panel.Width(rightW).Render(strings.Join(rightLines, "\n"))
		if zone.DefaultManager != nil {
			rightBox = zone.Mark(m.zonePrefix+"insp-box", rightBox)
		}

		var out []string
		for _, tb := range top {
			out = append(out, markVisibleBlock(tb.zoneID, tb.lines)...)
		}
		out = append(out, strings.Split(lipgloss.JoinHorizontal(lipgloss.Top, leftBox, " ", rightBox), "\n")...)
		out = append(out, footerLines...)
		if len(out) > maxH {
			out = out[:maxH]
		}
		return strings.Join(out, "\n")
	}

	// Stacked mode (narrow terminals or sidebar open on medium screens):
	// ALWAYS render the selected tool's wrapped inspector card below the list!
	inspBlocks := m.renderInspectorBlocks(cfg, activeProfile, maxW)
	selTitle := "Selected Tool Details"
	if it, ok := m.list.SelectedItem(); ok {
		selTitle = "Selected Tool: " + it.ID
	}

	if availH >= 10 {
		listH := min(max(availH/2, 4), 8)
		if m.showDetails && availH < 18 {
			listH = min(4, max(availH/3, 3))
		}
		listBlocks := renderWrappedListBlocks(m.list, m.theme, m.zonePrefix, maxW, false)
		lTotal, lSelStart, lSelEnd, lHasSel := measureBlocks(listBlocks)
		lOff := min(max(m.listScroll.offset, 0), max(lTotal-listH, 0))
		if !m.listScroll.manualScroll && lHasSel {
			lOff = ensureRangeOffset(lOff, lSelStart, lSelEnd, lTotal, listH)
		}

		subHdr := renderSubheadingBar(m.theme, selTitle, maxW)
		inspBudget := max(availH-listH-len(subHdr), 2)
		iTotal, _, _, _ := measureBlocks(inspBlocks)
		iOff := min(max(m.inspScroll.offset, 0), max(iTotal-inspBudget, 0))
		inspLines := sliceAndMarkBlocks(inspBlocks, iOff, inspBudget)
		inspRendered := strings.Join(inspLines, "\n")
		if zone.DefaultManager != nil && len(inspLines) > 0 {
			inspRendered = zone.Mark(m.zonePrefix+"insp-box", inspRendered)
			inspLines = strings.Split(inspRendered, "\n")
		}

		var out []string
		for _, tb := range top {
			out = append(out, markVisibleBlock(tb.zoneID, tb.lines)...)
		}
		out = append(out, sliceAndMarkBlocks(listBlocks, lOff, listH)...)
		out = append(out, subHdr...)
		out = append(out, inspLines...)
		finalFooter := attachScrollBadge(m.theme, footerLines, iOff, inspBudget, iTotal, maxW)
		if len(out)+len(finalFooter) > maxH && len(finalFooter) > len(footerLines) {
			finalFooter = footerLines
		}
		out = append(out, finalFooter...)
		if len(out) > maxH {
			out = out[:maxH]
		}
		return strings.Join(out, "\n")
	}

	// Ultra-compact fallback (e.g. 40x12 / 18x8 test viewports): unified scrollable frame.
	var body []bodyBlock
	body = append(body, renderWrappedListBlocks(m.list, m.theme, m.zonePrefix, maxW, false)...)
	body = append(body, bodyBlock{lines: renderSubheadingBar(m.theme, selTitle, maxW)})
	body = append(body, inspBlocks...)
	return renderScrollableFrame(top, body, toolsHints, m.listScroll, maxW, maxH, m.theme)
}

func (m toolsModel) renderInspectorBlocks(cfg *config.Config, activeProfile string, w int) []bodyBlock {
	it, ok := m.list.SelectedItem()
	if !ok || cfg == nil {
		return []bodyBlock{{lines: []string{m.theme.Muted.Render("(select a tool)")}}}
	}
	res, err := capability.ResolveOne(it.ID, m.registry)
	if err != nil {
		var errLines []string
		for _, wl := range wrapPathOrText("Resolution error: "+err.Error(), w, w) {
			errLines = append(errLines, m.theme.StatusErr.Render(wl))
		}
		return []bodyBlock{{lines: errLines}}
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

	var blocks []bodyBlock
	titlePlain := it.ID + " (" + kindLabel + ")"
	if lipgloss.Width(titlePlain)+2+lipgloss.Width(riskBadge) <= w {
		blocks = append(blocks, bodyBlock{lines: []string{joinLR(m.theme.Title.Render(titlePlain), riskBadge, w)}})
	} else {
		for _, wl := range wrapPathOrText(titlePlain, w, w) {
			blocks = append(blocks, bodyBlock{lines: []string{m.theme.Title.Render(wl)}})
		}
		blocks = append(blocks, bodyBlock{lines: []string{tui.Truncate(riskBadge, w)}})
	}

	if c.Description != "" {
		var descLines []string
		for _, dl := range wrapPathOrText(c.Description, w, w) {
			descLines = append(descLines, m.theme.Text.Render(dl))
		}
		blocks = append(blocks, bodyBlock{lines: descLines})
	}

	users := capabilityUsers(cfg, it.ID)
	usedByVal := "none"
	if len(users) > 0 {
		usedByVal = strings.Join(users, ", ")
	}
	blocks = append(blocks, bodyBlock{lines: appendFieldWrapped(nil, m.theme, "Used by: ", usedByVal, w)})

	toggleText := "[Enable on " + activeProfile + "]"
	if it.Selected {
		toggleText = "[Disable on " + activeProfile + "]"
	}
	detailsText := "[Show folders & env ▾]"
	if m.showDetails {
		detailsText = "[Hide folders & env ▴]"
	}
	if m.theme.NoColor {
		detailsText = "[Show folders & env v]"
		if m.showDetails {
			detailsText = "[Hide folders & env ^]"
		}
	}
	toggleLbl := m.theme.KeyBadge.Render(toggleText)
	detailsLbl := m.theme.StatusInfo.Render(detailsText)
	if m.theme.NoColor {
		toggleLbl = toggleText
		detailsLbl = detailsText
	}
	if zone.DefaultManager != nil {
		toggleLbl = zone.Mark(m.zonePrefix+"toggle-sel", toggleLbl)
		detailsLbl = zone.Mark(m.zonePrefix+"toggle-details", detailsLbl)
	}
	btns := []string{toggleLbl, detailsLbl}
	if isCustom {
		delText := "[Delete]"
		delLbl := m.theme.StatusErr.Render(delText)
		if m.theme.NoColor {
			delLbl = delText
		}
		if zone.DefaultManager != nil {
			delLbl = zone.Mark(m.zonePrefix+"delete-custom", delLbl)
		}
		btns = append(btns, delLbl)
	}
	for _, bl := range wrapButtons(btns, " ", w) {
		blocks = append(blocks, bodyBlock{lines: []string{bl}})
	}

	if m.showDetails {
		blocks = append(blocks, bodyBlock{lines: renderSubheadingBar(m.theme, "Folders, Env & Protections", w)})
		if high {
			var warnLines []string
			for _, wl := range wrapPathOrText("! Elevated host access granted when enabled.", w, w) {
				warnLines = append(warnLines, m.theme.StatusWarn.Render(wl))
			}
			blocks = append(blocks, bodyBlock{lines: warnLines})
		}
		var detLines []string
		detLines = appendFieldWrapped(detLines, m.theme, "Read-only folders: ", nonEmpty(strings.Join(tildeSlice(res.Readable, m.state.homeDir), ", "), "(none)"), w)
		detLines = appendFieldWrapped(detLines, m.theme, "Writable folders:  ", nonEmpty(strings.Join(tildeSlice(res.Writable, m.state.homeDir), ", "), "(none)"), w)
		if len(res.Deny) > 0 {
			detLines = appendFieldWrapped(detLines, m.theme, "Blocked folders:   ", strings.Join(tildeSlice(res.Deny, m.state.homeDir), ", "), w)
		}
		detLines = appendFieldWrapped(detLines, m.theme, "Allowed env vars:  ", nonEmpty(strings.Join(res.EnvAllow, ", "), "(none)"), w)
		if len(res.EnableGuard) > 0 {
			protLabels := make([]string, len(res.EnableGuard))
			for i, g := range res.EnableGuard {
				protLabels[i] = guardPlainLabel(g)
			}
			detLines = appendFieldWrapped(detLines, m.theme, "Protections:       ", strings.Join(protLabels, ", "), w)
		}
		if res.NetworkMode != "" {
			detLines = appendFieldWrapped(detLines, m.theme, "Network:           ", res.NetworkMode, w)
		}
		blocks = append(blocks, bodyBlock{lines: detLines})
	}
	return blocks
}

func appendFieldWrapped(lines []string, theme tui.Theme, label, val string, wrapW int) []string {
	labelW := lipgloss.Width(label)
	valText := strings.TrimSpace(val)
	if wrapW < labelW+14 {
		lines = append(lines, theme.Title.Render(tui.Truncate(strings.TrimSpace(label), wrapW)))
		indent := "  "
		for _, wl := range wrapPathOrText(valText, max(wrapW-2, 4), max(wrapW-2, 4)) {
			lines = append(lines, indent+theme.Text.Render(wl))
		}
		return lines
	}
	firstW := max(wrapW-labelW, 8)
	contIndent := "    "
	contW := max(wrapW-lipgloss.Width(contIndent), 8)
	wrapped := wrapPathOrText(valText, firstW, contW)
	if len(wrapped) == 0 {
		return append(lines, theme.Title.Render(label))
	}
	for i, w := range wrapped {
		if i == 0 {
			lines = append(lines, theme.Title.Render(label)+theme.Text.Render(w))
		} else {
			lines = append(lines, contIndent+theme.Text.Render(w))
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
