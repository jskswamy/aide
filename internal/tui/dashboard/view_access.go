package dashboard

import (
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
	zone "github.com/lrstanley/bubblezone/v2"
)

func guardPlainLabel(name string) string {
	switch name {
	case "project-secrets":
		return "Project .env files"
	case "dev-credentials":
		return "Dev credentials"
	case "aide-secrets":
		return "aide secret vault"
	case "multiplexer":
		return "Terminal multiplexers"
	case "ssh":
		return "SSH keys & agent"
	case "aide-control":
		return "aide settings & vault protection"
	case "base":
		return "Core deny-by-default isolation"
	case "system-runtime":
		return "OS binaries & devices"
	case "network":
		return "Network socket controls"
	case "filesystem":
		return "Basic folder traversal"
	case "git-integration":
		return "Git config (read-only)"
	case "keychain":
		return "OS Keychain certificates"
	case "node-toolchain":
		return "Node.js runtime support"
	case "nix-toolchain":
		return "Nix store (read-only)"
	default:
		return name
	}
}

func guardPlainDesc(name, fallback string) string {
	switch name {
	case "project-secrets":
		return "Block .env files and writes to .git/hooks"
	case "dev-credentials":
		return "Block cloud/database/package credentials (~/.aws, ~/.kube, ...)"
	case "aide-secrets":
		return "Block encrypted secret stores and age keys"
	case "multiplexer":
		return "Block terminal multiplexer control sockets"
	case "ssh":
		return "Allow reading ~/.ssh keys, agent, and SSH ports when checked"
	default:
		return fallback
	}
}

type ruleItemKind int

const (
	ruleItemLockedFolder ruleItemKind = iota
	ruleItemLockedEnv
	ruleItemReadableExtra
	ruleItemReadableLegacy
	ruleItemWritableExtra
	ruleItemWritableLegacy
	ruleItemDenied
	ruleItemDeniedExtra
	ruleItemEnvAllow
	ruleItemEnvDeny
)

type ruleListMeta struct {
	kind  ruleItemKind
	value string
}

// policyPanel provides the unified plain-English [Folders] / [Environment] /
// [Protections] rules editor shared between Access & Isolation and Isolation Presets.
type policyPanel struct {
	state      *dashboardState
	theme      tui.Theme
	tab        AccessTab
	folderList tui.FilterList
	envList    tui.FilterList
	protSheet  tui.PropertySheet
	zonePrefix string
	width      int
	height     int
}

func newPolicyPanel(state *dashboardState, theme tui.Theme, zonePrefix string) policyPanel {
	fl := tui.NewFilterList(theme, nil)
	fl.HideDescription = true
	fl.EmptyText = "(no extra folder rules; press a to allow or x to block)"

	el := tui.NewFilterList(theme, nil)
	el.HideDescription = true
	el.EmptyText = "(no custom env rules; press a to allow or x to block key)"

	return policyPanel{
		state:      state,
		theme:      theme,
		folderList: fl,
		envList:    el,
		protSheet:  tui.NewPropertySheet(theme),
		zonePrefix: zonePrefix,
		width:      72,
		height:     16,
	}
}

func (p *policyPanel) SetSize(w, h int) {
	p.width = max(w, 16)
	p.height = max(h, 4)
	listH := max(h-5, 3)
	p.folderList.SetSize(w, listH)
	p.envList.SetSize(w, listH)
}

func (p policyPanel) IsCapturingInput() bool {
	switch p.tab {
	case AccessFolders:
		return p.folderList.IsFiltering()
	case AccessEnv:
		return p.envList.IsFiltering()
	case AccessProtections:
		return p.protSheet.IsEditing()
	case accessTabCount:
		return false
	default:
		return false
	}
}

func (p *policyPanel) HandleEsc() bool {
	if p.tab == AccessFolders && (p.folderList.IsFiltering() || p.folderList.FilterValue() != "") {
		p.folderList.ClearFilter()
		return true
	}
	if p.tab == AccessEnv && (p.envList.IsFiltering() || p.envList.FilterValue() != "") {
		p.envList.ClearFilter()
		return true
	}
	if p.tab == AccessProtections && p.protSheet.IsEditing() {
		var cmd tea.Cmd
		p.protSheet, cmd = p.protSheet.Update(tea.KeyPressMsg{Code: tea.KeyEsc})
		_ = cmd
		return true
	}
	return false
}

func (p *policyPanel) sync(cfg *config.Config, pol *config.SandboxPolicy, ro bool, onMutate func(func(*config.SandboxPolicy) error) error) {
	p.protSheet.SetPathContext(p.state.homeDir, p.state.cwd)
	p.syncFolders(cfg, pol)
	p.syncEnv(cfg, pol)
	p.syncProtections(pol, ro, onMutate)
}

func (p *policyPanel) syncFolders(cfg *config.Config, pol *config.SandboxPolicy) {
	var items []tui.ListItem
	items = append(items, tui.ListItem{
		ID:    "locked:vault",
		Title: "~/.config/aide/secrets",
		Badge: "BLOCKED · All Profiles (locked)",
		Meta:  ruleListMeta{kind: ruleItemLockedFolder, value: "~/.config/aide/secrets"},
	})
	if cfg != nil {
		for _, np := range cfg.NeverAllow {
			items = append(items, tui.ListItem{
				ID:    "locked:na:" + np,
				Title: homepath.Tilde(np, p.state.homeDir),
				Badge: "BLOCKED · All Profiles (locked)",
				Meta:  ruleListMeta{kind: ruleItemLockedFolder, value: np},
			})
		}
	}
	if pol != nil {
		for _, rp := range pol.Readable {
			items = append(items, tui.ListItem{
				ID:    "ro-leg:" + rp,
				Title: homepath.Tilde(rp, p.state.homeDir),
				Badge: "READ-ONLY",
				Meta:  ruleListMeta{kind: ruleItemReadableLegacy, value: rp},
			})
		}
		for _, rp := range pol.ReadableExtra {
			items = append(items, tui.ListItem{
				ID:    "ro:" + rp,
				Title: homepath.Tilde(rp, p.state.homeDir),
				Badge: "READ-ONLY",
				Meta:  ruleListMeta{kind: ruleItemReadableExtra, value: rp},
			})
		}
		for _, wp := range pol.Writable {
			items = append(items, tui.ListItem{
				ID:    "rw-leg:" + wp,
				Title: homepath.Tilde(wp, p.state.homeDir),
				Badge: "READ & WRITE",
				Meta:  ruleListMeta{kind: ruleItemWritableLegacy, value: wp},
			})
		}
		for _, wp := range pol.WritableExtra {
			items = append(items, tui.ListItem{
				ID:    "rw:" + wp,
				Title: homepath.Tilde(wp, p.state.homeDir),
				Badge: "READ & WRITE",
				Meta:  ruleListMeta{kind: ruleItemWritableExtra, value: wp},
			})
		}
		for _, dp := range pol.Denied {
			items = append(items, tui.ListItem{
				ID:    "deny-leg:" + dp,
				Title: homepath.Tilde(dp, p.state.homeDir),
				Badge: "BLOCKED",
				Meta:  ruleListMeta{kind: ruleItemDenied, value: dp},
			})
		}
		for _, dp := range pol.DeniedExtra {
			items = append(items, tui.ListItem{
				ID:    "deny:" + dp,
				Title: homepath.Tilde(dp, p.state.homeDir),
				Badge: "BLOCKED",
				Meta:  ruleListMeta{kind: ruleItemDeniedExtra, value: dp},
			})
		}
	}
	p.folderList.SetItems(items)
}

func (p *policyPanel) syncEnv(cfg *config.Config, pol *config.SandboxPolicy) {
	var items []tui.ListItem
	if cfg != nil {
		for _, nv := range cfg.NeverAllowEnv {
			items = append(items, tui.ListItem{
				ID:    "locked:env:" + nv,
				Title: nv,
				Badge: "BLOCKED · All Profiles (locked)",
				Meta:  ruleListMeta{kind: ruleItemLockedEnv, value: nv},
			})
		}
	}
	if pol != nil {
		for _, ev := range pol.EnvAllow {
			badge := "ALLOWED"
			if secretEnvKeyRE.MatchString(ev) {
				badge = "ALLOWED · secret key"
			}
			items = append(items, tui.ListItem{
				ID:    "envallow:" + ev,
				Title: ev,
				Badge: badge,
				Meta:  ruleListMeta{kind: ruleItemEnvAllow, value: ev},
			})
		}
		for _, ev := range pol.EnvDeny {
			items = append(items, tui.ListItem{
				ID:    "envdeny:" + ev,
				Title: ev,
				Badge: "BLOCKED",
				Meta:  ruleListMeta{kind: ruleItemEnvDeny, value: ev},
			})
		}
	}
	p.envList.SetItems(items)
}

func (p *policyPanel) syncProtections(pol *config.SandboxPolicy, ro bool, onMutate func(func(*config.SandboxPolicy) error) error) {
	mutate := func(fn func(*config.SandboxPolicy) error) error {
		if ro || onMutate == nil {
			return nil
		}
		return onMutate(fn)
	}

	netLabel := "Restricted (outbound only)"
	var allowPorts []int
	if pol != nil && pol.Network != nil {
		switch pol.Network.Mode {
		case "none":
			netLabel = "Blocked (no network)"
		case "unrestricted":
			netLabel = "Unrestricted (all ports/inbound)"
		case "outbound", "":
			netLabel = "Restricted (outbound only)"
		}
		allowPorts = pol.Network.AllowPorts
	}
	allowSub := pol != nil && pol.AllowSubprocess != nil && *pol.AllowSubprocess

	rows := []tui.PropertyRow{
		{ID: "pr-hdr-net", Kind: tui.RowSubheader, Label: "Network & Processes"},
		{
			ID:       "pr-network",
			Kind:     tui.RowCycle,
			Label:    "Network Access",
			Value:    netLabel,
			Options:  []string{"Restricted (outbound only)", "Blocked (no network)", "Unrestricted (all ports/inbound)"},
			ReadOnly: ro,
			OnCycle: func(val string) error {
				mode := "outbound"
				switch val {
				case "Blocked (no network)":
					mode = "none"
				case "Unrestricted (all ports/inbound)":
					mode = "unrestricted"
				}
				return mutate(func(sp *config.SandboxPolicy) error {
					if sp.Network == nil {
						sp.Network = &config.NetworkPolicy{}
					}
					sp.Network.Mode = mode
					return nil
				})
			},
		},
		{
			ID:          "pr-ports",
			Kind:        tui.RowText,
			Label:       "Allowed Ports",
			Value:       formatPortsCSV(allowPorts),
			Placeholder: "443, 8443 (empty clears)",
			ReadOnly:    ro,
			OnSubmit: func(val string) error {
				ports, err := parsePortsCSV(val)
				if err != nil {
					return err
				}
				return mutate(func(sp *config.SandboxPolicy) error {
					if len(ports) == 0 {
						if sp.Network != nil {
							sp.Network.AllowPorts = nil
						}
						return nil
					}
					if sp.Network == nil {
						sp.Network = &config.NetworkPolicy{Mode: "outbound"}
					}
					sp.Network.AllowPorts = ports
					return nil
				})
			},
		},
		{
			ID:       "pr-subproc",
			Kind:     tui.RowToggle,
			Label:    "Allow Subprocesses",
			BoolVal:  allowSub,
			Hint:     "Permit spawning child helper processes",
			ReadOnly: ro,
			OnToggle: func(val bool) error {
				return mutate(func(sp *config.SandboxPolicy) error {
					b := val
					sp.AllowSubprocess = &b
					return nil
				})
			},
		},
		{ID: "pr-hdr-prot", Kind: tui.RowSubheader, Label: "Built-In Protections"},
	}

	activeSet := resolveActiveGuards(pol, p.state.homeDir, p.state.cwd)
	defaultGuards := guards.DefaultGuardNames()
	var lockedRows []tui.PropertyRow
	for _, g := range guards.AllGuards() {
		gName := g.Name()
		isAlways := g.Type() == "always"
		badge := "protected"
		if !activeSet[gName] {
			badge = "off"
		}
		if gName == "ssh" {
			if activeSet[gName] {
				badge = "allowed (opt-in)"
			} else {
				badge = "blocked (default)"
			}
		}
		if isAlways {
			badge = "always protected (locked)"
		}
		row := tui.PropertyRow{
			ID:       "pr-guard-" + gName,
			Kind:     tui.RowToggle,
			Label:    guardPlainLabel(gName),
			BoolVal:  activeSet[gName],
			Badge:    badge,
			Hint:     guardPlainDesc(gName, g.Description()),
			ReadOnly: ro || isAlways,
			OnToggle: func(enable bool) error {
				return mutate(func(sp *config.SandboxPolicy) error {
					toggleGuardOnPolicy(sp, gName, enable, defaultGuards)
					return nil
				})
			},
		}
		if isAlways {
			lockedRows = append(lockedRows, row)
		} else {
			rows = append(rows, row)
		}
	}
	rows = append(rows, tui.PropertyRow{ID: "pr-hdr-locked", Kind: tui.RowSubheader, Label: "System Protections (always on)"})
	rows = append(rows, lockedRows...)
	p.protSheet.SetRows(rows)
}

func toggleGuardOnPolicy(pol *config.SandboxPolicy, guardName string, enable bool, defaultGuards []string) {
	if len(pol.Guards) > 0 {
		if enable {
			pol.Unguard = slices.DeleteFunc(slices.Clone(pol.Unguard), func(s string) bool { return s == guardName })
			covered := slices.Contains(pol.Guards, "all-default") && slices.Contains(defaultGuards, guardName)
			if !slices.Contains(pol.Guards, guardName) && !covered {
				pol.Guards = append(slices.Clone(pol.Guards), guardName)
			}
			return
		}
		expanded := make([]string, 0, len(pol.Guards)+len(defaultGuards))
		for _, gName := range pol.Guards {
			if gName == "all-default" {
				for _, dg := range defaultGuards {
					if !slices.Contains(expanded, dg) {
						expanded = append(expanded, dg)
					}
				}
				continue
			}
			if !slices.Contains(expanded, gName) {
				expanded = append(expanded, gName)
			}
		}
		expanded = slices.DeleteFunc(expanded, func(s string) bool { return s == guardName })
		pol.Guards = expanded
		if len(pol.Guards) == 0 {
			pol.Unguard = slices.Clone(defaultGuards)
		}
		return
	}
	if enable {
		pol.Unguard = slices.DeleteFunc(slices.Clone(pol.Unguard), func(s string) bool { return s == guardName })
		if !slices.Contains(defaultGuards, guardName) && !slices.Contains(pol.GuardsExtra, guardName) {
			pol.GuardsExtra = append(slices.Clone(pol.GuardsExtra), guardName)
		}
	} else {
		pol.GuardsExtra = slices.DeleteFunc(slices.Clone(pol.GuardsExtra), func(s string) bool { return s == guardName })
		if slices.Contains(defaultGuards, guardName) && !slices.Contains(pol.Unguard, guardName) {
			pol.Unguard = append(slices.Clone(pol.Unguard), guardName)
		}
	}
}

func removeRuleFromPolicy(pol *config.SandboxPolicy, meta ruleListMeta) error {
	if pol == nil {
		return fmt.Errorf("no rules to remove")
	}
	switch meta.kind {
	case ruleItemLockedFolder, ruleItemLockedEnv:
		return fmt.Errorf("blocked across all profiles — edit in All Profiles > Always Blocked")
	case ruleItemReadableExtra:
		pol.ReadableExtra = slices.DeleteFunc(slices.Clone(pol.ReadableExtra), func(s string) bool { return s == meta.value })
	case ruleItemReadableLegacy:
		pol.Readable = slices.DeleteFunc(slices.Clone(pol.Readable), func(s string) bool { return s == meta.value })
	case ruleItemWritableExtra:
		pol.WritableExtra = slices.DeleteFunc(slices.Clone(pol.WritableExtra), func(s string) bool { return s == meta.value })
	case ruleItemWritableLegacy:
		pol.Writable = slices.DeleteFunc(slices.Clone(pol.Writable), func(s string) bool { return s == meta.value })
	case ruleItemDenied:
		pol.Denied = slices.DeleteFunc(slices.Clone(pol.Denied), func(s string) bool { return s == meta.value })
	case ruleItemDeniedExtra:
		pol.DeniedExtra = slices.DeleteFunc(slices.Clone(pol.DeniedExtra), func(s string) bool { return s == meta.value })
	case ruleItemEnvAllow:
		pol.EnvAllow = slices.DeleteFunc(slices.Clone(pol.EnvAllow), func(s string) bool { return s == meta.value })
	case ruleItemEnvDeny:
		pol.EnvDeny = slices.DeleteFunc(slices.Clone(pol.EnvDeny), func(s string) bool { return s == meta.value })
	}
	return nil
}

func (p policyPanel) counts() (folders, env int) {
	for _, it := range p.folderList.Items() {
		if meta, ok := it.Meta.(ruleListMeta); ok && meta.kind != ruleItemLockedFolder {
			folders++
		}
	}
	for _, it := range p.envList.Items() {
		if meta, ok := it.Meta.(ruleListMeta); ok && meta.kind != ruleItemLockedEnv {
			env++
		}
	}
	return folders, env
}

// accessModel drives the Access & Isolation route (`profile/access`).
type accessModel struct {
	state       *dashboardState
	theme       tui.Theme
	modeSel     tui.Selector
	modeFocused bool
	panel       policyPanel
	errMsg      string
	infoMsg     string
	zonePrefix  string
	width       int
	height      int
}

func newAccessModel(state *dashboardState, theme tui.Theme) accessModel {
	sel := tui.NewSelector(theme, "Isolation Mode", []tui.SelectorOption{
		{Value: "Standard", Label: "Standard", Hint: "recommended defaults"},
		{Value: "Custom", Label: "Custom", Hint: "per-profile rules"},
		{Value: "Disabled", Label: "Disabled", Hint: "no sandbox (not recommended)"},
	})
	return accessModel{
		state:      state,
		theme:      theme,
		modeSel:    sel,
		panel:      newPolicyPanel(state, theme, "acc-"),
		zonePrefix: "acc-",
		width:      76,
		height:     18,
	}
}

func (m *accessModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
	m.panel.SetSize(m.width, max(m.height-7, 3))
}

func (m accessModel) IsCapturingInput() bool {
	return m.panel.IsCapturingInput()
}

func (m accessModel) SelectorFocused() bool {
	return m.modeFocused
}

func (m *accessModel) HandleEsc() bool {
	if m.panel.HandleEsc() {
		return true
	}
	if m.modeFocused {
		m.modeFocused = false
		return true
	}
	return false
}

func (m *accessModel) SyncFromState(activeProfile string) {
	cfg := m.state.draftConfig()
	if cfg == nil || activeProfile == "" {
		m.panel.sync(nil, nil, true, nil)
		return
	}
	ctx, ok := cfg.Contexts[activeProfile]
	if !ok {
		m.panel.sync(cfg, nil, true, nil)
		return
	}

	opts := []tui.SelectorOption{
		{Value: "Standard", Label: "Standard", Hint: "recommended defaults"},
	}
	for _, name := range sortedMapKeys(cfg.Sandboxes) {
		opts = append(opts, tui.SelectorOption{
			Value: "preset:" + name,
			Label: "preset:" + name,
			Hint:  "shared preset",
		})
	}
	opts = append(opts,
		tui.SelectorOption{Value: "Custom", Label: "Custom", Hint: "inline profile rules"},
		tui.SelectorOption{Value: "Disabled", Label: "Disabled", Hint: "sandbox: false"},
	)
	modeLabel, resolvedPol := resolvedProfilePolicy(cfg, ctx)
	m.modeSel.SetOptions(opts)
	m.modeSel.SelectValue(modeLabel)

	ro := m.state.isReadOnly() || modeLabel == "Disabled"
	onMutate := func(fn func(*config.SandboxPolicy) error) error {
		return m.mutateWithFork(activeProfile, fn)
	}
	m.panel.sync(cfg, resolvedPol, ro, onMutate)
}

// mutateWithFork applies fn to activeProfile's inline sandbox policy, forking
// from Standard or preset:<name> into Custom (Sandbox.Inline) with an info toast.
func (m *accessModel) mutateWithFork(activeProfile string, fn func(*config.SandboxPolicy) error) error {
	if m.state.isReadOnly() {
		return fmt.Errorf("config is read-only: %s", m.state.stage.ReadOnlyReason())
	}
	var forkedFrom string
	err := m.state.mutateProfile(activeProfile, func(c *config.Context) error {
		mode, basePol := resolvedProfilePolicy(m.state.draftConfig(), *c)
		if mode == "Disabled" {
			return fmt.Errorf("isolation is Disabled — switch mode to Standard or Custom to edit rules")
		}
		if c.Sandbox == nil || c.Sandbox.Inline == nil {
			var next config.SandboxPolicy
			if basePol != nil {
				next = basePol.Clone()
			}
			c.Sandbox = &config.SandboxRef{Inline: &next}
			forkedFrom = mode
		}
		return fn(c.Sandbox.Inline)
	})
	if err == nil && forkedFrom != "" {
		m.infoMsg = fmt.Sprintf("Switched %s to Custom isolation (forked from %s)", activeProfile, forkedFrom)
	}
	return err
}

func (m *accessModel) applySelectedMode(activeProfile string) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	val := m.modeSel.Selected().Value
	if err := m.state.mutateProfile(activeProfile, func(c *config.Context) error {
		switch {
		case val == "Standard":
			c.Sandbox = nil
		case val == "Disabled":
			c.Sandbox = &config.SandboxRef{Disabled: true}
		case val == "Custom":
			if c.Sandbox == nil || c.Sandbox.Inline == nil {
				_, base := resolvedProfilePolicy(m.state.draftConfig(), *c)
				var sp config.SandboxPolicy
				if base != nil {
					sp = base.Clone()
				}
				c.Sandbox = &config.SandboxRef{Inline: &sp}
			}
		case strings.HasPrefix(val, "preset:"):
			c.Sandbox = &config.SandboxRef{ProfileName: strings.TrimPrefix(val, "preset:")}
		}
		return nil
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Set %s isolation mode -> %s", activeProfile, val)
	m.SyncFromState(activeProfile)
}

func (m *accessModel) toggleCleanEnvPosture(activeProfile string) {
	if err := m.mutateWithFork(activeProfile, func(sp *config.SandboxPolicy) error {
		strict := sp.CleanEnv != nil && *sp.CleanEnv
		if strict {
			// Clear pointer so YAML stays clean via omitempty.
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
	m.SyncFromState(activeProfile)
}

func (m accessModel) Update(msg tea.Msg, activeProfile string) (accessModel, tea.Cmd) {
	if m.panel.tab == AccessProtections && m.panel.protSheet.IsEditing() {
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.panel.protSheet, cmd = m.panel.protSheet.Update(msg)
		if m.panel.protSheet.ErrMsg() != "" {
			m.errMsg = m.panel.protSheet.ErrMsg()
		} else if m.state.stageRevision() != prevRev {
			m.errMsg = ""
			m.SyncFromState(activeProfile)
		}
		return m, cmd
	}

	cfg := m.state.draftConfig()
	var mode string
	if cfg != nil {
		if ctx, ok := cfg.Contexts[activeProfile]; ok {
			mode, _ = resolvedProfilePolicy(cfg, ctx)
		}
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		if !m.panel.IsCapturingInput() {
			if idx, clicked := tui.ClickedSectionPill(m.zonePrefix, int(accessTabCount), mm); clicked {
				m.panel.tab = AccessTab(idx)
				return m, nil
			}
			if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if zone.Get(m.zonePrefix + "mode").InBounds(mm) {
					m.modeSel.Next()
					m.applySelectedMode(activeProfile)
					return m, nil
				}
				if zone.Get(m.zonePrefix + "env-posture").InBounds(mm) {
					m.toggleCleanEnvPosture(activeProfile)
					return m, nil
				}
				if zone.Get(m.zonePrefix + "allow-rule").InBounds(mm) {
					return m.openRuleModal(mode, PolarityAllow)
				}
				if zone.Get(m.zonePrefix + "block-rule").InBounds(mm) {
					return m.openRuleModal(mode, PolarityBlock)
				}
			}
		}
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
				m.SyncFromState(activeProfile)
			}
			return m, cmd
		case accessTabCount:
		}
		return m, nil
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		switch m.panel.tab {
		case AccessFolders:
			if m.panel.folderList.IsFiltering() {
				var cmd tea.Cmd
				m.panel.folderList, _, cmd = m.panel.folderList.Update(msg)
				return m, cmd
			}
		case AccessEnv:
			if m.panel.envList.IsFiltering() {
				var cmd tea.Cmd
				m.panel.envList, _, cmd = m.panel.envList.Update(msg)
				return m, cmd
			}
		case AccessProtections, accessTabCount:
		}
		return m, nil
	}

	if m.modeFocused {
		switch km.String() {
		case "j", "down":
			m.modeFocused = false
			return m, nil
		default:
			var changed bool
			m.modeSel, changed = m.modeSel.Update(km)
			if changed {
				m.applySelectedMode(activeProfile)
			}
			return m, nil
		}
	}

	if !m.panel.IsCapturingInput() {
		switch km.String() {
		case "[":
			m.panel.tab = (m.panel.tab - 1 + accessTabCount) % accessTabCount
			return m, nil
		case "]":
			m.panel.tab = (m.panel.tab + 1) % accessTabCount
			return m, nil
		case "m":
			m.modeFocused = true
			return m, nil
		case "e":
			m.toggleCleanEnvPosture(activeProfile)
			return m, nil
		case "a":
			if m.panel.tab != AccessProtections {
				return m.openRuleModal(mode, PolarityAllow)
			}
		case "x":
			if m.panel.tab != AccessProtections {
				return m.openRuleModal(mode, PolarityBlock)
			}
		case "d", "backspace", "delete":
			if m.panel.tab != AccessProtections {
				return m.removeSelectedRule(activeProfile), nil
			}
		}
	}

	switch m.panel.tab {
	case AccessFolders:
		if !m.panel.folderList.IsFiltering() && (km.String() == "k" || km.String() == "up") && m.panel.folderList.Cursor() == 0 {
			m.modeFocused = true
			return m, nil
		}
		var cmd tea.Cmd
		m.panel.folderList, _, cmd = m.panel.folderList.Update(km)
		return m, cmd
	case AccessEnv:
		if !m.panel.envList.IsFiltering() && (km.String() == "k" || km.String() == "up") && m.panel.envList.Cursor() == 0 {
			m.modeFocused = true
			return m, nil
		}
		var cmd tea.Cmd
		m.panel.envList, _, cmd = m.panel.envList.Update(km)
		return m, cmd
	case AccessProtections:
		if (km.String() == "k" || km.String() == "up") && m.panel.protSheet.Cursor() <= 1 {
			m.modeFocused = true
			return m, nil
		}
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.panel.protSheet, cmd = m.panel.protSheet.Update(km)
		if m.panel.protSheet.ErrMsg() != "" {
			m.errMsg = m.panel.protSheet.ErrMsg()
		} else if m.state.stageRevision() != prevRev {
			m.errMsg = ""
			m.SyncFromState(activeProfile)
		}
		return m, cmd
	case accessTabCount:
	}
	return m, nil
}

func (m accessModel) openRuleModal(mode string, polarity RulePolarity) (accessModel, tea.Cmd) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return m, nil
	}
	if mode == "Disabled" {
		m.errMsg = "Isolation is Disabled on this profile — switch Mode to Standard or Custom first"
		return m, nil
	}
	domain := ruleDomainFolder
	if m.panel.tab == AccessEnv {
		domain = ruleDomainEnv
	}
	m.errMsg = ""
	return m, func() tea.Msg {
		return openRuleModalMsg{
			target:   ruleTargetProfile,
			domain:   domain,
			polarity: polarity,
		}
	}
}

func (m accessModel) removeSelectedRule(activeProfile string) accessModel {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return m
	}
	var fl tui.FilterList
	switch m.panel.tab {
	case AccessFolders:
		fl = m.panel.folderList
	case AccessEnv:
		fl = m.panel.envList
	case AccessProtections, accessTabCount:
		return m
	}
	it, ok := fl.SelectedItem()
	if !ok {
		return m
	}
	meta, ok := it.Meta.(ruleListMeta)
	if !ok {
		return m
	}
	if err := m.mutateWithFork(activeProfile, func(sp *config.SandboxPolicy) error {
		return removeRuleFromPolicy(sp, meta)
	}); err != nil {
		m.errMsg = err.Error()
		return m
	}
	m.errMsg = ""
	m.infoMsg = fmt.Sprintf("Removed rule %q", meta.value)
	m.SyncFromState(activeProfile)
	return m
}

func (m accessModel) View(width, height int, activeProfile string) string {
	maxW := max(width, 16)
	cfg := m.state.draftConfig()
	var resolvedPol *config.SandboxPolicy
	var ctx config.Context
	var mode string
	if cfg != nil {
		if c, ok := cfg.Contexts[activeProfile]; ok {
			ctx = c
			mode, resolvedPol = resolvedProfilePolicy(cfg, c)
		}
	}

	var lines []string
	lines = append(lines, formatSectionHeader(m.theme, "Access & Isolation › "+activeProfile, maxW))
	lines = append(lines, m.theme.Muted.Render(tui.Truncate("Controls what folders, environment variables, and secrets the AI can reach. Always Blocked always wins.", maxW)))

	modeView := m.modeSel.View(maxW)
	if m.modeFocused {
		modeView = "▸ " + modeView
	} else {
		modeView = "  " + modeView
	}
	if zone.DefaultManager != nil {
		modeView = zone.Mark(m.zonePrefix+"mode", tui.Truncate(modeView, maxW))
	}
	lines = append(lines, modeView)

	cleanStrict := resolvedPol != nil && resolvedPol.CleanEnv != nil && *resolvedPol.CleanEnv
	envPostureLabel := "Environment: Normal vars passed (secrets hidden)"
	if cleanStrict {
		envPostureLabel = "Environment: Blocked by default (strict)"
	}
	envBtn := m.theme.KeyBadge.Render("[" + envPostureLabel + " (e)]")
	if zone.DefaultManager != nil {
		envBtn = zone.Mark(m.zonePrefix+"env-posture", envBtn)
	}
	postureLine := m.theme.StatusOK.Render("[Folders: blocked unless allowed]") + "  " + envBtn
	if m.theme.NoColor {
		postureLine = "[Folders: blocked unless allowed]  " + envBtn
	}
	lines = append(lines, tui.Truncate(postureLine, maxW))

	folderCnt, envCnt := m.panel.counts()
	pills := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		ZonePrefix:   m.zonePrefix,
		Names:        []string{fmt.Sprintf("Folders (%d)", folderCnt), fmt.Sprintf("Environment (%d)", envCnt), "Protections"},
		CompactNames: []string{"Folders", "Env", "Protections"},
		TightNames:   []string{"Dir", "Env", "Prot"},
		Active:       int(m.panel.tab),
		Hints:        []string{"([/])"},
	}, maxW)
	lines = append(lines, pills)

	if m.errMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW))
	} else if m.infoMsg != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW))
	}

	if m.panel.tab == AccessFolders && runtime.GOOS == "linux" && mode != "Disabled" {
		if overlaps := computeUnenforcedLandlockDenies(cfg, ctx, resolvedPol, m.state.homeDir, m.state.projectRoot); len(overlaps) > 0 {
			lines = append(lines, tui.Banner{
				Level:   tui.BannerWarn,
				Prefix:  "!",
				Message: fmt.Sprintf("Linux notice: blocked path(s) %s sit inside writable folder and are unenforced by Landlock", strings.Join(overlaps, ", ")),
			}.Render(m.theme, maxW))
		}
	}

	if m.panel.tab != AccessProtections && mode != "Disabled" {
		var allowLabel, blockLabel string
		if m.panel.tab == AccessFolders {
			allowLabel = "[+ Allow Folder (a)]"
			blockLabel = "[+ Block Folder (x)]"
		} else {
			allowLabel = "[+ Allow Variable (a)]"
			blockLabel = "[+ Block Variable (x)]"
			if !cleanStrict {
				lines = append(lines, tui.Banner{
					Level:   tui.BannerInfo,
					Prefix:  "i",
					Message: "Normal shell vars pass automatically while secrets are hidden. Allow passes a specific hidden key; Block hides extras.",
				}.Render(m.theme, maxW))
			}
		}
		b1 := m.theme.KeyBadge.Render(allowLabel)
		b2 := m.theme.StatusErr.Render(blockLabel)
		if zone.DefaultManager != nil {
			b1 = zone.Mark(m.zonePrefix+"allow-rule", b1)
			b2 = zone.Mark(m.zonePrefix+"block-rule", b2)
		}
		lines = append(lines, tui.Truncate(b1+"  "+b2, maxW))
	}

	bodyH := max(height-countRenderedLines(lines)-1, 3)
	switch m.panel.tab {
	case AccessFolders:
		fl := m.panel.folderList
		fl.SetSize(maxW, bodyH)
		lines = append(lines, fl.View())
		lines = append(lines, tui.RenderKeyHints(m.theme, "a:+allow folder  x:+block folder  d:remove  e:env default  m:mode  [/]:sub-tab  Esc:sidebar", maxW))
	case AccessEnv:
		el := m.panel.envList
		el.SetSize(maxW, bodyH)
		lines = append(lines, el.View())
		lines = append(lines, tui.RenderKeyHints(m.theme, "a:+allow var  x:+block var  d:remove  e:env default  m:mode  [/]:sub-tab  Esc:sidebar", maxW))
	case AccessProtections:
		lines = append(lines, clampBody(m.panel.protSheet.View(maxW, bodyH), maxW, bodyH))
		lines = append(lines, tui.RenderKeyHints(m.theme, "j/k:row  Space:toggle  ←/→:cycle  Enter:edit  m:mode  [/]:sub-tab  Esc:sidebar", maxW))
	case accessTabCount:
	}
	return strings.Join(lines, "\n")
}

// computeUnenforcedLandlockDenies mirrors Landlock's parent-writable overlap check
// cleanly on all platforms without build-tag constraints.
func computeUnenforcedLandlockDenies(cfg *config.Config, _ config.Context, pol *config.SandboxPolicy, homeDir, projectRoot string) []string {
	if pol == nil || pol.Disabled {
		return nil
	}
	merged := pol.Clone()
	if cfg != nil && len(cfg.NeverAllow) > 0 {
		merged.Denied = slices.Concat(merged.Denied, cfg.NeverAllow)
	}
	sp, _, err := sandbox.PolicyFromConfig(&merged, sandbox.Paths{
		HomeDir:     homeDir,
		ProjectRoot: nonEmpty(projectRoot, "."),
		RuntimeDir:  "/tmp/aide-preview",
		TempDir:     os.TempDir(),
	})
	if err != nil || sp == nil {
		return nil
	}
	gps := sandbox.DeriveGrantedPathSet(*sp)
	var conflicts []string
	check := func(denied []string) {
		for _, d := range denied {
			for _, w := range gps.Writable {
				wClean := strings.TrimSuffix(filepath.Clean(w), "/")
				dClean := filepath.Clean(d)
				if dClean == wClean || strings.HasPrefix(dClean, wClean+"/") {
					conflicts = append(conflicts, homepath.Tilde(dClean, homeDir))
					break
				}
			}
		}
	}
	check(gps.Denied)
	check(gps.WriteDenied)
	return conflicts
}

func resolveActiveGuards(pol *config.SandboxPolicy, homeDir, cwd string) map[string]bool {
	if pol != nil {
		paths := sandbox.Paths{
			HomeDir:     homeDir,
			ProjectRoot: cwd,
			RuntimeDir:  "/tmp/aide-preview",
			TempDir:     os.TempDir(),
		}
		if resolved, _, err := sandbox.PolicyFromConfig(pol, paths); err == nil && resolved != nil {
			out := make(map[string]bool, len(resolved.Guards))
			for _, g := range resolved.Guards {
				out[g] = true
			}
			return out
		}
	}
	defaults := guards.DefaultGuardNames()
	out := make(map[string]bool, len(defaults))
	for _, g := range defaults {
		out[g] = true
	}
	return out
}

func formatPortsCSV(ports []int) string {
	if len(ports) == 0 {
		return ""
	}
	parts := make([]string, len(ports))
	for i, p := range ports {
		parts[i] = strconv.Itoa(p)
	}
	return strings.Join(parts, ", ")
}

func parsePortsCSV(raw string) ([]int, error) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return nil, nil
	}
	var out []int
	seen := make(map[int]bool)
	for _, tok := range strings.Split(trimmed, ",") {
		t := strings.TrimSpace(tok)
		if t == "" {
			continue
		}
		p, err := strconv.Atoi(t)
		if err != nil || p < 1 || p > 65535 {
			return nil, fmt.Errorf("invalid port %q: must be 1..65535", t)
		}
		if !seen[p] {
			seen[p] = true
			out = append(out, p)
		}
	}
	slices.Sort(out)
	return out, nil
}
