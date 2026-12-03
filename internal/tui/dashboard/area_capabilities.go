package dashboard

import (
	"fmt"
	"maps"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"

	"charm.land/bubbles/v2/viewport"
	tea "charm.land/bubbletea/v2"
	"charm.land/huh/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
	zone "github.com/lrstanley/bubblezone/v2"
)

var capZoneSeq uint64

type capSection int

const (
	capSecBrowse capSection = iota
	capSecCustom
	capSecNeverAllow
	capSecGuardsNet
	capSecCount
)

type capInputKind int

const (
	capInputNone capInputKind = iota
	capInputNewCustom
	capInputEditCustomField
	capInputAddNeverAllow
	capInputAddNeverAllowEnv
	capInputAddPort
)

type customCapFormState struct {
	isNew       bool
	origName    string
	name        string
	description string
	extends     string
	combines    string
	readable    string
	writable    string
	deny        string
	envAllow    string
}

// CapabilitiesModel implements Area 3 (Capabilities & Sandbox).
type CapabilitiesModel struct {
	state *dashboardState
	theme tui.Theme

	section  capSection
	registry map[string]capability.Capability

	profileSel     tui.Selector
	capList        tui.FilterList
	detailViewport viewport.Model

	customList           tui.FilterList
	customDetailViewport viewport.Model
	customForm           *huh.Form
	customFormState      *customCapFormState
	editFieldIdx         int

	neverList tui.FilterList

	targetSel  tui.Selector
	guardList  tui.FilterList
	targetKeys []string

	inputKind   capInputKind
	kvInput     tui.KeyValueInput
	editingName string
	dirty       bool
	errMsg      string
	infoMsg     string

	zonePrefix string
	width      int
	height     int
}

// NewCapabilitiesModel constructs Area 3's BubbleTea sub-model.
func NewCapabilitiesModel(state *dashboardState, theme tui.Theme) CapabilitiesModel {
	tui.EnsureZoneManager()
	vp := viewport.New(viewport.WithWidth(40), viewport.WithHeight(10))
	theme.ApplyViewportStyles(&vp)
	cvp := viewport.New(viewport.WithWidth(40), viewport.WithHeight(10))
	theme.ApplyViewportStyles(&cvp)
	m := CapabilitiesModel{
		state:                state,
		theme:                theme,
		profileSel:           tui.NewSelector(theme, "Profile", nil),
		capList:              tui.NewFilterList(theme, nil),
		detailViewport:       vp,
		customList:           tui.NewFilterList(theme, nil),
		customDetailViewport: cvp,
		neverList:            tui.NewFilterList(theme, nil),
		targetSel:            tui.NewSelector(theme, "Target", nil),
		guardList:            tui.NewFilterList(theme, nil),
		kvInput:              tui.NewKeyValueInput(theme),
		zonePrefix:           fmt.Sprintf("cap-%d-", atomic.AddUint64(&capZoneSeq, 1)),
		width:                76,
		height:               18,
	}
	m.capList.HideDescription = true
	m.capList.EmptyText = "(no matching capabilities)"
	m.customList.HideDescription = true
	m.customList.EmptyText = "(no custom capabilities defined; press n to create)"
	m.neverList.EmptyText = "(no never_allow / never_allow_env rules)"
	m.guardList.HideDescription = true
	m.guardList.EmptyText = "(no guards)"
	m.SyncFromState()
	return m
}

// SyncFromState rebuilds merged capabilities, never_allow, and guard lists.
func (m *CapabilitiesModel) SyncFromState() {
	var userDefs map[string]config.CapabilityDef
	if m.state.cfg != nil {
		userDefs = m.state.cfg.Capabilities
	}
	m.registry = capability.MergedRegistry(capability.FromConfigDefs(userDefs))
	m.syncProfileSelector()
	m.syncBrowseList()

	customNames := slices.Sorted(maps.Keys(userDefs))
	customItems := make([]tui.ListItem, 0, len(customNames))
	for _, name := range customNames {
		def := userDefs[name]
		desc := def.Description
		if def.Extends != "" {
			desc = "extends " + def.Extends
		} else if len(def.Combines) > 0 {
			desc = "combines " + strings.Join(def.Combines, ",")
		}
		customItems = append(customItems, tui.ListItem{
			ID:          name,
			Title:       name,
			Description: desc,
			Badge:       "",
		})
	}
	m.customList.SetItems(customItems)

	m.syncNeverAllowList()
	m.syncTargetsAndGuards()
	m.refreshDetail()
	m.refreshCustomDetail()
}

func (m *CapabilitiesModel) syncProfileSelector() {
	if m.state.cfg == nil {
		m.profileSel.SetOptions(nil)
		return
	}
	prev := m.profileSel.Selected().Value
	names := slices.Sorted(maps.Keys(m.state.cfg.Contexts))
	opts := make([]tui.SelectorOption, 0, len(names))
	for _, name := range names {
		opts = append(opts, tui.SelectorOption{Value: name, Label: name})
	}
	m.profileSel.SetOptions(opts)
	if prev != "" && m.profileSel.SelectValue(prev) {
		return
	}
	if m.state.cfg.DefaultContext != "" && m.profileSel.SelectValue(m.state.cfg.DefaultContext) {
		return
	}
	if m.state.profileHint != "" {
		m.profileSel.SelectValue(m.state.profileHint)
	}
}

func (m *CapabilitiesModel) syncBrowseList() {
	var userDefs map[string]config.CapabilityDef
	if m.state.cfg != nil {
		userDefs = m.state.cfg.Capabilities
	}
	_, ctx, hasProf := m.targetProfile()
	names := slices.Sorted(maps.Keys(m.registry))
	capItems := make([]tui.ListItem, 0, len(names))
	for _, name := range names {
		c := m.registry[name]
		badge := "builtin"
		if _, isUser := userDefs[name]; isUser {
			badge = "custom"
		}
		enabled := hasProf && slices.Contains(ctx.Capabilities, name)
		if strings.HasPrefix(c.Description, "Retired:") && !enabled && badge == "builtin" {
			continue
		}
		capItems = append(capItems, tui.ListItem{
			ID:          name,
			Title:       name,
			Description: c.Description,
			Badge:       badge,
			Checkable:   true,
			Selected:    enabled,
		})
	}
	m.capList.SetItems(capItems)
}

func (m *CapabilitiesModel) syncNeverAllowList() {
	var items []tui.ListItem
	if m.state.cfg != nil {
		for _, p := range m.state.cfg.NeverAllow {
			items = append(items, tui.ListItem{
				ID:    "path:" + p,
				Title: p,
				Badge: "path",
			})
		}
		for _, ev := range m.state.cfg.NeverAllowEnv {
			items = append(items, tui.ListItem{
				ID:    "env:" + ev,
				Title: ev,
				Badge: "env",
			})
		}
	}
	m.neverList.SetItems(items)
}

func (m *CapabilitiesModel) syncTargetsAndGuards() {
	var opts []tui.SelectorOption
	var keys []string
	if m.state.cfg != nil {
		for _, sbName := range slices.Sorted(maps.Keys(m.state.cfg.Sandboxes)) {
			k := "sandbox:" + sbName
			keys = append(keys, k)
			opts = append(opts, tui.SelectorOption{Value: k, Label: "sandbox:" + sbName, Hint: "named"})
		}
		for _, profName := range slices.Sorted(maps.Keys(m.state.cfg.Contexts)) {
			k := "profile:" + profName
			keys = append(keys, k)
			opts = append(opts, tui.SelectorOption{Value: k, Label: "profile:" + profName, Hint: "profile"})
		}
	}
	m.targetKeys = keys
	m.targetSel.SetOptions(opts)
	m.refreshGuardList()
}

func (m *CapabilitiesModel) activeSandboxPolicy() (*config.SandboxPolicy, bool) {
	if m.state.cfg == nil {
		return nil, false
	}
	target := m.targetSel.Selected().Value
	if sbName, ok := strings.CutPrefix(target, "sandbox:"); ok {
		if sp, exists := m.state.cfg.Sandboxes[sbName]; exists {
			return &sp, true
		}
		return nil, false
	}
	if profName, ok := strings.CutPrefix(target, "profile:"); ok {
		ctx, exists := m.state.cfg.Contexts[profName]
		if !exists {
			return nil, false
		}
		if ctx.Sandbox != nil && ctx.Sandbox.ProfileName != "" {
			if sp, found := m.state.cfg.Sandboxes[ctx.Sandbox.ProfileName]; found {
				return &sp, true
			}
		}
		if ctx.Sandbox != nil && ctx.Sandbox.Inline != nil {
			return ctx.Sandbox.Inline, true
		}
		return &config.SandboxPolicy{}, true
	}
	return nil, false
}

func (m *CapabilitiesModel) writeBackSandboxPolicy(pol *config.SandboxPolicy) {
	if m.state.cfg == nil || pol == nil {
		return
	}
	target := m.targetSel.Selected().Value
	if sbName, ok := strings.CutPrefix(target, "sandbox:"); ok {
		if m.state.cfg.Sandboxes == nil {
			m.state.cfg.Sandboxes = map[string]config.SandboxPolicy{}
		}
		m.state.cfg.Sandboxes[sbName] = *pol
		return
	}
	if profName, ok := strings.CutPrefix(target, "profile:"); ok {
		ctx, exists := m.state.cfg.Contexts[profName]
		if !exists {
			return
		}
		if ctx.Sandbox != nil && ctx.Sandbox.ProfileName != "" {
			if _, found := m.state.cfg.Sandboxes[ctx.Sandbox.ProfileName]; found {
				m.state.cfg.Sandboxes[ctx.Sandbox.ProfileName] = *pol
				return
			}
		}
		ctx.Sandbox = &config.SandboxRef{Inline: pol}
		m.state.cfg.Contexts[profName] = ctx
	}
}

func (m *CapabilitiesModel) refreshGuardList() {
	pol, _ := m.activeSandboxPolicy()
	var activeSet map[string]bool
	if pol != nil {
		var paths sandbox.Paths
		paths.HomeDir = m.state.homeDir
		paths.ProjectRoot = m.state.cwd
		paths.RuntimeDir = "/tmp/aide-preview"
		paths.TempDir = os.TempDir()
		if resolved, _, err := sandbox.PolicyFromConfig(pol, paths); err == nil && resolved != nil {
			activeSet = make(map[string]bool, len(resolved.Guards))
			for _, g := range resolved.Guards {
				activeSet[g] = true
			}
		}
	}
	if activeSet == nil {
		defaults := guards.DefaultGuardNames()
		activeSet = make(map[string]bool, len(defaults))
		for _, g := range defaults {
			activeSet[g] = true
		}
	}

	all := guards.AllGuards()
	configurable := make([]tui.ListItem, 0, len(all))
	lockedItems := make([]tui.ListItem, 0, len(all))
	for _, g := range all {
		locked := g.Type() == "always"
		badge := g.Type()
		if locked {
			badge = "always, locked"
		}
		item := tui.ListItem{
			ID:          g.Name(),
			Title:       g.Name(),
			Description: g.Description(),
			Badge:       badge,
			Locked:      locked,
			Checkable:   true,
			Selected:    activeSet[g.Name()],
		}
		if locked {
			lockedItems = append(lockedItems, item)
		} else {
			configurable = append(configurable, item)
		}
	}
	items := make([]tui.ListItem, 0, len(configurable)+len(lockedItems))
	items = append(items, configurable...)
	items = append(items, lockedItems...)
	m.guardList.SetItems(items)
}

func splitBrowseWidths(totalW int) (leftBoxW, rightBoxW, leftInnerW, rightInnerW int) {
	leftBoxW = min(max((totalW*2)/5, 33), 40)
	rightBoxW = max(totalW-leftBoxW-1, 24)
	leftInnerW = max(leftBoxW-4, 16)
	rightInnerW = max(rightBoxW-4, 20)
	return leftBoxW, rightBoxW, leftInnerW, rightInnerW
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

func (m CapabilitiesModel) appendFieldLines(lines []string, label, val string, wrapW int) []string {
	wrapped := tui.WrapText(label+val, wrapW)
	if m.theme.NoColor || len(wrapped) == 0 {
		return append(lines, wrapped...)
	}
	trimmed := strings.TrimSpace(label)
	for i, wl := range wrapped {
		if i == 0 && strings.HasPrefix(wl, trimmed) {
			rest := wl[len(trimmed):]
			valPart := rest
			if strings.HasPrefix(rest, " ") {
				trimmedRest := strings.TrimPrefix(rest, " ")
				switch trimmedRest {
				case "enabled":
					valPart = " " + m.theme.StatusOK.Render(trimmedRest)
				case "(none)", "disabled":
					valPart = " " + m.theme.Muted.Render(trimmedRest)
				default:
					valPart = " " + m.theme.Text.Render(trimmedRest)
				}
			}
			lines = append(lines, m.theme.Title.Render(trimmed)+valPart)
		} else {
			lines = append(lines, "  "+m.theme.Text.Render(wl))
		}
	}
	return lines
}

func (m *CapabilitiesModel) refreshDetail() {
	it, ok := m.capList.SelectedItem()
	if !ok {
		m.detailViewport.SetContent("(select a capability)")
		return
	}
	res, err := capability.ResolveOne(it.ID, m.registry)
	if err != nil {
		m.detailViewport.SetContent("Resolution error: " + err.Error())
		return
	}
	c := m.registry[it.ID]
	wrapW := max(m.detailViewport.Width(), 24)
	var lines []string
	if m.theme.NoColor {
		lines = append(lines, tui.WrapText(it.ID+" ("+nonEmpty(it.Badge, "builtin")+")", wrapW)...)
	} else {
		lines = append(lines, m.theme.Title.Render(it.ID)+" "+m.theme.Muted.Render("("+nonEmpty(it.Badge, "builtin")+")"))
	}
	if profName, ctx, ok := m.targetProfile(); ok {
		status := "disabled"
		if slices.Contains(ctx.Capabilities, it.ID) {
			status = "enabled"
		}
		lines = m.appendFieldLines(lines, "Profile ("+profName+"): ", status, wrapW)
	}
	if c.Description != "" {
		lines = append(lines, "")
		lines = m.appendFieldLines(lines, "Description: ", c.Description, wrapW)
	}
	if len(res.Sources) > 1 {
		lines = m.appendFieldLines(lines, "Inheritance: ", strings.Join(res.Sources, " -> "), wrapW)
	}
	lines = m.appendFieldLines(lines, "Readable: ", nonEmpty(strings.Join(tildeSlice(res.Readable, m.state.homeDir), ", "), "(none)"), wrapW)
	lines = m.appendFieldLines(lines, "Writable: ", nonEmpty(strings.Join(tildeSlice(res.Writable, m.state.homeDir), ", "), "(none)"), wrapW)
	lines = m.appendFieldLines(lines, "Deny:     ", nonEmpty(strings.Join(tildeSlice(res.Deny, m.state.homeDir), ", "), "(none)"), wrapW)
	lines = m.appendFieldLines(lines, "EnvAllow: ", nonEmpty(strings.Join(res.EnvAllow, ", "), "(none)"), wrapW)
	if len(res.EnableGuard) > 0 {
		lines = m.appendFieldLines(lines, "Guards+:  ", strings.Join(res.EnableGuard, ", "), wrapW)
	}
	if res.NetworkMode != "" {
		lines = m.appendFieldLines(lines, "Network:  ", res.NetworkMode, wrapW)
	}
	if len(c.Variants) > 0 {
		vNames := make([]string, 0, len(c.Variants))
		for _, v := range c.Variants {
			vNames = append(vNames, v.Name)
		}
		lines = m.appendFieldLines(lines, "Variants: ", strings.Join(vNames, ", "), wrapW)
	}
	m.detailViewport.SetContent(strings.Join(lines, "\n"))
}

func (m *CapabilitiesModel) refreshCustomDetail() {
	it, ok := m.customList.SelectedItem()
	if !ok || m.state.cfg == nil {
		m.customDetailViewport.SetContent("(select a custom capability or press n to create)")
		return
	}
	def, exists := m.state.cfg.Capabilities[it.ID]
	if !exists {
		m.customDetailViewport.SetContent("(custom capability not found)")
		return
	}
	wrapW := max(m.customDetailViewport.Width(), 24)
	var lines []string
	lines = m.appendFieldLines(lines, "Name:        ", it.ID, wrapW)
	lines = m.appendFieldLines(lines, "Description: ", nonEmpty(def.Description, "(none)"), wrapW)
	lines = m.appendFieldLines(lines, "Extends:     ", nonEmpty(def.Extends, "(none)"), wrapW)
	lines = m.appendFieldLines(lines, "Combines:    ", nonEmpty(strings.Join(def.Combines, ", "), "(none)"), wrapW)
	lines = m.appendFieldLines(lines, "Readable:    ", nonEmpty(strings.Join(tildeSlice(def.Readable, m.state.homeDir), ", "), "(none)"), wrapW)
	lines = m.appendFieldLines(lines, "Writable:    ", nonEmpty(strings.Join(tildeSlice(def.Writable, m.state.homeDir), ", "), "(none)"), wrapW)
	lines = m.appendFieldLines(lines, "Deny:        ", nonEmpty(strings.Join(tildeSlice(def.Deny, m.state.homeDir), ", "), "(none)"), wrapW)
	lines = m.appendFieldLines(lines, "EnvAllow:    ", nonEmpty(strings.Join(def.EnvAllow, ", "), "(none)"), wrapW)
	m.customDetailViewport.SetContent(strings.Join(lines, "\n"))
}

// SetSize updates dimensions for lists and viewport.
func (m *CapabilitiesModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	browseH := max(m.height-8, 3)
	listH := max(m.height-7, 3)
	if m.width >= 68 {
		_, _, leftInnerW, rightInnerW := splitBrowseWidths(m.width)
		m.capList.SetSize(leftInnerW, browseH)
		m.detailViewport.SetWidth(rightInnerW)
		m.detailViewport.SetHeight(browseH)
		m.customList.SetSize(leftInnerW, listH)
		m.customDetailViewport.SetWidth(rightInnerW)
		m.customDetailViewport.SetHeight(listH)
	} else {
		capH := max(browseH/2, 3)
		detailH := max(browseH-capH, 3)
		m.capList.SetSize(max(m.width-2, 16), capH)
		m.detailViewport.SetWidth(max(m.width-2, 16))
		m.detailViewport.SetHeight(detailH)

		custH := max(listH/2, 3)
		custDetailH := max(listH-custH, 3)
		m.customList.SetSize(max(m.width-2, 16), custH)
		m.customDetailViewport.SetWidth(max(m.width-2, 16))
		m.customDetailViewport.SetHeight(custDetailH)
	}
	m.refreshDetail()
	m.refreshCustomDetail()
	m.neverList.SetSize(m.width, listH)
	// Guards & Network: header(1)+pills(1)+target(1)+netMode(1)+netDesc(1)+descCard(3)+footer(1) = 9
	m.guardList.SetSize(m.width, max(m.height-9, 2))
	m.kvInput.SetWidth(m.width)
	if m.customForm != nil {
		m.customForm.WithWidth(m.width).WithHeight(max(m.height-4, 8))
	}
}

// IsCapturingInput reports whether filter, form, or text input is active.
func (m CapabilitiesModel) IsCapturingInput() bool {
	if m.customForm != nil || m.inputKind != capInputNone || m.kvInput.IsCapturing() {
		return true
	}
	switch m.section {
	case capSecBrowse:
		return m.capList.IsFiltering()
	case capSecCustom:
		return m.customList.IsFiltering()
	case capSecNeverAllow:
		return m.neverList.IsFiltering()
	case capSecGuardsNet:
		return m.guardList.IsFiltering()
	case capSecCount:
		return false
	default:
		return false
	}
}

// HandlesDigit reports whether Area 3 consumes digit shortcuts directly.
func (m CapabilitiesModel) HandlesDigit(key string) bool {
	if m.section != capSecGuardsNet || m.IsCapturingInput() {
		return false
	}
	return key == "1" || key == "2" || key == "3"
}

// HandleEsc clears active input, form, or filter overlay.
func (m *CapabilitiesModel) HandleEsc() bool {
	if m.customForm != nil {
		m.clearCustomForm()
		return true
	}
	if m.inputKind != capInputNone {
		m.cancelInput()
		return true
	}
	for _, fl := range []*tui.FilterList{&m.capList, &m.customList, &m.neverList, &m.guardList} {
		if fl.IsFiltering() || fl.FilterValue() != "" {
			fl.ClearFilter()
			return true
		}
	}
	return false
}

func (m *CapabilitiesModel) clearCustomForm() {
	m.customForm = nil
	m.customFormState = nil
}

func (m *CapabilitiesModel) cancelInput() {
	m.inputKind = capInputNone
	m.kvInput.Blur()
	m.kvInput.Validate = nil
}

var customCapFieldNames = []string{"extends", "combines", "readable", "writable", "deny", "env_allow", "description"}

// Update processes keyboard and mouse events for Area 3.
func (m CapabilitiesModel) Update(msg tea.Msg) (CapabilitiesModel, tea.Cmd) {
	if m.customForm != nil {
		return m.updateCustomForm(msg)
	}
	if m.inputKind != capInputNone {
		return m.updateInput(msg)
	}
	if mm, isMouse := msg.(tea.MouseMsg); isMouse {
		return m.updateMouse(mm)
	}
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		switch m.section {
		case capSecBrowse:
			if m.capList.IsFiltering() {
				var cmd tea.Cmd
				m.capList, _, cmd = m.capList.Update(msg)
				m.refreshDetail()
				return m, cmd
			}
		case capSecCustom:
			if m.customList.IsFiltering() {
				var cmd tea.Cmd
				m.customList, _, cmd = m.customList.Update(msg)
				m.refreshCustomDetail()
				return m, cmd
			}
		case capSecNeverAllow:
			if m.neverList.IsFiltering() {
				var cmd tea.Cmd
				m.neverList, _, cmd = m.neverList.Update(msg)
				return m, cmd
			}
		case capSecGuardsNet:
			if m.guardList.IsFiltering() {
				var cmd tea.Cmd
				m.guardList, _, cmd = m.guardList.Update(msg)
				return m, cmd
			}
		case capSecCount:
		}
		return m, nil
	}

	ks := km.String()
	if !m.IsCapturingInput() {
		allowArrowSec := m.section == capSecCustom || m.section == capSecNeverAllow
		switch ks {
		case "ctrl+s", "w":
			m.save()
			return m, nil
		case "left", "h":
			if allowArrowSec {
				m.section = (m.section - 1 + capSecCount) % capSecCount
				return m, nil
			}
		case "right", "l":
			if allowArrowSec {
				m.section = (m.section + 1) % capSecCount
				return m, nil
			}
		case "[":
			m.section = (m.section - 1 + capSecCount) % capSecCount
			return m, nil
		case "]":
			m.section = (m.section + 1) % capSecCount
			return m, nil
		}
	}

	switch m.section {
	case capSecBrowse:
		if !m.capList.IsFiltering() {
			switch ks {
			case "left", "right", "h", "l":
				var changed bool
				m.profileSel, changed = m.profileSel.Update(km)
				if changed {
					m.syncBrowseList()
					m.refreshDetail()
				}
				return m, nil
			case "p":
				m.profileSel.Next()
				m.syncBrowseList()
				m.refreshDetail()
				return m, nil
			case "space", " ", "enter":
				m.toggleHighlightedCapOnProfile()
				return m, nil
			}
		}
		var cmd tea.Cmd
		m.capList, _, cmd = m.capList.Update(km)
		m.refreshDetail()
		return m, cmd

	case capSecCustom:
		if !m.customList.IsFiltering() {
			switch ks {
			case "enter", "e":
				return m.openCustomForm(false)
			case "n":
				return m.openCustomForm(true)
			case "f":
				m.editFieldIdx = (m.editFieldIdx + 1) % len(customCapFieldNames)
				return m, nil
			case "x":
				m.deleteSelectedCustom()
				return m, nil
			}
		}
		var cmd tea.Cmd
		m.customList, _, cmd = m.customList.Update(km)
		m.refreshCustomDetail()
		return m, cmd

	case capSecNeverAllow:
		if !m.neverList.IsFiltering() {
			switch ks {
			case "a", "+":
				m.inputKind = capInputAddNeverAllow
				m.kvInput.Validate = func(_, v string) error {
					if strings.TrimSpace(v) == "" {
						return fmt.Errorf("path cannot be empty")
					}
					return nil
				}
				return m, m.kvInput.FocusPath("never_allow path: ", "~/.ssh", m.state.homeDir, m.state.cwd)
			case "e":
				m.inputKind = capInputAddNeverAllowEnv
				m.kvInput.Validate = func(_, v string) error {
					if strings.TrimSpace(v) == "" {
						return fmt.Errorf("env var name cannot be empty")
					}
					return nil
				}
				return m, m.kvInput.FocusSingle("never_allow_env var: ", "AWS_SECRET_ACCESS_KEY")
			case "x":
				m.removeSelectedNeverAllow()
				return m, nil
			}
		}
		var cmd tea.Cmd
		m.neverList, _, cmd = m.neverList.Update(km)
		return m, cmd

	case capSecGuardsNet:
		if !m.guardList.IsFiltering() {
			switch ks {
			case "left", "right", "h", "l":
				var changed bool
				m.targetSel, changed = m.targetSel.Update(km)
				if changed {
					m.refreshGuardList()
				}
				return m, nil
			case "1":
				m.setNetworkMode("outbound")
				return m, nil
			case "2":
				m.setNetworkMode("unrestricted")
				return m, nil
			case "3":
				m.setNetworkMode("none")
				return m, nil
			case "m":
				m.cycleNetworkMode()
				return m, nil
			case "p":
				m.inputKind = capInputAddPort
				m.kvInput.Validate = func(_, v string) error {
					p, err := strconv.Atoi(strings.TrimSpace(v))
					if err != nil || p < 1 || p > 65535 {
						return fmt.Errorf("port must be an integer 1..65535")
					}
					return nil
				}
				return m, m.kvInput.FocusSingle("Toggle port (1-65535): ", "443")
			case "space", " ", "enter":
				if it, ok := m.guardList.SelectedItem(); ok && it.Locked {
					m.errMsg = fmt.Sprintf("guard %q has type 'always' and cannot be unguarded", it.ID)
					return m, nil
				}
			}
		}
		var cmd tea.Cmd
		var toggled *tui.ListItem
		m.guardList, toggled, cmd = m.guardList.Update(km)
		if toggled != nil && !toggled.Locked {
			m.toggleGuard(toggled.ID, toggled.Selected)
		}
		return m, cmd

	case capSecCount:
	}
	return m, nil
}

func (m CapabilitiesModel) updateMouse(mm tea.MouseMsg) (CapabilitiesModel, tea.Cmd) {
	if !m.IsCapturingInput() {
		if idx, clicked := clickedSectionPill(m.zonePrefix, int(capSecCount), mm); clicked {
			m.section = capSection(idx)
			return m, nil
		}
	}
	mc, isLeftClick := mm.(tea.MouseClickMsg)
	isLeftClick = isLeftClick && mc.Button == tea.MouseLeft
	mw, isWheel := mm.(tea.MouseWheelMsg)

	switch m.section {
	case capSecBrowse:
		if isLeftClick && zone.DefaultManager != nil && m.zonePrefix != "" && zone.Get(m.zonePrefix+"prof-sel").InBounds(mm) {
			m.profileSel.Next()
			m.syncBrowseList()
			m.refreshDetail()
			return m, nil
		}
		if isWheel && zone.DefaultManager != nil && m.zonePrefix != "" && zone.Get(m.zonePrefix+"detail").InBounds(mm) {
			switch mw.Button {
			case tea.MouseWheelUp:
				m.detailViewport.ScrollUp(1)
				return m, nil
			case tea.MouseWheelDown:
				m.detailViewport.ScrollDown(1)
				return m, nil
			default:
			}
		}
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.capList, toggled, cmd = m.capList.Update(mm)
		m.refreshDetail()
		if toggled != nil && !m.capList.IsFiltering() {
			m.toggleHighlightedCapOnProfile()
		}
		return m, cmd
	case capSecCustom:
		if isWheel && zone.DefaultManager != nil && m.zonePrefix != "" && zone.Get(m.zonePrefix+"custom-detail").InBounds(mm) {
			switch mw.Button {
			case tea.MouseWheelUp:
				m.customDetailViewport.ScrollUp(1)
				return m, nil
			case tea.MouseWheelDown:
				m.customDetailViewport.ScrollDown(1)
				return m, nil
			default:
			}
		}
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.customList, toggled, cmd = m.customList.Update(mm)
		m.refreshCustomDetail()
		if toggled != nil && !m.customList.IsFiltering() {
			return m.openCustomForm(false)
		}
		return m, cmd
	case capSecNeverAllow:
		var cmd tea.Cmd
		m.neverList, _, cmd = m.neverList.Update(mm)
		return m, cmd
	case capSecGuardsNet:
		if isLeftClick && zone.DefaultManager != nil && m.zonePrefix != "" {
			for _, mode := range []string{"outbound", "unrestricted", "none"} {
				if zone.Get(m.zonePrefix + "net-" + mode).InBounds(mm) {
					m.setNetworkMode(mode)
					return m, nil
				}
			}
		}
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.guardList, toggled, cmd = m.guardList.Update(mm)
		if toggled != nil {
			if toggled.Locked {
				m.errMsg = fmt.Sprintf("guard %q has type 'always' and cannot be unguarded", toggled.ID)
				return m, nil
			}
			m.toggleGuard(toggled.ID, toggled.Selected)
		}
		return m, cmd
	case capSecCount:
	}
	return m, nil
}

func (m CapabilitiesModel) candidateRegistry(name string, def config.CapabilityDef) map[string]capability.Capability {
	defs := maps.Clone(m.state.cfg.Capabilities)
	if defs == nil {
		defs = map[string]config.CapabilityDef{}
	}
	defs[name] = def
	return capability.MergedRegistry(capability.FromConfigDefs(defs))
}

func applyCustomField(def *config.CapabilityDef, field, rawVal string) {
	switch field {
	case "extends":
		def.Extends = strings.TrimSpace(rawVal)
	case "combines":
		def.Combines = splitCSV(rawVal)
	case "readable":
		def.Readable = splitCSV(rawVal)
	case "writable":
		def.Writable = splitCSV(rawVal)
	case "deny":
		def.Deny = splitCSV(rawVal)
	case "env_allow":
		def.EnvAllow = splitCSV(rawVal)
	case "description":
		def.Description = strings.TrimSpace(rawVal)
	}
}

func (m CapabilitiesModel) updateInput(msg tea.Msg) (CapabilitiesModel, tea.Cmd) {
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

	if m.state.cfg == nil {
		m.state.cfg = &config.Config{ProfileSchema: true, DefaultContext: "default"}
	}

	switch m.inputKind {
	case capInputNewCustom:
		if m.state.cfg.Capabilities == nil {
			m.state.cfg.Capabilities = map[string]config.CapabilityDef{}
		}
		m.state.cfg.Capabilities[sub.Key] = config.CapabilityDef{Extends: sub.Value}
		m.dirty = true
		m.errMsg = ""
		m.infoMsg = fmt.Sprintf("Created custom capability %q (press w to save)", sub.Key)

	case capInputEditCustomField:
		field := customCapFieldNames[m.editFieldIdx]
		def := m.state.cfg.Capabilities[m.editingName]
		applyCustomField(&def, field, sub.Value)
		m.state.cfg.Capabilities[m.editingName] = def
		m.dirty = true
		m.errMsg = ""
		m.infoMsg = fmt.Sprintf("Updated %s.%s (press w to save)", m.editingName, field)

	case capInputAddNeverAllow:
		if !slices.Contains(m.state.cfg.NeverAllow, sub.Value) {
			m.state.cfg.NeverAllow = append(m.state.cfg.NeverAllow, sub.Value)
		}
		m.dirty = true
		m.errMsg = ""
		m.infoMsg = "Added never_allow " + sub.Value + " (press w to save)"

	case capInputAddNeverAllowEnv:
		if !slices.Contains(m.state.cfg.NeverAllowEnv, sub.Value) {
			m.state.cfg.NeverAllowEnv = append(m.state.cfg.NeverAllowEnv, sub.Value)
		}
		m.dirty = true
		m.errMsg = ""
		m.infoMsg = "Added never_allow_env " + sub.Value + " (press w to save)"

	case capInputAddPort:
		port, _ := strconv.Atoi(strings.TrimSpace(sub.Value))
		m.toggleAllowPort(port)

	case capInputNone:
	}

	createdCap := sub.Key
	isNewCap := m.inputKind == capInputNewCustom
	m.cancelInput()
	m.SyncFromState()
	if isNewCap && createdCap != "" {
		for idx, it := range m.customList.FilteredItems() {
			if it.ID == createdCap {
				m.customList.SetCursor(idx)
				m.refreshCustomDetail()
				break
			}
		}
	}
	return m, cmd
}

func (m *CapabilitiesModel) deleteSelectedCustom() {
	it, sel := m.customList.SelectedItem()
	if !sel || m.state.cfg == nil {
		return
	}
	delete(m.state.cfg.Capabilities, it.ID)
	m.dirty = true
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Deleted custom capability %q (press w to save)", it.ID)
	m.SyncFromState()
}

func (m *CapabilitiesModel) removeSelectedNeverAllow() {
	it, sel := m.neverList.SelectedItem()
	if !sel || m.state.cfg == nil {
		return
	}
	if path, ok := strings.CutPrefix(it.ID, "path:"); ok {
		m.state.cfg.NeverAllow = slices.DeleteFunc(m.state.cfg.NeverAllow, func(s string) bool { return s == path })
	} else if ev, ok := strings.CutPrefix(it.ID, "env:"); ok {
		m.state.cfg.NeverAllowEnv = slices.DeleteFunc(m.state.cfg.NeverAllowEnv, func(s string) bool { return s == ev })
	}
	m.dirty = true
	m.errMsg = ""
	m.infoMsg = "Removed rule (press w to save)"
	m.SyncFromState()
}

func (m *CapabilitiesModel) toggleGuard(name string, enable bool) {
	pol, ok := m.activeSandboxPolicy()
	if !ok || pol == nil {
		return
	}
	cp := *pol
	if enable {
		cp.Unguard = slices.DeleteFunc(slices.Clone(cp.Unguard), func(s string) bool { return s == name })
		if !slices.Contains(guards.DefaultGuardNames(), name) && !slices.Contains(cp.GuardsExtra, name) {
			cp.GuardsExtra = append(slices.Clone(cp.GuardsExtra), name)
		}
	} else {
		cp.GuardsExtra = slices.DeleteFunc(slices.Clone(cp.GuardsExtra), func(s string) bool { return s == name })
		if !slices.Contains(cp.Unguard, name) {
			cp.Unguard = append(slices.Clone(cp.Unguard), name)
		}
	}
	m.writeBackSandboxPolicy(&cp)
	m.dirty = true
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Updated guard %s -> %v (press w to save)", name, enable)
	m.refreshGuardList()
}

func (m *CapabilitiesModel) setNetworkMode(mode string) {
	pol, ok := m.activeSandboxPolicy()
	if !ok || pol == nil {
		return
	}
	if err := config.ValidateNetworkMode(mode); err != nil {
		m.errMsg = err.Error()
		return
	}
	cp := *pol
	if cp.Network == nil {
		cp.Network = &config.NetworkPolicy{Mode: mode}
	} else {
		np := *cp.Network
		np.Mode = mode
		cp.Network = &np
	}
	m.writeBackSandboxPolicy(&cp)
	m.dirty = true
	m.errMsg = ""
	m.infoMsg = "Network mode -> " + mode + " (press w to save)"
}

func (m *CapabilitiesModel) cycleNetworkMode() {
	pol, ok := m.activeSandboxPolicy()
	if !ok || pol == nil {
		return
	}
	cur := "outbound"
	if pol.Network != nil && pol.Network.Mode != "" {
		cur = pol.Network.Mode
	}
	modes := config.ValidNetworkModes
	idx := slices.Index(modes, cur)
	next := modes[(idx+1)%len(modes)]
	m.setNetworkMode(next)
}

func (m *CapabilitiesModel) toggleAllowPort(port int) {
	pol, ok := m.activeSandboxPolicy()
	if !ok || pol == nil {
		return
	}
	cp := *pol
	if cp.Network == nil {
		cp.Network = &config.NetworkPolicy{Mode: "outbound"}
	} else {
		np := *cp.Network
		np.AllowPorts = slices.Clone(np.AllowPorts)
		cp.Network = &np
	}
	if slices.Contains(cp.Network.AllowPorts, port) {
		cp.Network.AllowPorts = slices.DeleteFunc(cp.Network.AllowPorts, func(p int) bool { return p == port })
		m.infoMsg = fmt.Sprintf("Removed port %d (press w to save)", port)
	} else {
		cp.Network.AllowPorts = append(cp.Network.AllowPorts, port)
		m.infoMsg = fmt.Sprintf("Added port %d (press w to save)", port)
	}
	m.writeBackSandboxPolicy(&cp)
	m.dirty = true
	m.errMsg = ""
}

func (m *CapabilitiesModel) save() {
	if m.state.cfg == nil {
		m.errMsg = "no config loaded"
		return
	}
	m.state.cfg.ProfileSchema = true
	reg := capability.MergedRegistry(capability.FromConfigDefs(m.state.cfg.Capabilities))
	for _, name := range slices.Sorted(maps.Keys(m.state.cfg.Capabilities)) {
		if _, err := capability.ResolveOne(name, reg); err != nil {
			m.errMsg = err.Error()
			return
		}
	}
	for _, name := range slices.Sorted(maps.Keys(m.state.cfg.Contexts)) {
		ctx := m.state.cfg.Contexts[name]
		if _, err := capability.ResolveAll(ctx.Capabilities, reg, m.state.cfg.NeverAllow, m.state.cfg.NeverAllowEnv); err != nil {
			m.errMsg = fmt.Sprintf("profile %s: %v", name, err)
			return
		}
		if err := config.ValidateGateways("profiles."+name, ctx, m.state.cfg.NeverAllowEnv); err != nil {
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
	m.infoMsg = "Saved capabilities & sandbox settings"
	m.SyncFromState()
}

// View renders the Capabilities & Sandbox area.
func (m CapabilitiesModel) View(width, height int) string {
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
	lines = append(lines, formatSectionHeader(m.theme, "Capabilities & Sandbox"+dirtyTag, maxW))

	if m.errMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW))
	} else if m.infoMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW))
	}
	if m.customForm != nil {
		lines = append(lines, m.customForm.View())
		return strings.Join(lines, "\n")
	}
	if m.inputKind != capInputNone {
		lines = append(lines, m.kvInput.View(maxW))
		return strings.Join(lines, "\n")
	}

	secNames := []string{"Browse", "Custom Caps", "never_allow", "Guards & Network"}
	lines = append(lines, renderSectionPills(m.theme, m.zonePrefix, secNames, int(m.section), "([ / ] switch)", maxW))

	switch m.section {
	case capSecBrowse:
		profLine := m.renderProfileHeaderLine(maxW)
		lines = append(lines, profLine)
		if maxW >= 68 {
			leftBoxW, rightBoxW, leftInnerW, rightInnerW := splitBrowseWidths(maxW)
			availH := maxH - countRenderedLines(lines)
			paneH := max(availH-3, 1)
			if availH-3 < 1 && availH >= 3 {
				paneH = availH - 2
			}
			m.capList.SetSize(leftInnerW, paneH)
			leftBox := tui.RenderTitledBox(m.theme, "Capabilities", m.capList.View(), leftBoxW, paneH, true)
			vpView := clampLines(m.detailViewport.View(), rightInnerW, paneH)
			if zone.DefaultManager != nil && m.zonePrefix != "" && paneH+2 <= availH {
				vpView = zone.Mark(m.zonePrefix+"detail", vpView)
			}
			rightBox := tui.RenderTitledBox(m.theme, "Inspector", vpView, rightBoxW, paneH, false)
			lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, leftBox, " ", rightBox))
		} else {
			remH := max(maxH-len(lines)-1, 4)
			capH := max(remH/2, 2)
			detailH := max(remH-capH, 2)
			m.capList.SetSize(maxW, capH)
			lines = append(lines, m.capList.View(), clampLines(m.detailViewport.View(), maxW, detailH))
		}
		lines = append(lines, tui.RenderKeyHints(m.theme, "Space/Enter:toggle  /:filter  ←/→/p:profile  [/]:section  w:save", maxW))

	case capSecCustom:
		if maxW >= 68 {
			leftBoxW, rightBoxW, leftInnerW, rightInnerW := splitBrowseWidths(maxW)
			availH := maxH - countRenderedLines(lines)
			paneH := max(availH-3, 1)
			if availH-3 < 1 && availH >= 3 {
				paneH = availH - 2
			}
			m.customList.SetSize(leftInnerW, paneH)
			leftBox := tui.RenderTitledBox(m.theme, "Custom Capabilities", m.customList.View(), leftBoxW, paneH, true)
			vpView := clampLines(m.customDetailViewport.View(), rightInnerW, paneH)
			if zone.DefaultManager != nil && m.zonePrefix != "" && paneH+2 <= availH {
				vpView = zone.Mark(m.zonePrefix+"custom-detail", vpView)
			}
			rightBox := tui.RenderTitledBox(m.theme, "Definition", vpView, rightBoxW, paneH, false)
			lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, leftBox, " ", rightBox))
		} else {
			remH := max(maxH-len(lines)-1, 4)
			custH := max(remH/2, 2)
			detailH := max(remH-custH, 2)
			m.customList.SetSize(maxW, custH)
			lines = append(lines, m.customList.View(), clampLines(m.customDetailViewport.View(), maxW, detailH))
		}
		lines = append(lines, tui.RenderKeyHints(m.theme, "n:new  Enter/e:edit  x:del  /:filter  w:save", maxW))

	case capSecNeverAllow:
		gutter := ""
		if !m.theme.NoColor {
			gutter = m.theme.StatusInfo.Render("▎ ")
		}
		if maxW >= 68 {
			innerW := max(maxW-4, 20)
			paneH := max(maxH-len(lines)-3, 5)
			listH := max(paneH-4, 2)
			m.neverList.SetSize(innerW, listH)
			var boxLines []string
			boxLines = append(boxLines, m.neverList.View())
			boxLines = append(boxLines, tui.RenderDivider(m.theme, innerW))
			if sel, ok := m.neverList.SelectedItem(); ok {
				ruleKind := "Blocked filesystem path across all profiles"
				if sel.Badge == "never_allow_env" {
					ruleKind = "Blocked environment variable across all profiles"
				}
				boxLines = append(boxLines, tui.Truncate(gutter+m.theme.Title.Render(sel.Title+" ["+sel.Badge+"]: ")+m.theme.Muted.Render(ruleKind), innerW))
			} else {
				for _, wl := range tui.WrapText("Paths and env vars listed here are unconditionally blocked across all profiles.", max(innerW-2, 16)) {
					boxLines = append(boxLines, tui.Truncate(gutter+m.theme.Muted.Render(wl), innerW))
				}
			}
			boxLines = append(boxLines, tui.Truncate(gutter+m.theme.Muted.Render("Cannot be overridden by project .aide.yaml or runtime grants."), innerW))
			boxBody := clampLines(strings.Join(boxLines, "\n"), innerW, paneH)
			lines = append(lines, tui.RenderTitledBox(m.theme, "Global Never-Allow Rules (paths & env vars)", boxBody, maxW, paneH, true))
		} else {
			lines = append(lines, m.neverList.View())
		}
		lines = append(lines, tui.RenderKeyHints(m.theme, "a:add never_allow  e:add never_allow_env  x:del  w:save", maxW))

	case capSecGuardsNet:
		pol, _ := m.activeSandboxPolicy()
		netStr := "outbound"
		var portStrs []string
		if pol != nil && pol.Network != nil {
			netStr = nonEmpty(pol.Network.Mode, "outbound")
			for _, p := range pol.Network.AllowPorts {
				portStrs = append(portStrs, strconv.Itoa(p))
			}
		}
		lines = append(lines, m.targetSel.View(maxW))
		lines = append(lines, m.renderNetworkModeSelector(netStr, maxW))
		lines = append(lines, m.renderNetworkModeDesc(netStr, portStrs, maxW))
		if maxH >= 14 {
			lines = append(lines, tui.RenderDivider(m.theme, maxW))
		}

		descCard := m.renderSelectedGuardCard(maxW)
		descCardLines := strings.Count(descCard, "\n") + 1
		hasBottomDiv := maxH >= 14
		divReserve := 0
		if hasBottomDiv {
			divReserve = 1
		}
		guardListH := max(maxH-len(lines)-descCardLines-divReserve-1, 2)
		m.guardList.SetSize(maxW, guardListH)
		lines = append(lines, m.guardList.View())
		if hasBottomDiv {
			lines = append(lines, tui.RenderDivider(m.theme, maxW))
		}
		lines = append(lines, descCard)
		lines = append(lines, tui.RenderKeyHints(m.theme, "Left/Right:target  Space:toggle guard  1/2/3/m:network  p:port  w:save", maxW))

	case capSecCount:
	}

	return strings.Join(lines, "\n")
}

func (m CapabilitiesModel) renderProfileHeaderLine(maxW int) string {
	profName := nonEmpty(m.profileSel.Selected().Value, "default")
	sel := fmt.Sprintf("Profile: < %s >", profName)
	hint := " (←/→ or p to switch profile, Space/Enter to toggle capability)"
	var full string
	if m.theme.NoColor {
		full = m.theme.Text.Render(sel) + m.theme.Muted.Render(hint)
		if lipgloss.Width(full) > maxW {
			full = m.theme.Text.Render(tui.Truncate(sel+" (←/→/p:switch, Space/Enter:toggle)", maxW))
		}
	} else {
		styledSel := m.theme.Title.Render("Profile: ") + m.theme.KeyBadge.Render("< "+profName+" >")
		full = styledSel + m.theme.Muted.Render(hint)
		if lipgloss.Width(full) > maxW {
			full = tui.Truncate(styledSel+m.theme.Muted.Render(" (←/→/p:switch, Space/Enter:toggle)"), maxW)
		}
	}
	if zone.DefaultManager != nil && m.zonePrefix != "" {
		return zone.Mark(m.zonePrefix+"prof-sel", full)
	}
	return full
}

func (m CapabilitiesModel) renderNetworkModeSelector(active string, maxW int) string {
	opts := []struct {
		mode  string
		label string
	}{
		{"outbound", "1:Outbound (filtered)"},
		{"unrestricted", "2:Unrestricted"},
		{"none", "3:Offline (none)"},
	}
	var parts []string
	var rawParts []string
	for _, o := range opts {
		bullet := "( )"
		style := m.theme.Muted
		if o.mode == active {
			bullet = "(•)"
			style = m.theme.StatusOK
		}
		txt := bullet + " " + o.label
		rawParts = append(rawParts, txt)
		rendered := style.Render(txt)
		if zone.DefaultManager != nil && m.zonePrefix != "" {
			rendered = zone.Mark(m.zonePrefix+"net-"+o.mode, rendered)
		}
		parts = append(parts, rendered)
	}
	line := strings.Join(parts, "   ")
	if lipgloss.Width(line) <= maxW {
		return line
	}
	return tui.Truncate(strings.Join(rawParts, "  "), maxW)
}

func (m CapabilitiesModel) renderNetworkModeDesc(mode string, portStrs []string, maxW int) string {
	var desc string
	switch mode {
	case "unrestricted":
		desc = "Unrestricted: allows all outbound network connections"
	case "none":
		desc = "Offline (none): blocks all network access in sandbox"
	default:
		desc = "Outbound (filtered): allows HTTPS/API traffic; restricts LAN/local ports"
	}
	ports := fmt.Sprintf("Ports (p): %s", nonEmpty(strings.Join(portStrs, ","), "all"))
	full := desc + "   " + ports
	if lipgloss.Width(full) > maxW {
		full = ports + " — " + desc
	}
	return m.theme.Muted.Render(tui.Truncate(full, maxW))
}

func (m CapabilitiesModel) renderSelectedGuardCard(maxW int) string {
	it, ok := m.guardList.SelectedItem()
	if !ok {
		return m.theme.Muted.Render("(no guard selected)")
	}
	gutter := ""
	contentW := maxW
	if !m.theme.NoColor {
		gutter = m.theme.StatusInfo.Render("▎ ")
		contentW = max(maxW-2, 16)
	}
	title := fmt.Sprintf("Guard: %s [%s]", it.ID, it.Badge)
	descLines := tui.WrapText(nonEmpty(it.Description, "(no description)"), contentW)
	if len(descLines) > 2 {
		descLines = descLines[:2]
		descLines[1] = tui.Truncate(descLines[1], max(contentW-3, 1)) + "..."
	}
	if len(descLines) == 1 {
		statusLine := "Default seatbelt guard — press Space to toggle for this target."
		if it.Locked {
			statusLine = "Always-on immutable seatbelt guard — cannot be disabled."
		} else if it.Badge == "opt-in" {
			statusLine = "Opt-in seatbelt guard — press Space to enable or disable for this target."
		}
		descLines = append(descLines, statusLine)
	}
	for len(descLines) < 2 {
		descLines = append(descLines, "")
	}
	out := []string{
		tui.Truncate(gutter+m.theme.Title.Render(tui.Truncate(title, contentW)), maxW),
		tui.Truncate(gutter+m.theme.Muted.Render(tui.Truncate(descLines[0], contentW)), maxW),
		tui.Truncate(gutter+m.theme.Muted.Render(tui.Truncate(descLines[1], contentW)), maxW),
	}
	return strings.Join(out, "\n")
}

// Dirty reports whether unsaved capability/sandbox edits exist.
func (m CapabilitiesModel) Dirty() bool {
	return m.dirty
}

// CustomField returns the currently selected edit field name (for tests).
func (m CapabilitiesModel) CustomField() string {
	return customCapFieldNames[m.editFieldIdx]
}

func (m CapabilitiesModel) targetProfile() (string, config.Context, bool) {
	if m.state.cfg == nil || len(m.state.cfg.Contexts) == 0 {
		return "", config.Context{}, false
	}
	if profName := m.profileSel.Selected().Value; profName != "" {
		if ctx, ok := m.state.cfg.Contexts[profName]; ok {
			return profName, ctx, true
		}
	}
	profName := m.state.cfg.DefaultContext
	if profName != "" {
		if ctx, ok := m.state.cfg.Contexts[profName]; ok {
			return profName, ctx, true
		}
	}
	names := slices.Sorted(maps.Keys(m.state.cfg.Contexts))
	profName = names[0]
	return profName, m.state.cfg.Contexts[profName], true
}

func (m *CapabilitiesModel) toggleHighlightedCapOnProfile() {
	it, ok := m.capList.SelectedItem()
	if !ok {
		return
	}
	profName, ctx, found := m.targetProfile()
	if !found {
		m.errMsg = "no profile configured"
		return
	}
	capID := it.ID
	if slices.Contains(ctx.Capabilities, capID) {
		ctx.Capabilities = slices.DeleteFunc(slices.Clone(ctx.Capabilities), func(s string) bool { return s == capID })
	} else {
		ctx.Capabilities = append(slices.Clone(ctx.Capabilities), capID)
	}
	m.state.cfg.Contexts[profName] = ctx
	m.dirty = true
	m.errMsg = ""
	m.infoMsg = "Toggled " + capID + " on profile " + profName
	m.syncBrowseList()
	m.refreshDetail()
}

func (m CapabilitiesModel) openCustomForm(isNew bool) (CapabilitiesModel, tea.Cmd) {
	fs := &customCapFormState{isNew: isNew}
	if !isNew {
		it, sel := m.customList.SelectedItem()
		if !sel {
			m.errMsg = "select a custom capability first (built-ins cannot be edited)"
			return m, nil
		}
		if _, isBuiltin := capability.Builtins()[it.ID]; isBuiltin {
			m.errMsg = fmt.Sprintf("cannot edit built-in capability %q", it.ID)
			return m, nil
		}
		fs.origName = it.ID
		fs.name = it.ID
		if m.state.cfg != nil {
			if def, ok := m.state.cfg.Capabilities[it.ID]; ok {
				fs.description = def.Description
				fs.extends = def.Extends
				fs.combines = strings.Join(def.Combines, ", ")
				fs.readable = strings.Join(def.Readable, ", ")
				fs.writable = strings.Join(def.Writable, ", ")
				fs.deny = strings.Join(def.Deny, ", ")
				fs.envAllow = strings.Join(def.EnvAllow, ", ")
			}
		}
	}

	var group1Fields []huh.Field
	if isNew {
		group1Fields = append(group1Fields,
			huh.NewInput().
				Title("1. Capability Name").
				Placeholder("my-cap").
				Value(&fs.name).
				Validate(func(v string) error {
					name := strings.TrimSpace(v)
					if !config.IsGatewayName(name) {
						return fmt.Errorf("capability name must be alphanumeric/-/_")
					}
					if _, isBuiltin := capability.Builtins()[name]; isBuiltin {
						return fmt.Errorf("cannot overwrite built-in capability %q", name)
					}
					if m.state.cfg != nil {
						if _, exists := m.state.cfg.Capabilities[name]; exists {
							return fmt.Errorf("custom capability %q already exists", name)
						}
					}
					return nil
				}),
		)
	}
	group1Fields = append(group1Fields,
		huh.NewInput().
			Title("Description").
			Placeholder("Optional summary of what this capability grants").
			Value(&fs.description),
		huh.NewInput().
			Title("Extends (base capability)").
			Placeholder("e.g. k8s").
			Value(&fs.extends),
		huh.NewInput().
			Title("Combines (comma-separated capabilities)").
			Placeholder("e.g. git, docker").
			Value(&fs.combines).
			Validate(func(v string) error {
				if strings.TrimSpace(fs.extends) != "" && strings.TrimSpace(v) != "" {
					return fmt.Errorf("extends and combines are mutually exclusive")
				}
				return nil
			}),
	)

	group2Fields := []huh.Field{
		huh.NewInput().
			Title("Readable paths (comma-separated)").
			Placeholder("~/..., /opt/tools").
			Value(&fs.readable),
		huh.NewInput().
			Title("Writable paths (comma-separated)").
			Placeholder("~/.kube, ~/work").
			Value(&fs.writable),
		huh.NewInput().
			Title("Denied paths (comma-separated)").
			Placeholder("~/.ssh").
			Value(&fs.deny),
		huh.NewInput().
			Title("Allowed Env Vars (comma-separated)").
			Placeholder("KUBECONFIG, AWS_PROFILE").
			Value(&fs.envAllow),
	}

	form := huh.NewForm(
		huh.NewGroup(group1Fields...),
		huh.NewGroup(group2Fields...),
	).
		WithTheme(tui.NewAideHuhTheme(m.theme)).
		WithKeyMap(tui.NewAideHuhKeyMap()).
		WithWidth(m.width).
		WithHeight(max(m.height-4, 8))
	m.customForm = form
	m.customFormState = fs
	m.errMsg = ""
	return m, form.Init()
}

func (m CapabilitiesModel) updateCustomForm(msg tea.Msg) (CapabilitiesModel, tea.Cmd) {
	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "esc" {
		m.clearCustomForm()
		return m, nil
	}
	formModel, cmd := m.customForm.Update(msg)
	if f, ok := formModel.(*huh.Form); ok {
		m.customForm = f
	}
	switch m.customForm.State {
	case huh.StateAborted:
		m.clearCustomForm()
		return m, nil
	case huh.StateCompleted:
		m.applyCustomForm()
		return m, nil
	default:
		return m, cmd
	}
}

func (m *CapabilitiesModel) applyCustomForm() {
	defer m.clearCustomForm()
	if m.customFormState == nil {
		return
	}
	fs := m.customFormState
	name := strings.TrimSpace(fs.name)
	if !fs.isNew {
		name = fs.origName
	}
	if !config.IsGatewayName(name) {
		m.errMsg = "capability name must be alphanumeric/-/_"
		return
	}
	if _, isBuiltin := capability.Builtins()[name]; isBuiltin {
		m.errMsg = fmt.Sprintf("cannot overwrite built-in capability %q", name)
		return
	}
	if m.state.cfg == nil {
		m.state.cfg = &config.Config{ProfileSchema: true, DefaultContext: "default"}
	}
	def := config.CapabilityDef{
		Description: strings.TrimSpace(fs.description),
		Extends:     strings.TrimSpace(fs.extends),
		Combines:    splitCSV(fs.combines),
		Readable:    splitCSV(fs.readable),
		Writable:    splitCSV(fs.writable),
		Deny:        splitCSV(fs.deny),
		EnvAllow:    splitCSV(fs.envAllow),
	}
	cand := m.candidateRegistry(name, def)
	if _, err := capability.ResolveOne(name, cand); err != nil {
		m.errMsg = err.Error()
		return
	}
	if m.state.cfg.Capabilities == nil {
		m.state.cfg.Capabilities = map[string]config.CapabilityDef{}
	}
	m.state.cfg.Capabilities[name] = def
	m.dirty = true
	m.errMsg = ""
	if fs.isNew {
		m.infoMsg = fmt.Sprintf("Created custom capability %q (press w to save)", name)
	} else {
		m.infoMsg = fmt.Sprintf("Updated custom capability %q (press w to save)", name)
	}
	m.SyncFromState()
	for idx, it := range m.customList.FilteredItems() {
		if it.ID == name {
			m.customList.SetCursor(idx)
			m.refreshCustomDetail()
			break
		}
	}
}
