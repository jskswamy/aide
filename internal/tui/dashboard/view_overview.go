package dashboard

import (
	"fmt"
	"os/exec"
	"slices"
	"strings"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
	aidectx "github.com/jskswamy/aide/internal/context"
	"github.com/jskswamy/aide/internal/doctor"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/secrets"
	"github.com/jskswamy/aide/internal/tui"
	zone "github.com/lrstanley/bubblezone/v2"
)

type profileHealthIssue struct {
	msg      string
	fixRoute Route
	target   string
}

type overviewRow struct {
	label      string
	value      string
	valueStyle *lipgloss.Style
	chips      []string
	rules      []string
	route      Route
	clickZone  string
}

type overviewModel struct {
	state           *dashboardState
	theme           tui.Theme
	cursor          int
	hideCursor      bool
	scroll          scrollState
	lastProfile     string
	launchText      string
	zonePrefix      string
	width           int
	height          int
	lastDocRep      *doctor.Report
	cachedProfile   string
	cachedIssues    []profileHealthIssue
	cachedKeyStates map[string]providerKeyStatus
}

func newOverviewModel(state *dashboardState, theme tui.Theme) overviewModel {
	return overviewModel{
		state:      state,
		theme:      theme,
		zonePrefix: "ovr-",
		width:      76,
		height:     18,
	}
}

func (m *overviewModel) SetSize(w, h int) {
	m.width = max(w, 16)
	m.height = max(h, 4)
}

func (m *overviewModel) SyncFromState(activeProfile string) {
	m.SyncWithDoctor(activeProfile, m.lastDocRep)
}

func (m *overviewModel) SyncWithDoctor(activeProfile string, docRep *doctor.Report) {
	if m.lastProfile != "" && activeProfile != m.lastProfile {
		m.launchText = ""
		m.scroll.reset()
	}
	m.lastProfile = activeProfile
	m.lastDocRep = docRep
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor > 5 {
		m.cursor = 5
	}
	m.cachedProfile = activeProfile
	m.cachedIssues = computeProfileHealth(m.state, activeProfile, docRep)
	m.cachedKeyStates = computeProfileKeyStates(m.state, activeProfile)
}

func computeProfileKeyStates(state *dashboardState, profName string) map[string]providerKeyStatus {
	cfg := state.draftConfig()
	if cfg == nil || profName == "" {
		return nil
	}
	ctx, ok := cfg.Contexts[profName]
	if !ok || len(ctx.Gateways) == 0 {
		return nil
	}
	out := make(map[string]providerKeyStatus, len(ctx.Gateways))
	for name, gw := range ctx.Gateways {
		out[name] = providerKeyState(state, gw)
	}
	return out
}

func computeProfileHealth(state *dashboardState, profName string, docRep *doctor.Report) []profileHealthIssue {
	var issues []profileHealthIssue
	cfg := state.draftConfig()
	if cfg == nil || profName == "" {
		return nil
	}
	ctx, ok := cfg.Contexts[profName]
	if !ok {
		return nil
	}

	seen := make(map[string]bool)
	addUnique := func(issue profileHealthIssue) {
		key := string(issue.fixRoute) + "|" + issue.target + "|" + strings.ToLower(strings.TrimSpace(issue.msg))
		if seen[key] {
			return
		}
		seen[key] = true
		issues = append(issues, issue)
	}

	// When Doctor already evaluated the clean disk config, reuse its findings
	// for agent/sandbox/credential checks instead of emitting duplicate issues.
	useDocBaseline := docRep != nil && (state == nil || state.stage == nil || !state.stage.Dirty())
	docHasAgent := false
	docHasSandbox := false
	docHasCred := make(map[string]bool)
	if useDocBaseline {
		for _, f := range docRep.Findings {
			if f.Profile != "" && f.Profile != profName {
				continue
			}
			switch f.ID {
			case "config.unknown-agent", "agent.not-found":
				docHasAgent = true
			case "config.agent-not-on-path":
				if ctx.Agent != "" && f.Subject == ctx.Agent {
					docHasAgent = true
				}
			case "config.sandbox-ref-invalid", "sandbox.resolve-failed":
				docHasSandbox = true
			case "credential.key-missing", "credential.store-missing":
				if f.Subject != "" {
					docHasCred[f.Subject] = true
				}
			}
		}
	}

	// 1. Unknown or missing agent binary.
	if !docHasAgent && ctx.Agent != "" && len(cfg.Agents) > 0 {
		if def, exists := cfg.Agents[ctx.Agent]; !exists {
			addUnique(profileHealthIssue{
				msg:      fmt.Sprintf("Profile %q references unknown agent %q", profName, ctx.Agent),
				fixRoute: RouteProfileGeneral,
			})
		} else {
			bin := nonEmpty(def.Binary, ctx.Agent)
			lookPath := exec.LookPath
			if state != nil && state.deps.LookPath != nil {
				lookPath = state.deps.LookPath
			}
			if _, err := lookPath(bin); err != nil {
				addUnique(profileHealthIssue{
					msg:      fmt.Sprintf("Agent %q binary %q not found on PATH", ctx.Agent, bin),
					fixRoute: RouteProfileGeneral,
				})
			}
		}
	}

	// 2. Missing keys or missing required tools on configured AI Providers.
	for _, gwName := range sortedMapKeys(ctx.Gateways) {
		gw := ctx.Gateways[gwName]
		if sw := gw.SwitchSpec(); sw != nil && sw.Capability != "" {
			if !slices.Contains(ctx.Capabilities, sw.Capability) {
				addUnique(profileHealthIssue{
					msg:      fmt.Sprintf("%q requires the %q tool enabled", gwName, sw.Capability),
					fixRoute: RouteProfileProviders,
					target:   gwName,
				})
			}
			continue
		}
		if !docHasCred[gwName] && !gw.NoAuth && gw.Store != "" && gw.Key != "" {
			if st := providerKeyState(state, gw); st == keyStateMissing {
				addUnique(profileHealthIssue{
					msg:      fmt.Sprintf("API key missing for %q (%s:%s)", gwName, gw.Store, gw.Key),
					fixRoute: RouteProfileProviders,
					target:   gwName,
				})
			}
		}
	}

	// 3. Sandbox preset exists if referenced.
	if !docHasSandbox && ctx.Sandbox != nil && ctx.Sandbox.ProfileName != "" && ctx.Sandbox.ProfileName != "default" && ctx.Sandbox.ProfileName != "none" {
		if _, exists := cfg.Sandboxes[ctx.Sandbox.ProfileName]; !exists {
			addUnique(profileHealthIssue{
				msg:      fmt.Sprintf("Isolation preset %q is not defined", ctx.Sandbox.ProfileName),
				fixRoute: RouteProfileAccess,
			})
		}
	}

	// 4. Pre-save validation errors scoped to this profile so Overview matches Review & Save.
	if state != nil && state.stage != nil && !state.isReadOnly() {
		deps := StageValidateDeps{
			HomeDir:            state.homeDir,
			ConfigDir:          state.configDir,
			ProjectRoot:        state.projectRoot,
			DiscoverAgeKey:     state.deps.DiscoverAgeKey,
			DiscoverRecipients: effectiveDiscoverRecipients(state.deps),
		}
		profileEntity := "profiles." + profName
		profileSandbox := ""
		if ctx.Sandbox != nil && ctx.Sandbox.ProfileName != "" && ctx.Sandbox.ProfileName != "default" && ctx.Sandbox.ProfileName != "none" {
			profileSandbox = "sandboxes." + ctx.Sandbox.ProfileName
		}
		valErrs := state.stage.Validate(deps)
		for _, ve := range valErrs {
			if !validationErrorAppliesToProfile(ve, profName, profileEntity, profileSandbox, ctx) {
				continue
			}
			if skipDuplicateProfileValidationError(ve, profileEntity, valErrs) {
				continue
			}
			if docHasAgent && (ve.Field == "agent" || strings.Contains(ve.Message, "unknown agent")) {
				continue
			}
			if docHasSandbox && (ve.Field == "sandbox" || strings.HasPrefix(ve.Entity, "sandboxes.")) {
				continue
			}
			if len(docHasCred) > 0 && strings.HasPrefix(ve.Entity, "secrets.") {
				continue
			}
			addUnique(profileHealthIssue{
				msg:      ve.Error(),
				fixRoute: routeForValidationError(ve),
			})
		}
	}

	// 5. Incorporate loaded Doctor findings scoped to this profile.
	if docRep != nil {
		for _, f := range docRep.Findings {
			if f.Profile != "" && f.Profile != profName {
				continue
			}
			if f.ID == "config.agent-not-on-path" && (ctx.Agent == "" || f.Subject != ctx.Agent) {
				continue
			}
			if r, has := RouteForDoctorFinding(f.ID); has {
				addUnique(profileHealthIssue{
					msg:      f.Message,
					fixRoute: r,
					target:   f.Subject,
				})
			}
		}
	}

	return issues
}

func validationErrorAppliesToProfile(ve ValidationError, profName, profileEntity, profileSandbox string, ctx config.Context) bool {
	if ve.Entity == profileEntity {
		return true
	}
	if profileSandbox != "" && ve.Entity == profileSandbox {
		return true
	}
	if strings.HasPrefix(ve.Entity, "capabilities.") {
		capName := strings.TrimPrefix(ve.Entity, "capabilities.")
		return slices.Contains(ctx.Capabilities, capName)
	}
	if ve.Entity == "config" {
		if strings.Contains(ve.Message, "profiles."+profName+":") ||
			strings.Contains(ve.Message, "contexts."+profName+":") ||
			strings.Contains(ve.Message, fmt.Sprintf("profile %q", profName)) {
			return true
		}
		if ve.Field == "default_profile" {
			return true
		}
	}
	if strings.HasPrefix(ve.Entity, "secrets.") {
		storeName := strings.TrimPrefix(ve.Entity, "secrets.")
		for _, gw := range ctx.Gateways {
			if !gw.NoAuth && gw.SwitchSpec() == nil && gw.Store == storeName && gw.Key != "" {
				return true
			}
		}
	}
	return false
}

func skipDuplicateProfileValidationError(ve ValidationError, profileEntity string, all []ValidationError) bool {
	if ve.Entity == profileEntity && ve.Field == "sandbox" && strings.Contains(ve.Message, "not found") {
		return true
	}
	if ve.Entity == "config" && strings.Contains(ve.Message, profileEntity+": gateways.") {
		for _, other := range all {
			if other.Entity == profileEntity && other.Field == "gateways" {
				return true
			}
		}
	}
	return false
}

func routeForValidationError(ve ValidationError) Route {
	switch {
	case strings.HasPrefix(ve.Field, "sandbox"), strings.HasPrefix(ve.Entity, "sandboxes."):
		return RouteProfileAccess
	case ve.Field == "capabilities", strings.HasPrefix(ve.Entity, "capabilities."):
		return RouteProfileTools
	case strings.HasPrefix(ve.Field, "gateway"),
		strings.HasPrefix(ve.Entity, "secrets."),
		strings.Contains(ve.Message, "gateways."):
		return RouteProfileProviders
	default:
		return RouteProfileGeneral
	}
}

func (m overviewModel) buildRows(activeProfile string) ([]overviewRow, []profileHealthIssue) {
	cfg := m.state.draftConfig()
	if cfg == nil {
		return nil, nil
	}
	ctx, ok := cfg.Contexts[activeProfile]
	if !ok {
		return nil, nil
	}
	var issues []profileHealthIssue
	if m.cachedProfile == activeProfile {
		issues = m.cachedIssues
	}

	healthVal := "Everything looks good"
	healthStyle := m.theme.StatusOK
	if len(issues) > 0 {
		healthVal = fmt.Sprintf("%d item(s) need attention", len(issues))
		healthStyle = m.theme.StatusErr
	}
	var healthStylePtr *lipgloss.Style
	if !m.theme.NoColor {
		healthStylePtr = &healthStyle
	}

	dirDisplay := nonEmpty(ctx.Profile, "(default)")
	if config.IsDefaultProfile(activeProfile) && ctx.Profile == "" {
		dirDisplay = "built-in default"
	}
	agentVal := fmt.Sprintf("%s · %s", nonEmpty(ctx.Agent, "unset"), dirDisplay)

	ruleParts := make([]string, 0, len(ctx.Match))
	for _, r := range ctx.Match {
		if r.Remote != "" {
			ruleLabel := r.Remote
			if r.RemoteName != "" && r.RemoteName != "origin" {
				ruleLabel += " (" + r.RemoteName + ")"
			}
			ruleParts = append(ruleParts, ruleLabel)
		} else {
			ruleParts = append(ruleParts, fsutil.Tilde(r.Path, m.state.homeDir))
		}
	}
	rulesVal := nonEmpty(strings.Join(ruleParts, ", "), "none")

	provVal := "Direct (native login)"
	harnessName := cfg.HarnessOf(ctx.Agent)
	if activeGW := ctx.GatewayChoice[harnessName]; activeGW != "" {
		if _, exists := ctx.Gateways[activeGW]; exists {
			provVal = fmt.Sprintf("%s (%s)", activeGW, providerKeyStateLabel(m.cachedKeyStates[activeGW]))
		}
	} else if len(ctx.Gateways) > 0 {
		provVal = fmt.Sprintf("%d configured (none selected active)", len(ctx.Gateways))
	}

	toolChips := renderOverviewToolChipList(m.theme, cfg, ctx.Capabilities)
	toolsVal := "none"
	if len(toolChips) > 0 {
		toolsVal = strings.Join(toolChips, " ")
	}

	isoMode, isoPol := resolvedProfilePolicy(cfg, ctx)
	folderCnt := 0
	envCnt := 0
	if isoPol != nil {
		folderCnt = len(isoPol.Readable) + len(isoPol.ReadableExtra) + len(isoPol.Writable) + len(isoPol.WritableExtra) + len(isoPol.Denied) + len(isoPol.DeniedExtra)
		envCnt = len(isoPol.EnvAllow) + len(isoPol.EnvDeny)
	}
	accessVal := fmt.Sprintf("%s · %d folder rule(s) · %d env rule(s)", isoMode, folderCnt, envCnt)

	rows := []overviewRow{
		{label: "Health & Setup", value: healthVal, valueStyle: healthStylePtr, route: RouteSystemHealth, clickZone: m.zonePrefix + "row-0"},
		{label: "AI Agent & Settings Folder", value: agentVal, route: RouteProfileGeneral, clickZone: m.zonePrefix + "row-1"},
		{label: "Auto-Switch Rules", value: rulesVal, rules: ruleParts, route: RouteProfileGeneral, clickZone: m.zonePrefix + "row-2"},
		{label: "Active AI Provider", value: provVal, route: RouteProfileProviders, clickZone: m.zonePrefix + "row-3"},
		{label: fmt.Sprintf("Tools & Integrations (%d)", len(ctx.Capabilities)), value: toolsVal, chips: toolChips, route: RouteProfileTools, clickZone: m.zonePrefix + "row-4"},
		{label: "Access & Isolation", value: accessVal, route: RouteProfileAccess, clickZone: m.zonePrefix + "row-5"},
	}
	return rows, issues
}

func renderOverviewToolChipList(theme tui.Theme, cfg *config.Config, caps []string) []string {
	if len(caps) == 0 {
		return nil
	}
	merged := capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
	parts := make([]string, 0, len(caps))
	for _, name := range caps {
		c, ok := merged[name]
		_, isCustom := cfg.Capabilities[name]
		if !ok {
			parts = append(parts, "["+name+"]")
			continue
		}
		if theme.NoColor {
			if capability.IsHighAccess(c, isCustom) {
				parts = append(parts, name+"[HIGH]")
			} else {
				parts = append(parts, name)
			}
			continue
		}
		if capability.IsHighAccess(c, isCustom) {
			parts = append(parts, theme.StatusErr.Render("["+name+"]"))
		} else {
			parts = append(parts, theme.StatusOK.Render("["+name+"]"))
		}
	}
	return parts
}

type providerKeyStatus int

const (
	keyStateNone providerKeyStatus = iota
	keyStateSaved
	keyStateMissing
	keyStateStaged
	keyStateCloud
)

func providerKeyState(state *dashboardState, gw config.GatewayConfig) providerKeyStatus {
	if gw.SwitchSpec() != nil {
		return keyStateCloud
	}
	if gw.NoAuth || gw.Store == "" || gw.Key == "" {
		return keyStateNone
	}
	if state != nil && state.stage != nil && state.stage.HasPendingSecret(gw.Store, gw.Key) {
		return keyStateStaged
	}
	if state != nil && state.configDir != "" {
		if storePath, err := safeSecretStorePath(state.configDir, gw.Store); err == nil {
			if names, known := secrets.KeyNames(storePath); known && slices.Contains(names, gw.Key) {
				return keyStateSaved
			}
		}
	}
	return keyStateMissing
}

func providerKeyStateLabel(st providerKeyStatus) string {
	switch st {
	case keyStateSaved:
		return "key saved"
	case keyStateStaged:
		return "key staged"
	case keyStateMissing:
		return "key missing"
	case keyStateCloud:
		return "cloud auth"
	case keyStateNone:
		return "no key needed"
	default:
		return "unknown"
	}
}

func (m *overviewModel) runTestLaunch(activeProfile string, issues []profileHealthIssue) {
	cfg := m.state.draftConfig()
	if cfg == nil {
		return
	}
	issueSuffix := ""
	if len(issues) > 0 {
		issueSuffix = fmt.Sprintf(" — ! %d item(s) need attention (press f to fix)", len(issues))
	}
	rc, err := aidectx.Resolve(cfg, m.state.cwd, aidectx.GitRemotes(m.state.cwd))
	dirLabel := fsutil.Tilde(m.state.cwd, m.state.homeDir)
	if err != nil {
		m.launchText = fmt.Sprintf("Launch cmd: aide --profile %s (current folder %s: %v)%s", activeProfile, dirLabel, err, issueSuffix)
		return
	}
	if rc.Name == activeProfile {
		m.launchText = fmt.Sprintf("Ready: aide --profile %s (auto-matches %s via %s)%s", activeProfile, dirLabel, rc.MatchReason, issueSuffix)
		return
	}
	m.launchText = fmt.Sprintf("Ready: aide --profile %s (note: %s currently auto-matches %q)%s", activeProfile, dirLabel, rc.Name, issueSuffix)
}

func (m overviewModel) Update(msg tea.Msg, activeProfile string, docRep *doctor.Report) (overviewModel, tea.Cmd) {
	if m.cachedProfile != activeProfile || (docRep != nil && m.lastDocRep != docRep) {
		m.SyncWithDoctor(activeProfile, docRep)
	}
	rows, issues := m.buildRows(activeProfile)
	if m.cursor >= len(rows) && len(rows) > 0 {
		m.cursor = len(rows) - 1
	}

	if mw, ok := msg.(tea.MouseWheelMsg); ok {
		_, scrollBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
		total, _, _, _ := measureBlocks(scrollBlocks)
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
		if !isClick || mc.Button != tea.MouseLeft || zone.DefaultManager == nil {
			return m, nil
		}
		if zone.Get(m.zonePrefix + "launch").InBounds(mm) {
			m.runTestLaunch(activeProfile, issues)
			return m, nil
		}
		if len(issues) > 0 && zone.Get(m.zonePrefix+"fix").InBounds(mm) {
			return m, func() tea.Msg {
				return navigateRouteMsg{route: issues[0].fixRoute, focus: FocusCanvas}
			}
		}
		for i, r := range rows {
			if zone.Get(r.clickZone).InBounds(mm) {
				m.cursor = i
				m.scroll.follow()
				target := r.route
				return m, func() tea.Msg {
					return navigateRouteMsg{route: target, focus: FocusCanvas}
				}
			}
		}
		if zone.Get(m.zonePrefix + "qa-profile").InBounds(mm) {
			return m, func() tea.Msg { return openModalRequestMsg{kind: modalProfileSwitcher} }
		}
		if zone.Get(m.zonePrefix + "qa-tools").InBounds(mm) {
			return m, func() tea.Msg { return navigateRouteMsg{route: RouteProfileTools, focus: FocusCanvas} }
		}
		if zone.Get(m.zonePrefix + "qa-access").InBounds(mm) {
			return m, func() tea.Msg { return navigateRouteMsg{route: RouteProfileAccess, focus: FocusCanvas} }
		}
		if zone.Get(m.zonePrefix + "qa-save").InBounds(mm) {
			return m, func() tea.Msg { return openReviewModalMsg{} }
		}
		return m, nil
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		return m, nil
	}
	switch km.String() {
	case "j", "down":
		if len(rows) > 0 {
			m.cursor = (m.cursor + 1) % len(rows)
			_, scrollBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
			m.scroll.syncCursor(scrollBlocks, visH)
		}
	case "k", "up":
		if len(rows) > 0 {
			m.cursor = (m.cursor - 1 + len(rows)) % len(rows)
			_, scrollBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
			m.scroll.syncCursor(scrollBlocks, visH)
		}
	case "pgup", "ctrl+u":
		_, scrollBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
		total, _, _, _ := measureBlocks(scrollBlocks)
		m.scroll.scrollBy(-max(visH/2, 2), total, visH)
	case "pgdown", "ctrl+d":
		_, scrollBlocks, visH := m.layoutParts(activeProfile, m.width, m.height)
		total, _, _, _ := measureBlocks(scrollBlocks)
		m.scroll.scrollBy(max(visH/2, 2), total, visH)
	case "enter":
		if m.cursor >= 0 && m.cursor < len(rows) {
			target := rows[m.cursor].route
			return m, func() tea.Msg {
				return navigateRouteMsg{route: target, focus: FocusCanvas}
			}
		}
	case "i":
		return m, func() tea.Msg {
			return navigateRouteMsg{route: RouteProfileTools, focus: FocusCanvas}
		}
	case "a":
		return m, func() tea.Msg {
			return navigateRouteMsg{route: RouteProfileAccess, focus: FocusCanvas}
		}
	case "f":
		if len(issues) > 0 {
			target := issues[0].fixRoute
			return m, func() tea.Msg {
				return navigateRouteMsg{route: target, focus: FocusCanvas}
			}
		}
	case "R", "t":
		m.runTestLaunch(activeProfile, issues)
	}
	return m, nil
}

const overviewHints = "?:ask agent  Enter:open  i:tools  a:access  R:dry-run  f:fix  PgUp/PgDn:scroll"

func (m overviewModel) topHeaderBlocks(maxW, maxH int, activeProfile string, issues []profileHealthIssue) []bodyBlock {
	var top []bodyBlock
	top = append(top, bodyBlock{lines: renderHeadingBar(m.theme, "Overview › "+activeProfile, maxW)})

	askBtn := m.theme.StatusInfo.Render("[? Ask Agent]")
	if m.theme.NoColor {
		askBtn = "[? Ask Agent]"
	}
	launchBtn := m.theme.StatusInfo.Render("[▶ Test / Launch]")
	if m.theme.NoColor {
		launchBtn = "[> Test / Launch]"
	}
	actions := askBtn + "  " + launchBtn
	if zone.DefaultManager != nil {
		askBtn = zone.Mark("spa-ask-agent", askBtn)
		launchBtn = zone.Mark(m.zonePrefix+"launch", launchBtn)
		actions = askBtn + "  " + launchBtn
	}
	sub := "Summary for " + activeProfile + ". Press ? to configure with agent, or Enter on any row."
	if lipgloss.Width(sub)+2+lipgloss.Width(actions) <= maxW {
		top = append(top, bodyBlock{lines: []string{joinLR(m.theme.Muted.Render(sub), actions, maxW)}})
	} else {
		for _, wl := range wrapPathOrText(sub, maxW, maxW) {
			top = append(top, bodyBlock{lines: []string{m.theme.Muted.Render(wl)}})
		}
		top = append(top, bodyBlock{lines: []string{actions}})
	}

	if len(issues) > 0 {
		fixBtn := m.theme.StatusErr.Render("[Fix (f) →]")
		if m.theme.NoColor {
			fixBtn = "[Fix (f) ->]"
		}
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: issues[0].msg}.Render(m.theme, max(maxW-14, 12))
		bLines := strings.Split(b, "\n")
		if len(bLines) == 1 && lipgloss.Width(bLines[0])+2+lipgloss.Width(fixBtn) <= maxW {
			if zone.DefaultManager != nil {
				fixBtn = zone.Mark(m.zonePrefix+"fix", fixBtn)
			}
			top = append(top, bodyBlock{lines: []string{joinLR(bLines[0], fixBtn, maxW)}})
		} else {
			fullB := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: issues[0].msg}.Render(m.theme, maxW)
			top = append(top, bodyBlock{lines: strings.Split(fullB, "\n")})
			top = append(top, bodyBlock{lines: []string{fixBtn}, zoneID: m.zonePrefix + "fix"})
		}
	}
	if m.launchText != "" {
		lvl := tui.BannerInfo
		pfx := "i"
		if strings.Contains(m.launchText, "need attention") {
			lvl = tui.BannerWarn
			pfx = "!"
		}
		b := tui.Banner{Level: lvl, Prefix: pfx, Message: m.launchText}.Render(m.theme, maxW)
		top = append(top, bodyBlock{lines: strings.Split(b, "\n")})
	}
	if maxH >= 26 {
		top = append(top, bodyBlock{lines: []string{""}})
	}
	return top
}

func (m overviewModel) renderSummaryRowBlocks(rows []overviewRow, w int) []bodyBlock {
	maxLabelW := 0
	for _, r := range rows {
		if lw := lipgloss.Width("  " + r.label); lw > maxLabelW {
			maxLabelW = lw
		}
	}
	aligned := w >= maxLabelW+24
	blocks := make([]bodyBlock, 0, len(rows))
	for i, r := range rows {
		isCursor := !m.hideCursor && i == m.cursor
		marker := "  "
		lblStyle := m.theme.Muted
		if isCursor {
			marker = "▸ "
			lblStyle = m.theme.Cursor
		}
		var rLines []string
		if aligned {
			lbl := lblStyle.Render(padRightTruncate(marker+r.label, maxLabelW))
			indent := strings.Repeat(" ", maxLabelW+2)
			valW := max(w-maxLabelW-2, 8)
			switch {
			case len(r.chips) > 0:
				rLines = wrapStyledTokens(lbl+"  ", r.chips, " ", indent, w)
			case len(r.rules) > 0:
				ruleLines := wrapStyledTokens("", packRuleTokens(r.rules, valW, m.theme), " ", "", valW)
				if len(ruleLines) == 0 {
					ruleLines = []string{""}
				}
				for wi, wl := range ruleLines {
					if wi == 0 {
						rLines = append(rLines, lbl+"  "+wl)
					} else {
						rLines = append(rLines, indent+wl)
					}
				}
			default:
				vs := m.theme.Text
				if r.valueStyle != nil {
					vs = *r.valueStyle
				}
				wrapped := wrapPathOrText(r.value, valW, valW)
				if len(wrapped) == 0 {
					wrapped = []string{""}
				}
				for wi, wl := range wrapped {
					if wi == 0 {
						rLines = append(rLines, lbl+"  "+vs.Render(wl))
					} else {
						rLines = append(rLines, indent+vs.Render(wl))
					}
				}
			}
		} else {
			for li, ll := range wrapPathOrText(r.label, max(w-2, 4), max(w-2, 4)) {
				p := "  "
				if li == 0 {
					p = marker
				}
				rLines = append(rLines, lblStyle.Render(p+ll))
			}
			indent := "    "
			if w <= 16 {
				indent = "  "
			}
			valW := max(w-lipgloss.Width(indent), 4)
			switch {
			case len(r.chips) > 0:
				rLines = append(rLines, wrapStyledTokens(indent, r.chips, " ", indent, w)...)
			case len(r.rules) > 0:
				for _, wl := range wrapStyledTokens("", packRuleTokens(r.rules, valW, m.theme), " ", "", valW) {
					rLines = append(rLines, indent+wl)
				}
			default:
				vs := m.theme.Text
				if r.valueStyle != nil {
					vs = *r.valueStyle
				}
				for _, wl := range wrapPathOrText(r.value, valW, valW) {
					rLines = append(rLines, indent+vs.Render(wl))
				}
			}
		}
		blocks = append(blocks, bodyBlock{
			lines:    rLines,
			zoneID:   r.clickZone,
			selected: isCursor,
		})
	}
	return blocks
}

func (m overviewModel) quickActionButtons() []struct {
	id    string
	label string
} {
	return []struct {
		id    string
		label string
	}{
		{"qa-profile", "[Profile (p)]"},
		{"qa-tools", "[Tools (i)]"},
		{"qa-access", "[Access (a)]"},
		{"qa-save", "[Save (w)]"},
	}
}

func (m overviewModel) layoutParts(activeProfile string, width, height int) (top []bodyBlock, scroll []bodyBlock, visH int) {
	maxW := max(width, 16)
	maxH := max(height, 4)
	rows, issues := m.buildRows(activeProfile)
	top = m.topHeaderBlocks(maxW, maxH, activeProfile, issues)
	footerH := len(renderKeyHintsWrapped(m.theme, overviewHints, maxW))

	topH := 0
	for _, tb := range top {
		topH += len(tb.lines)
	}
	availH := max(maxH-topH-footerH, 3)

	scroll = append(scroll, bodyBlock{lines: renderSubheadingBar(m.theme, "Profile Summary", maxW)})
	scroll = append(scroll, m.renderSummaryRowBlocks(rows, maxW)...)
	scroll = append(scroll, bodyBlock{lines: []string{""}})
	var qaLines []string
	qaLines = append(qaLines, renderSubheadingBar(m.theme, "Quick Actions", maxW)...)
	var qaBtns []string
	for _, qb := range m.quickActionButtons() {
		btn := m.theme.KeyBadge.Render(qb.label)
		if m.theme.NoColor {
			btn = qb.label
		}
		if lipgloss.Width(btn) <= maxW {
			if zone.DefaultManager != nil {
				btn = zone.Mark(m.zonePrefix+qb.id, btn)
			}
			qaBtns = append(qaBtns, btn)
		} else {
			if len(qaBtns) > 0 {
				qaLines = append(qaLines, wrapButtons(qaBtns, "  ", maxW)...)
				qaBtns = nil
			}
			wrapped := wrapPathOrText(qb.label, maxW, maxW)
			styled := make([]string, len(wrapped))
			for i, wl := range wrapped {
				if m.theme.NoColor {
					styled[i] = wl
				} else {
					styled[i] = m.theme.KeyBadge.Render(wl)
				}
			}
			if len(qaLines) > 0 {
				scroll = append(scroll, bodyBlock{lines: qaLines})
				qaLines = nil
			}
			scroll = append(scroll, bodyBlock{lines: styled, zoneID: m.zonePrefix + qb.id})
		}
	}
	qaLines = append(qaLines, wrapButtons(qaBtns, "  ", maxW)...)
	if len(qaLines) > 0 {
		scroll = append(scroll, bodyBlock{lines: qaLines})
	}
	return top, scroll, availH
}

func (m overviewModel) View(width, height int, activeProfile string, _ *doctor.Report) string {
	maxW := max(width, 16)
	maxH := max(height, 4)
	cfg := m.state.draftConfig()
	if cfg == nil {
		return m.theme.Muted.Render("(configuration not loaded)")
	}
	top, scroll, _ := m.layoutParts(activeProfile, maxW, maxH)
	return renderScrollableFrame(top, scroll, overviewHints, m.scroll, maxW, maxH, m.theme)
}

func packRuleTokens(rules []string, maxW int, theme tui.Theme) []string {
	var toks []string
	for ri, rule := range rules {
		tok := rule
		if ri < len(rules)-1 {
			tok += ","
		}
		for _, wl := range wrapPathOrText(tok, maxW, maxW) {
			toks = append(toks, theme.Text.Render(wl))
		}
	}
	return toks
}

func sortedMapKeys[V any](m map[string]V) []string {
	if len(m) == 0 {
		return nil
	}
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

func resolvedProfilePolicy(cfg *config.Config, ctx config.Context) (string, *config.SandboxPolicy) {
	if ctx.Sandbox == nil {
		return "Standard", nil
	}
	if ctx.Sandbox.Disabled || ctx.Sandbox.ProfileName == "none" {
		return "Disabled", nil
	}
	if ctx.Sandbox.ProfileName != "" && ctx.Sandbox.ProfileName != "default" {
		if cfg != nil {
			if pol, ok := cfg.Sandboxes[ctx.Sandbox.ProfileName]; ok {
				cp := pol.Clone()
				return "preset:" + ctx.Sandbox.ProfileName, &cp
			}
		}
		return "preset:" + ctx.Sandbox.ProfileName, nil
	}
	if ctx.Sandbox.Inline != nil {
		return "Custom", ctx.Sandbox.Inline
	}
	return "Standard", nil
}

func padRightTruncate(s string, width int) string {
	t := tui.Truncate(s, width)
	pad := max(width-lipgloss.Width(t), 0)
	return t + strings.Repeat(" ", pad)
}
