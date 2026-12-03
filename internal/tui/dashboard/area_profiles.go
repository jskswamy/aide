package dashboard

import (
	"fmt"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/gatewaypreset"
	"github.com/jskswamy/aide/internal/harness"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

type profileSection int

const (
	profSecIdentity profileSection = iota
	profSecMatch
	profSecSandbox
	profSecGateways
	profSecCount
)

type profInputKind int

const (
	profInputNone profInputKind = iota
	profInputCreate
	profInputClone
	profInputAgent
	profInputSecret
	profInputProfileDirName
	profInputPathRule
	profInputRemoteRule
	profInputGateway
	profInputSandboxNamed
	profInputSandboxWritable
)

type profFormMode int

const (
	profFormNone profFormMode = iota
	profFormCaps
	profFormEdit
	profFormSandbox
	profFormGateway
)

var profZoneSeq uint64

type profileFormState struct {
	mode         profFormMode
	agent        string
	approvalMode string
	capabilities []string
	setDefault   bool

	// Sandbox form fields
	sbMode    string
	sbNetwork string
	sbSubproc string

	// Gateway form fields
	gwIsNew     bool
	gwOrigName  string
	gwPreset    string
	gwName      string
	gwURL       string
	gwSecret    string
	gwRegion    string
	gwProject   string
	gwUseChoice bool
}

// ProfilesModel implements Area 2 (Profiles & Match Rules).
type ProfilesModel struct {
	state *dashboardState
	theme tui.Theme

	section       profileSection
	focusRight    bool
	profileList   tui.FilterList
	ruleList      tui.FilterList
	writableList  tui.FilterList
	gatewayList   tui.FilterList
	selectedName  string
	matchTestText string
	dirty         bool
	errMsg        string
	infoMsg       string

	inputKind    profInputKind
	kvInput      tui.KeyValueInput
	huhForm      *huh.Form
	huhFormState *profileFormState

	zonePrefix string
	width      int
	height     int
}

// NewProfilesModel constructs Area 2's BubbleTea sub-model.
func NewProfilesModel(state *dashboardState, theme tui.Theme) ProfilesModel {
	tui.EnsureZoneManager()
	m := ProfilesModel{
		state:        state,
		theme:        theme,
		profileList:  tui.NewFilterList(theme, nil),
		ruleList:     tui.NewFilterList(theme, nil),
		writableList: tui.NewFilterList(theme, nil),
		gatewayList:  tui.NewFilterList(theme, nil),
		kvInput:      tui.NewKeyValueInput(theme),
		zonePrefix:   fmt.Sprintf("prof-%d-", atomic.AddUint64(&profZoneSeq, 1)),
		width:        76,
		height:       18,
	}
	m.profileList.EmptyText = "(no profiles)"
	m.ruleList.EmptyText = "(no match rules)"
	m.writableList.EmptyText = "(no extra writable folders)"
	m.gatewayList.EmptyText = "(no gateways configured)"
	m.SyncFromState()
	return m
}

// SyncFromState reloads profile list and inspector state from state.cfg.
func (m *ProfilesModel) SyncFromState() {
	cfg := m.state.cfg
	if cfg == nil {
		m.profileList.SetItems(nil)
		return
	}
	activeName := m.state.profileHint
	if rc, err := aidectx.Resolve(cfg, m.state.cwd, aidectx.GitRemotes(m.state.cwd)); err == nil && rc != nil {
		activeName = rc.Name
	}

	names := slices.Sorted(maps.Keys(cfg.Contexts))
	items := make([]tui.ListItem, 0, len(names))
	for _, name := range names {
		ctx := cfg.Contexts[name]
		var badges []string
		if name == cfg.DefaultContext {
			badges = append(badges, "default")
		}
		if name == activeName {
			badges = append(badges, "active")
		}
		items = append(items, tui.ListItem{
			ID:          name,
			Title:       name,
			Description: "agent: " + nonEmpty(ctx.Agent, "unset"),
			Badge:       strings.Join(badges, ","),
		})
	}
	m.profileList.SetItems(items)
	if m.selectedName == "" || !slices.Contains(names, m.selectedName) {
		if activeName != "" && slices.Contains(names, activeName) {
			m.selectedName = activeName
		} else if len(names) > 0 {
			m.selectedName = names[0]
		}
	}
	for i, it := range m.profileList.Items() {
		if it.ID == m.selectedName {
			m.profileList.SetCursor(i)
			break
		}
	}
	m.syncRightLists()
}

func (m *ProfilesModel) syncRightLists() {
	ctx, ok := m.selectedContext()
	if !ok {
		m.ruleList.SetItems(nil)
		m.writableList.SetItems(nil)
		m.gatewayList.SetItems(nil)
		return
	}

	ruleItems := make([]tui.ListItem, 0, len(ctx.Match))
	for i, r := range ctx.Match {
		kind := "path"
		val := homepath.Tilde(r.Path, m.state.homeDir)
		if r.Remote != "" {
			kind = "remote"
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

	var writableItems []tui.ListItem
	if ctx.Sandbox != nil && ctx.Sandbox.Inline != nil {
		for _, path := range ctx.Sandbox.Inline.WritableExtra {
			writableItems = append(writableItems, tui.ListItem{
				ID:    path,
				Title: homepath.Tilde(path, m.state.homeDir),
				Badge: "writable",
			})
		}
		for _, path := range ctx.Sandbox.Inline.ReadableExtra {
			writableItems = append(writableItems, tui.ListItem{
				ID:    "ro:" + path,
				Title: homepath.Tilde(path, m.state.homeDir),
				Badge: "readable",
			})
		}
	}
	m.writableList.SetItems(writableItems)

	gwNames := slices.Sorted(maps.Keys(ctx.Gateways))
	gwItems := make([]tui.ListItem, 0, len(gwNames))
	for _, name := range gwNames {
		gw := ctx.Gateways[name]
		presetLabel := nonEmpty(gw.Preset, "custom")
		u := nonEmpty(gw.URL, gw.BaseURL)
		harnesses := gw.Harnesses
		if p, ok := gatewaypreset.Lookup(gw.Preset); ok {
			if u == "" {
				u = p.BaseURL
			}
			if len(harnesses) == 0 {
				harnesses = p.Harnesses
			}
		}
		if len(harnesses) == 0 {
			harnesses = config.DefaultGatewayHarnesses
		}
		title := fmt.Sprintf("%s [%s]", name, presetLabel)
		desc := nonEmpty(u, "harnesses="+strings.Join(harnesses, ","))
		badge := ""
		if ch := ctx.GatewayChoice[m.harnessFor(ctx.Agent)]; ch == name {
			badge = "selected"
		}
		gwItems = append(gwItems, tui.ListItem{
			ID:          name,
			Title:       title,
			Description: desc,
			Badge:       badge,
		})
	}
	m.gatewayList.SetItems(gwItems)
}

func (m ProfilesModel) harnessFor(agent string) string {
	if m.state.cfg != nil {
		return m.state.cfg.HarnessOf(agent)
	}
	return agent
}

func (m ProfilesModel) selectedContext() (config.Context, bool) {
	if m.state.cfg == nil || m.selectedName == "" {
		return config.Context{}, false
	}
	ctx, ok := m.state.cfg.Contexts[m.selectedName]
	return ctx, ok
}

// SetSize updates child widget geometry.
func (m *ProfilesModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	listH := max(m.height-7, 3)
	if m.width >= 74 {
		leftOuterW := min(max((m.width*2)/5, 28), 34)
		rightOuterW := max(m.width-leftOuterW-1, 20)
		leftInnerW := max(leftOuterW-4, 16)
		rightInnerW := max(rightOuterW-4, 16)
		m.profileList.SetSize(leftInnerW, listH)
		m.ruleList.SetSize(rightInnerW, max(listH-4, 2))
		m.writableList.SetSize(rightInnerW, max(listH-8, 2))
		m.gatewayList.SetSize(rightInnerW, max(listH-6, 2))
	} else {
		m.profileList.SetSize(m.width, listH)
		m.ruleList.SetSize(m.width, max(listH-4, 2))
		m.writableList.SetSize(m.width, max(listH-8, 2))
		m.gatewayList.SetSize(m.width, max(listH-6, 2))
	}
	m.kvInput.SetWidth(m.width)
	if m.huhForm != nil {
		m.huhForm.WithWidth(m.width).WithHeight(max(m.height-4, 8))
	}
}

// IsCapturingInput reports whether filter, text input, or huh form is focused.
func (m ProfilesModel) IsCapturingInput() bool {
	if m.huhForm != nil || m.inputKind != profInputNone || m.kvInput.IsCapturing() {
		return true
	}
	return m.profileList.IsFiltering() || m.ruleList.IsFiltering() || m.writableList.IsFiltering() || m.gatewayList.IsFiltering()
}

// HandleEsc clears active filter, huh form, or input overlay without quitting.
func (m *ProfilesModel) HandleEsc() bool {
	if m.huhForm != nil {
		m.clearHuhForm()
		return true
	}
	if m.inputKind != profInputNone {
		m.cancelInput()
		return true
	}
	if m.profileList.IsFiltering() || m.profileList.FilterValue() != "" {
		m.profileList.ClearFilter()
		return true
	}
	if m.ruleList.IsFiltering() || m.ruleList.FilterValue() != "" {
		m.ruleList.ClearFilter()
		return true
	}
	if m.writableList.IsFiltering() || m.writableList.FilterValue() != "" {
		m.writableList.ClearFilter()
		return true
	}
	if m.gatewayList.IsFiltering() || m.gatewayList.FilterValue() != "" {
		m.gatewayList.ClearFilter()
		return true
	}
	return false
}

func (m *ProfilesModel) cancelInput() {
	m.inputKind = profInputNone
	m.kvInput.Blur()
	m.kvInput.Validate = nil
}

func (m *ProfilesModel) clearHuhForm() {
	m.huhForm = nil
	m.huhFormState = nil
}

func (m *ProfilesModel) setSection(sec profileSection) {
	m.section = sec
	m.focusRight = sec != profSecIdentity
}

// Update handles keyboard and mouse actions for profile and match-rule management.
func (m ProfilesModel) Update(msg tea.Msg) (ProfilesModel, tea.Cmd) {
	if m.huhForm != nil {
		return m.updateHuhForm(msg)
	}
	if m.inputKind != profInputNone {
		return m.updateInput(msg)
	}
	if mm, isMouse := msg.(tea.MouseMsg); isMouse {
		return m.updateMouse(mm)
	}
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		switch {
		case m.profileList.IsFiltering():
			var cmd tea.Cmd
			m.profileList, _, cmd = m.profileList.Update(msg)
			if it, ok := m.profileList.SelectedItem(); ok && it.ID != m.selectedName {
				m.selectedName = it.ID
				m.syncRightLists()
			}
			return m, cmd
		case m.ruleList.IsFiltering():
			var cmd tea.Cmd
			m.ruleList, _, cmd = m.ruleList.Update(msg)
			return m, cmd
		case m.writableList.IsFiltering():
			var cmd tea.Cmd
			m.writableList, _, cmd = m.writableList.Update(msg)
			return m, cmd
		case m.gatewayList.IsFiltering():
			var cmd tea.Cmd
			m.gatewayList, _, cmd = m.gatewayList.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	if !m.IsCapturingInput() {
		switch km.String() {
		case "ctrl+s", "w":
			m.save()
			return m, nil
		case "left", "[", "h":
			m.setSection((m.section - 1 + profSecCount) % profSecCount)
			return m, nil
		case "right", "]", "l":
			m.setSection((m.section + 1) % profSecCount)
			return m, nil
		case "f":
			m.focusRight = !m.focusRight
			return m, nil
		case "n":
			m.inputKind = profInputCreate
			m.kvInput.Validate = func(k, _ string) error {
				if !config.IsGatewayName(k) {
					return fmt.Errorf("profile name must start with letter/digit and use [a-zA-Z0-9_-]")
				}
				if m.state.cfg != nil {
					if _, exists := m.state.cfg.Contexts[k]; exists {
						return fmt.Errorf("profile %q already exists", k)
					}
				}
				return nil
			}
			return m, m.kvInput.FocusPair("Profile: ", "work", "Agent: ", "claude")
		case "C":
			return m.startCloneInput()
		case "c":
			if m.focusRight {
				return m.startCloneInput()
			}
			return m.openCapsForm()
		case "e":
			if m.focusRight {
				switch m.section {
				case profSecSandbox:
					return m.openSandboxForm()
				case profSecGateways:
					return m.openGatewayForm(false)
				case profSecIdentity, profSecMatch, profSecCount:
				}
			}
			return m.openEditForm()
		case "d":
			if m.focusRight && m.section == profSecSandbox {
				m.removeSelectedWritable()
				return m, nil
			}
			m.deleteSelectedProfile()
			return m, nil
		case "s":
			m.setDefaultProfile()
			return m, nil
		}
	}

	if m.focusRight {
		return m.updateRightPane(km)
	}

	if !m.profileList.IsFiltering() {
		switch ks := km.String(); ks {
		case "enter":
			return m.openEditForm()
		case "a", "g", "x", "t", "m", "N", "b", "+", "u":
			if m.section != profSecIdentity {
				return m.updateRightPane(km)
			}
			switch ks {
			case "a":
				return m.startAgentInput()
			case "g":
				return m.startGatewayInput()
			}
		case "y":
			m.cycleYolo()
			return m, nil
		case "K":
			m.inputKind = profInputSecret
			m.kvInput.Validate = nil
			return m, m.kvInput.FocusSingle("Secret store: ", "default (empty clears)")
		case "i":
			if config.IsDefaultProfile(m.selectedName) {
				m.errMsg = "built-in default profile cannot set config_dir_name"
				return m, nil
			}
			m.inputKind = profInputProfileDirName
			m.kvInput.Validate = func(_, v string) error {
				return config.ValidateConfigDirName(v)
			}
			return m, m.kvInput.FocusSingle("config_dir_name: ", m.selectedName)
		}
	}

	var cmd tea.Cmd
	m.profileList, _, cmd = m.profileList.Update(km)
	if it, ok := m.profileList.SelectedItem(); ok && it.ID != m.selectedName {
		m.selectedName = it.ID
		m.syncRightLists()
	}
	return m, cmd
}

func (m ProfilesModel) updateMouse(mm tea.MouseMsg) (ProfilesModel, tea.Cmd) {
	if !m.IsCapturingInput() {
		if idx, clicked := clickedSectionPill(m.zonePrefix, int(profSecCount), mm); clicked {
			m.setSection(profileSection(idx))
			return m, nil
		}
		if zone.DefaultManager != nil && m.zonePrefix != "" {
			if zone.Get(m.zonePrefix + "left").InBounds(mm) {
				m.focusRight = false
				var toggled *tui.ListItem
				var cmd tea.Cmd
				m.profileList, toggled, cmd = m.profileList.Update(mm)
				if it, ok := m.profileList.SelectedItem(); ok && it.ID != m.selectedName {
					m.selectedName = it.ID
					m.syncRightLists()
				}
				if toggled != nil && !m.profileList.IsFiltering() {
					return m.openEditForm()
				}
				return m, cmd
			}
			if zone.Get(m.zonePrefix + "right").InBounds(mm) {
				m.focusRight = true
			}
		}
	}
	if m.focusRight {
		switch m.section {
		case profSecMatch:
			var cmd tea.Cmd
			m.ruleList, _, cmd = m.ruleList.Update(mm)
			return m, cmd
		case profSecSandbox:
			var cmd tea.Cmd
			m.writableList, _, cmd = m.writableList.Update(mm)
			return m, cmd
		case profSecGateways:
			var toggled *tui.ListItem
			var cmd tea.Cmd
			m.gatewayList, toggled, cmd = m.gatewayList.Update(mm)
			if toggled != nil && !m.gatewayList.IsFiltering() {
				return m.openGatewayForm(false)
			}
			return m, cmd
		case profSecIdentity, profSecCount:
		}
		return m, nil
	}
	var toggled *tui.ListItem
	var cmd tea.Cmd
	m.profileList, toggled, cmd = m.profileList.Update(mm)
	if it, ok := m.profileList.SelectedItem(); ok && it.ID != m.selectedName {
		m.selectedName = it.ID
		m.syncRightLists()
	}
	if toggled != nil && !m.profileList.IsFiltering() {
		return m.openEditForm()
	}
	return m, cmd
}

func (m ProfilesModel) startCloneInput() (ProfilesModel, tea.Cmd) {
	if m.selectedName == "" {
		return m, nil
	}
	m.inputKind = profInputClone
	m.kvInput.Validate = func(_, v string) error {
		if !config.IsGatewayName(v) {
			return fmt.Errorf("profile name must start with letter/digit and use [a-zA-Z0-9_-]")
		}
		if m.state.cfg != nil {
			if _, exists := m.state.cfg.Contexts[v]; exists {
				return fmt.Errorf("profile %q already exists", v)
			}
		}
		return nil
	}
	return m, m.kvInput.FocusSingle("Clone as: ", m.selectedName+"-copy")
}

func (m ProfilesModel) startAgentInput() (ProfilesModel, tea.Cmd) {
	ctx, ok := m.selectedContext()
	if !ok {
		return m, nil
	}
	m.inputKind = profInputAgent
	m.kvInput.Validate = func(_, v string) error {
		if strings.TrimSpace(v) == "" {
			return fmt.Errorf("agent cannot be empty")
		}
		return nil
	}
	return m, m.kvInput.FocusSingle("Agent ("+nonEmpty(ctx.Agent, "claude")+"): ", "claude")
}

func (m ProfilesModel) startGatewayInput() (ProfilesModel, tea.Cmd) {
	m.inputKind = profInputGateway
	m.kvInput.Validate = func(k, _ string) error {
		if !config.IsGatewayName(k) {
			return fmt.Errorf("gateway name must be alphanumeric/-/_")
		}
		return nil
	}
	return m, m.kvInput.FocusPair("Gateway/preset: ", "anthropic", "Store:Key or URL: ", "default:anthropic_token")
}

func (m ProfilesModel) updateRightPane(km tea.KeyPressMsg) (ProfilesModel, tea.Cmd) {
	switch m.section {
	case profSecIdentity:
		switch km.String() {
		case "a":
			return m.startAgentInput()
		case "k":
			m.inputKind = profInputSecret
			m.kvInput.Validate = nil
			return m, m.kvInput.FocusSingle("Secret store: ", "default (empty clears)")
		case "i":
			if config.IsDefaultProfile(m.selectedName) {
				m.errMsg = "built-in default profile cannot set config_dir_name"
				return m, nil
			}
			m.inputKind = profInputProfileDirName
			m.kvInput.Validate = func(_, v string) error {
				return config.ValidateConfigDirName(v)
			}
			return m, m.kvInput.FocusSingle("config_dir_name: ", m.selectedName)
		case "y":
			m.cycleYolo()
			return m, nil
		}
	case profSecMatch:
		if !m.ruleList.IsFiltering() {
			switch km.String() {
			case "a", "+":
				m.inputKind = profInputPathRule
				m.kvInput.Validate = func(_, v string) error {
					return aidectx.ValidatePathPattern(v)
				}
				return m, m.kvInput.FocusPath("Path rule: ", m.state.cwd, m.state.homeDir, m.state.cwd)
			case "g":
				remote := aidectx.CurrentRemote(m.state.cwd)
				placeholder := "github.com/org/*"
				if remote != "" {
					placeholder = remote
				}
				m.inputKind = profInputRemoteRule
				m.kvInput.Validate = func(_, v string) error {
					return aidectx.ValidateRemotePattern(v)
				}
				return m, m.kvInput.FocusSingle("Remote rule: ", placeholder)
			case "x":
				m.removeSelectedRule()
				return m, nil
			case "t":
				m.runMatchTest()
				return m, nil
			}
		}
		var cmd tea.Cmd
		m.ruleList, _, cmd = m.ruleList.Update(km)
		return m, cmd

	case profSecSandbox:
		if !m.writableList.IsFiltering() {
			switch km.String() {
			case "enter":
				return m.openSandboxForm()
			case "m":
				return m.cycleSandboxMode()
			case "N":
				m.cycleProfileNetwork()
				return m, nil
			case "b":
				m.cycleAllowSubprocess()
				return m, nil
			case "a", "+":
				m.inputKind = profInputSandboxWritable
				m.kvInput.Validate = func(_, v string) error {
					if strings.TrimSpace(v) == "" {
						return fmt.Errorf("writable folder path cannot be empty")
					}
					return session.CheckControlPlanePath(v, true, session.PathVars{
						Home:        m.state.homeDir,
						ConfigDir:   m.state.configDir,
						ProjectRoot: m.state.cwd,
					})
				}
				return m, m.kvInput.FocusPath("Writable folder: ", "~/dir", m.state.homeDir, m.state.cwd)
			case "x":
				m.removeSelectedWritable()
				return m, nil
			}
		}
		var cmd tea.Cmd
		m.writableList, _, cmd = m.writableList.Update(km)
		return m, cmd

	case profSecGateways:
		if !m.gatewayList.IsFiltering() {
			switch km.String() {
			case "enter":
				return m.openGatewayForm(false)
			case "+", "a":
				return m.openGatewayForm(true)
			case "u":
				m.selectGatewayForHarness()
				return m, nil
			case "x":
				m.removeSelectedGateway()
				return m, nil
			}
		}
		var cmd tea.Cmd
		m.gatewayList, _, cmd = m.gatewayList.Update(km)
		return m, cmd
	case profSecCount:
	}
	return m, nil
}

func (m ProfilesModel) updateInput(msg tea.Msg) (ProfilesModel, tea.Cmd) {
	var sub tui.KeyValueSubmit
	var cmd tea.Cmd
	m.kvInput, sub, cmd = m.kvInput.Update(msg)
	if sub.Cancelled {
		m.cancelInput()
		return m, cmd
	}
	if !sub.Submitted {
		return m, cmd
	}

	cfg := m.ensureEditableConfig()
	switch m.inputKind {
	case profInputCreate:
		agentName := strings.TrimSpace(sub.Value)
		if agentName == "" {
			agentName = "claude"
		}
		if cfg.Contexts == nil {
			cfg.Contexts = map[string]config.Context{}
		}
		if cfg.Agents == nil {
			cfg.Agents = map[string]config.AgentDef{}
		}
		if _, ok := cfg.Agents[agentName]; !ok {
			cfg.Agents[agentName] = config.AgentDef{Binary: agentName}
		}
		cfg.Contexts[sub.Key] = config.Context{
			Agent:   agentName,
			Profile: sub.Key,
		}
		m.selectedName = sub.Key
		m.dirty = true
		m.infoMsg = fmt.Sprintf("Created profile %q (press w to save)", sub.Key)

	case profInputClone:
		src, ok := m.selectedContext()
		if ok {
			srcName := m.selectedName
			cloned := cloneContext(src)
			cloned.Match = nil // avoid match rule collisions on clone
			if !config.IsDefaultProfile(sub.Value) {
				cloned.Profile = sub.Value
			}
			cfg.Contexts[sub.Value] = cloned
			m.selectedName = sub.Value
			m.dirty = true
			m.infoMsg = fmt.Sprintf("Cloned profile %q -> %q (press w to save)", srcName, sub.Value)
		}

	case profInputAgent:
		if ctx, ok := m.selectedContext(); ok {
			ctx.Agent = sub.Value
			if cfg.Agents == nil {
				cfg.Agents = map[string]config.AgentDef{}
			}
			if _, exists := cfg.Agents[sub.Value]; !exists {
				cfg.Agents[sub.Value] = config.AgentDef{Binary: sub.Value}
			}
			cfg.Contexts[m.selectedName] = ctx
			m.dirty = true
			m.infoMsg = "Updated agent (press w to save)"
		}

	case profInputSecret:
		if ctx, ok := m.selectedContext(); ok {
			ctx.Secret = sub.Value
			cfg.Contexts[m.selectedName] = ctx
			m.dirty = true
			m.infoMsg = "Updated secret store (press w to save)"
		}

	case profInputProfileDirName:
		if err := config.ValidateConfigDirName(sub.Value); err != nil {
			m.errMsg = err.Error()
			return m, nil
		}
		if ctx, ok := m.selectedContext(); ok {
			ctx.Profile = sub.Value
			cfg.Contexts[m.selectedName] = ctx
			m.dirty = true
			m.infoMsg = "Updated config_dir_name (press w to save)"
		}

	case profInputPathRule:
		if ctx, ok := m.selectedContext(); ok {
			ctx.Match = append(ctx.Match, config.MatchRule{Path: sub.Value})
			cfg.Contexts[m.selectedName] = ctx
			m.dirty = true
			m.infoMsg = "Added path rule (press w to save)"
		}

	case profInputRemoteRule:
		if ctx, ok := m.selectedContext(); ok {
			canon := aidectx.CanonicalizeRemotePattern(sub.Value)
			ctx.Match = append(ctx.Match, config.MatchRule{Remote: canon})
			cfg.Contexts[m.selectedName] = ctx
			m.dirty = true
			m.infoMsg = "Added remote rule: " + canon + " (press w to save)"
		}

	case profInputGateway:
		if ctx, ok := m.selectedContext(); ok {
			if ctx.Gateways == nil {
				ctx.Gateways = map[string]config.GatewayConfig{}
			}
			var gw config.GatewayConfig
			if _, isPreset := gatewaypreset.Lookup(sub.Key); isPreset {
				gw.Preset = sub.Key
			}
			if strings.HasPrefix(sub.Value, "http://") || strings.HasPrefix(sub.Value, "https://") {
				gw.URL = sub.Value
				gw.BaseURL = sub.Value
			} else if store, key, hasColon := strings.Cut(sub.Value, ":"); hasColon {
				gw.Store = strings.TrimSpace(store)
				gw.Key = strings.TrimSpace(key)
			}
			candidate := cloneContext(ctx)
			candidate.Gateways[sub.Key] = gw
			if err := config.ValidateGateways("profiles."+m.selectedName, candidate, cfg.NeverAllowEnv); err != nil {
				m.errMsg = err.Error()
				return m, nil
			}
			cfg.Contexts[m.selectedName] = candidate
			m.dirty = true
			m.infoMsg = fmt.Sprintf("Added gateway %q (press w to save)", sub.Key)
		}

	case profInputSandboxNamed:
		if ctx, ok := m.selectedContext(); ok {
			if _, exists := cfg.Sandboxes[sub.Value]; !exists && sub.Value != "default" && sub.Value != "none" {
				m.errMsg = fmt.Sprintf("named sandbox %q not found in config.sandboxes", sub.Value)
				return m, nil
			}
			ctx.Sandbox = &config.SandboxRef{ProfileName: sub.Value}
			cfg.Contexts[m.selectedName] = ctx
			m.dirty = true
			m.infoMsg = "Assigned named sandbox " + sub.Value
		}

	case profInputSandboxWritable:
		if err := session.CheckControlPlanePath(sub.Value, true, session.PathVars{
			Home:        m.state.homeDir,
			ConfigDir:   m.state.configDir,
			ProjectRoot: m.state.cwd,
		}); err != nil {
			m.errMsg = err.Error()
			m.cancelInput()
			return m, nil
		}
		if ctx, ok := m.selectedContext(); ok {
			if ctx.Sandbox == nil || ctx.Sandbox.Disabled || ctx.Sandbox.Inline == nil {
				ctx.Sandbox = &config.SandboxRef{Inline: &config.SandboxPolicy{}}
			}
			if !slices.Contains(ctx.Sandbox.Inline.WritableExtra, sub.Value) {
				ctx.Sandbox.Inline.WritableExtra = append(ctx.Sandbox.Inline.WritableExtra, sub.Value)
			}
			cfg.Contexts[m.selectedName] = ctx
			m.dirty = true
			m.infoMsg = "Added writable folder " + sub.Value + " (press w to save)"
		}

	case profInputNone:
	}

	m.errMsg = ""
	m.cancelInput()
	m.SyncFromState()
	return m, cmd
}

func (m *ProfilesModel) ensureEditableConfig() *config.Config {
	if m.state.cfg == nil {
		m.state.cfg = &config.Config{
			ProfileSchema:  true,
			DefaultContext: "default",
			Contexts:       map[string]config.Context{},
			Agents:         map[string]config.AgentDef{},
		}
	}
	return m.state.cfg
}

func (m *ProfilesModel) deleteSelectedProfile() {
	if m.selectedName == "" || m.state.cfg == nil {
		return
	}
	if config.IsDefaultProfile(m.selectedName) {
		m.errMsg = `cannot delete built-in profile "default"`
		return
	}
	if m.selectedName == m.state.cfg.DefaultContext {
		m.errMsg = fmt.Sprintf("cannot delete active default_profile %q; press s on another profile first", m.selectedName)
		return
	}
	delete(m.state.cfg.Contexts, m.selectedName)
	m.dirty = true
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Removed profile %q (press w to save)", m.selectedName)
	m.selectedName = ""
	m.SyncFromState()
}

func (m *ProfilesModel) setDefaultProfile() {
	if m.selectedName == "" || m.state.cfg == nil {
		return
	}
	m.state.cfg.DefaultContext = m.selectedName
	m.dirty = true
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("default_profile -> %s (press w to save)", m.selectedName)
	m.SyncFromState()
}

func (m *ProfilesModel) cycleYolo() {
	ctx, ok := m.selectedContext()
	if !ok {
		return
	}
	switch {
	case ctx.Yolo == nil:
		v := true
		ctx.Yolo = &v
	case *ctx.Yolo:
		v := false
		ctx.Yolo = &v
	default:
		ctx.Yolo = nil
	}
	m.state.cfg.Contexts[m.selectedName] = ctx
	m.dirty = true
	m.infoMsg = "Updated yolo setting (press w to save)"
}

func (m *ProfilesModel) removeSelectedRule() {
	ctx, ok := m.selectedContext()
	if !ok {
		return
	}
	it, sel := m.ruleList.SelectedItem()
	if !sel {
		return
	}
	idx := -1
	for i := range ctx.Match {
		if fmt.Sprintf("%d", i) == it.ID {
			idx = i
			break
		}
	}
	if idx < 0 || idx >= len(ctx.Match) {
		return
	}
	ctx.Match = slices.Delete(ctx.Match, idx, idx+1)
	m.state.cfg.Contexts[m.selectedName] = ctx
	m.dirty = true
	m.infoMsg = "Removed match rule (press w to save)"
	m.syncRightLists()
}

func (m *ProfilesModel) removeSelectedWritable() {
	ctx, ok := m.selectedContext()
	if !ok || ctx.Sandbox == nil || ctx.Sandbox.Inline == nil {
		return
	}
	it, sel := m.writableList.SelectedItem()
	if !sel {
		return
	}
	if roPath, isRO := strings.CutPrefix(it.ID, "ro:"); isRO {
		ctx.Sandbox.Inline.ReadableExtra = slices.DeleteFunc(ctx.Sandbox.Inline.ReadableExtra, func(p string) bool {
			return p == roPath
		})
		m.state.cfg.Contexts[m.selectedName] = ctx
		m.dirty = true
		m.errMsg = ""
		m.infoMsg = fmt.Sprintf("Removed readable folder %q (press w to save)", roPath)
		m.syncRightLists()
		return
	}
	ctx.Sandbox.Inline.WritableExtra = slices.DeleteFunc(ctx.Sandbox.Inline.WritableExtra, func(p string) bool {
		return p == it.ID
	})
	m.state.cfg.Contexts[m.selectedName] = ctx
	m.dirty = true
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Removed writable folder %q (press w to save)", it.ID)
	m.syncRightLists()
}

func (m *ProfilesModel) runMatchTest() {
	if m.state.cfg == nil {
		return
	}
	remotes := aidectx.GitRemotes(m.state.cwd)
	rc, err := aidectx.Resolve(m.state.cfg, m.state.cwd, remotes)
	if err != nil {
		m.matchTestText = "Error: " + err.Error()
		return
	}
	tied := aidectx.TiedMatches(m.state.cfg, m.state.cwd, remotes)
	msg := fmt.Sprintf("Match: %s (%s)", rc.Name, rc.MatchReason)
	if len(tied) > 1 {
		msg += " | tied: " + strings.Join(tied, ", ")
	}
	m.matchTestText = msg
}

func (m ProfilesModel) cycleSandboxMode() (ProfilesModel, tea.Cmd) {
	ctx, ok := m.selectedContext()
	if !ok {
		return m, nil
	}
	switch {
	case ctx.Sandbox == nil:
		ctx.Sandbox = &config.SandboxRef{Disabled: true}
	case ctx.Sandbox.Disabled:
		if len(m.state.cfg.Sandboxes) > 0 {
			m.inputKind = profInputSandboxNamed
			names := slices.Sorted(maps.Keys(m.state.cfg.Sandboxes))
			m.kvInput.Validate = nil
			return m, m.kvInput.FocusSingle("Named sandbox ("+strings.Join(names, ",")+"): ", names[0])
		}
		ctx.Sandbox = &config.SandboxRef{Inline: &config.SandboxPolicy{Network: &config.NetworkPolicy{Mode: "outbound"}}}
	case ctx.Sandbox.ProfileName != "":
		ctx.Sandbox = &config.SandboxRef{Inline: &config.SandboxPolicy{Network: &config.NetworkPolicy{Mode: "outbound"}}}
	default:
		ctx.Sandbox = nil
	}
	m.state.cfg.Contexts[m.selectedName] = ctx
	m.dirty = true
	m.infoMsg = "Updated sandbox mode (press w to save)"
	return m, nil
}

func (m *ProfilesModel) cycleProfileNetwork() {
	ctx, ok := m.selectedContext()
	if !ok {
		return
	}
	if ctx.Sandbox == nil || ctx.Sandbox.Disabled || ctx.Sandbox.Inline == nil {
		ctx.Sandbox = &config.SandboxRef{Inline: &config.SandboxPolicy{Network: &config.NetworkPolicy{Mode: "outbound"}}}
	}
	if ctx.Sandbox.Inline.Network == nil {
		ctx.Sandbox.Inline.Network = &config.NetworkPolicy{Mode: "outbound"}
	}
	modes := config.ValidNetworkModes
	idx := slices.Index(modes, ctx.Sandbox.Inline.Network.Mode)
	ctx.Sandbox.Inline.Network.Mode = modes[(idx+1)%len(modes)]
	m.state.cfg.Contexts[m.selectedName] = ctx
	m.dirty = true
	m.infoMsg = "Network mode -> " + ctx.Sandbox.Inline.Network.Mode + " (press w to save)"
}

func (m *ProfilesModel) cycleAllowSubprocess() {
	ctx, ok := m.selectedContext()
	if !ok {
		return
	}
	if ctx.Sandbox == nil || ctx.Sandbox.Disabled || ctx.Sandbox.Inline == nil {
		ctx.Sandbox = &config.SandboxRef{Inline: &config.SandboxPolicy{}}
	}
	sp := ctx.Sandbox.Inline
	switch {
	case sp.AllowSubprocess == nil:
		v := true
		sp.AllowSubprocess = &v
	case *sp.AllowSubprocess:
		v := false
		sp.AllowSubprocess = &v
	default:
		sp.AllowSubprocess = nil
	}
	m.state.cfg.Contexts[m.selectedName] = ctx
	m.dirty = true
	m.infoMsg = "Updated allow_subprocess (press w to save)"
}

func (m *ProfilesModel) selectGatewayForHarness() {
	ctx, ok := m.selectedContext()
	if !ok {
		return
	}
	it, sel := m.gatewayList.SelectedItem()
	if !sel {
		return
	}
	h := m.harnessFor(ctx.Agent)
	if ctx.GatewayChoice == nil {
		ctx.GatewayChoice = map[string]string{}
	}
	if ctx.GatewayChoice[h] == it.ID {
		ctx.GatewayChoice[h] = "none"
	} else {
		ctx.GatewayChoice[h] = it.ID
	}
	m.state.cfg.Contexts[m.selectedName] = ctx
	m.dirty = true
	m.infoMsg = fmt.Sprintf("gateway_choice[%s] = %s (press w to save)", h, ctx.GatewayChoice[h])
	m.syncRightLists()
}

func (m *ProfilesModel) removeSelectedGateway() {
	ctx, ok := m.selectedContext()
	if !ok {
		return
	}
	it, sel := m.gatewayList.SelectedItem()
	if !sel {
		return
	}
	delete(ctx.Gateways, it.ID)
	for h, chosen := range ctx.GatewayChoice {
		if chosen == it.ID {
			delete(ctx.GatewayChoice, h)
		}
	}
	m.state.cfg.Contexts[m.selectedName] = ctx
	m.dirty = true
	m.infoMsg = fmt.Sprintf("Removed gateway %q (press w to save)", it.ID)
	m.syncRightLists()
}

func (m *ProfilesModel) save() {
	if m.state.cfg == nil {
		m.errMsg = "no config loaded"
		return
	}
	m.state.cfg.ProfileSchema = true
	if m.state.cfg.DefaultContext == "" {
		m.state.cfg.DefaultContext = "default"
	}
	for _, name := range slices.Sorted(maps.Keys(m.state.cfg.Contexts)) {
		if err := config.ValidateGateways("profiles."+name, m.state.cfg.Contexts[name], m.state.cfg.NeverAllowEnv); err != nil {
			m.errMsg = err.Error()
			return
		}
	}
	if err := os.MkdirAll(m.state.configDir, 0o750); err != nil {
		m.errMsg = err.Error()
		return
	}
	if err := m.state.saveConfig(); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.dirty = false
	m.errMsg = ""
	m.infoMsg = "Saved profiles to " + filepath.Dir(m.state.configPath)
	m.SyncFromState()
}

func cloneContext(src config.Context) config.Context {
	cp := src
	cp.Match = slices.Clone(src.Match)
	cp.Env = maps.Clone(src.Env)
	cp.ConfigDirs = maps.Clone(src.ConfigDirs)
	cp.Credentials = maps.Clone(src.Credentials)
	cp.DefaultCredentials = slices.Clone(src.DefaultCredentials)
	cp.Gateways = maps.Clone(src.Gateways)
	cp.GatewayChoice = maps.Clone(src.GatewayChoice)
	cp.Capabilities = slices.Clone(src.Capabilities)
	if src.Yolo != nil {
		v := *src.Yolo
		cp.Yolo = &v
	}
	if src.Sandbox != nil {
		ref := *src.Sandbox
		if src.Sandbox.Inline != nil {
			pol := *src.Sandbox.Inline
			pol.Readable = slices.Clone(pol.Readable)
			pol.Writable = slices.Clone(pol.Writable)
			pol.Denied = slices.Clone(pol.Denied)
			pol.ReadableExtra = slices.Clone(pol.ReadableExtra)
			pol.WritableExtra = slices.Clone(pol.WritableExtra)
			pol.DeniedExtra = slices.Clone(pol.DeniedExtra)
			pol.Guards = slices.Clone(pol.Guards)
			pol.GuardsExtra = slices.Clone(pol.GuardsExtra)
			pol.Unguard = slices.Clone(pol.Unguard)
			pol.Allow = slices.Clone(pol.Allow)
			if pol.Network != nil {
				net := *pol.Network
				net.AllowPorts = slices.Clone(net.AllowPorts)
				net.DenyPorts = slices.Clone(net.DenyPorts)
				pol.Network = &net
			}
			ref.Inline = &pol
		}
		cp.Sandbox = &ref
	}
	return cp
}

// View renders the Profiles & Match Rules area.
func (m ProfilesModel) View(width, height int) string {
	maxW := max(width, 16)
	maxH := m.height
	if height > 0 {
		maxH = height
	}
	var lines []string

	dirtyTag := ""
	if m.dirty {
		dirtyTag = " [unsaved]"
	}
	lines = append(lines, formatSectionHeader(m.theme, "Profiles & Match Rules"+dirtyTag, maxW))

	if m.errMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW))
	} else if m.infoMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW))
	}
	if m.huhForm != nil {
		lines = append(lines, m.huhForm.View())
		return strings.Join(lines, "\n")
	}
	if m.inputKind != profInputNone {
		lines = append(lines, m.kvInput.View(maxW))
		return strings.Join(lines, "\n")
	}

	secNames := []string{"Identity", "Match Rules", "Sandbox", "Gateways"}
	lines = append(lines, renderSectionPills(m.theme, m.zonePrefix, secNames, int(m.section), "(←/→ or [/]:section  f:pane)", maxW))

	leftBody := m.profileList.View()
	rightBody := m.renderRightPane(maxW)

	usedLines := countRenderedLines(lines)
	if maxW >= 74 {
		leftOuterW := min(max((maxW*2)/5, 28), 34)
		rightOuterW := max(maxW-leftOuterW-1, 20)
		availH := maxH - usedLines
		paneH := max(availH-3, 1)
		if availH-3 < 1 && availH >= 3 {
			paneH = availH - 2
		}
		leftTitle := fmt.Sprintf("Profiles (%d)", len(m.profileList.Items()))
		rightTitle := secNames[int(m.section)] + ": " + nonEmpty(m.selectedName, "(none)")
		leftBox := tui.RenderTitledBox(m.theme, leftTitle, leftBody, leftOuterW, paneH, !m.focusRight)
		rightBox := tui.RenderTitledBox(m.theme, rightTitle, rightBody, rightOuterW, paneH, m.focusRight)
		if zone.DefaultManager != nil && m.zonePrefix != "" && paneH+2 <= availH {
			leftBox = zone.Mark(m.zonePrefix+"left", leftBox)
			rightBox = zone.Mark(m.zonePrefix+"right", rightBox)
		}
		lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, leftBox, " ", rightBox))
	} else {
		if m.focusRight {
			lines = append(lines, m.theme.Title.Render(tui.Truncate("Profile: "+nonEmpty(m.selectedName, "(none)"), maxW)))
			availH := maxH - countRenderedLines(lines)
			if availH > 0 {
				paneAvail := availH
				if paneAvail > 1 {
					paneAvail--
				}
				rightBody = clampBody(rightBody, maxW, paneAvail)
				if zone.DefaultManager != nil && m.zonePrefix != "" {
					rightBody = zone.Mark(m.zonePrefix+"right", rightBody)
				}
				lines = append(lines, rightBody)
			}
		} else {
			availH := maxH - usedLines
			if availH > 0 {
				paneAvail := availH
				if paneAvail > 1 {
					paneAvail--
				}
				leftBody = clampBody(leftBody, maxW, paneAvail)
				if zone.DefaultManager != nil && m.zonePrefix != "" {
					leftBody = zone.Mark(m.zonePrefix+"left", leftBody)
				}
				lines = append(lines, leftBody)
				if m.section == profSecIdentity && maxH >= 12 {
					lines = append(lines, tui.RenderDivider(m.theme, maxW))
					lines = append(lines, rightBody)
				}
			}
		}
	}

	footer := "Enter/e:edit  n:new  c:caps  C:clone  a:agent  y:yolo  g:gw  d:del  w:save"
	switch m.section {
	case profSecMatch:
		footer = "a:add path  g:add remote  x:remove  t:test CWD  f:pane  n:new  w:save"
	case profSecSandbox:
		footer = "e/Enter:edit  a:add writable  x:remove  m/N/b:cycle  f:pane  w:save"
	case profSecGateways:
		footer = "+/a:add  Enter/e:edit  u:gateway_choice  x:remove  f:pane  c:clone  w:save"
	case profSecIdentity, profSecCount:
	}
	lines = append(lines, tui.RenderKeyHints(m.theme, footer, maxW))
	return strings.Join(lines, "\n")
}

func renderProfileKV(theme tui.Theme, label, val, suffix string, paneW int) string {
	if theme.NoColor {
		return theme.Text.Render(tui.Truncate(label+val+suffix, paneW))
	}
	valStyle := theme.StatusInfo
	switch val {
	case "true", "allow":
		valStyle = theme.StatusOK
	case "(none)", "(default/unisolated)", "unset", "false":
		valStyle = theme.Muted
	}
	return tui.Truncate(theme.Title.Render(label)+valStyle.Render(val)+theme.Muted.Render(suffix), paneW)
}

func (m ProfilesModel) renderRightPane(maxW int) string {
	ctx, ok := m.selectedContext()
	if !ok {
		return m.theme.Muted.Render(tui.Truncate("(select a profile)", maxW))
	}
	paneW := maxW
	if maxW >= 74 {
		leftOuterW := min(max((maxW*2)/5, 28), 34)
		rightOuterW := max(maxW-leftOuterW-1, 20)
		paneW = max(rightOuterW-4, 16)
	}
	var lines []string
	switch m.section {
	case profSecIdentity:
		yoloStr := "unset"
		if ctx.Yolo != nil {
			yoloStr = fmt.Sprintf("%v", *ctx.Yolo)
		}
		reach := "none"
		if d, found := harness.Lookup(m.harnessFor(ctx.Agent)); found && d.Reach != "" {
			reach = string(d.Reach)
		}
		lines = append(lines, m.theme.Title.Render(tui.Truncate("Profile: "+m.selectedName, paneW)))
		lines = append(lines, renderProfileKV(m.theme, "  Agent (a):  ", nonEmpty(ctx.Agent, "unset"), " (reach: "+reach+")", paneW))
		lines = append(lines, renderProfileKV(m.theme, "  Secret (k): ", nonEmpty(ctx.Secret, "(none)"), "", paneW))
		lines = append(lines, renderProfileKV(m.theme, "  DirName(i): ", nonEmpty(ctx.Profile, "(default/unisolated)"), "", paneW))
		lines = append(lines, renderProfileKV(m.theme, "  Yolo (y):   ", yoloStr, "", paneW))
		if len(ctx.Env) > 0 {
			envKeys := slices.Sorted(maps.Keys(ctx.Env))
			lines = append(lines, renderProfileKV(m.theme, "  Env vars:   ", strings.Join(envKeys, ", "), "", paneW))
		}
		lines = append(lines, tui.RenderDivider(m.theme, paneW))
		capsStr := nonEmpty(strings.Join(ctx.Capabilities, ", "), "(none)")
		capLines := tui.WrapText(capsStr, max(paneW-14, 12))
		for idx, wl := range capLines {
			if idx >= 4 {
				break
			}
			prefix := "              "
			if idx == 0 {
				prefix = "  Caps:       "
			}
			if m.theme.NoColor || idx > 0 {
				lines = append(lines, m.theme.Muted.Render(tui.Truncate(prefix+wl, paneW)))
			} else {
				lines = append(lines, tui.Truncate(m.theme.Title.Render(prefix)+m.theme.Muted.Render(wl), paneW))
			}
		}

	case profSecMatch:
		lines = append(lines, m.ruleList.View())
		lines = append(lines, tui.RenderDivider(m.theme, paneW))
		gutter := ""
		if !m.theme.NoColor {
			gutter = m.theme.StatusInfo.Render("▎ ")
		}
		if sel, ok := m.ruleList.SelectedItem(); ok {
			kindDesc := "Directory path prefix match rule"
			if sel.Badge == "remote" {
				kindDesc = "Git remote glob match rule"
			}
			lines = append(lines, tui.Truncate(gutter+m.theme.Title.Render(sel.Title+" ["+sel.Badge+"]: ")+m.theme.Muted.Render(kindDesc), paneW))
		} else {
			lines = append(lines, tui.Truncate(gutter+m.theme.Muted.Render("Auto-activates this profile when CWD or Git remote matches."), paneW))
		}
		if m.matchTestText != "" {
			lines = append(lines, tui.Truncate(gutter+m.theme.StatusInfo.Render(m.matchTestText), paneW))
		} else {
			lines = append(lines, tui.Truncate(gutter+m.theme.Muted.Render("Press t to test current working directory against profile rules."), paneW))
		}

	case profSecSandbox:
		mode := "default"
		netMode := "outbound"
		subproc := "unset"
		if ctx.Sandbox != nil {
			switch {
			case ctx.Sandbox.Disabled:
				mode = "disabled (sandbox: false)"
			case ctx.Sandbox.ProfileName != "":
				mode = "named (" + ctx.Sandbox.ProfileName + ")"
			case ctx.Sandbox.Inline != nil:
				mode = "inline"
				if ctx.Sandbox.Inline.Network != nil && ctx.Sandbox.Inline.Network.Mode != "" {
					netMode = ctx.Sandbox.Inline.Network.Mode
				}
				if ctx.Sandbox.Inline.AllowSubprocess != nil {
					subproc = fmt.Sprintf("%v", *ctx.Sandbox.Inline.AllowSubprocess)
				}
			}
		}
		lines = append(lines, renderProfileKV(m.theme, "  Sandbox mode (m): ", mode, "", paneW))
		lines = append(lines, renderProfileKV(m.theme, "  Network (N):      ", netMode, "", paneW))
		lines = append(lines, renderProfileKV(m.theme, "  Subprocess (b):   ", subproc, "", paneW))
		lines = append(lines, tui.RenderDivider(m.theme, paneW))
		lines = append(lines, m.theme.Title.Render(tui.Truncate("  Extra folders:", paneW)))
		lines = append(lines, m.writableList.View())
		if sel, ok := m.writableList.SelectedItem(); ok {
			gutter := ""
			if !m.theme.NoColor {
				gutter = m.theme.StatusInfo.Render("▎ ")
			}
			folderDesc := "Extra writable folder mounted into sandbox"
			if sel.Badge == "readable" {
				folderDesc = "Extra read-only folder mounted into sandbox"
			}
			lines = append(lines, tui.RenderDivider(m.theme, paneW))
			lines = append(lines, tui.Truncate(gutter+m.theme.Title.Render(sel.Title+": ")+m.theme.Muted.Render(folderDesc), paneW))
		}

	case profSecGateways:
		lines = append(lines, m.gatewayList.View())
		if it, sel := m.gatewayList.SelectedItem(); sel {
			if gw, exists := ctx.Gateways[it.ID]; exists {
				lines = append(lines, m.renderGatewayDetail(it.ID, gw, ctx, paneW)...)
			}
		}
	case profSecCount:
	}
	return strings.Join(lines, "\n")
}

func (m ProfilesModel) renderGatewayDetail(name string, gw config.GatewayConfig, ctx config.Context, paneW int) []string {
	presetLabel := nonEmpty(gw.Preset, "custom")
	u := nonEmpty(gw.URL, gw.BaseURL)
	harnesses := gw.Harnesses
	if p, ok := gatewaypreset.Lookup(gw.Preset); ok {
		if u == "" {
			u = p.BaseURL
		}
		if len(harnesses) == 0 {
			harnesses = p.Harnesses
		}
	}
	if len(harnesses) == 0 {
		harnesses = config.DefaultGatewayHarnesses
	}
	secret := "(none)"
	if gw.Store != "" || gw.Key != "" {
		secret = gw.Store + ":" + gw.Key
	} else if gw.NoAuth {
		secret = "(no_auth)"
	}
	if gw.Region != "" || gw.Project != "" {
		secret += fmt.Sprintf(" (region=%s project=%s)", nonEmpty(gw.Region, "-"), nonEmpty(gw.Project, "-"))
	}
	h := m.harnessFor(ctx.Agent)
	choiceTag := ""
	if ctx.GatewayChoice[h] == name {
		choiceTag = " (active for " + h + ")"
	}
	var out []string
	out = append(out, tui.RenderDivider(m.theme, paneW))
	out = append(out, renderProfileKV(m.theme, "  Gateway:   ", name+" ["+presetLabel+"]", choiceTag, paneW))
	out = append(out, renderProfileKV(m.theme, "  URL:       ", nonEmpty(u, "(provider-switch)"), "", paneW))
	out = append(out, renderProfileKV(m.theme, "  Secret:    ", secret, "", paneW))
	out = append(out, renderProfileKV(m.theme, "  Harnesses: ", strings.Join(harnesses, ", "), "", paneW))
	return out
}

// SelectedProfileName returns the currently highlighted profile name (for tests).
func (m ProfilesModel) SelectedProfileName() string {
	return m.selectedName
}

// Dirty reports whether unsaved profile edits exist.
func (m ProfilesModel) Dirty() bool {
	return m.dirty
}

// MatchTestResult returns the latest CWD match test output.
func (m ProfilesModel) MatchTestResult() string {
	return m.matchTestText
}

func (m ProfilesModel) openCapsForm() (ProfilesModel, tea.Cmd) {
	ctx, ok := m.selectedContext()
	if !ok {
		return m, nil
	}
	fs := &profileFormState{
		mode:         profFormCaps,
		capabilities: slices.Clone(ctx.Capabilities),
	}
	form := huh.NewForm(
		huh.NewGroup(
			huh.NewMultiSelect[string]().
				Title("Enabled Capabilities for " + m.selectedName).
				Description("Space to toggle, / to filter, Enter to apply").
				Options(m.capHuhOptions()...).
				Height(max(m.height-8, 6)).
				Value(&fs.capabilities),
		),
	).
		WithTheme(tui.NewAideHuhTheme(m.theme)).
		WithKeyMap(tui.NewAideHuhKeyMap()).
		WithWidth(m.width).
		WithHeight(max(m.height-4, 8))
	m.huhForm = form
	m.huhFormState = fs
	return m, form.Init()
}

func (m ProfilesModel) openEditForm() (ProfilesModel, tea.Cmd) {
	ctx, ok := m.selectedContext()
	if !ok {
		return m, nil
	}
	approval := "standard"
	if ctx.Yolo != nil && *ctx.Yolo {
		approval = "yolo"
	}
	agent := nonEmpty(ctx.Agent, "claude")
	isDefault := m.state.cfg != nil && m.selectedName == m.state.cfg.DefaultContext
	fs := &profileFormState{
		mode:         profFormEdit,
		agent:        agent,
		approvalMode: approval,
		capabilities: slices.Clone(ctx.Capabilities),
		setDefault:   isDefault,
	}
	form := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("1. AI Agent Harness").
				Options(m.harnessHuhOptions(agent)...).
				Height(6).
				Value(&fs.agent),
			huh.NewSelect[string]().
				Title("2. Approval Mode").
				Options(
					huh.NewOption("Standard (prompt for permissions)", "standard"),
					huh.NewOption("Autonomous / YOLO (skip permission prompts)", "yolo"),
				).
				Height(4).
				Value(&fs.approvalMode),
			huh.NewMultiSelect[string]().
				Title("3. Enabled Capabilities").
				Description("Space to toggle, / to filter, Enter to apply").
				Options(m.capHuhOptions()...).
				Height(6).
				Value(&fs.capabilities),
			huh.NewConfirm().
				Title("4. Set as Default Profile").
				Description("Use "+m.selectedName+" as default_profile when no match rule applies").
				Affirmative("Yes").
				Negative("No").
				Value(&fs.setDefault),
		),
	).
		WithTheme(tui.NewAideHuhTheme(m.theme)).
		WithKeyMap(tui.NewAideHuhKeyMap()).
		WithWidth(m.width).
		WithHeight(max(m.height-4, 8))
	m.huhForm = form
	m.huhFormState = fs
	return m, form.Init()
}

func (m ProfilesModel) openSandboxForm() (ProfilesModel, tea.Cmd) {
	ctx, ok := m.selectedContext()
	if !ok {
		return m, nil
	}
	sbMode := "default"
	netMode := "outbound"
	subproc := "unset"
	if ctx.Sandbox != nil {
		switch {
		case ctx.Sandbox.Disabled:
			sbMode = "disabled"
		case ctx.Sandbox.ProfileName != "":
			sbMode = "named:" + ctx.Sandbox.ProfileName
		case ctx.Sandbox.Inline != nil:
			sbMode = "inline"
			if ctx.Sandbox.Inline.Network != nil && ctx.Sandbox.Inline.Network.Mode != "" {
				netMode = ctx.Sandbox.Inline.Network.Mode
			}
			if ctx.Sandbox.Inline.AllowSubprocess != nil {
				if *ctx.Sandbox.Inline.AllowSubprocess {
					subproc = "allow"
				} else {
					subproc = "deny"
				}
			}
		}
	}

	modeOpts := []huh.Option[string]{
		huh.NewOption("default (built-in sandbox policy)", "default"),
		huh.NewOption("inline (custom network / subprocess / writable folders)", "inline"),
		huh.NewOption("disabled (sandbox: false)", "disabled"),
	}
	if m.state.cfg != nil {
		for _, sbName := range slices.Sorted(maps.Keys(m.state.cfg.Sandboxes)) {
			val := "named:" + sbName
			modeOpts = append(modeOpts, huh.NewOption("named: "+sbName, val))
		}
	}

	fs := &profileFormState{
		mode:      profFormSandbox,
		sbMode:    sbMode,
		sbNetwork: netMode,
		sbSubproc: subproc,
	}
	form := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("1. Sandbox Mode ("+m.selectedName+")").
				Options(modeOpts...).
				Height(5).
				Value(&fs.sbMode),
			huh.NewSelect[string]().
				Title("2. Network Mode").
				Options(
					huh.NewOption("outbound (filtered HTTPS/API)", "outbound"),
					huh.NewOption("unrestricted (all outbound traffic)", "unrestricted"),
					huh.NewOption("none (offline)", "none"),
				).
				Height(4).
				Value(&fs.sbNetwork),
			huh.NewSelect[string]().
				Title("3. Subprocess Policy").
				Options(
					huh.NewOption("unset (inherit default)", "unset"),
					huh.NewOption("allow (permit subprocesses)", "allow"),
					huh.NewOption("deny (block subprocesses)", "deny"),
				).
				Height(4).
				Value(&fs.sbSubproc),
		),
	).
		WithTheme(tui.NewAideHuhTheme(m.theme)).
		WithKeyMap(tui.NewAideHuhKeyMap()).
		WithWidth(m.width).
		WithHeight(max(m.height-4, 8))
	m.huhForm = form
	m.huhFormState = fs
	return m, form.Init()
}

func (m ProfilesModel) openGatewayForm(isNew bool) (ProfilesModel, tea.Cmd) {
	ctx, ok := m.selectedContext()
	if !ok {
		return m, nil
	}
	fs := &profileFormState{
		mode:     profFormGateway,
		gwIsNew:  isNew,
		gwPreset: "anthropic",
	}
	if !isNew {
		it, sel := m.gatewayList.SelectedItem()
		if !sel {
			return m.openGatewayForm(true)
		}
		gw, exists := ctx.Gateways[it.ID]
		if !exists {
			return m, nil
		}
		fs.gwOrigName = it.ID
		fs.gwName = it.ID
		fs.gwPreset = nonEmpty(gw.Preset, "custom")
		fs.gwURL = nonEmpty(gw.URL, gw.BaseURL)
		if gw.Store != "" || gw.Key != "" {
			fs.gwSecret = gw.Store + ":" + gw.Key
		}
		fs.gwRegion = gw.Region
		fs.gwProject = gw.Project
		h := m.harnessFor(ctx.Agent)
		fs.gwUseChoice = ctx.GatewayChoice[h] == it.ID
	}

	var presetOpts []huh.Option[string]
	for _, p := range gatewaypreset.All() {
		label := fmt.Sprintf("%s (%s)", p.Name, p.Kind)
		presetOpts = append(presetOpts, huh.NewOption(label, p.Name))
	}
	presetOpts = append(presetOpts, huh.NewOption("custom (manual URL / endpoint)", "custom"))

	form := huh.NewForm(
		huh.NewGroup(
			huh.NewSelect[string]().
				Title("1. Gateway Preset").
				Options(presetOpts...).
				Height(6).
				Value(&fs.gwPreset),
			huh.NewInput().
				Title("2. Gateway Name").
				Placeholder("blank uses preset name (e.g. ollama, corporate)").
				Value(&fs.gwName).
				Validate(func(v string) error {
					name := strings.TrimSpace(v)
					if name == "" && fs.gwPreset != "" && fs.gwPreset != "custom" {
						name = fs.gwPreset
					}
					if !config.IsGatewayName(name) {
						return fmt.Errorf("gateway name must be alphanumeric/-/_")
					}
					return nil
				}),
			huh.NewInput().
				Title("3. URL (required for custom; optional override for presets)").
				Placeholder("https://gw.example.com/v1").
				Value(&fs.gwURL),
		),
		huh.NewGroup(
			huh.NewInput().
				Title("4. SOPS Secret (store:key)").
				Placeholder("default:anthropic_token (blank for keyless/provider-switch)").
				Value(&fs.gwSecret),
			huh.NewInput().
				Title("5. Region (bedrock / vertex)").
				Placeholder("us-east-1").
				Value(&fs.gwRegion),
			huh.NewInput().
				Title("6. Project (vertex)").
				Placeholder("my-gcp-project").
				Value(&fs.gwProject),
			huh.NewConfirm().
				Title("7. Use as profile gateway_choice?").
				Description("Route "+nonEmpty(ctx.Agent, "default harness")+" through this gateway").
				Affirmative("Yes").
				Negative("No").
				Value(&fs.gwUseChoice),
		),
	).
		WithTheme(tui.NewAideHuhTheme(m.theme)).
		WithKeyMap(tui.NewAideHuhKeyMap()).
		WithWidth(m.width).
		WithHeight(max(m.height-4, 8))
	m.huhForm = form
	m.huhFormState = fs
	return m, form.Init()
}

func (m ProfilesModel) updateHuhForm(msg tea.Msg) (ProfilesModel, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		m.clearHuhForm()
		return m, nil
	}
	formModel, cmd := m.huhForm.Update(msg)
	if f, ok := formModel.(*huh.Form); ok {
		m.huhForm = f
	}
	switch m.huhForm.State {
	case huh.StateAborted:
		m.clearHuhForm()
		return m, nil
	case huh.StateCompleted:
		m.applyHuhForm()
		return m, nil
	default:
		return m, cmd
	}
}

func (m *ProfilesModel) applyHuhForm() {
	defer m.clearHuhForm()
	if m.huhFormState == nil {
		return
	}
	cfg := m.ensureEditableConfig()
	ctx, ok := m.selectedContext()
	if !ok {
		return
	}
	fs := m.huhFormState
	switch fs.mode {
	case profFormSandbox:
		var existingWritable []string
		if ctx.Sandbox != nil && ctx.Sandbox.Inline != nil {
			existingWritable = slices.Clone(ctx.Sandbox.Inline.WritableExtra)
		}
		switch {
		case fs.sbMode == "disabled":
			ctx.Sandbox = &config.SandboxRef{Disabled: true}
		case fs.sbMode == "default":
			ctx.Sandbox = nil
		case strings.HasPrefix(fs.sbMode, "named:"):
			ctx.Sandbox = &config.SandboxRef{ProfileName: strings.TrimPrefix(fs.sbMode, "named:")}
		default:
			var pol config.SandboxPolicy
			if ctx.Sandbox != nil && ctx.Sandbox.Inline != nil {
				pol = *ctx.Sandbox.Inline
			}
			pol.WritableExtra = existingWritable
			if pol.Network == nil {
				pol.Network = &config.NetworkPolicy{}
			} else {
				np := *pol.Network
				pol.Network = &np
			}
			pol.Network.Mode = nonEmpty(fs.sbNetwork, "outbound")
			switch fs.sbSubproc {
			case "allow":
				v := true
				pol.AllowSubprocess = &v
			case "deny":
				v := false
				pol.AllowSubprocess = &v
			default:
				pol.AllowSubprocess = nil
			}
			ctx.Sandbox = &config.SandboxRef{Inline: &pol}
		}
		cfg.Contexts[m.selectedName] = ctx
		m.dirty = true
		m.errMsg = ""
		m.infoMsg = "Updated sandbox settings (press w to save)"
		m.SyncFromState()
		return

	case profFormGateway:
		name := strings.TrimSpace(fs.gwName)
		if name == "" && fs.gwPreset != "" && fs.gwPreset != "custom" {
			name = fs.gwPreset
		}
		if !config.IsGatewayName(name) {
			m.errMsg = "gateway name must be alphanumeric/-/_"
			return
		}
		var gw config.GatewayConfig
		if !fs.gwIsNew {
			if existing, exists := ctx.Gateways[fs.gwOrigName]; exists {
				gw = existing
			}
		}
		if fs.gwPreset != "" && fs.gwPreset != "custom" {
			gw.Preset = fs.gwPreset
		} else {
			gw.Preset = ""
		}
		u := strings.TrimSpace(fs.gwURL)
		gw.URL = u
		gw.BaseURL = u
		sec := strings.TrimSpace(fs.gwSecret)
		if sec == "" {
			gw.Store = ""
			gw.Key = ""
		} else if store, key, hasColon := strings.Cut(sec, ":"); hasColon {
			gw.Store = strings.TrimSpace(store)
			gw.Key = strings.TrimSpace(key)
		} else {
			m.errMsg = "secret must be in store:key format (e.g. default:anthropic_token)"
			return
		}
		gw.Region = strings.TrimSpace(fs.gwRegion)
		gw.Project = strings.TrimSpace(fs.gwProject)

		candidate := cloneContext(ctx)
		if candidate.Gateways == nil {
			candidate.Gateways = map[string]config.GatewayConfig{}
		}
		if !fs.gwIsNew && fs.gwOrigName != "" && fs.gwOrigName != name {
			delete(candidate.Gateways, fs.gwOrigName)
		}
		candidate.Gateways[name] = gw
		if err := config.ValidateGateways("profiles."+m.selectedName, candidate, cfg.NeverAllowEnv); err != nil {
			m.errMsg = err.Error()
			return
		}
		h := m.harnessFor(candidate.Agent)
		if fs.gwUseChoice {
			if candidate.GatewayChoice == nil {
				candidate.GatewayChoice = map[string]string{}
			}
			candidate.GatewayChoice[h] = name
		} else if candidate.GatewayChoice[h] == name || (!fs.gwIsNew && candidate.GatewayChoice[h] == fs.gwOrigName) {
			delete(candidate.GatewayChoice, h)
		}
		cfg.Contexts[m.selectedName] = candidate
		m.dirty = true
		m.errMsg = ""
		if fs.gwIsNew {
			m.infoMsg = fmt.Sprintf("Added gateway %q (press w to save)", name)
		} else {
			m.infoMsg = fmt.Sprintf("Updated gateway %q (press w to save)", name)
		}
		m.SyncFromState()
		return

	case profFormEdit:
		if fs.agent != "" {
			ctx.Agent = fs.agent
			if cfg.Agents == nil {
				cfg.Agents = map[string]config.AgentDef{}
			}
			if _, exists := cfg.Agents[fs.agent]; !exists {
				cfg.Agents[fs.agent] = config.AgentDef{Binary: fs.agent}
			}
		}
		v := fs.approvalMode == "yolo"
		ctx.Yolo = &v
		if fs.setDefault {
			cfg.DefaultContext = m.selectedName
		}
	case profFormCaps, profFormNone:
	}
	caps := slices.Clone(fs.capabilities)
	slices.Sort(caps)
	ctx.Capabilities = caps
	cfg.Contexts[m.selectedName] = ctx
	m.dirty = true
	m.errMsg = ""
	m.save()
}

func (m ProfilesModel) capHuhOptions() []huh.Option[string] {
	var userDefs map[string]config.CapabilityDef
	if m.state.cfg != nil {
		userDefs = m.state.cfg.Capabilities
	}
	reg := capability.MergedRegistry(capability.FromConfigDefs(userDefs))
	names := slices.Sorted(maps.Keys(reg))
	opts := make([]huh.Option[string], 0, len(names))
	for _, name := range names {
		label := name
		if desc := reg[name].Description; desc != "" {
			label += " — " + tui.Truncate(desc, 48)
		}
		opts = append(opts, huh.NewOption(label, name))
	}
	return opts
}

func (m ProfilesModel) harnessHuhOptions(current string) []huh.Option[string] {
	var opts []huh.Option[string]
	seen := map[string]bool{}
	for _, d := range harness.All() {
		if !d.Launchable() {
			continue
		}
		seen[d.Name] = true
		label := d.Name
		if d.Reach != "" {
			label += " (reach: " + string(d.Reach) + ")"
		}
		opts = append(opts, huh.NewOption(label, d.Name))
	}
	if current != "" && !seen[current] {
		opts = append([]huh.Option[string]{huh.NewOption(current, current)}, opts...)
	}
	return opts
}
