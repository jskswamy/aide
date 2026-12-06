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
	"github.com/jskswamy/aide/internal/homepath"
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
	label     string
	value     string
	route     Route
	clickZone string
}

type overviewModel struct {
	state      *dashboardState
	theme      tui.Theme
	cursor     int
	launchText string
	zonePrefix string
	width      int
	height     int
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

func (m *overviewModel) SyncFromState(_ string) {
	if m.cursor < 0 {
		m.cursor = 0
	}
	if m.cursor > 5 {
		m.cursor = 5
	}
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

	// 1. Unknown or missing agent binary.
	if ctx.Agent != "" && len(cfg.Agents) > 0 {
		if def, exists := cfg.Agents[ctx.Agent]; !exists {
			issues = append(issues, profileHealthIssue{
				msg:      fmt.Sprintf("Profile %q references unknown agent %q", profName, ctx.Agent),
				fixRoute: RouteProfileGeneral,
			})
		} else {
			bin := nonEmpty(def.Binary, ctx.Agent)
			if _, err := exec.LookPath(bin); err != nil {
				issues = append(issues, profileHealthIssue{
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
				issues = append(issues, profileHealthIssue{
					msg:      fmt.Sprintf("%q requires the %q tool enabled", gwName, sw.Capability),
					fixRoute: RouteProfileProviders,
					target:   gwName,
				})
			}
			continue
		}
		if !gw.NoAuth && gw.Store != "" && gw.Key != "" {
			if st := providerKeyState(state, gw); st == keyStateMissing {
				issues = append(issues, profileHealthIssue{
					msg:      fmt.Sprintf("API key missing for %q (%s:%s)", gwName, gw.Store, gw.Key),
					fixRoute: RouteProfileProviders,
					target:   gwName,
				})
			}
		}
	}

	// 3. Sandbox preset exists if referenced.
	if ctx.Sandbox != nil && ctx.Sandbox.ProfileName != "" && ctx.Sandbox.ProfileName != "default" && ctx.Sandbox.ProfileName != "none" {
		if _, exists := cfg.Sandboxes[ctx.Sandbox.ProfileName]; !exists {
			issues = append(issues, profileHealthIssue{
				msg:      fmt.Sprintf("Isolation preset %q is not defined", ctx.Sandbox.ProfileName),
				fixRoute: RouteProfileAccess,
			})
		}
	}

	// 4. Incorporate loaded Doctor findings scoped to this profile.
	if docRep != nil {
		for _, f := range docRep.Findings {
			if f.Profile != "" && f.Profile != profName {
				continue
			}
			if r, has := RouteForDoctorFinding(f.ID); has {
				issues = append(issues, profileHealthIssue{
					msg:      f.Message,
					fixRoute: r,
					target:   f.Subject,
				})
			}
		}
	}

	return issues
}

func (m overviewModel) buildRows(activeProfile string, docRep *doctor.Report) ([]overviewRow, []profileHealthIssue) {
	cfg := m.state.draftConfig()
	if cfg == nil {
		return nil, nil
	}
	ctx, ok := cfg.Contexts[activeProfile]
	if !ok {
		return nil, nil
	}
	issues := computeProfileHealth(m.state, activeProfile, docRep)

	healthVal := m.theme.StatusOK.Render("Everything looks good")
	if m.theme.NoColor {
		healthVal = "Everything looks good"
	}
	if len(issues) > 0 {
		msg := fmt.Sprintf("%d item(s) need attention", len(issues))
		if m.theme.NoColor {
			healthVal = msg
		} else {
			healthVal = m.theme.StatusErr.Render(msg)
		}
	}

	dirDisplay := nonEmpty(ctx.Profile, "(default)")
	if config.IsDefaultProfile(activeProfile) && ctx.Profile == "" {
		dirDisplay = "built-in default"
	}
	agentVal := fmt.Sprintf("%s · %s", nonEmpty(ctx.Agent, "unset"), dirDisplay)

	ruleParts := make([]string, 0, len(ctx.Match))
	for _, r := range ctx.Match {
		if r.Remote != "" {
			ruleParts = append(ruleParts, r.Remote)
		} else {
			ruleParts = append(ruleParts, homepath.Tilde(r.Path, m.state.homeDir))
		}
	}
	rulesVal := nonEmpty(strings.Join(ruleParts, ", "), "none")

	provVal := "Direct (native login)"
	harnessName := cfg.HarnessOf(ctx.Agent)
	if activeGW := ctx.GatewayChoice[harnessName]; activeGW != "" {
		if gw, exists := ctx.Gateways[activeGW]; exists {
			provVal = fmt.Sprintf("%s (%s)", activeGW, providerKeyStateLabel(providerKeyState(m.state, gw)))
		}
	} else if len(ctx.Gateways) > 0 {
		provVal = fmt.Sprintf("%d configured (none selected active)", len(ctx.Gateways))
	}

	toolsVal := renderOverviewToolPills(m.theme, cfg, ctx.Capabilities)

	isoMode, isoPol := resolvedProfilePolicy(cfg, ctx)
	folderCnt := 0
	envCnt := 0
	if isoPol != nil {
		folderCnt = len(isoPol.Readable) + len(isoPol.ReadableExtra) + len(isoPol.Writable) + len(isoPol.WritableExtra) + len(isoPol.Denied) + len(isoPol.DeniedExtra)
		envCnt = len(isoPol.EnvAllow) + len(isoPol.EnvDeny)
	}
	accessVal := fmt.Sprintf("%s · %d folder rule(s) · %d env rule(s)", isoMode, folderCnt, envCnt)

	rows := []overviewRow{
		{label: "Health & Setup", value: healthVal, route: RouteSystemHealth, clickZone: m.zonePrefix + "row-0"},
		{label: "AI Agent & Settings Folder", value: agentVal, route: RouteProfileGeneral, clickZone: m.zonePrefix + "row-1"},
		{label: "Auto-Switch Rules", value: rulesVal, route: RouteProfileGeneral, clickZone: m.zonePrefix + "row-2"},
		{label: "Active AI Provider", value: provVal, route: RouteProfileProviders, clickZone: m.zonePrefix + "row-3"},
		{label: fmt.Sprintf("Tools & Integrations (%d)", len(ctx.Capabilities)), value: toolsVal, route: RouteProfileTools, clickZone: m.zonePrefix + "row-4"},
		{label: "Access & Isolation", value: accessVal, route: RouteProfileAccess, clickZone: m.zonePrefix + "row-5"},
	}
	return rows, issues
}

func renderOverviewToolPills(theme tui.Theme, cfg *config.Config, caps []string) string {
	if len(caps) == 0 {
		return "none"
	}
	merged := capability.MergedRegistry(capability.FromConfigDefs(cfg.Capabilities))
	parts := make([]string, 0, len(caps))
	for _, name := range caps {
		c, ok := merged[name]
		_, isCustom := cfg.Capabilities[name]
		if !ok {
			parts = append(parts, name)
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
	return strings.Join(parts, " ")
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

func (m *overviewModel) runTestLaunch(activeProfile string) {
	cfg := m.state.draftConfig()
	if cfg == nil {
		return
	}
	rc, err := aidectx.Resolve(cfg, m.state.cwd, aidectx.GitRemotes(m.state.cwd))
	dirLabel := homepath.Tilde(m.state.cwd, m.state.homeDir)
	if err != nil {
		m.launchText = fmt.Sprintf("Launch cmd: aide --profile %s (current folder %s: %v)", activeProfile, dirLabel, err)
		return
	}
	if rc.Name == activeProfile {
		m.launchText = fmt.Sprintf("Ready: aide --profile %s (auto-matches %s via %s)", activeProfile, dirLabel, rc.MatchReason)
		return
	}
	m.launchText = fmt.Sprintf("Ready: aide --profile %s (note: %s currently auto-matches %q)", activeProfile, dirLabel, rc.Name)
}

func (m overviewModel) Update(msg tea.Msg, activeProfile string, docRep *doctor.Report) (overviewModel, tea.Cmd) {
	rows, issues := m.buildRows(activeProfile, docRep)
	if m.cursor >= len(rows) && len(rows) > 0 {
		m.cursor = len(rows) - 1
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		mc, isClick := mm.(tea.MouseClickMsg)
		if !isClick || mc.Button != tea.MouseLeft || zone.DefaultManager == nil {
			return m, nil
		}
		if zone.Get(m.zonePrefix + "launch").InBounds(mm) {
			m.runTestLaunch(activeProfile)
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
		}
	case "k", "up":
		if len(rows) > 0 {
			m.cursor = (m.cursor - 1 + len(rows)) % len(rows)
		}
	case "enter":
		if m.cursor >= 0 && m.cursor < len(rows) {
			target := rows[m.cursor].route
			return m, func() tea.Msg {
				return navigateRouteMsg{route: target, focus: FocusCanvas}
			}
		}
	case "f":
		if len(issues) > 0 {
			target := issues[0].fixRoute
			return m, func() tea.Msg {
				return navigateRouteMsg{route: target, focus: FocusCanvas}
			}
		}
	case "R", "t":
		m.runTestLaunch(activeProfile)
	}
	return m, nil
}

func (m overviewModel) View(width, height int, activeProfile string, docRep *doctor.Report) string {
	maxW := max(width, 16)
	cfg := m.state.draftConfig()
	if cfg == nil {
		return m.theme.Muted.Render("(configuration not loaded)")
	}
	rows, issues := m.buildRows(activeProfile, docRep)

	var lines []string
	launchBtn := m.theme.StatusInfo.Render("[▶ Test / Launch]")
	if m.theme.NoColor {
		launchBtn = "[> Test / Launch]"
	}
	if zone.DefaultManager != nil {
		launchBtn = zone.Mark(m.zonePrefix+"launch", launchBtn)
	}
	headTitle := formatSectionHeader(m.theme, "Overview › "+activeProfile, max(maxW-20, 10))
	lines = append(lines, joinLR(headTitle, launchBtn, maxW))
	lines = append(lines, m.theme.Muted.Render(tui.Truncate("Summary for "+activeProfile+". Press j/k + Enter or click any row to edit.", maxW)))

	if len(issues) > 0 {
		fixBtn := "[Fix →]"
		if m.theme.NoColor {
			fixBtn = "[Fix ->]"
		}
		if zone.DefaultManager != nil {
			fixBtn = zone.Mark(m.zonePrefix+"fix", fixBtn)
		}
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: issues[0].msg}.Render(m.theme, max(maxW-10, 12))
		lines = append(lines, joinLR(b, fixBtn, maxW))
	}
	if m.launchText != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.launchText}.Render(m.theme, maxW))
	}

	availH := max(height-len(lines)-1, 3)

	renderSheet := func(w int) string {
		var rLines []string
		labelW := min(max(w/3, 18), 28)
		for i, r := range rows {
			marker := "  "
			lblStyle := m.theme.Muted
			if i == m.cursor {
				marker = "▸ "
				lblStyle = m.theme.Cursor
			}
			lbl := lblStyle.Render(padRightTruncate(marker+r.label, labelW))
			val := tui.Truncate(r.value, max(w-labelW-2, 8))
			rowStr := tui.Truncate(lbl+"  "+val, w)
			if zone.DefaultManager != nil {
				rowStr = zone.Mark(r.clickZone, rowStr)
			}
			rLines = append(rLines, rowStr)
		}
		return strings.Join(rLines, "\n")
	}

	if maxW >= 78 && availH >= 6 {
		rightW := min(32, maxW/3)
		leftW := max(maxW-rightW-1, 28)
		leftBox := m.theme.Panel.Width(leftW).Render(clampBody(renderSheet(max(leftW-4, 16)), max(leftW-4, 16), max(availH-2, 4)))

		selLabel := ""
		if m.cursor >= 0 && m.cursor < len(rows) {
			selLabel = rows[m.cursor].label
		}
		qaLines := []string{
			m.theme.Title.Render(tui.Truncate("Quick Actions", rightW-4)),
			m.theme.Muted.Render(tui.Truncate("Selected: "+selLabel, rightW-4)),
			"",
		}
		qaButtons := []struct {
			id    string
			label string
		}{
			{"qa-profile", "[Switch / create profile (p)]"},
			{"qa-tools", "[Tools & integrations]"},
			{"qa-access", "[Folders & env access]"},
			{"qa-save", "[Review & save changes (w)]"},
		}
		for _, qb := range qaButtons {
			btn := tui.Truncate(qb.label, max(rightW-4, 12))
			if zone.DefaultManager != nil {
				btn = zone.Mark(m.zonePrefix+qb.id, btn)
			}
			qaLines = append(qaLines, btn)
		}
		rightBox := m.theme.Panel.Width(rightW).Render(clampBody(strings.Join(qaLines, "\n"), max(rightW-4, 16), max(availH-2, 4)))
		lines = append(lines, lipgloss.JoinHorizontal(lipgloss.Top, leftBox, " ", rightBox))
	} else {
		lines = append(lines, renderSheet(maxW))
	}

	lines = append(lines, tui.RenderKeyHints(m.theme, "j/k:row  Enter:open section  R:test/launch  f:fix first issue  Esc:sidebar", maxW))
	return strings.Join(lines, "\n")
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
