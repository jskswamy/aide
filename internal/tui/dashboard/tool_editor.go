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
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

type toolEditorTab int

const (
	toolTabFolders toolEditorTab = iota
	toolTabEnv
	toolTabAdvanced
	toolTabCount
)

type toolRuleSource int

const (
	ruleSourceBuiltin toolRuleSource = iota
	ruleSourceInherited
	ruleSourceCustom
)

type toolFolderMeta struct {
	source  toolRuleSource
	perm    folderRulePerm
	rawPath string
}

type toolEnvMeta struct {
	source toolRuleSource
	key    string
}

type cachedPathStatus struct {
	label   string
	missing bool
}

// toolEditorModel drives Screen 2 of Tools & Integrations: a full-canvas
// capability drill-down editor with inline metadata editing, shared
// inlineRuleComposer for folders/env, and an Advanced PropertySheet.
type toolEditorModel struct {
	state      *dashboardState
	theme      tui.Theme
	active     bool
	toolName   string
	origName   string
	isBuiltin  bool
	activeProf string
	tab        toolEditorTab
	zonePrefix string
	width      int
	height     int

	metaEditing         bool
	metaInput           tui.KeyValueInput
	metaEnableOnProfile bool

	composer       inlineRuleComposer
	editOrigFolder *toolFolderMeta
	editOrigEnv    *toolEnvMeta

	folderList   tui.FilterList
	folderScroll scrollState
	envList      tui.FilterList
	envScroll    scrollState
	advSheet     tui.PropertySheet

	hostKeys     map[string]bool
	undoPrevName string

	hideAllCursors bool
	errMsg         string
	warnMsg        string
	infoMsg        string
}

func newToolEditorModel(state *dashboardState, theme tui.Theme) toolEditorModel {
	fl := tui.NewFilterList(theme, nil)
	fl.HideDescription = true
	fl.EmptyText = "(no folder rules yet; press a to allow or x to block)"

	el := tui.NewFilterList(theme, nil)
	el.HideDescription = true
	el.EmptyText = "(no allowed environment variables yet; press a to add)"

	ps := tui.NewPropertySheet(theme)
	ps.Wrap = true
	ps.UseSubheadingBar = true

	kv := tui.NewKeyValueInput(theme)
	kv.HideHints = true

	return toolEditorModel{
		state:               state,
		theme:               theme,
		zonePrefix:          "te-",
		width:               76,
		height:              18,
		metaInput:           kv,
		metaEnableOnProfile: true,
		composer:            newInlineRuleComposer(theme),
		folderList:          fl,
		envList:             el,
		advSheet:            ps,
	}
}

func (e *toolEditorModel) SetSize(w, h int) {
	e.width = max(w, 16)
	e.height = max(h, 4)
	listH := max(e.height-9, 3)
	e.folderList.SetSize(e.width, listH)
	e.envList.SetSize(e.width, listH)
	e.metaInput.SetWidth(e.width)
}

func (e *toolEditorModel) setHideCursor(hide bool) {
	e.hideAllCursors = hide
	e.syncHideCursors()
}

func (e *toolEditorModel) syncHideCursors() {
	hideLists := e.hideAllCursors || e.metaEditing || e.composer.Active()
	e.folderList.HideCursor = hideLists
	e.envList.HideCursor = hideLists
	e.advSheet.HideCursor = e.hideAllCursors || e.metaEditing || e.composer.Active()
}

func (e toolEditorModel) IsCapturingInput() bool {
	if !e.active {
		return false
	}
	if e.metaEditing || e.composer.Active() {
		return true
	}
	switch e.tab {
	case toolTabFolders:
		return e.folderList.IsFiltering()
	case toolTabEnv:
		return e.envList.IsFiltering()
	case toolTabAdvanced:
		return e.advSheet.IsEditing()
	case toolTabCount:
		return false
	default:
		return false
	}
}

func (e toolEditorModel) ConsumesHorizontal() bool {
	if !e.active || e.metaEditing || e.composer.Active() {
		return false
	}
	return e.tab == toolTabAdvanced && isSheetCycleRow(e.advSheet)
}

func (e *toolEditorModel) OpenNewCustom(activeProfile string) {
	e.state.clearUndo()
	e.active = true
	e.toolName = ""
	e.origName = ""
	e.isBuiltin = false
	e.activeProf = activeProfile
	e.tab = toolTabFolders
	e.composer.Close()
	e.editOrigFolder = nil
	e.editOrigEnv = nil
	e.folderList.ClearFilter()
	e.envList.ClearFilter()
	e.folderScroll.reset()
	e.envScroll.reset()
	e.errMsg, e.warnMsg, e.infoMsg = "", "", ""
	e.undoPrevName = ""
	e.metaEnableOnProfile = true
	e.startMetaEdit()
	e.syncLists()
	e.syncHideCursors()
}

func (e *toolEditorModel) OpenEdit(toolName string, isBuiltin bool, activeProfile string) {
	e.state.clearUndo()
	e.active = true
	e.toolName = toolName
	e.origName = toolName
	e.isBuiltin = isBuiltin
	e.activeProf = activeProfile
	e.tab = toolTabFolders
	e.metaEditing = false
	e.metaInput.Blur()
	e.composer.Close()
	e.editOrigFolder = nil
	e.editOrigEnv = nil
	e.folderList.ClearFilter()
	e.envList.ClearFilter()
	e.folderScroll.reset()
	e.envScroll.reset()
	e.errMsg, e.warnMsg, e.infoMsg = "", "", ""
	e.undoPrevName = ""
	e.syncLists()
	e.syncHideCursors()
}

func (e *toolEditorModel) closeEditor() {
	e.active = false
	e.metaEditing = false
	e.metaInput.Blur()
	e.composer.Close()
	e.editOrigFolder = nil
	e.editOrigEnv = nil
	e.folderList.ClearFilter()
	e.envList.ClearFilter()
	e.undoPrevName = ""
	e.errMsg, e.warnMsg, e.infoMsg = "", "", ""
	e.state.clearUndo()
	e.syncHideCursors()
}

func (e *toolEditorModel) HandleEsc() bool {
	if !e.active {
		return false
	}
	// Level 1 & 2a: active inline rule composer (first Esc hides interacted suggestions, second closes).
	if e.composer.Active() {
		if e.composer.HandleEsc() {
			if !e.composer.Active() {
				e.editOrigFolder = nil
				e.editOrigEnv = nil
			}
			e.syncHideCursors()
			return true
		}
	}
	// Level 2b: inline metadata editor.
	if e.metaEditing {
		e.metaEditing = false
		e.metaInput.Blur()
		if e.origName == "" {
			e.closeEditor()
			return true
		}
		e.syncHideCursors()
		return true
	}
	// Level 2c: Advanced PropertySheet inline editor.
	if e.tab == toolTabAdvanced && e.advSheet.IsEditing() {
		var cmd tea.Cmd
		e.advSheet, cmd = e.advSheet.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		_ = cmd
		e.syncHideCursors()
		return true
	}
	// Level 3: active list filter on Folders or Env Vars.
	if e.tab == toolTabFolders && (e.folderList.IsFiltering() || e.folderList.FilterValue() != "") {
		e.folderList.ClearFilter()
		return true
	}
	if e.tab == toolTabEnv && (e.envList.IsFiltering() || e.envList.FilterValue() != "") {
		e.envList.ClearFilter()
		return true
	}
	// Level 4: Editor Mode -> Catalog Mode.
	e.closeEditor()
	return true
}

func (e *toolEditorModel) SyncFromState(activeProfile string) {
	if activeProfile != "" {
		e.activeProf = activeProfile
	}
	if !e.active {
		return
	}
	cfg := e.state.draftConfig()
	if e.origName != "" && !e.isBuiltin {
		if cfg == nil {
			e.closeEditor()
			return
		}
		if _, exists := cfg.Capabilities[e.toolName]; !exists {
			if _, isActiveInProfile := sliceCapExists(cfg, e.activeProf, e.toolName); !isActiveInProfile {
				e.closeEditor()
				return
			}
		}
	}
	e.syncLists()
	e.syncHideCursors()
}

func sliceCapExists(cfg *config.Config, prof, capName string) (bool, bool) {
	if cfg == nil || capName == "" {
		return false, false
	}
	if prof != "" {
		if ctx, ok := cfg.Contexts[prof]; ok && slices.Contains(ctx.Capabilities, capName) {
			return true, true
		}
	}
	return false, false
}

func (e *toolEditorModel) syncLists() {
	if !e.active {
		return
	}
	cfg := e.state.draftConfig()
	e.hostKeys = snapshotHostEnvKeySet(nil)

	var def config.CapabilityDef
	var hasUserDef bool
	if cfg != nil && e.origName != "" {
		def, hasUserDef = cfg.Capabilities[e.toolName]
	}

	builtins := capability.Builtins()
	baseCap, hasBuiltin := builtins[e.toolName]
	if !e.isBuiltin {
		hasBuiltin = false
	}

	pathCache := make(map[string]cachedPathStatus)
	lookupPath := func(raw string) cachedPathStatus {
		if cached, ok := pathCache[raw]; ok {
			return cached
		}
		lbl, missing := pathExistenceBadge(raw, e.state.homeDir, e.state.cwd)
		st := cachedPathStatus{label: lbl, missing: missing}
		pathCache[raw] = st
		return st
	}

	var folderItems []tui.ListItem
	appendFolderRow := func(id string, source toolRuleSource, perm folderRulePerm, rawPath string) {
		title := homepath.Tilde(rawPath, e.state.homeDir)
		st := lookupPath(rawPath)
		permStr := folderPermBadgeLabel(perm)
		var badge string
		switch source {
		case ruleSourceBuiltin:
			badge = permStr + " · built-in"
		case ruleSourceInherited:
			badge = permStr + " · inherited"
		case ruleSourceCustom:
			badge = permStr
		}
		if st.label != "" {
			badge += " · " + st.label
		}
		folderItems = append(folderItems, tui.ListItem{
			ID:     id,
			Title:  title,
			Badge:  badge,
			Locked: source != ruleSourceCustom,
			Meta: toolFolderMeta{
				source:  source,
				perm:    perm,
				rawPath: rawPath,
			},
		})
	}

	if hasBuiltin {
		for _, p := range baseCap.Readable {
			appendFolderRow("builtin:ro:"+p, ruleSourceBuiltin, permReadOnly, p)
		}
		for _, p := range baseCap.Writable {
			appendFolderRow("builtin:rw:"+p, ruleSourceBuiltin, permReadWrite, p)
		}
		for _, p := range baseCap.Deny {
			appendFolderRow("builtin:deny:"+p, ruleSourceBuiltin, permBlocked, p)
		}
	} else if !e.isBuiltin && e.origName != "" && cfg != nil && (def.Extends != "" || len(def.Combines) > 0) {
		inhRead, inhWrite, inhDeny, _ := resolveInheritedCapabilityGrants(cfg, def)
		for _, p := range inhRead {
			appendFolderRow("inh:ro:"+p, ruleSourceInherited, permReadOnly, p)
		}
		for _, p := range inhWrite {
			appendFolderRow("inh:rw:"+p, ruleSourceInherited, permReadWrite, p)
		}
		for _, p := range inhDeny {
			appendFolderRow("inh:deny:"+p, ruleSourceInherited, permBlocked, p)
		}
	}

	for _, p := range def.Readable {
		appendFolderRow(customFolderItemID(permReadOnly, p), ruleSourceCustom, permReadOnly, p)
	}
	for _, p := range def.Writable {
		appendFolderRow(customFolderItemID(permReadWrite, p), ruleSourceCustom, permReadWrite, p)
	}
	for _, p := range def.Deny {
		appendFolderRow(customFolderItemID(permBlocked, p), ruleSourceCustom, permBlocked, p)
	}
	e.folderList.SetItems(folderItems)

	var envItems []tui.ListItem
	appendEnvRow := func(id string, source toolRuleSource, key string) {
		pres := envKeyPresenceBadge(key, e.hostKeys)
		badge := "ALLOWED"
		switch source {
		case ruleSourceBuiltin:
			badge += " · built-in"
		case ruleSourceInherited:
			badge += " · inherited"
		case ruleSourceCustom:
		}
		if pres != "" {
			badge += " · " + pres
		}
		envItems = append(envItems, tui.ListItem{
			ID:     id,
			Title:  key,
			Badge:  badge,
			Locked: source != ruleSourceCustom,
			Meta:   toolEnvMeta{source: source, key: key},
		})
	}

	if hasBuiltin {
		for _, ev := range baseCap.EnvAllow {
			appendEnvRow("builtin:"+ev, ruleSourceBuiltin, ev)
		}
	} else if !e.isBuiltin && e.origName != "" && cfg != nil && (def.Extends != "" || len(def.Combines) > 0) {
		_, _, _, inhEnv := resolveInheritedCapabilityGrants(cfg, def)
		for _, ev := range inhEnv {
			appendEnvRow("inh:"+ev, ruleSourceInherited, ev)
		}
	}
	for _, ev := range def.EnvAllow {
		appendEnvRow("custom:"+ev, ruleSourceCustom, ev)
	}
	e.envList.SetItems(envItems)

	e.syncAdvancedSheet(cfg, def, hasUserDef)
}

func resolveInheritedCapabilityGrants(cfg *config.Config, def config.CapabilityDef) (readable, writable, deny, envAllow []string) {
	if cfg == nil {
		return nil, nil, nil, nil
	}
	reg := capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
	var sources []string
	if def.Extends != "" {
		sources = []string{def.Extends}
	} else if len(def.Combines) > 0 {
		sources = def.Combines
	}
	for _, src := range sources {
		rc, err := capability.ResolveOne(src, reg)
		if err != nil || rc == nil {
			continue
		}
		readable = append(readable, rc.Readable...)
		writable = append(writable, rc.Writable...)
		deny = append(deny, rc.Deny...)
		envAllow = append(envAllow, rc.EnvAllow...)
	}
	return dedupKeepOrder(readable), dedupKeepOrder(writable), dedupKeepOrder(deny), dedupKeepOrder(envAllow)
}

func (e *toolEditorModel) syncAdvancedSheet(cfg *config.Config, def config.CapabilityDef, hasUserDef bool) {
	e.advSheet.SetPathContext(e.state.homeDir, e.state.cwd)
	if e.origName == "" {
		e.advSheet.SetRows(nil)
		return
	}
	ro := e.state.isReadOnly()
	var rows []tui.PropertyRow

	if e.activeProf != "" {
		enabledOnProf := false
		if cfg != nil {
			if ctx, ok := cfg.Contexts[e.activeProf]; ok {
				enabledOnProf = slices.Contains(ctx.Capabilities, e.toolName)
			}
		}
		rows = append(rows, tui.PropertyRow{
			ID:       "te-adv-enabled",
			Kind:     tui.RowToggle,
			Label:    "Enabled on " + e.activeProf,
			BoolVal:  enabledOnProf,
			Hint:     "Include this tool's permissions on profile " + e.activeProf,
			ReadOnly: ro,
			OnToggle: func(enable bool) error {
				return e.setEnabledOnProfile(enable)
			},
		})
	}

	if !e.isBuiltin {
		extOptions := []string{"(none)"}
		if cfg != nil {
			reg := capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
			for _, cname := range slices.Sorted(maps.Keys(reg)) {
				if cname == e.toolName || reg[cname].IsRetired() {
					continue
				}
				extOptions = append(extOptions, cname)
			}
		}
		extVal := def.Extends
		if extVal == "" {
			extVal = "(none)"
		} else if !slices.Contains(extOptions, extVal) {
			extOptions = append(extOptions, extVal)
		}
		rows = append(rows, tui.PropertyRow{
			ID:       "te-adv-extends",
			Kind:     tui.RowCycle,
			Label:    "Extends",
			Value:    extVal,
			Options:  extOptions,
			Hint:     "Inherit from a single parent capability (mutually exclusive with Combines)",
			ReadOnly: ro,
			OnCycle: func(val string) error {
				return e.updateExtends(val)
			},
		})
		rows = append(rows, tui.PropertyRow{
			ID:          "te-adv-combines",
			Kind:        tui.RowText,
			Label:       "Combines",
			Value:       strings.Join(def.Combines, ", "),
			Placeholder: "cap1, cap2 (empty clears)",
			Hint:        "Merge multiple capabilities (mutually exclusive with Extends)",
			ReadOnly:    ro,
			OnSubmit: func(val string) error {
				return e.updateCombines(val)
			},
		})
	}

	if (e.isBuiltin && e.toolName == "ssh") || len(def.Ports) > 0 {
		rows = append(rows, tui.PropertyRow{
			ID:          "te-adv-ports",
			Kind:        tui.RowText,
			Label:       "SSH Ports",
			Value:       formatPortsCSV(def.Ports),
			Placeholder: "22, 2222 (empty clears)",
			Hint:        "Additional outbound SSH ports (1..65535)",
			ReadOnly:    ro,
			OnSubmit: func(val string) error {
				return e.updatePorts(val)
			},
		})
	}

	if e.isBuiltin && hasUserDef {
		rows = append(rows, tui.PropertyRow{
			ID:       "te-adv-reset",
			Kind:     tui.RowAction,
			Label:    "[Reset Built-In Overrides (R)]",
			Hint:     "Remove custom overrides and restore built-in defaults",
			ReadOnly: ro,
			OnAction: func() tea.Cmd {
				e.resetBuiltinOverrides()
				return nil
			},
		})
	} else if !e.isBuiltin && hasUserDef {
		rows = append(rows, tui.PropertyRow{
			ID:       "te-adv-delete",
			Kind:     tui.RowAction,
			Label:    "[Delete Custom Tool (D)]",
			Hint:     "Delete this custom tool definition from sandbox.yaml",
			ReadOnly: ro,
			OnAction: func() tea.Cmd {
				e.deleteCustomTool()
				return nil
			},
		})
	}

	e.advSheet.SetRows(rows)
}

func (e *toolEditorModel) setEnabledOnProfile(enable bool) error {
	if e.state.isReadOnly() {
		return fmt.Errorf("%s", e.state.stage.ReadOnlyReason())
	}
	if e.activeProf == "" || e.toolName == "" {
		return nil
	}
	action := "Disabled"
	if enable {
		action = "Enabled"
	}
	if err := e.state.withUndo(fmt.Sprintf("%s %s on %s", action, e.toolName, e.activeProf), func() error {
		return e.state.mutateProfile(e.activeProf, func(c *config.Context) error {
			if enable {
				if !slices.Contains(c.Capabilities, e.toolName) {
					c.Capabilities = append(slices.Clone(c.Capabilities), e.toolName)
					slices.Sort(c.Capabilities)
				}
			} else {
				c.Capabilities = slices.DeleteFunc(slices.Clone(c.Capabilities), func(s string) bool { return s == e.toolName })
			}
			return nil
		})
	}); err != nil {
		return err
	}
	e.undoPrevName = ""
	e.errMsg, e.warnMsg = "", ""
	e.infoMsg = fmt.Sprintf("%s %s on %s", action, e.toolName, e.activeProf)
	return nil
}

func (e *toolEditorModel) updateExtends(choice string) error {
	if e.state.isReadOnly() {
		return fmt.Errorf("%s", e.state.stage.ReadOnlyReason())
	}
	target := strings.TrimSpace(choice)
	if target == "(none)" {
		target = ""
	}
	cfg := e.state.draftConfig()
	if cfg == nil {
		return nil
	}
	def := cfg.Capabilities[e.toolName]
	if target != "" && len(def.Combines) > 0 {
		return fmt.Errorf("extends and combines are mutually exclusive (clear Combines first)")
	}
	if target != "" {
		reg := capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
		c, ok := reg[target]
		if !ok {
			return fmt.Errorf("unknown capability %q", target)
		}
		if c.IsRetired() {
			return fmt.Errorf("capability %q is retired and cannot be extended", target)
		}
		nextCaps := maps.Clone(cfg.Capabilities)
		if nextCaps == nil {
			nextCaps = map[string]config.CapabilityDef{}
		}
		defCopy := def
		defCopy.Extends = target
		nextCaps[e.toolName] = defCopy
		if _, err := capability.ResolveOne(e.toolName, capability.MergedRegistry(capability.FromConfigDefs(nextCaps))); err != nil {
			return err
		}
	}

	if err := e.state.withUndo("Updated Extends for "+e.toolName, func() error {
		return e.state.mutateStage(func(draft *config.Config) error {
			if draft.Capabilities == nil {
				draft.Capabilities = map[string]config.CapabilityDef{}
			}
			cur := draft.Capabilities[e.toolName]
			cur.Extends = target
			draft.Capabilities[e.toolName] = cur
			return nil
		})
	}); err != nil {
		return err
	}
	e.undoPrevName = ""
	e.errMsg, e.warnMsg = "", ""
	if target == "" {
		e.infoMsg = fmt.Sprintf("Cleared Extends on %q", e.toolName)
	} else {
		e.infoMsg = fmt.Sprintf("Set Extends = %q on %q", target, e.toolName)
	}
	return nil
}

func (e *toolEditorModel) updateCombines(raw string) error {
	if e.state.isReadOnly() {
		return fmt.Errorf("%s", e.state.stage.ReadOnlyReason())
	}
	combs := dedupKeepOrder(splitCSV(raw))
	cfg := e.state.draftConfig()
	if cfg == nil {
		return nil
	}
	def := cfg.Capabilities[e.toolName]
	if len(combs) > 0 && def.Extends != "" {
		return fmt.Errorf("extends and combines are mutually exclusive (clear Extends first)")
	}
	if len(combs) > 0 {
		reg := capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
		for _, cname := range combs {
			if cname == e.toolName {
				return fmt.Errorf("circular capability reference: %q", cname)
			}
			c, ok := reg[cname]
			if !ok {
				return fmt.Errorf("unknown capability %q", cname)
			}
			if c.IsRetired() {
				return fmt.Errorf("capability %q is retired and cannot be combined", cname)
			}
		}
		nextCaps := maps.Clone(cfg.Capabilities)
		if nextCaps == nil {
			nextCaps = map[string]config.CapabilityDef{}
		}
		defCopy := def
		defCopy.Combines = combs
		nextCaps[e.toolName] = defCopy
		if _, err := capability.ResolveOne(e.toolName, capability.MergedRegistry(capability.FromConfigDefs(nextCaps))); err != nil {
			return err
		}
	}

	if err := e.state.withUndo("Updated Combines for "+e.toolName, func() error {
		return e.state.mutateStage(func(draft *config.Config) error {
			if draft.Capabilities == nil {
				draft.Capabilities = map[string]config.CapabilityDef{}
			}
			cur := draft.Capabilities[e.toolName]
			cur.Combines = combs
			draft.Capabilities[e.toolName] = cur
			return nil
		})
	}); err != nil {
		return err
	}
	e.undoPrevName = ""
	e.errMsg, e.warnMsg = "", ""
	if len(combs) == 0 {
		e.infoMsg = fmt.Sprintf("Cleared Combines on %q", e.toolName)
	} else {
		e.infoMsg = fmt.Sprintf("Set Combines = %s on %q", strings.Join(combs, ", "), e.toolName)
	}
	return nil
}

func (e *toolEditorModel) updatePorts(raw string) error {
	if e.state.isReadOnly() {
		return fmt.Errorf("%s", e.state.stage.ReadOnlyReason())
	}
	ports, err := parsePortsCSV(raw)
	if err != nil {
		return err
	}
	if err := e.state.withUndo("Updated SSH Ports for "+e.toolName, func() error {
		return e.state.mutateStage(func(draft *config.Config) error {
			cur := draft.Capabilities[e.toolName]
			cur.Ports = ports
			writeOrPruneCapabilityDef(draft, e.toolName, e.isBuiltin, cur)
			return nil
		})
	}); err != nil {
		return err
	}
	e.undoPrevName = ""
	e.errMsg, e.warnMsg = "", ""
	if len(ports) == 0 {
		e.infoMsg = fmt.Sprintf("Cleared SSH Ports on %q", e.toolName)
	} else {
		e.infoMsg = fmt.Sprintf("Updated SSH Ports on %q: %s", e.toolName, formatPortsCSV(ports))
	}
	return nil
}

func writeOrPruneCapabilityDef(draft *config.Config, name string, isBuiltin bool, def config.CapabilityDef) {
	if isBuiltin && isEmptyCapabilityOverlay(def) {
		delete(draft.Capabilities, name)
		if len(draft.Capabilities) == 0 {
			draft.Capabilities = nil
		}
		return
	}
	if draft.Capabilities == nil {
		draft.Capabilities = map[string]config.CapabilityDef{}
	}
	draft.Capabilities[name] = def
}

func isEmptyCapabilityOverlay(def config.CapabilityDef) bool {
	return strings.TrimSpace(def.Description) == "" &&
		def.Extends == "" &&
		len(def.Combines) == 0 &&
		len(def.Readable) == 0 &&
		len(def.Writable) == 0 &&
		len(def.Deny) == 0 &&
		len(def.EnvAllow) == 0 &&
		len(def.Allow) == 0 &&
		len(def.Ports) == 0
}

func (e *toolEditorModel) startMetaEdit() {
	if e.state.isReadOnly() {
		e.errMsg = e.state.stage.ReadOnlyReason()
		return
	}
	e.errMsg, e.warnMsg, e.infoMsg = "", "", ""
	e.composer.Close()
	e.editOrigFolder = nil
	e.editOrigEnv = nil

	e.metaInput = tui.NewKeyValueInput(e.theme)
	e.metaInput.HideHints = true
	e.metaInput.SetWidth(e.width)

	cfg := e.state.draftConfig()
	if e.isBuiltin {
		curDesc := ""
		if cfg != nil {
			curDesc = cfg.Capabilities[e.toolName].Description
		}
		e.metaInput.Validate = nil
		_ = e.metaInput.FocusSingle("Description Override: ", "custom description (empty = built-in)")
		if curDesc != "" {
			e.metaInput.SetValues("", curDesc)
		}
	} else {
		state := e.state
		origName := e.origName
		e.metaInput.Validate = func(k, _ string) error {
			return validateToolMetaName(state, k, origName)
		}
		_ = e.metaInput.FocusPair("Name: ", "e.g. internal-cli", "Description: ", "e.g. Company CLI & TLS certs")
		if e.origName != "" && cfg != nil {
			curDesc := cfg.Capabilities[e.origName].Description
			e.metaInput.SetValues(e.origName, curDesc)
		}
	}
	e.metaEditing = true
	e.syncHideCursors()
}

func validateToolMetaName(state *dashboardState, rawName, origName string) error {
	name := strings.TrimSpace(rawName)
	if !config.IsGatewayName(name) {
		return fmt.Errorf("tool name must start with letter/digit and use [a-zA-Z0-9_-]")
	}
	if _, isBuiltin := capability.Builtins()[name]; isBuiltin {
		return fmt.Errorf("cannot overwrite built-in tool %q (select it and press e to customize)", name)
	}
	if cfg := state.draftConfig(); cfg != nil {
		if origName == "" || name != origName {
			if _, exists := cfg.Capabilities[name]; exists {
				return fmt.Errorf("custom tool %q already exists", name)
			}
		}
	}
	return nil
}

func (e *toolEditorModel) applyMetaSubmit(rawName, rawDesc string) tea.Cmd {
	desc := strings.TrimSpace(rawDesc)
	if e.isBuiltin {
		if err := e.state.withUndo("Updated description for "+e.toolName, func() error {
			return e.state.mutateStage(func(draft *config.Config) error {
				cur := draft.Capabilities[e.toolName]
				cur.Description = desc
				writeOrPruneCapabilityDef(draft, e.toolName, true, cur)
				return nil
			})
		}); err != nil {
			e.errMsg = err.Error()
			return nil
		}
		e.undoPrevName = ""
		e.metaEditing = false
		e.metaInput.Blur()
		e.errMsg, e.warnMsg = "", ""
		if desc == "" {
			e.infoMsg = fmt.Sprintf("Reverted description override on %q", e.toolName)
		} else {
			e.infoMsg = fmt.Sprintf("Updated description override on %q", e.toolName)
		}
		e.syncLists()
		e.syncHideCursors()
		return nil
	}

	name := strings.TrimSpace(rawName)
	if err := validateToolMetaName(e.state, name, e.origName); err != nil {
		e.metaInput.SetError(err.Error())
		return nil
	}
	isBrandNew := e.origName == ""
	prevName := e.origName
	enableProf := e.activeProf
	enableNow := e.metaEnableOnProfile
	mutateMeta := func() error {
		return e.state.mutateStage(func(draft *config.Config) error {
			if draft.Capabilities == nil {
				draft.Capabilities = map[string]config.CapabilityDef{}
			}
			if isBrandNew {
				draft.Capabilities[name] = config.CapabilityDef{Description: desc}
				if enableNow && enableProf != "" {
					if ctx, ok := draft.Contexts[enableProf]; ok && !slices.Contains(ctx.Capabilities, name) {
						ctx.Capabilities = append(slices.Clone(ctx.Capabilities), name)
						slices.Sort(ctx.Capabilities)
						draft.Contexts[enableProf] = ctx
					}
				}
				return nil
			}
			def := draft.Capabilities[prevName]
			def.Description = desc
			if prevName != "" && prevName != name {
				renameCapabilityReferences(draft, prevName, name)
			}
			draft.Capabilities[name] = def
			return nil
		})
	}
	var err error
	if isBrandNew {
		err = mutateMeta()
	} else {
		err = e.state.withUndo("Updated metadata for "+prevName, mutateMeta)
	}
	if err != nil {
		e.errMsg = err.Error()
		return nil
	}
	if !isBrandNew {
		if name != prevName {
			e.undoPrevName = prevName
		} else {
			e.undoPrevName = ""
		}
	}

	e.toolName = name
	e.origName = name
	e.metaEditing = false
	e.metaInput.Blur()
	e.errMsg, e.warnMsg = "", ""
	e.syncLists()
	if isBrandNew {
		e.infoMsg = fmt.Sprintf("Created custom tool %q — add folders below or press Esc when done", name)
		return e.openFolderComposer(permReadOnly, nil)
	}
	if prevName != "" && prevName != name {
		e.infoMsg = fmt.Sprintf("Renamed tool %q -> %q", prevName, name)
	} else {
		e.infoMsg = fmt.Sprintf("Updated metadata for %q", name)
	}
	e.syncHideCursors()
	return nil
}

func renameCapabilityReferences(draft *config.Config, oldName, newName string) {
	delete(draft.Capabilities, oldName)
	for pname, ctx := range draft.Contexts {
		changed := false
		for i, c := range ctx.Capabilities {
			if c == oldName {
				ctx.Capabilities[i] = newName
				changed = true
			}
		}
		if changed {
			slices.Sort(ctx.Capabilities)
			ctx.Capabilities = dedupKeepOrder(ctx.Capabilities)
			draft.Contexts[pname] = ctx
		}
	}
	for cname, cdef := range draft.Capabilities {
		changed := false
		if cdef.Extends == oldName {
			cdef.Extends = newName
			changed = true
		}
		for i, comb := range cdef.Combines {
			if comb == oldName {
				cdef.Combines[i] = newName
				changed = true
			}
		}
		if changed {
			draft.Capabilities[cname] = cdef
		}
	}
}

func (e *toolEditorModel) openFolderComposer(perm folderRulePerm, orig *toolFolderMeta) tea.Cmd {
	if e.state.isReadOnly() {
		e.errMsg = e.state.stage.ReadOnlyReason()
		return nil
	}
	if e.origName == "" {
		return nil
	}
	e.errMsg, e.warnMsg = "", ""
	e.tab = toolTabFolders
	e.editOrigEnv = nil
	spec := ruleComposerSpec{
		ZonePrefix:         e.zonePrefix + "rc-",
		Domain:             ruleDomainFolder,
		AllowedFolderPerms: []folderRulePerm{permReadOnly, permReadWrite, permBlocked},
		InitialFolderPerm:  perm,
	}
	if orig != nil {
		cp := *orig
		e.editOrigFolder = &cp
		spec.IsEdit = true
		spec.InitialValue = homepath.Tilde(orig.rawPath, e.state.homeDir)
		spec.InitialFolderPerm = orig.perm
	} else {
		e.editOrigFolder = nil
	}
	e.composer.Open(e.state, spec)
	e.syncHideCursors()
	return nil
}

func (e *toolEditorModel) openEnvComposer(orig *toolEnvMeta) tea.Cmd {
	if e.state.isReadOnly() {
		e.errMsg = e.state.stage.ReadOnlyReason()
		return nil
	}
	if e.origName == "" {
		return nil
	}
	e.errMsg, e.warnMsg = "", ""
	e.tab = toolTabEnv
	e.editOrigFolder = nil
	spec := ruleComposerSpec{
		ZonePrefix:           e.zonePrefix + "rc-",
		Domain:               ruleDomainEnv,
		AllowedEnvPolarities: []RulePolarity{PolarityAllow},
		InitialEnvPolarity:   PolarityAllow,
	}
	if orig != nil {
		cp := *orig
		e.editOrigEnv = &cp
		spec.IsEdit = true
		spec.InitialValue = orig.key
	} else {
		e.editOrigEnv = nil
	}
	e.composer.Open(e.state, spec)
	e.syncHideCursors()
	return nil
}

func (e *toolEditorModel) applyComposerResult(res ruleComposerResult) {
	if !res.Submitted {
		return
	}
	if res.Domain == ruleDomainFolder {
		e.applyFolderComposerSubmit(res)
		return
	}
	e.applyEnvComposerSubmit(res)
}

func (e *toolEditorModel) applyFolderComposerSubmit(res ruleComposerResult) {
	val := strings.TrimSpace(res.Value)
	if val == "" {
		return
	}
	var action string
	if res.IsEdit && e.editOrigFolder != nil {
		action = fmt.Sprintf("Updated folder %s on %s", val, e.toolName)
	} else {
		action = fmt.Sprintf("Added folder %s to %s", val, e.toolName)
	}
	orig := e.editOrigFolder
	if res.Closed {
		e.editOrigFolder = nil
	}
	if err := e.state.withUndo(action, func() error {
		return e.state.mutateStage(func(draft *config.Config) error {
			cur := draft.Capabilities[e.toolName]
			if orig != nil {
				removeFolderFromCapDef(&cur, orig.perm, orig.rawPath)
			}
			// Remove any existing occurrence across buckets so a path sits in one slot cleanly.
			removeFolderFromCapDef(&cur, permReadOnly, val)
			removeFolderFromCapDef(&cur, permReadWrite, val)
			removeFolderFromCapDef(&cur, permBlocked, val)
			addFolderToCapDef(&cur, res.FolderPerm, val)
			writeOrPruneCapabilityDef(draft, e.toolName, e.isBuiltin, cur)
			return nil
		})
	}); err != nil {
		e.errMsg = err.Error()
		return
	}
	e.undoPrevName = ""

	e.errMsg = ""
	permLbl := folderPermTitleLabel(res.FolderPerm)
	switch {
	case res.IsEdit:
		e.warnMsg = ""
		e.infoMsg = fmt.Sprintf("Updated folder -> %s (%s)", val, permLbl)
	case res.MissingOnDisk && res.FolderPerm != permBlocked:
		e.infoMsg = ""
		e.warnMsg = fmt.Sprintf("Added %s (%s · ! path not found on disk — press u to undo if mistyped)", val, permLbl)
	case res.MissingOnDisk:
		e.warnMsg = ""
		e.infoMsg = fmt.Sprintf("Added %s (%s · ! not found)", val, permLbl)
	default:
		e.warnMsg = ""
		e.infoMsg = fmt.Sprintf("Added %s (%s · ✓ exists)", val, permLbl)
	}
	e.syncLists()
	_ = e.folderList.SelectByID(customFolderItemID(res.FolderPerm, val))
	e.syncFolderScroll()
}

func (e *toolEditorModel) applyEnvComposerSubmit(res ruleComposerResult) {
	val := strings.TrimSpace(res.Value)
	if val == "" {
		return
	}
	action := fmt.Sprintf("Added env var %s to %s", val, e.toolName)
	if res.IsEdit {
		action = fmt.Sprintf("Updated env var %s on %s", val, e.toolName)
	}

	orig := e.editOrigEnv
	if res.Closed {
		e.editOrigEnv = nil
	}
	if err := e.state.withUndo(action, func() error {
		return e.state.mutateStage(func(draft *config.Config) error {
			cur := draft.Capabilities[e.toolName]
			if orig != nil {
				replaced := false
				next := slices.Clone(cur.EnvAllow)
				for i, ev := range next {
					if ev == orig.key {
						next[i] = val
						replaced = true
						break
					}
				}
				if !replaced && !slices.Contains(next, val) {
					next = append(next, val)
				}
				cur.EnvAllow = dedupKeepOrder(next)
			} else if !slices.Contains(cur.EnvAllow, val) {
				cur.EnvAllow = append(slices.Clone(cur.EnvAllow), val)
			}
			writeOrPruneCapabilityDef(draft, e.toolName, e.isBuiltin, cur)
			return nil
		})
	}); err != nil {
		e.errMsg = err.Error()
		return
	}
	e.undoPrevName = ""

	e.errMsg, e.warnMsg = "", ""
	e.syncLists()
	pres := envKeyPresenceBadge(val, e.hostKeys)
	if res.IsEdit {
		e.infoMsg = fmt.Sprintf("Updated env var -> %s (%s)", val, pres)
	} else {
		e.infoMsg = fmt.Sprintf("Added env var %s (%s)", val, pres)
	}
	_ = e.envList.SelectByID("custom:" + val)
	e.syncEnvScroll()
}

func removeFolderFromCapDef(def *config.CapabilityDef, perm folderRulePerm, rawPath string) {
	match := func(s string) bool { return s == rawPath }
	switch perm {
	case permReadOnly:
		def.Readable = slices.DeleteFunc(slices.Clone(def.Readable), match)
	case permReadWrite:
		def.Writable = slices.DeleteFunc(slices.Clone(def.Writable), match)
	case permBlocked:
		def.Deny = slices.DeleteFunc(slices.Clone(def.Deny), match)
	}
}

func addFolderToCapDef(def *config.CapabilityDef, perm folderRulePerm, rawPath string) {
	switch perm {
	case permReadOnly:
		if !slices.Contains(def.Readable, rawPath) {
			def.Readable = append(slices.Clone(def.Readable), rawPath)
		}
	case permReadWrite:
		if !slices.Contains(def.Writable, rawPath) {
			def.Writable = append(slices.Clone(def.Writable), rawPath)
		}
	case permBlocked:
		if !slices.Contains(def.Deny, rawPath) {
			def.Deny = append(slices.Clone(def.Deny), rawPath)
		}
	}
}

func customFolderItemID(perm folderRulePerm, rawPath string) string {
	switch perm {
	case permReadWrite:
		return "custom:rw:" + rawPath
	case permBlocked:
		return "custom:deny:" + rawPath
	case permReadOnly:
		return "custom:ro:" + rawPath
	default:
		return "custom:ro:" + rawPath
	}
}

func folderPermBadgeLabel(perm folderRulePerm) string {
	switch perm {
	case permReadWrite:
		return "READ & WRITE"
	case permBlocked:
		return "BLOCKED"
	case permReadOnly:
		return "READ-ONLY"
	default:
		return "READ-ONLY"
	}
}

func folderPermTitleLabel(perm folderRulePerm) string {
	switch perm {
	case permReadWrite:
		return "Read & Write"
	case permBlocked:
		return "Blocked"
	case permReadOnly:
		return "Read-Only"
	default:
		return "Read-Only"
	}
}

func (e *toolEditorModel) selectedEditableFolderMeta(verb string) (toolFolderMeta, bool) {
	if e.state.isReadOnly() {
		e.errMsg = e.state.stage.ReadOnlyReason()
		return toolFolderMeta{}, false
	}
	it, ok := e.folderList.SelectedItem()
	if !ok {
		return toolFolderMeta{}, false
	}
	meta, ok := it.Meta.(toolFolderMeta)
	if !ok {
		return toolFolderMeta{}, false
	}
	switch meta.source {
	case ruleSourceBuiltin:
		e.warnMsg, e.infoMsg = "", ""
		e.errMsg = fmt.Sprintf("Built-in default grant cannot be %s directly — press x to block a sub-path", verb)
		return toolFolderMeta{}, false
	case ruleSourceInherited:
		e.warnMsg, e.infoMsg = "", ""
		e.errMsg = fmt.Sprintf("Inherited grant cannot be %s here — press x to block a sub-path", verb)
		return toolFolderMeta{}, false
	case ruleSourceCustom:
		return meta, true
	default:
		return toolFolderMeta{}, false
	}
}

func (e *toolEditorModel) selectedEditableEnvMeta(verb string) (toolEnvMeta, bool) {
	if e.state.isReadOnly() {
		e.errMsg = e.state.stage.ReadOnlyReason()
		return toolEnvMeta{}, false
	}
	it, ok := e.envList.SelectedItem()
	if !ok {
		return toolEnvMeta{}, false
	}
	meta, ok := it.Meta.(toolEnvMeta)
	if !ok {
		return toolEnvMeta{}, false
	}
	switch meta.source {
	case ruleSourceBuiltin:
		e.warnMsg, e.infoMsg = "", ""
		e.errMsg = fmt.Sprintf("Built-in env var grant cannot be %s directly", verb)
		return toolEnvMeta{}, false
	case ruleSourceInherited:
		e.warnMsg, e.infoMsg = "", ""
		e.errMsg = fmt.Sprintf("Inherited env var grant cannot be %s here", verb)
		return toolEnvMeta{}, false
	case ruleSourceCustom:
		return meta, true
	default:
		return toolEnvMeta{}, false
	}
}

func (e *toolEditorModel) cycleSelectedFolderPerm() {
	meta, ok := e.selectedEditableFolderMeta("removed")
	if !ok {
		return
	}

	var nextPerm folderRulePerm
	switch meta.perm {
	case permReadOnly:
		nextPerm = permReadWrite
	case permReadWrite:
		nextPerm = permBlocked
	case permBlocked:
		nextPerm = permReadOnly
	}

	if nextPerm != permBlocked {
		var neverAllow []string
		if cfg := e.state.draftConfig(); cfg != nil {
			neverAllow = cfg.NeverAllow
		}
		vars := session.PathVars{Home: e.state.homeDir, ConfigDir: e.state.configDir, ProjectRoot: e.state.projectRoot}
		if err := validateCustomCapabilityPath(meta.rawPath, nextPerm == permReadWrite, true, normalizeNeverAllowPaths(neverAllow), vars); err != nil {
			e.warnMsg, e.infoMsg = "", ""
			e.errMsg = err.Error()
			return
		}
	}

	if err := e.state.withUndo(fmt.Sprintf("Changed %s to %s", meta.rawPath, folderPermBadgeLabel(nextPerm)), func() error {
		return e.state.mutateStage(func(draft *config.Config) error {
			cur := draft.Capabilities[e.toolName]
			removeFolderFromCapDef(&cur, meta.perm, meta.rawPath)
			addFolderToCapDef(&cur, nextPerm, meta.rawPath)
			writeOrPruneCapabilityDef(draft, e.toolName, e.isBuiltin, cur)
			return nil
		})
	}); err != nil {
		e.errMsg = err.Error()
		return
	}
	e.undoPrevName = ""
	e.errMsg, e.warnMsg = "", ""
	e.infoMsg = fmt.Sprintf("Updated %s -> %s", homepath.Tilde(meta.rawPath, e.state.homeDir), folderPermBadgeLabel(nextPerm))
	e.syncLists()
	_ = e.folderList.SelectByID(customFolderItemID(nextPerm, meta.rawPath))
	e.syncFolderScroll()
}

func (e *toolEditorModel) editSelectedRow() tea.Cmd {
	if e.tab == toolTabFolders {
		meta, ok := e.selectedEditableFolderMeta("edited")
		if !ok {
			return nil
		}
		return e.openFolderComposer(meta.perm, &meta)
	}
	if e.tab == toolTabEnv {
		meta, ok := e.selectedEditableEnvMeta("edited")
		if !ok {
			return nil
		}
		return e.openEnvComposer(&meta)
	}
	return nil
}

func (e *toolEditorModel) deleteSelectedRow() {
	if e.tab == toolTabFolders {
		meta, ok := e.selectedEditableFolderMeta("removed")
		if !ok {
			return
		}
		if err := e.state.withUndo("Removed folder "+meta.rawPath, func() error {
			return e.state.mutateStage(func(draft *config.Config) error {
				cur := draft.Capabilities[e.toolName]
				removeFolderFromCapDef(&cur, meta.perm, meta.rawPath)
				writeOrPruneCapabilityDef(draft, e.toolName, e.isBuiltin, cur)
				return nil
			})
		}); err != nil {
			e.errMsg = err.Error()
			return
		}
		e.undoPrevName = ""
		e.errMsg, e.warnMsg = "", ""
		e.infoMsg = fmt.Sprintf("Removed %s (press u to undo)", homepath.Tilde(meta.rawPath, e.state.homeDir))
		e.syncLists()
		e.syncFolderScroll()
		return
	}
	if e.tab == toolTabEnv {
		meta, ok := e.selectedEditableEnvMeta("removed")
		if !ok {
			return
		}
		if err := e.state.withUndo("Removed env var "+meta.key, func() error {
			return e.state.mutateStage(func(draft *config.Config) error {
				cur := draft.Capabilities[e.toolName]
				cur.EnvAllow = slices.DeleteFunc(slices.Clone(cur.EnvAllow), func(s string) bool { return s == meta.key })
				writeOrPruneCapabilityDef(draft, e.toolName, e.isBuiltin, cur)
				return nil
			})
		}); err != nil {
			e.errMsg = err.Error()
			return
		}
		e.undoPrevName = ""
		e.errMsg, e.warnMsg = "", ""
		e.infoMsg = fmt.Sprintf("Removed %s (press u to undo)", meta.key)
		e.syncLists()
		e.syncEnvScroll()
	}
}

func (e *toolEditorModel) performUndo() {
	if e.state.isReadOnly() {
		e.errMsg = e.state.stage.ReadOnlyReason()
		return
	}
	desc, err := e.state.popUndo()
	if err != nil {
		e.errMsg = err.Error()
		return
	}
	if desc == "" {
		return
	}
	cfg := e.state.draftConfig()
	if !e.isBuiltin && e.undoPrevName != "" && cfg != nil {
		if _, ok := cfg.Capabilities[e.toolName]; !ok {
			if _, prevOK := cfg.Capabilities[e.undoPrevName]; prevOK {
				e.toolName = e.undoPrevName
				e.origName = e.undoPrevName
			}
		}
	}
	e.undoPrevName = ""
	e.errMsg, e.warnMsg = "", ""
	e.infoMsg = "Undid: " + desc
	e.syncLists()
	e.syncFolderScroll()
	e.syncEnvScroll()
}

func (e *toolEditorModel) resetBuiltinOverrides() {
	if e.state.isReadOnly() {
		e.errMsg = e.state.stage.ReadOnlyReason()
		return
	}
	if !e.isBuiltin {
		return
	}
	cfg := e.state.draftConfig()
	if cfg == nil {
		return
	}
	if _, hasUserDef := cfg.Capabilities[e.toolName]; !hasUserDef {
		return
	}
	if err := e.state.withUndo("Reset built-in overrides on "+e.toolName, func() error {
		return e.state.mutateStage(func(draft *config.Config) error {
			delete(draft.Capabilities, e.toolName)
			if len(draft.Capabilities) == 0 {
				draft.Capabilities = nil
			}
			return nil
		})
	}); err != nil {
		e.errMsg = err.Error()
		return
	}
	e.undoPrevName = ""
	e.errMsg, e.warnMsg = "", ""
	e.infoMsg = fmt.Sprintf("Reset custom overrides on built-in tool %q", e.toolName)
	e.syncLists()
}

func (e *toolEditorModel) deleteCustomTool() (deletedName string) {
	if e.state.isReadOnly() {
		e.errMsg = e.state.stage.ReadOnlyReason()
		return ""
	}
	if e.isBuiltin || e.origName == "" {
		return ""
	}
	cfg := e.state.draftConfig()
	if cfg == nil {
		return ""
	}
	if _, hasUserDef := cfg.Capabilities[e.toolName]; !hasUserDef {
		return ""
	}
	if childRefs := customCapChildReferrers(cfg, e.toolName); len(childRefs) > 0 {
		e.warnMsg, e.infoMsg = "", ""
		e.errMsg = fmt.Sprintf("cannot delete custom tool %q: used by %s", e.toolName, strings.Join(childRefs, ", "))
		return ""
	}
	if users := capabilityUsers(cfg, e.toolName); len(users) > 0 {
		e.errMsg = ""
		e.state.requestModal(openDeleteToolConfirmMsg{
			toolName: e.toolName,
			profiles: users,
		})
		return ""
	}
	target := e.toolName
	if err := e.state.mutateStage(func(draft *config.Config) error {
		delete(draft.Capabilities, target)
		if len(draft.Capabilities) == 0 {
			draft.Capabilities = nil
		}
		return nil
	}); err != nil {
		e.errMsg = err.Error()
		return ""
	}
	e.closeEditor()
	return target
}

func (e *toolEditorModel) syncFolderScroll() {
	_, _, _, blocks, visH := e.listFrameParts(e.width, e.height)
	e.folderScroll.syncCursor(blocks, visH)
}

func (e *toolEditorModel) syncEnvScroll() {
	_, _, _, blocks, visH := e.listFrameParts(e.width, e.height)
	e.envScroll.syncCursor(blocks, visH)
}

func (e toolEditorModel) Update(msg tea.Msg, activeProfile string) (next toolEditorModel, closed bool, deletedName string, cmd tea.Cmd) {
	if activeProfile != "" {
		e.activeProf = activeProfile
	}
	if !e.active {
		return e, false, "", nil
	}

	if mc, isClick := msg.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
		if zone.Get(e.zonePrefix + "back").InBounds(mc) {
			e.closeEditor()
			return e, true, "", nil
		}
	}

	if e.metaEditing {
		cmd = e.updateMetaEdit(msg)
		if !e.active {
			return e, true, "", cmd
		}
		return e, false, "", cmd
	}

	if e.composer.Active() {
		var res ruleComposerResult
		e.composer, res, cmd = e.composer.Update(msg, e.state)
		if res.Submitted {
			e.applyComposerResult(res)
		} else if res.Closed {
			e.editOrigFolder = nil
			e.editOrigEnv = nil
		}
		e.syncHideCursors()
		return e, false, "", cmd
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		return e.updateMouse(mm)
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return e.updateNonKeyMsg(msg)
	}

	if e.tab == toolTabAdvanced && e.advSheet.IsEditing() {
		var closed bool
		var delName string
		e, closed, delName, cmd = e.updateAdvSheet(km)
		if closed {
			return e, true, delName, cmd
		}
		return e, false, "", cmd
	}

	isFiltering := (e.tab == toolTabFolders && e.folderList.IsFiltering()) ||
		(e.tab == toolTabEnv && e.envList.IsFiltering())

	if !isFiltering {
		switch km.String() {
		case "[":
			e.tab = (e.tab - 1 + toolTabCount) % toolTabCount
			e.errMsg = ""
			e.syncHideCursors()
			return e, false, "", nil
		case "]":
			e.tab = (e.tab + 1) % toolTabCount
			e.errMsg = ""
			e.syncHideCursors()
			return e, false, "", nil
		case "m":
			e.startMetaEdit()
			return e, false, "", nil
		case "u":
			e.performUndo()
			return e, false, "", nil
		case "R":
			if e.isBuiltin {
				e.resetBuiltinOverrides()
				return e, false, "", nil
			}
		case "D":
			if !e.isBuiltin && e.origName != "" {
				if del := e.deleteCustomTool(); del != "" {
					return e, true, del, nil
				}
				return e, false, "", nil
			}
		}

		switch e.tab {
		case toolTabFolders:
			switch km.String() {
			case "a":
				return e, false, "", e.openFolderComposer(permReadOnly, nil)
			case "A":
				return e, false, "", e.openFolderComposer(permReadWrite, nil)
			case "x":
				return e, false, "", e.openFolderComposer(permBlocked, nil)
			case "e", "enter":
				return e, false, "", e.editSelectedRow()
			case " ", "space":
				e.cycleSelectedFolderPerm()
				return e, false, "", nil
			case "d", "backspace", "delete":
				e.deleteSelectedRow()
				return e, false, "", nil
			case "pgup", "ctrl+u":
				_, _, _, blocks, visH := e.listFrameParts(e.width, e.height)
				total, _, _, _ := measureBlocks(blocks)
				e.folderScroll.scrollBy(-max(visH/2, 2), total, visH)
				return e, false, "", nil
			case "pgdown", "ctrl+d":
				_, _, _, blocks, visH := e.listFrameParts(e.width, e.height)
				total, _, _, _ := measureBlocks(blocks)
				e.folderScroll.scrollBy(max(visH/2, 2), total, visH)
				return e, false, "", nil
			}
		case toolTabEnv:
			switch km.String() {
			case "a", "+":
				return e, false, "", e.openEnvComposer(nil)
			case "e", "enter":
				return e, false, "", e.editSelectedRow()
			case "d", "backspace", "delete":
				e.deleteSelectedRow()
				return e, false, "", nil
			case "pgup", "ctrl+u":
				_, _, _, blocks, visH := e.listFrameParts(e.width, e.height)
				total, _, _, _ := measureBlocks(blocks)
				e.envScroll.scrollBy(-max(visH/2, 2), total, visH)
				return e, false, "", nil
			case "pgdown", "ctrl+d":
				_, _, _, blocks, visH := e.listFrameParts(e.width, e.height)
				total, _, _, _ := measureBlocks(blocks)
				e.envScroll.scrollBy(max(visH/2, 2), total, visH)
				return e, false, "", nil
			}
		case toolTabAdvanced:
			if k := km.String(); k == " " || k == "space" || k == "enter" {
				if sel, ok := e.advSheet.SelectedRow(); ok && sel.Kind == tui.RowAction {
					switch sel.ID {
					case "te-adv-reset":
						e.resetBuiltinOverrides()
						return e, false, "", nil
					case "te-adv-delete":
						if del := e.deleteCustomTool(); del != "" {
							return e, true, del, nil
						}
						return e, false, "", nil
					}
				}
			}
			var closed bool
			var delName string
			e, closed, delName, cmd = e.updateAdvSheet(km)
			if closed {
				return e, true, delName, cmd
			}
			return e, false, "", cmd
		case toolTabCount:
		}
	}

	switch e.tab {
	case toolTabFolders:
		e.folderList, _, cmd = e.folderList.Update(km)
		e.syncFolderScroll()
	case toolTabEnv:
		e.envList, _, cmd = e.envList.Update(km)
		e.syncEnvScroll()
	case toolTabAdvanced, toolTabCount:
	}
	return e, false, "", cmd
}

func (e *toolEditorModel) updateMetaEdit(msg tea.Msg) tea.Cmd {
	if mc, ok := msg.(tea.MouseClickMsg); ok && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
		if e.origName == "" && e.activeProf != "" && zone.Get(e.zonePrefix+"meta-enable").InBounds(mc) {
			e.metaEnableOnProfile = !e.metaEnableOnProfile
		}
		return nil
	}
	if km, ok := msg.(tea.KeyPressMsg); ok {
		switch km.String() {
		case "ctrl+t", "f2":
			if e.origName == "" && e.activeProf != "" {
				e.metaEnableOnProfile = !e.metaEnableOnProfile
				return nil
			}
		case "enter":
			if !e.isBuiltin && e.metaInput.EditingKey() {
				name := strings.TrimSpace(e.metaInput.Key())
				if err := validateToolMetaName(e.state, name, e.origName); err != nil {
					e.metaInput.SetError(err.Error())
					return nil
				}
				if e.origName != "" {
					return e.applyMetaSubmit(name, e.metaInput.Value())
				}
			}
		}
	}
	var sub tui.KeyValueSubmit
	var cmd tea.Cmd
	e.metaInput, sub, cmd = e.metaInput.Update(msg)
	if sub.Cancelled {
		e.metaEditing = false
		if e.origName == "" {
			e.closeEditor()
		}
		e.syncHideCursors()
		return cmd
	}
	if sub.Submitted {
		submitCmd := e.applyMetaSubmit(sub.Key, sub.Value)
		return batchCmds(cmd, submitCmd)
	}
	return cmd
}

func (e toolEditorModel) updateNonKeyMsg(msg tea.Msg) (toolEditorModel, bool, string, tea.Cmd) {
	var cmd tea.Cmd
	switch e.tab {
	case toolTabFolders:
		if e.folderList.IsFiltering() {
			e.folderList, _, cmd = e.folderList.Update(msg)
			e.syncFolderScroll()
		}
	case toolTabEnv:
		if e.envList.IsFiltering() {
			e.envList, _, cmd = e.envList.Update(msg)
			e.syncEnvScroll()
		}
	case toolTabAdvanced:
		if e.advSheet.IsEditing() {
			var closed bool
			var delName string
			e, closed, delName, cmd = e.updateAdvSheet(msg)
			if closed {
				return e, true, delName, cmd
			}
		}
	case toolTabCount:
	}
	return e, false, "", cmd
}

func (e toolEditorModel) updateMouse(mm tea.MouseMsg) (toolEditorModel, bool, string, tea.Cmd) {
	if mw, isWheel := mm.(tea.MouseWheelMsg); isWheel {
		switch e.tab {
		case toolTabFolders:
			_, _, _, blocks, visH := e.listFrameParts(e.width, e.height)
			total, _, _, _ := measureBlocks(blocks)
			switch mw.Button {
			case tea.MouseWheelUp:
				e.folderScroll.scrollBy(-2, total, visH)
			case tea.MouseWheelDown:
				e.folderScroll.scrollBy(2, total, visH)
			default:
			}
			return e, false, "", nil
		case toolTabEnv:
			_, _, _, blocks, visH := e.listFrameParts(e.width, e.height)
			total, _, _, _ := measureBlocks(blocks)
			switch mw.Button {
			case tea.MouseWheelUp:
				e.envScroll.scrollBy(-2, total, visH)
			case tea.MouseWheelDown:
				e.envScroll.scrollBy(2, total, visH)
			default:
			}
			return e, false, "", nil
		case toolTabAdvanced:
			return e.updateAdvSheet(mm)
		case toolTabCount:
			return e, false, "", nil
		}
	}

	mc, isClick := mm.(tea.MouseClickMsg)
	if !isClick || mc.Button != tea.MouseLeft || zone.DefaultManager == nil {
		return e, false, "", nil
	}
	if idx, clicked := tui.ClickedSectionPill(e.zonePrefix, int(toolTabCount), mm); clicked {
		e.tab = toolEditorTab(idx)
		e.errMsg = ""
		e.syncHideCursors()
		return e, false, "", nil
	}
	if zone.Get(e.zonePrefix + "edit-meta").InBounds(mm) {
		e.startMetaEdit()
		return e, false, "", nil
	}
	if zone.Get(e.zonePrefix + "toggle-prof").InBounds(mm) {
		cfg := e.state.draftConfig()
		enabled := false
		if cfg != nil && e.activeProf != "" {
			if ctx, ok := cfg.Contexts[e.activeProf]; ok {
				enabled = slices.Contains(ctx.Capabilities, e.toolName)
			}
		}
		if err := e.setEnabledOnProfile(!enabled); err != nil {
			e.errMsg = err.Error()
		} else {
			e.syncLists()
		}
		return e, false, "", nil
	}
	if zone.Get(e.zonePrefix + "reset").InBounds(mm) {
		e.resetBuiltinOverrides()
		return e, false, "", nil
	}
	if zone.Get(e.zonePrefix + "undo").InBounds(mm) {
		e.performUndo()
		return e, false, "", nil
	}
	if zone.Get(e.zonePrefix + "add-allow").InBounds(mm) {
		return e, false, "", e.openFolderComposer(permReadOnly, nil)
	}
	if zone.Get(e.zonePrefix + "add-block").InBounds(mm) {
		return e, false, "", e.openFolderComposer(permBlocked, nil)
	}
	if zone.Get(e.zonePrefix + "add-env").InBounds(mm) {
		return e, false, "", e.openEnvComposer(nil)
	}

	switch e.tab {
	case toolTabFolders:
		if idx, hit := clickedListBlockIndex(e.zonePrefix+"fld-", len(e.folderList.FilteredItems()), mm); hit {
			e.folderList.SetCursor(idx)
			e.syncFolderScroll()
		}
	case toolTabEnv:
		if idx, hit := clickedListBlockIndex(e.zonePrefix+"env-", len(e.envList.FilteredItems()), mm); hit {
			e.envList.SetCursor(idx)
			e.syncEnvScroll()
		}
	case toolTabAdvanced, toolTabCount:
	}
	return e, false, "", nil
}

func (e toolEditorModel) updateAdvSheet(msg tea.Msg) (toolEditorModel, bool, string, tea.Cmd) {
	prevRev := e.state.stageRevision()
	var cmd tea.Cmd
	e.advSheet, cmd = e.advSheet.Update(msg)
	if e.advSheet.ErrMsg() == "" && e.state.stageRevision() != prevRev {
		cfg := e.state.draftConfig()
		if !e.isBuiltin && e.origName != "" {
			exists := false
			if cfg != nil {
				_, exists = cfg.Capabilities[e.toolName]
			}
			if !exists {
				deleted := e.toolName
				e.closeEditor()
				return e, true, deleted, cmd
			}
		}
		if desc := e.state.undoDescription(); desc != "" {
			e.errMsg, e.warnMsg = "", ""
			e.infoMsg = desc
		}
		e.syncLists()
	}
	return e, false, "", cmd
}

const (
	toolEditorFoldersHints   = "a:+allow  A:+write  x:+block  e:edit  Space:RO/RW/block  d:remove  u:undo  /:filter  m:meta  [/]:tab  Esc:tools"
	toolEditorEnvHints       = "a:+allow var  e:edit  d:remove  u:undo  /:filter  m:meta  [/]:tab  Esc:tools"
	toolEditorAdvancedHints  = "Space:toggle  ←/→:cycle  Enter/e:edit  m:meta  u:undo  [/]:tab  Esc:tools"
	toolEditorMetaNewHints   = "Tab:field  Enter:create & add folders  Ctrl+T:toggle profile  Esc:cancel"
	toolEditorMetaEditHints  = "Tab:field  Enter:save  Esc:cancel"
	toolEditorMetaBuiltHints = "Enter:save override (empty reverts)  Esc:cancel"
)

func (e toolEditorModel) footerHints() string {
	if e.metaEditing {
		if e.isBuiltin {
			return toolEditorMetaBuiltHints
		}
		if e.origName == "" {
			return toolEditorMetaNewHints
		}
		return toolEditorMetaEditHints
	}
	switch e.tab {
	case toolTabEnv:
		return toolEditorEnvHints
	case toolTabAdvanced:
		return toolEditorAdvancedHints
	case toolTabFolders, toolTabCount:
		return toolEditorFoldersHints
	default:
		return toolEditorFoldersHints
	}
}

func (e toolEditorModel) headerBlocks(maxW int) []bodyBlock {
	var title string
	switch {
	case e.origName == "":
		title = "Tools & Integrations › New Custom Tool"
	case e.isBuiltin:
		title = "Tools & Integrations › Customize Built-In: " + e.toolName
	default:
		title = "Tools & Integrations › Edit Tool: " + e.toolName
	}

	backText := "[← Back to Tools (Esc)]"
	backBtn := e.theme.KeyBadge.Render(backText)
	if e.theme.NoColor {
		backBtn = backText
	}
	if zone.DefaultManager != nil {
		backBtn = zone.Mark(e.zonePrefix+"back", backBtn)
	}

	var blocks []bodyBlock
	cleanTitle := tui.SanitizeText(title)
	if lipgloss.Width(cleanTitle)+2+lipgloss.Width(backBtn) <= maxW {
		blocks = append(blocks, bodyBlock{lines: []string{joinLR(e.theme.HeadingBar.Render(cleanTitle), backBtn, maxW)}})
	} else {
		for _, wl := range wrapPathOrText(cleanTitle, maxW, maxW) {
			blocks = append(blocks, bodyBlock{lines: []string{e.theme.HeadingBar.Render(wl)}})
		}
		blocks = append(blocks, bodyBlock{lines: []string{tui.Truncate(backBtn, maxW)}})
	}
	blocks = append(blocks, bodyBlock{lines: []string{e.theme.Muted.Render(strings.Repeat("─", maxW))}})
	return blocks
}

func (e toolEditorModel) metadataSummaryBlocks(cfg *config.Config, maxW int) []bodyBlock {
	var blocks []bodyBlock
	var def config.CapabilityDef
	var hasUserDef bool
	if cfg != nil {
		def, hasUserDef = cfg.Capabilities[e.toolName]
	}
	desc := strings.TrimSpace(def.Description)
	if e.isBuiltin && desc == "" {
		if base, ok := capability.Builtins()[e.toolName]; ok {
			desc = base.Description
		}
	}
	if desc == "" {
		desc = "(no description)"
	}

	nameLine := "Name: " + e.toolName
	if e.isBuiltin {
		nameLine += " (Built-in)"
	}
	nameLine += "  ·  " + desc
	for _, wl := range wrapPathOrText(nameLine, maxW, maxW) {
		blocks = append(blocks, bodyBlock{lines: []string{e.theme.Text.Render(wl)}})
	}

	var actionBtns []string
	if e.activeProf != "" {
		enabled := false
		if cfg != nil {
			if ctx, ok := cfg.Contexts[e.activeProf]; ok {
				enabled = slices.Contains(ctx.Capabilities, e.toolName)
			}
		}
		chk := "[ ]"
		if enabled {
			chk = "[x]"
		}
		profText := chk + " Enabled on " + e.activeProf
		profBtn := e.theme.Muted.Render(profText)
		if enabled {
			profBtn = e.theme.StatusOK.Render(profText)
		}
		if e.theme.NoColor {
			profBtn = profText
		}
		if zone.DefaultManager != nil {
			profBtn = zone.Mark(e.zonePrefix+"toggle-prof", profBtn)
		}
		actionBtns = append(actionBtns, profBtn)
	}

	editText := "[m:edit name/desc]"
	if e.isBuiltin {
		editText = "[m:edit description]"
	}
	editBtn := e.theme.KeyBadge.Render(editText)
	if e.theme.NoColor {
		editBtn = editText
	}
	if zone.DefaultManager != nil {
		editBtn = zone.Mark(e.zonePrefix+"edit-meta", editBtn)
	}
	actionBtns = append(actionBtns, editBtn)

	if e.isBuiltin && hasUserDef {
		rstText := "[R:reset overrides]"
		rstBtn := e.theme.StatusWarn.Render(rstText)
		if e.theme.NoColor {
			rstBtn = rstText
		}
		if zone.DefaultManager != nil {
			rstBtn = zone.Mark(e.zonePrefix+"reset", rstBtn)
		}
		actionBtns = append(actionBtns, rstBtn)
	}

	for _, bl := range wrapButtons(actionBtns, "  ", maxW) {
		blocks = append(blocks, bodyBlock{lines: []string{bl}})
	}
	return blocks
}

func (e toolEditorModel) metaEditorBlocks(maxW int) []bodyBlock {
	var blocks []bodyBlock
	subTitle := "Tool Identity & Description"
	if e.isBuiltin {
		subTitle = "Description Override"
	} else if e.origName != "" {
		subTitle = "Edit Name & Description"
	}
	blocks = append(blocks, bodyBlock{lines: renderSubheadingBar(e.theme, subTitle, maxW)})

	if e.isBuiltin {
		if base, ok := capability.Builtins()[e.toolName]; ok && base.Description != "" {
			for _, wl := range wrapPathOrText("Built-in default: "+base.Description, maxW, maxW) {
				blocks = append(blocks, bodyBlock{lines: []string{e.theme.Muted.Render(wl)}})
			}
		}
	}

	kvCopy := e.metaInput
	kvCopy.SetTheme(e.theme)
	kvCopy.SetWidth(maxW)
	kvView := kvCopy.View(maxW)
	if kvView != "" {
		blocks = append(blocks, bodyBlock{lines: strings.Split(kvView, "\n")})
	}

	if !e.isBuiltin && e.origName == "" && e.activeProf != "" {
		chk := "[ ]"
		if e.metaEnableOnProfile {
			chk = "[x]"
		}
		chkText := chk + " Enable on " + e.activeProf + " (Ctrl+T)"
		chkRender := e.theme.Text.Render(chkText)
		if e.metaEnableOnProfile && !e.theme.NoColor {
			chkRender = e.theme.StatusOK.Render(chk) + " " + e.theme.Text.Render("Enable on "+e.activeProf+" ") + e.theme.Muted.Render("(Ctrl+T)")
		}
		if zone.DefaultManager != nil {
			chkRender = zone.Mark(e.zonePrefix+"meta-enable", chkRender)
		}
		blocks = append(blocks, bodyBlock{lines: []string{tui.Truncate(chkRender, maxW)}})
	}
	return blocks
}

func (e toolEditorModel) sectionBarBlocks(maxW int) []bodyBlock {
	folderCnt := len(e.folderList.Items())
	envCnt := len(e.envList.Items())

	var btns []string
	switch e.tab {
	case toolTabFolders:
		allowLbl := "[+ Allow (a)]"
		blockLbl := "[+ Block (x)]"
		b1 := e.theme.KeyBadge.Render(allowLbl)
		b2 := e.theme.StatusErr.Render(blockLbl)
		if e.theme.NoColor {
			b1, b2 = allowLbl, blockLbl
		}
		if zone.DefaultManager != nil {
			b1 = zone.Mark(e.zonePrefix+"add-allow", b1)
			b2 = zone.Mark(e.zonePrefix+"add-block", b2)
		}
		btns = append(btns, b1, b2)
	case toolTabEnv:
		allowLbl := "[+ Allow Var (a)]"
		b1 := e.theme.KeyBadge.Render(allowLbl)
		if e.theme.NoColor {
			b1 = allowLbl
		}
		if zone.DefaultManager != nil {
			b1 = zone.Mark(e.zonePrefix+"add-env", b1)
		}
		btns = append(btns, b1)
	case toolTabAdvanced, toolTabCount:
	}

	if e.state.undoDescription() != "" {
		undoLbl := "[Undo (u)]"
		ub := e.theme.StatusInfo.Render(undoLbl)
		if e.theme.NoColor {
			ub = undoLbl
		}
		if zone.DefaultManager != nil {
			ub = zone.Mark(e.zonePrefix+"undo", ub)
		}
		btns = append(btns, ub)
	}

	btnGroup := strings.Join(btns, "  ")
	spec := tui.SectionPillsSpec{
		ZonePrefix:   e.zonePrefix,
		Names:        []string{fmt.Sprintf("Folders (%d)", folderCnt), fmt.Sprintf("Env Vars (%d)", envCnt), "Advanced"},
		CompactNames: []string{fmt.Sprintf("Folders (%d)", folderCnt), fmt.Sprintf("Env (%d)", envCnt), "Adv"},
		TightNames:   []string{"Dir", "Env", "Adv"},
		Active:       int(e.tab),
		Hints:        []string{"([/])"},
		MinPrefixW:   90,
	}

	if btnGroup != "" {
		pillBudget := max(maxW-lipgloss.Width(btnGroup)-2, 20)
		pills := tui.RenderSectionPills(e.theme, spec, pillBudget)
		if lipgloss.Width(pills)+2+lipgloss.Width(btnGroup) <= maxW {
			return []bodyBlock{{lines: []string{joinLR(pills, btnGroup, maxW)}}}
		}
		var out []bodyBlock
		out = append(out, bodyBlock{lines: []string{tui.RenderSectionPills(e.theme, spec, maxW)}})
		for _, bl := range wrapButtons(btns, "  ", maxW) {
			out = append(out, bodyBlock{lines: []string{bl}})
		}
		return out
	}

	return []bodyBlock{{lines: []string{tui.RenderSectionPills(e.theme, spec, maxW)}}}
}

func (e toolEditorModel) bannerBlocks(maxW int) []bodyBlock {
	var msg string
	var lvl tui.BannerLevel
	var pfx string
	switch {
	case e.errMsg != "":
		msg, lvl, pfx = e.errMsg, tui.BannerError, "!"
	case e.warnMsg != "":
		msg, lvl, pfx = e.warnMsg, tui.BannerWarn, "!"
	case e.infoMsg != "":
		msg, lvl, pfx = e.infoMsg, tui.BannerInfo, "i"
	default:
		return nil
	}
	b := tui.Banner{Level: lvl, Prefix: pfx, Message: msg}.Render(e.theme, maxW)
	if b == "" {
		return nil
	}
	return []bodyBlock{{lines: strings.Split(b, "\n")}}
}

func (e toolEditorModel) topChromeBlocks(cfg *config.Config, maxW, maxH int) []bodyBlock {
	top := e.headerBlocks(maxW)
	if e.metaEditing {
		top = append(top, e.metaEditorBlocks(maxW)...)
		top = append(top, e.bannerBlocks(maxW)...)
		if e.origName == "" {
			return top
		}
		top = append(top, e.sectionBarBlocks(maxW)...)
	} else {
		top = append(top, e.metadataSummaryBlocks(cfg, maxW)...)
		top = append(top, e.sectionBarBlocks(maxW)...)
		top = append(top, e.bannerBlocks(maxW)...)
	}
	if maxH >= 26 {
		top = append(top, bodyBlock{lines: []string{""}})
	}
	return top
}

func (e toolEditorModel) listFrameParts(width, height int) (maxW, maxH int, top, body []bodyBlock, visH int) {
	maxW = max(width, 16)
	maxH = max(height, 4)
	e.syncHideCursors()
	cfg := e.state.draftConfig()

	top = e.topChromeBlocks(cfg, maxW, maxH)
	hints := e.footerHints()
	footerH := len(renderKeyHintsWrapped(e.theme, hints, maxW))

	if e.composer.Active() {
		topLineCount := 0
		for _, tb := range top {
			topLineCount += len(tb.lines)
		}
		baseComposer := e.composer.RenderBlocks(e.theme, maxW, 0)
		baseCompLines := 0
		for _, cb := range baseComposer {
			baseCompLines += len(cb.lines)
		}
		// Keep at least 3-4 list rows visible below the composer whenever possible.
		remForSuggest := maxH - topLineCount - footerH - baseCompLines - 1 - 4
		maxSuggest := min(5, max(remForSuggest, 0))
		if maxH < 26 {
			maxSuggest = min(3, max(remForSuggest, 0))
		}
		top = append(top, e.composer.RenderBlocks(e.theme, maxW, maxSuggest)...)
	}

	switch e.tab {
	case toolTabEnv:
		body = append(body, bodyBlock{lines: renderSubheadingBar(e.theme, "Environment Variable Rules", maxW)})
		body = append(body, renderWrappedListBlocks(e.envList, e.theme, e.zonePrefix+"env-", maxW, false)...)
	case toolTabFolders, toolTabAdvanced, toolTabCount:
		body = append(body, bodyBlock{lines: renderSubheadingBar(e.theme, "Folder Rules", maxW)})
		body = append(body, renderWrappedListBlocks(e.folderList, e.theme, e.zonePrefix+"fld-", maxW, false)...)
	}

	topH := 0
	for _, tb := range top {
		topH += len(tb.lines)
	}
	visH = max(maxH-topH-footerH, 2)
	return maxW, maxH, top, body, visH
}

func (e toolEditorModel) View(width, height int, activeProfile string) string {
	if activeProfile != "" {
		e.activeProf = activeProfile
	}
	maxW := max(width, 16)
	maxH := max(height, 4)
	e.syncHideCursors()
	cfg := e.state.draftConfig()

	if e.metaEditing && e.origName == "" {
		top := e.topChromeBlocks(cfg, maxW, maxH)
		footerLines := renderKeyHintsWrapped(e.theme, e.footerHints(), maxW)
		return renderFixedPaneWithFooter(top, nil, footerLines, maxW, maxH)
	}

	if e.tab == toolTabAdvanced {
		top := e.topChromeBlocks(cfg, maxW, maxH)
		footerLines := renderKeyHintsWrapped(e.theme, e.footerHints(), maxW)
		topH := 0
		for _, tb := range top {
			topH += len(tb.lines)
		}
		bodyH := max(maxH-topH-len(footerLines), 2)
		var bodyLines []string
		bodyLines = append(bodyLines, renderSubheadingBar(e.theme, "Advanced Settings", maxW)...)
		sheetH := max(bodyH-len(bodyLines), 1)
		if sheetOut := e.advSheet.View(maxW, sheetH); sheetOut != "" {
			bodyLines = append(bodyLines, strings.Split(sheetOut, "\n")...)
		}
		return renderFixedPaneWithFooter(top, bodyLines, footerLines, maxW, maxH)
	}

	_, _, top, body, _ := e.listFrameParts(maxW, maxH)
	sc := e.folderScroll
	if e.tab == toolTabEnv {
		sc = e.envScroll
	}
	return renderScrollableFrame(top, body, e.footerHints(), sc, maxW, maxH, e.theme)
}

func renderFixedPaneWithFooter(top []bodyBlock, bodyLines, footerLines []string, maxW, maxH int) string {
	var out []string
	topBudget := max(maxH-len(footerLines)-min(len(bodyLines), 2), 0)
	for _, tb := range top {
		if len(out) >= topBudget {
			break
		}
		lines := markVisibleBlock(tb.zoneID, tb.lines)
		rem := topBudget - len(out)
		if len(lines) > rem {
			lines = lines[:rem]
		}
		out = append(out, lines...)
	}
	bodyBudget := max(maxH-len(out)-len(footerLines), 0)
	if len(bodyLines) > bodyBudget {
		bodyLines = bodyLines[:bodyBudget]
	}
	out = append(out, bodyLines...)
	for len(out) < maxH-len(footerLines) {
		out = append(out, "")
	}
	remFooter := max(maxH-len(out), 0)
	if len(footerLines) > remFooter {
		footerLines = footerLines[:remFooter]
	}
	out = append(out, footerLines...)
	for i := range out {
		if lipgloss.Width(out[i]) > maxW {
			out[i] = tui.Truncate(out[i], maxW)
		}
	}
	return strings.Join(out, "\n")
}
