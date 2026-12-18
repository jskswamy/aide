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
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

type toolsModel struct {
	state           *dashboardState
	theme           tui.Theme
	category        ToolCategory
	showDetails     bool
	hideSideDetails bool
	list            tui.FilterList
	listScroll      scrollState
	inspScroll      scrollState
	lastProfile     string
	registry        map[string]capability.Capability
	editor          toolEditorModel
	errMsg          string
	infoMsg         string
	zonePrefix      string
	width           int
	height          int
}

func newToolsModel(state *dashboardState, theme tui.Theme) toolsModel {
	fl := tui.NewFilterList(theme, nil)
	fl.HideDescription = true
	fl.EmptyText = "(no matching tools & integrations)"
	return toolsModel{
		state:      state,
		theme:      theme,
		list:       fl,
		editor:     newToolEditorModel(state, theme),
		zonePrefix: "tools-",
		width:      76,
		height:     18,
	}
}

func (m *toolsModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	m.list.SetSize(m.width, max(m.height-8, 3))
	m.editor.SetSize(m.width, m.height)
}

func (m *toolsModel) setHideCursor(hide bool) {
	m.list.HideCursor = hide
	m.editor.setHideCursor(hide)
}

func (m toolsModel) ConsumesHorizontal() bool {
	return m.editor.ConsumesHorizontal()
}

func (m toolsModel) IsCapturingInput() bool {
	if m.editor.active {
		return m.editor.IsCapturingInput()
	}
	return m.list.IsFiltering()
}

func (m *toolsModel) HandleEsc() bool {
	if m.editor.active {
		if m.editor.HandleEsc() {
			if !m.editor.active {
				lastTool := m.editor.toolName
				m.SyncFromState(m.lastProfile)
				if lastTool != "" {
					m.SelectTool(lastTool)
				}
			}
			return true
		}
		return false
	}
	if m.list.IsFiltering() || m.list.FilterValue() != "" {
		m.list.ClearFilter()
		m.updateEmptyText()
		return true
	}
	return false
}

func (m toolsModel) categoryLabel() string {
	switch m.category {
	case ToolCatEnabled:
		return "Enabled"
	case ToolCatCloud:
		return "Cloud"
	case ToolCatDev:
		return "Dev"
	case ToolCatSystem:
		return "System"
	case ToolCatCustom:
		return "Custom"
	case ToolCatAll, toolCatCount:
		return "All"
	default:
		return "All"
	}
}

func (m *toolsModel) updateEmptyText() {
	q := strings.ToLower(strings.TrimSpace(m.list.FilterValue()))
	if q == "" || m.category == ToolCatAll {
		m.list.EmptyText = "(no matching tools & integrations)"
		return
	}
	allMatches := 0
	for name, c := range m.registry {
		if c.IsRetired() {
			continue
		}
		if strings.Contains(strings.ToLower(name), q) || strings.Contains(strings.ToLower(c.Description), q) {
			allMatches++
		}
	}
	if allMatches > 0 {
		m.list.EmptyText = fmt.Sprintf("(no matching tools in %s — %d match(es) in All; press [ or ] to switch)", m.categoryLabel(), allMatches)
		return
	}
	m.list.EmptyText = "(no matching tools & integrations)"
}

func (m toolsModel) effectiveShowDetails(autoExpand bool) bool {
	if autoExpand {
		return !m.hideSideDetails
	}
	return m.showDetails
}

func classifyToolCategory(name string, isCustom bool) string {
	if isCustom {
		return "Custom"
	}
	switch name {
	case "aws", "gcp", "azure", "digitalocean", "oci", "k8s", "helm", "terraform", "vault":
		return "Cloud"
	case "docker", "ssh", "gpg", "clipboard", "gpu", "local-services", "network", "rex", "herdr", "tmux", "wezterm", "zellij", "kitty", "terminal-browser", "rtk", "skillshare":
		return "System"
	default:
		return "Dev"
	}
}

func (m *toolsModel) SelectTool(name string) {
	if m.category != ToolCatAll {
		m.category = ToolCatAll
		if m.lastProfile != "" {
			m.SyncFromState(m.lastProfile)
		}
	}
	_ = m.list.SelectByID(name)
}

func (m *toolsModel) SyncFromState(activeProfile string) {
	if m.lastProfile != "" && activeProfile != m.lastProfile {
		m.errMsg = ""
		m.infoMsg = ""
		m.listScroll.reset()
		m.inspScroll.reset()
	}
	m.lastProfile = activeProfile
	cfg := m.state.draftConfig()
	if cfg == nil {
		m.registry = capability.Builtins()
		m.list.SetItems(nil)
		return
	}
	builtins := capability.Builtins()
	m.registry = capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
	var enabledCaps []string
	if ctx, ok := cfg.Contexts[activeProfile]; ok {
		enabledCaps = ctx.Capabilities
	}

	nameSet := make(map[string]bool, len(m.registry)+len(enabledCaps))
	for k := range m.registry {
		nameSet[k] = true
	}
	for _, k := range enabledCaps {
		if strings.TrimSpace(k) != "" {
			nameSet[k] = true
		}
	}
	names := slices.Sorted(maps.Keys(nameSet))
	var items []tui.ListItem
	for _, name := range names {
		c, inRegistry := m.registry[name]
		_, isBuiltin := builtins[name]
		_, hasUserDef := cfg.Capabilities[name]
		isPureCustom := hasUserDef && !isBuiltin
		isCustomizedBuiltin := hasUserDef && isBuiltin
		enabled := slices.Contains(enabledCaps, name)
		if !inRegistry {
			if m.category != ToolCatAll && m.category != ToolCatEnabled {
				continue
			}
			items = append(items, tui.ListItem{
				ID:          name,
				Title:       name,
				Description: "Unknown capability referenced by profile — press Space to remove",
				Badge:       "Unknown · Missing",
				Checkable:   true,
				Selected:    enabled,
			})
			continue
		}
		if c.IsRetired() && !enabled && !hasUserDef {
			continue
		}
		cat := classifyToolCategory(name, isPureCustom)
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
			if !hasUserDef {
				continue
			}
		case ToolCatAll, toolCatCount:
		}

		badge := cat
		if isCustomizedBuiltin {
			badge = cat + " · Customized"
		}
		if capability.IsHighAccess(c, hasUserDef) {
			badge = "High Access · " + badge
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
	m.updateEmptyText()
	m.editor.SyncFromState(activeProfile)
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

func (m *toolsModel) OpenNewCustomEditor(activeProfile string) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	m.errMsg = ""
	m.infoMsg = ""
	m.editor.OpenNewCustom(activeProfile)
}

func (m *toolsModel) openEditToolEditor(activeProfile string) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	it, ok := m.list.SelectedItem()
	if !ok {
		return
	}
	isBuiltin := capability.IsBuiltin(it.ID)
	m.errMsg = ""
	m.infoMsg = ""
	m.editor.OpenEdit(it.ID, isBuiltin, activeProfile)
}

func (m *toolsModel) resetSelectedBuiltinOverrides(activeProfile string) {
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
	isBuiltin := capability.IsBuiltin(it.ID)
	_, hasUserDef := cfg.Capabilities[it.ID]
	if !isBuiltin || !hasUserDef {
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
	m.infoMsg = fmt.Sprintf("Reset custom overrides on built-in tool %q", it.ID)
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
	isBuiltin := capability.IsBuiltin(it.ID)
	_, hasUserDef := cfg.Capabilities[it.ID]
	if isBuiltin {
		if hasUserDef {
			m.errMsg = fmt.Sprintf("%q is a built-in tool and cannot be deleted (press R to reset custom overrides)", it.ID)
		} else {
			m.errMsg = fmt.Sprintf("%q is a built-in tool and cannot be deleted", it.ID)
		}
		return
	}
	if !hasUserDef {
		m.errMsg = fmt.Sprintf("%q is not a defined custom tool (press Space to remove from %s)", it.ID, activeProfile)
		return
	}
	if childRefs := customCapChildReferrers(cfg, it.ID); len(childRefs) > 0 {
		m.errMsg = fmt.Sprintf("cannot delete custom tool %q: used by %s", it.ID, strings.Join(childRefs, ", "))
		return
	}
	if users := capabilityUsers(cfg, it.ID); len(users) > 0 {
		m.errMsg = ""
		m.state.requestModal(openDeleteToolConfirmMsg{
			toolName: it.ID,
			profiles: users,
		})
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

func (m *toolsModel) toggleDetailsForCurrentLayout(activeProfile string) {
	d := m.computePaneDims(activeProfile, m.width, m.height)
	if d.autoExpand {
		m.hideSideDetails = !m.hideSideDetails
	} else {
		m.showDetails = !m.showDetails
	}
	m.inspScroll.reset()
}

func (m toolsModel) Update(msg tea.Msg, activeProfile string) (toolsModel, tea.Cmd) {
	if m.editor.active {
		var closed bool
		var deletedName string
		var cmd tea.Cmd
		m.editor, closed, deletedName, cmd = m.editor.Update(msg, activeProfile)
		if closed {
			lastTool := m.editor.toolName
			m.SyncFromState(activeProfile)
			if deletedName != "" {
				m.infoMsg = fmt.Sprintf("Deleted custom tool %q", deletedName)
			} else if lastTool != "" {
				m.SelectTool(lastTool)
			}
		}
		return m, cmd
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		if mw, isWheel := mm.(tea.MouseWheelMsg); isWheel && zone.DefaultManager != nil && zone.Get(m.zonePrefix+"insp-box").InBounds(mm) {
			d := m.computePaneDims(activeProfile, m.width, m.height)
			inspBlocks := m.renderInspectorBlocks(m.state.draftConfig(), activeProfile, d.rightW, d.autoExpand)
			total, _, _, _ := measureBlocks(inspBlocks)
			visH := d.inspVisH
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
					m.OpenNewCustomEditor(activeProfile)
					return m, nil
				}
				if zone.Get(m.zonePrefix + "ask-agent").InBounds(mm) {
					if m.state.isReadOnly() {
						m.errMsg = m.state.stage.ReadOnlyReason()
						return m, nil
					}
					m.errMsg = ""
					m.infoMsg = ""
					m.state.requestModal(openPermChatMsg{})
					return m, nil
				}
				if zone.Get(m.zonePrefix + "edit-tool").InBounds(mm) {
					m.openEditToolEditor(activeProfile)
					return m, nil
				}
				if zone.Get(m.zonePrefix + "reset-tool").InBounds(mm) {
					m.resetSelectedBuiltinOverrides(activeProfile)
					return m, nil
				}
				if zone.Get(m.zonePrefix + "toggle-details").InBounds(mm) {
					m.toggleDetailsForCurrentLayout(activeProfile)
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
				if idx, hit := clickedListBlockIndex(m.zonePrefix, len(m.list.FilteredItems()), mm); hit {
					if idx == m.list.Cursor() {
						m.toggleSelected(activeProfile)
					} else {
						m.list.SetCursor(idx)
						m.inspScroll.reset()
						m.syncListScroll(activeProfile)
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
		m.syncListScroll(activeProfile)
		return m, cmd
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.list.IsFiltering() {
			var cmd tea.Cmd
			m.list, _, cmd = m.list.Update(msg)
			m.updateEmptyText()
			m.syncListScroll(activeProfile)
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
			m.OpenNewCustomEditor(activeProfile)
			return m, nil
		case "e":
			m.openEditToolEditor(activeProfile)
			return m, nil
		case "R":
			m.resetSelectedBuiltinOverrides(activeProfile)
			return m, nil
		case " ", "space":
			m.toggleSelected(activeProfile)
			return m, nil
		case "enter", "i":
			m.toggleDetailsForCurrentLayout(activeProfile)
			return m, nil
		case "?":
			if m.state.isReadOnly() {
				m.errMsg = m.state.stage.ReadOnlyReason()
				return m, nil
			}
			m.errMsg = ""
			m.infoMsg = ""
			m.state.requestModal(openPermChatMsg{})
			return m, nil
		case "D":
			m.deleteSelectedCustom(activeProfile)
			return m, nil
		case "J":
			d := m.computePaneDims(activeProfile, m.width, m.height)
			inspBlocks := m.renderInspectorBlocks(m.state.draftConfig(), activeProfile, d.rightW, d.autoExpand)
			total, _, _, _ := measureBlocks(inspBlocks)
			m.inspScroll.scrollBy(2, total, d.inspVisH)
			return m, nil
		case "K":
			d := m.computePaneDims(activeProfile, m.width, m.height)
			inspBlocks := m.renderInspectorBlocks(m.state.draftConfig(), activeProfile, d.rightW, d.autoExpand)
			total, _, _, _ := measureBlocks(inspBlocks)
			m.inspScroll.scrollBy(-2, total, d.inspVisH)
			return m, nil
		case "pgup", "ctrl+u":
			d := m.computePaneDims(activeProfile, m.width, m.height)
			inspBlocks := m.renderInspectorBlocks(m.state.draftConfig(), activeProfile, d.rightW, d.autoExpand)
			total, _, _, _ := measureBlocks(inspBlocks)
			visH := d.inspVisH
			if total > visH {
				m.inspScroll.scrollBy(-max(visH/2, 2), total, visH)
				return m, nil
			}
		case "pgdown", "ctrl+d":
			d := m.computePaneDims(activeProfile, m.width, m.height)
			inspBlocks := m.renderInspectorBlocks(m.state.draftConfig(), activeProfile, d.rightW, d.autoExpand)
			total, _, _, _ := measureBlocks(inspBlocks)
			visH := d.inspVisH
			if total > visH {
				m.inspScroll.scrollBy(max(visH/2, 2), total, visH)
				return m, nil
			}
		}
	}

	prevIdx := m.list.Cursor()
	prevFilter := m.list.FilterValue()
	var cmd tea.Cmd
	m.list, _, cmd = m.list.Update(km)
	if m.list.FilterValue() != prevFilter {
		m.updateEmptyText()
	}
	if m.list.Cursor() != prevIdx {
		m.errMsg = ""
		m.inspScroll.reset()
	}
	m.syncListScroll(activeProfile)
	return m, cmd
}

const toolsHints = "j/k:move  Space:toggle  ?:ask agent  e:edit  Enter/i:folders & env  /:search  [/]:category  c:+new custom  D:delete custom"

type toolsPaneDims struct {
	top         []bodyBlock
	footerLines []string
	availH      int
	sideBySide  bool
	autoExpand  bool
	leftW       int
	rightW      int
	listVisH    int
	inspVisH    int
	selTitle    string
}

func (m toolsModel) topHeaderBlocks(activeProfile string, maxW, maxH int) []bodyBlock {
	var top []bodyBlock
	top = append(top, bodyBlock{lines: renderHeadingBar(m.theme, "Tools & Integrations › "+activeProfile, maxW)})

	sub := "Toggle built-in tools for " + activeProfile + ", or create & customize tools shared across profiles."
	for _, wl := range wrapPathOrText(sub, maxW, maxW) {
		top = append(top, bodyBlock{lines: []string{m.theme.Muted.Render(wl)}})
	}

	askBtn := m.theme.KeyBadge.Render("[?: Ask Agent]")
	newBtn := m.theme.KeyBadge.Render("[+ New Custom (c)]")
	if m.theme.NoColor {
		askBtn = "[?: Ask Agent]"
		newBtn = "[+ New Custom (c)]"
	}
	if zone.DefaultManager != nil {
		askBtn = zone.Mark(m.zonePrefix+"ask-agent", askBtn)
		newBtn = zone.Mark(m.zonePrefix+"new-custom", newBtn)
	}
	actionsBtn := askBtn + " " + newBtn
	btnW := lipgloss.Width(actionsBtn)

	pills := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		ZonePrefix:   m.zonePrefix,
		Names:        []string{"All", "Enabled", "Cloud", "Dev", "System", "Custom"},
		CompactNames: []string{"All", "On", "Cloud", "Dev", "Sys", "Cust"},
		TightNames:   []string{"All", "On", "Cld", "Dev", "Sys", "Cst"},
		Active:       int(m.category),
		Hints:        []string{"([/])"},
	}, max(maxW-btnW-2, 24))
	if lipgloss.Width(pills)+2+btnW <= maxW {
		top = append(top, bodyBlock{lines: []string{joinLR(pills, actionsBtn, maxW)}})
	} else {
		fullPills := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
			ZonePrefix:   m.zonePrefix,
			Names:        []string{"All", "Enabled", "Cloud", "Dev", "System", "Custom"},
			CompactNames: []string{"All", "On", "Cloud", "Dev", "Sys", "Cust"},
			TightNames:   []string{"All", "On", "Cld", "Dev", "Sys", "Cst"},
			Active:       int(m.category),
			Hints:        []string{"([/])"},
		}, maxW)
		top = append(top, bodyBlock{lines: []string{fullPills}})
		top = append(top, bodyBlock{lines: []string{tui.Truncate(actionsBtn, maxW)}})
	}

	if m.errMsg != "" {
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	} else if m.infoMsg != "" {
		b := tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	}
	if maxH >= 26 {
		top = append(top, bodyBlock{lines: []string{""}})
	}
	return top
}

func (m toolsModel) computePaneDims(activeProfile string, width, height int) toolsPaneDims {
	maxW := max(width, 16)
	maxH := max(height, 4)
	top := m.topHeaderBlocks(activeProfile, maxW, maxH)
	footerLines := renderKeyHintsWrapped(m.theme, toolsHints, maxW)
	topH := 0
	for _, tb := range top {
		topH += len(tb.lines)
	}
	availH := maxH - topH - len(footerLines)

	selTitle := "Selected Tool Details"
	if it, ok := m.list.SelectedItem(); ok {
		selTitle = "Selected Tool: " + it.ID
	}

	d := toolsPaneDims{
		top:         top,
		footerLines: footerLines,
		availH:      availH,
		selTitle:    selTitle,
	}
	if maxW >= 82 && availH >= 8 {
		d.sideBySide = true
		d.autoExpand = maxW >= 96
		d.leftW = min(max((maxW*2)/5, 42), 58)
		d.rightW = max(maxW-d.leftW-3, 16)
		paneH := max(availH, 2)
		d.listVisH = max(paneH-1, 1)
		d.inspVisH = max(paneH-1, 1)
		return d
	}

	d.leftW = maxW
	d.rightW = maxW
	if availH >= 10 {
		listH := min(max(availH/2, 4), 8)
		if m.showDetails && availH < 18 {
			listH = min(4, max(availH/3, 3))
		}
		subHdrLen := len(renderSubheadingBar(m.theme, selTitle, maxW))
		d.listVisH = listH
		d.inspVisH = max(availH-listH-subHdrLen, 2)
		return d
	}
	d.listVisH = max(availH, 2)
	d.inspVisH = max(availH, 2)
	return d
}

func (m *toolsModel) syncListScroll(activeProfile string) {
	d := m.computePaneDims(activeProfile, m.width, m.height)
	blocks := renderWrappedListBlocks(m.list, m.theme, m.zonePrefix, d.leftW, false)
	m.listScroll.syncCursor(blocks, d.listVisH)
}

func (m toolsModel) View(width, height int, activeProfile string) string {
	if m.editor.active {
		return m.editor.View(width, height, activeProfile)
	}
	maxW := max(width, 16)
	maxH := max(height, 4)
	cfg := m.state.draftConfig()
	d := m.computePaneDims(activeProfile, maxW, maxH)

	// Side-by-side mode on wide canvases using a clean single vertical divider.
	if d.sideBySide {
		paneH := max(d.availH, 2)

		listBlocks := renderWrappedListBlocks(m.list, m.theme, m.zonePrefix, d.leftW, false)
		lTotal, lSelStart, lSelEnd, lHasSel := measureBlocks(listBlocks)
		lHdr := tui.RenderSubheadingWithRight(m.theme, "Tools", "", d.leftW)
		leftVisH := max(paneH-len(lHdr), 1)
		lOff := min(max(m.listScroll.offset, 0), max(lTotal-leftVisH, 0))
		if !m.listScroll.manualScroll && lHasSel {
			lOff = ensureRangeOffsetBlocks(listBlocks, lOff, lSelStart, lSelEnd, lTotal, leftVisH)
		}
		lBadge := formatScrollBadge(m.theme, lOff, leftVisH, lTotal)
		lHdr = tui.RenderSubheadingWithRight(m.theme, "Tools", lBadge, d.leftW)
		if newVisH := max(paneH-len(lHdr), 1); newVisH != leftVisH {
			leftVisH = newVisH
			lOff = min(max(m.listScroll.offset, 0), max(lTotal-leftVisH, 0))
			if !m.listScroll.manualScroll && lHasSel {
				lOff = ensureRangeOffsetBlocks(listBlocks, lOff, lSelStart, lSelEnd, lTotal, leftVisH)
			}
			lHdr = tui.RenderSubheadingWithRight(m.theme, "Tools", formatScrollBadge(m.theme, lOff, leftVisH, lTotal), d.leftW)
		}
		leftLines := make([]string, 0, paneH)
		leftLines = append(leftLines, lHdr...)
		leftLines = append(leftLines, sliceAndMarkBlocks(listBlocks, lOff, leftVisH)...)

		rightTitle := "Details"
		if it, ok := m.list.SelectedItem(); ok {
			rightTitle = it.ID
		}
		inspBlocks := m.renderInspectorBlocks(cfg, activeProfile, d.rightW, d.autoExpand)
		rTotal, _, _, _ := measureBlocks(inspBlocks)
		rHdr := tui.RenderSubheadingWithRight(m.theme, rightTitle, "", d.rightW)
		rVisH := max(paneH-len(rHdr), 1)
		rOff := min(max(m.inspScroll.offset, 0), max(rTotal-rVisH, 0))
		rBadge := formatScrollBadge(m.theme, rOff, rVisH, rTotal)
		rHdr = tui.RenderSubheadingWithRight(m.theme, rightTitle, rBadge, d.rightW)
		if newVisH := max(paneH-len(rHdr), 1); newVisH != rVisH {
			rVisH = newVisH
			rOff = min(max(m.inspScroll.offset, 0), max(rTotal-rVisH, 0))
			rHdr = tui.RenderSubheadingWithRight(m.theme, rightTitle, formatScrollBadge(m.theme, rOff, rVisH, rTotal), d.rightW)
		}
		rightLines := make([]string, 0, paneH)
		rightLines = append(rightLines, rHdr...)
		rightLines = append(rightLines, sliceAndMarkBlocks(inspBlocks, rOff, rVisH)...)
		if len(rightLines) > paneH {
			rightLines = rightLines[:paneH]
		}
		for i := range rightLines {
			if lipgloss.Width(rightLines[i]) > d.rightW {
				rightLines[i] = tui.Truncate(rightLines[i], d.rightW)
			}
		}
		if zone.DefaultManager != nil && len(rightLines) > 0 {
			rightLines = strings.Split(zone.Mark(m.zonePrefix+"insp-box", strings.Join(rightLines, "\n")), "\n")
		}

		var out []string
		for _, tb := range d.top {
			out = append(out, markVisibleBlock(tb.zoneID, tb.lines)...)
		}
		out = append(out, tui.RenderSplitPane(m.theme, leftLines, rightLines, d.leftW, d.rightW, paneH)...)
		for len(out) < maxH-len(d.footerLines) {
			out = append(out, "")
		}
		out = append(out, d.footerLines...)
		if len(out) > maxH {
			out = out[:maxH]
		}
		return strings.Join(out, "\n")
	}

	// Stacked mode (narrow terminals or sidebar open on medium screens):
	// ALWAYS render the selected tool's wrapped inspector card below the list!
	inspBlocks := m.renderInspectorBlocks(cfg, activeProfile, maxW, false)

	if d.availH >= 10 {
		listBlocks := renderWrappedListBlocks(m.list, m.theme, m.zonePrefix, maxW, false)
		lTotal, lSelStart, lSelEnd, lHasSel := measureBlocks(listBlocks)
		lOff := min(max(m.listScroll.offset, 0), max(lTotal-d.listVisH, 0))
		if !m.listScroll.manualScroll && lHasSel {
			lOff = ensureRangeOffsetBlocks(listBlocks, lOff, lSelStart, lSelEnd, lTotal, d.listVisH)
		}

		subHdr := renderSubheadingBar(m.theme, d.selTitle, maxW)
		iTotal, _, _, _ := measureBlocks(inspBlocks)
		inspBudget := d.inspVisH
		iOff := min(max(m.inspScroll.offset, 0), max(iTotal-inspBudget, 0))
		finalFooter := attachScrollBadge(m.theme, d.footerLines, iOff, inspBudget, iTotal, maxW)
		if len(finalFooter) > len(d.footerLines) && inspBudget > 2 {
			inspBudget--
			iOff = min(max(m.inspScroll.offset, 0), max(iTotal-inspBudget, 0))
			finalFooter = attachScrollBadge(m.theme, d.footerLines, iOff, inspBudget, iTotal, maxW)
		}

		inspLines := sliceAndMarkBlocks(inspBlocks, iOff, inspBudget)
		if zone.DefaultManager != nil && len(inspLines) > 0 {
			inspLines = strings.Split(zone.Mark(m.zonePrefix+"insp-box", strings.Join(inspLines, "\n")), "\n")
		}

		var out []string
		for _, tb := range d.top {
			out = append(out, markVisibleBlock(tb.zoneID, tb.lines)...)
		}
		out = append(out, sliceAndMarkBlocks(listBlocks, lOff, d.listVisH)...)
		out = append(out, subHdr...)
		out = append(out, inspLines...)
		for len(out) < maxH-len(finalFooter) {
			out = append(out, "")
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
	body = append(body, bodyBlock{lines: renderSubheadingBar(m.theme, d.selTitle, maxW)})
	body = append(body, inspBlocks...)
	return renderScrollableFrame(d.top, body, toolsHints, m.listScroll, maxW, maxH, m.theme)
}

func (m toolsModel) renderInspectorBlocks(cfg *config.Config, activeProfile string, w int, sideBySide bool) []bodyBlock {
	it, ok := m.list.SelectedItem()
	if !ok || cfg == nil {
		return []bodyBlock{{lines: []string{m.theme.Muted.Render("(select a tool)")}}}
	}
	if _, inReg := m.registry[it.ID]; !inReg {
		var blocks []bodyBlock
		warn := tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: fmt.Sprintf("%q is referenced by %s, but no built-in or custom tool exists with this name.", it.ID, activeProfile),
		}.Render(m.theme, w)
		blocks = append(blocks, bodyBlock{lines: strings.Split(warn, "\n")})
		rmText := "[Remove from " + activeProfile + " (Space)]"
		defText := "[Define Custom Tool (e)]"
		rmLbl := m.theme.KeyBadge.Render(rmText)
		defLbl := m.theme.StatusInfo.Render(defText)
		if m.theme.NoColor {
			rmLbl = rmText
			defLbl = defText
		}
		if zone.DefaultManager != nil {
			rmLbl = zone.Mark(m.zonePrefix+"toggle-sel", rmLbl)
			defLbl = zone.Mark(m.zonePrefix+"edit-tool", defLbl)
		}
		for _, bl := range wrapButtons([]string{rmLbl, defLbl}, " ", w) {
			blocks = append(blocks, bodyBlock{lines: []string{bl}})
		}
		return blocks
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
	isBuiltin := capability.IsBuiltin(it.ID)
	_, hasUserDef := cfg.Capabilities[it.ID]
	isPureCustom := hasUserDef && !isBuiltin
	isCustomizedBuiltin := hasUserDef && isBuiltin
	high := capability.IsHighAccess(c, hasUserDef)

	kindLabel := "Built-in"
	if isPureCustom {
		kindLabel = "Custom"
	} else if isCustomizedBuiltin {
		kindLabel = "Built-in · Customized"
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

	showFull := m.effectiveShowDetails(sideBySide)
	toggleText := "[Enable on " + activeProfile + " (Space)]"
	if it.Selected {
		toggleText = "[Disable on " + activeProfile + " (Space)]"
	}
	editText := "[Edit (e)]"
	if isBuiltin {
		editText = "[Customize (e)]"
	}
	detailsText := "[Show folders & env (Enter)]"
	if showFull {
		detailsText = "[Hide folders & env (Enter)]"
	}
	toggleLbl := m.theme.KeyBadge.Render(toggleText)
	editLbl := m.theme.KeyBadge.Render(editText)
	detailsLbl := m.theme.StatusInfo.Render(detailsText)
	if m.theme.NoColor {
		toggleLbl = toggleText
		editLbl = editText
		detailsLbl = detailsText
	}
	if zone.DefaultManager != nil {
		toggleLbl = zone.Mark(m.zonePrefix+"toggle-sel", toggleLbl)
		editLbl = zone.Mark(m.zonePrefix+"edit-tool", editLbl)
		detailsLbl = zone.Mark(m.zonePrefix+"toggle-details", detailsLbl)
	}
	btns := []string{toggleLbl, editLbl, detailsLbl}
	if isCustomizedBuiltin {
		rstText := "[Reset Overrides (R)]"
		rstLbl := m.theme.StatusWarn.Render(rstText)
		if m.theme.NoColor {
			rstLbl = rstText
		}
		if zone.DefaultManager != nil {
			rstLbl = zone.Mark(m.zonePrefix+"reset-tool", rstLbl)
		}
		btns = append(btns, rstLbl)
	}
	if isPureCustom {
		delText := "[Delete (D)]"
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

	if showFull {
		blocks = append(blocks, bodyBlock{lines: renderSubheadingBar(m.theme, "Folders, Env & Protections", w)})
		if high {
			var warnLines []string
			for _, wl := range wrapPathOrText("! Elevated host access granted when enabled.", w, w) {
				warnLines = append(warnLines, m.theme.StatusWarn.Render(wl))
			}
			blocks = append(blocks, bodyBlock{lines: warnLines})
		}
		var detLines []string
		detLines = appendFieldWrapped(detLines, m.theme, "Read-only folders: ", nonEmpty(strings.Join(fsutil.TildeSlice(res.Readable, m.state.homeDir), ", "), "(none)"), w)
		detLines = appendFieldWrapped(detLines, m.theme, "Writable folders:  ", nonEmpty(strings.Join(fsutil.TildeSlice(res.Writable, m.state.homeDir), ", "), "(none)"), w)
		if len(res.Deny) > 0 {
			detLines = appendFieldWrapped(detLines, m.theme, "Blocked folders:   ", strings.Join(fsutil.TildeSlice(res.Deny, m.state.homeDir), ", "), w)
		}
		detLines = appendFieldWrapped(detLines, m.theme, "Allowed env vars:  ", nonEmpty(strings.Join(res.EnvAllow, ", "), "(none)"), w)
		if len(res.Ports) > 0 {
			portStrs := make([]string, len(res.Ports))
			for i, p := range res.Ports {
				portStrs[i] = fmt.Sprintf("%d", p)
			}
			detLines = appendFieldWrapped(detLines, m.theme, "SSH ports:         ", strings.Join(portStrs, ", "), w)
		}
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
		if len(res.Allow) > 0 {
			detLines = appendFieldWrapped(detLines, m.theme, "Sandbox allow:     ", strings.Join(res.Allow, ", "), w)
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

func customCapChildReferrers(cfg *config.Config, capName string) []string {
	if cfg == nil {
		return nil
	}
	var refs []string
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
