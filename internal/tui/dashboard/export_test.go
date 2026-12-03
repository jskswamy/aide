package dashboard

import (
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/tui"
)

// RenderActiveAreaPreScanForTest renders the active area through the same
// clamping, panel-wrapping, and truncation pipeline as Model.View, returning
// the raw output immediately before zone.Scan strips bubblezone markers.
func RenderActiveAreaPreScanForTest(m Model) string {
	maxW := max(m.width, 16)
	maxH := max(m.height, 8)
	overhead := 3
	if m.state.loadErr != "" || m.state.errMsg != "" || m.state.statusMsg != "" {
		overhead++
	}
	if maxW >= 24 {
		overhead += 2
	}
	bodyH := max(maxH-overhead, 1)
	bodyW := maxW
	contentW := maxW
	if maxW >= 24 {
		contentW = max(maxW-6, 16)
		bodyW = min(contentW+4, maxW)
	}

	var body string
	switch m.ActiveArea() {
	case AreaHome:
		body = m.home.View(contentW, bodyH)
	case AreaOnboarding:
		body = m.onboarding.View(contentW, bodyH)
	case AreaProfiles:
		body = m.profiles.View(contentW, bodyH)
	case AreaCapabilities:
		body = m.capabilities.View(contentW, bodyH)
	case AreaProvision:
		body = m.provision.View(contentW, bodyH)
	case AreaUsage:
		body = m.usage.View(contentW, bodyH)
	case AreaAuto:
		body = m.home.View(contentW, bodyH)
	}
	body = clampLines(body, contentW, bodyH)

	tabLine := tui.Truncate(m.tabBar.View(maxW), maxW)
	var lines []string
	lines = append(lines, "header", tabLine)
	if maxW >= 24 {
		panel := m.theme.PanelFocused.Width(bodyW).Render(body)
		lines = append(lines, strings.Split(panel, "\n")...)
	} else {
		lines = append(lines, strings.Split(body, "\n")...)
	}
	lines = append(lines, "footer")

	for i := range lines {
		if lipgloss.Width(lines[i]) > maxW {
			lines[i] = tui.Truncate(lines[i], maxW)
		}
	}
	if len(lines) > maxH {
		lines = lines[:maxH]
	}
	return strings.Join(lines, "\n")
}
