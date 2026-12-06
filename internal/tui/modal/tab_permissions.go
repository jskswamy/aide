package modal

import (
	"context"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/sessionctl"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
	zone "github.com/lrstanley/bubblezone/v2"
)

var (
	permZoneSeq     uint64
	customCapNameRE = regexp.MustCompile(`^[a-z0-9][a-z0-9_-]*$`)
)

type permSection int

const (
	permSecCaps permSection = iota
	permSecPaths
	permSecGuards
	permSecNetwork
	permSecCount
)

type stagedPathRef struct {
	kind PathKind
	path string
}

type pathItemMeta struct {
	kind          PathKind
	path          string
	staged        bool
	locked        bool
	pendingStaged []stagedPathRef
}

type portItemMeta struct {
	port   int
	staged bool
}

type permInputKind int

const (
	permInputNone permInputKind = iota
	permInputReadPath
	permInputWritePath
	permInputDenyPath
	permInputPort
	permInputVariants
	permInputCreateCap
)

// PermissionsModel is the BubbleTea sub-model for Tab 1 (Tools & Folders).
type PermissionsModel struct {
	draft    *DraftState
	registry map[string]capability.Capability
	theme    tui.Theme

	section   permSection
	scopeSel  tui.Selector
	netPicker tui.NetworkModePicker

	capList       tui.FilterList
	pathList      tui.FilterList
	pathTreeWidth int
	guardList     tui.FilterList
	portList      tui.FilterList
	netFocusPorts bool

	input          tui.KeyValueInput
	inputKind      permInputKind
	targetCap      string
	createCapWrite bool
	createCapFunc  func(ctx context.Context, spec CustomCapabilitySpec) (capability.Capability, error)
	errMsg         string
	infoMsg        string
	zonePrefix     string
}

// NewPermissionsModel creates Tab 1's sub-model backed by draft and registry.
func NewPermissionsModel(draft *DraftState, registry map[string]capability.Capability, theme tui.Theme) PermissionsModel {
	tui.EnsureZoneManager()
	if len(registry) == 0 {
		registry = capability.Builtins()
	}
	scopeSel := tui.NewSelector(theme, "Scope", []tui.SelectorOption{
		{Value: string(session.ScopeSession), Label: "this session only"},
		{Value: string(session.ScopeProject), Label: ".aide.yaml", Hint: "project"},
		{Value: string(session.ScopeProfile), Label: "profile", Hint: "global"},
	})
	netPicker := tui.NewNetworkModePicker(theme)
	if draft != nil {
		netPicker.SelectValue(draft.EffectiveNetworkMode())
	}

	m := PermissionsModel{
		draft:      draft,
		registry:   registry,
		theme:      theme,
		scopeSel:   scopeSel,
		netPicker:  netPicker,
		capList:    tui.NewFilterList(theme, nil),
		pathList:   tui.NewFilterList(theme, nil),
		guardList:  tui.NewFilterList(theme, nil),
		portList:   tui.NewFilterList(theme, nil),
		input:      tui.NewKeyValueInput(theme),
		zonePrefix: fmt.Sprintf("perm-%d-", atomic.AddUint64(&permZoneSeq, 1)),
	}
	m.capList.EmptyText = "(no capabilities)"
	m.pathList.EmptyText = "(no extra paths)"
	m.pathList.ExternalFilter = true
	m.pathList.AlignBadgesAcrossAll = true
	m.pathTreeWidth = 72
	m.guardList.EmptyText = "(no guards)"
	m.guardList.HideDescription = true
	m.portList.EmptyText = "(no allow_ports)"
	m.Refresh()
	return m
}

// Init implements tea.Model-style initialization.
func (m PermissionsModel) Init() tea.Cmd {
	return nil
}

// SetCreateCapFunc wires the optional custom capability persistence callback.
func (m *PermissionsModel) SetCreateCapFunc(fn func(ctx context.Context, spec CustomCapabilitySpec) (capability.Capability, error)) {
	m.createCapFunc = fn
}

// SetRegistry updates the capability registry used by Tab 1.
func (m *PermissionsModel) SetRegistry(reg map[string]capability.Capability) {
	if len(reg) == 0 {
		reg = capability.Builtins()
	}
	m.registry = reg
}

// ScopeZoneID returns the bubblezone ID used for the clickable scope selector.
func (m PermissionsModel) ScopeZoneID() string {
	return m.zonePrefix + "scope-sel"
}

// StartCreateCapFromEPERM opens an inline two-field prompt pre-filled with a
// suggested capability slug and tilde-collapsed grant path from sugg.
func (m *PermissionsModel) StartCreateCapFromEPERM(sugg EPERMSuggestion) tea.Cmd {
	grantPath := sugg.GrantPath
	if grantPath == "" {
		grantPath = inferGrantPath(sugg.Path)
	}
	homeDir := ""
	if m.draft != nil {
		homeDir = m.draft.HomeDir
	}
	tildePath := homepath.Tilde(grantPath, homeDir)
	slug := SuggestCapabilityName(grantPath, m.registry)
	pathLabel := "Readable path: "
	if sugg.Write {
		pathLabel = "Writable path: "
	}

	m.inputKind = permInputCreateCap
	m.createCapWrite = sugg.Write
	m.errMsg = ""
	m.infoMsg = ""

	write := sugg.Write
	m.input.Validate = func(key, val string) error {
		name := strings.TrimSpace(key)
		if name == "" {
			return fmt.Errorf("capability name cannot be empty")
		}
		if !customCapNameRE.MatchString(name) {
			return fmt.Errorf("capability name %q must match [a-z0-9][a-z0-9_-]*", name)
		}
		if _, isBuiltin := capability.Builtins()[name]; isBuiltin {
			return fmt.Errorf("capability %q is a built-in and cannot be overridden", name)
		}
		if _, exists := m.registry[name]; exists {
			return fmt.Errorf("capability %q already exists", name)
		}
		p := strings.TrimSpace(val)
		if p == "" {
			return fmt.Errorf("path cannot be empty")
		}
		if strings.ContainsAny(p, "\x00\r\n") {
			return fmt.Errorf("invalid path %q", val)
		}
		if m.draft != nil {
			vars := m.draft.PathVars()
			if session.MatchesNeverAllowWithVars(p, m.draft.NeverAllow, vars) {
				return fmt.Errorf("path %q is blocked by never_allow", val)
			}
			if err := session.CheckControlPlanePath(p, write, vars); err != nil {
				return err
			}
		}
		return nil
	}
	cmd := m.input.FocusDouble("Capability name: ", slug, pathLabel, tildePath)
	m.input.SetValues(slug, tildePath)
	return cmd
}

// SetTheme updates styles on the model and all child widgets.
func (m *PermissionsModel) SetTheme(theme tui.Theme) {
	m.theme = theme
	m.scopeSel.SetTheme(theme)
	m.netPicker.SetTheme(theme)
	m.capList.SetTheme(theme)
	m.pathList.SetTheme(theme)
	m.guardList.SetTheme(theme)
	m.portList.SetTheme(theme)
	m.input.SetTheme(theme)
}

// CanConsumeEnter reports whether pressing Enter in the current section
// performs an item selection rather than opening the confirmation gate when
// changes are already staged.
func (m PermissionsModel) CanConsumeEnter() bool {
	if m.draft == nil || m.section != permSecNetwork || m.netFocusPorts {
		return false
	}
	hl := m.netPicker.Highlighted().Value
	return hl != "" && hl != m.netPicker.Value()
}

// InNetworkSection reports whether Tab 1 is currently displaying the Network section.
func (m PermissionsModel) InNetworkSection() bool {
	return m.section == permSecNetwork
}

// SelectSection activates a Permissions sub-section by name.
func (m *PermissionsModel) SelectSection(name string) bool {
	switch strings.ToLower(strings.TrimSpace(name)) {
	case "capabilities", "caps":
		m.section = permSecCaps
	case "paths", "sandbox":
		m.section = permSecPaths
	case "guards":
		m.section = permSecGuards
	case "network":
		m.section = permSecNetwork
	default:
		return false
	}
	m.errMsg = ""
	m.infoMsg = ""
	return true
}

// SelectCapability moves the capability list cursor to name if present.
func (m *PermissionsModel) SelectCapability(name string) bool {
	return m.capList.SelectByID(name)
}

// IsCapturingInput reports whether a text filter or path/port/variant input
// is currently focused.
func (m PermissionsModel) IsCapturingInput() bool {
	if m.input.IsCapturing() {
		return true
	}
	switch m.section {
	case permSecCaps:
		return m.capList.IsFiltering()
	case permSecPaths:
		return m.pathList.IsFiltering()
	case permSecGuards:
		return m.guardList.IsFiltering()
	case permSecNetwork:
		return m.portList.IsFiltering()
	default:
		return false
	}
}

// ClearActiveFilter clears any active filter text in the current section's list.
func (m *PermissionsModel) ClearActiveFilter() bool {
	var fl *tui.FilterList
	switch m.section {
	case permSecCaps:
		fl = &m.capList
	case permSecPaths:
		fl = &m.pathList
	case permSecGuards:
		fl = &m.guardList
	case permSecNetwork:
		fl = &m.portList
	default:
		return false
	}
	if fl.FilterValue() == "" {
		return false
	}
	fl.ClearFilter()
	if m.section == permSecPaths {
		m.syncPathTree()
	}
	return true
}

// Refresh rebuilds widget items from the shared DraftState.
func (m *PermissionsModel) Refresh() {
	if m.draft == nil {
		return
	}
	m.scopeSel.SelectValue(string(m.draft.EffectiveScope()))
	effNet := m.draft.EffectiveNetworkMode()
	m.netPicker.SyncSelected(effNet)
	if effNet != "outbound" {
		m.netFocusPorts = false
		m.netPicker.SetFocused(true)
	}
	m.capList.SetItems(m.buildCapItems())
	m.syncPathTree()
	m.guardList.SetItems(m.buildGuardItems())
	m.portList.SetItems(m.buildPortItems())
}

func (m *PermissionsModel) syncPathTree() {
	w := m.pathTreeWidth
	if w <= 0 {
		w = 72
	}
	scopeLabel := ""
	if m.draft != nil {
		scopeLabel = grantScopeLabel(m.draft.EffectiveScope(), "path")
	}
	m.pathList.SetItems(buildPathTreeItems(m.buildPathEntries(), m.pathList.FilterValue(), w, scopeLabel))
}

// UpdateTab implements TabModel for polymorphic modal hosting.
func (m PermissionsModel) UpdateTab(msg tea.Msg) (TabModel, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next, cmd
}

// Update processes BubbleTea messages for Tab 1.
func (m PermissionsModel) Update(msg tea.Msg) (PermissionsModel, tea.Cmd) {
	if ws, ok := msg.(tea.WindowSizeMsg); ok {
		maxW := max(ws.Width, 20)
		maxH := max(ws.Height, 4)
		listH := max(maxH-6, 2)
		if m.input.IsCapturing() || m.errMsg != "" {
			listH = max(listH-2, 1)
		}
		m.capList.SetSize(maxW, max(listH-2, 1))
		m.pathList.SetSize(maxW, listH)
		if m.pathTreeWidth != maxW {
			m.pathTreeWidth = maxW
			m.syncPathTree()
		}
		m.guardList.SetSize(maxW, max(listH-2, 1))
		m.portList.SetSize(maxW, max(listH-4, 1))
		m.input.SetWidth(maxW)
		return m, nil
	}

	if m.input.IsCapturing() {
		var sub tui.KeyValueSubmit
		var cmd tea.Cmd
		m.input, sub, cmd = m.input.Update(msg)
		if sub.Submitted {
			m.handleInputSubmit(sub.Key, sub.Value)
		} else if sub.Cancelled {
			m.inputKind = permInputNone
		}
		return m, cmd
	}

	if mm, isMouse := msg.(tea.MouseMsg); isMouse {
		return m.updateMouse(mm)
	}

	if pm, isPaste := msg.(tea.PasteMsg); isPaste {
		return m.updateActiveFilterPaste(pm)
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return m, nil
	}

	if !m.IsCapturingInput() {
		switch km.String() {
		case "left", "[", "h":
			m.section = (m.section - 1 + permSecCount) % permSecCount
			m.errMsg = ""
			m.infoMsg = ""
			return m, nil
		case "right", "]", "l":
			m.section = (m.section + 1) % permSecCount
			m.errMsg = ""
			m.infoMsg = ""
			return m, nil
		case "s":
			m.cycleScope()
			return m, nil
		}
	}

	switch m.section {
	case permSecCaps:
		return m.updateCaps(km)
	case permSecPaths:
		return m.updatePaths(km)
	case permSecGuards:
		return m.updateGuards(km)
	case permSecNetwork:
		return m.updateNetwork(km)
	default:
		return m, nil
	}
}

func (m PermissionsModel) updateActiveFilterPaste(pm tea.PasteMsg) (PermissionsModel, tea.Cmd) {
	var cmd tea.Cmd
	switch m.section {
	case permSecCaps:
		if m.capList.IsFiltering() {
			m.capList, _, cmd = m.capList.Update(pm)
		}
	case permSecPaths:
		if m.pathList.IsFiltering() {
			prevFilter := m.pathList.FilterValue()
			m.pathList, _, cmd = m.pathList.Update(pm)
			if m.pathList.FilterValue() != prevFilter {
				m.syncPathTree()
				m.pathList.SetCursor(0)
			}
		}
	case permSecGuards:
		if m.guardList.IsFiltering() {
			m.guardList, _, cmd = m.guardList.Update(pm)
		}
	case permSecNetwork:
		if m.portList.IsFiltering() {
			m.portList, _, cmd = m.portList.Update(pm)
		}
	default:
	}
	return m, cmd
}

func (m PermissionsModel) updateMouse(mm tea.MouseMsg) (PermissionsModel, tea.Cmd) {
	if mc, ok := mm.(tea.MouseClickMsg); ok && !m.IsCapturingInput() && mc.Button == tea.MouseLeft &&
		zone.DefaultManager != nil && m.zonePrefix != "" {
		if zone.Get(m.zonePrefix + "scope-sel").InBounds(mc) {
			m.cycleScope()
			return m, nil
		}
		for i := range int(permSecCount) {
			if zone.Get(m.zonePrefix + "sec-" + strconv.Itoa(i)).InBounds(mc) {
				m.section = permSection(i)
				m.errMsg = ""
				return m, nil
			}
		}
	}
	switch m.section {
	case permSecCaps:
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.capList, toggled, cmd = m.capList.Update(mm)
		if toggled != nil && m.draft != nil {
			if err := m.draft.ToggleCapability(toggled.ID); err != nil {
				m.errMsg = err.Error()
			} else {
				m.errMsg = ""
			}
			m.Refresh()
		}
		return m, cmd
	case permSecPaths:
		var cmd tea.Cmd
		m.pathList, _, cmd = m.pathList.Update(mm)
		return m, cmd
	case permSecGuards:
		var toggled *tui.ListItem
		var cmd tea.Cmd
		m.guardList, toggled, cmd = m.guardList.Update(mm)
		if toggled != nil && m.draft != nil {
			if err := m.draft.ToggleGuard(toggled.ID); err != nil {
				m.errMsg = err.Error()
			} else {
				m.errMsg = ""
			}
			m.Refresh()
		}
		return m, cmd
	case permSecNetwork:
		var picked bool
		var cmd tea.Cmd
		m.netPicker, picked, cmd = m.netPicker.Update(mm)
		if picked {
			m.netFocusPorts = false
			m.netPicker.SetFocused(true)
			m.applySelectedNetworkMode()
			return m, cmd
		}
		if m.draft != nil && m.draft.EffectiveNetworkMode() == "outbound" {
			prevCursor := m.portList.Cursor()
			var toggled *tui.ListItem
			m.portList, toggled, cmd = m.portList.Update(mm)
			if toggled != nil || m.portList.Cursor() != prevCursor {
				m.netFocusPorts = true
				m.netPicker.SetFocused(false)
			}
			return m, cmd
		}
		return m, nil
	case permSecCount:
	}
	return m, nil
}

func (m *PermissionsModel) cycleScope() {
	if m.draft == nil {
		return
	}
	m.scopeSel.Next()
	target := session.Scope(m.scopeSel.Selected().Value)
	if err := m.draft.SetScope(target); err != nil {
		m.errMsg = err.Error()
		m.scopeSel.SelectValue(string(m.draft.EffectiveScope()))
		return
	}
	m.errMsg = ""
	m.infoMsg = "Scope set to " + m.scopeSel.Selected().Label
	m.Refresh()
}

func (m PermissionsModel) updateCaps(km tea.KeyPressMsg) (PermissionsModel, tea.Cmd) {
	if !m.capList.IsFiltering() && km.String() == "v" {
		if m.draft == nil {
			return m, nil
		}
		sel, ok := m.capList.SelectedItem()
		if !ok {
			return m, nil
		}
		def := m.registry[sel.ID]
		if len(def.Variants) == 0 {
			m.errMsg = fmt.Sprintf("capability %q has no variants", sel.ID)
			return m, nil
		}
		if m.draft.EffectiveScope() == session.ScopeProfile {
			m.errMsg = "profile scope does not support capability variants; use session or project scope"
			return m, nil
		}
		var names []string
		validSet := make(map[string]bool, len(def.Variants))
		for _, v := range def.Variants {
			names = append(names, v.Name)
			validSet[v.Name] = true
		}
		capName := sel.ID
		validList := strings.Join(names, ", ")
		m.targetCap = capName
		m.inputKind = permInputVariants
		m.errMsg = ""
		m.input.Validate = func(_, val string) error {
			for _, part := range strings.Split(val, ",") {
				part = strings.TrimSpace(part)
				if part == "" {
					continue
				}
				if !validSet[part] {
					return fmt.Errorf("unknown variant %q for %s (valid: %s)", part, capName, validList)
				}
			}
			return nil
		}
		cmd := m.input.FocusSingle(
			fmt.Sprintf("Variants (%s): ", capName),
			strings.Join(names, ","),
		)
		return m, cmd
	}

	var toggled *tui.ListItem
	var cmd tea.Cmd
	m.capList, toggled, cmd = m.capList.Update(km)
	if toggled != nil && m.draft != nil {
		if err := m.draft.ToggleCapability(toggled.ID); err != nil {
			m.errMsg = err.Error()
		} else {
			m.errMsg = ""
		}
		m.Refresh()
	}
	return m, cmd
}

func (m PermissionsModel) updatePaths(km tea.KeyPressMsg) (PermissionsModel, tea.Cmd) {
	if !m.pathList.IsFiltering() {
		switch km.String() {
		case "backspace", "delete":
			m.removeSelectedPath()
			return m, nil
		case "space", " ":
			m.toggleSelectedPathMode()
			return m, nil
		case "a":
			return m.startPathInput(permInputReadPath, "Read path: ", "~/dir")
		case "w":
			return m.startPathInput(permInputWritePath, "Write path: ", "~/dir")
		case "x":
			return m.startPathInput(permInputDenyPath, "Deny path: ", "~/secret")
		case "d":
			m.removeSelectedPath()
			return m, nil
		}
	}
	prevFilter := m.pathList.FilterValue()
	var cmd tea.Cmd
	m.pathList, _, cmd = m.pathList.Update(km)
	if m.pathList.FilterValue() != prevFilter {
		m.syncPathTree()
		m.pathList.SetCursor(0)
	}
	return m, cmd
}

func (m PermissionsModel) startPathInput(kind permInputKind, prompt, placeholder string) (PermissionsModel, tea.Cmd) {
	m.inputKind = kind
	m.errMsg = ""
	m.infoMsg = ""
	m.input.Validate = func(_, val string) error {
		if strings.TrimSpace(val) == "" {
			return fmt.Errorf("path cannot be empty")
		}
		if kind != permInputDenyPath && m.draft != nil {
			vars := m.draft.PathVars()
			if session.MatchesNeverAllowWithVars(val, m.draft.NeverAllow, vars) {
				return fmt.Errorf("path %q is blocked by never_allow", val)
			}
			if err := session.CheckControlPlanePath(val, kind == permInputWritePath, vars); err != nil {
				return err
			}
		}
		return nil
	}
	homeDir, cwd := "", ""
	if m.draft != nil {
		homeDir = m.draft.HomeDir
		switch {
		case m.draft.Inspect != nil && m.draft.Inspect.Meta.CWD != "":
			cwd = m.draft.Inspect.Meta.CWD
		case m.draft.Baseline.CWD != "":
			cwd = m.draft.Baseline.CWD
		default:
			cwd = m.draft.ProjectRoot
		}
	}
	cmd := m.input.FocusPath(prompt, placeholder, homeDir, cwd)
	return m, cmd
}

func (m *PermissionsModel) toggleSelectedPathMode() {
	if m.draft == nil {
		return
	}
	sel, ok := m.pathList.SelectedItem()
	if !ok {
		return
	}
	meta, ok := sel.Meta.(pathItemMeta)
	if !ok {
		return
	}
	if meta.locked {
		m.errMsg = fmt.Sprintf("path %q is protected by never_allow", meta.path)
		return
	}
	targetID := ""
	switch meta.kind {
	case PathKindRead:
		_ = m.draft.RemoveStagedPath(PathKindRead, meta.path)
		if err := m.draft.AddPath(PathKindWrite, meta.path); err != nil {
			m.errMsg = err.Error()
			return
		}
		targetID = string(PathKindWrite) + ":" + meta.path
		m.errMsg = ""
		m.infoMsg = "Upgraded to writable: " + homepath.Tilde(meta.path, m.draft.HomeDir)
	case PathKindWrite:
		if meta.staged {
			_ = m.draft.RemoveStagedPath(PathKindWrite, meta.path)
			_ = m.draft.AddPath(PathKindRead, meta.path)
			targetID = string(PathKindRead) + ":" + meta.path
			m.errMsg = ""
			m.infoMsg = "Downgraded to read-only: " + homepath.Tilde(meta.path, m.draft.HomeDir)
		} else {
			m.errMsg = "Baseline writable path cannot be downgraded to RO in session scope (press d or x to deny)"
			return
		}
	case PathKindDeny:
		if meta.staged {
			_ = m.draft.RemoveStagedPath(PathKindDeny, meta.path)
			m.errMsg = ""
			m.infoMsg = "Unstaged deny: " + homepath.Tilde(meta.path, m.draft.HomeDir)
		}
	}
	m.Refresh()
	if targetID != "" {
		m.pathList.SelectByID(targetID)
	}
}

func (m *PermissionsModel) removeSelectedPath() {
	if m.draft == nil {
		return
	}
	sel, ok := m.pathList.SelectedItem()
	if !ok {
		return
	}
	meta, ok := sel.Meta.(pathItemMeta)
	if !ok {
		return
	}
	if !meta.staged && len(meta.pendingStaged) > 0 {
		for _, ref := range meta.pendingStaged {
			m.draft.RemoveStagedPath(ref.kind, ref.path)
		}
		m.errMsg = ""
		m.infoMsg = "Unstaged pending change(s): " + homepath.Tilde(meta.path, m.draft.HomeDir)
		m.Refresh()
		m.pathList.SelectByID(sel.ID)
		return
	}
	if meta.locked {
		m.errMsg = fmt.Sprintf("path %q is protected by never_allow", meta.path)
		return
	}
	targetID := ""
	if !meta.staged && meta.kind != PathKindDeny {
		targetID = string(PathKindDeny) + ":" + meta.path
	}
	if err := m.draft.DemoteActivePathToDenied(meta.kind, meta.path); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	portFocus := m.inputKind == permInputPort
	m.Refresh()
	if targetID != "" {
		m.pathList.SelectByID(targetID)
	}
	if portFocus {
		m.portList.SetCursor(0)
	}
}

func (m PermissionsModel) updateGuards(km tea.KeyPressMsg) (PermissionsModel, tea.Cmd) {
	var toggled *tui.ListItem
	var cmd tea.Cmd
	m.guardList, toggled, cmd = m.guardList.Update(km)
	if toggled != nil && m.draft != nil {
		if err := m.draft.ToggleGuard(toggled.ID); err != nil {
			m.errMsg = err.Error()
		} else {
			m.errMsg = ""
		}
		m.Refresh()
	}
	return m, cmd
}

func (m PermissionsModel) updateNetwork(km tea.KeyPressMsg) (PermissionsModel, tea.Cmd) {
	if !m.portList.IsFiltering() {
		switch km.String() {
		case "backspace", "delete":
			m.removeSelectedPort()
			return m, nil
		case "1", "2", "3", "m":
			var picked bool
			var cmd tea.Cmd
			m.netPicker, picked, cmd = m.netPicker.Update(km)
			if picked {
				m.netFocusPorts = false
				m.netPicker.SetFocused(true)
				m.applySelectedNetworkMode()
			}
			return m, cmd
		case "p":
			m.inputKind = permInputPort
			m.errMsg = ""
			m.input.Validate = func(_, val string) error {
				p, err := strconv.Atoi(strings.TrimSpace(val))
				if err != nil || p < 1 || p > 65535 {
					return fmt.Errorf("port must be an integer in [1, 65535]")
				}
				return nil
			}
			cmd := m.input.FocusSingle("Allow port: ", "5432")
			return m, cmd
		case "d":
			m.removeSelectedPort()
			return m, nil
		}

		if !m.netFocusPorts {
			isDown := km.String() == "down" || km.String() == "j"
			if isDown && m.netPicker.Cursor() == 2 && m.draft != nil &&
				m.draft.EffectiveNetworkMode() == "outbound" && len(m.portList.FilteredItems()) > 0 {
				m.netFocusPorts = true
				m.netPicker.SetFocused(false)
				m.portList.SetCursor(0)
				return m, nil
			}
			var picked bool
			var cmd tea.Cmd
			m.netPicker, picked, cmd = m.netPicker.Update(km)
			if picked {
				m.applySelectedNetworkMode()
			}
			return m, cmd
		}

		isUp := km.String() == "up" || km.String() == "k"
		if isUp && m.portList.Cursor() == 0 {
			m.netFocusPorts = false
			m.netPicker.SetFocused(true)
			m.netPicker.SetCursor(2)
			return m, nil
		}
	}
	var cmd tea.Cmd
	m.portList, _, cmd = m.portList.Update(km)
	return m, cmd
}

func (m *PermissionsModel) applySelectedNetworkMode() {
	if m.draft == nil {
		return
	}
	mode := m.netPicker.Value()
	if err := m.draft.SetNetworkMode(mode); err != nil {
		m.errMsg = err.Error()
		m.netPicker.SyncSelected(m.draft.EffectiveNetworkMode())
		return
	}
	m.errMsg = ""
	m.Refresh()
}

func (m *PermissionsModel) removeSelectedPort() {
	if m.draft == nil {
		return
	}
	sel, ok := m.portList.SelectedItem()
	if !ok {
		return
	}
	meta, ok := sel.Meta.(portItemMeta)
	if !ok {
		return
	}
	if !meta.staged {
		m.errMsg = fmt.Sprintf("port %d is inherited from baseline config; edit profile or project config to remove", meta.port)
		return
	}
	m.draft.RemoveStagedPort(meta.port)
	m.errMsg = ""
	m.Refresh()
	if len(m.portList.FilteredItems()) == 0 {
		m.netFocusPorts = false
		m.netPicker.SetFocused(true)
	}
}

func (m *PermissionsModel) handleInputSubmit(key, val string) {
	defer func() {
		m.inputKind = permInputNone
		m.targetCap = ""
		m.createCapWrite = false
	}()
	if m.draft == nil {
		return
	}
	var err error
	var info string
	switch m.inputKind {
	case permInputReadPath:
		err = m.draft.AddPath(PathKindRead, val)
		if err == nil {
			info = session.CheckGuardPathWarning(val, false, m.draft.EffectiveActiveGuards(), m.draft.PathVars())
			if info == "" {
				info = "Staged +read: " + homepath.Tilde(val, m.draft.HomeDir)
			}
		}
	case permInputWritePath:
		err = m.draft.AddPath(PathKindWrite, val)
		if err == nil {
			info = session.CheckGuardPathWarning(val, true, m.draft.EffectiveActiveGuards(), m.draft.PathVars())
			if info == "" {
				info = "Staged +write: " + homepath.Tilde(val, m.draft.HomeDir)
			}
		}
	case permInputDenyPath:
		err = m.draft.AddPath(PathKindDeny, val)
		if err == nil {
			info = "Staged +deny: " + homepath.Tilde(val, m.draft.HomeDir)
		}
	case permInputPort:
		var p int
		p, err = strconv.Atoi(strings.TrimSpace(val))
		if err == nil {
			err = m.draft.AddAllowPort(p)
			if err == nil {
				m.netFocusPorts = true
				m.netPicker.SetFocused(false)
			}
		}
	case permInputVariants:
		var vars []string
		for _, part := range strings.Split(val, ",") {
			part = strings.TrimSpace(part)
			if part != "" {
				vars = append(vars, part)
			}
		}
		err = m.draft.SetVariants(m.targetCap, vars)
		if err == nil && len(vars) > 0 && !m.draft.IsCapabilityEffective(m.targetCap) {
			_ = m.draft.AddCapability(m.targetCap)
		}
	case permInputCreateCap:
		name := strings.TrimSpace(key)
		pathVal := strings.TrimSpace(val)
		descPath := pathVal
		if m.draft.HomeDir != "" {
			descPath = homepath.Tilde(homepath.Expand(pathVal, m.draft.HomeDir), m.draft.HomeDir)
		}
		spec := CustomCapabilitySpec{
			Name:        name,
			Description: fmt.Sprintf("Custom capability for %s", descPath),
			Path:        pathVal,
			Write:       m.createCapWrite,
		}
		var created capability.Capability
		if m.createCapFunc != nil {
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			created, err = m.createCapFunc(ctx, spec)
			cancel()
		} else {
			created = capability.Capability{
				Name:        name,
				Description: spec.Description,
			}
			if m.createCapWrite {
				created.Writable = []string{descPath}
			} else {
				created.Readable = []string{descPath}
			}
		}
		if err == nil {
			if created.Name == "" {
				created.Name = name
			}
			if m.registry == nil {
				m.registry = make(map[string]capability.Capability)
			}
			m.registry[name] = created
			if m.draft.Inspect != nil {
				m.draft.Inspect.Available.Capabilities = append(m.draft.Inspect.Available.Capabilities, sessionctl.CapabilitySummary{
					Name:          created.Name,
					Description:   created.Description,
					ReadablePaths: slices.Clone(created.Readable),
					WritablePaths: slices.Clone(created.Writable),
				})
			}
			err = m.draft.AddCapability(name)
			if err == nil {
				info = fmt.Sprintf("Created & staged capability %q (%s) — press Enter/A to apply", name, pathVal)
			}
		}
	case permInputNone:
	}
	if err != nil {
		m.errMsg = err.Error()
		m.infoMsg = ""
		return
	}
	m.errMsg = ""
	m.infoMsg = info
	portFocus := m.inputKind == permInputPort
	var addedPathID string
	switch m.inputKind {
	case permInputReadPath:
		addedPathID = string(PathKindRead) + ":" + strings.TrimSpace(val)
	case permInputWritePath:
		addedPathID = string(PathKindWrite) + ":" + strings.TrimSpace(val)
	case permInputDenyPath:
		addedPathID = string(PathKindDeny) + ":" + strings.TrimSpace(val)
	default:
	}
	m.Refresh()
	if portFocus {
		m.portList.SetCursor(0)
	} else if addedPathID != "" && !m.pathList.SelectByID(addedPathID) && !m.selectPathByCanonical(val) {
		m.pathList.SetCursor(0)
	}
}

func (m *PermissionsModel) selectPathByCanonical(rawPath string) bool {
	homeDir := ""
	if m.draft != nil {
		homeDir = m.draft.HomeDir
	}
	wantKey := canonicalTreePathKey(homepath.Tilde(strings.TrimSpace(rawPath), homeDir))
	if wantKey == "" {
		return false
	}
	for _, it := range m.pathList.FilteredItems() {
		if it.NonSelectable {
			continue
		}
		if canonicalTreePathKey(it.SearchText) == wantKey {
			return m.pathList.SelectByID(it.ID)
		}
	}
	return false
}

// View renders Tab 1 safely within width x height.
func (m PermissionsModel) View(width, height int) string {
	maxW := max(width, 20)
	maxH := max(height, 4)

	var lines []string
	titleRendered := m.theme.SectionHeader.Render(tui.Truncate("Tools & Folders", maxW))
	scopeLine := m.scopeSel.View(maxW)
	if zone.DefaultManager != nil && m.zonePrefix != "" && width >= 20 {
		scopeLine = zone.Mark(m.zonePrefix+"scope-sel", scopeLine)
	}
	headerRows := 3
	if maxW >= 62 && lipgloss.Width(titleRendered)+2+lipgloss.Width(scopeLine) <= maxW {
		pad := strings.Repeat(" ", maxW-lipgloss.Width(titleRendered)-lipgloss.Width(scopeLine))
		lines = append(lines, titleRendered+pad+scopeLine)
		lines = append(lines, m.renderSectionTabs(maxW))
		headerRows = 2
	} else {
		lines = append(lines, titleRendered)
		lines = append(lines, m.renderSectionTabs(maxW))
		lines = append(lines, scopeLine)
	}
	if maxH >= 14 {
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
		headerRows++
	}

	var inputView string
	if m.input.IsCapturing() {
		in := m.input
		in.SetWidth(maxW)
		inputView = in.View(maxW)
	}
	var errView, infoView string
	if m.errMsg != "" {
		errView = tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW)
	} else if m.infoMsg != "" && maxH >= 10 {
		if strings.HasPrefix(m.infoMsg, "Note:") {
			infoView = tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: m.infoMsg}.Render(m.theme, maxW)
		} else {
			infoView = m.theme.Muted.Render(tui.Truncate(m.infoMsg, maxW))
		}
	}

	extraBottom := 0
	if inputView != "" {
		extraBottom += strings.Count(inputView, "\n") + 1
	}
	if errView != "" {
		extraBottom += strings.Count(errView, "\n") + 1
	}
	if infoView != "" {
		extraBottom += strings.Count(infoView, "\n") + 1
	}
	listH := max(maxH-1-headerRows-extraBottom, 1)

	switch m.section {
	case permSecCaps:
		fl := m.capList
		switch {
		case inputView == "" && maxH >= 12 && listH >= 5:
			fl.SetSize(maxW, max(listH-3, 1))
			lines = append(lines, fl.View())
			lines = append(lines, tui.RenderDivider(m.theme, maxW))
			lines = append(lines, m.renderSelectedCapDetail(maxW)...)
		case inputView == "" && maxH >= 8:
			fl.SetSize(maxW, max(listH-2, 1))
			lines = append(lines, fl.View())
			lines = append(lines, m.renderSelectedCapDetail(maxW)...)
		default:
			fl.SetSize(maxW, listH)
			lines = append(lines, fl.View())
		}
		if inputView == "" {
			lines = append(lines, tui.RenderKeyHints(m.theme, "space:toggle  v:variants  /:filter  s:scope  ←/→:sec", maxW))
		}
	case permSecPaths:
		if m.draft != nil && len(m.draft.DirectoryGrants) > 0 {
			lines = append(lines, m.theme.StatusInfo.Render(
				tui.Truncate(fmt.Sprintf("agent dir sync queued (%d)", len(m.draft.DirectoryGrants)), maxW),
			))
			listH = max(listH-1, 1)
		}
		fl := m.pathList
		hasPathDetail := inputView == "" && maxH >= 11 && listH >= 5
		if hasPathDetail {
			fl.SetSize(maxW, max(listH-3, 1))
		} else {
			fl.SetSize(maxW, listH)
		}
		if maxW != m.pathTreeWidth {
			scopeLabel := ""
			if m.draft != nil {
				scopeLabel = grantScopeLabel(m.draft.EffectiveScope(), "path")
			}
			fl.SetItems(buildPathTreeItems(m.buildPathEntries(), fl.FilterValue(), maxW, scopeLabel))
		}
		lines = append(lines, fl.View())
		if hasPathDetail {
			lines = append(lines, tui.RenderDivider(m.theme, maxW))
			lines = append(lines, m.renderSelectedPathDesc(maxW)...)
		}
		if inputView == "" {
			lines = append(lines, tui.RenderKeyHints(m.theme, "space:RO/RW  a:read  w:write  x:deny  d:remove/deny  ←/→:sec", maxW))
		}
	case permSecGuards:
		fl := m.guardList
		switch {
		case inputView == "" && maxH >= 12 && listH >= 5:
			fl.SetSize(maxW, max(listH-3, 1))
			lines = append(lines, fl.View())
			lines = append(lines, tui.RenderDivider(m.theme, maxW))
			lines = append(lines, m.renderSelectedGuardDesc(maxW)...)
		case inputView == "" && maxH >= 8:
			fl.SetSize(maxW, max(listH-2, 1))
			lines = append(lines, fl.View())
			lines = append(lines, m.renderSelectedGuardDesc(maxW)...)
		default:
			fl.SetSize(maxW, listH)
			lines = append(lines, fl.View())
		}
		if inputView == "" {
			lines = append(lines, tui.RenderKeyHints(m.theme, "space:toggle default/opt-in  [always, locked]  ←/→:sec", maxW))
		}
	case permSecNetwork:
		lines = append(lines, m.netPicker.View(maxW))
		effMode := "outbound"
		netStageTag := ""
		netStagePrefix := ""
		if m.draft != nil {
			effMode = m.draft.EffectiveNetworkMode()
			if m.draft.ChangeSet.NetworkMode != "" || m.draft.ChangeSet.UnrestrictedNetwork != nil {
				netScope := grantScopeLabel(m.draft.EffectiveScope(), "network")
				netStageTag = " [staged · " + netScope + "]"
				netStagePrefix = "[staged · " + netScope + "] "
			}
		}
		switch effMode {
		case "unrestricted":
			if inputView == "" && maxH >= 12 {
				lines = append(lines, tui.RenderDivider(m.theme, maxW))
				lines = append(lines, m.renderNetworkModeDesc("unrestricted", "All outbound and inbound ports are permitted in unrestricted mode.", netStagePrefix+"Switch to Outbound (filtered) to restrict traffic to specific ports, or Offline (none) to block external access.", maxW)...)
			} else if inputView == "" {
				lines = append(lines, m.theme.StatusInfo.Render(tui.Truncate("All outbound and inbound ports are permitted in unrestricted mode."+netStageTag, maxW)))
			}
			if inputView == "" {
				lines = append(lines, tui.RenderKeyHints(m.theme, "↑/↓:nav  space/m:mode  p:add port  ←/→:sec", maxW))
			}
		case "none":
			if inputView == "" && maxH >= 12 {
				lines = append(lines, tui.RenderDivider(m.theme, maxW))
				lines = append(lines, m.renderNetworkModeDesc("none", "All external network traffic is blocked in offline (none) mode.", netStagePrefix+"Localhost loopback remains available for local dev servers and tools.", maxW)...)
			} else if inputView == "" {
				lines = append(lines, m.theme.StatusWarn.Render(tui.Truncate("All external network traffic is blocked in offline (none) mode."+netStageTag, maxW)))
			}
			if inputView == "" {
				lines = append(lines, tui.RenderKeyHints(m.theme, "↑/↓:nav  space/m:mode  ←/→:sec", maxW))
			}
		default:
			portReserve := 4
			if maxH >= 14 {
				lines = append(lines, tui.RenderDivider(m.theme, maxW))
				portReserve = 5
			}
			lines = append(lines, m.theme.Title.Render(tui.Truncate("Allowed Outbound Ports (p:add  d:remove)"+netStageTag, maxW)))
			fl := m.portList
			fl.HideCursor = !m.netFocusPorts
			fl.SetSize(maxW, max(listH-portReserve, 1))
			lines = append(lines, fl.View())
			if inputView == "" {
				lines = append(lines, tui.RenderKeyHints(m.theme, "↑/↓:nav  space/m:mode  p:add port  d:rm port  ←/→:sec", maxW))
			}
		}
	default:
	}

	var bottomLines []string
	if inputView != "" {
		bottomLines = append(bottomLines, strings.Split(inputView, "\n")...)
	}
	if errView != "" {
		bottomLines = append(bottomLines, strings.Split(errView, "\n")...)
	} else if infoView != "" {
		bottomLines = append(bottomLines, strings.Split(infoView, "\n")...)
	}

	outLines := strings.Split(strings.Join(lines, "\n"), "\n")
	if len(bottomLines) > 0 {
		bodyBudget := max(maxH-len(bottomLines), 0)
		if len(outLines) > bodyBudget {
			outLines = outLines[:bodyBudget]
		}
		outLines = append(outLines, bottomLines...)
	}
	if len(outLines) > maxH {
		outLines = outLines[:maxH]
	}
	return strings.Join(outLines, "\n")
}

func (m PermissionsModel) renderSelectedCapDetail(maxW int) []string {
	var subDetail string
	if sel, ok := m.capList.SelectedItem(); ok {
		var insp *sessionctl.InspectResponse
		homeDir := ""
		if m.draft != nil {
			insp = m.draft.Inspect
			homeDir = m.draft.HomeDir
		}
		capDef, isCustom := resolveCapForRisk(sel.ID, m.registry, insp)
		subDetail = formatCapGrantsSummary(capDef, homeDir)
		if capability.IsHighAccess(capDef, isCustom) {
			if subDetail != "" {
				subDetail += "  •  [High Access]"
			} else {
				subDetail = "[High Access] Grants elevated access"
			}
		}
	}
	return m.renderSelectedItemDetail(m.capList, func(id string) string {
		return m.registry[id].Description
	}, subDetail, maxW)
}

func (m PermissionsModel) renderSelectedGuardDesc(maxW int) []string {
	subDetail := ""
	if sel, ok := m.guardList.SelectedItem(); ok {
		switch {
		case sel.Locked:
			subDetail = "Always-on immutable seatbelt guard — cannot be disabled."
		case sel.Selected:
			subDetail = "Active seatbelt guard — Space to disable for this scope."
		default:
			subDetail = "Inactive seatbelt guard — Space to enable for this scope."
		}
	}
	return m.renderSelectedItemDetail(m.guardList, func(id string) string {
		if g, ok := guards.GuardByName(id); ok {
			return g.Description()
		}
		return ""
	}, subDetail, maxW)
}

func (m PermissionsModel) renderSelectedPathDesc(maxW int) []string {
	sel, ok := m.pathList.SelectedItem()
	if !ok {
		return []string{"", ""}
	}
	fullTitle := sel.Title
	modeDesc := "Filesystem sandbox mount"
	if meta, mok := sel.Meta.(pathItemMeta); mok {
		homeDir := ""
		if m.draft != nil {
			homeDir = m.draft.HomeDir
		}
		fullTitle = homepath.Tilde(meta.path, homeDir)
		switch meta.kind {
		case PathKindRead:
			modeDesc = "Read-only sandbox path mount"
		case PathKindWrite:
			modeDesc = "Read-write sandbox path mount"
		case PathKindDeny:
			if meta.locked {
				modeDesc = "Unconditionally blocked by global never_allow rule"
			} else {
				modeDesc = "Explicitly denied inside the sandbox"
			}
		}
	}
	subDetail := "Keys: Space:toggle RO/RW  •  a:add RO  •  w:add RW  •  x:deny  •  d:remove"
	return m.renderItemDetailText(fullTitle, modeDesc, subDetail, maxW)
}

func (m PermissionsModel) renderNetworkModeDesc(mode, line1, line2 string, maxW int) []string {
	if m.theme.NoColor {
		return []string{
			m.theme.Muted.Render(tui.Truncate(mode+": "+line1, maxW)),
			m.theme.Muted.Render(tui.Truncate(line2, maxW)),
		}
	}
	contentW := max(maxW-2, 20)
	gutter := m.theme.StatusInfo.Render("▎ ")
	head := m.theme.Title.Render(mode+": ") + m.theme.Muted.Render(line1)
	return []string{
		tui.Truncate(gutter+head, maxW),
		tui.Truncate(gutter+m.theme.Muted.Render(tui.Truncate(line2, contentW)), maxW),
	}
}

func tildeCapPaths(paths []string, homeDir string) []string {
	if len(paths) == 0 {
		return nil
	}
	out := make([]string, len(paths))
	for i, p := range paths {
		if homeDir != "" {
			out[i] = homepath.Tilde(p, homeDir)
		} else {
			out[i] = p
		}
	}
	return out
}

func formatCapGrantsSummary(c capability.Capability, homeDir string) string {
	var parts []string
	if len(c.Writable) > 0 {
		parts = append(parts, "rw: "+strings.Join(tildeCapPaths(c.Writable, homeDir), ", "))
	}
	if len(c.Readable) > 0 {
		parts = append(parts, "ro: "+strings.Join(tildeCapPaths(c.Readable, homeDir), ", "))
	}
	if len(c.Deny) > 0 && len(parts) < 3 {
		parts = append(parts, "deny: "+strings.Join(tildeCapPaths(c.Deny, homeDir), ", "))
	}
	if len(c.EnvAllow) > 0 && len(parts) < 3 {
		parts = append(parts, "env: "+strings.Join(c.EnvAllow, ", "))
	}
	return strings.Join(parts, "  •  ")
}

func (m PermissionsModel) renderSelectedItemDetail(fl tui.FilterList, fallbackDesc func(string) string, subDetail string, maxW int) []string {
	sel, ok := fl.SelectedItem()
	if !ok {
		return []string{"", ""}
	}
	desc := sel.Description
	if desc == "" && fallbackDesc != nil {
		desc = fallbackDesc(sel.ID)
	}
	return m.renderItemDetailText(sel.Title, desc, subDetail, maxW)
}

func (m PermissionsModel) renderItemDetailText(title, desc, subDetail string, maxW int) []string {
	text := title
	if desc != "" {
		text += ": " + desc
	}
	if m.theme.NoColor {
		wrapped := tui.WrapText(text, maxW)
		out := make([]string, 2)
		for i := 0; i < 2 && i < len(wrapped); i++ {
			line := wrapped[i]
			if i == 1 && len(wrapped) > 2 {
				line = tui.Truncate(line+"...", maxW)
			}
			out[i] = m.theme.Muted.Render(tui.Truncate(line, maxW))
		}
		if len(wrapped) == 1 && subDetail != "" {
			out[1] = m.theme.Muted.Render(tui.Truncate(subDetail, maxW))
		}
		return out
	}

	contentW := max(maxW-2, 20)
	wrapped := tui.WrapText(text, contentW)
	gutter := m.theme.StatusInfo.Render("▎ ")
	out := make([]string, 2)
	for i := range 2 {
		if i >= len(wrapped) {
			if i == 1 && len(wrapped) == 1 && subDetail != "" {
				out[i] = tui.Truncate(gutter+m.theme.Muted.Render(tui.Truncate(subDetail, contentW)), maxW)
			} else {
				out[i] = tui.Truncate(gutter, maxW)
			}
			continue
		}
		line := wrapped[i]
		if i == 1 && len(wrapped) > 2 {
			line = tui.Truncate(line+"...", contentW)
		}
		var styled string
		if i == 0 {
			if rest, ok := strings.CutPrefix(line, title); ok {
				styled = m.theme.Title.Render(title) + m.theme.Muted.Render(rest)
			} else {
				styled = m.theme.Title.Render(line)
			}
		} else {
			styled = m.theme.Muted.Render(line)
		}
		out[i] = tui.Truncate(gutter+styled, maxW)
	}
	return out
}

func (m PermissionsModel) renderSectionTabs(maxW int) string {
	return renderSectionPills(
		m.theme,
		m.zonePrefix,
		[]string{"Caps", "Paths", "Guards", "Network"},
		[]string{"Cap", "Pth", "Grd", "Net"},
		[]string{"Cap", "Pth", "Grd", "Net"},
		int(m.section),
		maxW,
	)
}

func renderSectionPills(theme tui.Theme, zonePrefix string, names, compactNames, tightNames []string, activeIdx, maxW int) string {
	return tui.RenderSectionPills(theme, tui.SectionPillsSpec{
		ZonePrefix:   zonePrefix,
		Names:        names,
		CompactNames: compactNames,
		TightNames:   tightNames,
		Active:       activeIdx,
		Hints:        []string{"(←/→ or [/] switch, or click)", "(←/→ or [/] switch)", "(←/→)"},
		MinPrefixW:   54,
	}, maxW)
}

func (m PermissionsModel) buildCapItems() []tui.ListItem {
	if m.draft == nil {
		return nil
	}
	namesMap := make(map[string]bool)
	for name := range m.registry {
		namesMap[name] = true
	}
	sourceMap := make(map[string]string)
	descMap := make(map[string]string)
	varMap := make(map[string][]string)
	suggestedMap := make(map[string]bool)

	if m.draft.Inspect != nil {
		for _, c := range m.draft.Inspect.Available.Capabilities {
			namesMap[c.Name] = true
			descMap[c.Name] = c.Description
		}
		for _, c := range m.draft.Inspect.Effective.ActiveCaps {
			namesMap[c.Name] = true
			if c.Source != "" {
				sourceMap[c.Name] = c.Source
			}
			if len(c.Variants) > 0 {
				varMap[c.Name] = c.Variants
			}
		}
		for _, c := range m.draft.Inspect.Effective.SuggestedCaps {
			namesMap[c.Name] = true
			suggestedMap[c.Name] = true
			if sourceMap[c.Name] == "" {
				sourceMap[c.Name] = "detected"
			}
		}
	}

	names := slices.Sorted(maps.Keys(namesMap))
	// Sort once by baseline state: suggested first, then baseline-active, then alphabetical.
	// Ranking on baseline (not live effective) state keeps rows frozen in place while toggling.
	slices.SortStableFunc(names, func(a, b string) int {
		aRank := capSortRank(m.draft.IsCapabilityActiveBaseline(a), suggestedMap[a])
		bRank := capSortRank(m.draft.IsCapabilityActiveBaseline(b), suggestedMap[b])
		if aRank != bRank {
			return aRank - bRank
		}
		return strings.Compare(a, b)
	})

	scope := m.draft.EffectiveScope()
	capScopeLabel := grantScopeLabel(scope, "cap")
	items := make([]tui.ListItem, 0, len(names))
	for _, name := range names {
		def, isCustom := resolveCapForRisk(name, m.registry, m.draft.Inspect)
		desc := descMap[name]
		if desc == "" {
			desc = def.Description
		} else if def.Description == "" {
			def.Description = desc
		}
		active := m.draft.IsCapabilityEffective(name)
		if def.IsRetired() && !active && !suggestedMap[name] {
			continue
		}
		isStaged := slices.Contains(m.draft.ChangeSet.WithCaps, name) || slices.Contains(m.draft.ChangeSet.WithoutCaps, name)
		stagedVars := m.draft.ChangeSet.Variants[name]
		var pills []string
		if capability.IsHighAccess(def, isCustom) {
			pills = append(pills, "High Access")
		}
		if isStaged {
			pills = append(pills, "staged")
		} else if src := sourceMap[name]; src != "" {
			pills = append(pills, src)
		}
		if len(stagedVars) > 0 {
			pills = append(pills, "var:"+strings.Join(stagedVars, ","))
		} else if len(varMap[name]) > 0 {
			pills = append(pills, "var:"+strings.Join(varMap[name], ","))
		}
		if isStaged {
			pills = append(pills, capScopeLabel)
		} else if len(stagedVars) > 0 {
			pills = append(pills, grantScopeLabel(scope, "variants"))
		}
		badge := strings.Join(pills, "] [")
		items = append(items, tui.ListItem{
			ID:          name,
			Title:       name,
			Description: desc,
			Badge:       badge,
			Selected:    active,
			Checkable:   true,
		})
	}
	return items
}

func capSortRank(active, suggested bool) int {
	if suggested && !active {
		return 0
	}
	if active {
		return 1
	}
	return 2
}

func joinBadge(a, b string) string {
	if a == "" {
		return b
	}
	if b == "" {
		return a
	}
	return a + " " + b
}

func (m PermissionsModel) buildPathEntries() []pathEntry {
	if m.draft == nil {
		return nil
	}
	var entries []pathEntry
	pathScope := grantScopeLabel(m.draft.EffectiveScope(), "path")
	add := func(kind PathKind, tag, p string, staged, locked bool) {
		badge := tag
		if staged {
			badge += " staged] [" + pathScope
		}
		if locked {
			badge += " never_allow"
		}
		id := string(kind) + ":" + p
		if locked {
			id = "locked:" + p
		}
		display := homepath.Tilde(p, m.draft.HomeDir)
		entries = append(entries, pathEntry{
			id:      id,
			display: display,
			badge:   badge,
			meta:    pathItemMeta{kind: kind, path: p, staged: staged, locked: locked},
		})
	}

	for _, p := range m.draft.ChangeSet.ExtraReadable {
		add(PathKindRead, "RO", p, true, false)
	}
	for _, p := range m.draft.ChangeSet.ExtraWritable {
		add(PathKindWrite, "RW", p, true, false)
	}
	for _, p := range m.draft.ChangeSet.ExtraDenied {
		add(PathKindDeny, "DENY", p, true, false)
	}
	if m.draft.Inspect != nil {
		for _, p := range m.draft.Inspect.Effective.ReadablePaths {
			if !slices.Contains(m.draft.ChangeSet.ExtraReadable, p) &&
				!slices.Contains(m.draft.ChangeSet.ExtraWritable, p) &&
				!slices.Contains(m.draft.ChangeSet.ExtraDenied, p) {
				add(PathKindRead, "RO", p, false, false)
			}
		}
		for _, p := range m.draft.Inspect.Effective.WritablePaths {
			if !slices.Contains(m.draft.ChangeSet.ExtraWritable, p) &&
				!slices.Contains(m.draft.ChangeSet.ExtraDenied, p) {
				add(PathKindWrite, "RW", p, false, false)
			}
		}
		for _, p := range m.draft.Inspect.Effective.DeniedPaths {
			if !slices.Contains(m.draft.ChangeSet.ExtraDenied, p) {
				add(PathKindDeny, "DENY", p, false, false)
			}
		}
	}
	for _, p := range m.draft.NeverAllow {
		add(PathKindDeny, "LOCKED", p, false, true)
	}
	return entries
}

func (m PermissionsModel) buildGuardItems() []tui.ListItem {
	if m.draft == nil {
		return nil
	}
	var list []sessionctl.GuardSummary
	if m.draft.Inspect != nil && len(m.draft.Inspect.Available.Guards) > 0 {
		list = slices.Clone(m.draft.Inspect.Available.Guards)
	} else {
		for _, g := range guards.AllGuards() {
			list = append(list, sessionctl.GuardSummary{
				Name:   g.Name(),
				Type:   g.Type(),
				Active: g.Type() == "always" || g.Type() == "default",
			})
		}
	}

	slices.SortStableFunc(list, func(a, b sessionctl.GuardSummary) int {
		if c := guardClassRank(a.Type) - guardClassRank(b.Type); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})

	items := make([]tui.ListItem, 0, len(list))
	guardScope := grantScopeLabel(m.draft.EffectiveScope(), "guard")
	for _, gs := range list {
		eff := m.draft.IsGuardEffective(gs.Name)
		badge := gs.Type
		if gs.Type == "always" {
			badge = "always, locked"
		} else if slices.Contains(m.draft.ChangeSet.Unguard, gs.Name) || slices.Contains(m.draft.ChangeSet.Reguard, gs.Name) {
			badge += " staged] [" + guardScope
		}
		desc := ""
		if g, ok := guards.GuardByName(gs.Name); ok {
			desc = g.Description()
		}
		items = append(items, tui.ListItem{
			ID:          gs.Name,
			Title:       gs.Name,
			Description: desc,
			Badge:       badge,
			Selected:    eff,
			Checkable:   true,
			// Do not set Locked: true so pressing space/enter triggers ToggleGuard
			// and surfaces the explicit always-on refusal error banner.
		})
	}
	return items
}

func guardClassRank(typ string) int {
	switch typ {
	case "default":
		return 0
	case "opt-in":
		return 1
	case "always":
		return 2
	default:
		return 3
	}
}

func (m PermissionsModel) buildPortItems() []tui.ListItem {
	if m.draft == nil {
		return nil
	}
	var items []tui.ListItem
	var basePorts []int
	if m.draft.Inspect != nil {
		basePorts = m.draft.Inspect.Effective.AllowPorts
	}
	for _, p := range basePorts {
		if slices.Contains(m.draft.ChangeSet.AllowPorts, p) {
			continue
		}
		items = append(items, tui.ListItem{
			ID:    strconv.Itoa(p),
			Title: strconv.Itoa(p),
			Badge: "baseline",
			Meta:  portItemMeta{port: p, staged: false},
		})
	}
	portScope := grantScopeLabel(m.draft.EffectiveScope(), "port")
	for _, p := range m.draft.ChangeSet.AllowPorts {
		items = append(items, tui.ListItem{
			ID:    strconv.Itoa(p),
			Title: strconv.Itoa(p),
			Badge: "staged] [" + portScope,
			Meta:  portItemMeta{port: p, staged: true},
		})
	}
	return items
}

func middleTruncatePath(p string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	if lipgloss.Width(p) <= maxW {
		return p
	}
	runes := []rune(p)
	if maxW <= 5 {
		if maxW == 1 {
			return "…"
		}
		tailLen := min(maxW-1, len(runes))
		for tailLen > 0 {
			cand := "…" + string(runes[len(runes)-tailLen:])
			if lipgloss.Width(cand) <= maxW {
				return cand
			}
			tailLen--
		}
		return "…"
	}
	avail := maxW - 3
	headLen := max(avail/3, 1)
	tailLen := max(avail-headLen, 1)
	for headLen+tailLen < len(runes) {
		cand := string(runes[:headLen]) + "..." + string(runes[len(runes)-tailLen:])
		if lipgloss.Width(cand) <= maxW {
			return cand
		}
		switch {
		case headLen > 1:
			headLen--
		case tailLen > 1:
			tailLen--
		default:
			return tui.Truncate(p, maxW)
		}
	}
	return tui.Truncate(p, maxW)
}
