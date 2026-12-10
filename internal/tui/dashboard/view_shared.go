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
	state          *dashboardState
	theme          tui.Theme
	composer       inlineRuleComposer
	editOrig       *blockedEntryMeta
	hideAllCursors bool
	list           tui.FilterList
	scroll         scrollState
	errMsg         string
	warnMsg        string
	infoMsg        string
	zonePrefix     string
	width          int
	height         int
}

func newBlockedModel(state *dashboardState, theme tui.Theme) blockedModel {
	fl := tui.NewFilterList(theme, nil)
	fl.HideDescription = true
	fl.EmptyText = "(no custom always-blocked rules)"
	return blockedModel{
		state:      state,
		theme:      theme,
		composer:   newInlineRuleComposer(theme),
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

func (m *blockedModel) syncHideCursors() {
	m.list.HideCursor = m.hideAllCursors || m.composer.Active()
}

func (m blockedModel) IsCapturingInput() bool {
	return m.composer.Active() || m.list.IsFiltering()
}

func (m *blockedModel) HandleEsc() bool {
	if m.composer.Active() {
		if m.composer.HandleEsc() {
			if !m.composer.Active() {
				m.editOrig = nil
			}
			m.syncHideCursors()
			return true
		}
	}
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
			Badge: "Folder · locked",
			Meta:  blockedEntryMeta{kind: blockedEntryLocked, value: "~/.config/aide/secrets"},
		},
	}
	pathCache := make(map[string]cachedPathStatus)
	if cfg != nil {
		for _, np := range cfg.NeverAllow {
			st, ok := pathCache[np]
			if !ok {
				lbl, missing := pathExistenceBadge(np, m.state.homeDir, m.state.cwd)
				st = cachedPathStatus{label: lbl, missing: missing}
				pathCache[np] = st
			}
			badge := "Folder · blocked"
			if st.label != "" {
				badge += " · " + st.label
			}
			items = append(items, tui.ListItem{
				ID:    "folder:" + np,
				Title: homepath.Tilde(np, m.state.homeDir),
				Badge: badge,
				Meta:  blockedEntryMeta{kind: blockedEntryFolder, value: np},
			})
		}
		for _, ev := range cfg.NeverAllowEnv {
			items = append(items, tui.ListItem{
				ID:    "env:" + ev,
				Title: ev,
				Badge: "Env · blocked",
				Meta:  blockedEntryMeta{kind: blockedEntryEnv, value: ev},
			})
		}
	}
	m.list.SetItems(items)
	m.syncHideCursors()
}

func (m *blockedModel) syncListScroll() {
	_, bodyBlocks, visH := m.layoutParts(m.width, m.height)
	m.scroll.syncCursor(bodyBlocks, visH)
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
		m.warnMsg, m.infoMsg = "", ""
		m.errMsg = "aide secret vault protection cannot be removed"
		return
	}
	if err := m.state.withUndo("Removed "+meta.value+" from Always Blocked", func() error {
		return m.state.mutateStage(func(draft *config.Config) error {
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
		})
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg, m.warnMsg = "", ""
	m.infoMsg = fmt.Sprintf("Removed %q from Always Blocked (press u to undo)", meta.value)
	m.SyncFromState()
	m.syncListScroll()
}

func (m *blockedModel) performUndo() {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	desc, err := m.state.popUndo()
	if err != nil {
		m.errMsg = err.Error()
		return
	}
	if desc == "" {
		return
	}
	m.errMsg, m.warnMsg = "", ""
	m.infoMsg = "Undid: " + desc
	m.SyncFromState()
	m.syncListScroll()
}

func (m blockedModel) Update(msg tea.Msg) (blockedModel, tea.Cmd) {
	if m.composer.Active() {
		var res ruleComposerResult
		var cmd tea.Cmd
		m.composer, res, cmd = m.composer.Update(msg, m.state)
		if res.Submitted {
			m.applyComposerResult(res)
		} else if res.Closed {
			m.editOrig = nil
		}
		m.syncHideCursors()
		return m, cmd
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		if mw, isWheel := mm.(tea.MouseWheelMsg); isWheel && !m.list.IsFiltering() {
			_, bodyBlocks, visH := m.layoutParts(m.width, m.height)
			total, _, _, _ := measureBlocks(bodyBlocks)
			switch mw.Button {
			case tea.MouseWheelUp:
				m.scroll.scrollBy(-2, total, visH)
			case tea.MouseWheelDown:
				m.scroll.scrollBy(2, total, visH)
			default:
			}
			return m, nil
		}
		if !m.list.IsFiltering() {
			if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if zone.Get(m.zonePrefix + "add-folder").InBounds(mm) {
					return m.openAdd(ruleDomainFolder)
				}
				if zone.Get(m.zonePrefix + "add-env").InBounds(mm) {
					return m.openAdd(ruleDomainEnv)
				}
				if zone.Get(m.zonePrefix + "undo").InBounds(mm) {
					m.performUndo()
					return m, nil
				}
				if idx, hit := clickedListBlockIndex(m.zonePrefix, len(m.list.FilteredItems()), mm); hit {
					m.list.SetCursor(idx)
					m.syncListScroll()
					return m, nil
				}
			}
		}
		var cmd tea.Cmd
		m.list, _, cmd = m.list.Update(mm)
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
		case "a":
			return m.openAdd(ruleDomainFolder)
		case "v":
			return m.openAdd(ruleDomainEnv)
		case "e", "enter":
			return m.openEditSelected()
		case "d", "backspace", "delete":
			m.removeSelected()
			return m, nil
		case "u":
			m.performUndo()
			return m, nil
		case "pgup", "ctrl+u":
			_, bodyBlocks, visH := m.layoutParts(m.width, m.height)
			total, _, _, _ := measureBlocks(bodyBlocks)
			m.scroll.scrollBy(-max(visH/2, 2), total, visH)
			return m, nil
		case "pgdown", "ctrl+d":
			_, bodyBlocks, visH := m.layoutParts(m.width, m.height)
			total, _, _, _ := measureBlocks(bodyBlocks)
			m.scroll.scrollBy(max(visH/2, 2), total, visH)
			return m, nil
		}
	}

	var cmd tea.Cmd
	m.list, _, cmd = m.list.Update(km)
	m.syncListScroll()
	return m, cmd
}

func (m blockedModel) openAdd(domain ruleDomain) (blockedModel, tea.Cmd) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return m, nil
	}
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	m.editOrig = nil
	spec := ruleComposerSpec{
		ZonePrefix: m.zonePrefix + "rc-",
		Domain:     domain,
	}
	if domain == ruleDomainFolder {
		spec.AllowedFolderPerms = []folderRulePerm{permBlocked}
		spec.InitialFolderPerm = permBlocked
	} else {
		spec.AllowedEnvPolarities = []RulePolarity{PolarityBlock}
		spec.InitialEnvPolarity = PolarityBlock
	}
	m.composer.Open(m.state, spec)
	m.syncHideCursors()
	return m, nil
}

func (m blockedModel) openEditSelected() (blockedModel, tea.Cmd) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return m, nil
	}
	it, ok := m.list.SelectedItem()
	if !ok {
		return m, nil
	}
	meta, ok := it.Meta.(blockedEntryMeta)
	if !ok {
		return m, nil
	}
	if meta.kind == blockedEntryLocked {
		m.warnMsg, m.infoMsg = "", ""
		m.errMsg = "aide secret vault protection is built-in and cannot be edited"
		return m, nil
	}
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	cp := meta
	m.editOrig = &cp
	spec := ruleComposerSpec{
		ZonePrefix:  m.zonePrefix + "rc-",
		IsEdit:      true,
		ExcludeSelf: meta.value,
	}
	if meta.kind == blockedEntryEnv {
		spec.Domain = ruleDomainEnv
		spec.AllowedEnvPolarities = []RulePolarity{PolarityBlock}
		spec.InitialEnvPolarity = PolarityBlock
		spec.InitialValue = meta.value
	} else {
		spec.Domain = ruleDomainFolder
		spec.AllowedFolderPerms = []folderRulePerm{permBlocked}
		spec.InitialFolderPerm = permBlocked
		spec.InitialValue = homepath.Tilde(meta.value, m.state.homeDir)
	}
	m.composer.Open(m.state, spec)
	m.syncHideCursors()
	return m, nil
}

func (m *blockedModel) applyComposerResult(res ruleComposerResult) {
	val := strings.TrimSpace(res.Value)
	if val == "" {
		return
	}
	action := fmt.Sprintf("Added %s to Always Blocked", val)
	if res.IsEdit && m.editOrig != nil {
		action = fmt.Sprintf("Updated Always Blocked rule %s -> %s", m.editOrig.value, val)
	}
	orig := m.editOrig
	if res.Closed {
		m.editOrig = nil
	}
	if err := m.state.withUndo(action, func() error {
		return m.state.mutateStage(func(draft *config.Config) error {
			if orig != nil {
				if res.Domain == ruleDomainFolder {
					next := slices.Clone(draft.NeverAllow)
					replaced := false
					for i, s := range next {
						if s == orig.value {
							next[i] = val
							replaced = true
							break
						}
					}
					if !replaced && !slices.Contains(next, val) {
						next = append(next, val)
					}
					draft.NeverAllow = dedupKeepOrder(next)
				} else {
					next := slices.Clone(draft.NeverAllowEnv)
					replaced := false
					for i, s := range next {
						if s == orig.value {
							next[i] = val
							replaced = true
							break
						}
					}
					if !replaced && !slices.Contains(next, val) {
						next = append(next, val)
					}
					draft.NeverAllowEnv = dedupKeepOrder(next)
				}
				return nil
			}
			if res.Domain == ruleDomainFolder {
				if !slices.Contains(draft.NeverAllow, val) {
					draft.NeverAllow = append(slices.Clone(draft.NeverAllow), val)
				}
			} else {
				if !slices.Contains(draft.NeverAllowEnv, val) {
					draft.NeverAllowEnv = append(slices.Clone(draft.NeverAllowEnv), val)
				}
			}
			return nil
		})
	}); err != nil {
		m.errMsg = err.Error()
		return
	}

	m.errMsg, m.warnMsg = "", ""
	switch {
	case res.IsEdit:
		m.infoMsg = fmt.Sprintf("Updated Always Blocked -> %s", val)
	case res.Domain == ruleDomainFolder && res.MissingOnDisk:
		m.infoMsg = fmt.Sprintf("Blocked %s across all profiles (! not found)", val)
	case res.Domain == ruleDomainFolder:
		m.infoMsg = fmt.Sprintf("Blocked %s across all profiles (✓ exists)", val)
	default:
		m.infoMsg = fmt.Sprintf("Blocked env var %s across all profiles", val)
	}
	m.SyncFromState()
	if res.Domain == ruleDomainFolder {
		_ = m.list.SelectByID("folder:" + val)
	} else {
		_ = m.list.SelectByID("env:" + val)
	}
	m.syncListScroll()
}

const blockedHints = "a:+block folder  v:+block variable  e:edit  d:remove  u:undo  /:search  PgUp/PgDn:scroll"

func (m blockedModel) layoutParts(width, height int) (top []bodyBlock, body []bodyBlock, visH int) {
	maxW := max(width, 16)
	maxH := max(height, 4)
	m.syncHideCursors()

	top = append(top, bodyBlock{lines: renderHeadingBar(m.theme, "Always Blocked › All Profiles", maxW)})
	for _, sl := range wrapPathOrText("Folders and environment variables that AI agents can never access on any profile.", maxW, maxW) {
		top = append(top, bodyBlock{lines: []string{m.theme.Muted.Render(sl)}})
	}

	bFolder := m.theme.KeyBadge.Render("[+ Block Folder (a)]")
	bEnv := m.theme.KeyBadge.Render("[+ Block Variable (v)]")
	if m.theme.NoColor {
		bFolder = "[+ Block Folder (a)]"
		bEnv = "[+ Block Variable (v)]"
	}
	if zone.DefaultManager != nil {
		bFolder = zone.Mark(m.zonePrefix+"add-folder", bFolder)
		bEnv = zone.Mark(m.zonePrefix+"add-env", bEnv)
	}
	btns := []string{bFolder, bEnv}
	if ub := renderUndoButton(m.theme, m.zonePrefix, m.state.undoDescription()); ub != "" {
		btns = append(btns, ub)
	}
	for _, bl := range wrapButtons(btns, "  ", maxW) {
		top = append(top, bodyBlock{lines: []string{bl}})
	}

	top = append(top, renderStatusBannerBlocks(m.theme, m.errMsg, m.warnMsg, m.infoMsg, maxW)...)
	if maxH >= 26 {
		top = append(top, bodyBlock{lines: []string{""}})
	}

	footerH := len(renderKeyHintsWrapped(m.theme, blockedHints, maxW))
	topH := 0
	for _, tb := range top {
		topH += len(tb.lines)
	}
	if m.composer.Active() {
		maxSuggest := composerMaxSuggestRows(m.composer, m.theme, maxW, maxH, topH, footerH, 4)
		compBlocks := m.composer.RenderBlocks(m.theme, maxW, maxSuggest)
		top = append(top, compBlocks...)
		for _, cb := range compBlocks {
			topH += len(cb.lines)
		}
	}

	userCnt := 0
	if cfg := m.state.draftConfig(); cfg != nil {
		userCnt = len(cfg.NeverAllow) + len(cfg.NeverAllowEnv)
	}
	subTitle := fmt.Sprintf("Global Always-Blocked Rules (%d custom + 1 vault lock)", userCnt)
	if maxW < 56 {
		subTitle = "Global Always-Blocked Rules"
	}
	body = append(body, bodyBlock{lines: renderSubheadingBar(m.theme, subTitle, maxW)})
	body = append(body, renderWrappedListBlocks(m.list, m.theme, m.zonePrefix, maxW, false)...)

	visH = max(maxH-topH-footerH, 3)
	return top, body, visH
}

func (m blockedModel) View(width, height int) string {
	maxW := max(width, 16)
	maxH := max(height, 4)
	m.syncHideCursors()
	top, body, _ := m.layoutParts(maxW, maxH)
	return renderScrollableFrame(top, body, blockedHints, m.scroll, maxW, maxH, m.theme)
}

// presetsModel drives the Isolation Presets route (`shared/presets`).
type presetsModel struct {
	state          *dashboardState
	theme          tui.Theme
	list           tui.FilterList
	listScroll     scrollState
	rightScroll    scrollState
	panel          policyPanel
	focusRight     bool
	hideAllCursors bool
	selected       string
	errMsg         string
	warnMsg        string
	infoMsg        string
	zonePrefix     string
	width          int
	height         int
}

func newPresetsModel(state *dashboardState, theme tui.Theme) presetsModel {
	fl := tui.NewFilterList(theme, nil)
	fl.HideDescription = true
	fl.EmptyText = "(no isolation presets yet; press n to create)"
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

func (m *presetsModel) syncHideCursors() {
	m.list.HideCursor = m.hideAllCursors || m.focusRight
	m.panel.setHideCursor(m.hideAllCursors || !m.focusRight)
}

const presetsSideBySideMinW = 100

func (m *presetsModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	bodyH := max(m.height-7, 3)
	if m.width >= presetsSideBySideMinW {
		leftW, rightW := presetSplitWidths(m.width)
		m.list.SetSize(leftW, max(bodyH-1, 2))
		m.panel.SetSize(rightW, max(bodyH-5, 2))
	} else {
		m.list.SetSize(m.width, bodyH)
		m.panel.SetSize(m.width, max(bodyH-5, 2))
	}
}

func presetSplitWidths(totalW int) (leftW, rightW int) {
	leftW = min(max(totalW/4, 24), 34)
	rightW = max(totalW-leftW-3, 16)
	return leftW, rightW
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
		m.syncHideCursors()
		return true
	}
	if m.list.IsFiltering() || m.list.FilterValue() != "" {
		m.list.ClearFilter()
		return true
	}
	if m.focusRight {
		m.focusRight = false
		m.syncHideCursors()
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
	if name != m.selected {
		m.panel.composer.Close()
		m.panel.editOrig = nil
	}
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
	prevSelected := m.selected
	cfg := m.state.draftConfig()
	if cfg == nil {
		m.selected = ""
		m.list.SetItems(nil)
		m.panel.composer.Close()
		m.panel.editOrig = nil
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
	if m.selected != prevSelected {
		m.panel.composer.Close()
		m.panel.editOrig = nil
	}
	for i, it := range m.list.Items() {
		if it.ID == m.selected {
			m.list.SetCursor(i)
			break
		}
	}
	m.syncRightPanel()
	m.syncHideCursors()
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
		m.warnMsg, m.infoMsg = "", ""
		m.errMsg = fmt.Sprintf("cannot delete preset %q: used by %s", m.selected, strings.Join(users, ", "))
		return
	}
	target := m.selected
	if err := m.state.withUndo("Deleted isolation preset "+target, func() error {
		return m.state.mutateStage(func(draft *config.Config) error {
			delete(draft.Sandboxes, target)
			if len(draft.Sandboxes) == 0 {
				draft.Sandboxes = nil
			}
			return nil
		})
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.selected = ""
	m.focusRight = false
	m.errMsg, m.warnMsg = "", ""
	m.infoMsg = fmt.Sprintf("Deleted isolation preset %q (press u to undo)", target)
	m.SyncFromState()
}

func (m *presetsModel) toggleCleanEnvPosture() {
	if m.selected == "" {
		return
	}
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	if err := m.state.withUndo("Toggled clean environment posture on "+m.selected, func() error {
		return m.mutatePreset(m.selected, func(sp *config.SandboxPolicy) error {
			strict := sp.CleanEnv != nil && *sp.CleanEnv
			if strict {
				sp.CleanEnv = nil
			} else {
				t := true
				sp.CleanEnv = &t
			}
			return nil
		})
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg, m.warnMsg = "", ""
	m.SyncFromState()
}

func (m *presetsModel) removeSelectedRule() {
	if m.selected == "" {
		return
	}
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	info, errStr := m.panel.removeSelected("preset:"+m.selected, func(fn func(*config.SandboxPolicy) error) error {
		return m.mutatePreset(m.selected, fn)
	})
	if errStr != "" {
		m.errMsg = errStr
		return
	}
	if info != "" {
		m.infoMsg = fmt.Sprintf("%s from %s (press u to undo)", info, m.selected)
		m.SyncFromState()
		m.syncPresetRightScroll()
	}
}

func (m presetsModel) openAddComposer(polarity RulePolarity, writable bool) (presetsModel, tea.Cmd) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return m, nil
	}
	if m.selected == "" {
		m.errMsg = "create or select an isolation preset first"
		return m, nil
	}
	if m.panel.tab == AccessProtections {
		m.panel.tab = AccessFolders
	}
	m.focusRight = true
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	m.panel.openAddComposer(polarity, writable)
	m.syncHideCursors()
	return m, nil
}

func (m presetsModel) openEditComposer() (presetsModel, tea.Cmd) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return m, nil
	}
	if m.selected == "" {
		return m, nil
	}
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	if errStr := m.panel.openEditComposer(); errStr != "" {
		m.errMsg = errStr
		return m, nil
	}
	m.focusRight = true
	m.syncHideCursors()
	return m, nil
}

func (m *presetsModel) applyComposerResult(res ruleComposerResult) {
	if m.selected == "" {
		return
	}
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	info, warn, errStr, pol, write := m.panel.applyComposerResult(res, "preset:"+m.selected, func(fn func(*config.SandboxPolicy) error) error {
		return m.mutatePreset(m.selected, fn)
	})
	if errStr != "" {
		m.errMsg = errStr
		return
	}
	m.warnMsg = warn
	m.infoMsg = info
	m.SyncFromState()
	m.panel.selectRuleByValue(res.Domain, pol, write, strings.TrimSpace(res.Value))
	m.syncPresetRightScroll()
}

func (m *presetsModel) toggleSelectedFolderPerm() {
	if m.selected == "" {
		return
	}
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	newLabel, val, nowWrite, errStr := m.panel.toggleSelectedFolder(func(fn func(*config.SandboxPolicy) error) error {
		return m.mutatePreset(m.selected, fn)
	})
	if errStr != "" {
		m.errMsg = errStr
		return
	}
	if newLabel != "" {
		m.infoMsg = fmt.Sprintf("Updated %q -> %s", homepath.Tilde(val, m.state.homeDir), newLabel)
		m.SyncFromState()
		m.panel.selectRuleByValue(ruleDomainFolder, PolarityAllow, nowWrite, val)
		m.syncPresetRightScroll()
	}
}

func (m *presetsModel) performUndo() {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	desc, err := m.state.popUndo()
	if err != nil {
		m.errMsg = err.Error()
		return
	}
	if desc == "" {
		return
	}
	m.errMsg, m.warnMsg = "", ""
	m.infoMsg = "Undid: " + desc
	m.SyncFromState()
	m.syncPresetLeftScroll()
	m.syncPresetRightScroll()
}

func (m presetsModel) Update(msg tea.Msg) (presetsModel, tea.Cmd) {
	if m.focusRight && m.panel.composer.Active() {
		var res ruleComposerResult
		var cmd tea.Cmd
		m.panel.composer, res, cmd = m.panel.composer.Update(msg, m.state)
		if res.Submitted {
			m.applyComposerResult(res)
		} else if res.Closed {
			m.panel.editOrig = nil
		}
		m.syncHideCursors()
		return m, cmd
	}

	if m.focusRight && m.panel.tab == AccessProtections && m.panel.protSheet.IsEditing() {
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.panel.protSheet, cmd = m.panel.protSheet.Update(msg)
		if m.panel.protSheet.ErrMsg() == "" && m.state.stageRevision() != prevRev {
			m.errMsg, m.warnMsg = "", ""
			m.SyncFromState()
		}
		return m, cmd
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		if mw, isWheel := mm.(tea.MouseWheelMsg); isWheel && !m.IsCapturingInput() {
			if m.focusRight && m.panel.tab != AccessProtections {
				blocks := m.renderRightListBlocks(m.rightPanelWidth())
				total, _, _, _ := measureBlocks(blocks)
				visH := max(m.height-14, 4)
				switch mw.Button {
				case tea.MouseWheelUp:
					m.rightScroll.scrollBy(-2, total, visH)
				case tea.MouseWheelDown:
					m.rightScroll.scrollBy(2, total, visH)
				default:
				}
				return m, nil
			}
		}
		if !m.IsCapturingInput() {
			if idx, clicked := tui.ClickedSectionPill(m.panel.zonePrefix, int(accessTabCount), mm); clicked {
				m.panel.tab = AccessTab(idx)
				m.focusRight = true
				m.syncHideCursors()
				m.rightScroll.reset()
				return m, nil
			}
			if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if zone.Get(m.zonePrefix + "new").InBounds(mm) {
					m.state.requestModal(openNewPresetModalMsg{})
					return m, nil
				}
				if zone.Get(m.zonePrefix + "env-posture").InBounds(mm) {
					m.toggleCleanEnvPosture()
					return m, nil
				}
				if zone.Get(m.zonePrefix + "allow-rule").InBounds(mm) {
					return m.openAddComposer(PolarityAllow, false)
				}
				if zone.Get(m.zonePrefix + "block-rule").InBounds(mm) {
					return m.openAddComposer(PolarityBlock, false)
				}
				if zone.Get(m.zonePrefix + "undo").InBounds(mm) {
					m.performUndo()
					return m, nil
				}
				if idx, hit := clickedListBlockIndex(m.zonePrefix, len(m.list.FilteredItems()), mm); hit {
					m.focusRight = false
					m.syncHideCursors()
					m.list.SetCursor(idx)
					m.syncCursorPreset()
					return m, nil
				}
				switch m.panel.tab {
				case AccessFolders:
					if idx, hit := clickedListBlockIndex(m.panel.zonePrefix, len(m.panel.folderList.FilteredItems()), mm); hit {
						m.focusRight = true
						m.syncHideCursors()
						m.panel.folderList.SetCursor(idx)
						m.syncPresetRightScroll()
						return m, nil
					}
				case AccessEnv:
					if idx, hit := clickedListBlockIndex(m.panel.zonePrefix, len(m.panel.envList.FilteredItems()), mm); hit {
						m.focusRight = true
						m.syncHideCursors()
						m.panel.envList.SetCursor(idx)
						m.syncPresetRightScroll()
						return m, nil
					}
				case AccessProtections, accessTabCount:
				}
				if zone.Get(m.zonePrefix + "left").InBounds(mm) {
					m.focusRight = false
					m.syncHideCursors()
					var cmd tea.Cmd
					m.list, _, cmd = m.list.Update(mm)
					m.syncCursorPreset()
					return m, cmd
				}
				if zone.Get(m.zonePrefix + "right").InBounds(mm) {
					m.focusRight = true
					m.syncHideCursors()
				}
			}
		}
		if m.focusRight {
			switch m.panel.tab {
			case AccessFolders:
				var cmd tea.Cmd
				m.panel.folderList, _, cmd = m.panel.folderList.Update(mm)
				m.syncPresetRightScroll()
				return m, cmd
			case AccessEnv:
				var cmd tea.Cmd
				m.panel.envList, _, cmd = m.panel.envList.Update(mm)
				m.syncPresetRightScroll()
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
			m.syncPresetRightScroll()
			return m, cmd
		}
		if m.focusRight && m.panel.tab == AccessEnv && m.panel.envList.IsFiltering() {
			var cmd tea.Cmd
			m.panel.envList, _, cmd = m.panel.envList.Update(msg)
			m.syncPresetRightScroll()
			return m, cmd
		}
		return m, nil
	}

	if !m.focusRight {
		if !m.list.IsFiltering() {
			switch km.String() {
			case "enter", "l", "right":
				if m.selected != "" {
					m.focusRight = true
					m.syncHideCursors()
					m.rightScroll.reset()
				}
				return m, nil
			case "n", "+":
				m.state.requestModal(openNewPresetModalMsg{})
				return m, nil
			case "e", "r":
				if m.selected != "" {
					m.state.requestModal(openNewPresetModalMsg{renameTarget: m.selected})
				}
				return m, nil
			case "D":
				m.deleteSelectedPreset()
				return m, nil
			case "u":
				m.performUndo()
				return m, nil
			case "[":
				m.panel.tab = (m.panel.tab - 1 + accessTabCount) % accessTabCount
				m.rightScroll.reset()
				return m, nil
			case "]":
				m.panel.tab = (m.panel.tab + 1) % accessTabCount
				m.rightScroll.reset()
				return m, nil
			}
		}
		var cmd tea.Cmd
		m.list, _, cmd = m.list.Update(km)
		m.syncCursorPreset()
		m.syncPresetLeftScroll()
		return m, cmd
	}

	if !m.panel.IsCapturingInput() {
		switch km.String() {
		case "h":
			if m.panel.tab != AccessProtections || !isSheetCycleRow(m.panel.protSheet) {
				m.focusRight = false
				m.syncHideCursors()
				return m, nil
			}
		case "[":
			m.panel.tab = (m.panel.tab - 1 + accessTabCount) % accessTabCount
			m.rightScroll.reset()
			return m, nil
		case "]":
			m.panel.tab = (m.panel.tab + 1) % accessTabCount
			m.rightScroll.reset()
			return m, nil
		case "C":
			m.toggleCleanEnvPosture()
			return m, nil
		case "u":
			m.performUndo()
			return m, nil
		case " ", "space":
			if m.panel.tab == AccessFolders {
				m.toggleSelectedFolderPerm()
				return m, nil
			}
		case "e", "enter":
			if m.panel.tab != AccessProtections {
				return m.openEditComposer()
			}
		case "a":
			if m.panel.tab != AccessProtections {
				return m.openAddComposer(PolarityAllow, false)
			}
		case "A":
			if m.panel.tab == AccessFolders {
				return m.openAddComposer(PolarityAllow, true)
			}
		case "x":
			if m.panel.tab != AccessProtections {
				return m.openAddComposer(PolarityBlock, false)
			}
		case "d", "backspace", "delete":
			if m.panel.tab != AccessProtections {
				m.removeSelectedRule()
				return m, nil
			}
		case "pgup", "ctrl+u":
			if m.panel.tab != AccessProtections {
				blocks := m.renderRightListBlocks(m.rightPanelWidth())
				total, _, _, _ := measureBlocks(blocks)
				visH := max(m.height-14, 4)
				m.rightScroll.scrollBy(-max(visH/2, 2), total, visH)
				return m, nil
			}
		case "pgdown", "ctrl+d":
			if m.panel.tab != AccessProtections {
				blocks := m.renderRightListBlocks(m.rightPanelWidth())
				total, _, _, _ := measureBlocks(blocks)
				visH := max(m.height-14, 4)
				m.rightScroll.scrollBy(max(visH/2, 2), total, visH)
				return m, nil
			}
		}
	}

	switch m.panel.tab {
	case AccessFolders:
		var cmd tea.Cmd
		m.panel.folderList, _, cmd = m.panel.folderList.Update(km)
		m.syncPresetRightScroll()
		return m, cmd
	case AccessEnv:
		var cmd tea.Cmd
		m.panel.envList, _, cmd = m.panel.envList.Update(km)
		m.syncPresetRightScroll()
		return m, cmd
	case AccessProtections:
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.panel.protSheet, cmd = m.panel.protSheet.Update(km)
		if m.panel.protSheet.ErrMsg() == "" && m.state.stageRevision() != prevRev {
			m.errMsg, m.warnMsg = "", ""
			m.SyncFromState()
		}
		return m, cmd
	case accessTabCount:
	}
	return m, nil
}

const (
	presetsLeftHints        = "Enter/l:edit rules  e/r:rename  n:+new preset  D:delete  u:undo  /:search"
	presetsRightHints       = "a:+allow  A:+write  x:+block  e:edit  Space:RO/RW  d:remove  u:undo  C:clean-env  [/]:sub-tab  h/Esc:presets list"
	presetsProtectionsHints = "Space:toggle  ←/→:cycle  e/Enter:edit  u:undo  [/]:sub-tab  h/Esc:presets list"
)

func (m presetsModel) footerHints() string {
	if !m.focusRight {
		return presetsLeftHints
	}
	if m.panel.tab == AccessProtections {
		return presetsProtectionsHints
	}
	return presetsRightHints
}

func (m presetsModel) rightPanelWidth() int {
	maxW := max(m.width, 16)
	if maxW >= presetsSideBySideMinW {
		_, rightW := presetSplitWidths(maxW)
		return rightW
	}
	return maxW
}

func (m *presetsModel) syncPresetLeftScroll() {
	maxW := max(m.width, 16)
	leftW := maxW
	if maxW >= presetsSideBySideMinW {
		leftW, _ = presetSplitWidths(maxW)
	}
	blocks := renderWrappedListBlocks(m.list, m.theme, m.zonePrefix, leftW, false)
	m.listScroll.syncCursor(blocks, max(m.height-10, 4))
}

func (m *presetsModel) syncPresetRightScroll() {
	rw := m.rightPanelWidth()
	blocks := m.renderRightListBlocks(rw)
	m.rightScroll.syncCursor(blocks, max(m.height-14, 4))
}

func (m presetsModel) renderRightListBlocks(rw int) []bodyBlock {
	switch m.panel.tab {
	case AccessFolders:
		return renderWrappedListBlocks(m.panel.folderList, m.theme, m.panel.zonePrefix, rw, false)
	case AccessEnv:
		return renderWrappedListBlocks(m.panel.envList, m.theme, m.panel.zonePrefix, rw, false)
	case AccessProtections, accessTabCount:
		return nil
	default:
		return nil
	}
}

func (m presetsModel) View(width, height int) string {
	maxW := max(width, 16)
	maxH := max(height, 4)
	m.syncHideCursors()
	cfg := m.state.draftConfig()

	var top []bodyBlock
	top = append(top, bodyBlock{lines: renderHeadingBar(m.theme, "Isolation Presets › Reusable across profiles", maxW)})

	newBtn := m.theme.KeyBadge.Render("[+ New Preset (n)]")
	if m.theme.NoColor {
		newBtn = "[+ New Preset (n)]"
	}
	sub := "Shared folder & environment isolation templates that any profile can select."
	if lipgloss.Width(sub)+2+lipgloss.Width(newBtn) <= maxW {
		if zone.DefaultManager != nil {
			newBtn = zone.Mark(m.zonePrefix+"new", newBtn)
		}
		top = append(top, bodyBlock{lines: []string{joinLR(m.theme.Muted.Render(sub), newBtn, maxW)}})
	} else {
		for _, wl := range wrapPathOrText(sub, maxW, maxW) {
			top = append(top, bodyBlock{lines: []string{m.theme.Muted.Render(wl)}})
		}
		top = append(top, bodyBlock{lines: []string{tui.Truncate(newBtn, maxW)}, zoneID: m.zonePrefix + "new"})
	}

	top = append(top, renderStatusBannerBlocks(m.theme, m.errMsg, m.warnMsg, m.infoMsg, maxW)...)
	if maxH >= 26 {
		top = append(top, bodyBlock{lines: []string{""}})
	}

	rawHints := m.footerHints()
	footerLines := renderKeyHintsWrapped(m.theme, rawHints, maxW)

	topH := 0
	for _, tb := range top {
		topH += len(tb.lines)
	}
	availH := max(maxH-topH-len(footerLines), 3)

	renderRightHeader := func(rw int) (rLines []string, okPreset bool) {
		if cfg == nil || m.selected == "" {
			return []string{m.theme.Muted.Render("No presets configured. Press n to create one.")}, false
		}
		pol, exists := cfg.Sandboxes[m.selected]
		if !exists {
			return []string{m.theme.Muted.Render("Select a preset on the left.")}, false
		}
		users := sandboxPresetUsers(cfg, m.selected)
		usedBy := "unused"
		if len(users) > 0 {
			usedBy = strings.Join(users, ", ")
		}
		for _, tl := range wrapPathOrText("Used by: "+usedBy, rw, rw) {
			rLines = append(rLines, m.theme.Title.Render(tl))
		}
		cleanStrict := pol.CleanEnv != nil && *pol.CleanEnv
		envLabel := "Environment: Normal vars passed (secrets hidden)"
		if cleanStrict {
			envLabel = "Environment: Blocked by default (strict)"
		}
		envRaw := "[" + envLabel + " (C)]"
		if lipgloss.Width(envRaw) > rw {
			shortLbl := "Env: Normal vars passed (no secrets)"
			if cleanStrict {
				shortLbl = "Env: Blocked by default (strict)"
			}
			envRaw = "[" + shortLbl + " (C)]"
		}
		var envLines []string
		for _, el := range wrapPathOrText(envRaw, rw, max(rw-2, 4)) {
			if m.theme.NoColor {
				envLines = append(envLines, el)
			} else {
				envLines = append(envLines, m.theme.KeyBadge.Render(el))
			}
		}
		if zone.DefaultManager != nil && len(envLines) > 0 {
			envLines[0] = zone.Mark(m.zonePrefix+"env-posture", envLines[0])
		}
		rLines = append(rLines, envLines...)

		folderCnt, envCnt := m.panel.counts()
		rLines = append(rLines, tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
			ZonePrefix:   m.panel.zonePrefix,
			Names:        []string{fmt.Sprintf("Folders (%d)", folderCnt), fmt.Sprintf("Env (%d)", envCnt), "Protections"},
			CompactNames: []string{"Dir", "Env", "Prot"},
			Active:       int(m.panel.tab),
			Hints:        []string{"([/])"},
		}, rw))
		var btns []string
		if m.panel.tab != AccessProtections {
			var allowTxt, blockTxt string
			if m.panel.tab == AccessFolders {
				allowTxt = "[+ Allow Folder (a)]"
				blockTxt = "[+ Block Folder (x)]"
			} else {
				allowTxt = "[+ Allow Variable (a)]"
				blockTxt = "[+ Block Variable (x)]"
			}
			b1, b2 := allowTxt, blockTxt
			if !m.theme.NoColor {
				b1 = m.theme.KeyBadge.Render(allowTxt)
				b2 = m.theme.StatusErr.Render(blockTxt)
			}
			if zone.DefaultManager != nil {
				b1 = zone.Mark(m.zonePrefix+"allow-rule", b1)
				b2 = zone.Mark(m.zonePrefix+"block-rule", b2)
			}
			btns = append(btns, b1, b2)
		}
		if ub := renderUndoButton(m.theme, m.zonePrefix, m.state.undoDescription()); ub != "" {
			btns = append(btns, ub)
		}
		if len(btns) > 0 {
			rLines = append(rLines, wrapButtons(btns, " ", rw)...)
		}
		return rLines, true
	}

	renderRightSplitPane := func(rw, paneH int) []string {
		rightTitle := nonEmpty(m.selected, "Preset Rules")
		rSubHdr := tui.RenderSubheadingWithRight(m.theme, rightTitle, "", rw)
		bodyBudget := max(paneH-len(rSubHdr), 1)
		rHdr, okPreset := renderRightHeader(rw)
		if !okPreset {
			lines := make([]string, 0, len(rSubHdr)+len(rHdr))
			lines = append(lines, rSubHdr...)
			lines = append(lines, rHdr...)
			if len(lines) > paneH {
				lines = lines[:paneH]
			}
			return lines
		}
		if len(rHdr) >= bodyBudget {
			lines := make([]string, 0, len(rSubHdr)+bodyBudget)
			lines = append(lines, rSubHdr...)
			lines = append(lines, rHdr[:bodyBudget]...)
			return lines
		}
		if m.panel.tab == AccessProtections {
			listH := max(bodyBudget-len(rHdr), 2)
			sheetLines := strings.Split(m.panel.protSheet.View(rw, listH), "\n")
			lines := make([]string, 0, len(rSubHdr)+len(rHdr)+len(sheetLines))
			lines = append(lines, rSubHdr...)
			lines = append(lines, rHdr...)
			lines = append(lines, sheetLines...)
			if len(lines) > paneH {
				lines = lines[:paneH]
			}
			return lines
		}
		var compLines []string
		if m.focusRight && m.panel.composer.Active() {
			maxSuggest := composerMaxSuggestRows(m.panel.composer, m.theme, rw, paneH, len(rSubHdr)+len(rHdr), 0, 3)
			for _, cb := range m.panel.composer.RenderBlocks(m.theme, rw, maxSuggest) {
				compLines = append(compLines, markVisibleBlock(cb.zoneID, cb.lines)...)
			}
		}
		listH := max(bodyBudget-len(rHdr)-len(compLines), 2)
		blocks := m.renderRightListBlocks(rw)
		total, selStart, selEnd, hasSel := measureBlocks(blocks)
		off := min(max(m.rightScroll.offset, 0), max(total-listH, 0))
		if !m.rightScroll.manualScroll && hasSel {
			off = ensureRangeOffsetBlocks(blocks, off, selStart, selEnd, total, listH)
		}
		rBadge := formatScrollBadge(m.theme, off, listH, total)
		rSubHdr = tui.RenderSubheadingWithRight(m.theme, rightTitle, rBadge, rw)
		listH = max(paneH-len(rSubHdr)-len(rHdr)-len(compLines), 2)
		off = min(max(m.rightScroll.offset, 0), max(total-listH, 0))
		if !m.rightScroll.manualScroll && hasSel {
			off = ensureRangeOffsetBlocks(blocks, off, selStart, selEnd, total, listH)
		}
		rSubHdr = tui.RenderSubheadingWithRight(m.theme, rightTitle, formatScrollBadge(m.theme, off, listH, total), rw)
		lines := make([]string, 0, paneH)
		lines = append(lines, rSubHdr...)
		lines = append(lines, rHdr...)
		lines = append(lines, compLines...)
		lines = append(lines, sliceAndMarkBlocks(blocks, off, listH)...)
		if len(lines) > paneH {
			lines = lines[:paneH]
		}
		return lines
	}

	switch {
	case maxW >= presetsSideBySideMinW && availH >= 10:
		leftW, rightW := presetSplitWidths(maxW)
		paneH := max(availH, 2)

		leftBlocks := renderWrappedListBlocks(m.list, m.theme, m.zonePrefix, leftW, false)
		lTotal, lSelStart, lSelEnd, lHasSel := measureBlocks(leftBlocks)
		lHdr := tui.RenderSubheadingWithRight(m.theme, "Presets", "", leftW)
		leftVisH := max(paneH-len(lHdr), 1)
		lOff := min(max(m.listScroll.offset, 0), max(lTotal-leftVisH, 0))
		if !m.listScroll.manualScroll && lHasSel {
			lOff = ensureRangeOffsetBlocks(leftBlocks, lOff, lSelStart, lSelEnd, lTotal, leftVisH)
		}
		lBadge := formatScrollBadge(m.theme, lOff, leftVisH, lTotal)
		lHdr = tui.RenderSubheadingWithRight(m.theme, "Presets", lBadge, leftW)
		if newVisH := max(paneH-len(lHdr), 1); newVisH != leftVisH {
			leftVisH = newVisH
			lOff = min(max(m.listScroll.offset, 0), max(lTotal-leftVisH, 0))
			if !m.listScroll.manualScroll && lHasSel {
				lOff = ensureRangeOffsetBlocks(leftBlocks, lOff, lSelStart, lSelEnd, lTotal, leftVisH)
			}
			lHdr = tui.RenderSubheadingWithRight(m.theme, "Presets", formatScrollBadge(m.theme, lOff, leftVisH, lTotal), leftW)
		}
		leftLines := make([]string, 0, paneH)
		leftLines = append(leftLines, lHdr...)
		leftLines = append(leftLines, sliceAndMarkBlocks(leftBlocks, lOff, leftVisH)...)
		for i := range leftLines {
			if lipgloss.Width(leftLines[i]) > leftW {
				leftLines[i] = tui.Truncate(leftLines[i], leftW)
			}
		}

		rightLines := renderRightSplitPane(rightW, paneH)
		for i := range rightLines {
			if lipgloss.Width(rightLines[i]) > rightW {
				rightLines[i] = tui.Truncate(rightLines[i], rightW)
			}
		}

		if zone.DefaultManager != nil {
			if len(leftLines) > 0 {
				leftLines = strings.Split(zone.Mark(m.zonePrefix+"left", strings.Join(leftLines, "\n")), "\n")
			}
			if len(rightLines) > 0 {
				rightLines = strings.Split(zone.Mark(m.zonePrefix+"right", strings.Join(rightLines, "\n")), "\n")
			}
		}
		var out []string
		for _, tb := range top {
			out = append(out, markVisibleBlock(tb.zoneID, tb.lines)...)
		}
		out = append(out, tui.RenderSplitPane(m.theme, leftLines, rightLines, leftW, rightW, paneH)...)
		for len(out) < maxH-len(footerLines) {
			out = append(out, "")
		}
		out = append(out, footerLines...)
		if len(out) > maxH {
			out = out[:maxH]
		}
		return strings.Join(out, "\n")

	case !m.focusRight:
		var body []bodyBlock
		body = append(body, bodyBlock{lines: renderSubheadingBar(m.theme, "Isolation Presets", maxW)})
		body = append(body, renderWrappedListBlocks(m.list, m.theme, m.zonePrefix, maxW, false)...)
		if cfg != nil && m.selected != "" {
			body = append(body, bodyBlock{lines: []string{""}})
			body = append(body, bodyBlock{lines: renderSubheadingBar(m.theme, "Selected: "+m.selected, maxW)})
			users := sandboxPresetUsers(cfg, m.selected)
			usedBy := "unused"
			if len(users) > 0 {
				usedBy = strings.Join(users, ", ")
			}
			for _, ul := range wrapPathOrText("Used by: "+usedBy+" (press Enter to edit rules)", maxW, maxW) {
				body = append(body, bodyBlock{lines: []string{m.theme.Muted.Render(ul)}})
			}
		}
		return renderScrollableFrame(top, body, presetsLeftHints, m.listScroll, maxW, maxH, m.theme)

	default:
		var body []bodyBlock
		body = append(body, bodyBlock{lines: renderSubheadingBar(m.theme, "Preset Rules › "+nonEmpty(m.selected, "Preset"), maxW)})
		rHdr, okPreset := renderRightHeader(maxW)
		if !okPreset {
			body = append(body, bodyBlock{lines: rHdr})
			return renderScrollableFrame(top, body, rawHints, m.rightScroll, maxW, maxH, m.theme)
		}
		for _, hl := range rHdr {
			top = append(top, bodyBlock{lines: []string{hl}})
		}
		if m.panel.tab == AccessProtections {
			var out []string
			for _, tb := range top {
				out = append(out, markVisibleBlock(tb.zoneID, tb.lines)...)
			}
			remH := max(maxH-len(out)-len(footerLines), 3)
			if sheetOut := m.panel.protSheet.View(maxW, remH); sheetOut != "" {
				out = append(out, strings.Split(sheetOut, "\n")...)
			}
			for len(out) < maxH-len(footerLines) {
				out = append(out, "")
			}
			out = append(out, footerLines...)
			if len(out) > maxH {
				out = out[:maxH]
			}
			return strings.Join(out, "\n")
		}
		if m.panel.composer.Active() {
			combinedTopH := 0
			for _, tb := range top {
				combinedTopH += len(tb.lines)
			}
			maxSuggest := composerMaxSuggestRows(m.panel.composer, m.theme, maxW, maxH, combinedTopH, len(footerLines), 4)
			top = append(top, m.panel.composer.RenderBlocks(m.theme, maxW, maxSuggest)...)
		}
		body = append(body, m.renderRightListBlocks(maxW)...)
		return renderScrollableFrame(top, body, rawHints, m.rightScroll, maxW, maxH, m.theme)
	}
}
