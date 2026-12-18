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
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/session"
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
	case "nix":
		return "Nix daemon & environment"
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
		return "Block ~/.ssh private keys, config, and SSH agent unless unchecked"
	case "nix":
		return "Block nix-daemon socket, workspace ancestor traversal, and Nix config unless unchecked"
	default:
		return fallback
	}
}

// isOptInAllowGuard reports whether name is a built-in opt-in allow guard
// whose checkbox polarity under "Built-In Protections" is inverted ([x] =
// blocked/protected, [ ] = allowed). Custom opt-in guards are deny guards and
// keep normal polarity.
func isOptInAllowGuard(name string) bool {
	return name == "ssh" || name == "nix"
}

func optInAllowedBadge(name string) string {
	switch name {
	case "ssh":
		return "unprotected (SSH allowed)"
	case "nix":
		return "unprotected (Nix allowed)"
	default:
		return "unprotected (" + name + " allowed)"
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
	composer   inlineRuleComposer
	editOrig   *ruleListMeta
	hostKeys   map[string]bool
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
	fl.EmptyText = "(no extra folder rules; press a to allow, A for RW, or x to block)"

	el := tui.NewFilterList(theme, nil)
	el.HideDescription = true
	el.EmptyText = "(normal shell vars pass while secrets stay hidden; press a to allow or x to block key)"

	ps := tui.NewPropertySheet(theme)
	ps.Wrap = true
	ps.UseSubheadingBar = true

	return policyPanel{
		state:      state,
		theme:      theme,
		composer:   newInlineRuleComposer(theme),
		folderList: fl,
		envList:    el,
		protSheet:  ps,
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
	if p.composer.Active() {
		return true
	}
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
	if p.composer.Active() {
		if p.composer.HandleEsc() {
			if !p.composer.Active() {
				p.editOrig = nil
			}
			return true
		}
	}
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
	p.hostKeys = snapshotHostEnvKeySet(nil)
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
				Title: fsutil.Tilde(np, p.state.homeDir),
				Badge: "BLOCKED · All Profiles (locked)",
				Meta:  ruleListMeta{kind: ruleItemLockedFolder, value: np},
			})
		}
	}
	pathCache := make(map[string]cachedPathStatus)
	appendEditable := func(idPrefix string, kind ruleItemKind, baseBadge, rawPath string) {
		badge := baseBadge
		st, ok := pathCache[rawPath]
		if !ok {
			lbl, missing := pathExistenceBadge(rawPath, p.state.homeDir, p.state.cwd)
			st = cachedPathStatus{label: lbl, missing: missing}
			pathCache[rawPath] = st
		}
		if st.label != "" {
			badge += " · " + st.label
		}
		items = append(items, tui.ListItem{
			ID:    idPrefix + rawPath,
			Title: fsutil.Tilde(rawPath, p.state.homeDir),
			Badge: badge,
			Meta:  ruleListMeta{kind: kind, value: rawPath},
		})
	}
	if pol != nil {
		for _, rp := range pol.Readable {
			appendEditable("ro-leg:", ruleItemReadableLegacy, "READ-ONLY", rp)
		}
		for _, rp := range pol.ReadableExtra {
			appendEditable("ro:", ruleItemReadableExtra, "READ-ONLY", rp)
		}
		for _, wp := range pol.Writable {
			appendEditable("rw-leg:", ruleItemWritableLegacy, "READ & WRITE", wp)
		}
		for _, wp := range pol.WritableExtra {
			appendEditable("rw:", ruleItemWritableExtra, "READ & WRITE", wp)
		}
		for _, dp := range pol.Denied {
			appendEditable("deny-leg:", ruleItemDenied, "BLOCKED", dp)
		}
		for _, dp := range pol.DeniedExtra {
			appendEditable("deny:", ruleItemDeniedExtra, "BLOCKED", dp)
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
			if pres := envKeyPresenceBadge(ev, p.hostKeys); pres != "" {
				badge += " · " + pres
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
	mutate := func(desc string, fn func(*config.SandboxPolicy) error) error {
		if ro || onMutate == nil {
			return nil
		}
		return p.state.withUndo(desc, func() error {
			return onMutate(fn)
		})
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
	allowSub := pol == nil || pol.AllowSubprocess == nil || *pol.AllowSubprocess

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
				return mutate("Changed Network Access to "+val, func(sp *config.SandboxPolicy) error {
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
				return mutate("Updated Allowed Ports", func(sp *config.SandboxPolicy) error {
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
				return mutate("Toggled Allow Subprocesses", func(sp *config.SandboxPolicy) error {
					b := val
					sp.AllowSubprocess = &b
					return nil
				})
			},
		},
		{ID: "pr-hdr-prot", Kind: tui.RowSubheader, Label: "Built-In Protections"},
	}

	activeSet := resolveActiveGuards(pol, p.state.homeDir, p.state.cwd)
	defaultGuards := guards.ExpandGuardName("all-default")
	var lockedRows []tui.PropertyRow
	for _, g := range guards.AllGuards() {
		gName := g.Name()
		isAlways := g.Type() == "always"
		boolVal := activeSet[gName]
		badge := "protected"
		if !boolVal {
			badge = "off"
		}
		toggleFn := func(enable bool) error {
			return mutate("Toggled "+guardPlainLabel(gName), func(sp *config.SandboxPolicy) error {
				toggleGuardOnPolicy(sp, gName, enable, defaultGuards)
				return nil
			})
		}
		if isOptInAllowGuard(gName) {
			// Under Built-In Protections, [x] consistently means Protected / Blocked:
			// activeSet[gName] is a built-in opt-in allow guard, so protection is !activeSet[gName].
			isProtected := !activeSet[gName]
			boolVal = isProtected
			if isProtected {
				badge = "protected (blocked)"
			} else {
				badge = optInAllowedBadge(gName)
			}
			toggleFn = func(protect bool) error {
				return mutate("Toggled "+guardPlainLabel(gName), func(sp *config.SandboxPolicy) error {
					toggleGuardOnPolicy(sp, gName, !protect, defaultGuards)
					return nil
				})
			}
		}
		if isAlways {
			badge = "always protected (locked)"
		}
		row := tui.PropertyRow{
			ID:       "pr-guard-" + gName,
			Kind:     tui.RowToggle,
			Label:    guardPlainLabel(gName),
			BoolVal:  boolVal,
			Badge:    badge,
			Hint:     guardPlainDesc(gName, g.Description()),
			ReadOnly: ro || isAlways,
			OnToggle: toggleFn,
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

func (p *policyPanel) setHideCursor(hide bool) {
	hideLists := hide || p.composer.Active()
	p.folderList.HideCursor = hideLists
	p.envList.HideCursor = hideLists
	p.protSheet.HideCursor = hideLists
}

func permToPolarityAndWrite(perm folderRulePerm) (RulePolarity, bool) {
	switch perm {
	case permReadWrite:
		return PolarityAllow, true
	case permBlocked:
		return PolarityBlock, false
	case permReadOnly:
		return PolarityAllow, false
	default:
		return PolarityAllow, false
	}
}

func ruleMetaFolderPerm(kind ruleItemKind) folderRulePerm {
	switch kind {
	case ruleItemWritableExtra, ruleItemWritableLegacy:
		return permReadWrite
	case ruleItemDenied, ruleItemDeniedExtra:
		return permBlocked
	case ruleItemLockedFolder, ruleItemLockedEnv, ruleItemReadableExtra, ruleItemReadableLegacy, ruleItemEnvAllow, ruleItemEnvDeny:
		return permReadOnly
	default:
		return permReadOnly
	}
}

func (p *policyPanel) openAddComposer(pol RulePolarity, writable bool) {
	p.editOrig = nil
	if p.tab == AccessFolders {
		perm := permReadOnly
		if pol == PolarityBlock {
			perm = permBlocked
		} else if writable {
			perm = permReadWrite
		}
		p.openFolderComposer(perm, nil)
		return
	}
	p.openEnvComposer(pol, nil)
}

func (p *policyPanel) openFolderComposer(perm folderRulePerm, orig *ruleListMeta) {
	spec := ruleComposerSpec{
		ZonePrefix:         p.zonePrefix + "rc-",
		Domain:             ruleDomainFolder,
		AllowedFolderPerms: []folderRulePerm{permReadOnly, permReadWrite, permBlocked},
		InitialFolderPerm:  perm,
	}
	if orig != nil {
		cp := *orig
		p.editOrig = &cp
		spec.IsEdit = true
		spec.InitialValue = fsutil.Tilde(orig.value, p.state.homeDir)
	} else {
		p.editOrig = nil
	}
	p.composer.Open(p.state, spec)
}

func (p *policyPanel) openEnvComposer(pol RulePolarity, orig *ruleListMeta) {
	spec := ruleComposerSpec{
		ZonePrefix:           p.zonePrefix + "rc-",
		Domain:               ruleDomainEnv,
		AllowedEnvPolarities: []RulePolarity{PolarityAllow, PolarityBlock},
		InitialEnvPolarity:   pol,
	}
	if orig != nil {
		cp := *orig
		p.editOrig = &cp
		spec.IsEdit = true
		spec.InitialValue = orig.value
	} else {
		p.editOrig = nil
	}
	p.composer.Open(p.state, spec)
}

func (p policyPanel) selectedRuleMeta() (ruleListMeta, ruleDomain, bool, string) {
	var fl tui.FilterList
	domain := ruleDomainFolder
	switch p.tab {
	case AccessFolders:
		fl = p.folderList
	case AccessEnv:
		fl = p.envList
		domain = ruleDomainEnv
	case AccessProtections, accessTabCount:
		return ruleListMeta{}, domain, false, ""
	}
	it, ok := fl.SelectedItem()
	if !ok {
		return ruleListMeta{}, domain, false, ""
	}
	meta, ok := it.Meta.(ruleListMeta)
	if !ok {
		return ruleListMeta{}, domain, false, ""
	}
	if meta.kind == ruleItemLockedFolder || meta.kind == ruleItemLockedEnv {
		return ruleListMeta{}, domain, false, "blocked across all profiles — edit in All Profiles > Always Blocked"
	}
	return meta, domain, true, ""
}

func (p *policyPanel) openEditComposer() string {
	meta, domain, ok, errStr := p.selectedRuleMeta()
	if errStr != "" {
		return errStr
	}
	if !ok {
		return ""
	}
	if domain == ruleDomainFolder {
		p.openFolderComposer(ruleMetaFolderPerm(meta.kind), &meta)
		return ""
	}
	pol := PolarityAllow
	if meta.kind == ruleItemEnvDeny {
		pol = PolarityBlock
	}
	p.openEnvComposer(pol, &meta)
	return ""
}

func (p *policyPanel) applyComposerResult(
	res ruleComposerResult,
	scopeName string,
	mutate func(func(*config.SandboxPolicy) error) error,
) (infoMsg, warnMsg, errMsg string, pol RulePolarity, write bool) {
	val := strings.TrimSpace(res.Value)
	if val == "" {
		return "", "", "", PolarityAllow, false
	}
	var action string
	if res.IsEdit && p.editOrig != nil {
		action = fmt.Sprintf("Updated rule %s on %s", val, scopeName)
	} else {
		action = fmt.Sprintf("Added rule %s to %s", val, scopeName)
	}

	orig := p.editOrig
	if res.Closed {
		p.editOrig = nil
	}
	if res.Domain == ruleDomainFolder {
		pol, write = permToPolarityAndWrite(res.FolderPerm)
	} else {
		pol = res.EnvPolarity
	}
	if err := p.state.withUndo(action, func() error {
		return mutate(func(sp *config.SandboxPolicy) error {
			if orig != nil {
				return replaceRuleOnPolicy(sp, *orig, res.Domain, pol, write, val)
			}
			return applyRuleToPolicy(sp, res.Domain, pol, write, val)
		})
	}); err != nil {
		return "", "", err.Error(), pol, write
	}

	if res.Domain == ruleDomainFolder {
		permLbl := folderPermTitleLabel(res.FolderPerm)
		switch {
		case res.IsEdit:
			infoMsg = fmt.Sprintf("Updated folder -> %s (%s)", val, permLbl)
		case res.MissingOnDisk && res.FolderPerm != permBlocked:
			warnMsg = fmt.Sprintf("Added %s (%s · ! path not found on disk — press u to undo if mistyped)", val, permLbl)
		case res.MissingOnDisk:
			infoMsg = fmt.Sprintf("Added %s (%s · ! not found)", val, permLbl)
		default:
			infoMsg = fmt.Sprintf("Added %s (%s · ✓ exists)", val, permLbl)
		}
		return infoMsg, warnMsg, "", pol, write
	}

	if pol == PolarityBlock {
		if res.IsEdit {
			infoMsg = fmt.Sprintf("Updated blocked env var -> %s", val)
		} else {
			infoMsg = fmt.Sprintf("Blocked env var %s", val)
		}
		return infoMsg, "", "", pol, write
	}
	pres := envKeyPresenceBadge(val, p.hostKeys)
	if pres != "" {
		pres = " (" + pres + ")"
	}
	if res.IsEdit {
		infoMsg = fmt.Sprintf("Updated env var -> %s%s", val, pres)
	} else {
		infoMsg = fmt.Sprintf("Added env var %s%s", val, pres)
	}
	return infoMsg, "", "", pol, write
}

func (p *policyPanel) selectRuleByValue(domain ruleDomain, pol RulePolarity, write bool, val string) {
	if val == "" {
		return
	}
	if domain == ruleDomainEnv {
		if pol == PolarityBlock {
			_ = p.envList.SelectByID("envdeny:" + val)
		} else {
			_ = p.envList.SelectByID("envallow:" + val)
		}
		return
	}
	var ids []string
	switch {
	case pol == PolarityBlock:
		ids = []string{"deny:" + val, "deny-leg:" + val}
	case write:
		ids = []string{"rw:" + val, "rw-leg:" + val}
	default:
		ids = []string{"ro:" + val, "ro-leg:" + val}
	}
	for _, id := range ids {
		if p.folderList.SelectByID(id) {
			return
		}
	}
}

func (p *policyPanel) toggleSelectedFolder(mutate func(func(*config.SandboxPolicy) error) error) (newLabel, val string, nowWrite bool, errMsg string) {
	if p.state.isReadOnly() {
		return "", "", false, p.state.stage.ReadOnlyReason()
	}
	it, ok := p.folderList.SelectedItem()
	if !ok {
		return "", "", false, ""
	}
	meta, ok := it.Meta.(ruleListMeta)
	if !ok {
		return "", "", false, ""
	}
	switch meta.kind {
	case ruleItemLockedFolder, ruleItemLockedEnv:
		return "", "", false, "blocked across all profiles — edit in All Profiles > Always Blocked"
	case ruleItemDenied, ruleItemDeniedExtra:
		return "", "", false, "blocked folder rule cannot be toggled with Space (press e to edit or d to remove)"
	case ruleItemReadableExtra, ruleItemReadableLegacy:
		nowWrite = true
	case ruleItemWritableExtra, ruleItemWritableLegacy:
		nowWrite = false
	case ruleItemEnvAllow, ruleItemEnvDeny:
		return "", "", false, ""
	}
	if nowWrite {
		var neverAllow []string
		if cfg := p.state.draftConfig(); cfg != nil {
			neverAllow = cfg.NeverAllow
		}
		vars := session.PathVars{Home: p.state.homeDir, ConfigDir: p.state.configDir, ProjectRoot: p.state.projectRoot}
		if err := validateCustomCapabilityPath(meta.value, true, true, normalizeNeverAllowPaths(neverAllow), vars); err != nil {
			return "", "", false, err.Error()
		}
	}
	targetLbl := "READ-ONLY"
	if nowWrite {
		targetLbl = "READ & WRITE"
	}
	if err := p.state.withUndo(fmt.Sprintf("Changed %s to %s", meta.value, targetLbl), func() error {
		return mutate(func(sp *config.SandboxPolicy) error {
			var err error
			newLabel, err = toggleFolderRulePermission(sp, meta)
			return err
		})
	}); err != nil {
		return "", "", false, err.Error()
	}
	return newLabel, meta.value, nowWrite, ""
}

func (p *policyPanel) removeSelected(scopeName string, mutate func(func(*config.SandboxPolicy) error) error) (infoMsg, errMsg string) {
	if p.state.isReadOnly() {
		return "", p.state.stage.ReadOnlyReason()
	}
	meta, _, ok, errStr := p.selectedRuleMeta()
	if errStr != "" {
		return "", errStr
	}
	if !ok {
		return "", ""
	}
	if err := p.state.withUndo(fmt.Sprintf("Removed rule %s from %s", meta.value, scopeName), func() error {
		return mutate(func(sp *config.SandboxPolicy) error {
			return removeRuleFromPolicy(sp, meta)
		})
	}); err != nil {
		return "", err.Error()
	}
	return fmt.Sprintf("Removed rule %q", meta.value), ""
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

func toggleFolderRulePermission(pol *config.SandboxPolicy, meta ruleListMeta) (string, error) {
	if pol == nil {
		return "", fmt.Errorf("no folder rules to toggle")
	}
	switch meta.kind {
	case ruleItemLockedFolder:
		return "", fmt.Errorf("blocked across all profiles — edit in All Profiles > Always Blocked")
	case ruleItemDenied, ruleItemDeniedExtra:
		return "", fmt.Errorf("blocked folder rule cannot be toggled with Space (press e to edit or d to remove)")
	case ruleItemReadableExtra:
		pol.ReadableExtra = slices.DeleteFunc(slices.Clone(pol.ReadableExtra), func(s string) bool { return s == meta.value })
		if !slices.Contains(pol.WritableExtra, meta.value) {
			pol.WritableExtra = append(slices.Clone(pol.WritableExtra), meta.value)
		}
		return "READ & WRITE", nil
	case ruleItemReadableLegacy:
		pol.Readable = slices.DeleteFunc(slices.Clone(pol.Readable), func(s string) bool { return s == meta.value })
		if !slices.Contains(pol.Writable, meta.value) {
			pol.Writable = append(slices.Clone(pol.Writable), meta.value)
		}
		return "READ & WRITE", nil
	case ruleItemWritableExtra:
		pol.WritableExtra = slices.DeleteFunc(slices.Clone(pol.WritableExtra), func(s string) bool { return s == meta.value })
		if !slices.Contains(pol.ReadableExtra, meta.value) {
			pol.ReadableExtra = append(slices.Clone(pol.ReadableExtra), meta.value)
		}
		return "READ-ONLY", nil
	case ruleItemWritableLegacy:
		pol.Writable = slices.DeleteFunc(slices.Clone(pol.Writable), func(s string) bool { return s == meta.value })
		if !slices.Contains(pol.Readable, meta.value) {
			pol.Readable = append(slices.Clone(pol.Readable), meta.value)
		}
		return "READ-ONLY", nil
	case ruleItemLockedEnv, ruleItemEnvAllow, ruleItemEnvDeny:
		return "", nil
	}
	return "", nil
}

func deleteFromBucket(bucket *[]string, val string) {
	*bucket = slices.DeleteFunc(slices.Clone(*bucket), func(s string) bool { return s == val })
}

func applyRuleToPolicy(sp *config.SandboxPolicy, domain ruleDomain, polarity RulePolarity, write bool, val string) error {
	if domain == ruleDomainFolder {
		for _, bucket := range []*[]string{
			&sp.Readable, &sp.ReadableExtra,
			&sp.Writable, &sp.WritableExtra,
			&sp.Denied, &sp.DeniedExtra,
		} {
			deleteFromBucket(bucket, val)
		}
		switch {
		case polarity == PolarityAllow && write:
			sp.WritableExtra = append(slices.Clone(sp.WritableExtra), val)
		case polarity == PolarityAllow && !write:
			sp.ReadableExtra = append(slices.Clone(sp.ReadableExtra), val)
		default:
			sp.DeniedExtra = append(slices.Clone(sp.DeniedExtra), val)
		}
		return nil
	}
	deleteFromBucket(&sp.EnvAllow, val)
	deleteFromBucket(&sp.EnvDeny, val)
	if polarity == PolarityAllow {
		sp.EnvAllow = append(slices.Clone(sp.EnvAllow), val)
	} else {
		sp.EnvDeny = append(slices.Clone(sp.EnvDeny), val)
	}
	return nil
}

func replaceRuleOnPolicy(pol *config.SandboxPolicy, orig ruleListMeta, domain ruleDomain, polarity RulePolarity, write bool, newVal string) error {
	if err := removeRuleFromPolicy(pol, orig); err != nil {
		return err
	}
	return applyRuleToPolicy(pol, domain, polarity, write, newVal)
}

// accessModel drives the Access & Isolation route (`profile/access`).
type accessModel struct {
	state                  *dashboardState
	theme                  tui.Theme
	modeSel                tui.Selector
	modeFocused            bool
	hideAllCursors         bool
	lastProfile            string
	panel                  policyPanel
	scroll                 scrollState
	errMsg                 string
	warnMsg                string
	infoMsg                string
	cachedLandlockOverlaps []string
	zonePrefix             string
	width                  int
	height                 int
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
		m.panel.setHideCursor(m.modeFocused || m.hideAllCursors)
		return true
	}
	if m.modeFocused {
		m.modeFocused = false
		m.panel.setHideCursor(m.hideAllCursors)
		return true
	}
	return false
}

func snapToFirstEditableRule(fl *tui.FilterList) {
	for i, it := range fl.FilteredItems() {
		if meta, ok := it.Meta.(ruleListMeta); ok && meta.kind != ruleItemLockedFolder && meta.kind != ruleItemLockedEnv {
			fl.SetCursor(i)
			return
		}
	}
}

func (m *accessModel) SyncFromState(activeProfile string) {
	profileChanged := m.lastProfile == "" || activeProfile != m.lastProfile
	if m.lastProfile != "" && activeProfile != m.lastProfile {
		m.errMsg = ""
		m.warnMsg = ""
		m.infoMsg = ""
		m.modeFocused = false
		m.panel.composer.Close()
		m.panel.editOrig = nil
		m.panel.protSheet.ClearErr()
		m.scroll.reset()
	}
	m.lastProfile = activeProfile
	m.panel.setHideCursor(m.modeFocused || m.hideAllCursors)
	cfg := m.state.draftConfig()
	if cfg == nil || activeProfile == "" {
		m.cachedLandlockOverlaps = nil
		m.panel.sync(nil, nil, true, nil)
		return
	}
	ctx, ok := cfg.Contexts[activeProfile]
	if !ok {
		m.cachedLandlockOverlaps = nil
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
	if runtime.GOOS == "linux" && modeLabel != "Disabled" {
		m.cachedLandlockOverlaps = computeUnenforcedLandlockDenies(cfg, ctx, resolvedPol, m.state.homeDir, m.state.projectRoot)
	} else {
		m.cachedLandlockOverlaps = nil
	}

	ro := m.state.isReadOnly() || modeLabel == "Disabled"
	onMutate := func(fn func(*config.SandboxPolicy) error) error {
		return m.mutateWithFork(activeProfile, fn)
	}
	m.panel.sync(cfg, resolvedPol, ro, onMutate)
	if profileChanged && !m.panel.composer.Active() {
		snapToFirstEditableRule(&m.panel.folderList)
		snapToFirstEditableRule(&m.panel.envList)
	}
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
	if err := m.state.withUndo(fmt.Sprintf("Changed %s isolation mode to %s", activeProfile, val), func() error {
		return m.state.mutateProfile(activeProfile, func(c *config.Context) error {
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
		})
	}); err != nil {
		m.errMsg = err.Error()
		return
	}
	m.errMsg, m.warnMsg = "", ""
	m.infoMsg = fmt.Sprintf("Set %s isolation mode -> %s", activeProfile, val)
	m.SyncFromState(activeProfile)
}

func (m *accessModel) toggleCleanEnvPosture(activeProfile string) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return
	}
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	if err := m.state.withUndo("Toggled clean environment posture on "+activeProfile, func() error {
		return m.mutateWithFork(activeProfile, func(sp *config.SandboxPolicy) error {
			strict := sp.CleanEnv != nil && *sp.CleanEnv
			if strict {
				// Clear pointer so YAML stays clean via omitempty.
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
	m.errMsg = ""
	m.SyncFromState(activeProfile)
}

func (m accessModel) currentMode(activeProfile string) string {
	cfg := m.state.draftConfig()
	if cfg != nil {
		if ctx, ok := cfg.Contexts[activeProfile]; ok {
			mode, _ := resolvedProfilePolicy(cfg, ctx)
			return mode
		}
	}
	return ""
}

func (m accessModel) Update(msg tea.Msg, activeProfile string) (accessModel, tea.Cmd) {
	if m.panel.composer.Active() {
		var res ruleComposerResult
		var cmd tea.Cmd
		m.panel.composer, res, cmd = m.panel.composer.Update(msg, m.state)
		if res.Submitted {
			m.applyComposerResult(activeProfile, res)
		} else if res.Closed {
			m.panel.editOrig = nil
		}
		m.panel.setHideCursor(m.modeFocused || m.hideAllCursors)
		return m, cmd
	}

	if m.panel.tab == AccessProtections && m.panel.protSheet.IsEditing() {
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.panel.protSheet, cmd = m.panel.protSheet.Update(msg)
		if m.panel.protSheet.ErrMsg() == "" && m.state.stageRevision() != prevRev {
			m.errMsg, m.warnMsg = "", ""
			m.SyncFromState(activeProfile)
		}
		return m, cmd
	}

	mode := m.currentMode(activeProfile)

	if mm, ok := msg.(tea.MouseMsg); ok {
		if mw, isWheel := mm.(tea.MouseWheelMsg); isWheel && !m.panel.IsCapturingInput() && m.panel.tab != AccessProtections {
			_, bodyBlocks, visH := m.listLayoutParts(activeProfile, m.width, m.height)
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
		if !m.panel.IsCapturingInput() {
			if idx, clicked := tui.ClickedSectionPill(m.zonePrefix, int(accessTabCount), mm); clicked {
				m.panel.tab = AccessTab(idx)
				m.scroll.reset()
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
					return m.openAddComposer(mode, PolarityAllow, false)
				}
				if zone.Get(m.zonePrefix + "block-rule").InBounds(mm) {
					return m.openAddComposer(mode, PolarityBlock, false)
				}
				if zone.Get(m.zonePrefix + "undo").InBounds(mm) {
					m.performUndo(activeProfile)
					return m, nil
				}
				switch m.panel.tab {
				case AccessFolders:
					if idx, hit := clickedListBlockIndex(m.zonePrefix, len(m.panel.folderList.FilteredItems()), mm); hit {
						m.panel.folderList.SetCursor(idx)
						m.syncAccessListScroll(activeProfile)
						return m, nil
					}
				case AccessEnv:
					if idx, hit := clickedListBlockIndex(m.zonePrefix, len(m.panel.envList.FilteredItems()), mm); hit {
						m.panel.envList.SetCursor(idx)
						m.syncAccessListScroll(activeProfile)
						return m, nil
					}
				case AccessProtections, accessTabCount:
				}
			}
		}
		switch m.panel.tab {
		case AccessFolders:
			var cmd tea.Cmd
			m.panel.folderList, _, cmd = m.panel.folderList.Update(mm)
			m.syncAccessListScroll(activeProfile)
			return m, cmd
		case AccessEnv:
			var cmd tea.Cmd
			m.panel.envList, _, cmd = m.panel.envList.Update(mm)
			m.syncAccessListScroll(activeProfile)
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
				m.syncAccessListScroll(activeProfile)
				return m, cmd
			}
		case AccessEnv:
			if m.panel.envList.IsFiltering() {
				var cmd tea.Cmd
				m.panel.envList, _, cmd = m.panel.envList.Update(msg)
				m.syncAccessListScroll(activeProfile)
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
			m.panel.setHideCursor(m.hideAllCursors)
			return m, nil
		case "[":
			m.panel.tab = (m.panel.tab - 1 + accessTabCount) % accessTabCount
			m.scroll.reset()
			return m, nil
		case "]":
			m.panel.tab = (m.panel.tab + 1) % accessTabCount
			m.scroll.reset()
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
			m.scroll.reset()
			return m, nil
		case "]":
			m.panel.tab = (m.panel.tab + 1) % accessTabCount
			m.scroll.reset()
			return m, nil
		case "m":
			m.modeFocused = true
			m.panel.setHideCursor(true)
			return m, nil
		case "C":
			if mode != "Disabled" {
				m.toggleCleanEnvPosture(activeProfile)
			}
			return m, nil
		case "u":
			m.performUndo(activeProfile)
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
		case " ", "space":
			if m.panel.tab == AccessFolders {
				return m.toggleSelectedFolderPerm(activeProfile), nil
			}
		case "e", "enter":
			if m.panel.tab != AccessProtections {
				return m.openEditComposer(mode)
			}
		case "a":
			if m.panel.tab != AccessProtections {
				return m.openAddComposer(mode, PolarityAllow, false)
			}
		case "A":
			if m.panel.tab == AccessFolders {
				return m.openAddComposer(mode, PolarityAllow, true)
			}
		case "x":
			if m.panel.tab != AccessProtections {
				return m.openAddComposer(mode, PolarityBlock, false)
			}
		case "d", "backspace", "delete":
			if m.panel.tab != AccessProtections {
				return m.removeSelectedRule(activeProfile), nil
			}
		case "pgup", "ctrl+u":
			if m.panel.tab != AccessProtections {
				_, bodyBlocks, visH := m.listLayoutParts(activeProfile, m.width, m.height)
				total, _, _, _ := measureBlocks(bodyBlocks)
				m.scroll.scrollBy(-max(visH/2, 2), total, visH)
				return m, nil
			}
		case "pgdown", "ctrl+d":
			if m.panel.tab != AccessProtections {
				_, bodyBlocks, visH := m.listLayoutParts(activeProfile, m.width, m.height)
				total, _, _, _ := measureBlocks(bodyBlocks)
				m.scroll.scrollBy(max(visH/2, 2), total, visH)
				return m, nil
			}
		}
	}

	switch m.panel.tab {
	case AccessFolders:
		if !m.panel.folderList.IsFiltering() && (km.String() == "k" || km.String() == "up") && m.panel.folderList.Cursor() == 0 {
			m.modeFocused = true
			m.panel.setHideCursor(true)
			return m, nil
		}
		var cmd tea.Cmd
		m.panel.folderList, _, cmd = m.panel.folderList.Update(km)
		m.syncAccessListScroll(activeProfile)
		return m, cmd
	case AccessEnv:
		if !m.panel.envList.IsFiltering() && (km.String() == "k" || km.String() == "up") && m.panel.envList.Cursor() == 0 {
			m.modeFocused = true
			m.panel.setHideCursor(true)
			return m, nil
		}
		var cmd tea.Cmd
		m.panel.envList, _, cmd = m.panel.envList.Update(km)
		m.syncAccessListScroll(activeProfile)
		return m, cmd
	case AccessProtections:
		if (km.String() == "k" || km.String() == "up") && m.panel.protSheet.Cursor() <= 1 {
			m.modeFocused = true
			m.panel.setHideCursor(true)
			return m, nil
		}
		prevRev := m.state.stageRevision()
		var cmd tea.Cmd
		m.panel.protSheet, cmd = m.panel.protSheet.Update(km)
		if m.panel.protSheet.ErrMsg() == "" && m.state.stageRevision() != prevRev {
			m.errMsg, m.warnMsg = "", ""
			m.SyncFromState(activeProfile)
		}
		return m, cmd
	case accessTabCount:
	}
	return m, nil
}

func (m accessModel) openAddComposerForActive(activeProfile string, polarity RulePolarity) (accessModel, tea.Cmd) {
	return m.openAddComposer(m.currentMode(activeProfile), polarity, false)
}

func (m accessModel) openAddComposer(mode string, polarity RulePolarity, writable bool) (accessModel, tea.Cmd) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return m, nil
	}
	if mode == "Disabled" {
		m.errMsg = "Isolation is Disabled on this profile — switch Mode to Standard or Custom first"
		return m, nil
	}
	if m.panel.tab == AccessProtections {
		m.panel.tab = AccessFolders
	}
	m.modeFocused = false
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	m.panel.openAddComposer(polarity, writable)
	m.panel.setHideCursor(m.hideAllCursors)
	return m, nil
}

func (m accessModel) openEditComposer(mode string) (accessModel, tea.Cmd) {
	if m.state.isReadOnly() {
		m.errMsg = m.state.stage.ReadOnlyReason()
		return m, nil
	}
	if mode == "Disabled" {
		m.errMsg = "Isolation is Disabled on this profile — switch Mode to Standard or Custom first"
		return m, nil
	}
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	if errStr := m.panel.openEditComposer(); errStr != "" {
		m.errMsg = errStr
		return m, nil
	}
	m.panel.setHideCursor(m.modeFocused || m.hideAllCursors)
	return m, nil
}

func (m *accessModel) applyComposerResult(activeProfile string, res ruleComposerResult) {
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	info, warn, errStr, pol, write := m.panel.applyComposerResult(res, activeProfile, func(fn func(*config.SandboxPolicy) error) error {
		return m.mutateWithFork(activeProfile, fn)
	})
	if errStr != "" {
		m.errMsg = errStr
		return
	}
	forkMsg := m.infoMsg
	switch {
	case forkMsg != "" && warn != "":
		m.warnMsg = forkMsg + " · " + warn
		m.infoMsg = ""
	case forkMsg != "" && info != "":
		m.infoMsg = forkMsg + " · " + info
	case warn != "":
		m.warnMsg = warn
	default:
		m.infoMsg = info
	}
	m.SyncFromState(activeProfile)
	m.panel.selectRuleByValue(res.Domain, pol, write, strings.TrimSpace(res.Value))
	m.syncAccessListScroll(activeProfile)
}

func (m accessModel) toggleSelectedFolderPerm(activeProfile string) accessModel {
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	newLabel, val, nowWrite, errStr := m.panel.toggleSelectedFolder(func(fn func(*config.SandboxPolicy) error) error {
		return m.mutateWithFork(activeProfile, fn)
	})
	if errStr != "" {
		m.errMsg = errStr
		return m
	}
	if newLabel != "" {
		forkMsg := m.infoMsg
		upd := fmt.Sprintf("Updated %q -> %s", fsutil.Tilde(val, m.state.homeDir), newLabel)
		if forkMsg != "" {
			m.infoMsg = forkMsg + " · " + upd
		} else {
			m.infoMsg = upd
		}
		m.SyncFromState(activeProfile)
		m.panel.selectRuleByValue(ruleDomainFolder, PolarityAllow, nowWrite, val)
		m.syncAccessListScroll(activeProfile)
	}
	return m
}

func (m accessModel) removeSelectedRule(activeProfile string) accessModel {
	m.errMsg, m.warnMsg, m.infoMsg = "", "", ""
	info, errStr := m.panel.removeSelected(activeProfile, func(fn func(*config.SandboxPolicy) error) error {
		return m.mutateWithFork(activeProfile, fn)
	})
	if errStr != "" {
		m.errMsg = errStr
		return m
	}
	if info != "" {
		forkMsg := m.infoMsg
		if forkMsg != "" {
			m.infoMsg = forkMsg + " · " + info
		} else {
			m.infoMsg = info + " (press u to undo)"
		}
		m.SyncFromState(activeProfile)
		m.syncAccessListScroll(activeProfile)
	}
	return m
}

func (m *accessModel) performUndo(activeProfile string) {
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
	m.SyncFromState(activeProfile)
	m.syncAccessListScroll(activeProfile)
}

const (
	accessFoldersHints     = "a:+allow  A:+write  x:+block  e:edit  Space:RO/RW  ?:ask agent  d:remove  u:undo  C:clean-env  m:mode  [/]:sub-tab  Esc:sidebar"
	accessEnvHints         = "a:+allow  x:+block  e:edit  ?:ask agent  d:remove  u:undo  C:clean-env  m:mode  [/]:sub-tab  Esc:sidebar"
	accessProtectionsHints = "Space:toggle  ←/→:cycle  e/Enter:edit  ?:ask agent  u:undo  m:mode  [/]:sub-tab  Esc:sidebar"
)

func (m *accessModel) syncAccessListScroll(activeProfile string) {
	_, bodyBlocks, visH := m.listLayoutParts(activeProfile, m.width, m.height)
	m.scroll.syncCursor(bodyBlocks, visH)
}

func (m accessModel) renderSelectorBlock(maxW int) bodyBlock {
	opt := m.modeSel.Selected()
	val := opt.Label
	if val == "" {
		val = opt.Value
	}
	prefix := "  "
	if m.modeFocused && !m.hideAllCursors {
		prefix = tui.CursorGlyph
	}
	mainPlain := prefix + "Isolation Mode: < " + val + " >"
	var mainStyled string
	if m.theme.NoColor {
		mainStyled = m.theme.Text.Render(mainPlain)
	} else {
		p := prefix
		if m.modeFocused && !m.hideAllCursors {
			p = m.theme.Cursor.Render(prefix)
		}
		mainStyled = p + m.theme.Title.Render("Isolation Mode: ") + m.theme.KeyBadge.Render("< "+val+" >")
	}
	hintText := ""
	if opt.Hint != "" {
		hintText = " (" + opt.Hint + ")"
	}
	var lines []string
	if lipgloss.Width(mainPlain)+lipgloss.Width(hintText) <= maxW {
		if hintText != "" {
			lines = append(lines, mainStyled+m.theme.Muted.Render(hintText))
		} else {
			lines = append(lines, mainStyled)
		}
	} else {
		if lipgloss.Width(mainPlain) <= maxW {
			lines = append(lines, mainStyled)
		} else {
			for _, wl := range wrapPathOrText(mainPlain, maxW, max(maxW-2, 4)) {
				lines = append(lines, m.theme.Title.Render(wl))
			}
		}
		if opt.Hint != "" {
			for _, hl := range wrapPathOrText("("+opt.Hint+")", max(maxW-4, 4), max(maxW-4, 4)) {
				lines = append(lines, "    "+m.theme.Muted.Render(hl))
			}
		}
	}
	return bodyBlock{lines: lines, zoneID: m.zonePrefix + "mode"}
}

func renderStatusBannerBlocks(theme tui.Theme, errMsg, warnMsg, infoMsg string, maxW int) []bodyBlock {
	var msg string
	var lvl tui.BannerLevel
	var pfx string
	switch {
	case errMsg != "":
		msg, lvl, pfx = errMsg, tui.BannerError, "!"
	case warnMsg != "":
		msg, lvl, pfx = warnMsg, tui.BannerWarn, "!"
	case infoMsg != "":
		msg, lvl, pfx = infoMsg, tui.BannerInfo, "i"
	default:
		return nil
	}
	b := tui.Banner{Level: lvl, Prefix: pfx, Message: msg}.Render(theme, maxW)
	if b == "" {
		return nil
	}
	return []bodyBlock{{lines: strings.Split(b, "\n")}}
}

func renderUndoButton(theme tui.Theme, zonePrefix, undoDesc string) string {
	if undoDesc == "" {
		return ""
	}
	undoLbl := "[Undo (u)]"
	ub := theme.StatusInfo.Render(undoLbl)
	if theme.NoColor {
		ub = undoLbl
	}
	if zone.DefaultManager != nil {
		ub = zone.Mark(zonePrefix+"undo", ub)
	}
	return ub
}

func (m accessModel) topHeaderBlocks(activeProfile string, maxW, maxH int) (top []bodyBlock, mode string, resolvedPol *config.SandboxPolicy, ctx config.Context, cleanStrict bool) {
	cfg := m.state.draftConfig()
	if cfg != nil {
		if c, ok := cfg.Contexts[activeProfile]; ok {
			ctx = c
			mode, resolvedPol = resolvedProfilePolicy(cfg, c)
		}
	}

	top = append(top, bodyBlock{lines: renderHeadingBar(m.theme, "Access & Isolation › "+activeProfile, maxW)})
	for _, sl := range wrapPathOrText("Controls folders, environment keys, and built-in protections. Always Blocked always wins.", maxW, maxW) {
		top = append(top, bodyBlock{lines: []string{m.theme.Muted.Render(sl)}})
	}

	selBlock := m.renderSelectorBlock(maxW)
	cleanStrict = resolvedPol != nil && resolvedPol.CleanEnv != nil && *resolvedPol.CleanEnv
	if mode == "Disabled" {
		top = append(top, selBlock)
		b := tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: "Isolation is Disabled — all host folders and env vars are accessible",
		}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	} else {
		top = append(top, selBlock)
		envPostureLabel := "Environment: Normal vars passed (secrets hidden)"
		if cleanStrict {
			envPostureLabel = "Environment: Blocked by default (strict)"
		}
		envBtnText := "[" + envPostureLabel + " (C)]"
		var envBtn string
		if m.theme.NoColor {
			envBtn = envBtnText
		} else {
			envBtn = m.theme.KeyBadge.Render(envBtnText)
		}
		if zone.DefaultManager != nil {
			envBtn = zone.Mark(m.zonePrefix+"env-posture", envBtn)
		}
		folderPillText := "Folders: blocked unless allowed"
		folderPill := m.theme.StatusOK.Render(folderPillText)
		if m.theme.NoColor {
			folderPill = folderPillText
		}
		for _, pl := range wrapButtons([]string{folderPill, envBtn}, "  ", maxW) {
			top = append(top, bodyBlock{lines: []string{pl}})
		}
	}

	folderCnt, envCnt := m.panel.counts()
	pills := tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		ZonePrefix:   m.zonePrefix,
		Names:        []string{fmt.Sprintf("Folders (%d)", folderCnt), fmt.Sprintf("Environment (%d)", envCnt), "Protections"},
		CompactNames: []string{"Folders", "Env", "Protections"},
		TightNames:   []string{"Dir", "Env", "Prot"},
		Active:       int(m.panel.tab),
		Hints:        []string{"([/])"},
	}, maxW)

	var btns []string
	if m.panel.tab != AccessProtections && mode != "Disabled" {
		var allowLabel, blockLabel string
		if m.panel.tab == AccessFolders {
			allowLabel = "[+ Allow Folder (a)]"
			blockLabel = "[+ Block Folder (x)]"
		} else {
			allowLabel = "[+ Allow Variable (a)]"
			blockLabel = "[+ Block Variable (x)]"
		}
		b1 := m.theme.KeyBadge.Render(allowLabel)
		b2 := m.theme.StatusErr.Render(blockLabel)
		if m.theme.NoColor {
			b1 = allowLabel
			b2 = blockLabel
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
		btnGroup := strings.Join(btns, "  ")
		if lipgloss.Width(pills)+2+lipgloss.Width(btnGroup) <= maxW {
			top = append(top, bodyBlock{lines: []string{joinLR(pills, btnGroup, maxW)}})
		} else {
			top = append(top, bodyBlock{lines: []string{pills}})
			for _, bl := range wrapButtons(btns, "  ", maxW) {
				top = append(top, bodyBlock{lines: []string{bl}})
			}
		}
	} else {
		top = append(top, bodyBlock{lines: []string{pills}})
	}

	top = append(top, renderStatusBannerBlocks(m.theme, m.errMsg, m.warnMsg, m.infoMsg, maxW)...)

	if m.panel.tab == AccessFolders && mode != "Disabled" && len(m.cachedLandlockOverlaps) > 0 && (!m.panel.composer.Active() || maxH >= 28) {
		overlaps := m.cachedLandlockOverlaps
		summary := strings.Join(overlaps, ", ")
		if maxH < 26 && len(overlaps) > 2 {
			summary = fmt.Sprintf("%s, %s (+%d more)", overlaps[0], overlaps[1], len(overlaps)-2)
		}
		b := tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: fmt.Sprintf("Linux notice: blocked path(s) %s sit inside writable folder and are unenforced by Landlock", summary),
		}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	}
	if maxH >= 26 {
		top = append(top, bodyBlock{lines: []string{""}})
	}
	return top, mode, resolvedPol, ctx, cleanStrict
}

func (m accessModel) listLayoutParts(activeProfile string, width, height int) (top []bodyBlock, body []bodyBlock, visH int) {
	maxW := max(width, 16)
	maxH := max(height, 4)
	m.panel.setHideCursor(m.modeFocused || m.hideAllCursors)
	top, _, _, _, _ = m.topHeaderBlocks(activeProfile, maxW, maxH)

	appendComposer := func(hints string) int {
		footerH := len(renderKeyHintsWrapped(m.theme, hints, maxW))
		topH := 0
		for _, tb := range top {
			topH += len(tb.lines)
		}
		if m.panel.composer.Active() {
			maxSuggest := composerMaxSuggestRows(m.panel.composer, m.theme, maxW, maxH, topH, footerH, 4)
			compBlocks := m.panel.composer.RenderBlocks(m.theme, maxW, maxSuggest)
			top = append(top, compBlocks...)
			for _, cb := range compBlocks {
				topH += len(cb.lines)
			}
		}
		return max(maxH-topH-footerH, 3)
	}

	switch m.panel.tab {
	case AccessFolders:
		visH = appendComposer(accessFoldersHints)
		body = append(body, bodyBlock{lines: renderSubheadingBar(m.theme, "Folder Rules", maxW)})
		body = append(body, renderWrappedListBlocks(m.panel.folderList, m.theme, m.zonePrefix, maxW, false)...)
	case AccessEnv:
		visH = appendComposer(accessEnvHints)
		body = append(body, bodyBlock{lines: renderSubheadingBar(m.theme, "Environment Variable Rules", maxW)})
		body = append(body, renderWrappedListBlocks(m.panel.envList, m.theme, m.zonePrefix, maxW, false)...)
	case AccessProtections, accessTabCount:
		visH = max(maxH-8, 3)
	}
	return top, body, visH
}

func (m accessModel) View(width, height int, activeProfile string) string {
	maxW := max(width, 16)
	maxH := max(height, 4)
	m.panel.setHideCursor(m.modeFocused || m.hideAllCursors)

	if m.panel.tab == AccessProtections {
		top, _, _, _, _ := m.topHeaderBlocks(activeProfile, maxW, maxH)
		footerLines := renderKeyHintsWrapped(m.theme, accessProtectionsHints, maxW)
		var out []string
		for _, tb := range top {
			out = append(out, markVisibleBlock(tb.zoneID, tb.lines)...)
		}
		bodyH := max(maxH-len(out)-len(footerLines), 3)
		sheetOut := m.panel.protSheet.View(maxW, bodyH)
		if sheetOut != "" {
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

	top, body, _ := m.listLayoutParts(activeProfile, maxW, maxH)
	hints := accessFoldersHints
	if m.panel.tab == AccessEnv {
		hints = accessEnvHints
	}
	return renderScrollableFrame(top, body, hints, m.scroll, maxW, maxH, m.theme)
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
					conflicts = append(conflicts, fsutil.Tilde(dClean, homeDir))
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
