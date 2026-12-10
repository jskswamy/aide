package dashboard

import (
	"strconv"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	zone "github.com/lrstanley/bubblezone/v2"
)

// WaitZoneForTest polls bubblezone until zoneID is registered (non-zero bounds),
// failing the test if the bounded deadline elapses.
func WaitZoneForTest(t *testing.T, zoneID string) {
	t.Helper()
	deadline := time.Now().Add(500 * time.Millisecond)
	for time.Now().Before(deadline) {
		if z := zone.Get(zoneID); z != nil && !z.IsZero() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatalf("timed out waiting for bubblezone %q registration", zoneID)
}

// SidebarRouteZoneIDForTest returns the bubblezone ID for route r in the SPA sidebar.
func SidebarRouteZoneIDForTest(r Route) string {
	return "spa-route-" + string(r)
}

// ToolsCategoryZoneIDForTest returns the bubblezone ID for the idx-th category pill in Tools & Integrations.
func ToolsCategoryZoneIDForTest(m Model, idx int) string {
	return m.tools.zonePrefix + "sec-" + strconv.Itoa(idx)
}

// AccessTabZoneIDForTest returns the bubblezone ID for the idx-th sub-tab pill in Access & Isolation.
func AccessTabZoneIDForTest(m Model, idx int) string {
	return m.access.zonePrefix + "sec-" + strconv.Itoa(idx)
}

// HealthTabZoneIDForTest returns the bubblezone ID for the idx-th sub-tab pill in Health & Sync.
func HealthTabZoneIDForTest(m Model, idx int) string {
	return m.health.zonePrefix + "sec-" + strconv.Itoa(idx)
}

// RenderOnlyActiveCanvasForTest returns only the active route canvas interior
// (excluding the outer shell chrome and borders) sized to the shell's canvasDims.
func RenderOnlyActiveCanvasForTest(m Model) string {
	_, _, contentW, contentH := m.canvasDims()
	return clampLines(m.renderActiveCanvas(contentW, contentH), contentW, contentH)
}

// RenderActiveCanvasPreScanForTest renders the active SPA route through the same
// clamping and truncation pipeline as Model.View, returning the raw output
// before zone.Scan strips bubblezone markers.
func RenderActiveCanvasPreScanForTest(m Model) string {
	maxW := max(m.width, 16)
	maxH := max(m.height, 8)
	_, _, contentW, contentH := m.canvasDims()
	body := clampLines(m.renderActiveCanvas(contentW, contentH), contentW, contentH)

	var lines []string
	lines = append(lines, m.renderTopBar(maxW))
	lines = append(lines, strings.Split(body, "\n")...)
	lines = append(lines, m.renderStatusBar(maxW))
	for i := range lines {
		if lipgloss.Width(lines[i]) > maxW {
			lines[i] = strings.ReplaceAll(lines[i], "\r", "")
		}
	}
	if len(lines) > maxH {
		lines = lines[:maxH]
	}
	return strings.Join(lines, "\n")
}

// FolderStatusBadgeForTest exposes folderStatusBadgeForSource for external dashboard_test cases.
func FolderStatusBadgeForTest(src PathSegmentSource, raw, homeDir, cwd string) string {
	return folderStatusBadgeForSource(src, raw, homeDir, cwd)
}
