package dashboard

import (
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"strconv"
	"strings"

	"charm.land/bubbles/v2/textinput"
	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/envscrub"
	"github.com/jskswamy/aide/internal/gatewaypreset"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/session"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/pkg/seatbelt"
	zone "github.com/lrstanley/bubblezone/v2"
)

type spaModalKind int

const (
	modalFirstRunSetup spaModalKind = iota
	modalProfileSwitcher
	modalNewProfile
	modalDeleteConfirm
	modalDeleteDefaultPicker
	modalDeleteToolConfirm
	modalCommandPalette
	modalRuleInput
	modalMatchInput
	modalNewTool
	modalAddProvider
	modalTokenInput
	modalNewPreset
)

type newToolForm struct {
	origName   string
	isEditing  bool
	isBuiltin  bool
	origDef    config.CapabilityDef
	nameInput  textinput.Model
	descInput  textinput.Model
	readInput  textinput.Model
	writeInput textinput.Model
	envInput   textinput.Model
	denyInput  textinput.Model
	portsInput textinput.Model
	enableNow  bool
	focusIdx   int // 0:name 1:desc 2:read 3:write 4:env 5:deny 6:ports/enableNow
	errMsg     string
}

func newToolFormModal(theme tui.Theme) newToolForm {
	mk := func(ph string) textinput.Model {
		ti := textinput.New()
		ti.Prompt = ""
		ti.Placeholder = ph
		theme.ApplyTextInputStyles(&ti)
		return ti
	}
	f := newToolForm{
		nameInput:  mk("e.g. internal-cli"),
		descInput:  mk("e.g. Company CLI & TLS certs"),
		readInput:  mk("comma-separated, e.g. ~/.internal-cli"),
		writeInput: mk("comma-separated, e.g. ~/.cache/internal-cli"),
		envInput:   mk("comma-separated, e.g. INTERNAL_API_URL, CORP_*"),
		denyInput:  mk("comma-separated, e.g. ~/.internal-cli/private"),
		portsInput: mk("comma-separated, e.g. 22, 2222"),
		enableNow:  true,
	}
	f.nameInput.Focus()
	return f
}

func (f newToolForm) hasPortsRow() bool {
	return (f.isBuiltin && f.origName == "ssh") || len(f.origDef.Ports) > 0
}

func (f newToolForm) hasEnableNowRow() bool {
	return !f.isBuiltin && !f.isEditing && !f.hasPortsRow()
}

func (f newToolForm) minFocusIdx() int {
	if f.isBuiltin {
		return 1
	}
	return 0
}

func (f newToolForm) maxFocusIdx() int {
	if f.hasPortsRow() || f.hasEnableNowRow() {
		return 6
	}
	return 5
}

func (f newToolForm) allGrantFieldsEmpty() bool {
	return strings.TrimSpace(f.descInput.Value()) == "" &&
		strings.TrimSpace(f.readInput.Value()) == "" &&
		strings.TrimSpace(f.writeInput.Value()) == "" &&
		strings.TrimSpace(f.envInput.Value()) == "" &&
		strings.TrimSpace(f.denyInput.Value()) == "" &&
		strings.TrimSpace(f.portsInput.Value()) == ""
}

func (f *newToolForm) setWidth(w int) {
	iw := max(w-18, 16)
	tui.FitTextInputWidth(&f.nameInput, iw)
	tui.FitTextInputWidth(&f.descInput, iw)
	tui.FitTextInputWidth(&f.readInput, iw)
	tui.FitTextInputWidth(&f.writeInput, iw)
	tui.FitTextInputWidth(&f.envInput, iw)
	tui.FitTextInputWidth(&f.denyInput, iw)
	tui.FitTextInputWidth(&f.portsInput, iw)
}

func (f *newToolForm) setFocus(idx int) tea.Cmd {
	lo := f.minFocusIdx()
	hi := f.maxFocusIdx()
	span := hi - lo + 1
	f.focusIdx = lo + (((idx - lo) % span) + span) % span
	f.nameInput.Blur()
	f.descInput.Blur()
	f.readInput.Blur()
	f.writeInput.Blur()
	f.envInput.Blur()
	f.denyInput.Blur()
	f.portsInput.Blur()
	switch f.focusIdx {
	case 0:
		return f.nameInput.Focus()
	case 1:
		return f.descInput.Focus()
	case 2:
		return f.readInput.Focus()
	case 3:
		return f.writeInput.Focus()
	case 4:
		return f.envInput.Focus()
	case 5:
		return f.denyInput.Focus()
	case 6:
		if f.hasPortsRow() {
			return f.portsInput.Focus()
		}
		return nil
	default:
		return nil
	}
}

func (m *Model) pushModal(k spaModalKind) {
	m.modalStack = append(m.modalStack, k)
}

func (m *Model) popModal() {
	if len(m.modalStack) > 0 {
		m.modalStack = m.modalStack[:len(m.modalStack)-1]
	}
}

func (m Model) topModal() (spaModalKind, bool) {
	if len(m.modalStack) == 0 {
		return 0, false
	}
	return m.modalStack[len(m.modalStack)-1], true
}

func (m *Model) openProfileSwitcher() {
	if m.saving {
		return
	}
	m.profFilter.SetValue("")
	m.profFilter.Blur()
	m.profFiltering = false
	m.profCursor = 0
	m.modalErr = ""
	names := m.filteredProfiles()
	for i, n := range names {
		if n == m.activeProfile {
			m.profCursor = i
			break
		}
	}
	m.pushModal(modalProfileSwitcher)
}

func (m *Model) openCommandPalette() {
	if m.saving {
		return
	}
	m.cmdFilter.SetValue("")
	m.cmdCursor = 0
	m.modalErr = ""
	m.pushModal(modalCommandPalette)
	m.cmdFilter.Focus()
}

func (m *Model) openNewProfileModal() {
	if m.state.isReadOnly() {
		m.setToastErr(m.state.stage.ReadOnlyReason())
		return
	}
	m.kvInput = tui.NewKeyValueInput(m.theme)
	m.kvInput.HideHints = true
	m.kvInput.SetWidth(min(max(m.width-8, 24), 66))
	m.kvInput.Validate = func(k, _ string) error {
		name := strings.TrimSpace(k)
		if !config.IsGatewayName(name) {
			return fmt.Errorf("profile name must start with letter/digit and use [a-zA-Z0-9_-]")
		}
		if cfg := m.state.draftConfig(); cfg != nil {
			if _, exists := cfg.Contexts[name]; exists {
				return fmt.Errorf("profile %q already exists", name)
			}
		}
		return nil
	}
	m.newProfileAgentIdx = 0
	m.modalErr = ""
	m.pushModal(modalNewProfile)
	_ = m.kvInput.FocusPair("Profile: ", "work-corp", "Agent:   ", "claude")
	opts := knownHarnessOptions(m.state.draftConfig(), "claude")
	initialAgent := "claude"
	if idx := slices.Index(opts, "claude"); idx >= 0 {
		m.newProfileAgentIdx = idx
		initialAgent = opts[idx]
	} else if len(opts) > 0 {
		initialAgent = opts[0]
	}
	m.kvInput.SetValues("", initialAgent)
}

func (m *Model) beginDeleteProfileModal(target string) {
	if m.state.isReadOnly() {
		m.modalErr = m.state.stage.ReadOnlyReason()
		return
	}
	cfg := m.state.draftConfig()
	if cfg == nil || target == "" {
		return
	}
	if config.IsDefaultProfile(target) {
		m.modalErr = "built-in default profile cannot be deleted"
		return
	}
	m.modalErr = ""
	m.deleteTarget = target
	if cfg.DefaultContext == target {
		var choices []string
		if _, hasDef := cfg.Contexts["default"]; hasDef {
			choices = append(choices, "default")
		}
		for _, name := range slices.Sorted(maps.Keys(cfg.Contexts)) {
			if name == target || name == "default" {
				continue
			}
			choices = append(choices, name)
		}
		if len(choices) == 0 {
			m.modalErr = "cannot delete the only remaining profile"
			m.deleteTarget = ""
			return
		}
		m.defaultChoices = choices
		m.defaultChoiceCursor = 0
		m.pushModal(modalDeleteDefaultPicker)
		return
	}
	m.pushModal(modalDeleteConfirm)
}

func (m *Model) openDeleteToolConfirmModal(req openDeleteToolConfirmMsg) {
	if m.state.isReadOnly() {
		m.setToastErr(m.state.stage.ReadOnlyReason())
		return
	}
	if req.toolName == "" {
		return
	}
	m.deleteToolName = req.toolName
	m.deleteToolProfiles = slices.Clone(req.profiles)
	m.modalErr = ""
	m.pushModal(modalDeleteToolConfirm)
}

func (m *Model) openRuleModal(req openRuleModalMsg) {
	if m.state.isReadOnly() {
		m.setToastErr(m.state.stage.ReadOnlyReason())
		return
	}
	m.ruleReq = req
	m.ruleWrite = req.isEdit && req.target != ruleTargetGlobalBlocked &&
		(req.origMeta.kind == ruleItemWritableExtra || req.origMeta.kind == ruleItemWritableLegacy)
	m.modalErr = ""
	m.ruleInput = tui.NewDirInput(m.theme, m.state.homeDir, m.state.cwd)
	m.ruleInput.HideHints = true
	m.ruleInput.SetWidth(min(max(m.width-8, 28), 70))
	m.configureRuleInputSource()
	prompt := "Allow Folder: "
	placeholder := "~/work/certs/ or ~/scratch/**"
	if req.domain == ruleDomainFolder && req.polarity == PolarityBlock {
		prompt = "Block Folder: "
		placeholder = "~/.aws or ~/private/"
	} else if req.domain == ruleDomainEnv {
		if req.polarity == PolarityAllow {
			prompt = "Allow Env Key: "
			placeholder = "HTTPS_PROXY or AWS_*"
		} else {
			prompt = "Block Env Key: "
			placeholder = "STRIPE_LIVE_KEY or CORP_*"
		}
	}
	m.pushModal(modalRuleInput)
	_ = m.ruleInput.Focus(prompt, placeholder)
	if req.isEdit {
		var initial string
		if req.target == ruleTargetGlobalBlocked {
			initial = req.origBlocked.value
			if req.domain == ruleDomainFolder {
				initial = homepath.Tilde(initial, m.state.homeDir)
			}
		} else {
			initial = req.origMeta.value
			if req.domain == ruleDomainFolder {
				initial = homepath.Tilde(initial, m.state.homeDir)
			}
		}
		if strings.TrimSpace(initial) != "" {
			m.ruleInput.SetValue(initial)
		}
	}
}

func (m *Model) configureRuleInputSource() {
	cfg := m.state.draftConfig()
	var neverAllow, neverAllowEnv, scrubEnv []string
	if cfg != nil {
		neverAllow = slices.Clone(cfg.NeverAllow)
		neverAllowEnv = slices.Clone(cfg.NeverAllowEnv)
		scrubEnv = cfg.ScrubEnv
	}
	if m.ruleReq.isEdit && m.ruleReq.target == ruleTargetGlobalBlocked {
		orig := m.ruleReq.origBlocked.value
		if m.ruleReq.domain == ruleDomainFolder {
			neverAllow = slices.DeleteFunc(neverAllow, func(s string) bool { return s == orig })
		} else {
			neverAllowEnv = slices.DeleteFunc(neverAllowEnv, func(s string) bool { return s == orig })
		}
	}
	vars := session.PathVars{
		Home:        m.state.homeDir,
		ConfigDir:   m.state.configDir,
		ProjectRoot: m.state.projectRoot,
	}

	if m.ruleReq.domain == ruleDomainFolder {
		m.ruleInput.IncludeFiles = true
		src := PathSegmentSource{
			Polarity:     m.ruleReq.polarity,
			Write:        m.ruleWrite,
			HomeDir:      m.state.homeDir,
			CWD:          m.state.cwd,
			ConfigDir:    m.state.configDir,
			ProjectRoot:  m.state.projectRoot,
			NeverAllow:   neverAllow,
			IncludeFiles: true,
		}
		m.ruleInput.SetSuggestionSource(src)
		m.ruleInput.SetStatusBadgeFunc(src.StatusBadge)
		m.ruleInput.Validate = func(raw string) error {
			trimmed := strings.TrimSpace(raw)
			if trimmed == "" {
				return fmt.Errorf("folder or file path cannot be empty")
			}
			if hasUnsupportedMidGlob(trimmed) {
				return fmt.Errorf("unsupported mid-path '**'; use trailing '/**' for subtrees")
			}
			item := src.classifyPath(trimmed)
			if m.ruleReq.polarity == PolarityAllow && item.Blocked {
				return fmt.Errorf("%s", item.BlockReason)
			}
			if m.ruleReq.polarity == PolarityBlock {
				checkTarget := trimmed
				if base, ok := seatbelt.SplitSubtreePath(checkTarget); ok {
					checkTarget = base
				}
				exp := homepath.Expand(checkTarget, m.state.homeDir)
				if exp != "" && !filepath.IsAbs(exp) {
					exp = filepath.Join(m.state.cwd, exp)
				}
				res := seatbelt.ResolveNearest(exp)
				if session.CheckControlPlanePath(checkTarget, false, vars) != nil ||
					session.CheckControlPlanePath(checkTarget, true, vars) != nil ||
					(res != "" && (session.CheckControlPlanePath(res, false, vars) != nil || session.CheckControlPlanePath(res, true, vars) != nil)) {
					return fmt.Errorf("already always blocked by aide settings & vault protection")
				}
			}
			return nil
		}
		return
	}

	m.ruleInput.IncludeFiles = false
	src := HostEnvKeySource{
		Polarity:      m.ruleReq.polarity,
		NeverAllowEnv: neverAllowEnv,
		ScrubEnv:      scrubEnv,
	}
	m.ruleInput.SetSuggestionSource(src)
	m.ruleInput.SetStatusBadgeFunc(nil)
	m.ruleInput.Validate = func(raw string) error {
		trimmed := strings.TrimSpace(raw)
		if !envscrub.IsValidEnvPattern(trimmed) {
			return fmt.Errorf("invalid variable pattern %q (expected NAME or PREFIX_*)", trimmed)
		}
		if m.ruleReq.polarity == PolarityAllow {
			if envscrub.MatchesPinnedPattern(trimmed) {
				return fmt.Errorf("%q is a protected aide/provider credential key (configure via AI Providers & Keys)", trimmed)
			}
			for _, np := range neverAllowEnv {
				if envscrub.PatternsOverlap(trimmed, np) {
					return fmt.Errorf("%q conflicts with Always Blocked variable %q", trimmed, np)
				}
			}
			if envscrub.MatchAnyEnvPattern(scrubEnv, trimmed) {
				return fmt.Errorf("%q is always scrubbed by policy", trimmed)
			}
		}
		return nil
	}
}

func hasUnsupportedMidGlob(raw string) bool {
	s := strings.TrimSpace(raw)
	if base, ok := seatbelt.SplitSubtreePath(s); ok {
		return strings.Contains(base, "**")
	}
	return strings.Contains(s, "**")
}

func (m *Model) applySubmittedRule(val string) error {
	val = strings.TrimSpace(val)
	if val == "" {
		return nil
	}
	switch m.ruleReq.target {
	case ruleTargetGlobalBlocked:
		return m.state.mutateStage(func(draft *config.Config) error {
			if m.ruleReq.isEdit {
				orig := m.ruleReq.origBlocked.value
				if m.ruleReq.domain == ruleDomainFolder {
					next := slices.Clone(draft.NeverAllow)
					replaced := false
					for i, s := range next {
						if s == orig {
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
						if s == orig {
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
			if m.ruleReq.domain == ruleDomainFolder {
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
	case ruleTargetPreset:
		presetName := m.ruleReq.presetName
		return m.presets.mutatePreset(presetName, func(sp *config.SandboxPolicy) error {
			if m.ruleReq.isEdit {
				return replaceRuleOnPolicy(sp, m.ruleReq.origMeta, m.ruleReq.domain, m.ruleReq.polarity, m.ruleWrite, val)
			}
			return applyRuleToPolicy(sp, m.ruleReq.domain, m.ruleReq.polarity, m.ruleWrite, val)
		})
	case ruleTargetProfile:
		return m.access.mutateWithFork(m.activeProfile, func(sp *config.SandboxPolicy) error {
			if m.ruleReq.isEdit {
				return replaceRuleOnPolicy(sp, m.ruleReq.origMeta, m.ruleReq.domain, m.ruleReq.polarity, m.ruleWrite, val)
			}
			return applyRuleToPolicy(sp, m.ruleReq.domain, m.ruleReq.polarity, m.ruleWrite, val)
		})
	}
	return nil
}

func dedupKeepOrder(in []string) []string {
	var out []string
	for _, s := range in {
		if !slices.Contains(out, s) {
			out = append(out, s)
		}
	}
	return out
}

func applyRuleToPolicy(sp *config.SandboxPolicy, domain ruleDomain, polarity RulePolarity, write bool, val string) error {
	if domain == ruleDomainFolder {
		switch {
		case polarity == PolarityAllow && write:
			if !slices.Contains(sp.WritableExtra, val) {
				sp.WritableExtra = append(slices.Clone(sp.WritableExtra), val)
			}
		case polarity == PolarityAllow && !write:
			if !slices.Contains(sp.ReadableExtra, val) {
				sp.ReadableExtra = append(slices.Clone(sp.ReadableExtra), val)
			}
		default:
			if !slices.Contains(sp.DeniedExtra, val) {
				sp.DeniedExtra = append(slices.Clone(sp.DeniedExtra), val)
			}
		}
		return nil
	}
	if polarity == PolarityAllow {
		if !slices.Contains(sp.EnvAllow, val) {
			sp.EnvAllow = append(slices.Clone(sp.EnvAllow), val)
		}
	} else if !slices.Contains(sp.EnvDeny, val) {
		sp.EnvDeny = append(slices.Clone(sp.EnvDeny), val)
	}
	return nil
}

func (m *Model) openMatchModal(req openMatchModalMsg) {
	if m.state.isReadOnly() {
		m.setToastErr(m.state.stage.ReadOnlyReason())
		return
	}
	m.matchIsGit = req.isGit
	m.matchEditIdx = req.editIdx
	m.modalErr = ""
	if req.isGit {
		m.kvInput = tui.NewKeyValueInput(m.theme)
		m.kvInput.HideHints = true
		m.kvInput.SetWidth(min(max(m.width-8, 28), 68))
		remote := aidectx.CurrentRemote(m.state.cwd)
		placeholder := "github.com/org/*"
		if remote != "" {
			placeholder = remote
		}
		m.kvInput.Validate = func(_, v string) error {
			return aidectx.ValidateRemotePattern(v)
		}
		m.pushModal(modalMatchInput)
		_ = m.kvInput.FocusSingle("Git Repo: ", placeholder)
		if req.editIdx >= 0 && strings.TrimSpace(req.initial) != "" {
			m.kvInput.SetValues("", req.initial)
		} else if remote != "" {
			m.kvInput.SetValues("", remote)
		}
		return
	}
	m.ruleInput = tui.NewDirInput(m.theme, m.state.homeDir, m.state.cwd)
	m.ruleInput.HideHints = true
	m.ruleInput.IncludeFiles = false
	m.ruleInput.SetWidth(min(max(m.width-8, 28), 68))
	src := PathSegmentSource{
		Polarity:    PolarityAllow,
		Write:       false,
		HomeDir:     m.state.homeDir,
		CWD:         m.state.cwd,
		ConfigDir:   m.state.configDir,
		ProjectRoot: m.state.projectRoot,
	}
	m.ruleInput.SetSuggestionSource(src)
	m.ruleInput.Validate = aidectx.ValidatePathPattern
	m.pushModal(modalMatchInput)
	_ = m.ruleInput.Focus("Folder Pattern: ", homepath.Tilde(m.state.cwd, m.state.homeDir))
	if req.editIdx >= 0 && strings.TrimSpace(req.initial) != "" {
		m.ruleInput.SetValue(req.initial)
	}
}

func (m *Model) openNewToolModal(req openNewToolModalMsg) {
	if m.state.isReadOnly() {
		m.setToastErr(m.state.stage.ReadOnlyReason())
		return
	}
	form := newToolFormModal(m.theme)
	cfg := m.state.draftConfig()
	if req.editName != "" {
		form.origName = req.editName
		form.isBuiltin = req.isBuiltin
		form.nameInput.SetValue(req.editName)
		form.nameInput.CursorEnd()
		if cfg != nil {
			if def, hasDef := cfg.Capabilities[req.editName]; hasDef {
				form.isEditing = true
				form.origDef = def
				form.descInput.SetValue(def.Description)
				form.descInput.CursorEnd()
				form.readInput.SetValue(strings.Join(homepath.TildeSlice(def.Readable, m.state.homeDir), ", "))
				form.readInput.CursorEnd()
				form.writeInput.SetValue(strings.Join(homepath.TildeSlice(def.Writable, m.state.homeDir), ", "))
				form.writeInput.CursorEnd()
				form.envInput.SetValue(strings.Join(def.EnvAllow, ", "))
				form.envInput.CursorEnd()
				form.denyInput.SetValue(strings.Join(homepath.TildeSlice(def.Deny, m.state.homeDir), ", "))
				form.denyInput.CursorEnd()
				if len(def.Ports) > 0 {
					ps := make([]string, len(def.Ports))
					for i, p := range def.Ports {
						ps[i] = strconv.Itoa(p)
					}
					form.portsInput.SetValue(strings.Join(ps, ", "))
					form.portsInput.CursorEnd()
				}
			}
		}
		if req.isBuiltin {
			form.isEditing = true
			if b, ok := capability.Builtins()[req.editName]; ok && b.Description != "" {
				form.descInput.Placeholder = b.Description
			}
			_ = form.setFocus(1)
		} else if form.isEditing {
			_ = form.setFocus(1)
		}
	}
	form.setWidth(min(max(m.width-6, 28), 78))
	m.toolForm = form
	m.pushModal(modalNewTool)
}

func (m *Model) openAddProviderModal() {
	if m.state.isReadOnly() {
		m.setToastErr(m.state.stage.ReadOnlyReason())
		return
	}
	m.provAddCursor = 0
	m.modalErr = ""
	m.pushModal(modalAddProvider)
}

func (m *Model) openTokenModal(gwName string) {
	if m.state.isReadOnly() {
		m.setToastErr(m.state.stage.ReadOnlyReason())
		return
	}
	cfg := m.state.draftConfig()
	if cfg == nil {
		return
	}
	ctx, ok := cfg.Contexts[m.activeProfile]
	if !ok {
		return
	}
	gw, exists := ctx.Gateways[gwName]
	if !exists {
		return
	}
	if gw.NoAuth || gw.SwitchSpec() != nil {
		m.providers.editing = true
		m.providers.editName = gwName
		m.providers.syncEditSheet(m.activeProfile)
		return
	}
	m.tokenProfile = m.activeProfile
	m.tokenGW = gwName
	m.tokenStore = nonEmpty(gw.Store, nonEmpty(ctx.Secret, "default"))
	m.tokenKey = nonEmpty(gw.Key, strings.ReplaceAll(gwName, "-", "_")+"_token")
	m.modalErr = ""
	ti := textinput.New()
	ti.Prompt = "API Key: "
	ti.Placeholder = "paste secret value..."
	ti.EchoMode = textinput.EchoPassword
	ti.EchoCharacter = '*'
	tui.FitTextInputWidth(&ti, min(max(m.width-10, 20), 68))
	m.theme.ApplyTextInputStyles(&ti)
	m.tokenInput = ti
	m.pushModal(modalTokenInput)
	m.tokenInput.Focus()
}

func (m *Model) openNewPresetModal(req openNewPresetModalMsg) {
	if m.state.isReadOnly() {
		m.setToastErr(m.state.stage.ReadOnlyReason())
		return
	}
	m.presetRenameTarget = req.renameTarget
	m.kvInput = tui.NewKeyValueInput(m.theme)
	m.kvInput.HideHints = true
	m.kvInput.SetWidth(min(max(m.width-8, 24), 66))
	renameOrig := req.renameTarget
	m.kvInput.Validate = func(_, v string) error {
		name := strings.TrimSpace(v)
		if !config.IsGatewayName(name) {
			return fmt.Errorf("preset name must start with letter/digit and use [a-zA-Z0-9_-]")
		}
		if name == "default" || name == "none" {
			return fmt.Errorf("preset name %q is reserved", name)
		}
		if renameOrig != "" && name == renameOrig {
			return nil
		}
		if cfg := m.state.draftConfig(); cfg != nil {
			if _, exists := cfg.Sandboxes[name]; exists {
				return fmt.Errorf("isolation preset %q already exists", name)
			}
		}
		return nil
	}
	m.modalErr = ""
	m.pushModal(modalNewPreset)
	_ = m.kvInput.FocusSingle("Preset Name: ", "strict-corp")
	if renameOrig != "" {
		m.kvInput.SetValues("", renameOrig)
	}
}

func (m *Model) clearTransientModalInputs() {
	m.kvInput.Blur()
	m.kvInput.Validate = nil
	m.ruleInput.Blur()
	m.tokenInput.Blur()
	m.tokenInput.SetValue("")
	m.tokenProfile = ""
	m.tokenGW = ""
	m.tokenStore = ""
	m.tokenKey = ""
	m.matchEditIdx = -1
	m.presetRenameTarget = ""
	m.deleteToolName = ""
	m.deleteToolProfiles = nil
	m.modalErr = ""
}

func (m Model) updateTopModal(msg tea.Msg, kind spaModalKind) (tea.Model, tea.Cmd) {
	switch kind {
	case modalFirstRunSetup:
		next, closed, cmd := m.setup.Update(msg)
		m.setup = next
		if closed {
			m.popModal()
		}
		return m, cmd

	case modalProfileSwitcher:
		return m.updateProfileSwitcherModal(msg)

	case modalNewProfile:
		if km, ok := msg.(tea.KeyPressMsg); ok && !m.kvInput.EditingKey() {
			opts := knownHarnessOptions(m.state.draftConfig(), m.kvInput.Value())
			if len(opts) > 0 {
				switch km.String() {
				case "left":
					m.newProfileAgentIdx = (m.newProfileAgentIdx - 1 + len(opts)) % len(opts)
					m.kvInput.SetValues(m.kvInput.Key(), opts[m.newProfileAgentIdx])
					return m, nil
				case "right":
					m.newProfileAgentIdx = (m.newProfileAgentIdx + 1) % len(opts)
					m.kvInput.SetValues(m.kvInput.Key(), opts[m.newProfileAgentIdx])
					return m, nil
				}
			}
		}
		var sub tui.KeyValueSubmit
		var cmd tea.Cmd
		m.kvInput, sub, cmd = m.kvInput.Update(msg)
		if sub.Cancelled {
			m.clearTransientModalInputs()
			m.popModal()
			return m, cmd
		}
		if sub.Submitted {
			profName := strings.TrimSpace(sub.Key)
			agentName := strings.TrimSpace(sub.Value)
			if agentName == "" {
				agentName = "claude"
			}
			if err := m.state.mutateStage(func(draft *config.Config) error {
				if draft.Contexts == nil {
					draft.Contexts = map[string]config.Context{}
				}
				if draft.Agents == nil {
					draft.Agents = map[string]config.AgentDef{}
				}
				if _, exists := draft.Agents[agentName]; !exists {
					draft.Agents[agentName] = config.AgentDef{Binary: agentName}
				}
				draft.Contexts[profName] = config.Context{
					Agent:   agentName,
					Profile: profName,
				}
				return nil
			}); err != nil {
				m.modalErr = err.Error()
				return m, nil
			}
			m.clearTransientModalInputs()
			m.modalStack = nil
			return m, m.switchActiveProfile(profName, fmt.Sprintf("Created profile %q", profName))
		}
		return m, cmd

	case modalDeleteConfirm:
		if km, ok := msg.(tea.KeyPressMsg); ok {
			switch strings.ToLower(km.String()) {
			case "y":
				target := m.deleteTarget
				m.deleteTarget = ""
				m.popModal()
				if err := m.state.mutateStage(func(draft *config.Config) error {
					delete(draft.Contexts, target)
					return nil
				}); err != nil {
					m.modalErr = err.Error()
					return m, nil
				}
				m.modalStack = nil
				m.ensureValidActiveProfile("")
				m.setToast(fmt.Sprintf("Deleted profile %q", target))
				return m, m.syncActiveProfileViews()
			case "n", "esc":
				m.deleteTarget = ""
				m.popModal()
				return m, nil
			}
		}
		return m, nil

	case modalDeleteToolConfirm:
		if km, ok := msg.(tea.KeyPressMsg); ok {
			switch strings.ToLower(km.String()) {
			case "y", "enter":
				target := m.deleteToolName
				profs := slices.Clone(m.deleteToolProfiles)
				m.deleteToolName = ""
				m.deleteToolProfiles = nil
				m.popModal()
				if err := m.state.mutateStage(func(draft *config.Config) error {
					for pname, ctx := range draft.Contexts {
						if slices.Contains(ctx.Capabilities, target) {
							ctx.Capabilities = slices.DeleteFunc(slices.Clone(ctx.Capabilities), func(s string) bool { return s == target })
							draft.Contexts[pname] = ctx
						}
					}
					delete(draft.Capabilities, target)
					if len(draft.Capabilities) == 0 {
						draft.Capabilities = nil
					}
					return nil
				}); err != nil {
					m.tools.errMsg = err.Error()
					return m, nil
				}
				m.tools.errMsg = ""
				m.tools.infoMsg = fmt.Sprintf("Deleted custom tool %q (removed from %s)", target, strings.Join(profs, ", "))
				m.setToast(fmt.Sprintf("Deleted custom tool %q", target))
				return m, m.syncAllViews()
			case "n", "esc":
				m.deleteToolName = ""
				m.deleteToolProfiles = nil
				m.popModal()
				return m, nil
			}
		}
		return m, nil

	case modalDeleteDefaultPicker:
		if km, ok := msg.(tea.KeyPressMsg); ok {
			switch km.String() {
			case "esc":
				m.deleteTarget = ""
				m.defaultChoices = nil
				m.popModal()
				return m, nil
			case "j", "down":
				if m.defaultChoiceCursor < len(m.defaultChoices)-1 {
					m.defaultChoiceCursor++
				}
			case "k", "up":
				if m.defaultChoiceCursor > 0 {
					m.defaultChoiceCursor--
				}
			case "enter":
				if m.defaultChoiceCursor >= 0 && m.defaultChoiceCursor < len(m.defaultChoices) {
					target := m.deleteTarget
					rep := m.defaultChoices[m.defaultChoiceCursor]
					m.deleteTarget = ""
					m.defaultChoices = nil
					if err := m.state.mutateStage(func(draft *config.Config) error {
						delete(draft.Contexts, target)
						draft.DefaultContext = rep
						return nil
					}); err != nil {
						m.modalErr = err.Error()
						return m, nil
					}
					m.modalStack = nil
					return m, m.switchActiveProfile(rep, fmt.Sprintf("Deleted %q; default profile -> %q", target, rep))
				}
			}
		}
		return m, nil

	case modalCommandPalette:
		return m.updateCommandPaletteModal(msg)

	case modalRuleInput:
		return m.updateRuleInputModal(msg)

	case modalMatchInput:
		editIdx := m.matchEditIdx
		if m.matchIsGit {
			var sub tui.KeyValueSubmit
			var cmd tea.Cmd
			m.kvInput, sub, cmd = m.kvInput.Update(msg)
			if sub.Cancelled {
				m.clearTransientModalInputs()
				m.popModal()
				return m, cmd
			}
			if sub.Submitted {
				canon := aidectx.CanonicalizeRemotePattern(strings.TrimSpace(sub.Value))
				if err := m.state.mutateProfile(m.activeProfile, func(c *config.Context) error {
					if editIdx >= 0 && editIdx < len(c.Match) {
						next := slices.Clone(c.Match)
						next[editIdx].Path = ""
						next[editIdx].Remote = canon
						c.Match = next
						return nil
					}
					c.Match = append(slices.Clone(c.Match), config.MatchRule{Remote: canon})
					return nil
				}); err != nil {
					m.modalErr = err.Error()
					return m, nil
				}
				m.clearTransientModalInputs()
				m.popModal()
				if editIdx >= 0 {
					m.general.infoMsg = fmt.Sprintf("Updated Git repo rule %q", canon)
				} else {
					m.general.infoMsg = fmt.Sprintf("Added Git repo rule %q", canon)
				}
				return m, batchCmds(cmd, m.syncAllViews())
			}
			return m, cmd
		}
		var sub tui.KeyValueSubmit
		var cmd tea.Cmd
		m.ruleInput, sub, cmd = m.ruleInput.Update(msg)
		if sub.Cancelled {
			m.clearTransientModalInputs()
			m.popModal()
			return m, cmd
		}
		if sub.Submitted {
			val := strings.TrimSpace(sub.Value)
			if err := m.state.mutateProfile(m.activeProfile, func(c *config.Context) error {
				if editIdx >= 0 && editIdx < len(c.Match) {
					next := slices.Clone(c.Match)
					next[editIdx] = config.MatchRule{Path: val}
					c.Match = next
					return nil
				}
				c.Match = append(slices.Clone(c.Match), config.MatchRule{Path: val})
				return nil
			}); err != nil {
				m.modalErr = err.Error()
				return m, nil
			}
			m.clearTransientModalInputs()
			m.popModal()
			if editIdx >= 0 {
				m.general.infoMsg = "Updated folder auto-switch rule"
			} else {
				m.general.infoMsg = "Added folder auto-switch rule"
			}
			return m, batchCmds(cmd, m.syncAllViews())
		}
		return m, cmd

	case modalNewTool:
		return m.updateNewToolModal(msg)

	case modalAddProvider:
		return m.updateAddProviderModal(msg)

	case modalTokenInput:
		return m.updateTokenModal(msg)

	case modalNewPreset:
		var sub tui.KeyValueSubmit
		var cmd tea.Cmd
		m.kvInput, sub, cmd = m.kvInput.Update(msg)
		if sub.Cancelled {
			m.clearTransientModalInputs()
			m.popModal()
			return m, cmd
		}
		if sub.Submitted {
			name := strings.TrimSpace(sub.Value)
			renameOrig := m.presetRenameTarget
			if renameOrig != "" {
				if name != renameOrig {
					if err := m.state.mutateStage(func(draft *config.Config) error {
						pol, ok := draft.Sandboxes[renameOrig]
						if !ok {
							return fmt.Errorf("isolation preset %q not found", renameOrig)
						}
						delete(draft.Sandboxes, renameOrig)
						draft.Sandboxes[name] = pol
						for pname, ctx := range draft.Contexts {
							if ctx.Sandbox != nil && ctx.Sandbox.ProfileName == renameOrig {
								sbCopy := *ctx.Sandbox
								sbCopy.ProfileName = name
								ctx.Sandbox = &sbCopy
								draft.Contexts[pname] = ctx
							}
						}
						return nil
					}); err != nil {
						m.modalErr = err.Error()
						return m, nil
					}
				}
				m.clearTransientModalInputs()
				m.popModal()
				m.presets.SelectPreset(name)
				if name != renameOrig {
					m.presets.infoMsg = fmt.Sprintf("Renamed isolation preset %q -> %q", renameOrig, name)
				}
				return m, batchCmds(cmd, m.syncAllViews())
			}
			if err := m.state.mutateStage(func(draft *config.Config) error {
				if draft.Sandboxes == nil {
					draft.Sandboxes = map[string]config.SandboxPolicy{}
				}
				draft.Sandboxes[name] = config.SandboxPolicy{}
				return nil
			}); err != nil {
				m.modalErr = err.Error()
				return m, nil
			}
			m.clearTransientModalInputs()
			m.popModal()
			m.presets.SelectPreset(name)
			m.presets.infoMsg = fmt.Sprintf("Created isolation preset %q", name)
			return m, batchCmds(cmd, m.syncAllViews())
		}
		return m, cmd
	}
	return m, nil
}

func (m Model) updateRuleInputModal(msg tea.Msg) (tea.Model, tea.Cmd) {
	if m.ruleReq.domain == ruleDomainFolder && m.ruleReq.polarity == PolarityAllow {
		if mm, ok := msg.(tea.MouseMsg); ok {
			if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
				if zone.Get("rm-ro").InBounds(mm) {
					m.ruleWrite = false
					m.configureRuleInputSource()
					return m, nil
				}
				if zone.Get("rm-rw").InBounds(mm) {
					m.ruleWrite = true
					m.configureRuleInputSource()
					return m, nil
				}
			}
			return m, nil
		}
		if km, ok := msg.(tea.KeyPressMsg); ok {
			switch km.String() {
			case "ctrl+t", "f2", "alt+m":
				m.ruleWrite = !m.ruleWrite
				m.configureRuleInputSource()
				return m, nil
			}
		}
	}
	var sub tui.KeyValueSubmit
	var cmd tea.Cmd
	m.ruleInput, sub, cmd = m.ruleInput.Update(msg)
	if sub.Cancelled {
		m.clearTransientModalInputs()
		m.popModal()
		return m, cmd
	}
	if sub.Submitted {
		wasEdit := m.ruleReq.isEdit
		if err := m.applySubmittedRule(sub.Value); err != nil {
			m.modalErr = err.Error()
			return m, nil
		}
		m.clearTransientModalInputs()
		m.popModal()
		if wasEdit {
			m.setToast("Updated rule: " + strings.TrimSpace(sub.Value))
		} else {
			m.setToast("Added rule: " + strings.TrimSpace(sub.Value))
		}
		return m, batchCmds(cmd, m.syncAllViews())
	}
	return m, cmd
}

func (m Model) updateProfileSwitcherModal(msg tea.Msg) (tea.Model, tea.Cmd) {
	names := m.filteredProfiles()
	if m.profCursor >= len(names) && len(names) > 0 {
		m.profCursor = len(names) - 1
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
			if zone.Get("psw-new").InBounds(mm) {
				m.openNewProfileModal()
				return m, nil
			}
			if zone.Get("psw-def").InBounds(mm) && m.profCursor >= 0 && m.profCursor < len(names) {
				return m.setDefaultFromSwitcher(names[m.profCursor])
			}
			if zone.Get("psw-del").InBounds(mm) && m.profCursor >= 0 && m.profCursor < len(names) {
				m.beginDeleteProfileModal(names[m.profCursor])
				return m, nil
			}
			for i, name := range names {
				if zone.Get(fmt.Sprintf("psw-row-%d", i)).InBounds(mm) {
					m.modalStack = nil
					return m, m.switchActiveProfile(name, "Switched profile -> "+name)
				}
			}
		}
		return m, nil
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.profFiltering {
			var cmd tea.Cmd
			m.profFilter, cmd = m.profFilter.Update(msg)
			return m, cmd
		}
		return m, nil
	}

	if m.profFiltering {
		switch km.String() {
		case "esc":
			m.profFilter.SetValue("")
			m.profFiltering = false
			m.profFilter.Blur()
			m.profCursor = 0
			return m, nil
		case "up":
			if m.profCursor > 0 {
				m.profCursor--
			}
			return m, nil
		case "down":
			if m.profCursor < len(names)-1 {
				m.profCursor++
			}
			return m, nil
		case "enter":
			if m.profCursor >= 0 && m.profCursor < len(names) {
				target := names[m.profCursor]
				m.modalStack = nil
				return m, m.switchActiveProfile(target, "Switched profile -> "+target)
			}
			return m, nil
		default:
			prev := m.profFilter.Value()
			var cmd tea.Cmd
			m.profFilter, cmd = m.profFilter.Update(km)
			if m.profFilter.Value() != prev {
				m.profCursor = 0
			}
			return m, cmd
		}
	}

	switch km.String() {
	case "esc", "p":
		m.popModal()
		m.modalErr = ""
		return m, nil
	case "/":
		m.profFiltering = true
		return m, m.profFilter.Focus()
	case "j", "down":
		if len(names) > 0 {
			m.profCursor = (m.profCursor + 1) % len(names)
		}
	case "k", "up":
		if len(names) > 0 {
			m.profCursor = (m.profCursor - 1 + len(names)) % len(names)
		}
	case "enter":
		if m.profCursor >= 0 && m.profCursor < len(names) {
			target := names[m.profCursor]
			m.modalStack = nil
			return m, m.switchActiveProfile(target, "Switched profile -> "+target)
		}
	case "n", "+":
		m.openNewProfileModal()
	case "s", "*":
		if m.profCursor >= 0 && m.profCursor < len(names) {
			return m.setDefaultFromSwitcher(names[m.profCursor])
		}
	case "D":
		if m.profCursor >= 0 && m.profCursor < len(names) {
			m.beginDeleteProfileModal(names[m.profCursor])
		}
	}
	return m, nil
}

func (m Model) setDefaultFromSwitcher(name string) (tea.Model, tea.Cmd) {
	if m.state.isReadOnly() {
		m.modalErr = m.state.stage.ReadOnlyReason()
		return m, nil
	}
	if err := m.state.mutateStage(func(draft *config.Config) error {
		draft.DefaultContext = name
		return nil
	}); err != nil {
		m.modalErr = err.Error()
		return m, nil
	}
	m.modalErr = ""
	m.setToast(fmt.Sprintf("Set %q as default profile", name))
	return m, m.syncAllViews()
}

type paletteCmd struct {
	id    string
	label string
	kbd   string
}

func humanizePaletteGroup(g routeGroup, activeProfile string) string {
	switch g {
	case routeGroupProfile:
		if activeProfile != "" {
			return "Profile: " + activeProfile
		}
		return "Profile"
	case routeGroupAllProfiles:
		return "All Profiles"
	case routeGroupSystem:
		return "System"
	default:
		return string(g)
	}
}

func (m Model) commandPaletteItems() []paletteCmd {
	items := []paletteCmd{
		{id: "act:save", label: "Review & Save Changes", kbd: "w"},
		{id: "act:profile", label: "Switch Profile…", kbd: "p"},
		{id: "act:newprof", label: "Create New Profile", kbd: ""},
		{id: "act:newtool", label: "New Custom Tool Integration", kbd: "c"},
		{id: "act:add-prov", label: "Add AI Provider Preset", kbd: "a"},
		{id: "act:allow-folder", label: "Allow Folder (path suggestions)", kbd: ""},
		{id: "act:block-folder", label: "Block Folder on Active Profile", kbd: ""},
		{id: "act:allow-env", label: "Allow Environment Variable (key-only suggestions)", kbd: ""},
		{id: "act:block-env", label: "Block Environment Variable on Active Profile", kbd: ""},
		{id: "act:block-global", label: "Block Folder Globally (All Profiles)", kbd: ""},
		{id: "act:new-preset", label: "Create Isolation Preset", kbd: ""},
		{id: "act:match-folder", label: "Add Folder Auto-Switch Rule", kbd: ""},
		{id: "act:match-git", label: "Add Git Repo Auto-Switch Rule", kbd: ""},
	}
	if m.isStageDirty() {
		items = append(items, paletteCmd{id: "act:discard", label: "Discard Unsaved Changes", kbd: ""})
	}
	for _, r := range spaRoutes {
		items = append(items, paletteCmd{
			id:    "route:" + string(r.id),
			label: fmt.Sprintf("Go to %s (%s)", r.label, humanizePaletteGroup(r.group, m.activeProfile)),
			kbd:   "",
		})
	}
	items = append(items, paletteCmd{id: "act:setup", label: "Run First-Run Setup Wizard", kbd: ""})

	q := strings.ToLower(strings.TrimSpace(m.cmdFilter.Value()))
	if q == "" {
		return items
	}
	var out []paletteCmd
	for _, it := range items {
		if strings.Contains(strings.ToLower(it.label), q) || strings.Contains(strings.ToLower(it.id), q) {
			out = append(out, it)
		}
	}
	return out
}

func (m Model) runPaletteItem(it paletteCmd) (tea.Model, tea.Cmd) {
	m.modalStack = nil
	switch it.id {
	case "act:setup":
		m.setup.resetForOpen(m.cfg.ForceOverwrite || m.cfg.ForceInit)
		m.pushModal(modalFirstRunSetup)
		return m, m.setup.Init()
	case "act:profile":
		m.openProfileSwitcher()
		return m, nil
	case "act:newprof":
		m.openNewProfileModal()
		return m, nil
	case "act:save":
		m.review.Open(reviewModeSave, m.state.stage, m.stageValidateDeps(), m.width, m.height)
		return m, nil
	case "act:discard":
		if m.state.stage != nil {
			m.state.stage.DiscardAll()
			m.state.syncCfgFromStage()
		}
		m.ensureValidActiveProfile("")
		m.setToast("Discarded staged changes")
		return m, m.syncAllViews()
	case "act:newtool":
		cmd := m.activateRoute(RouteProfileTools, true)
		m.openNewToolModal(openNewToolModalMsg{})
		return m, cmd
	case "act:allow-env":
		m.access.panel.tab = AccessEnv
		cmd := m.activateRoute(RouteProfileAccess, true)
		m.openRuleModal(openRuleModalMsg{target: ruleTargetProfile, domain: ruleDomainEnv, polarity: PolarityAllow})
		return m, cmd
	case "act:block-env":
		m.access.panel.tab = AccessEnv
		cmd := m.activateRoute(RouteProfileAccess, true)
		m.openRuleModal(openRuleModalMsg{target: ruleTargetProfile, domain: ruleDomainEnv, polarity: PolarityBlock})
		return m, cmd
	case "act:allow-folder":
		m.access.panel.tab = AccessFolders
		cmd := m.activateRoute(RouteProfileAccess, true)
		m.openRuleModal(openRuleModalMsg{target: ruleTargetProfile, domain: ruleDomainFolder, polarity: PolarityAllow})
		return m, cmd
	case "act:block-folder":
		m.access.panel.tab = AccessFolders
		cmd := m.activateRoute(RouteProfileAccess, true)
		m.openRuleModal(openRuleModalMsg{target: ruleTargetProfile, domain: ruleDomainFolder, polarity: PolarityBlock})
		return m, cmd
	case "act:block-global":
		cmd := m.activateRoute(RouteSharedBlocked, true)
		m.openRuleModal(openRuleModalMsg{target: ruleTargetGlobalBlocked, domain: ruleDomainFolder, polarity: PolarityBlock})
		return m, cmd
	case "act:new-preset":
		cmd := m.activateRoute(RouteSharedPresets, true)
		m.openNewPresetModal(openNewPresetModalMsg{})
		return m, cmd
	case "act:match-folder":
		cmd := m.activateRoute(RouteProfileGeneral, true)
		m.openMatchModal(openMatchModalMsg{isGit: false, editIdx: -1})
		return m, cmd
	case "act:match-git":
		cmd := m.activateRoute(RouteProfileGeneral, true)
		m.openMatchModal(openMatchModalMsg{isGit: true, editIdx: -1})
		return m, cmd
	case "act:add-prov":
		cmd := m.activateRoute(RouteProfileProviders, true)
		m.openAddProviderModal()
		return m, cmd
	default:
		if strings.HasPrefix(it.id, "route:") {
			r := Route(strings.TrimPrefix(it.id, "route:"))
			return m, m.activateRoute(r, true)
		}
	}
	return m, nil
}

func (m Model) updateCommandPaletteModal(msg tea.Msg) (tea.Model, tea.Cmd) {
	items := m.commandPaletteItems()
	if m.cmdCursor >= len(items) && len(items) > 0 {
		m.cmdCursor = len(items) - 1
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
			for i, it := range items {
				if zone.Get(fmt.Sprintf("cmd-row-%d", i)).InBounds(mm) {
					return m.runPaletteItem(it)
				}
			}
		}
		return m, nil
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		var cmd tea.Cmd
		m.cmdFilter, cmd = m.cmdFilter.Update(msg)
		return m, cmd
	}

	switch km.String() {
	case "esc":
		m.cmdFilter.Blur()
		m.popModal()
		return m, nil
	case "up":
		if len(items) > 0 {
			m.cmdCursor = (m.cmdCursor - 1 + len(items)) % len(items)
		}
		return m, nil
	case "down":
		if len(items) > 0 {
			m.cmdCursor = (m.cmdCursor + 1) % len(items)
		}
		return m, nil
	case "enter":
		if m.cmdCursor >= 0 && m.cmdCursor < len(items) {
			return m.runPaletteItem(items[m.cmdCursor])
		}
		return m, nil
	}

	prev := m.cmdFilter.Value()
	var cmd tea.Cmd
	m.cmdFilter, cmd = m.cmdFilter.Update(km)
	if m.cmdFilter.Value() != prev {
		m.cmdCursor = 0
	}
	return m, cmd
}

func (m Model) updateNewToolModal(msg tea.Msg) (tea.Model, tea.Cmd) {
	if mm, ok := msg.(tea.MouseMsg); ok {
		if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
			if zone.Get("nt-enable").InBounds(mm) && m.toolForm.hasEnableNowRow() {
				m.toolForm.enableNow = !m.toolForm.enableNow
				return m, nil
			}
			if zone.Get("nt-create").InBounds(mm) {
				return m.submitNewToolForm()
			}
			if zone.Get("nt-cancel").InBounds(mm) {
				m.popModal()
				return m, nil
			}
		}
		return m, nil
	}
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		var cmd tea.Cmd
		switch m.toolForm.focusIdx {
		case 0:
			m.toolForm.nameInput, cmd = m.toolForm.nameInput.Update(msg)
		case 1:
			m.toolForm.descInput, cmd = m.toolForm.descInput.Update(msg)
		case 2:
			m.toolForm.readInput, cmd = m.toolForm.readInput.Update(msg)
		case 3:
			m.toolForm.writeInput, cmd = m.toolForm.writeInput.Update(msg)
		case 4:
			m.toolForm.envInput, cmd = m.toolForm.envInput.Update(msg)
		case 5:
			m.toolForm.denyInput, cmd = m.toolForm.denyInput.Update(msg)
		case 6:
			if m.toolForm.hasPortsRow() {
				m.toolForm.portsInput, cmd = m.toolForm.portsInput.Update(msg)
			}
		}
		return m, cmd
	}

	switch km.String() {
	case "esc":
		m.popModal()
		return m, nil
	case "tab", "down":
		return m, m.toolForm.setFocus(m.toolForm.focusIdx + 1)
	case "shift+tab", "up":
		return m, m.toolForm.setFocus(m.toolForm.focusIdx - 1)
	case " ", "space":
		if m.toolForm.focusIdx == 6 && m.toolForm.hasEnableNowRow() {
			m.toolForm.enableNow = !m.toolForm.enableNow
			return m, nil
		}
		// Convenience + test compatibility: pressing leading Space on empty Writable
		// promotes just-entered Read-Only folders into Writable.
		if m.toolForm.focusIdx == 3 && strings.TrimSpace(m.toolForm.writeInput.Value()) == "" && strings.TrimSpace(m.toolForm.readInput.Value()) != "" {
			m.toolForm.writeInput.SetValue(m.toolForm.readInput.Value())
			m.toolForm.writeInput.CursorEnd()
			m.toolForm.readInput.SetValue("")
			return m, nil
		}
	case "ctrl+s":
		return m.submitNewToolForm()
	case "enter":
		if !m.toolForm.isBuiltin && !m.toolForm.isEditing && m.toolForm.focusIdx == 0 && m.toolForm.allGrantFieldsEmpty() {
			return m, m.toolForm.setFocus(1)
		}
		return m.submitNewToolForm()
	}

	m.toolForm.errMsg = ""
	var cmd tea.Cmd
	switch m.toolForm.focusIdx {
	case 0:
		m.toolForm.nameInput, cmd = m.toolForm.nameInput.Update(km)
	case 1:
		m.toolForm.descInput, cmd = m.toolForm.descInput.Update(km)
	case 2:
		m.toolForm.readInput, cmd = m.toolForm.readInput.Update(km)
	case 3:
		m.toolForm.writeInput, cmd = m.toolForm.writeInput.Update(km)
	case 4:
		m.toolForm.envInput, cmd = m.toolForm.envInput.Update(km)
	case 5:
		m.toolForm.denyInput, cmd = m.toolForm.denyInput.Update(km)
	case 6:
		if m.toolForm.hasPortsRow() {
			m.toolForm.portsInput, cmd = m.toolForm.portsInput.Update(km)
		}
	}
	return m, cmd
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

func (m Model) submitNewToolForm() (tea.Model, tea.Cmd) {
	name := strings.TrimSpace(m.toolForm.nameInput.Value())
	if m.toolForm.isBuiltin {
		name = m.toolForm.origName
	}
	if !config.IsGatewayName(name) {
		m.toolForm.errMsg = "tool name must start with letter/digit and use [a-zA-Z0-9_-]"
		return m, nil
	}
	if !m.toolForm.isBuiltin {
		if _, isBuiltin := capability.Builtins()[name]; isBuiltin {
			m.toolForm.errMsg = fmt.Sprintf("cannot overwrite built-in tool %q (select it and press e to customize)", name)
			return m, nil
		}
	}
	var neverAllow, neverAllowEnv []string
	if cfg := m.state.draftConfig(); cfg != nil {
		if !m.toolForm.isBuiltin && (!m.toolForm.isEditing || name != m.toolForm.origName) {
			if _, exists := cfg.Capabilities[name]; exists {
				m.toolForm.errMsg = fmt.Sprintf("custom tool %q already exists", name)
				return m, nil
			}
		}
		neverAllow = cfg.NeverAllow
		neverAllowEnv = cfg.NeverAllowEnv
	}

	readFolders := splitCSV(m.toolForm.readInput.Value())
	writeFolders := splitCSV(m.toolForm.writeInput.Value())
	denyFolders := splitCSV(m.toolForm.denyInput.Value())
	vars := session.PathVars{Home: m.state.homeDir, ConfigDir: m.state.configDir, ProjectRoot: m.state.projectRoot}
	normalizedNeverAllow := normalizeNeverAllowPaths(neverAllow)
	for _, p := range readFolders {
		if err := validateCustomCapabilityPath(p, false, true, normalizedNeverAllow, vars); err != nil {
			m.toolForm.errMsg = err.Error()
			return m, nil
		}
	}
	for _, p := range writeFolders {
		if err := validateCustomCapabilityPath(p, true, true, normalizedNeverAllow, vars); err != nil {
			m.toolForm.errMsg = err.Error()
			return m, nil
		}
	}
	for _, p := range denyFolders {
		if err := validateCustomCapabilityPath(p, false, false, nil, vars); err != nil {
			m.toolForm.errMsg = err.Error()
			return m, nil
		}
	}
	envVars := splitCSV(m.toolForm.envInput.Value())
	for _, ev := range envVars {
		if !envscrub.IsValidEnvPattern(ev) {
			m.toolForm.errMsg = fmt.Sprintf("invalid env variable pattern %q", ev)
			return m, nil
		}
		if envscrub.MatchesPinnedPattern(ev) {
			m.toolForm.errMsg = fmt.Sprintf("env variable %q is pinned and cannot be exposed", ev)
			return m, nil
		}
		for _, np := range neverAllowEnv {
			if envscrub.PatternsOverlap(ev, np) {
				m.toolForm.errMsg = fmt.Sprintf("env variable %q conflicts with Always Blocked variable %q", ev, np)
				return m, nil
			}
		}
	}

	var ports []int
	if m.toolForm.hasPortsRow() {
		var err error
		ports, err = parsePortsCSV(m.toolForm.portsInput.Value())
		if err != nil {
			m.toolForm.errMsg = err.Error()
			return m, nil
		}
	} else if len(m.toolForm.origDef.Ports) > 0 {
		ports = slices.Clone(m.toolForm.origDef.Ports)
	}

	def := m.toolForm.origDef
	def.Description = strings.TrimSpace(m.toolForm.descInput.Value())
	def.Readable = readFolders
	def.Writable = writeFolders
	def.Deny = denyFolders
	def.EnvAllow = envVars
	def.Ports = ports

	if m.toolForm.isBuiltin {
		if err := m.state.mutateStage(func(draft *config.Config) error {
			if isEmptyCapabilityOverlay(def) {
				delete(draft.Capabilities, name)
				if len(draft.Capabilities) == 0 {
					draft.Capabilities = nil
				}
				return nil
			}
			if draft.Capabilities == nil {
				draft.Capabilities = map[string]config.CapabilityDef{}
			}
			draft.Capabilities[name] = def
			return nil
		}); err != nil {
			m.toolForm.errMsg = err.Error()
			return m, nil
		}
		m.popModal()
		syncCmd := m.syncAllViews()
		m.tools.SelectTool(name)
		if isEmptyCapabilityOverlay(def) {
			m.tools.infoMsg = fmt.Sprintf("Reset built-in tool %q to default settings", name)
		} else {
			m.tools.infoMsg = fmt.Sprintf("Saved custom overrides on built-in tool %q", name)
		}
		return m, syncCmd
	}

	activeProfile := m.activeProfile
	enableNow := m.toolForm.enableNow
	origName := m.toolForm.origName
	isEditing := m.toolForm.isEditing
	if err := m.state.mutateStage(func(draft *config.Config) error {
		if draft.Capabilities == nil {
			draft.Capabilities = map[string]config.CapabilityDef{}
		}
		if isEditing && origName != "" && origName != name {
			delete(draft.Capabilities, origName)
			for pname, ctx := range draft.Contexts {
				changed := false
				for i, c := range ctx.Capabilities {
					if c == origName {
						ctx.Capabilities[i] = name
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
				if cdef.Extends == origName {
					cdef.Extends = name
					changed = true
				}
				for i, comb := range cdef.Combines {
					if comb == origName {
						cdef.Combines[i] = name
						changed = true
					}
				}
				if changed {
					draft.Capabilities[cname] = cdef
				}
			}
		}
		draft.Capabilities[name] = def
		if !isEditing && enableNow && activeProfile != "" {
			if ctx, ok := draft.Contexts[activeProfile]; ok {
				if !slices.Contains(ctx.Capabilities, name) {
					ctx.Capabilities = append(slices.Clone(ctx.Capabilities), name)
					slices.Sort(ctx.Capabilities)
					draft.Contexts[activeProfile] = ctx
				}
			}
		}
		return nil
	}); err != nil {
		m.toolForm.errMsg = err.Error()
		return m, nil
	}

	m.popModal()
	syncCmd := m.syncAllViews()
	m.tools.SelectTool(name)
	if isEditing {
		if origName != "" && origName != name {
			m.tools.infoMsg = fmt.Sprintf("Renamed & updated custom tool %q -> %q", origName, name)
		} else {
			m.tools.infoMsg = fmt.Sprintf("Updated custom tool %q", name)
		}
	} else {
		m.tools.infoMsg = fmt.Sprintf("Created custom tool %q", name)
	}
	return m, syncCmd
}

func (m Model) updateAddProviderModal(msg tea.Msg) (tea.Model, tea.Cmd) {
	presets := gatewaypreset.All()
	// Include presets plus a final "custom" option.
	total := len(presets) + 1
	if mm, ok := msg.(tea.MouseMsg); ok {
		if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
			for i := 0; i < total; i++ {
				if zone.Get(fmt.Sprintf("ap-row-%d", i)).InBounds(mm) {
					return m.applyAddProviderChoice(i, presets)
				}
			}
		}
		return m, nil
	}
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return m, nil
	}
	switch km.String() {
	case "esc":
		m.popModal()
		return m, nil
	case "j", "down":
		m.provAddCursor = (m.provAddCursor + 1) % total
	case "k", "up":
		m.provAddCursor = (m.provAddCursor - 1 + total) % total
	case "enter":
		return m.applyAddProviderChoice(m.provAddCursor, presets)
	}
	return m, nil
}

func (m Model) applyAddProviderChoice(idx int, presets []gatewaypreset.Preset) (tea.Model, tea.Cmd) {
	cfg := m.state.draftConfig()
	if cfg == nil {
		m.popModal()
		return m, nil
	}
	ctx, ok := cfg.Contexts[m.activeProfile]
	if !ok {
		m.popModal()
		return m, nil
	}

	var name string
	var gw config.GatewayConfig
	if idx >= 0 && idx < len(presets) {
		p := presets[idx]
		name = p.Name
		if _, exists := ctx.Gateways[name]; exists {
			name = nextUniqueName(ctx.Gateways, p.Name)
		}
		gw = config.GatewayConfig{
			Preset:  p.Name,
			URL:     p.BaseURL,
			BaseURL: p.BaseURL,
			API:     string(p.API),
		}
		switch p.Kind {
		case gatewaypreset.KindKeylessLoopback:
			gw.NoAuth = true
		case gatewaypreset.KindStaticKey:
			gw.Store = nonEmpty(ctx.Secret, "default")
			gw.Key = defaultGatewaySecretKey(p.Name)
		case gatewaypreset.KindProviderSwitch:
			if p.Switch != nil && p.Switch.RegionEnv != "" {
				gw.Region = "us-east-1"
			}
		}
	} else {
		name = nextUniqueName(ctx.Gateways, "custom-provider")
		gw = config.GatewayConfig{
			URL:   "https://api.example.com/v1",
			Store: nonEmpty(ctx.Secret, "default"),
			Key:   defaultGatewaySecretKey(name),
		}
	}

	h := cfg.HarnessOf(ctx.Agent)
	if err := m.state.mutateProfile(m.activeProfile, func(c *config.Context) error {
		if c.Gateways == nil {
			c.Gateways = map[string]config.GatewayConfig{}
		}
		c.Gateways[name] = gw
		if h != "" && c.GatewayChoice[h] == "" && slices.Contains(gw.EffectiveHarnesses(), h) {
			if c.GatewayChoice == nil {
				c.GatewayChoice = map[string]string{}
			}
			c.GatewayChoice[h] = name
		}
		return nil
	}); err != nil {
		m.modalErr = err.Error()
		return m, nil
	}

	m.popModal()
	syncCmd := m.syncAllViews()
	m.providers.selectByID(name)
	m.providers.infoMsg = fmt.Sprintf("Added provider %q", name)
	if !gw.NoAuth && gw.SwitchSpec() == nil && idx >= len(presets) {
		m.providers.editing = true
		m.providers.editName = name
		m.providers.syncEditSheet(m.activeProfile)
	}
	return m, syncCmd
}

func (m Model) updateTokenModal(msg tea.Msg) (tea.Model, tea.Cmd) {
	if mm, ok := msg.(tea.MouseMsg); ok {
		if mc, isClick := mm.(tea.MouseClickMsg); isClick && mc.Button == tea.MouseLeft && zone.DefaultManager != nil {
			if zone.Get("tok-cancel").InBounds(mm) {
				m.clearTransientModalInputs()
				m.popModal()
				return m, nil
			}
			if zone.Get("tok-stage").InBounds(mm) {
				return m.submitTokenModal()
			}
		}
		return m, nil
	}
	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		var cmd tea.Cmd
		m.tokenInput, cmd = m.tokenInput.Update(msg)
		return m, cmd
	}
	switch km.String() {
	case "esc":
		m.clearTransientModalInputs()
		m.popModal()
		return m, nil
	case "enter":
		return m.submitTokenModal()
	}
	var cmd tea.Cmd
	m.tokenInput, cmd = m.tokenInput.Update(km)
	return m, cmd
}

func (m Model) submitTokenModal() (tea.Model, tea.Cmd) {
	val := strings.TrimSpace(m.tokenInput.Value())
	if val == "" {
		m.modalErr = "API key cannot be empty"
		return m, nil
	}
	if m.state.stage == nil {
		m.modalErr = "configuration stage not initialized"
		return m, nil
	}
	store := m.tokenStore
	key := m.tokenKey
	prof := m.tokenProfile
	gwName := m.tokenGW

	raw := []byte(val)
	err := m.state.stage.StageSecret(store, key, raw)
	clear(raw)
	if err != nil {
		m.modalErr = err.Error()
		return m, nil
	}
	// Ensure context/gateway explicitly records store:key for pinned transparency.
	if prof != "" && gwName != "" {
		_ = m.state.mutateProfile(prof, func(c *config.Context) error {
			if gw, ok := c.Gateways[gwName]; ok {
				if gw.Store == "" || gw.Key == "" {
					gw.Store = store
					gw.Key = key
					c.Gateways[gwName] = gw
				}
			}
			return nil
		})
	}
	m.clearTransientModalInputs()
	m.popModal()
	m.providers.infoMsg = fmt.Sprintf("Staged key for %s › %s:%s", prof, store, key)
	m.setToast(fmt.Sprintf("Staged API key for %s (masked; save with w)", gwName))
	return m, m.syncAllViews()
}

// fitInputView renders ti inside availCols without bubbles/textinput's "..." placeholder truncation.
func fitInputView(ti textinput.Model, availCols int) string {
	tui.FitTextInputWidth(&ti, availCols)
	maxPh := max(ti.Width(), 4)
	if ti.Value() == "" && lipgloss.Width(ti.Placeholder) > maxPh {
		runes := []rune(ti.Placeholder)
		for len(runes) > 0 && lipgloss.Width(string(runes)) > maxPh {
			runes = runes[:len(runes)-1]
		}
		ti.Placeholder = strings.TrimSpace(string(runes))
	}
	return tui.Truncate(ti.View(), availCols)
}

func appendWrappedMuted(lines []string, theme tui.Theme, text string, width int) []string {
	for _, wl := range wrapPathOrText(text, width, width) {
		lines = append(lines, theme.Muted.Render(wl))
	}
	return lines
}

func (m Model) renderTopModal(termW, termH int, kind spaModalKind) string {
	switch kind {
	case modalFirstRunSetup:
		return m.setup.View(termW, termH)

	case modalProfileSwitcher:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(termW, termH)
		names := m.filteredProfiles()
		cfg := m.state.draftConfig()

		var topLines []string
		topLines = append(topLines, joinLR(m.theme.Title.Render("Switch Profile"), m.theme.KeyBadge.Render("p / Esc"), innerW))
		if m.profFiltering || m.profFilter.Value() != "" {
			topLines = append(topLines, fitInputView(m.profFilter, innerW))
		}
		topLines = append(topLines, tui.RenderDivider(m.theme, innerW))
		if m.modalErr != "" {
			topLines = append(topLines, strings.Split(tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.modalErr}.Render(m.theme, innerW), "\n")...)
		}

		selectedIsDefault := m.profCursor >= 0 && m.profCursor < len(names) && config.IsDefaultProfile(names[m.profCursor])
		btnNew := m.theme.KeyBadge.Render("[+ New (n)]")
		btnDef := m.theme.KeyBadge.Render("[★ Default (s)]")
		btnDel := m.theme.StatusErr.Render("[Delete (D)]")
		if selectedIsDefault {
			btnDel = m.theme.Muted.Render("[Delete (D)]")
		}
		if m.theme.NoColor {
			btnNew = "[+ New (n)]"
			btnDef = "[* Default (s)]"
			btnDel = "[Delete (D)]"
		}
		if zone.DefaultManager != nil {
			btnNew = zone.Mark("psw-new", btnNew)
			btnDef = zone.Mark("psw-def", btnDef)
			btnDel = zone.Mark("psw-del", btnDel)
		}

		buildPSWFooter := func(scrollBadge string) []string {
			if m.profFiltering {
				hints := renderKeyHintsWrapped(m.theme, "↑/↓:move  Enter:switch  Esc:close filter", innerW)
				return tui.AttachScrollBadge(m.theme, hints, scrollBadge, innerW)
			}
			hints := renderKeyHintsWrapped(m.theme, "j/k:move  Enter:switch  /:filter", innerW)
			hints = tui.AttachScrollBadge(m.theme, hints, scrollBadge, innerW)
			btnRows := wrapButtons([]string{btnNew, btnDef, btnDel}, " ", innerW)
			return append(btnRows, hints...)
		}

		baseFooter := buildPSWFooter("")
		maxListH := max(innerH-len(topLines)-1-len(baseFooter), 1)
		start, end := windowRangeForCursor(m.profCursor, len(names), maxListH)
		badge := tui.FormatScrollBadge(start, maxListH, len(names))
		footerLines := buildPSWFooter(badge)
		if len(footerLines) != len(baseFooter) {
			maxListH = max(innerH-len(topLines)-1-len(footerLines), 1)
			start, end = windowRangeForCursor(m.profCursor, len(names), maxListH)
			footerLines = buildPSWFooter(tui.FormatScrollBadge(start, maxListH, len(names)))
		}

		maxNameW := 0
		for _, n := range names {
			if w := lipgloss.Width(n); w > maxNameW {
				maxNameW = w
			}
		}
		maxNameW = min(maxNameW, max(innerW-24, 8))

		lines := slices.Clone(topLines)
		for i := start; i < end; i++ {
			name := names[i]
			var meta string
			var badges []string
			if cfg != nil {
				if ctx, ok := cfg.Contexts[name]; ok {
					meta = nonEmpty(ctx.Agent, "claude")
				}
				if name == cfg.DefaultContext {
					if m.theme.NoColor {
						badges = append(badges, "*")
					} else {
						badges = append(badges, "★")
					}
				}
			}
			if dc := dirtyCountForProfile(m.state.stage, cfg, name); dc > 0 {
				badges = append(badges, fmt.Sprintf("●%d", dc))
			}
			if name == m.activeProfile {
				badges = append(badges, "active")
			}
			prefix := "  "
			dispName := tui.Truncate(name, maxNameW)
			namePad := strings.Repeat(" ", max(maxNameW-lipgloss.Width(dispName), 0))
			nameRender := m.theme.Text.Render(dispName)
			if i == m.profCursor {
				prefix = tui.CursorGlyph
				nameRender = m.theme.Cursor.Render(dispName)
			}
			left := prefix + nameRender + namePad + "  " + m.theme.Muted.Render(meta)
			right := strings.Join(badges, " ")
			row := joinLR(left, right, innerW)
			if zone.DefaultManager != nil {
				row = zone.Mark(fmt.Sprintf("psw-row-%d", i), row)
			}
			lines = append(lines, row)
		}
		if len(names) == 0 {
			lines = append(lines, m.theme.Muted.Render("(no matching profiles)"))
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, footerLines...)
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)

	case modalNewProfile:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(min(termW, 70), min(termH, 15))
		var lines []string
		lines = append(lines, joinLR(m.theme.Title.Render("Create New Profile"), m.theme.KeyBadge.Render("Esc"), innerW))
		lines = appendWrappedMuted(lines, m.theme, "Name (letters, digits, '-' or '_') and default AI Agent (←/→ cycles):", innerW)
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		kvCopy := m.kvInput
		kvCopy.HideHints = true
		kvCopy.SetWidth(innerW)
		lines = append(lines, strings.Split(kvCopy.View(innerW), "\n")...)
		if m.modalErr != "" {
			lines = append(lines, strings.Split(tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.modalErr}.Render(m.theme, innerW), "\n")...)
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, "Tab:next field  ←/→:cycle agent  Enter:create  Esc:cancel", innerW)...)
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)

	case modalDeleteConfirm:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(min(termW, 64), min(termH, 12))
		var lines []string
		lines = append(lines, m.theme.Title.Render(tui.Truncate("Delete Profile?", innerW)))
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, strings.Split(tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: fmt.Sprintf("Delete profile %q? Staged until saved (w).", m.deleteTarget),
		}.Render(m.theme, innerW), "\n")...)
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, "y:delete profile  n/Esc:cancel", innerW)...)
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)

	case modalDeleteToolConfirm:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(min(termW, 70), min(termH, 14))
		var lines []string
		lines = append(lines, m.theme.Title.Render(tui.Truncate("Delete Custom Tool In Use?", innerW)))
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, strings.Split(tui.Banner{
			Level:   tui.BannerWarn,
			Prefix:  "!",
			Message: fmt.Sprintf("Custom tool %q is used by profile %s. Remove it from those profile(s) and delete it?", m.deleteToolName, strings.Join(m.deleteToolProfiles, ", ")),
		}.Render(m.theme, innerW), "\n")...)
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, "y/Enter:detach & delete  n/Esc:cancel", innerW)...)
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)

	case modalDeleteDefaultPicker:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(min(termW, 66), min(termH, 16))
		lines := []string{
			m.theme.Title.Render(tui.Truncate(fmt.Sprintf("Replace Default Profile before deleting %q", m.deleteTarget), innerW)),
			m.theme.Muted.Render(tui.Truncate("Pick the replacement default profile:", innerW)),
			tui.RenderDivider(m.theme, innerW),
		}
		for i, ch := range m.defaultChoices {
			marker := "  "
			style := m.theme.Text
			if i == m.defaultChoiceCursor {
				marker = tui.CursorGlyph
				style = m.theme.Cursor
			}
			lines = append(lines, style.Render(tui.Truncate(marker+ch, innerW)))
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, "j/k:select  Enter:delete & set default  Esc:cancel", innerW)...)
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)

	case modalCommandPalette:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(termW, termH)
		items := m.commandPaletteItems()
		topLines := []string{
			joinLR(m.theme.Title.Render("Command Palette"), m.theme.KeyBadge.Render(": / Esc"), innerW),
			fitInputView(m.cmdFilter, innerW),
			tui.RenderDivider(m.theme, innerW),
		}
		baseHints := renderKeyHintsWrapped(m.theme, "↑/↓:move  Enter:run  Esc:close", innerW)
		maxRows := max(innerH-len(topLines)-1-len(baseHints), 1)
		start, end := windowRangeForCursor(m.cmdCursor, len(items), maxRows)
		badge := tui.FormatScrollBadge(start, maxRows, len(items))
		footerLines := tui.AttachScrollBadge(m.theme, baseHints, badge, innerW)
		if len(footerLines) != len(baseHints) {
			maxRows = max(innerH-len(topLines)-1-len(footerLines), 1)
			start, end = windowRangeForCursor(m.cmdCursor, len(items), maxRows)
			footerLines = tui.AttachScrollBadge(m.theme, baseHints, tui.FormatScrollBadge(start, maxRows, len(items)), innerW)
		}

		lines := slices.Clone(topLines)
		for i := start; i < end; i++ {
			it := items[i]
			marker := "  "
			lbl := m.theme.Text.Render(it.label)
			if i == m.cmdCursor {
				marker = tui.CursorGlyph
				lbl = m.theme.Cursor.Render(it.label)
			}
			row := joinLR(marker+lbl, m.theme.Muted.Render(it.kbd), innerW)
			if zone.DefaultManager != nil {
				row = zone.Mark(fmt.Sprintf("cmd-row-%d", i), row)
			}
			lines = append(lines, row)
		}
		if len(items) == 0 {
			lines = append(lines, m.theme.Muted.Render("(no matching commands or sections)"))
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, footerLines...)
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)

	case modalRuleInput:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(min(termW, 76), min(termH, 18))
		actionWord := "Allow"
		if m.ruleReq.polarity == PolarityBlock {
			actionWord = "Block"
		}
		if m.ruleReq.isEdit {
			actionWord = "Edit " + actionWord
		}
		domainWord := "Folder"
		if m.ruleReq.domain == ruleDomainEnv {
			domainWord = "Environment Variable"
		}
		scopeWord := m.activeProfile
		switch m.ruleReq.target {
		case ruleTargetGlobalBlocked:
			scopeWord = "All Profiles"
		case ruleTargetPreset:
			scopeWord = "preset:" + m.ruleReq.presetName
		case ruleTargetProfile:
		}
		var lines []string
		lines = append(lines, joinLR(m.theme.Title.Render(fmt.Sprintf("%s %s › %s", actionWord, domainWord, scopeWord)), m.theme.KeyBadge.Render("Esc"), innerW))
		if m.ruleReq.domain == ruleDomainFolder && m.ruleReq.polarity == PolarityAllow {
			var roLbl, rwLbl string
			if !m.ruleWrite {
				roLbl = m.theme.TabActive.Render("[Read-Only]")
				rwLbl = m.theme.TabInactive.Render("Read & Write")
			} else {
				roLbl = m.theme.TabInactive.Render("Read-Only")
				rwLbl = m.theme.TabActive.Render("[Read & Write]")
			}
			if zone.DefaultManager != nil {
				roLbl = zone.Mark("rm-ro", roLbl)
				rwLbl = zone.Mark("rm-rw", rwLbl)
			}
			lines = append(lines, tui.Truncate("Permission: "+roLbl+" "+rwLbl+"  "+m.theme.Muted.Render("(Ctrl+T or F2 switches)"), innerW))
		} else if m.ruleReq.domain == ruleDomainEnv {
			lines = appendWrappedMuted(lines, m.theme, "Key names only — variable values are never read or shown.", innerW)
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		riCopy := m.ruleInput
		riCopy.HideHints = true
		riCopy.SetWidth(innerW)
		lines = append(lines, strings.Split(riCopy.View(innerW), "\n")...)
		if m.modalErr != "" {
			lines = append(lines, strings.Split(tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.modalErr}.Render(m.theme, innerW), "\n")...)
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		submitVerb := "Enter:add rule"
		if m.ruleReq.isEdit {
			submitVerb = "Enter:save rule"
		}
		hintText := "Tab:complete  ↑/↓:suggestions  " + submitVerb + "  Esc:cancel"
		if m.ruleReq.domain == ruleDomainFolder && m.ruleReq.polarity == PolarityAllow {
			hintText = "Tab:complete  Ctrl+T:RO/RW  " + submitVerb + "  Esc:cancel"
		}
		lines = append(lines, renderKeyHintsWrapped(m.theme, hintText, innerW)...)
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)

	case modalMatchInput:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(min(termW, 74), min(termH, 16))
		verb := "Add"
		submitHint := "Enter:add rule  Esc:cancel"
		if m.matchEditIdx >= 0 {
			verb = "Edit"
			submitHint = "Enter:save rule  Esc:cancel"
		}
		title := verb + " Folder Auto-Switch Rule › " + m.activeProfile
		var inputView string
		if m.matchIsGit {
			title = verb + " Git Repo Auto-Switch Rule › " + m.activeProfile
			kvCopy := m.kvInput
			kvCopy.HideHints = true
			kvCopy.SetWidth(innerW)
			inputView = kvCopy.View(innerW)
		} else {
			riCopy := m.ruleInput
			riCopy.HideHints = true
			riCopy.SetWidth(innerW)
			inputView = riCopy.View(innerW)
			submitHint = "Tab:complete  ↑/↓:suggestions  " + submitHint
		}
		var lines []string
		lines = append(lines, joinLR(m.theme.Title.Render(title), m.theme.KeyBadge.Render("Esc"), innerW))
		lines = appendWrappedMuted(lines, m.theme, "Automatically activate "+m.activeProfile+" when matching:", innerW)
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, strings.Split(inputView, "\n")...)
		if m.modalErr != "" {
			lines = append(lines, strings.Split(tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.modalErr}.Render(m.theme, innerW), "\n")...)
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, submitHint, innerW)...)
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)

	case modalNewTool:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(min(termW, 78), min(termH, 23))
		labelColW := 15
		fieldW := max(innerW-labelColW, 12)
		focusMark := func(idx int, label string) string {
			padded := label + strings.Repeat(" ", max(labelColW-2-lipgloss.Width(label), 1))
			if m.toolForm.focusIdx == idx {
				return m.theme.Cursor.Render(tui.CursorGlyph + padded)
			}
			return "  " + m.theme.Title.Render(padded)
		}

		title := "New Custom Tool Integration"
		subtitle := "Saved globally so any profile can toggle it on or off."
		submitLabel := "[Create Tool (Enter)]"
		if m.toolForm.isBuiltin {
			title = "Customize Built-In Tool › " + m.toolForm.origName
			subtitle = "Extra folders, env vars, or ports layered onto the built-in defaults."
			submitLabel = "[Save Overrides (Enter)]"
		} else if m.toolForm.isEditing {
			title = "Edit Custom Tool › " + m.toolForm.origName
			subtitle = "Changes apply across every profile using this tool."
			submitLabel = "[Save Changes (Enter)]"
		}

		var lines []string
		lines = append(lines, joinLR(m.theme.Title.Render(title), m.theme.KeyBadge.Render("Esc"), innerW))
		lines = appendWrappedMuted(lines, m.theme, subtitle, innerW)
		if m.toolForm.isBuiltin {
			if base, ok := capability.Builtins()[m.toolForm.origName]; ok {
				var baseParts []string
				if len(base.Readable) > 0 {
					baseParts = append(baseParts, "ro: "+strings.Join(base.Readable, ", "))
				}
				if len(base.Writable) > 0 {
					baseParts = append(baseParts, "rw: "+strings.Join(base.Writable, ", "))
				}
				if len(base.EnvAllow) > 0 {
					baseParts = append(baseParts, "env: "+strings.Join(base.EnvAllow, ", "))
				}
				if len(baseParts) > 0 {
					lines = appendWrappedMuted(lines, m.theme, "Built-in grants: "+strings.Join(baseParts, " · "), innerW)
				}
			}
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))

		if m.toolForm.isBuiltin {
			nameLbl := "  " + m.theme.Muted.Render("Name:"+strings.Repeat(" ", max(labelColW-7, 1)))
			lines = append(lines, tui.Truncate(nameLbl+m.theme.Title.Render(m.toolForm.origName)+" "+m.theme.Muted.Render("(built-in)"), innerW))
		} else {
			lines = append(lines, tui.Truncate(focusMark(0, "Name:")+fitInputView(m.toolForm.nameInput, fieldW), innerW))
		}
		lines = append(lines, tui.Truncate(focusMark(1, "Description:")+fitInputView(m.toolForm.descInput, fieldW), innerW))
		lines = append(lines, tui.Truncate(focusMark(2, "Read-Only:")+fitInputView(m.toolForm.readInput, fieldW), innerW))
		lines = append(lines, tui.Truncate(focusMark(3, "Writable:")+fitInputView(m.toolForm.writeInput, fieldW), innerW))
		lines = append(lines, tui.Truncate(focusMark(4, "Env Vars:")+fitInputView(m.toolForm.envInput, fieldW), innerW))
		lines = append(lines, tui.Truncate(focusMark(5, "Blocked:")+fitInputView(m.toolForm.denyInput, fieldW), innerW))

		if m.toolForm.hasPortsRow() {
			lines = append(lines, tui.Truncate(focusMark(6, "SSH Ports:")+fitInputView(m.toolForm.portsInput, fieldW), innerW))
		} else if m.toolForm.hasEnableNowRow() {
			chk := "[ ]"
			if m.toolForm.enableNow {
				chk = "[x]"
			}
			chkLine := chk + " Enable immediately on " + m.activeProfile
			var renderedChk string
			if m.toolForm.focusIdx == 6 {
				renderedChk = m.theme.Cursor.Render(tui.CursorGlyph + chkLine)
			} else {
				renderedChk = "  " + m.theme.Text.Render(chkLine)
			}
			if zone.DefaultManager != nil {
				renderedChk = zone.Mark("nt-enable", renderedChk)
			}
			lines = append(lines, tui.Truncate(renderedChk, innerW))
		}

		if m.toolForm.errMsg != "" {
			lines = append(lines, strings.Split(tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.toolForm.errMsg}.Render(m.theme, innerW), "\n")...)
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))

		btnCreate := m.theme.KeyBadge.Render(submitLabel)
		btnCancel := m.theme.Muted.Render("[Cancel (Esc)]")
		if m.theme.NoColor {
			btnCreate = submitLabel
			btnCancel = "[Cancel (Esc)]"
		}
		if zone.DefaultManager != nil {
			btnCreate = zone.Mark("nt-create", btnCreate)
			btnCancel = zone.Mark("nt-cancel", btnCancel)
		}
		btnPart := btnCreate + " " + btnCancel
		hintAvail := max(innerW-lipgloss.Width(btnPart)-2, 0)
		if hintAvail >= 18 {
			lines = append(lines, joinLR(renderSingleLineHintsFit(m.theme, "Tab/↑↓:field  Ctrl+S:save", hintAvail), btnPart, innerW))
		} else {
			lines = append(lines, tui.Truncate(btnPart, innerW))
		}
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)

	case modalAddProvider:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(min(termW, 78), min(termH, 22))
		presets := gatewaypreset.All()
		total := len(presets) + 1

		topLines := []string{
			joinLR(m.theme.Title.Render("Add AI Provider › "+m.activeProfile), m.theme.KeyBadge.Render("Esc"), innerW),
			m.theme.Muted.Render(tui.Truncate("Pick a provider preset or add a custom HTTP endpoint:", innerW)),
			tui.RenderDivider(m.theme, innerW),
		}
		if m.modalErr != "" {
			topLines = append(topLines, strings.Split(tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.modalErr}.Render(m.theme, innerW), "\n")...)
		}

		maxNameW := lipgloss.Width("Custom Endpoint")
		for _, p := range presets {
			if w := lipgloss.Width(p.Name); w > maxNameW {
				maxNameW = w
			}
		}
		maxNameW = min(maxNameW, max(innerW/3, 12))

		baseHints := renderKeyHintsWrapped(m.theme, "j/k:select  Enter:add provider  Esc:cancel", innerW)
		maxRows := max(innerH-len(topLines)-1-len(baseHints), 2)
		start, end := windowRangeForCursor(m.provAddCursor, total, maxRows)
		badge := tui.FormatScrollBadge(start, maxRows, total)
		footerLines := tui.AttachScrollBadge(m.theme, baseHints, badge, innerW)
		if len(footerLines) != len(baseHints) {
			maxRows = max(innerH-len(topLines)-1-len(footerLines), 2)
			start, end = windowRangeForCursor(m.provAddCursor, total, maxRows)
			footerLines = tui.AttachScrollBadge(m.theme, baseHints, tui.FormatScrollBadge(start, maxRows, total), innerW)
		}

		lines := slices.Clone(topLines)
		for i := start; i < end; i++ {
			marker := "  "
			var rawName, rawURL, authBadge string
			if i < len(presets) {
				p := presets[i]
				rawName = p.Name
				rawURL = p.BaseURL
				authBadge = "API key"
				switch p.Kind {
				case gatewaypreset.KindKeylessLoopback:
					authBadge = "no key needed"
				case gatewaypreset.KindProviderSwitch:
					authBadge = "cloud auth"
				case gatewaypreset.KindStaticKey:
				}
			} else {
				rawName = "Custom Endpoint"
				rawURL = "any OpenAI or Anthropic URL"
				authBadge = "custom URL"
			}
			nameDisp := tui.Truncate(rawName, maxNameW)
			namePad := strings.Repeat(" ", max(maxNameW-lipgloss.Width(nameDisp), 0))
			nameRender := m.theme.Text.Render(nameDisp)
			if i == m.provAddCursor {
				marker = tui.CursorGlyph
				nameRender = m.theme.Cursor.Render(nameDisp)
			}
			urlBudget := max(innerW-2-maxNameW-2-lipgloss.Width(authBadge)-2, 0)
			urlPart := ""
			if urlBudget >= 10 && rawURL != "" {
				urlPart = "  " + m.theme.Muted.Render(tui.MiddleEllipsizePath(rawURL, urlBudget))
			}
			badgePart := m.theme.Muted.Render(authBadge)
			if authBadge == "no key needed" && !m.theme.NoColor {
				badgePart = m.theme.StatusOK.Render(authBadge)
			}
			row := joinLR(marker+nameRender+namePad+urlPart, badgePart, innerW)
			if zone.DefaultManager != nil {
				row = zone.Mark(fmt.Sprintf("ap-row-%d", i), row)
			}
			lines = append(lines, row)
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, footerLines...)
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)

	case modalTokenInput:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(min(termW, 76), min(termH, 15))
		pinned := fmt.Sprintf("%s › %s:%s", nonEmpty(m.tokenProfile, m.activeProfile), nonEmpty(m.tokenStore, "default"), m.tokenKey)
		btnStage := m.theme.KeyBadge.Render("[Stage Key (Enter)]")
		btnCancel := m.theme.Muted.Render("[Cancel (Esc)]")
		if m.theme.NoColor {
			btnStage = "[Stage Key (Enter)]"
			btnCancel = "[Cancel (Esc)]"
		}
		if zone.DefaultManager != nil {
			btnStage = zone.Mark("tok-stage", btnStage)
			btnCancel = zone.Mark("tok-cancel", btnCancel)
		}
		var lines []string
		lines = append(lines, joinLR(m.theme.Title.Render("Set API Key"), m.theme.PillAccent.Render(tui.MiddleEllipsizePath(pinned, max(innerW-14, 16))), innerW))
		lines = appendWrappedMuted(lines, m.theme, "Encrypted on save into your age vault (never written in plain text).", innerW)
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, fitInputView(m.tokenInput, innerW))
		if m.modalErr != "" {
			lines = append(lines, strings.Split(tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.modalErr}.Render(m.theme, innerW), "\n")...)
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		btns := btnStage + " " + btnCancel
		hintW := max(innerW-lipgloss.Width(btns)-2, 0)
		if hintW >= 16 {
			lines = append(lines, joinLR(m.theme.Muted.Render("Cleared on cancel"), btns, innerW))
		} else {
			lines = append(lines, tui.Truncate(btns, innerW))
		}
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)

	case modalNewPreset:
		boxW, boxH, innerW, innerH, useBorder, padX := tui.ModalFrameDims(min(termW, 68), min(termH, 14))
		title := "Create Isolation Preset"
		sub := "Shared template name selectable by any profile:"
		hint := "Enter:create preset  Esc:cancel"
		if m.presetRenameTarget != "" {
			title = "Rename Isolation Preset › " + m.presetRenameTarget
			sub = "Profiles using this preset will automatically reference the new name:"
			hint = "Enter:rename preset  Esc:cancel"
		}
		var lines []string
		lines = append(lines, joinLR(m.theme.Title.Render(title), m.theme.KeyBadge.Render("Esc"), innerW))
		lines = appendWrappedMuted(lines, m.theme, sub, innerW)
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		kvCopy := m.kvInput
		kvCopy.HideHints = true
		kvCopy.SetWidth(innerW)
		lines = append(lines, strings.Split(kvCopy.View(innerW), "\n")...)
		if m.modalErr != "" {
			lines = append(lines, strings.Split(tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.modalErr}.Render(m.theme, innerW), "\n")...)
		}
		lines = append(lines, tui.RenderDivider(m.theme, innerW))
		lines = append(lines, renderKeyHintsWrapped(m.theme, hint, innerW)...)
		return renderFitModalBox(lines, boxW, boxH, innerW, innerH, useBorder, padX, m.theme)
	}
	return ""
}

func windowRangeForCursor(cursor, total, visH int) (start, end int) {
	if total <= 0 || visH <= 0 {
		return 0, 0
	}
	if total <= visH {
		return 0, total
	}
	if cursor >= visH {
		start = cursor - visH + 1
	}
	start = min(max(start, 0), max(total-visH, 0))
	end = min(start+visH, total)
	return start, end
}

func renderFitModalBox(lines []string, boxW, maxBoxH, innerW, innerH int, useBorder bool, padX int, theme tui.Theme) string {
	joined := strings.Join(lines, "\n")
	raw := strings.Split(strings.ReplaceAll(joined, "\r\n", "\n"), "\n")
	fitH := min(max(len(raw), 1), innerH)
	borderH := 0
	if useBorder {
		borderH = 2
	}
	fitBoxH := min(maxBoxH, fitH+borderH)
	return renderModalBox(clampLines(joined, innerW, fitH), boxW, fitBoxH, useBorder, padX, theme)
}

func splitCSV(raw string) []string {
	var out []string
	for _, part := range strings.Split(raw, ",") {
		t := strings.TrimSpace(part)
		if t != "" && !slices.Contains(out, t) {
			out = append(out, t)
		}
	}
	return out
}

func defaultGatewaySecretKey(name string) string {
	return strings.ToUpper(strings.ReplaceAll(name, "-", "_")) + "_API_KEY"
}

func nextUniqueName(existing map[string]config.GatewayConfig, base string) string {
	if _, exists := existing[base]; !exists {
		return base
	}
	for i := 2; ; i++ {
		cand := fmt.Sprintf("%s-%d", base, i)
		if _, exists := existing[cand]; !exists {
			return cand
		}
	}
}

func (m Model) filteredProfiles() []string {
	cfg := m.state.draftConfig()
	if cfg == nil {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(m.profFilter.Value()))
	names := sortedMapKeys(cfg.Contexts)
	if q == "" {
		return names
	}
	var out []string
	for _, n := range names {
		ctx := cfg.Contexts[n]
		if strings.Contains(strings.ToLower(n), q) || strings.Contains(strings.ToLower(ctx.Agent), q) {
			out = append(out, n)
		}
	}
	return out
}
