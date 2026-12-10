package dashboard

import (
	"fmt"
	"maps"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

const (
	approvalUnset      = "Use global default"
	approvalStandard   = "Ask before risky actions"
	approvalAutonomous = "Autonomous (auto-approve)"
)

type generalModel struct {
	state         *dashboardState
	theme         tui.Theme
	sheet         tui.PropertySheet
	ruleList      tui.FilterList
	focusRules    bool
	lastProfile   string
	scroll        scrollState
	matchTestText string
	errMsg        string
	infoMsg       string
	zonePrefix    string
	width         int
	height        int
}

func newGeneralModel(state *dashboardState, theme tui.Theme) generalModel {
	fl := tui.NewFilterList(theme, nil)
	fl.EmptyText = "(no auto-switch rules yet; press a for Folder Rule or g for Git Repo Rule)"
	fl.HideDescription = true
	ps := tui.NewPropertySheet(theme)
	ps.Wrap = true
	return generalModel{
		state:      state,
		theme:      theme,
		sheet:      ps,
		ruleList:   fl,
		zonePrefix: "gen-",
		width:      76,
		height:     18,
	}
}

func (m *generalModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	m.ruleList.SetSize(m.width, max(m.height-12, 3))
}

func (m generalModel) IsCapturingInput() bool {
	return m.sheet.IsEditing() || m.ruleList.IsFiltering()
}

func (m generalModel) SelectorFocused() bool {
	return false
}

func (m *generalModel) HandleEsc() bool {
	if m.sheet.IsEditing() {
		var cmd tea.Cmd
		m.sheet, cmd = m.sheet.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		_ = cmd
		return true
	}
	if m.ruleList.IsFiltering() || m.ruleList.FilterValue() != "" {
		m.ruleList.ClearFilter()
		return true
	}
	if m.focusRules {
		m.focusRules = false
		return true
	}
	return false
}

func (m *generalModel) SyncFromState(activeProfile string) {
	if m.lastProfile != "" && activeProfile != m.lastProfile {
		m.errMsg = ""
		m.infoMsg = ""
		m.matchTestText = ""
		m.focusRules = false
		m.sheet.ClearErr()
		m.scroll.reset()
	}
	m.lastProfile = activeProfile
	m.sheet.SetPathContext(m.state.homeDir, m.state.cwd)
	cfg := m.state.draftConfig()
	if cfg == nil || activeProfile == "" {
		m.sheet.SetRows(nil)
		m.ruleList.SetItems(nil)
		return
	}
	ctx, ok := cfg.Contexts[activeProfile]
	if !ok {
		m.sheet.SetRows(nil)
		m.ruleList.SetItems(nil)
		return
	}

	ro := m.state.isReadOnly()
	isDefault := cfg.DefaultContext == activeProfile
	isBuiltInDefault := config.IsDefaultProfile(activeProfile)

	dirBadge := ""
	folderVal := ctx.Profile
	if isBuiltInDefault {
		dirBadge = "locked"
		if folderVal == "" {
			folderVal = "built-in default"
		}
	}

	defVal := "No (press Enter to set default)"
	defBadge := ""
	if isDefault {
		defVal = "Yes"
		defBadge = "★ Default"
	}

	rows := []tui.PropertyRow{
		{
			ID:       "gen-agent",
			Kind:     tui.RowCycle,
			Label:    "AI Agent",
			Value:    nonEmpty(ctx.Agent, "claude"),
			Options:  knownHarnessOptions(cfg, ctx.Agent),
			ReadOnly: ro,
			OnCycle: func(val string) error {
				return m.state.mutateStage(func(draft *config.Config) error {
					c, exists := draft.Contexts[activeProfile]
					if !exists {
						return fmt.Errorf("profile %q not found", activeProfile)
					}
					c.Agent = val
					if draft.Agents == nil {
						draft.Agents = map[string]config.AgentDef{}
					}
					if _, hasAgent := draft.Agents[val]; !hasAgent {
						draft.Agents[val] = config.AgentDef{Binary: val}
					}
					draft.Contexts[activeProfile] = c
					return nil
				})
			},
		},
		{
			ID:          "gen-folder",
			Kind:        tui.RowText,
			Label:       "Settings Folder Name",
			Value:       folderVal,
			Badge:       dirBadge,
			Placeholder: activeProfile + " (empty uses default)",
			ReadOnly:    ro || isBuiltInDefault,
			OnSubmit: func(val string) error {
				trimmed := strings.TrimSpace(val)
				if err := config.ValidateConfigDirName(trimmed); err != nil {
					return err
				}
				return m.state.mutateProfile(activeProfile, func(c *config.Context) error {
					c.Profile = trimmed
					return nil
				})
			},
		},
		{
			ID:       "gen-approval",
			Kind:     tui.RowCycle,
			Label:    "Approval Mode",
			Value:    approvalModeLabel(ctx.Yolo),
			Options:  []string{approvalUnset, approvalStandard, approvalAutonomous},
			ReadOnly: ro,
			OnCycle: func(val string) error {
				return m.state.mutateProfile(activeProfile, func(c *config.Context) error {
					switch val {
					case approvalAutonomous:
						t := true
						c.Yolo = &t
					case approvalStandard:
						f := false
						c.Yolo = &f
					default:
						c.Yolo = nil
					}
					return nil
				})
			},
		},
		{
			ID:       "gen-default",
			Kind:     tui.RowAction,
			Label:    "Default Profile",
			Value:    defVal,
			Badge:    defBadge,
			ReadOnly: ro || isDefault,
			OnAction: func() tea.Cmd {
				return m.setDefaultProfile(activeProfile)
			},
		},
	}
	m.sheet.SetRows(rows)

	ruleItems := make([]tui.ListItem, 0, len(ctx.Match))
	for i, r := range ctx.Match {
		kind := "Folder"
		val := homepath.Tilde(r.Path, m.state.homeDir)
		if r.Remote != "" {
			kind = "Git Repo"
			val = r.Remote
			if r.RemoteName != "" && r.RemoteName != "origin" {
				val += " (" + r.RemoteName + ")"
			}
		}
		ruleItems = append(ruleItems, tui.ListItem{
			ID:    fmt.Sprintf("%d", i),
			Title: val,
			Badge: kind,
		})
	}
	m.ruleList.SetItems(ruleItems)
	if len(ruleItems) == 0 {
		m.focusRules = false
	}
	m.sheet.HideCursor = m.focusRules
	m.ruleList.HideCursor = !m.focusRules
}

func (m *generalModel) setDefaultProfile(activeProfile string) tea.Cmd {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return nil
	}
	if err := m.state.mutateStage(func(draft *config.Config) error {
		if _, ok := draft.Contexts[activeProfile]; !ok {
			return fmt.Errorf("profile %q not found", activeProfile)
		}
		draft.DefaultContext = activeProfile
		return nil
	}); err != nil {
		m.errMsg = err.Error()
		return nil
	}
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Set %q as default profile", activeProfile)
	m.SyncFromState(activeProfile)
	return nil
}

func (m *generalModel) removeSelectedRule(activeProfile string) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	it, ok := m.ruleList.SelectedItem()
	if !ok {
		return
	}
	var idx int
	if _, err := fmt.Sscanf(it.ID, "%d", &idx); err != nil {
		return
	}
	if err := m.state.mutateProfile(activeProfile, func(c *config.Context) error {
		if idx < 0 || idx >= len(c.Match) {
			return nil
		}
		c.Match = append(slices.Clone(c.Match[:idx]), c.Match[idx+1:]...)
		return nil
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.infoMsg = "Removed auto-switch rule"
	m.SyncFromState(activeProfile)
}

func (m *generalModel) runMatchTest() {
	cfg := m.state.draftConfig()
	if cfg == nil {
		return
	}
	rc, err := aidectx.Resolve(cfg, m.state.cwd, aidectx.GitRemotes(m.state.cwd))
	dir := homepath.Tilde(m.state.cwd, m.state.homeDir)
	if err != nil {
		m.matchTestText = fmt.Sprintf("Test Current Folder (%s): error — %v", dir, err)
		return
	}
	m.matchTestText = fmt.Sprintf("Current folder %s activates profile %q (%s)", dir, rc.Name, rc.MatchReason)
}

func (m generalModel) Update(msg tea.Msg, activeProfile string) (generalModel, tea.Cmd) {
	if m.sheet.IsEditing() {
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.sheet, cmd = m.sheet.Update(msg)
		if m.sheet.ErrMsg() == "" && m.state.stageRevision() != prevRev {
			m.errMsg = ""
			m.SyncFromState(activeProfile)
		}
		_, bodyBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
		m.scroll.syncCursor(bodyBlocks, visH)
		return m, cmd
	}

	if mw, ok := msg.(tea.MouseWheelMsg); ok {
		_, bodyBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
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

	if mm, ok := msg.(tea.MouseMsg); ok {
		mc, isClick := mm.(tea.MouseClickMsg)
		if isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
			if zone.Get(m.zonePrefix + "add-folder").InBounds(mm) {
				m.state.requestModal(openMatchModalMsg{isGit: false, editIdx: -1})
				return m, nil
			}
			if zone.Get(m.zonePrefix + "add-git").InBounds(mm) {
				m.state.requestModal(openMatchModalMsg{isGit: true, editIdx: -1})
				return m, nil
			}
			if zone.Get(m.zonePrefix + "test-cwd").InBounds(mm) {
				m.runMatchTest()
				return m, nil
			}
			if idx, hit := clickedListBlockIndex(m.zonePrefix+"item-", len(m.ruleList.FilteredItems()), mm); hit {
				m.focusRules = true
				m.sheet.HideCursor = true
				m.ruleList.HideCursor = false
				m.ruleList.SetCursor(idx)
				m.scroll.follow()
				return m, nil
			}
		}
		if m.focusRules {
			var cmd tea.Cmd
			m.ruleList, _, cmd = m.ruleList.Update(mm)
			return m, cmd
		}
		var cmd tea.Cmd
		m.sheet, cmd = m.sheet.Update(mm)
		return m, cmd
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.ruleList.IsFiltering() {
			var cmd tea.Cmd
			m.ruleList, _, cmd = m.ruleList.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	if !m.ruleList.IsFiltering() {
		switch km.String() {
		case "a":
			m.state.requestModal(openMatchModalMsg{isGit: false, editIdx: -1})
			return m, nil
		case "g":
			m.state.requestModal(openMatchModalMsg{isGit: true, editIdx: -1})
			return m, nil
		case "t":
			m.runMatchTest()
			return m, nil
		case "e", "enter":
			if m.focusRules {
				m.editSelectedRule(activeProfile)
				return m, nil
			}
		case "d", "backspace", "delete":
			if m.focusRules {
				m.removeSelectedRule(activeProfile)
				return m, nil
			}
		case "[", "]":
			if len(m.ruleList.FilteredItems()) > 0 || m.focusRules {
				m.focusRules = !m.focusRules
				m.sheet.HideCursor = m.focusRules
				m.ruleList.HideCursor = !m.focusRules
				_, bodyBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
				m.scroll.syncCursor(bodyBlocks, visH)
			}
			return m, nil
		case "pgup", "ctrl+u":
			_, bodyBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
			total, _, _, _ := measureBlocks(bodyBlocks)
			m.scroll.scrollBy(-max(visH/2, 2), total, visH)
			return m, nil
		case "pgdown", "ctrl+d":
			_, bodyBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
			total, _, _, _ := measureBlocks(bodyBlocks)
			m.scroll.scrollBy(max(visH/2, 2), total, visH)
			return m, nil
		}
	}

	if m.focusRules {
		if !m.ruleList.IsFiltering() && (km.String() == "k" || km.String() == "up") && m.ruleList.Cursor() == 0 {
			m.focusRules = false
			m.sheet.HideCursor = false
			m.ruleList.HideCursor = true
			_, bodyBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
			m.scroll.syncCursor(bodyBlocks, visH)
			return m, nil
		}
		var cmd tea.Cmd
		m.ruleList, _, cmd = m.ruleList.Update(km)
		_, bodyBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
		m.scroll.syncCursor(bodyBlocks, visH)
		return m, cmd
	}

	if (km.String() == "j" || km.String() == "down") && m.sheet.Cursor() >= len(m.sheet.Rows())-1 && len(m.ruleList.FilteredItems()) > 0 {
		m.focusRules = true
		m.sheet.HideCursor = true
		m.ruleList.HideCursor = false
		m.ruleList.SetCursor(0)
		_, bodyBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
		m.scroll.syncCursor(bodyBlocks, visH)
		return m, nil
	}

	prevRev := m.state.stageRevision()
	var cmd tea.Cmd
	m.sheet, cmd = m.sheet.Update(km)
	if m.sheet.ErrMsg() == "" && m.state.stageRevision() != prevRev {
		m.errMsg = ""
		m.SyncFromState(activeProfile)
	}
	_, bodyBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
	m.scroll.syncCursor(bodyBlocks, visH)
	return m, cmd
}

func (m *generalModel) editSelectedRule(activeProfile string) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	it, ok := m.ruleList.SelectedItem()
	if !ok {
		return
	}
	var idx int
	if _, err := fmt.Sscanf(it.ID, "%d", &idx); err != nil {
		return
	}
	cfg := m.state.draftConfig()
	if cfg == nil {
		return
	}
	ctx, ok := cfg.Contexts[activeProfile]
	if !ok || idx < 0 || idx >= len(ctx.Match) {
		return
	}
	r := ctx.Match[idx]
	if r.Remote != "" {
		m.state.requestModal(openMatchModalMsg{isGit: true, editIdx: idx, initial: r.Remote})
		return
	}
	m.state.requestModal(openMatchModalMsg{isGit: false, editIdx: idx, initial: homepath.Tilde(r.Path, m.state.homeDir)})
}

const (
	generalHints      = "←/→:cycle  e/Enter:edit  a:+folder  g:+git repo  t:test CWD  [/]:section  PgUp/PgDn:scroll"
	generalRulesHints = "e/Enter:edit  d:remove  /:filter  a:+folder  g:+git repo  t:test CWD  [/]:section  PgUp/PgDn:scroll"
)

func (m generalModel) footerHints() string {
	if m.focusRules {
		return generalRulesHints
	}
	return generalHints
}

func (m generalModel) layoutParts(activeProfile string, width, height int) (top []bodyBlock, body []bodyBlock, visH int) {
	maxW := max(width, 16)
	maxH := max(height, 4)
	m.sheet.HideCursor = m.sheet.HideCursor || m.focusRules
	m.ruleList.HideCursor = m.ruleList.HideCursor || !m.focusRules

	top = append(top, bodyBlock{lines: renderHeadingBar(m.theme, "General & Auto-Switch › "+activeProfile, maxW)})

	sub := "Choose the AI agent and set which folders or Git repos activate " + activeProfile + "."
	for _, wl := range wrapPathOrText(sub, maxW, maxW) {
		top = append(top, bodyBlock{lines: []string{m.theme.Muted.Render(wl)}})
	}

	if m.errMsg != "" {
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	} else if m.infoMsg != "" {
		b := tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	}
	if m.matchTestText != "" {
		b := tui.Banner{Level: tui.BannerInfo, Prefix: "✓", Message: m.matchTestText}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	}
	if maxH >= 26 {
		top = append(top, bodyBlock{lines: []string{""}})
	}

	body = append(body, bodyBlock{lines: renderSubheadingBar(m.theme, "Profile Settings", maxW)})
	sheetMaxH := max(len(m.sheet.Rows())*3+12, 16)
	sheetLines := strings.Split(m.sheet.View(maxW, sheetMaxH), "\n")
	body = append(body, bodyBlock{lines: sheetLines, selected: !m.focusRules})

	body = append(body, bodyBlock{lines: []string{""}})
	body = append(body, bodyBlock{lines: renderSubheadingBar(m.theme, "Auto-Switch Rules", maxW)})

	btnFolder := m.theme.KeyBadge.Render("[+ Folder Rule (a)]")
	btnGit := m.theme.KeyBadge.Render("[+ Git Repo Rule (g)]")
	btnTest := m.theme.StatusInfo.Render("[Test Current Folder (t)]")
	if zone.DefaultManager != nil {
		btnFolder = zone.Mark(m.zonePrefix+"add-folder", btnFolder)
		btnGit = zone.Mark(m.zonePrefix+"add-git", btnGit)
		btnTest = zone.Mark(m.zonePrefix+"test-cwd", btnTest)
	}
	for _, bl := range wrapButtons([]string{btnFolder, btnGit, btnTest}, "  ", maxW) {
		body = append(body, bodyBlock{lines: []string{bl}})
	}

	ruleBlocks := renderWrappedListBlocks(m.ruleList, m.theme, m.zonePrefix, maxW, false)
	for i := range ruleBlocks {
		if !m.focusRules {
			ruleBlocks[i].selected = false
		}
	}
	body = append(body, ruleBlocks...)

	topH := 0
	for _, tb := range top {
		topH += len(tb.lines)
	}
	footerH := len(renderKeyHintsWrapped(m.theme, m.footerHints(), maxW))
	visH = max(maxH-topH-footerH, 3)
	return top, body, visH
}

func (m generalModel) View(width, height int, activeProfile string) string {
	maxW := max(width, 16)
	maxH := max(height, 4)
	top, body, _ := m.layoutParts(activeProfile, maxW, maxH)
	return renderScrollableFrame(top, body, m.footerHints(), m.scroll, maxW, maxH, m.theme)
}

func approvalModeLabel(yolo *bool) string {
	if yolo == nil {
		return approvalUnset
	}
	if *yolo {
		return approvalAutonomous
	}
	return approvalStandard
}

func knownHarnessOptions(cfg *config.Config, current string) []string {
	seen := make(map[string]bool)
	var opts []string
	add := func(name string) {
		name = strings.TrimSpace(name)
		if name == "" || seen[name] {
			return
		}
		seen[name] = true
		opts = append(opts, name)
	}
	for _, d := range harness.All() {
		add(d.Name)
	}
	if cfg != nil {
		for _, name := range slices.Sorted(maps.Keys(cfg.Agents)) {
			add(name)
		}
	}
	add(current)
	return opts
}
