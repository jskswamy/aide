package dashboard

import (
	"fmt"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

type blockedEntryKind int

const (
	blockedEntryLocked blockedEntryKind = iota
	blockedEntryFolder
	blockedEntryEnv
)

type blockedEntryMeta struct {
	kind  blockedEntryKind
	value string
}

// blockedModel drives the Always Blocked route (`shared/blocked`).
type blockedModel struct {
	state      *dashboardState
	theme      tui.Theme
	list       tui.FilterList
	errMsg     string
	infoMsg    string
	zonePrefix string
	width      int
	height     int
}

func newBlockedModel(state *dashboardState, theme tui.Theme) blockedModel {
	fl := tui.NewFilterList(theme, nil)
	fl.HideDescription = true
	fl.EmptyText = "(no custom always-blocked rules)"
	return blockedModel{
		state:      state,
		theme:      theme,
		list:       fl,
		zonePrefix: "blk-",
		width:      76,
		height:     18,
	}
}

func (m *blockedModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	m.list.SetSize(m.width, max(m.height-7, 3))
}

func (m blockedModel) IsCapturingInput() bool {
	return m.list.IsFiltering()
}

func (m *blockedModel) HandleEsc() bool {
	if m.list.IsFiltering() || m.list.FilterValue() != "" {
		m.list.ClearFilter()
		return true
	}
	return false
}

func (m *blockedModel) SyncFromState() {
	cfg := m.state.draftConfig()
	items := []tui.ListItem{
		{
			ID:    "locked:vault",
			Title: "~/.config/aide/secrets",
			Badge: "Folder · All Profiles (locked)",
			Meta:  blockedEntryMeta{kind: blockedEntryLocked, value: "~/.config/aide/secrets"},
		},
	}
	if cfg != nil {
		for _, np := range cfg.NeverAllow {
			items = append(items, tui.ListItem{
				ID:    "folder:" + np,
				Title: homepath.Tilde(np, m.state.homeDir),
				Badge: "Folder · blocked everywhere",
				Meta:  blockedEntryMeta{kind: blockedEntryFolder, value: np},
			})
		}
		for _, ev := range cfg.NeverAllowEnv {
			items = append(items, tui.ListItem{
				ID:    "env:" + ev,
				Title: ev,
				Badge: "Env Variable · blocked everywhere",
				Meta:  blockedEntryMeta{kind: blockedEntryEnv, value: ev},
			})
		}
	}
	m.list.SetItems(items)
}

func (m *blockedModel) removeSelected() {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	it, ok := m.list.SelectedItem()
	if !ok {
		return
	}
	meta, ok := it.Meta.(blockedEntryMeta)
	if !ok {
		return
	}
	if meta.kind == blockedEntryLocked {
		m.errMsg = "aide secret vault protection cannot be removed"
		return
	}
	if err := m.state.mutateStage(func(draft *config.Config) error {
		switch meta.kind {
		case blockedEntryFolder:
			draft.NeverAllow = slices.DeleteFunc(slices.Clone(draft.NeverAllow), func(s string) bool { return s == meta.value })
			if len(draft.NeverAllow) == 0 {
				draft.NeverAllow = nil
			}
		case blockedEntryEnv:
			draft.NeverAllowEnv = slices.DeleteFunc(slices.Clone(draft.NeverAllowEnv), func(s string) bool { return s == meta.value })
			if len(draft.NeverAllowEnv) == 0 {
				draft.NeverAllowEnv = nil
			}
		case blockedEntryLocked:
		}
		return nil
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Removed %q from Always Blocked", meta.value)
	m.SyncFromState()
}

func (m blockedModel) Update(msg tea.Msg) (blockedModel, tea.Cmd) {
	if mm, ok := msg.(tea.MouseMsg); ok {
		if !m.list.IsFiltering() {
			if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if zone.Get(m.zonePrefix + "add-folder").InBounds(mm) {
					return m.openAdd(ruleDomainFolder)
				}
				if zone.Get(m.zonePrefix + "add-env").InBounds(mm) {
					return m.openAdd(ruleDomainEnv)
				}
			}
		}
		var cmd tea.Cmd
		m.list, _, cmd = m.list.Update(mm)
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
		case "a":
			return m.openAdd(ruleDomainFolder)
		case "e":
			return m.openAdd(ruleDomainEnv)
		case "d", "x", "backspace", "delete":
			m.removeSelected()
			return m, nil
		}
	}

	var cmd tea.Cmd
	m.list, _, cmd = m.list.Update(km)
	return m, cmd
}

func (m blockedModel) openAdd(domain ruleDomain) (blockedModel, tea.Cmd) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return m, nil
	}
	m.errMsg = ""
	return m, func() tea.Msg {
		return openRuleModalMsg{
			target:   ruleTargetGlobalBlocked,
			domain:   domain,
			polarity: PolarityBlock,
		}
	}
}

func (m blockedModel) View(width, height int) string {
	maxW := max(width, 16)
	bFolder := m.theme.KeyBadge.Render("[+ Block Folder (a)]")
	bEnv := m.theme.KeyBadge.Render("[+ Block Variable (e)]")
	if zone.DefaultManager != nil {
		bFolder = zone.Mark(m.zonePrefix+"add-folder", bFolder)
		bEnv = zone.Mark(m.zonePrefix+"add-env", bEnv)
	}
	btns := bFolder + " " + bEnv
	head := formatSectionHeader(m.theme, "Always Blocked › All Profiles", max(maxW-30, 12))

	var lines []string
	lines = append(lines, joinLR(head, btns, maxW))
	lines = append(lines, m.theme.Muted.Render(tui.Truncate("Folders and environment variables that AI agents can never access on any profile.", maxW)))

	if m.errMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW))
	} else if m.infoMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW))
	}

	listH := max(height-countRenderedLines(lines)-1, 3)
	fl := m.list
	fl.SetSize(maxW, listH)
	lines = append(lines, fl.View())
	lines = append(lines, tui.RenderKeyHints(m.theme, "a:+block folder  e:+block variable  d/x:remove  /:search  Esc:sidebar", maxW))
	return strings.Join(lines, "\n")
}

// presetsModel drives the Isolation Presets route (`shared/presets`).
type presetsModel struct {
	state      *dashboardState
	theme      tui.Theme
	list       tui.FilterList
	panel      policyPanel
	focusRight bool
	selected   string
	errMsg     string
	infoMsg    string
	zonePrefix string
	width      int
	height     int
}

func newPresetsModel(state *dashboardState, theme tui.Theme) presetsModel {
	fl := tui.NewFilterList(theme, nil)
	fl.HideDescription = true
	fl.EmptyText = "(no isolation presets yet; press a to create)"
	return presetsModel{
		state:      state,
		theme:      theme,
		list:       fl,
		panel:      newPolicyPanel(state, theme, "prs-p-"),
		zonePrefix: "prs-",
		width:      76,
		height:     18,
	}
}

func (m *presetsModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	bodyH := max(m.height-7, 3)
	if m.width >= 74 {
		leftInner, rightInner := presetSplitInner(m.width)
		m.list.SetSize(leftInner, max(bodyH-2, 2))
		m.panel.SetSize(rightInner, max(bodyH-5, 2))
	} else {
		m.list.SetSize(m.width, bodyH)
		m.panel.SetSize(m.width, max(bodyH-5, 2))
	}
}

func presetSplitInner(totalW int) (leftInner, rightInner int) {
	leftOuter := min(max((totalW*2)/5, 24), 34)
	rightOuter := max(totalW-leftOuter-1, 24)
	return max(leftOuter-4, 16), max(rightOuter-4, 16)
}

func (m presetsModel) IsCapturingInput() bool {
	if m.list.IsFiltering() {
		return true
	}
	return m.focusRight && m.panel.IsCapturingInput()
}

func (m presetsModel) SelectorFocused() bool {
	return false
}

func (m *presetsModel) HandleEsc() bool {
	if m.panel.HandleEsc() {
		return true
	}
	if m.list.IsFiltering() || m.list.FilterValue() != "" {
		m.list.ClearFilter()
		return true
	}
	if m.focusRight {
		m.focusRight = false
		return true
	}
	return false
}

func sandboxPresetUsers(cfg *config.Config, presetName string) []string {
	if cfg == nil || presetName == "" {
		return nil
	}
	var users []string
	for _, profName := range sortedMapKeys(cfg.Contexts) {
		ctx := cfg.Contexts[profName]
		if ctx.Sandbox != nil && ctx.Sandbox.ProfileName == presetName {
			users = append(users, profName)
		}
	}
	return users
}

func (m *presetsModel) SelectPreset(name string) {
	m.selected = name
	for i, it := range m.list.Items() {
		if it.ID == name {
			m.list.SetCursor(i)
			break
		}
	}
	m.SyncFromState()
}

func (m *presetsModel) SyncFromState() {
	cfg := m.state.draftConfig()
	if cfg == nil {
		m.selected = ""
		m.list.SetItems(nil)
		m.panel.sync(nil, nil, true, nil)
		return
	}
	names := sortedMapKeys(cfg.Sandboxes)
	items := make([]tui.ListItem, 0, len(names))
	for _, name := range names {
		users := sandboxPresetUsers(cfg, name)
		badge := "unused"
		if len(users) > 0 {
			badge = fmt.Sprintf("used by %d", len(users))
		}
		items = append(items, tui.ListItem{
			ID:    name,
			Title: name,
			Badge: badge,
		})
	}
	m.list.SetItems(items)

	if m.selected == "" || !slices.Contains(names, m.selected) {
		if len(names) > 0 {
			m.selected = names[0]
		} else {
			m.selected = ""
			m.focusRight = false
		}
	}
	for i, it := range m.list.Items() {
		if it.ID == m.selected {
			m.list.SetCursor(i)
			break
		}
	}
	m.syncRightPanel()
}

func (m *presetsModel) syncRightPanel() {
	cfg := m.state.draftConfig()
	if cfg == nil || m.selected == "" {
		m.panel.sync(cfg, nil, true, nil)
		return
	}
	pol, exists := cfg.Sandboxes[m.selected]
	if !exists {
		m.panel.sync(cfg, nil, true, nil)
		return
	}
	name := m.selected
	onMutate := func(fn func(*config.SandboxPolicy) error) error {
		return m.mutatePreset(name, fn)
	}
	m.panel.sync(cfg, &pol, m.state.isReadOnly(), onMutate)
}

func (m *presetsModel) mutatePreset(name string, fn func(*config.SandboxPolicy) error) error {
	if m.state.isReadOnly() {
		return fmt.Errorf("config is read-only: %s", m.state.stage.ReadOnlyReason())
	}
	return m.state.mutateStage(func(draft *config.Config) error {
		cur, exists := draft.Sandboxes[name]
		if !exists {
			return fmt.Errorf("isolation preset %q not found", name)
		}
		if err := fn(&cur); err != nil {
			return err
		}
		draft.Sandboxes[name] = cur
		return nil
	})
}

func (m *presetsModel) syncCursorPreset() {
	if it, ok := m.list.SelectedItem(); ok && it.ID != m.selected {
		m.selected = it.ID
		m.errMsg = ""
		m.syncRightPanel()
	}
}

func (m *presetsModel) deleteSelectedPreset() {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	cfg := m.state.draftConfig()
	if cfg == nil || m.selected == "" {
		return
	}
	if users := sandboxPresetUsers(cfg, m.selected); len(users) > 0 {
		m.errMsg = fmt.Sprintf("cannot delete preset %q: used by %s", m.selected, strings.Join(users, ", "))
		return
	}
	target := m.selected
	if err := m.state.mutateStage(func(draft *config.Config) error {
		delete(draft.Sandboxes, target)
		if len(draft.Sandboxes) == 0 {
			draft.Sandboxes = nil
		}
		return nil
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.selected = ""
	m.focusRight = false
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Deleted isolation preset %q", target)
	m.SyncFromState()
}

func (m *presetsModel) toggleCleanEnvPosture() {
	if m.selected == "" {
		return
	}
	if err := m.mutatePreset(m.selected, func(sp *config.SandboxPolicy) error {
		strict := sp.CleanEnv != nil && *sp.CleanEnv
		if strict {
			sp.CleanEnv = nil
		} else {
			t := true
			sp.CleanEnv = &t
		}
		return nil
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.SyncFromState()
}

func (m *presetsModel) removeSelectedRule() {
	if m.selected == "" {
		return
	}
	var fl tui.FilterList
	switch m.panel.tab {
	case AccessFolders:
		fl = m.panel.folderList
	case AccessEnv:
		fl = m.panel.envList
	case AccessProtections, accessTabCount:
		return
	}
	it, ok := fl.SelectedItem()
	if !ok {
		return
	}
	meta, ok := it.Meta.(ruleListMeta)
	if !ok {
		return
	}
	if err := m.mutatePreset(m.selected, func(sp *config.SandboxPolicy) error {
		return removeRuleFromPolicy(sp, meta)
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Removed rule %q from %s", meta.value, m.selected)
	m.SyncFromState()
}

func (m presetsModel) openRuleModal(polarity RulePolarity) (presetsModel, tea.Cmd) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return m, nil
	}
	if m.selected == "" {
		m.errMsg = "create or select an isolation preset first"
		return m, nil
	}
	domain := ruleDomainFolder
	if m.panel.tab == AccessEnv {
		domain = ruleDomainEnv
	}
	presetName := m.selected
	m.errMsg = ""
	return m, func() tea.Msg {
		return openRuleModalMsg{
			target:     ruleTargetPreset,
			presetName: presetName,
			domain:     domain,
			polarity:   polarity,
		}
	}
}

func (m presetsModel) Update(msg tea.Msg) (presetsModel, tea.Cmd) {
	if m.focusRight && m.panel.tab == AccessProtections && m.panel.protSheet.IsEditing() {
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.panel.protSheet, cmd = m.panel.protSheet.Update(msg)
		if m.panel.protSheet.ErrMsg() != "" {
			m.errMsg = m.panel.protSheet.ErrMsg()
		} else if m.state.stageRevision() != prevRev {
			m.errMsg = ""
			m.SyncFromState()
		}
		return m, cmd
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		if !m.IsCapturingInput() {
			if idx, clicked := tui.ClickedSectionPill(m.panel.zonePrefix, int(accessTabCount), mm); clicked {
				m.panel.tab = AccessTab(idx)
				m.focusRight = true
				return m, nil
			}
			if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if zone.Get(m.zonePrefix + "new").InBounds(mm) {
					return m, func() tea.Msg { return openNewPresetModalMsg{} }
				}
				if zone.Get(m.zonePrefix + "env-posture").InBounds(mm) {
					m.toggleCleanEnvPosture()
					return m, nil
				}
				if zone.Get(m.zonePrefix + "allow-rule").InBounds(mm) {
					return m.openRuleModal(PolarityAllow)
				}
				if zone.Get(m.zonePrefix + "block-rule").InBounds(mm) {
					return m.openRuleModal(PolarityBlock)
				}
				if zone.Get(m.zonePrefix + "left").InBounds(mm) {
					m.focusRight = false
					var cmd tea.Cmd
					m.list, _, cmd = m.list.Update(mm)
					m.syncCursorPreset()
					return m, cmd
				}
				if zone.Get(m.zonePrefix + "right").InBounds(mm) {
					m.focusRight = true
				}
			}
		}
		if m.focusRight {
			switch m.panel.tab {
			case AccessFolders:
				var cmd tea.Cmd
				m.panel.folderList, _, cmd = m.panel.folderList.Update(mm)
				return m, cmd
			case AccessEnv:
				var cmd tea.Cmd
				m.panel.envList, _, cmd = m.panel.envList.Update(mm)
				return m, cmd
			case AccessProtections:
				prevRev := m.state.stageRevision()
				var cmd tea.Cmd
				m.panel.protSheet, cmd = m.panel.protSheet.Update(mm)
				if m.state.stageRevision() != prevRev {
					m.SyncFromState()
				}
				return m, cmd
			case accessTabCount:
			}
			return m, nil
		}
		var cmd tea.Cmd
		m.list, _, cmd = m.list.Update(mm)
		m.syncCursorPreset()
		return m, cmd
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.list.IsFiltering() {
			var cmd tea.Cmd
			m.list, _, cmd = m.list.Update(msg)
			m.syncCursorPreset()
			return m, cmd
		}
		if m.focusRight && m.panel.tab == AccessFolders && m.panel.folderList.IsFiltering() {
			var cmd tea.Cmd
			m.panel.folderList, _, cmd = m.panel.folderList.Update(msg)
			return m, cmd
		}
		if m.focusRight && m.panel.tab == AccessEnv && m.panel.envList.IsFiltering() {
			var cmd tea.Cmd
			m.panel.envList, _, cmd = m.panel.envList.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	if !m.focusRight {
		if !m.list.IsFiltering() {
			switch km.String() {
			case "enter":
				if m.selected != "" {
					m.focusRight = true
				}
				return m, nil
			case "a", "n", "+":
				return m, func() tea.Msg { return openNewPresetModalMsg{} }
			case "D", "x":
				m.deleteSelectedPreset()
				return m, nil
			case "[":
				m.panel.tab = (m.panel.tab - 1 + accessTabCount) % accessTabCount
				return m, nil
			case "]":
				m.panel.tab = (m.panel.tab + 1) % accessTabCount
				return m, nil
			}
		}
		var cmd tea.Cmd
		m.list, _, cmd = m.list.Update(km)
		m.syncCursorPreset()
		return m, cmd
	}

	if !m.panel.IsCapturingInput() {
		switch km.String() {
		case "[":
			m.panel.tab = (m.panel.tab - 1 + accessTabCount) % accessTabCount
			return m, nil
		case "]":
			m.panel.tab = (m.panel.tab + 1) % accessTabCount
			return m, nil
		case "e":
			m.toggleCleanEnvPosture()
			return m, nil
		case "a":
			if m.panel.tab != AccessProtections {
				return m.openRuleModal(PolarityAllow)
			}
		case "x":
			if m.panel.tab != AccessProtections {
				return m.openRuleModal(PolarityBlock)
			}
		case "d", "backspace", "delete":
			if m.panel.tab != AccessProtections {
				m.removeSelectedRule()
				return m, nil
			}
		}
	}

	switch m.panel.tab {
	case AccessFolders:
		var cmd tea.Cmd
		m.panel.folderList, _, cmd = m.panel.folderList.Update(km)
		return m, cmd
	case AccessEnv:
		var cmd tea.Cmd
		m.panel.envList, _, cmd = m.panel.envList.Update(km)
		return m, cmd
	case AccessProtections:
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.panel.protSheet, cmd = m.panel.protSheet.Update(km)
		if m.panel.protSheet.ErrMsg() != "" {
			m.errMsg = m.panel.protSheet.ErrMsg()
		} else if m.state.stageRevision() != prevRev {
			m.errMsg = ""
			m.SyncFromState()
		}
		return m, cmd
	case accessTabCount:
	}
	return m, nil
}

func (m presetsModel) View(width, height int) string {
	maxW := max(width, 16)
	cfg := m.state.draftConfig()

	newBtn := m.theme.KeyBadge.Render("[+ New Preset (a)]")
	if zone.DefaultManager != nil {
		newBtn = zone.Mark(m.zonePrefix+"new", newBtn)
	}
	head := formatSectionHeader(m.theme, "Isolation Presets › Reusable across profiles", max(maxW-20, 12))
	var lines []string
	lines = append(lines, joinLR(head, newBtn, maxW))
	lines = append(lines, m.theme.Muted.Render(tui.Truncate("Shared folder & environment isolation templates that any profile can select.", maxW)))

	if m.errMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW))
	} else if m.infoMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW))
	}

	availH := max(height-countRenderedLines(lines)-1, 3)

	renderRight := func(rw, rh int) string {
		if cfg == nil || m.selected == "" {
			return m.theme.Muted.Render("No presets configured. Press a to create one.")
		}
		pol, exists := cfg.Sandboxes[m.selected]
		if !exists {
			return m.theme.Muted.Render("Select a preset on the left.")
		}
		users := sandboxPresetUsers(cfg, m.selected)
		usedBy := "unused"
		if len(users) > 0 {
			usedBy = strings.Join(users, ", ")
		}
		cleanStrict := pol.CleanEnv != nil && *pol.CleanEnv
		envLabel := "Environment: Normal vars passed (secrets hidden)"
		if cleanStrict {
			envLabel = "Environment: Blocked by default (strict)"
		}
		envBtn := m.theme.KeyBadge.Render("[" + envLabel + " (e)]")
		if zone.DefaultManager != nil {
			envBtn = zone.Mark(m.zonePrefix+"env-posture", envBtn)
		}
		var rLines []string
		rLines = append(rLines, m.theme.Title.Render(tui.Truncate(m.selected+" · Used by: "+usedBy, rw)))
		rLines = append(rLines, tui.Truncate(envBtn, rw))
		folderCnt, envCnt := m.panel.counts()
		rLines = append(rLines, tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
			ZonePrefix:   m.panel.zonePrefix,
			Names:        []string{fmt.Sprintf("Folders (%d)", folderCnt), fmt.Sprintf("Env (%d)", envCnt), "Protections"},
			CompactNames: []string{"Dir", "Env", "Prot"},
			Active:       int(m.panel.tab),
			Hints:        []string{"([/])"},
		}, rw))
		if m.panel.tab != AccessProtections {
			var b1, b2 string
			if m.panel.tab == AccessFolders {
				b1 = m.theme.KeyBadge.Render("[+ Allow Folder (a)]")
				b2 = m.theme.StatusErr.Render("[+ Block Folder (x)]")
			} else {
				b1 = m.theme.KeyBadge.Render("[+ Allow Variable (a)]")
				b2 = m.theme.StatusErr.Render("[+ Block Variable (x)]")
			}
			if zone.DefaultManager != nil {
				b1 = zone.Mark(m.zonePrefix+"allow-rule", b1)
				b2 = zone.Mark(m.zonePrefix+"block-rule", b2)
			}
			rLines = append(rLines, tui.Truncate(b1+" "+b2, rw))
		}
		listH := max(rh-len(rLines), 2)
		switch m.panel.tab {
		case AccessFolders:
			fl := m.panel.folderList
			fl.SetSize(rw, listH)
			rLines = append(rLines, fl.View())
		case AccessEnv:
			el := m.panel.envList
			el.SetSize(rw, listH)
			rLines = append(rLines, el.View())
		case AccessProtections:
			rLines = append(rLines, clampBody(m.panel.protSheet.View(rw, listH), rw, listH))
		case accessTabCount:
		}
		return strings.Join(rLines, "\n")
	}

	switch {
	case maxW >= 74 && availH >= 6:
		leftOuter := min(max((maxW*2)/5, 24), 34)
		rightOuter := max(maxW-leftOuter-1, 24)
		paneH := max(availH-2, 2)
		fl := m.list
		fl.SetSize(max(leftOuter-4, 16), paneH)
		leftBox := tui.RenderTitledBox(m.theme, "Presets", clampBody(fl.View(), max(leftOuter-4, 16), paneH), leftOuter, paneH, !m.focusRight)
		rightBox := tui.RenderTitledBox(m.theme, nonEmpty(m.selected, "Preset Rules"), clampBody(renderRight(max(rightOuter-4, 16), paneH), max(rightOuter-4, 16), paneH), rightOuter, paneH, m.focusRight)
		if zone.DefaultManager != nil {
			leftBox = zone.Mark(m.zonePrefix+"left", leftBox)
			rightBox = zone.Mark(m.zonePrefix+"right", rightBox)
		}
		lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, leftBox, " ", rightBox))
	case !m.focusRight:
		fl := m.list
		fl.SetSize(maxW, availH)
		lines = append(lines, fl.View())
	default:
		lines = append(lines, renderRight(maxW, availH))
	}

	if !m.focusRight {
		lines = append(lines, tui.RenderKeyHints(m.theme, "j/k:select  Enter:edit preset  a:+new preset  D:delete  /:search  Esc:sidebar", maxW))
	} else {
		lines = append(lines, tui.RenderKeyHints(m.theme, "a:+allow  x:+block  d:remove  e:env default  [/]:sub-tab  Esc:presets list", maxW))
	}
	return strings.Join(lines, "\n")
}
