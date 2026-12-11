package usageview

import (
	"cmp"
	"fmt"
	"math"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/homepath"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/usage"
	zone "github.com/lrstanley/bubblezone/v2"
)

// View renders the usage dashboard safely within width x height.
func (m Model) View(width, height int) string {
	maxW := max(width, 20)
	maxH := max(height, 6)

	var lines []string
	if m.hideHeader() {
		lines = append(lines, m.renderFreshnessLines(maxW)...)
	} else {
		var logoHdr []string
		if m.cfg.Mode == ModeStandalone {
			logoHdr = tui.RenderLogoHeading(m.theme, "Usage & Spend", "aide usage", m.freshnessBadge(), maxW, maxH)
		}
		if len(logoHdr) > 0 {
			lines = append(lines, logoHdr...)
		} else {
			lines = append(lines, m.renderHeader(maxW))
		}
	}

	if m.confirmSetup {
		boxOuterW := min(maxW, 68)
		innerW := max(boxOuterW-8, 20)
		var body []string
		for _, wl := range tui.WrapPathOrText("Configure ccusage Pi named stores for isolated profiles so usage and spend can be tracked per profile?", innerW, innerW) {
			body = append(body, m.theme.Text.Render(wl))
		}
		body = append(body, "")
		body = append(body, tui.RenderDivider(m.theme, innerW))
		body = append(body, m.theme.KeyBadge.Render("[Confirm (y)]")+"  "+m.theme.Muted.Render("[Cancel (n/Esc)]"))
		lines = append(lines, "")
		lines = append(lines, tui.RenderTitledBox(m.theme, "Configure Pi Named Stores", strings.Join(body, "\n"), boxOuterW, len(body), true))
		return strings.Join(lines, "\n")
	}

	if m.showHelp {
		lines = append(lines, m.renderHelp(maxW)...)
		return strings.Join(lines, "\n")
	}

	lines = append(lines, m.renderViewPills(maxW))
	lines = append(lines, m.renderScopePills(maxW))
	if m.cfg.DisableProfileSwitch && m.cfg.SubTabBracketsOnly {
		if maxH >= 16 {
			lines = append(lines, "")
		}
	} else if maxH >= 12 {
		lines = append(lines, tui.RenderDivider(m.theme, maxW))
	}
	if m.setupErr != "" {
		lines = append(lines, tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.setupErr}.Render(m.theme, maxW))
	} else if m.infoMsg != "" {
		for _, il := range tui.WrapText(tui.SanitizeText(m.infoMsg), maxW) {
			lines = append(lines, m.theme.StatusInfo.Render(il))
		}
	}

	bodyLines := m.buildBodyLines(maxW)
	footerH := 1
	usedLines := len(lines) + footerH
	vpH := max(maxH-usedLines, 2)
	maxOffset := max(len(bodyLines)-vpH, 0)
	offset := min(max(m.scrollOffset, 0), maxOffset)
	footerLines := m.renderFooterLines(maxW, offset, vpH, len(bodyLines))
	if len(footerLines) > 1 && maxH-len(lines)-len(footerLines) >= 2 {
		vpH = maxH - len(lines) - len(footerLines)
		maxOffset = max(len(bodyLines)-vpH, 0)
		offset = min(max(m.scrollOffset, 0), maxOffset)
		footerLines = m.renderFooterLines(maxW, offset, vpH, len(bodyLines))
	}
	if m.lastRenderSize != nil {
		m.lastRenderSize.Store(packRenderSize(maxW, vpH))
	}

	vp := m.viewport
	vp.SetWidth(maxW)
	vp.SetHeight(vpH)
	vp.SetContent(strings.Join(bodyLines, "\n"))
	vp.SetYOffset(offset)
	lines = append(lines, vp.View())
	lines = append(lines, footerLines...)
	return strings.Join(lines, "\n")
}

func (m Model) hideHeader() bool {
	return m.cfg.HideHeader || (m.cfg.DisableProfileSwitch && m.cfg.SubTabBracketsOnly)
}

func (m Model) renderHeader(maxW int) string {
	title := "Usage & Spend"
	badge := m.freshnessBadge()
	if badge == "" {
		return m.theme.SectionHeader.Render(tui.Truncate(title, maxW))
	}
	left := m.theme.SectionHeader.Render(title)
	gap := maxW - lipgloss.Width(left) - lipgloss.Width(badge)
	if gap >= 2 {
		return left + strings.Repeat(" ", gap) + badge
	}
	return tui.Truncate(left+"  "+badge, maxW)
}

func (m Model) renderFreshnessLines(maxW int) []string {
	text, style := m.freshnessStatus()
	if text == "" {
		return nil
	}
	wrapped := tui.WrapText(text, maxW)
	out := make([]string, 0, len(wrapped))
	for _, wl := range wrapped {
		out = append(out, style.Render(wl))
	}
	return out
}

func (m Model) freshnessBadge() string {
	text, style := m.freshnessStatus()
	if text == "" {
		return ""
	}
	return style.Render(text)
}

func (m Model) freshnessStatus() (string, lipgloss.Style) {
	if !m.loaded {
		return "Loading usage cache...", m.theme.Muted
	}
	snap := m.result.Snapshot
	now := m.cfg.Now()

	switch m.result.State {
	case usage.CacheUnavailable:
		return "ccusage unavailable", m.theme.StatusWarn
	case usage.CacheMiss:
		if m.refreshing {
			return "Refreshing usage data...", m.theme.StatusInfo
		}
		if snap != nil && snap.LastError != "" {
			return "! refresh failed: " + shortError(snap.LastError) + " (r:retry)", m.theme.StatusWarn
		}
		if m.cfg.RefreshInterval == 0 {
			return "No cached data (refresh disabled — press r to load)", m.theme.Muted
		}
		return "No cached usage data yet (press r to load)", m.theme.Muted
	case usage.CacheStale, usage.CacheFresh:
		if snap == nil || snap.UpdatedAt.IsZero() {
			return "No cached usage data yet (press r to load)", m.theme.Muted
		}
		localAt := snap.UpdatedAt.In(time.Local).Format("15:04")
		age := formatRelativeAge(now.Sub(snap.UpdatedAt))
		if snap.LastError != "" && !m.refreshing {
			warnGlyph := "⚠"
			if m.theme.NoColor {
				warnGlyph = "!"
			}
			return fmt.Sprintf("Updated @ %s · %s refresh failed: %s (r:retry)", localAt, warnGlyph, shortError(snap.LastError)), m.theme.StatusWarn
		}
		if m.refreshing && (m.result.State == usage.CacheStale || m.forceInFlight) {
			return fmt.Sprintf("Updated @ %s · refreshing...", localAt), m.theme.StatusInfo
		}
		return fmt.Sprintf("Updated @ %s (%s)", localAt, age), m.theme.Muted
	}
	return "", m.theme.Muted
}

func formatRelativeAge(d time.Duration) string {
	if d < time.Minute {
		return "just now"
	}
	if d < time.Hour {
		return fmt.Sprintf("%dm ago", int(d/time.Minute))
	}
	if d < 24*time.Hour {
		return fmt.Sprintf("%dh ago", int(d/time.Hour))
	}
	return fmt.Sprintf("%dd ago", int(d/(24*time.Hour)))
}

func shortError(s string) string {
	s = strings.TrimSpace(tui.SanitizeText(strings.ReplaceAll(s, "\n", " ")))
	return tui.Truncate(s, 48)
}

func sanitizeJoin(items []string, sep string) string {
	if len(items) == 0 {
		return ""
	}
	clean := make([]string, len(items))
	for i, it := range items {
		clean[i] = tui.SanitizeText(it)
	}
	return strings.Join(clean, sep)
}

func (m Model) renderViewPills(maxW int) string {
	names := []string{"Overview", "Trends", "Breakdown", "Sessions"}
	if m.cfg.Mode == ModeStandalone && !m.cfg.SubTabBracketsOnly {
		names = []string{"1 Overview", "2 Trends", "3 Breakdown", "4 Sessions"}
	}
	hints := []string{"(h/l or click)"}
	switch {
	case m.cfg.SubTabBracketsOnly:
		hints = []string{"([/] or click)"}
	case m.cfg.Mode == ModeStandalone:
		hints = []string{"(1-4 / h/l / click)"}
	}
	return tui.RenderSectionPills(m.theme, tui.SectionPillsSpec{
		ZonePrefix:   m.zonePrefix,
		Names:        names,
		CompactNames: []string{"Overview", "Trends", "Break", "Sess"},
		TightNames:   []string{"Ovr", "Trd", "Brk", "Ses"},
		Active:       int(m.view),
		Hints:        hints,
		MinPrefixW:   60,
	}, maxW)
}

func (m Model) renderScopePills(maxW int) string {
	markPill := func(id, text string, active, mark bool) string {
		var rendered string
		switch {
		case m.theme.NoColor && active:
			rendered = "[" + text + "]"
		case m.theme.NoColor:
			rendered = text
		case active:
			rendered = m.theme.TabActive.Padding(0, 0).Render("[" + text + "]")
		default:
			rendered = m.theme.TabInactive.Padding(0, 0).Render(text)
		}
		if mark && zone.DefaultManager != nil && m.zonePrefix != "" {
			rendered = zone.Mark(m.zonePrefix+id, rendered)
		}
		return rendered
	}
	buildPills := func(mark bool) (string, []string) {
		allPill := markPill("scope-all", "All Profiles", m.scope.Kind == usage.ScopeAll, mark)
		if m.cfg.DisableProfileSwitch {
			pills := []string{allPill}
			activeProf := m.scope.Profile
			if activeProf == "" {
				activeProf = m.lastProfile
			}
			if activeProf != "" {
				pills = append(pills, markPill("scope-active", tui.SanitizeText(activeProf), m.scope.Kind == usage.ScopeProfile, mark))
			}
			return allPill, pills
		}
		pills := make([]string, 0, 1+len(m.profileList))
		pills = append(pills, allPill)
		for i, p := range m.profileList {
			active := m.scope.Kind == usage.ScopeProfile && m.scope.Profile == p
			pills = append(pills, markPill("scope-"+strconv.Itoa(i), tui.SanitizeText(p), active, mark))
		}
		return allPill, pills
	}

	prefix := m.theme.Muted.Render("Scope: ")
	allPill, pills := buildPills(true)
	hintText := "(p / click)"
	if m.cfg.DisableProfileSwitch {
		hintText = "(P:toggle All Profiles)"
	}
	hint := "  " + m.theme.Muted.Render(hintText)
	line := prefix + strings.Join(pills, "  ") + hint
	if lipgloss.Width(line) <= maxW {
		return line
	}
	lineNoHint := prefix + strings.Join(pills, "  ")
	if lipgloss.Width(lineNoHint) <= maxW {
		return lineNoHint
	}
	if m.scope.Kind == usage.ScopeProfile {
		compact := prefix + allPill + "  " + markPill("scope-cycle", "Profile: "+tui.SanitizeText(m.scope.Profile), true, true)
		if lipgloss.Width(compact) <= maxW {
			return compact
		}
	}
	_, unmarkedPills := buildPills(false)
	return tui.Truncate(prefix+strings.Join(unmarkedPills, " "), maxW)
}

func (m Model) renderFooterLines(maxW, offset, vpH, totalLines int) []string {
	var parts []string
	switch {
	case m.cfg.SubTabBracketsOnly:
		parts = append(parts, "[/]:view")
	case m.cfg.Mode == ModeStandalone:
		parts = append(parts, "1-4:view")
	default:
		parts = append(parts, "h/l:view")
	}
	if m.cfg.DisableProfileSwitch {
		parts = append(parts, "P:scope")
	} else {
		parts = append(parts, "p:scope")
	}
	parts = append(parts, "r:refresh")
	switch m.view {
	case ViewOverview:
		if m.cfg.OnSetupPi != nil {
			parts = append(parts, "s:pi-stores")
		}
	case ViewTrends:
		granHint := "d/w/m"
		if m.cfg.SubTabBracketsOnly {
			granHint = "d/W/m"
		}
		parts = append(parts, granHint, "$:metric")
	case ViewBreakdown:
		if m.scope.Kind == usage.ScopeAll {
			parts = append(parts, "a/m/c:mode")
		} else {
			parts = append(parts, "a/m:mode")
		}
	case ViewSessions:
		parts = append(parts, "o:sort", "/:find", "Enter:info")
	}
	parts = append(parts, "?:help")
	if m.cfg.Mode == ModeStandalone {
		parts = append(parts, "q:quit")
	}

	scrollBadge := tui.FormatScrollBadge(offset, vpH, totalLines)

	// Pack hint tokens cleanly onto lines without mid-token truncation.
	var rawLines []string
	cur := ""
	for _, tok := range parts {
		switch {
		case cur == "":
			cur = tok
		case lipgloss.Width(cur)+2+lipgloss.Width(tok) <= maxW:
			cur += "  " + tok
		default:
			rawLines = append(rawLines, cur)
			cur = tok
		}
	}
	if cur != "" {
		rawLines = append(rawLines, cur)
	}
	if len(rawLines) == 0 {
		rawLines = []string{""}
	}

	out := make([]string, 0, len(rawLines)+1)
	for _, rl := range rawLines {
		out = append(out, tui.RenderKeyHints(m.theme, rl, maxW))
	}
	return tui.AttachScrollBadge(m.theme, out, scrollBadge, maxW)
}

func (m Model) renderHelp(maxW int) []string {
	type helpRow struct{ keys, desc string }
	viewKeys, viewDesc := "h / l / [ / ] / ← / →", "Switch view (Overview, Trends, Breakdown, Sessions)"
	granKeys, granDesc := "d / w / m", "Trends: Daily / Weekly / Monthly"
	if m.cfg.SubTabBracketsOnly {
		viewKeys = "[ / ]"
		granKeys = "d / W / m"
	}
	scopeKeys, scopeDesc := "p / click", "Cycle scope (All Profiles + configured profiles)"
	if m.cfg.DisableProfileSwitch {
		scopeKeys, scopeDesc = "P / click All Profiles", "Toggle All Profiles vs active profile"
	}
	rows := []helpRow{
		{viewKeys, viewDesc},
		{scopeKeys, scopeDesc},
		{"r", "Force refresh active scope (or all on By Profile)"},
		{granKeys, granDesc},
		{"$ / t", "Trends: Toggle Cost (USD) vs Tokens"},
		{"a / m / c", "Breakdown: By Agent / By Model / By Profile"},
		{"o / / / Enter", "Sessions: Sort / Filter / Expand model detail"},
		{"j / k / PgUp / PgDn", "Scroll / navigate rows"},
		{"s", "Configure ccusage Pi named stores"},
		{"? / Esc", "Close help"},
	}
	if m.cfg.Mode == ModeStandalone {
		rows = append(rows, helpRow{"1-4 / q", "Jump directly to view / Quit"})
	}

	out := []string{m.theme.Title.Render("Usage Dashboard Shortcuts")}
	const keyColW = 24
	if maxW >= 44 {
		descW := max(maxW-2-keyColW-2, 12)
		contIndent := strings.Repeat(" ", 2+keyColW+2)
		for _, r := range rows {
			wrapped := tui.WrapPathOrText(r.desc, descW, descW)
			keyPad := r.keys + strings.Repeat(" ", max(keyColW-lipgloss.Width(r.keys), 0))
			if len(wrapped) == 0 {
				out = append(out, "  "+keyPad)
				continue
			}
			for i, dl := range wrapped {
				if i == 0 {
					out = append(out, "  "+keyPad+"  "+dl)
				} else {
					out = append(out, contIndent+dl)
				}
			}
		}
		return out
	}
	for _, r := range rows {
		for _, kl := range tui.WrapPathOrText(r.keys, max(maxW-2, 4), max(maxW-2, 4)) {
			out = append(out, "  "+m.theme.KeyBadge.Render(kl))
		}
		for _, dl := range tui.WrapPathOrText(r.desc, max(maxW-4, 4), max(maxW-4, 4)) {
			out = append(out, "    "+dl)
		}
	}
	return out
}

func (m Model) buildBodyLines(maxW int) []string {
	if !m.loaded {
		return []string{m.theme.Muted.Render(tui.Truncate("  Loading cached usage data...", maxW))}
	}
	snap := m.result.Snapshot
	if m.result.State == usage.CacheUnavailable && snap != nil && snap.Report.Unavailable != "" {
		return []string{tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: snap.Report.Unavailable}.Render(m.theme, maxW)}
	}
	if m.result.State == usage.CacheMiss {
		if m.refreshing {
			return []string{m.theme.StatusInfo.Render(tui.Truncate("  Refreshing usage data in the background...", maxW))}
		}
		if snap != nil && snap.LastError != "" {
			return []string{tui.Banner{Level: tui.BannerWarn, Prefix: "!", Message: "Usage refresh failed: " + snap.LastError + " (press r to retry)"}.Render(m.theme, maxW)}
		}
		msg := "  No cached usage data yet (press r to load)."
		if m.cfg.RefreshInterval == 0 {
			msg = "  No cached usage data (background refresh disabled — press r to load)."
		}
		return []string{m.theme.Muted.Render(tui.Truncate(msg, maxW))}
	}

	var rep usage.Report
	if snap != nil {
		rep = snap.Report
	}

	var lines []string
	for _, w := range rep.Warnings {
		lines = append(lines, m.theme.StatusWarn.Render(tui.Truncate("Warning: "+tui.SanitizeText(w), maxW)))
	}

	switch m.view {
	case ViewOverview:
		lines = append(lines, m.renderOverview(rep, maxW)...)
	case ViewTrends:
		lines = append(lines, m.renderTrends(rep, maxW)...)
	case ViewBreakdown:
		lines = append(lines, m.renderBreakdown(rep, maxW)...)
	case ViewSessions:
		lines = append(lines, m.renderSessions(maxW)...)
	}
	return lines
}

func (m Model) renderOverview(rep usage.Report, maxW int) []string {
	now := m.cfg.Now()
	kpis := ComputeKPIs(rep, now)
	var lines []string
	lines = append(lines, m.renderKPICards(kpis, maxW)...)

	if blkBar := RenderActiveBlockBar(m.theme, rep.ActiveBlock, now, maxW); blkBar != "" {
		lines = append(lines, "", blkBar)
	}

	// 14d or 30d sparkline depending on width.
	sparkDays := 14
	if maxW >= 100 {
		sparkDays = 30
	}
	labels, vals := ZeroFilledDailySeries(rep.Days, now, sparkDays, true)
	spark := RenderSparkline(m.theme, vals)
	peakVal, sumVal := 0.0, 0.0
	peakDate := ""
	for i, v := range vals {
		sumVal += v
		if v > peakVal {
			peakVal = v
			peakDate = shortPeriodLabel(labels[i])
		}
	}
	avg := 0.0
	if len(vals) > 0 {
		avg = sumVal / float64(len(vals))
	}
	sparkMeta := fmt.Sprintf("peak %s", FormatUSD(peakVal))
	if peakDate != "" {
		sparkMeta += fmt.Sprintf(" (%s)", peakDate)
	}
	sparkMeta += fmt.Sprintf(" · avg %s/d", FormatUSD(avg))
	sparkPrefix := m.theme.Title.Render(fmt.Sprintf("%dd Spend: ", sparkDays)) + spark
	if lipgloss.Width(sparkPrefix)+2+lipgloss.Width(sparkMeta) <= maxW {
		lines = append(lines, "", sparkPrefix+"  "+m.theme.Muted.Render(sparkMeta))
	} else {
		lines = append(lines, "", tui.Truncate(sparkPrefix, maxW))
		for _, wl := range tui.WrapText("  "+sparkMeta, maxW) {
			lines = append(lines, m.theme.Muted.Render(wl))
		}
	}

	// Top Agents & Top Models side-by-side when wide, stacked when narrow.
	lines = append(lines, "")
	if maxW >= 88 {
		colW := (maxW - 2) / 2
		agentLines := m.renderTopAgentsList(rep, colW)
		modelLines := m.renderTopModelsList(rep, colW)
		rows := max(len(agentLines), len(modelLines))
		for i := range rows {
			l, r := "", ""
			if i < len(agentLines) {
				l = agentLines[i]
			}
			if i < len(modelLines) {
				r = modelLines[i]
			}
			pad := max(colW-lipgloss.Width(l), 0)
			lines = append(lines, tui.Truncate(l+strings.Repeat(" ", pad)+"  "+r, maxW))
		}
	} else {
		lines = append(lines, m.renderTopAgentsList(rep, maxW)...)
		lines = append(lines, "")
		lines = append(lines, m.renderTopModelsList(rep, maxW)...)
	}
	return lines
}

func (m Model) renderKPICards(kpis [4]KPIWindow, maxW int) []string {
	if m.cfg.Mode == ModeEmbedded {
		renderFlat := func(w KPIWindow, cardW int) []string {
			sep := " · "
			if cardW < 19 {
				sep = "·"
			}
			sub := CompactTokens(w.TotalTokens) + sep + FormatCacheHit(w.InputTokens, w.CacheCreate, w.CacheRead, m.theme.NoColor)
			return []string{
				m.theme.Title.Render(tui.Truncate(w.Title, cardW)),
				m.theme.StatusOK.Render(tui.Truncate(FormatUSD(w.CostUSD), cardW)),
				m.theme.Muted.Render(tui.Truncate(sub, cardW)),
			}
		}
		switch {
		case maxW >= 68:
			cardW := max((maxW-9)/4, 12)
			cols := [][]string{
				renderFlat(kpis[0], cardW),
				renderFlat(kpis[1], cardW),
				renderFlat(kpis[2], cardW),
				renderFlat(kpis[3], cardW),
			}
			return joinFlatKPIRow(m.theme, cols, cardW)
		case maxW >= 44:
			cardW := max((maxW-3)/2, 12)
			row1 := joinFlatKPIRow(m.theme, [][]string{renderFlat(kpis[0], cardW), renderFlat(kpis[1], cardW)}, cardW)
			row2 := joinFlatKPIRow(m.theme, [][]string{renderFlat(kpis[2], cardW), renderFlat(kpis[3], cardW)}, cardW)
			return append(append(row1, ""), row2...)
		}
	}

	renderCard := func(w KPIWindow, cardW int) string {
		costLine := m.theme.StatusOK.Render(FormatUSD(w.CostUSD))
		sep := " · "
		if cardW < 19 {
			sep = "·"
		}
		sub := CompactTokens(w.TotalTokens) + sep + FormatCacheHit(w.InputTokens, w.CacheCreate, w.CacheRead, m.theme.NoColor)
		body := costLine + "\n" + m.theme.Muted.Render(sub)
		return tui.RenderTitledBox(m.theme, w.Title, body, cardW, 2, false)
	}

	switch {
	case maxW >= 68:
		cardW := (maxW - 3) / 4
		cards := []string{
			renderCard(kpis[0], cardW),
			renderCard(kpis[1], cardW),
			renderCard(kpis[2], cardW),
			renderCard(kpis[3], cardW),
		}
		return strings.Split(lipgloss.JoinHorizontal(lipgloss.Top, cards[0], " ", cards[1], " ", cards[2], " ", cards[3]), "\n")
	case maxW >= 44:
		cardW := (maxW - 1) / 2
		row1 := lipgloss.JoinHorizontal(lipgloss.Top, renderCard(kpis[0], cardW), " ", renderCard(kpis[1], cardW))
		row2 := lipgloss.JoinHorizontal(lipgloss.Top, renderCard(kpis[2], cardW), " ", renderCard(kpis[3], cardW))
		return append(strings.Split(row1, "\n"), strings.Split(row2, "\n")...)
	default:
		var out []string
		for _, k := range kpis {
			line := fmt.Sprintf("  %-8s %9s  %6s  %s", k.Title, FormatUSD(k.CostUSD), CompactTokens(k.TotalTokens), FormatCacheHit(k.InputTokens, k.CacheCreate, k.CacheRead, m.theme.NoColor))
			out = append(out, m.theme.Text.Render(tui.Truncate(line, maxW)))
		}
		return out
	}
}

func joinFlatKPIRow(theme tui.Theme, cols [][]string, colW int) []string {
	sep := " " + theme.Muted.Render("│") + " "
	out := make([]string, 3)
	for r := range 3 {
		parts := make([]string, len(cols))
		for c, col := range cols {
			cell := ""
			if r < len(col) {
				cell = col[r]
			}
			w := lipgloss.Width(cell)
			if w < colW {
				cell += strings.Repeat(" ", colW-w)
			} else if w > colW {
				cell = tui.Truncate(cell, colW)
			}
			parts[c] = cell
		}
		out[r] = strings.Join(parts, sep)
	}
	return out
}

func (m Model) renderTopAgentsList(rep usage.Report, maxW int) []string {
	lines := []string{m.theme.Title.Render("By Agent")}
	if !rep.ByAgentIncluded && len(rep.Agents) == 0 {
		return append(lines, m.theme.Muted.Render(tui.Truncate("  (requires ccusage --by-agent)", maxW)))
	}
	if len(rep.Agents) == 0 {
		return append(lines, m.theme.Muted.Render("  (no agent data)"))
	}
	total := rep.TotalCostUSD
	limit := min(len(rep.Agents), 5)
	barW := max(min(maxW-33, 14), 4)
	for _, ag := range rep.Agents[:limit] {
		share := 0.0
		if total > 0 {
			share = ag.TotalCostUSD / total
		}
		name := tui.Truncate(tui.SanitizeText(ag.Agent), 12)
		bar := RenderHBar(m.theme, share, barW, m.theme.StatusInfo)
		row := fmt.Sprintf("  %-12s %s %3.0f%% %9s", name, bar, share*100, FormatUSD(ag.TotalCostUSD))
		lines = append(lines, tui.Truncate(row, maxW))
	}
	return lines
}

func (m Model) renderTopModelsList(rep usage.Report, maxW int) []string {
	lines := []string{m.theme.Title.Render("By Model")}
	if len(rep.Models) == 0 {
		return append(lines, m.theme.Muted.Render("  (no model data)"))
	}
	total := rep.TotalCostUSD
	limit := min(len(rep.Models), 5)
	barW := max(min(maxW-37, 12), 4)
	for _, mod := range rep.Models[:limit] {
		share := 0.0
		if total > 0 {
			share = mod.TotalCostUSD / total
		}
		name := tui.Truncate(tui.SanitizeText(mod.Model), 16)
		bar := RenderHBar(m.theme, share, barW, m.theme.StatusOK)
		row := fmt.Sprintf("  %-16s %s %3.0f%% %9s", name, bar, share*100, FormatUSD(mod.TotalCostUSD))
		lines = append(lines, tui.Truncate(row, maxW))
	}
	return lines
}

func (m Model) renderTrends(rep usage.Report, maxW int) []string {
	granLabel := "Daily"
	switch m.granularity {
	case GranularityDaily:
		granLabel = "Daily"
	case GranularityWeekly:
		granLabel = "Weekly"
	case GranularityMonthly:
		granLabel = "Monthly"
	}
	metricLabel := "Cost (USD)"
	if m.metricTokens {
		metricLabel = "Tokens"
	}
	granKeys := "d:daily w:weekly m:monthly"
	if m.cfg.SubTabBracketsOnly {
		granKeys = "d:daily W:weekly m:monthly"
	}
	titleText := fmt.Sprintf("Trends: %s · %s", granLabel, metricLabel)
	hintText := fmt.Sprintf("(%s $:toggle metric)", granKeys)
	var lines []string
	if lipgloss.Width(titleText)+2+lipgloss.Width(hintText) <= maxW {
		lines = append(lines, m.theme.Title.Render(titleText+"  "+hintText))
	} else {
		lines = append(lines, m.theme.Title.Render(tui.Truncate(titleText, maxW)))
		for _, hl := range tui.WrapText("  "+hintText, maxW) {
			lines = append(lines, m.theme.Muted.Render(hl))
		}
	}

	var (
		labels  []string
		vals    []float64
		entries []usage.PeriodEntry
	)
	now := m.cfg.Now()
	switch m.granularity {
	case GranularityDaily:
		entries = rep.Days
		labels, vals = ZeroFilledDailySeries(rep.Days, now, dailyTrendWindow(rep.Days, now, maxW), !m.metricTokens)
	case GranularityWeekly:
		entries = rep.Weeks
		for _, e := range entries {
			labels = append(labels, e.Period)
			if m.metricTokens {
				vals = append(vals, float64(e.TotalTokens))
			} else {
				vals = append(vals, e.TotalCostUSD)
			}
		}
	case GranularityMonthly:
		entries = rep.Months
		for _, e := range entries {
			labels = append(labels, e.Period)
			if m.metricTokens {
				vals = append(vals, float64(e.TotalTokens))
			} else {
				vals = append(vals, e.TotalCostUSD)
			}
		}
	}

	if chart := RenderVBarChart(m.theme, labels, vals, maxW, 6, !m.metricTokens); len(chart) > 0 {
		lines = append(lines, "")
		lines = append(lines, chart...)
	}

	if m.granularity == GranularityDaily {
		if hm := RenderCalendarHeatmap(m.theme, rep.Days, now, maxW, !m.metricTokens); len(hm) > 0 {
			lines = append(lines, "")
			lines = append(lines, hm...)
		}
	}

	wideLedger := maxW >= 96
	tokensColW := 7
	if wideLedger {
		tokensColW = 13
	}
	cacheColW := 7
	if m.theme.NoColor {
		cacheColW = 11
	}
	hdr := fmt.Sprintf("  %-10s  %9s  %*s  %-*s  %s", "PERIOD", "COST", tokensColW, "TOKENS", cacheColW, "CACHE", "MODELS")
	lines = append(lines, "", m.theme.Title.Render(tui.Truncate(hdr, maxW)))
	if len(entries) == 0 {
		lines = append(lines, m.theme.Muted.Render("  (no rows for selected period)"))
		return lines
	}
	// Render newest first in the ledger for immediate scannability.
	for i := len(entries) - 1; i >= 0; i-- {
		e := entries[i]
		cachePct := FormatCacheHit(e.InputTokens, e.CacheCreate, e.CacheRead, m.theme.NoColor)
		cacheCol := cachePct + strings.Repeat(" ", max(cacheColW-lipgloss.Width(cachePct), 0))
		tokStr := CompactTokens(e.TotalTokens)
		if wideLedger {
			tokStr = usage.FormatCount(e.TotalTokens)
		}
		row := fmt.Sprintf("  %-10s  %9s  %*s  %s  %s",
			tui.SanitizeText(e.Period), FormatUSD(e.TotalCostUSD), tokensColW, tokStr, cacheCol, sanitizeJoin(e.Models, ","))
		lines = append(lines, m.theme.Text.Render(tui.Truncate(row, maxW)))
	}
	return lines
}

// dailyTrendWindow chooses how many daily bars to display based on the user's
// actual recorded history and available viewport width (capped at 90 days).
func dailyTrendWindow(days []usage.PeriodEntry, now time.Time, maxW int) int {
	plotW := max(maxW-10, 4)
	maxDaysByWidth := min(max(plotW/2, 14), 90)
	if now.IsZero() {
		now = time.Now()
	}
	local := now.In(time.Local)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.Local)

	var earliest time.Time
	for _, d := range days {
		if d.TotalCostUSD <= 0 && d.TotalTokens <= 0 {
			continue
		}
		parsed, err := time.ParseInLocation("2006-01-02", d.Period, time.Local)
		if err != nil || parsed.After(today) {
			continue
		}
		if earliest.IsZero() || parsed.Before(earliest) {
			earliest = parsed
		}
	}
	if earliest.IsZero() {
		return min(30, maxDaysByWidth)
	}
	span := int(math.Round(today.Sub(earliest).Hours()/24)) + 1
	minDays := min(7, maxDaysByWidth)
	return min(max(span, minDays), maxDaysByWidth)
}

func (m Model) renderBreakdown(rep usage.Report, maxW int) []string {
	sub := "By Agent"
	switch m.breakdown {
	case BreakdownAgent:
		sub = "By Agent"
	case BreakdownModel:
		sub = "By Model"
	case BreakdownProfile:
		sub = "By Profile"
	}
	hint := "(a:agent  m:model)"
	if m.scope.Kind == usage.ScopeAll {
		hint = "(a:agent  m:model  c:profile)"
	}
	titleText := fmt.Sprintf("Breakdown: %s", sub)
	var lines []string
	if lipgloss.Width(titleText)+2+lipgloss.Width(hint) <= maxW {
		lines = append(lines, m.theme.Title.Render(titleText+"  "+hint), "")
	} else {
		lines = append(lines, m.theme.Title.Render(tui.Truncate(titleText, maxW)))
		for _, hl := range tui.WrapText("  "+hint, maxW) {
			lines = append(lines, m.theme.Muted.Render(hl))
		}
		lines = append(lines, "")
	}

	switch m.breakdown {
	case BreakdownAgent:
		if !rep.ByAgentIncluded && len(rep.Agents) == 0 {
			return append(lines, m.theme.Muted.Render(tui.Truncate("  Per-agent breakdown requires a newer ccusage (--by-agent).", maxW)))
		}
		if len(rep.Agents) == 0 {
			return append(lines, m.theme.Muted.Render("  (no per-agent rows)"))
		}
		barCap := 18
		if maxW < 92 {
			barCap = 12
		}
		barW := max(min(maxW-52, barCap), 6)
		for _, ag := range rep.Agents {
			share := 0.0
			if rep.TotalCostUSD > 0 {
				share = ag.TotalCostUSD / rep.TotalCostUSD
			}
			bar := RenderHBar(m.theme, share, barW, m.theme.StatusInfo)
			row := fmt.Sprintf("  %-12s %s %3.0f%% %9s %7s (%2dd)  %s",
				tui.Truncate(tui.SanitizeText(ag.Agent), 12), bar, share*100, FormatUSD(ag.TotalCostUSD), CompactTokens(ag.TotalTokens), ag.Days, sanitizeJoin(ag.Models, ","))
			lines = append(lines, tui.Truncate(row, maxW))
		}

	case BreakdownModel:
		if len(rep.Models) == 0 {
			return append(lines, m.theme.Muted.Render("  (no per-model rows)"))
		}
		if m.theme.NoColor {
			lines = append(lines, m.theme.Muted.Render("  Token composition: I=in  O=out  C=cache"))
		} else {
			legend := m.theme.Muted.Render("  Token mix: ") +
				m.theme.StatusInfo.Render("█") + m.theme.Muted.Render(" In  ") +
				m.theme.StatusOK.Render("▓") + m.theme.Muted.Render(" Out  ") +
				m.theme.StatusWarn.Render("░") + m.theme.Muted.Render(" Cache")
			lines = append(lines, tui.Truncate(legend, maxW))
		}
		barW := max(min(maxW-56, 16), 6)
		for _, mod := range rep.Models {
			share := 0.0
			if rep.TotalCostUSD > 0 {
				share = mod.TotalCostUSD / rep.TotalCostUSD
			}
			bar := RenderStackedTokenBar(m.theme, mod.InputTokens, mod.OutputTokens, mod.CacheCreate+mod.CacheRead, barW)
			row := fmt.Sprintf("  %-22s %s %3.0f%% %9s %7s (%2dd)",
				tui.Truncate(tui.SanitizeText(mod.Model), 22), bar, share*100, FormatUSD(mod.TotalCostUSD), CompactTokens(mod.TotalTokens), mod.Days)
			lines = append(lines, tui.Truncate(row, maxW))
		}

	case BreakdownProfile:
		if len(m.profileSummaries) == 0 {
			return append(lines, m.theme.Muted.Render("  (no configured profiles found)"))
		}
		var total float64
		for _, ps := range m.profileSummaries {
			total += ps.TotalCostUSD
		}
		barW := max(min(maxW-48, 18), 6)
		for _, ps := range m.profileSummaries {
			profName := tui.SanitizeText(ps.Profile)
			if ps.State == usage.CacheMiss {
				status := "(refreshing...)"
				if m.cfg.RefreshInterval == 0 && !m.profilesRefreshing {
					status = "(not cached — press r)"
				} else if ps.LastError != "" && !m.profilesRefreshing {
					status = "(error: " + shortError(ps.LastError) + ")"
				}
				lines = append(lines, m.theme.Muted.Render(tui.Truncate(fmt.Sprintf("  %-14s %s", profName, status), maxW)))
				continue
			}
			share := 0.0
			if total > 0 {
				share = ps.TotalCostUSD / total
			}
			bar := RenderHBar(m.theme, share, barW, m.theme.StatusOK)
			row := fmt.Sprintf("  %-14s %s %3.0f%% %9s %7s",
				tui.Truncate(profName, 14), bar, share*100, FormatUSD(ps.TotalCostUSD), CompactTokens(ps.TotalTokens))
			lines = append(lines, tui.Truncate(row, maxW))
		}
	}
	return lines
}

const ungroupedFolderLabel = "(other / no folder)"

type sessionKey struct {
	agent   string
	project string
	id      string
}

func sessionKeyFor(s usage.Session) sessionKey {
	proj := strings.TrimSpace(s.Project)
	if proj != "" {
		proj = filepath.Clean(proj)
	}
	return sessionKey{
		agent:   strings.ToLower(strings.TrimSpace(s.Agent)),
		project: proj,
		id:      s.SessionID,
	}
}

type sessionGroup struct {
	Folder      string
	DisplayPath string
	TotalCost   float64
	TotalTokens int64
	LastActive  time.Time
	HasActive   bool
	Sessions    []usage.Session
}

func (m Model) renderSessions(maxW int) []string {
	sortLabel := "Cost"
	switch m.sessionSort {
	case SortByCost:
		sortLabel = "Cost"
	case SortByTokens:
		sortLabel = "Tokens"
	case SortByRecent:
		sortLabel = "Recent"
	}
	titleText := fmt.Sprintf("Sessions (sort: %s)", sortLabel)
	hintText := "(o:cycle  /:filter  Enter:detail)"
	var lines []string
	if lipgloss.Width(titleText)+1+lipgloss.Width(hintText) <= maxW {
		lines = append(lines, m.theme.Title.Render(titleText+" "+hintText))
	} else {
		lines = append(lines, m.theme.Title.Render(tui.Truncate(titleText, maxW)))
		for _, hl := range tui.WrapText("  "+hintText, maxW) {
			lines = append(lines, m.theme.Muted.Render(hl))
		}
	}
	if m.filtering {
		lines = append(lines, m.filterInput.View())
	} else if m.filterQuery != "" {
		lines = append(lines, m.theme.StatusInfo.Render(tui.Truncate("  Filter: "+tui.SanitizeText(m.filterQuery)+" (Esc:clear)", maxW)))
	}

	groups := m.groupedSessions()
	if len(groups) == 0 {
		return append(lines, m.theme.Muted.Render("  (no matching sessions)"))
	}

	compactTime := maxW < 84
	timeW := 16
	lastHdr := "LAST ACTIVITY"
	if compactTime {
		timeW = 11
		lastHdr = "LAST ACTIVE"
	}
	// Fixed width: 4 (indent/cursor) + 2 + 11 (agent) + 2 + 9 (cost) + 2 + 7 (tokens) + 2 + timeW.
	nameW := max(maxW-(39+timeW), 14)

	lines = append(lines, m.theme.Title.Render(tui.Truncate(fmt.Sprintf("    %-*s  %-11s  %9s  %7s  %s", nameW, "SESSION", "AGENT", "COST", "TOKENS", lastHdr), maxW)))

	idx := 0
	for _, g := range groups {
		countLabel := fmt.Sprintf("(%d sessions)", len(g.Sessions))
		if len(g.Sessions) == 1 {
			countLabel = "(1 session)"
		}
		if lipgloss.Width(countLabel) > timeW {
			countLabel = fmt.Sprintf("(%d sess)", len(g.Sessions))
		}
		countCol := tui.Truncate(countLabel, timeW)
		countCol += strings.Repeat(" ", max(timeW-lipgloss.Width(countCol), 0))
		right := fmt.Sprintf("%9s  %7s  %s", FormatUSD(g.TotalCost), CompactTokens(g.TotalTokens), countCol)
		availPath := max(maxW-lipgloss.Width(right)-2, 12)
		left := tui.Truncate(tui.SanitizeText(g.DisplayPath), availPath)
		gap := max(maxW-lipgloss.Width(left)-lipgloss.Width(right), 1)
		headerLine := m.theme.Title.Render(left) + strings.Repeat(" ", gap) + m.theme.Muted.Render(right)
		lines = append(lines, tui.Truncate(headerLine, maxW))

		for _, s := range g.Sessions {
			prefix := "    "
			if idx == m.sessionCursor {
				prefix = "  " + tui.CursorGlyph
			}
			disp := tui.Truncate(sessionDisplayName(s), nameW)
			dispCol := disp + strings.Repeat(" ", max(nameW-lipgloss.Width(disp), 0))
			agent := tui.Truncate(tui.SanitizeText(s.Agent), 11)
			agentCol := agent + strings.Repeat(" ", max(11-lipgloss.Width(agent), 0))
			row := fmt.Sprintf("%s%s  %s  %9s  %7s  %s",
				prefix,
				dispCol,
				agentCol,
				FormatUSD(s.TotalCostUSD),
				CompactTokens(s.TotalTokens),
				formatActivityTime(s.LastActivity, compactTime),
			)
			if idx == m.sessionCursor {
				lines = append(lines, m.theme.Cursor.Render(tui.Truncate(row, maxW)))
			} else {
				lines = append(lines, m.theme.Text.Render(tui.Truncate(row, maxW)))
			}
			if m.isSessionExpanded(s) {
				if s.Project != "" {
					lines = append(lines, m.theme.Muted.Render(tui.Truncate("      Folder: "+tui.SanitizeText(s.Project), maxW)))
				}
				lines = append(lines, m.theme.Muted.Render(tui.Truncate("      Session ID: "+tui.SanitizeText(s.SessionID), maxW)))
				if len(s.ModelBreakdowns) == 0 {
					lines = append(lines, m.theme.Muted.Render(tui.Truncate("      Models: "+sanitizeJoin(s.Models, ", "), maxW)))
				} else {
					for _, mb := range s.ModelBreakdowns {
						detail := fmt.Sprintf("      - %-20s %8s  in:%s out:%s cache:%s",
							tui.Truncate(tui.SanitizeText(mb.ModelName), 20),
							FormatUSD(mb.TotalCostUSD),
							CompactTokens(mb.InputTokens),
							CompactTokens(mb.OutputTokens),
							CompactTokens(mb.CacheCreate+mb.CacheRead),
						)
						lines = append(lines, m.theme.Muted.Render(tui.Truncate(detail, maxW)))
					}
				}
			}
			idx++
		}
	}
	return lines
}

func (m Model) groupedSessions() []sessionGroup {
	if m.result.Snapshot == nil {
		return nil
	}
	all := m.result.Snapshot.Report.Sessions
	if len(all) == 0 {
		return nil
	}
	q := strings.ToLower(strings.TrimSpace(m.filterQuery))
	byFolder := map[string]*sessionGroup{}
	for _, s := range all {
		folder := strings.TrimSpace(s.Project)
		if folder != "" {
			folder = filepath.Clean(folder)
		}
		displayPath := ungroupedFolderLabel
		if folder != "" {
			displayPath = humanizeProjectFolder(folder, m.cfg.HomeDir)
		}
		if q != "" {
			hay := strings.ToLower(s.SessionID + " " + s.Title + " " + s.Agent + " " + folder + " " + displayPath + " " + strings.Join(s.Models, " "))
			if !strings.Contains(hay, q) {
				continue
			}
		}
		g := byFolder[folder]
		if g == nil {
			g = &sessionGroup{
				Folder:      folder,
				DisplayPath: displayPath,
			}
			byFolder[folder] = g
		}
		g.Sessions = append(g.Sessions, s)
		g.TotalCost += s.TotalCostUSD
		g.TotalTokens += s.TotalTokens
		if ts, ok := parseActivityTime(s.LastActivity); ok && (!g.HasActive || ts.After(g.LastActive)) {
			g.LastActive = ts
			g.HasActive = true
		}
	}
	if len(byFolder) == 0 {
		return nil
	}

	groups := make([]sessionGroup, 0, len(byFolder))
	for _, g := range byFolder {
		sortSessionsBy(g.Sessions, m.sessionSort)
		groups = append(groups, *g)
	}
	sortSessionGroupsBy(groups, m.sessionSort)
	return groups
}

func (m Model) filteredSortedSessions() []usage.Session {
	groups := m.groupedSessions()
	if len(groups) == 0 {
		return nil
	}
	total := 0
	for _, g := range groups {
		total += len(g.Sessions)
	}
	out := make([]usage.Session, 0, total)
	for _, g := range groups {
		out = append(out, g.Sessions...)
	}
	return out
}

func sortSessionsBy(sessions []usage.Session, mode SessionSort) {
	switch mode {
	case SortByTokens:
		slices.SortFunc(sessions, func(a, b usage.Session) int {
			if c := cmp.Compare(b.TotalTokens, a.TotalTokens); c != 0 {
				return c
			}
			return cmp.Compare(a.SessionID, b.SessionID)
		})
	case SortByRecent:
		slices.SortFunc(sessions, func(a, b usage.Session) int {
			ta, oka := parseActivityTime(a.LastActivity)
			tb, okb := parseActivityTime(b.LastActivity)
			if oka && okb && !ta.Equal(tb) {
				if tb.After(ta) {
					return 1
				}
				return -1
			}
			if oka != okb {
				if oka {
					return -1
				}
				return 1
			}
			return cmp.Compare(b.LastActivity, a.LastActivity)
		})
	default:
		slices.SortFunc(sessions, func(a, b usage.Session) int {
			if c := cmp.Compare(b.TotalCostUSD, a.TotalCostUSD); c != 0 {
				return c
			}
			return cmp.Compare(a.SessionID, b.SessionID)
		})
	}
}

func sortSessionGroupsBy(groups []sessionGroup, mode SessionSort) {
	tiebreak := func(a, b sessionGroup) int {
		// Keep "(other / no folder)" after named folders on ties.
		if (a.Folder == "") != (b.Folder == "") {
			if a.Folder == "" {
				return 1
			}
			return -1
		}
		return cmp.Compare(a.DisplayPath, b.DisplayPath)
	}
	switch mode {
	case SortByTokens:
		slices.SortFunc(groups, func(a, b sessionGroup) int {
			if c := cmp.Compare(b.TotalTokens, a.TotalTokens); c != 0 {
				return c
			}
			return tiebreak(a, b)
		})
	case SortByRecent:
		slices.SortFunc(groups, func(a, b sessionGroup) int {
			if a.HasActive && b.HasActive && !a.LastActive.Equal(b.LastActive) {
				if b.LastActive.After(a.LastActive) {
					return 1
				}
				return -1
			}
			if a.HasActive != b.HasActive {
				if a.HasActive {
					return -1
				}
				return 1
			}
			if c := cmp.Compare(b.TotalCost, a.TotalCost); c != 0 {
				return c
			}
			return tiebreak(a, b)
		})
	default:
		slices.SortFunc(groups, func(a, b sessionGroup) int {
			if c := cmp.Compare(b.TotalCost, a.TotalCost); c != 0 {
				return c
			}
			return tiebreak(a, b)
		})
	}
}

func humanizeProjectFolder(folder, homeDir string) string {
	trimmed := strings.Trim(folder, "-")
	if strings.HasPrefix(folder, "-") && trimmed != "" && homeDir != "" {
		homeSlug := strings.Trim(strings.NewReplacer("/", "-", ".", "-").Replace(homeDir), "-")
		if homeSlug != "" {
			if trimmed == homeSlug {
				return "~"
			}
			if rest, ok := strings.CutPrefix(trimmed, homeSlug+"-"); ok && rest != "" {
				return "~/" + strings.ReplaceAll(rest, "-", "/")
			}
		}
	}
	return homepath.Tilde(folder, homeDir)
}

func cleanSessionTitle(raw string) string {
	s := strings.TrimSpace(raw)
	if s == "" || !strings.Contains(s, "<") {
		return s
	}
	extractedCmd := ""
	for _, tag := range []string{"command-name", "command-message"} {
		openTag := "<" + tag + ">"
		closeTag := "</" + tag + ">"
		if start := strings.Index(s, openTag); start >= 0 {
			rest := s[start+len(openTag):]
			if end := strings.Index(rest, closeTag); end >= 0 {
				val := strings.TrimSpace(rest[:end])
				if val != "" && extractedCmd == "" {
					extractedCmd = val
				}
			}
		}
	}
	for _, tag := range []string{
		"local-command-caveat",
		"local-command-stdout",
		"local-command-stderr",
		"command-name",
		"command-message",
		"command-args",
	} {
		openTag := "<" + tag + ">"
		closeTag := "</" + tag + ">"
		for {
			start := strings.Index(s, openTag)
			if start < 0 {
				break
			}
			end := strings.Index(s[start:], closeTag)
			if end < 0 {
				s = strings.TrimSpace(s[:start])
				break
			}
			s = strings.TrimSpace(s[:start] + " " + s[start+end+len(closeTag):])
		}
	}
	s = strings.Join(strings.Fields(s), " ")
	if s != "" {
		return s
	}
	return extractedCmd
}

func sessionDisplayName(s usage.Session) string {
	if title := cleanSessionTitle(tui.SanitizeText(s.Title)); title != "" {
		return title
	}
	shortID := shortSessionID(tui.SanitizeText(s.SessionID))
	if top := tui.SanitizeText(topSessionModel(s)); top != "" {
		if shortID != "" {
			return top + " · " + shortID
		}
		return top
	}
	if ag := strings.TrimSpace(tui.SanitizeText(s.Agent)); ag != "" {
		if shortID != "" {
			return ag + " · " + shortID
		}
		return ag
	}
	return tui.SanitizeText(s.SessionID)
}

func shortSessionID(id string) string {
	id = strings.TrimSpace(tui.SanitizeText(id))
	runes := []rune(id)
	if len(runes) <= 8 {
		return id
	}
	return string(runes[:8])
}

func topSessionModel(s usage.Session) string {
	bestName := ""
	bestCost := -1.0
	for _, mb := range s.ModelBreakdowns {
		if clean := tui.SanitizeText(mb.ModelName); clean != "" && mb.TotalCostUSD > bestCost {
			bestCost = mb.TotalCostUSD
			bestName = clean
		}
	}
	if bestName != "" {
		return bestName
	}
	for _, m := range s.Models {
		if clean := tui.SanitizeText(m); clean != "" {
			return clean
		}
	}
	return ""
}

func parseActivityTime(raw string) (time.Time, bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return time.Time{}, false
	}
	for _, layout := range []string{time.RFC3339, time.RFC3339Nano, "2006-01-02 15:04:05", "2006-01-02"} {
		if t, err := time.Parse(layout, raw); err == nil {
			return t, true
		}
	}
	return time.Time{}, false
}

func formatActivityTime(raw string, compact bool) string {
	raw = strings.TrimSpace(tui.SanitizeText(raw))
	if raw == "" {
		return ""
	}
	if len(raw) == 10 && raw[4] == '-' && raw[7] == '-' {
		return raw
	}
	if t, ok := parseActivityTime(raw); ok {
		local := t.In(time.Local)
		if compact {
			return local.Format("01-02 15:04")
		}
		return local.Format("2006-01-02 15:04")
	}
	return raw
}
