package convsearch

import (
	"cmp"
	"fmt"
	"path/filepath"
	"regexp"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"charm.land/lipgloss/v2"
	zone "github.com/lrstanley/bubblezone/v2"

	"github.com/jskswamy/aide/internal/agentquery"
	"github.com/jskswamy/aide/internal/fsutil"
	"github.com/jskswamy/aide/internal/sandbox"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/pkg/conversation"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/statusview"
)

const (
	wideChromeBreakpoint = 88
	narrowBreakpoint     = 64
)

var reUUIDSuffix = regexp.MustCompile(`(?i)-of-[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

type rowLineRange struct {
	rowIdx int
	start  int
	end    int
}

type feedItemKind uint8

const (
	feedItemStatic feedItemKind = iota
	feedItemCard
)

type feedItem struct {
	kind       feedItemKind
	rowIdx     int
	start      int
	end        int
	static     []string
	matchLines []string
	userLines  []string
	replyLines []string
}

type feedGeom struct {
	items        []feedItem
	rowRanges    []rowLineRange
	rowRangeOK   []bool
	totalLines   int
	viewportH    int
	feedW        int
	hasScrollbar bool
	scrollbarGap int
}

func (fg *feedGeom) rowRange(rowIdx int) (rowLineRange, bool) {
	if fg == nil || rowIdx < 0 || rowIdx >= len(fg.rowRangeOK) || !fg.rowRangeOK[rowIdx] {
		return rowLineRange{}, false
	}
	return fg.rowRanges[rowIdx], true
}

func (fg *feedGeom) firstItemIntersecting(off int) int {
	if fg == nil || len(fg.items) == 0 {
		return 0
	}
	return sort.Search(len(fg.items), func(i int) bool {
		return fg.items[i].end > off
	})
}

type feedGeomKey struct {
	rowsRev        uint64
	rowsLen        int
	hasPinned      bool
	width          int
	viewportH      int
	localPending   bool
	allSessionsLen int
	folderScope    folderScope
	askNotes       string
	lastRankedIdx  int
	noColor        bool
	inFlight       bool
	spinFrame      int
	elapsedSec     int
	askTarget      string
	pendingPrompt  string
	liveStage      string
	liveText       string
	liveToolsSig   string
}

type feedGeomCache struct {
	mu  sync.Mutex
	key feedGeomKey
	val *feedGeom
}

func isUUIDLike(s string) bool {
	if len(s) != 36 {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch i {
		case 8, 13, 18, 23:
			if c != '-' {
				return false
			}
		default:
			isHex := (c >= '0' && c <= '9') || (c >= 'a' && c <= 'f') || (c >= 'A' && c <= 'F')
			if !isHex {
				return false
			}
		}
	}
	return true
}

func cleanConversationText(s string) string {
	return conversation.CleanSnippet(s, conversation.MaxSnippetRunes)
}

func displaySessionTitle(rawTitle, lastSnip, firstSnip, sessionID string) string {
	title := cleanConversationText(rawTitle)
	title = strings.TrimSpace(reUUIDSuffix.ReplaceAllString(title, ""))
	if title == "" || isUUIDLike(title) {
		if cand := cleanConversationText(lastSnip); cand != "" && !isUUIDLike(cand) {
			return cand
		}
		if cand := cleanConversationText(firstSnip); cand != "" && !isUUIDLike(cand) {
			return cand
		}
		id := strings.TrimSpace(sessionID)
		if isUUIDLike(title) {
			id = title
		}
		if id != "" {
			if len(id) > 8 {
				id = id[:8]
			}
			return "Untitled · " + id
		}
		return "Untitled"
	}
	return title
}

func joinLR(left, right string, w int) string {
	lw := lipgloss.Width(left)
	rw := lipgloss.Width(right)
	if rw == 0 {
		return tui.Truncate(left, w)
	}
	if lw == 0 {
		return tui.Truncate(right, w)
	}
	if lw+2+rw <= w {
		return left + strings.Repeat(" ", w-lw-rw) + right
	}
	return ""
}

// truncateCleanEllipsis truncates plain single-line text s to at most maxW
// display columns using a single "…" glyph with no leading space before "…".
func truncateCleanEllipsis(s string, maxW int) string {
	if maxW <= 0 || s == "" {
		return ""
	}
	if lipgloss.Width(s) <= maxW {
		return s
	}
	if maxW == 1 {
		return "…"
	}
	budget := maxW - 1
	curW := 0
	end := 0
	for idx, r := range s {
		rw := lipgloss.Width(string(r))
		if curW+rw > budget {
			break
		}
		curW += rw
		end = idx + len(string(r))
	}
	prefix := strings.TrimRight(s[:end], " \t")
	if prefix == "" {
		return "…"
	}
	return prefix + "…"
}

func truncatePrefixWidth(s string, maxW int) string {
	if maxW <= 0 {
		return ""
	}
	curW := 0
	end := 0
	for idx, r := range s {
		rw := lipgloss.Width(string(r))
		if curW+rw > maxW {
			break
		}
		curW += rw
		end = idx + len(string(r))
	}
	return s[:end]
}

// middleEllipsizeClean shortens a long path to fit maxW columns using a single
// "…" glyph while keeping both the leading prefix and final directory segment.
func middleEllipsizeClean(path string, maxW int) string {
	clean := tui.SanitizeText(strings.TrimSpace(path))
	if maxW <= 0 || clean == "" {
		return ""
	}
	if lipgloss.Width(clean) <= maxW {
		return clean
	}
	if maxW <= 4 {
		return truncateCleanEllipsis(clean, maxW)
	}
	slash := strings.LastIndex(clean, "/")
	if slash > 0 && slash < len(clean)-1 {
		tail := clean[slash:] // includes leading "/"
		tailW := lipgloss.Width(tail)
		if tailW+2 <= maxW {
			headBudget := maxW - tailW - 1
			head := truncatePrefixWidth(clean[:slash], headBudget)
			if head != "" {
				return head + "…" + tail
			}
		}
	}
	half := max((maxW-1)/2, 1)
	head := truncatePrefixWidth(clean, half)
	tailBudget := maxW - 1 - lipgloss.Width(head)
	runes := []rune(clean)
	tailChars := 0
	accW := 0
	for i := len(runes) - 1; i >= 0; i-- {
		rw := lipgloss.Width(string(runes[i]))
		if accW+rw > tailBudget {
			break
		}
		accW += rw
		tailChars++
	}
	if head != "" && tailChars > 0 {
		return head + "…" + string(runes[len(runes)-tailChars:])
	}
	return truncateCleanEllipsis(clean, maxW)
}

func formatRelTimeAgo(ts time.Time) string {
	d := time.Since(ts)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 24*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	case d < 365*24*time.Hour:
		return fmt.Sprintf("%dd ago", int(d.Hours()/24))
	default:
		return fmt.Sprintf("%dy ago", int(d.Hours()/(24*365)))
	}
}

func wrapBoundedText(text string, firstW, contW, maxLines int) []string {
	if maxLines <= 0 {
		return nil
	}
	wrapped := tui.WrapPathOrText(text, max(firstW, 1), max(contW, 1))
	if len(wrapped) <= maxLines {
		return wrapped
	}
	out := make([]string, maxLines)
	copy(out, wrapped[:maxLines-1])
	rem := strings.Join(wrapped[maxLines-1:], " ")
	lastW := contW
	if maxLines == 1 {
		lastW = firstW
	}
	out[maxLines-1] = truncateCleanEllipsis(rem, max(lastW, 1))
	return out
}

func (m Model) computeChrome(w, h int) (topLines, bottomLines []string, bodyBudget int) {
	topLines, hasHeaderSettings := m.renderTopChromeWithMeta(w, h)
	bottomLines = m.renderBottomLines(w, h, hasHeaderSettings)
	bodyBudget = max(h-len(topLines)-len(bottomLines), 1)
	return topLines, bottomLines, bodyBudget
}

func (m Model) isRowActive(rowIdx int) bool {
	return rowIdx == m.cursor && (m.mode == modeList || m.mode == modeFilter || m.mode == modeAsk)
}

func (m Model) cardLead(isCur bool) string {
	if !isCur {
		return "  "
	}
	if m.theme.NoColor {
		return "▎ "
	}
	return m.theme.Cursor.Render("▎ ")
}

func (m Model) hasPinnedNewRow() bool {
	return len(m.rows) > 0 && m.rows[0].kind == rowNew
}

func (m Model) pinnedHeaderLineCount(w, bodyBudget int) int {
	return len(m.renderPinnedHeader(w, bodyBudget, ""))
}

func (m Model) currentFeedGeom() *feedGeom {
	w := max(m.width, 20)
	h := max(m.height, 8)
	_, _, bodyBudget := m.computeChrome(w, h)
	viewportH := max(bodyBudget-m.pinnedHeaderLineCount(w, bodyBudget), 1)
	return m.feedGeomFor(w, viewportH)
}

func (m Model) statusDrawerMetrics() (totalLines, availLines int) {
	w := max(m.width, 20)
	h := max(m.height, 8)
	_, _, bodyBudget := m.computeChrome(w, h)
	lines := m.buildStatusDrawerLines(w)
	if len(lines) > bodyBudget && w >= 24 {
		gutter := 2
		if w >= 36 {
			gutter = 3
		}
		lines = m.buildStatusDrawerLines(w - gutter)
	}
	return len(lines), bodyBudget
}

// View renders the Launchpad & Switch UI cleanly within width x height.
func (m Model) View() string {
	w := max(m.width, 20)
	h := max(m.height, 8)

	lines, bottomLines, bodyBudget := m.computeChrome(w, h)

	switch {
	case m.mode == modeConfirm:
		lines = append(lines, m.renderConfirmPanel(w)...)

	case m.showStatus && m.cfg.LaunchPreview != nil:
		lines = append(lines, m.renderStatusDrawer(w, bodyBudget)...)

	default:
		pinnedH := m.pinnedHeaderLineCount(w, bodyBudget)
		viewportH := max(bodyBudget-pinnedH, 1)
		fg := m.feedGeomFor(w, viewportH)
		maxScroll := max(fg.totalLines-fg.viewportH, 0)
		clampedScroll := min(max(m.scrollY, 0), maxScroll)

		posBadge := m.formatPositionBadge(clampedScroll, maxScroll)
		lines = append(lines, m.renderPinnedHeader(w, bodyBudget, posBadge)...)
		lines = append(lines, m.renderFeedViewport(fg, clampedScroll)...)
	}

	for len(lines) < h-len(bottomLines) {
		lines = append(lines, "")
	}
	if len(lines) > h-len(bottomLines) {
		lines = lines[:max(h-len(bottomLines), 0)]
	}
	lines = append(lines, bottomLines...)

	for i, l := range lines {
		if lipgloss.Width(l) > w {
			lines[i] = tui.Truncate(l, w)
		}
	}
	base := strings.Join(lines, "\n")
	if m.ykVisible {
		yk := m.ykModal
		yk.SetSize(max(w-4, 16), max(h/2, 8))
		base = overlayCentered(base, yk.View(w, h), w, h)
	}
	return tui.StripANSIIfNoColor(m.theme, base)
}

func overlayCentered(base, overlay string, w, h int) string {
	if strings.TrimSpace(overlay) == "" {
		return base
	}
	baseLines := strings.Split(base, "\n")
	for len(baseLines) < h {
		baseLines = append(baseLines, "")
	}
	if len(baseLines) > h {
		baseLines = baseLines[:h]
	}
	ovLines := strings.Split(overlay, "\n")
	ovH := len(ovLines)
	if ovH > h {
		ovLines = ovLines[:h]
		ovH = h
	}
	startY := max((h-ovH)/2, 0)
	for i, ol := range ovLines {
		rowIdx := startY + i
		if rowIdx < 0 || rowIdx >= h {
			continue
		}
		lineW := lipgloss.Width(ol)
		if lineW > w {
			ol = tui.Truncate(ol, w)
			lineW = lipgloss.Width(ol)
		}
		leftPad := max((w-lineW)/2, 0)
		baseLines[rowIdx] = strings.Repeat(" ", leftPad) + ol
	}
	return strings.Join(baseLines, "\n")
}

func (m Model) renderTopChromeWithMeta(w, h int) (lines []string, hasHeaderSettings bool) {
	if m.cfg.Standalone && !m.cfg.Embedded {
		title := "Resume"
		if m.cfg.ShowNewRow {
			title = "Launch"
		}
		if m.cfg.ProfileName != "" && w >= 48 {
			title += " · " + tui.SanitizeText(m.cfg.ProfileName)
		}
		subtitle := middleEllipsizeClean(fsutil.Tilde(m.cfg.CurrentCWD, m.cfg.HomeDir), max(w-18, 12))
		rightBadge := m.theme.KeyBadge.Render("[Shift+O: Settings]")
		if logoHdr := tui.RenderLogoHeading(m.theme, title, subtitle, rightBadge, w, h); logoHdr != nil {
			lines = append(lines, logoHdr...)
			hasHeaderSettings = true
		} else if h <= 14 {
			lines = append(lines, m.theme.HeadingBar.Render(truncateCleanEllipsis(title, w)))
		} else {
			lines = append(lines, tui.RenderHeading(m.theme, title, w)...)
		}
	}

	if len(m.availableHarnesses) > 0 {
		targetLine := m.renderTargetBar(w)
		if m.cfg.LaunchPreview != nil {
			availRightW := w - lipgloss.Width(targetLine) - 2
			if availRightW >= 24 {
				posture := m.renderPostureSummary(availRightW)
				if joined := joinLR(targetLine, posture, w); joined != "" {
					lines = append(lines, joined)
				} else {
					lines = append(lines, targetLine)
					lines = append(lines, tui.Truncate(m.renderPostureSummary(w), w))
				}
			} else {
				lines = append(lines, targetLine)
				lines = append(lines, tui.Truncate(m.renderPostureSummary(w), w))
			}
		} else {
			lines = append(lines, targetLine)
		}
	} else if m.cfg.LaunchPreview != nil {
		lines = append(lines, tui.Truncate(m.renderPostureSummary(w), w))
	}

	switch {
	case m.mode == modeAirGapConfirm:
		b := tui.Banner{
			Level:   tui.BannerWarn,
			Message: fmt.Sprintf("This profile has network turned off. Allow one search via %s?", tui.SanitizeText(m.airGapTarget)),
			Hint:    "y:allow  n:cancel",
		}
		lines = append(lines, strings.Split(b.Render(m.theme, w), "\n")...)
	case m.errMsg != "":
		hint := ""
		if m.lastDiag != nil && !strings.Contains(m.errMsg, "d:details") {
			hint = "d:details"
		}
		b := tui.Banner{Level: tui.BannerError, Message: m.errMsg, Hint: hint}
		lines = append(lines, strings.Split(b.Render(m.theme, w), "\n")...)
	case m.infoMsg != "":
		b := tui.Banner{Level: tui.BannerInfo, Message: m.infoMsg}
		lines = append(lines, strings.Split(b.Render(m.theme, w), "\n")...)
	}

	if m.showDetails && m.lastDiag != nil {
		lines = append(lines, m.renderDiagDrawer(w)...)
	}

	if h >= 14 {
		lines = append(lines, "")
	}

	return lines, hasHeaderSettings
}

// formatTargetSlot returns a constant-width slot of exact display width len(name)+3:
//
//	[name*]  (star + selected)
//	 name*   (star + unselected)
//	[name]   (non-star + selected)
//	 name    (non-star + unselected)
func formatTargetSlot(name string, isStar, isSelected bool) string {
	switch {
	case isStar && isSelected:
		return "[" + name + "*]"
	case isStar:
		return " " + name + "* "
	case isSelected:
		return "[" + name + "] "
	default:
		return " " + name + "  "
	}
}

func (m Model) renderTargetBar(w int) string {
	prefix := "Assistant (←/→): "
	if w < narrowBreakpoint {
		prefix = "To (←/→): "
	}
	if w < 38 {
		prefix = "←/→ "
	}
	star := m.starHarness()
	active := m.targetHarness()

	var b strings.Builder
	b.WriteString(m.theme.Muted.Render(prefix))
	usedW := lipgloss.Width(prefix)

	for i, h := range m.availableHarnesses {
		if i > 0 {
			if usedW+1 > w {
				break
			}
			b.WriteByte(' ')
			usedW++
		}
		isSel := h == active
		isStar := h == star
		raw := formatTargetSlot(h, isStar, isSel)
		slotW := lipgloss.Width(raw)
		if usedW+slotW > w {
			rem := w - usedW
			if rem > 0 {
				raw = truncateCleanEllipsis(raw, rem)
				slotW = lipgloss.Width(raw)
			} else {
				break
			}
		}
		styled := m.theme.Muted.Render(raw)
		if isSel {
			styled = m.theme.Cursor.Render(raw)
		}
		if zone.DefaultManager != nil {
			styled = zone.Mark(targetZoneID(i), styled)
		}
		b.WriteString(styled)
		usedW += slotW
	}
	return b.String()
}

func (m Model) renderPostureSummary(maxW int) string {
	markStatus := func(s string) string {
		if zone.DefaultManager != nil && s != "" {
			return zone.Mark("cs-status", s)
		}
		return s
	}

	snap := m.currentPreview()
	if snap == nil {
		return markStatus(m.theme.Muted.Render(truncateCleanEllipsis("Loading… (i:status)", maxW)))
	}
	sbText, sbStyle := launchBannerSandbox(snap, m.theme)
	toolCount := len(snap.Capabilities)
	toolsText := "No tools"
	if toolCount == 1 {
		toolsText = "1 tool"
	} else if toolCount > 1 {
		toolsText = fmt.Sprintf("%d tools", toolCount)
	}
	alertCount, hasErr := countUniqueAlerts(snap)
	alertText := "✓ No alerts"
	alertStyle := m.theme.StatusOK
	if alertCount == 1 {
		alertText = "⚠ 1 alert"
		alertStyle = m.theme.StatusWarn
	} else if alertCount > 1 {
		alertText = fmt.Sprintf("⚠ %d alerts", alertCount)
		alertStyle = m.theme.StatusWarn
	}
	if hasErr {
		alertStyle = m.theme.StatusErr
	}

	hint := m.theme.Muted.Render(" (i:status)")
	if m.showStatus {
		hint = m.theme.KeyBadge.Render(" [i:status]")
	}
	sep := m.theme.Muted.Render(" · ")

	full := sbStyle.Render(sbText) + sep + m.theme.Text.Render(toolsText) + sep + alertStyle.Render(alertText) + hint
	if lipgloss.Width(full) <= maxW {
		return markStatus(full)
	}
	medium := sbStyle.Render(sbText) + sep + alertStyle.Render(alertText) + hint
	if lipgloss.Width(medium) <= maxW {
		return markStatus(medium)
	}
	compact := alertStyle.Render(alertText) + hint
	if lipgloss.Width(compact) <= maxW {
		return markStatus(compact)
	}
	return markStatus(alertStyle.Render(truncateCleanEllipsis(alertText, maxW)))
}

func launchBannerSandbox(snap *status.Snapshot, theme tui.Theme) (string, lipgloss.Style) {
	if snap.SandboxDisabled {
		return "Sandbox off", theme.StatusWarn
	}
	if snap.SandboxResolveErr != "" {
		return "Sandbox error", theme.StatusErr
	}
	if tier := snap.IsolationTier; tier != nil {
		switch tier.Tier {
		case sandbox.TierDegraded:
			return "Limited isolation", theme.StatusWarn
		case sandbox.TierUnavailable:
			return "Isolation unavailable", theme.StatusErr
		}
	}
	return "Sandboxed", theme.StatusOK
}

func countUniqueAlerts(snap *status.Snapshot) (count int, hasErr bool) {
	seen := make(map[string]bool, len(snap.PostureAlerts))
	for _, a := range snap.PostureAlerts {
		seen[a.Message] = true
		count++
		if strings.EqualFold(a.Severity, "error") {
			hasErr = true
		}
	}
	for _, n := range snap.PreLaunchNotices {
		if strings.HasPrefix(n, "skipped:") || seen[n] {
			continue
		}
		seen[n] = true
		count++
	}
	return count, hasErr
}

// renderTogglePair formats a constant-width bracket-swap toggle of exact display
// width len(left)+len(right)+6 so switching active side causes 0-column shift:
//
//	activeLeft=true:  [left] · right
//	activeLeft=false:  left · [right]
func (m Model) renderTogglePair(left, right string, activeLeft bool) string {
	if activeLeft {
		return m.theme.KeyBadge.Render("["+left+"]") + m.theme.Muted.Render(" · "+right+" ")
	}
	return m.theme.Muted.Render(" "+left+" · ") + m.theme.KeyBadge.Render("["+right+"]")
}

func (m Model) omniboxInputWidth(w int) int {
	if w >= wideChromeBreakpoint {
		togglesRight := m.renderToggleBar(w)
		if omniW := w - lipgloss.Width(togglesRight) - 3; omniW >= 16 {
			return omniW
		}
	}
	return w
}

func (m Model) renderToggleBar(w int) string {
	folderLabel := "Folder (f): "
	if w < narrowBreakpoint {
		folderLabel = "f: "
	}
	folderLeft := "This folder"
	folderRight := "All"
	if w < 52 {
		folderLeft = "Here"
	}
	folderActiveLeft := m.folderScope == folderThis
	folderRendered := m.theme.Muted.Render(folderLabel) + m.renderTogglePair(folderLeft, folderRight, folderActiveLeft)
	if strings.TrimSpace(m.cfg.CurrentCWD) == "" {
		folderRendered = m.theme.Muted.Render(folderLabel) + m.theme.KeyBadge.Render("[All]")
	}
	if zone.DefaultManager != nil {
		folderRendered = zone.Mark("cs-folder", folderRendered)
	}

	filterLabel := "From (a): "
	if w < narrowBreakpoint {
		filterLabel = "a: "
	}
	choices := m.filterHarnessChoices()
	var filterRendered string
	if len(choices) == 0 {
		filterRendered = m.theme.Muted.Render(filterLabel) + m.theme.KeyBadge.Render("[All]")
	} else {
		displayH := m.filterHarness
		activeLeft := displayH != ""
		if displayH == "" {
			displayH = m.lastFilterHarness
			if displayH == "" || !slices.Contains(choices, displayH) {
				displayH = choices[0]
			}
		}
		filterRendered = m.theme.Muted.Render(filterLabel) + m.renderTogglePair(displayH, "All", activeLeft)
	}
	if zone.DefaultManager != nil {
		filterRendered = zone.Mark("cs-filter", filterRendered)
	}

	gap := "   "
	if w < narrowBreakpoint {
		gap = "  "
	}
	combined := folderRendered + gap + filterRendered

	// Append When (t) and Live (s) pills after From (a) without disturbing
	// Folder/From constant-width positions. Use plain labels on wide screens
	// (w >= 116) and compact labels on medium screens (72..115).
	buildExtras := func(longLabels bool) []string {
		var ex []string
		whenPrefix, livePrefix := "t:", "s:"
		if longLabels {
			whenPrefix, livePrefix = "When (t): ", "Live (s): "
		}
		if m.whenFilter != whenAny {
			ex = append(ex, m.theme.Muted.Render(whenPrefix)+m.theme.KeyBadge.Render("["+m.whenFilter.label()+"]"))
		} else if w >= 72 {
			ex = append(ex, m.theme.Muted.Render(whenPrefix+"Any"))
		}
		if m.liveOnly {
			ex = append(ex, m.theme.Muted.Render(livePrefix)+m.theme.StatusOK.Render("[● Live]"))
		} else if w >= 76 {
			ex = append(ex, m.theme.Muted.Render(livePrefix+"Off"))
		}
		return ex
	}
	extraGap := "  "
	if w >= wideChromeBreakpoint {
		extraGap = "   "
	}
	maxToggleW := w
	if w >= wideChromeBreakpoint {
		maxToggleW = w - 25
	}
	if w >= 116 {
		if ex := buildExtras(true); len(ex) > 0 {
			cand := combined + extraGap + strings.Join(ex, "  ")
			if lipgloss.Width(cand) <= maxToggleW {
				return tui.Truncate(cand, w)
			}
		}
	}
	if ex := buildExtras(false); len(ex) > 0 {
		cand := combined + extraGap + strings.Join(ex, "  ")
		fallbackMax := w
		if w >= wideChromeBreakpoint {
			fallbackMax = w - 19
		}
		if lipgloss.Width(cand) <= fallbackMax {
			combined = cand
		}
	}
	return tui.Truncate(combined, w)
}

func (m Model) renderFilterInputLine(w int) string {
	switch {
	case m.mode == modeFilter:
		fi := m.filterInput
		tui.FitTextInputWidth(&fi, w)
		return tui.Truncate(fi.View(), w)
	case m.filterInput.Value() != "":
		txt := "/ " + tui.SanitizeText(m.filterInput.Value())
		if m.canAskLLM() && w >= narrowBreakpoint {
			cand := txt + "  ·  ? ask " + cmp.Or(m.searchHarness(), "assistant")
			if lipgloss.Width(cand) <= w {
				txt = cand
			}
		}
		return m.theme.Text.Render(truncateCleanEllipsis(txt, w))
	default:
		hint := "/ filter"
		if m.canAskLLM() && m.mode != modeAsk && !m.inFlight {
			target := cmp.Or(m.searchHarness(), "assistant")
			longHint := fmt.Sprintf("/ filter  ·  ? ask %s to find a conversation", target)
			medHint := fmt.Sprintf("/ filter  ·  ? ask %s", target)
			shortHint := "/ filter  ·  ? search"
			switch {
			case w >= narrowBreakpoint && lipgloss.Width(longHint) <= w:
				hint = longHint
			case lipgloss.Width(medHint) <= w:
				hint = medHint
			case lipgloss.Width(shortHint) <= w:
				hint = shortHint
			}
		}
		return m.theme.Muted.Render(truncateCleanEllipsis(hint, w))
	}
}

func (m Model) renderFilterStrip(w int) []string {
	if w < narrowBreakpoint {
		// Ultra-compact (<64 cols, e.g. 40x12): keep filter strip to 1 crisp line
		// so conversation cards still get vertical space.
		if m.mode == modeFilter || m.filterInput.Value() != "" {
			return []string{m.renderFilterInputLine(w)}
		}
		toggles := m.renderToggleBar(w)
		const shortFilter = "/ filter"
		if joined := joinLR(toggles, m.theme.Muted.Render(shortFilter), w); joined != "" {
			return []string{joined}
		}
		return []string{toggles}
	}

	togglesRight := m.renderToggleBar(w)
	if w >= wideChromeBreakpoint {
		if omniW := w - lipgloss.Width(togglesRight) - 3; omniW >= 16 {
			filterLeft := m.renderFilterInputLine(omniW)
			if joined := joinLR(filterLeft, togglesRight, w); joined != "" {
				return []string{joined}
			}
		}
	}
	return []string{
		togglesRight,
		m.renderFilterInputLine(w),
	}
}

func (m Model) renderPrimarySlot(w, bodyBudget int) []string {
	lead := m.cardLead(true)
	const leadW = 2
	innerW := max(w-leadW, 10)

	switch {
	case m.inFlight:
		live := m.liveSnapshot()
		spin := spinFrames[m.spinFrame%len(spinFrames)]
		elapsed := max(int(time.Since(m.askStarted).Seconds()), 0)
		target := tui.SanitizeText(cmp.Or(m.askTargetHarness, m.searchHarness(), "assistant"))
		headline, stepLine := humanizeLiveProgress(target, live)

		var headRaw string
		if q := tui.SanitizeText(strings.TrimSpace(m.pendingPrompt)); q != "" {
			headRaw = fmt.Sprintf("%s Searching for %q with %s (%ds)", spin, q, target, elapsed)
		} else {
			headRaw = fmt.Sprintf("%s Searching with %s (%ds)", spin, target, elapsed)
		}
		if headline != "" && lipgloss.Width(headRaw)+3+lipgloss.Width(headline)+12 <= innerW {
			headRaw += " — " + headline
		} else {
			headRaw += "…"
		}
		const cancelHint = "Esc:cancel"
		cancelW := lipgloss.Width(cancelHint)
		var line1 string
		if lipgloss.Width(headRaw)+2+cancelW <= innerW {
			pad := strings.Repeat(" ", innerW-lipgloss.Width(headRaw)-cancelW)
			line1 = lead + m.theme.StatusInfo.Render(headRaw) + pad + m.theme.Muted.Render(cancelHint)
		} else if availW := innerW - 2 - cancelW; availW >= 16 {
			trunc := truncateCleanEllipsis(headRaw, availW)
			pad := strings.Repeat(" ", innerW-lipgloss.Width(trunc)-cancelW)
			line1 = lead + m.theme.StatusInfo.Render(trunc) + pad + m.theme.Muted.Render(cancelHint)
		} else {
			line1 = lead + m.theme.StatusInfo.Render(truncateCleanEllipsis(headRaw, innerW))
		}

		out := []string{line1}
		if bodyBudget >= 7 && stepLine != "" {
			stepW := max(innerW-2, 8)
			out = append(out, lead+"  "+m.theme.Muted.Render(truncateCleanEllipsis(stepLine, stepW)))
		}
		if bodyBudget >= 10 && strings.TrimSpace(live.Text) != "" {
			if preview := cleanConversationText(live.Text); preview != "" {
				stepW := max(innerW-2, 8)
				out = append(out, lead+"  "+m.theme.Muted.Render(truncateCleanEllipsis(preview, stepW)))
			}
		}
		return out

	case m.mode == modeAsk:
		ai := m.askInput
		maxH := 3
		if bodyBudget < 10 {
			maxH = 1
		}
		ai.MaxHeight = maxH
		ai.SetWidth(innerW)
		viewLines := strings.Split(ai.View(), "\n")
		for len(viewLines) > 1 && strings.TrimSpace(tui.StripANSI(viewLines[len(viewLines)-1])) == "" {
			viewLines = viewLines[:len(viewLines)-1]
		}
		out := make([]string, 0, len(viewLines))
		for _, vl := range viewLines {
			out = append(out, lead+tui.Truncate(vl, innerW))
		}
		return out

	case m.hasPinnedNewRow():
		isCur := m.isRowActive(0)
		rowLead := m.cardLead(isCur)
		target := tui.SanitizeText(cmp.Or(m.newTargetHarness(), "assistant"))
		titleText := "+ Start new conversation in " + target
		if w < 48 {
			titleText = "+ Start new conversation"
		}
		const cleanSuffix = " · clean-slate session"
		const badgeText = "[Enter ↵]"
		titleStyle := m.theme.Title
		if isCur {
			titleStyle = m.theme.Cursor
		}

		badgeW := lipgloss.Width(badgeText)
		showCleanSuffix := w >= 72 && leadW+lipgloss.Width(titleText)+lipgloss.Width(cleanSuffix)+2+badgeW <= w

		var row0 string
		switch {
		case showCleanSuffix:
			leftW := lipgloss.Width(titleText) + lipgloss.Width(cleanSuffix)
			leftRendered := titleStyle.Render(titleText) + m.theme.Muted.Render(cleanSuffix)
			if isCur {
				gap := w - leadW - leftW - badgeW
				row0 = rowLead + leftRendered + strings.Repeat(" ", gap) + m.theme.KeyBadge.Render(badgeText)
			} else {
				row0 = rowLead + leftRendered
			}
		case isCur && leadW+lipgloss.Width(titleText)+2+badgeW <= w:
			gap := w - leadW - lipgloss.Width(titleText) - badgeW
			row0 = rowLead + titleStyle.Render(titleText) + strings.Repeat(" ", gap) + m.theme.KeyBadge.Render(badgeText)
		case isCur && w-leadW-2-badgeW >= 12:
			truncTitle := truncateCleanEllipsis(titleText, w-leadW-2-badgeW)
			gap := w - leadW - lipgloss.Width(truncTitle) - badgeW
			row0 = rowLead + titleStyle.Render(truncTitle) + strings.Repeat(" ", gap) + m.theme.KeyBadge.Render(badgeText)
		default:
			row0 = rowLead + titleStyle.Render(truncateCleanEllipsis(titleText, max(w-leadW, 1)))
		}

		if d := w - lipgloss.Width(row0); d > 0 {
			row0 += strings.Repeat(" ", d)
		}
		if zone.DefaultManager != nil {
			row0 = zone.Mark(rowZoneID(0), row0)
		}
		out := []string{row0}
		if summary := m.renderCompletedAskSummary(w); summary != "" {
			out = append(out, summary)
		}
		return out

	default:
		if summary := m.renderCompletedAskSummary(w); summary != "" {
			return []string{summary}
		}
		return nil
	}
}

func (m Model) renderCompletedAskSummary(w int) string {
	if m.lastAskQuery == "" || (len(m.rankedMatches) == 0 && m.askNotes == "") {
		return ""
	}
	word := "matches"
	if len(m.rankedMatches) == 1 {
		word = "match"
	}
	txt := fmt.Sprintf("? %s  (%d %s)", tui.SanitizeText(m.lastAskQuery), len(m.rankedMatches), word)
	const hint = "Esc:clear"
	if lipgloss.Width(txt)+2+lipgloss.Width(hint) <= w {
		pad := strings.Repeat(" ", w-lipgloss.Width(txt)-lipgloss.Width(hint))
		return m.theme.StatusInfo.Render(txt) + pad + m.theme.Muted.Render(hint)
	}
	return m.theme.StatusInfo.Render(truncateCleanEllipsis(txt, w))
}

func humanizeLiveProgress(target string, live agentquery.LiveSnapshot) (headline, stepLine string) {
	cleanTarget := cmp.Or(tui.SanitizeText(strings.TrimSpace(target)), "assistant")
	var (
		searches      int
		searchRunning bool
		reads         int
		readRunning   bool
		selected      int
	)
	for _, ev := range live.Tools {
		name := strings.TrimSpace(ev.Name)
		switch {
		case name == "search_conversations" || strings.HasSuffix(name, ":search_conversations") || strings.HasSuffix(name, "__search_conversations"):
			searches++
			if ev.Status == "running" {
				searchRunning = true
			}
		case name == "get_conversation_turns" || strings.HasSuffix(name, ":get_conversation_turns") || strings.HasSuffix(name, "__get_conversation_turns"):
			reads++
			if ev.Status == "running" {
				readRunning = true
			}
		case name == "select_conversations" || strings.HasSuffix(name, ":select_conversations") || strings.HasSuffix(name, "__select_conversations"):
			selected++
		}
	}

	stage := strings.ToLower(strings.TrimSpace(live.Stage))
	hasText := strings.TrimSpace(live.Text) != ""

	if searches == 0 && reads == 0 && selected == 0 {
		switch {
		case strings.HasPrefix(stage, "retrying"):
			headline = "Retrying " + cleanTarget + "…"
		case strings.Contains(stage, "streaming") || hasText:
			headline = "Ranking best matches…"
		default:
			headline = "Starting " + cleanTarget + "…"
		}
		return headline, headline
	}

	var steps []string
	if searches > 0 {
		if searchRunning {
			steps = append(steps, "⟳ Scanning conversations…")
			headline = "Scanning conversations…"
		} else {
			steps = append(steps, "✓ Scanned conversations")
			headline = "Scanned conversations"
		}
	}
	if reads > 0 {
		if readRunning {
			steps = append(steps, fmt.Sprintf("⟳ Reading candidate turns (%d)…", reads))
			headline = fmt.Sprintf("Reading candidate turns (%d)…", reads)
		} else {
			candWord := "candidates"
			if reads == 1 {
				candWord = "candidate"
			}
			steps = append(steps, fmt.Sprintf("✓ Read %d %s", reads, candWord))
			headline = fmt.Sprintf("Read %d %s", reads, candWord)
		}
	}
	if selected > 0 || strings.Contains(stage, "streaming") || hasText {
		steps = append(steps, "⟳ Ranking best matches…")
		headline = "Ranking best matches…"
	}
	return headline, strings.Join(steps, "  ·  ")
}

func (m Model) formatPositionBadge(scrollY, maxScroll int) string {
	startIdx := 0
	if m.hasPinnedNewRow() {
		startIdx = 1
	}
	convTotal := max(len(m.rows)-startIdx, 0)
	if convTotal == 0 {
		return ""
	}
	var base string
	if m.hasPinnedNewRow() && m.cursor == 0 {
		switch {
		case m.folderScope == folderThis && convTotal < len(m.allSessions):
			base = fmt.Sprintf("%d in folder", convTotal)
		case convTotal == 1:
			base = "1 chat"
		default:
			base = fmt.Sprintf("%d chats", convTotal)
		}
	} else {
		pos := min(max(m.cursor-startIdx+1, 1), convTotal)
		base = fmt.Sprintf("%d/%d", pos, convTotal)
	}
	if scrollY > 0 && maxScroll > 0 {
		pct := min(max((scrollY*100)/maxScroll, 1), 100)
		return fmt.Sprintf("%s · %d%%", base, pct)
	}
	return base
}

func (m Model) renderPinnedHeader(w, bodyBudget int, posBadge string) []string {
	var out []string

	// 1. Primary Action / Full-Width Ask & Progress Slot (above Recent conversations).
	primary := m.renderPrimarySlot(w, bodyBudget)
	out = append(out, primary...)
	if len(primary) > 0 && bodyBudget >= 11 {
		out = append(out, "")
	}

	// 2. Conversations Section Divider.
	if bodyBudget >= len(out)+2 {
		out = append(out, m.renderRecentDivider(w, posBadge))
	}

	// 3. Directly Attached Filter Strip (Folder, Source, When, Live, / filter).
	filterLines := m.renderFilterStrip(w)
	if bodyBudget >= len(out)+len(filterLines)+1 {
		out = append(out, filterLines...)
	}

	// 4. Breathing row between filter strip and conversation cards on roomy viewports.
	if bodyBudget >= 15 {
		out = append(out, "")
	}
	return out
}

func (m Model) renderRecentDivider(w int, posBadge string) string {
	prefix := "─ Recent conversations "
	shortPrefix := "─ Recent "
	if m.hasNarrowFilters() {
		prefix = "─ Filtered conversations "
		shortPrefix = "─ Filtered "
		var tags []string
		if m.filterHarness != "" {
			tags = append(tags, m.filterHarness)
		}
		if m.liveOnly {
			tags = append(tags, "● Live")
		}
		if m.whenFilter != whenAny {
			tags = append(tags, m.whenFilter.label())
		}
		if len(tags) > 0 {
			withTags := prefix + "· " + strings.Join(tags, " · ") + " "
			if lipgloss.Width(withTags)+lipgloss.Width(posBadge)+4 <= w {
				prefix = withTags
			}
		}
	}
	if posBadge != "" {
		suffix := " " + posBadge
		suffixW := lipgloss.Width(suffix)
		if prefixW := lipgloss.Width(prefix); prefixW+2+suffixW <= w {
			fill := strings.Repeat("─", w-prefixW-suffixW)
			return m.theme.Muted.Render(prefix + fill + suffix)
		}
		if shortW := lipgloss.Width(shortPrefix); shortW+2+suffixW <= w {
			fill := strings.Repeat("─", w-shortW-suffixW)
			return m.theme.Muted.Render(shortPrefix + fill + suffix)
		}
	}
	if prefixW := lipgloss.Width(prefix); w > prefixW {
		return m.theme.Muted.Render(prefix + strings.Repeat("─", w-prefixW))
	}
	if shortW := lipgloss.Width(shortPrefix); w > shortW {
		return m.theme.Muted.Render(shortPrefix + strings.Repeat("─", w-shortW))
	}
	return m.theme.Muted.Render(truncateCleanEllipsis("─ Recent", w))
}

func (m Model) renderNotesDivider(w int) string {
	const prefix = "── Assistant Notes "
	const suffix = " Esc to clear ──"
	prefixW := lipgloss.Width(prefix)
	suffixW := lipgloss.Width(suffix)
	if prefixW+2+suffixW <= w {
		fill := strings.Repeat("─", w-prefixW-suffixW)
		return m.theme.SubheadingBar.Render(prefix) + m.theme.Muted.Render(fill+suffix)
	}
	if w > prefixW {
		return m.theme.SubheadingBar.Render(prefix) + m.theme.Muted.Render(strings.Repeat("─", w-prefixW))
	}
	return m.theme.SubheadingBar.Render(truncateCleanEllipsis("── Assistant Notes", w))
}

func (m Model) lastRankedRowIndex() int {
	if len(m.rankedMatches) == 0 {
		return -1
	}
	return m.lastRankedIdx
}

func (m Model) computeLastRankedRowIndex() int {
	if len(m.rankedMatches) == 0 {
		return -1
	}
	rankedSet := make(map[string]bool, len(m.rankedMatches))
	for _, rm := range m.rankedMatches {
		rankedSet[sessionKey(rm.Harness, rm.SessionID)] = true
	}
	startIdx := 0
	if m.hasPinnedNewRow() {
		startIdx = 1
	}
	last := -1
	for i := startIdx; i < len(m.rows); i++ {
		if m.rows[i].kind == rowSession && rankedSet[m.rows[i].id] {
			last = i
		}
	}
	return last
}

func (m Model) feedGeomFor(w, viewportH int) *feedGeom {
	key := feedGeomKey{
		rowsRev:        m.rowsRev,
		rowsLen:        len(m.rows),
		hasPinned:      m.hasPinnedNewRow(),
		width:          w,
		viewportH:      viewportH,
		localPending:   m.localPending,
		allSessionsLen: len(m.allSessions),
		folderScope:    m.folderScope,
		askNotes:       m.askNotes,
		lastRankedIdx:  m.lastRankedRowIndex(),
		noColor:        m.theme.NoColor,
		inFlight:       m.inFlight,
	}
	var live agentquery.LiveSnapshot
	if m.inFlight {
		live = m.liveSnapshot()
		key.spinFrame = m.spinFrame % len(spinFrames)
		key.elapsedSec = max(int(time.Since(m.askStarted).Seconds()), 0)
		key.askTarget = cmp.Or(m.askTargetHarness, m.searchHarness(), "assistant")
		key.pendingPrompt = m.pendingPrompt
		key.liveStage = live.Stage
		key.liveText = live.Text
		if len(live.Tools) > 0 {
			var sb strings.Builder
			for _, ev := range live.Tools {
				sb.WriteString(ev.Name)
				sb.WriteByte(':')
				sb.WriteString(ev.Status)
				sb.WriteByte(';')
			}
			key.liveToolsSig = sb.String()
		}
	}
	if m.geomCache != nil {
		m.geomCache.mu.Lock()
		if m.geomCache.val != nil && m.geomCache.key == key {
			cached := m.geomCache.val
			m.geomCache.mu.Unlock()
			return cached
		}
		m.geomCache.mu.Unlock()
	}

	fg := m.buildFeedGeom(w, viewportH, false, 0)
	if fg.totalLines > viewportH && w >= 24 {
		gap := 1
		if w >= 36 {
			gap = 2
		}
		fg = m.buildFeedGeom(w-(gap+1), viewportH, true, gap)
	}

	if m.geomCache != nil {
		m.geomCache.mu.Lock()
		m.geomCache.key = key
		m.geomCache.val = fg
		m.geomCache.mu.Unlock()
	}
	return fg
}

func (m Model) buildFeedGeom(feedW, viewportH int, hasScrollbar bool, scrollbarGap int) *feedGeom {
	feedW = max(feedW, 12)
	viewportH = max(viewportH, 1)
	cardTextW := max(feedW-2, 10)

	startIdx := 0
	if m.hasPinnedNewRow() {
		startIdx = 1
	}
	feedRows := m.rows[startIdx:]

	items := make([]feedItem, 0, len(feedRows)*2+4)
	rowRanges := make([]rowLineRange, len(m.rows))
	rowRangeOK := make([]bool, len(m.rows))
	curLine := 0

	appendStatic := func(lines []string) {
		if len(lines) == 0 {
			return
		}
		items = append(items, feedItem{
			kind:   feedItemStatic,
			rowIdx: -1,
			start:  curLine,
			end:    curLine + len(lines),
			static: lines,
		})
		curLine += len(lines)
	}

	buildNotesLines := func() []string {
		mdLines := tui.RenderMarkdown(m.theme, m.askNotes, cardTextW)
		lines := make([]string, 0, len(mdLines)+1)
		lines = append(lines, "  "+m.renderNotesDivider(cardTextW))
		for _, ml := range mdLines {
			if ml == "" {
				lines = append(lines, "")
			} else {
				lines = append(lines, "  "+ml)
			}
		}
		return lines
	}

	lastRankedIdx := m.lastRankedRowIndex()
	if m.askNotes != "" && lastRankedIdx < 0 {
		appendStatic(buildNotesLines())
		if len(feedRows) > 0 {
			appendStatic([]string{""})
		}
	}

	if len(feedRows) == 0 && m.askNotes == "" {
		msg := "(no conversations found for this profile)"
		if m.localPending && len(m.allSessions) == 0 {
			msg = "Loading recent chats…"
		} else if m.folderScope == folderThis && len(m.allSessions) > 0 {
			msg = "(no conversations in this folder — press f for All)"
		}
		appendStatic([]string{"  " + m.theme.Muted.Render(truncateCleanEllipsis(msg, cardTextW))})
	}

	mFirstW := max(cardTextW-7, 4) // len("Match: ") == 7
	contW := max(cardTextW-2, 4)   // len("  ") == 2
	uFirstW := max(cardTextW-5, 4) // len("You: ") == 5
	blankSep := []string{""}

	for rowIdx := startIdx; rowIdx < len(m.rows); rowIdx++ {
		r := m.rows[rowIdx]
		var matchLines []string
		if r.matchText != "" {
			matchLines = wrapBoundedText(r.matchText, mFirstW, contW, 2)
		}
		maxUserLines := 3
		if r.hasDistinctReply {
			maxUserLines = 2
		}
		userLines := wrapBoundedText(r.userText, uFirstW, contW, maxUserLines)
		var replyLines []string
		if r.hasDistinctReply {
			rFirstW := max(cardTextW-r.replyPfxW, 4)
			replyLines = wrapBoundedText(r.replyText, rFirstW, contW, 3)
		}

		cardH := 1 + len(matchLines) + len(userLines) + len(replyLines)
		rng := rowLineRange{
			rowIdx: rowIdx,
			start:  curLine,
			end:    curLine + cardH,
		}
		rowRanges[rowIdx] = rng
		rowRangeOK[rowIdx] = true
		items = append(items, feedItem{
			kind:       feedItemCard,
			rowIdx:     rowIdx,
			start:      rng.start,
			end:        rng.end,
			matchLines: matchLines,
			userLines:  userLines,
			replyLines: replyLines,
		})
		curLine += cardH

		if m.askNotes != "" && rowIdx == lastRankedIdx {
			appendStatic(blankSep)
			appendStatic(buildNotesLines())
			if rowIdx+1 < len(m.rows) {
				appendStatic(blankSep)
			}
		} else if rowIdx+1 < len(m.rows) {
			appendStatic(blankSep)
		}
	}

	return &feedGeom{
		items:        items,
		rowRanges:    rowRanges,
		rowRangeOK:   rowRangeOK,
		totalLines:   curLine,
		viewportH:    viewportH,
		feedW:        feedW,
		hasScrollbar: hasScrollbar,
		scrollbarGap: scrollbarGap,
	}
}

func (m Model) assistantLabelStyle(harnessName string, isCurrent bool) lipgloss.Style {
	if m.theme.NoColor {
		return m.theme.Title
	}
	if isCurrent {
		return m.theme.StatusOK
	}
	switch strings.ToLower(strings.TrimSpace(harnessName)) {
	case "claude":
		return m.theme.PillWarn
	case "codex":
		return m.theme.StatusOK
	case "pi", "omp":
		return m.theme.KeyBadge
	case "agy", "antigravity", "gemini":
		return m.theme.HeadingBar
	case "opencode":
		return lipgloss.NewStyle().Bold(true).Foreground(lipgloss.ANSIColor(5))
	default:
		return m.theme.Title
	}
}

func workspaceParts(ws, homeDir string) (repoName, wtName string) {
	ws = strings.TrimSpace(ws)
	if ws == "" {
		return "", ""
	}
	clean := filepath.ToSlash(filepath.Clean(ws))
	if idx := strings.Index(clean, "/.worktrees/"); idx > 0 {
		repoRoot := filepath.FromSlash(clean[:idx])
		rest := clean[idx+len("/.worktrees/"):]
		slug, _, _ := strings.Cut(rest, "/")
		return shortFolderName(repoRoot, homeDir), truncateCleanEllipsis(tui.SanitizeText(strings.TrimSpace(slug)), 16)
	}
	return shortFolderName(ws, homeDir), ""
}

func (m Model) renderStyledCard(rowIdx int, r listRow, item feedItem, cardTextW int) []string {
	isCur := m.isRowActive(rowIdx)
	lead := m.cardLead(isCur)
	entry := r.entry
	hName := cmp.Or(r.hName, tui.SanitizeText(cmp.Or(strings.TrimSpace(entry.Harness), "assistant")))

	// 1. Top Labels Row: [harness] [· folder?] [missing folder?] · <age> ago  <action>
	asstRaw := "[" + hName + "]"
	if r.kind == rowCurrent {
		asstRaw = "[current · " + hName + "]"
	}
	leftPlainParts := make([]string, 0, 4)
	leftStyledParts := make([]string, 0, 4)
	leftPlainParts = append(leftPlainParts, asstRaw)
	leftStyledParts = append(leftStyledParts, m.assistantLabelStyle(hName, r.kind == rowCurrent).Render(asstRaw))

	if r.folderTag != "" {
		leftPlainParts = append(leftPlainParts, r.folderTag)
		leftStyledParts = append(leftStyledParts, m.theme.Muted.Render(r.folderTag))
	}
	if r.missing {
		const mRaw = "[missing folder]"
		leftPlainParts = append(leftPlainParts, mRaw)
		leftStyledParts = append(leftStyledParts, m.theme.StatusErr.Render(mRaw))
	}

	var timeRaw, timeStyled string
	switch {
	case r.kind == rowCurrent:
		timeRaw = r.timeStatic
		timeStyled = m.theme.StatusOK.Render(timeRaw)
	case r.peer != nil:
		timeRaw = r.timeStatic
		timeStyled = m.theme.StatusWarn.Render(timeRaw)
	case !entry.UpdatedAt.IsZero():
		timeRaw = "· " + formatRelTimeAgo(entry.UpdatedAt)
		timeStyled = m.theme.Muted.Render(timeRaw)
	}
	if timeRaw != "" {
		leftPlainParts = append(leftPlainParts, timeRaw)
		leftStyledParts = append(leftStyledParts, timeStyled)
	}

	leftPlain := strings.Join(leftPlainParts, " ")
	leftStyled := strings.Join(leftStyledParts, " ")

	line1 := leftStyled
	switch {
	case lipgloss.Width(leftPlain) > cardTextW:
		line1 = tui.Truncate(leftStyled, cardTextW)
	case isCur:
		if rightSeg := m.renderSelectedCardAction(r, hName, cardTextW-lipgloss.Width(leftPlain)); rightSeg != "" {
			line1 = leftStyled + rightSeg
		}
	case r.kind == rowCurrent && len(m.availableHarnesses) > 1:
		const hint = "←/→:handoff"
		remW := cardTextW - lipgloss.Width(leftPlain)
		if remW >= lipgloss.Width(hint)+2 {
			line1 = leftStyled + strings.Repeat(" ", remW-lipgloss.Width(hint)) + m.theme.Muted.Render(hint)
		}
	}

	totalH := 1 + len(item.matchLines) + len(item.userLines) + len(item.replyLines)
	cardLines := make([]string, 0, totalH)
	cardLines = append(cardLines, lead+line1)

	// 2. Match reason lines.
	const matchPfx = "Match: "
	const contIndent = "  "
	for i, ml := range item.matchLines {
		if i == 0 {
			cardLines = append(cardLines, lead+m.theme.StatusInfo.Render(matchPfx+ml))
		} else {
			cardLines = append(cardLines, lead+contIndent+m.theme.StatusInfo.Render(ml))
		}
	}

	// 3. User message lines ("You:").
	const youPfx = "You: "
	youStyle := m.theme.Title
	if isCur {
		youStyle = m.theme.Cursor
	}
	for i, ul := range item.userLines {
		if i == 0 {
			cardLines = append(cardLines, lead+youStyle.Render(youPfx)+m.theme.Text.Render(ul))
		} else {
			cardLines = append(cardLines, lead+contIndent+m.theme.Text.Render(ul))
		}
	}

	// 4. Assistant / latest reply lines ("<harness>:" or "Latest (you):").
	if len(item.replyLines) > 0 {
		replyPfxStyle := m.theme.Muted
		replyBodyStyle := m.theme.Muted
		if isCur {
			replyPfxStyle = m.theme.SubheadingBar
			replyBodyStyle = m.theme.Text
		}
		for i, rl := range item.replyLines {
			if i == 0 {
				cardLines = append(cardLines, lead+replyPfxStyle.Render(r.replyPfx)+replyBodyStyle.Render(rl))
			} else {
				cardLines = append(cardLines, lead+contIndent+replyBodyStyle.Render(rl))
			}
		}
	}

	return cardLines
}

func (m Model) renderSelectedCardAction(r listRow, hName string, remW int) string {
	maxActionW := remW - 2
	if maxActionW < 9 {
		return ""
	}
	const enterBadge = "[Enter ↵]"
	badgeW := lipgloss.Width(enterBadge)
	target := tui.SanitizeText(strings.TrimSpace(m.targetHarness()))

	if r.kind == rowCurrent {
		if target != "" && target != hName {
			leadText := fmt.Sprintf("⇄ Hand off %s → %s ", hName, target)
			if fullW := lipgloss.Width(leadText) + badgeW; fullW <= maxActionW {
				return strings.Repeat(" ", remW-fullW) + m.theme.StatusInfo.Render(leadText) + m.theme.KeyBadge.Render(enterBadge)
			}
			short := truncateCleanEllipsis(fmt.Sprintf("⇄ %s → %s", hName, target), maxActionW)
			return strings.Repeat(" ", remW-lipgloss.Width(short)) + m.theme.StatusInfo.Render(short)
		}
		if len(m.availableHarnesses) <= 1 {
			return ""
		}
		const hint = "←/→ to hand off"
		if lipgloss.Width(hint) <= maxActionW {
			return strings.Repeat(" ", remW-lipgloss.Width(hint)) + m.theme.StatusInfo.Render(hint)
		}
		return ""
	}

	effTarget := cmp.Or(target, hName)
	crossDir := r.crossDir
	tildeWS := r.tildeWS
	shortDir := r.shortDir

	if r.jumpLoc != nil && effTarget == hName {
		muxLabel := cmp.Or(tui.SanitizeText(r.jumpMux), tui.SanitizeText(r.jumpLoc.Mux), "mux")
		leadText := fmt.Sprintf("Jump to %s pane ", muxLabel)
		if fullW := lipgloss.Width(leadText) + badgeW; fullW <= maxActionW {
			return strings.Repeat(" ", remW-fullW) + m.theme.StatusOK.Render(leadText) + m.theme.KeyBadge.Render(enterBadge)
		}
		shortLead := fmt.Sprintf("Jump %s ", muxLabel)
		if fullW := lipgloss.Width(shortLead) + badgeW; fullW <= maxActionW {
			return strings.Repeat(" ", remW-fullW) + m.theme.StatusOK.Render(shortLead) + m.theme.KeyBadge.Render(enterBadge)
		}
		return strings.Repeat(" ", remW-badgeW) + m.theme.KeyBadge.Render(enterBadge)
	}

	if effTarget != "" && effTarget != hName {
		if crossDir && tildeWS != "" {
			pfx := fmt.Sprintf("⇄ Hand off %s → %s · ", hName, effTarget)
			if availPathW := maxActionW - lipgloss.Width(pfx) - 1 - badgeW; availPathW >= 10 {
				dispPath := middleEllipsizeClean(tildeWS, min(availPathW, 24))
				leadText := pfx + dispPath + " "
				if w := lipgloss.Width(leadText) + badgeW; w <= maxActionW {
					return strings.Repeat(" ", remW-w) + m.theme.StatusInfo.Render(leadText) + m.theme.KeyBadge.Render(enterBadge)
				}
			}
		}
		leadText := fmt.Sprintf("⇄ Hand off %s → %s ", hName, effTarget)
		if fullW := lipgloss.Width(leadText) + badgeW; fullW <= maxActionW {
			return strings.Repeat(" ", remW-fullW) + m.theme.StatusInfo.Render(leadText) + m.theme.KeyBadge.Render(enterBadge)
		}
		short := truncateCleanEllipsis(fmt.Sprintf("⇄ %s → %s", hName, effTarget), maxActionW)
		return strings.Repeat(" ", remW-lipgloss.Width(short)) + m.theme.StatusInfo.Render(short)
	}

	if crossDir {
		pfx := fmt.Sprintf("Resume in %s · ", effTarget)
		if tildeWS != "" {
			if availPathW := maxActionW - lipgloss.Width(pfx) - 1 - badgeW; availPathW >= 10 {
				dispPath := middleEllipsizeClean(tildeWS, min(availPathW, 28))
				leadText := pfx + dispPath + " "
				if w := lipgloss.Width(leadText) + badgeW; w <= maxActionW {
					return strings.Repeat(" ", remW-w) + m.theme.Muted.Render(leadText) + m.theme.KeyBadge.Render(enterBadge)
				}
			}
		}
		if shortDir != "" {
			leadWithAsst := fmt.Sprintf("Resume in %s · %s ", effTarget, shortDir)
			if w := lipgloss.Width(leadWithAsst) + badgeW; w <= maxActionW {
				return strings.Repeat(" ", remW-w) + m.theme.Muted.Render(leadWithAsst) + m.theme.KeyBadge.Render(enterBadge)
			}
			leadShort := fmt.Sprintf("· %s ", shortDir)
			if w := lipgloss.Width(leadShort) + badgeW; w <= maxActionW {
				return strings.Repeat(" ", remW-w) + m.theme.Muted.Render(leadShort) + m.theme.KeyBadge.Render(enterBadge)
			}
		}
	}

	leadText := fmt.Sprintf("Resume in %s ", effTarget)
	if w := lipgloss.Width(leadText) + badgeW; w <= maxActionW {
		return strings.Repeat(" ", remW-w) + m.theme.Muted.Render(leadText) + m.theme.KeyBadge.Render(enterBadge)
	}
	return strings.Repeat(" ", remW-badgeW) + m.theme.KeyBadge.Render(enterBadge)
}

func (m Model) renderFeedViewport(fg *feedGeom, scrollY int) []string {
	maxScroll := max(fg.totalLines-fg.viewportH, 0)
	off := min(max(scrollY, 0), maxScroll)
	end := off + fg.viewportH
	cardTextW := max(fg.feedW-2, 10)

	vis := make([]string, 0, fg.viewportH)
	for idx := fg.firstItemIntersecting(off); idx < len(fg.items); idx++ {
		item := fg.items[idx]
		if item.start >= end {
			break
		}
		var itemLines []string
		var zID string
		if item.kind == feedItemCard && item.rowIdx >= 0 && item.rowIdx < len(m.rows) {
			r := m.rows[item.rowIdx]
			zID = r.zoneID
			itemLines = m.renderStyledCard(item.rowIdx, r, item, cardTextW)
		} else {
			itemLines = item.static
		}
		from := min(max(off-item.start, 0), len(itemLines))
		to := min(max(end-item.start, from), len(itemLines))
		sl := make([]string, to-from)
		copy(sl, itemLines[from:to])

		if zID != "" || fg.hasScrollbar {
			for i := range sl {
				if lipgloss.Width(sl[i]) > fg.feedW {
					sl[i] = tui.Truncate(sl[i], fg.feedW)
				}
				if d := fg.feedW - lipgloss.Width(sl[i]); d > 0 {
					sl[i] += strings.Repeat(" ", d)
				}
			}
		}
		if zone.DefaultManager != nil && zID != "" && len(sl) > 0 {
			sl = strings.Split(zone.Mark(zID, strings.Join(sl, "\n")), "\n")
		}
		vis = append(vis, sl...)
	}

	for len(vis) < fg.viewportH {
		line := ""
		if fg.hasScrollbar {
			line = strings.Repeat(" ", fg.feedW)
		}
		vis = append(vis, line)
	}
	if len(vis) > fg.viewportH {
		vis = vis[:fg.viewportH]
	}

	if fg.hasScrollbar {
		bar := m.renderScrollbarCells(off, fg.viewportH, fg.totalLines)
		gapStr := strings.Repeat(" ", max(fg.scrollbarGap, 1))
		for i := range vis {
			vis[i] += gapStr + bar[i]
		}
	}
	return vis
}

func (m Model) renderScrollbarCells(scrollY, viewportH, totalLines int) []string {
	cells := make([]string, viewportH)
	if viewportH <= 0 {
		return cells
	}
	thumbH := max((viewportH*viewportH)/max(totalLines, 1), 1)
	thumbH = min(thumbH, viewportH)
	maxScroll := max(totalLines-viewportH, 1)
	travel := max(viewportH-thumbH, 0)
	clamped := min(max(scrollY, 0), maxScroll)
	thumbTop := (clamped*travel + maxScroll/2) / maxScroll
	if clamped > 0 && thumbTop == 0 && travel >= 2 {
		thumbTop = 1
	}
	if clamped < maxScroll && thumbTop == travel && travel >= 2 {
		thumbTop = travel - 1
	}

	thumbGlyph := m.theme.Cursor.Render("┃")
	trackGlyph := m.theme.Muted.Render("┊")
	if m.theme.NoColor {
		thumbGlyph = "┃"
		trackGlyph = "┊"
	}
	for i := range viewportH {
		if i >= thumbTop && i < thumbTop+thumbH {
			cells[i] = thumbGlyph
		} else {
			cells[i] = trackGlyph
		}
	}
	return cells
}

func (m Model) buildStatusDrawerLines(contentW int) []string {
	contentW = max(contentW, 12)
	target := tui.SanitizeText(cmp.Or(m.targetHarness(), "assistant"))
	var out []string
	out = append(out, tui.RenderSubheading(m.theme, "Session Status Preview (press i or Esc to return)", contentW)...)
	out = append(out, "  "+m.theme.Muted.Render("Assistant ")+m.theme.Title.Render(target))

	snap := m.currentPreview()
	if snap == nil {
		out = append(out, "", "  "+m.theme.Muted.Render("Loading session status…"))
		return out
	}
	out = append(out, statusview.CompactPostureLines(snap, m.theme, contentW)...)
	out = append(out, "")
	alerts := statusview.CompactAlertLines(snap, m.theme, contentW)
	if len(alerts) > 0 {
		out = append(out, alerts...)
	} else {
		out = append(out, "  "+m.theme.StatusOK.Render("✓ No alerts — ready to start"))
	}
	return out
}

func (m Model) renderStatusDrawer(w, availLines int) []string {
	availLines = max(availLines, 1)
	raw := m.buildStatusDrawerLines(w)
	hasScrollbar := len(raw) > availLines && w >= 24
	contentW := w
	gapStr := " "
	if hasScrollbar {
		if w >= 36 {
			contentW = w - 3
			gapStr = "  "
		} else {
			contentW = w - 2
		}
		raw = m.buildStatusDrawerLines(contentW)
	}
	maxScroll := max(len(raw)-availLines, 0)
	off := min(max(m.statusScrollY, 0), maxScroll)
	end := min(off+availLines, len(raw))

	vis := make([]string, 0, availLines)
	vis = append(vis, raw[off:end]...)
	for len(vis) < availLines {
		vis = append(vis, "")
	}
	if hasScrollbar {
		bar := m.renderScrollbarCells(off, availLines, len(raw))
		for i := range vis {
			if lipgloss.Width(vis[i]) > contentW {
				vis[i] = tui.Truncate(vis[i], contentW)
			}
			if d := contentW - lipgloss.Width(vis[i]); d > 0 {
				vis[i] += strings.Repeat(" ", d)
			}
			vis[i] += gapStr + bar[i]
		}
	}
	return vis
}

func shortFolderName(ws, homeDir string) string {
	tilde := strings.TrimSpace(fsutil.Tilde(ws, homeDir))
	if tilde == "" || tilde == "~" || tilde == "/" || tilde == "." {
		return ""
	}
	base := filepath.Base(tilde)
	if base == "" || base == "." || base == "/" || base == "~" {
		return ""
	}
	return truncateCleanEllipsis(tui.SanitizeText(base), 16)
}

func (m Model) renderConfirmPanel(w int) []string {
	e := m.confirmEntry
	target := tui.SanitizeText(cmp.Or(m.confirmAction.TargetHarness, m.targetHarness(), e.Harness))
	var out []string
	out = append(out, tui.RenderSubheading(m.theme, "Continue Conversation", w)...)
	out = append(out, m.theme.Title.Render(truncateCleanEllipsis(fmt.Sprintf("Assistant: %s → %s  ID: %s", e.Harness, target, e.SessionID), w)))
	ws := fsutil.Tilde(e.Workspace, m.cfg.HomeDir)
	out = append(out, m.theme.Text.Render(truncateCleanEllipsis("Folder: "+middleEllipsizeClean(ws, max(w-10, 12)), w)))
	if e.Title != "" {
		out = append(out, m.theme.Muted.Render(truncateCleanEllipsis("Title: "+displaySessionTitle(e.Title, e.LastTurnSnippet, e.FirstUserSnippet, e.SessionID), w)))
	}
	if m.confirmSame {
		if target != e.Harness {
			out = append(out, m.theme.StatusInfo.Render(truncateCleanEllipsis("Same folder — will carry context from "+e.Harness+" into "+target+".", w)))
		} else {
			out = append(out, m.theme.StatusInfo.Render(truncateCleanEllipsis("Same folder — will restart in place and resume this conversation.", w)))
		}
	} else {
		out = append(out, m.theme.StatusWarn.Render(truncateCleanEllipsis("Cross-directory — will reopen in "+middleEllipsizeClean(ws, max(w-36, 12))+" with "+target+".", w)))
	}
	if m.confirmPeer != nil {
		b := tui.Banner{
			Level:   tui.BannerWarn,
			Message: fmt.Sprintf("Active in another window: PID %d is already running %s in this folder", m.confirmPeer.PID, m.confirmPeer.Harness),
		}
		out = append(out, strings.Split(b.Render(m.theme, w), "\n")...)
	}
	return out
}

func (m Model) renderDiagDrawer(w int) []string {
	d := m.lastDiag
	var out []string
	out = append(out, tui.RenderSubheading(m.theme, "Search Details (redacted)", w)...)
	meta := fmt.Sprintf("assistant=%s exit=%d dur=%s tools=%d",
		tui.SanitizeText(d.Harness), d.ExitCode, d.Duration.Round(time.Millisecond), len(d.ToolCalls))
	out = append(out, m.theme.Muted.Render(truncateCleanEllipsis(meta, w)))
	if strings.TrimSpace(d.StderrTail) != "" {
		out = append(out, m.theme.Muted.Render(truncateCleanEllipsis("stderr: "+tui.SanitizeText(strings.TrimSpace(d.StderrTail)), w)))
	}
	return out
}

func (m Model) provenanceSummary() string {
	if m.localPending {
		return "Loading recent chats…"
	}
	total := len(m.allSessions)
	shown := m.filteredSessionCount
	if m.cfg.CurrentSession != nil && total == 0 {
		total = 1
		shown = 1
	}
	var chatPart string
	switch {
	case shown < total:
		chatLabel := "chats"
		if total == 1 {
			chatLabel = "chat"
		}
		chatPart = fmt.Sprintf("%d of %d %s", shown, total, chatLabel)
	case total == 1:
		chatPart = "1 chat"
	default:
		chatPart = fmt.Sprintf("%d chats", total)
	}
	parts := []string{chatPart}
	if m.truncated {
		parts = append(parts, fmt.Sprintf("capped at %d", conversation.DefaultMaxSessions))
	}
	if len(m.skippedHarness) > 0 {
		keys := make([]string, 0, len(m.skippedHarness))
		for k := range m.skippedHarness {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("skipped %s: %s", k, m.skippedHarness[k]))
		}
	}
	if len(m.warnings) > 0 {
		keys := make([]string, 0, len(m.warnings))
		for k := range m.warnings {
			keys = append(keys, k)
		}
		slices.Sort(keys)
		for _, k := range keys {
			parts = append(parts, fmt.Sprintf("%s: %s", k, conversation.SanitizeControlChars(m.warnings[k])))
		}
	}
	return strings.Join(parts, " · ")
}

func (m Model) hasExtraProvenance() bool {
	return !m.localPending && (m.truncated || len(m.skippedHarness) > 0 || len(m.warnings) > 0)
}

func (m Model) footerHints(w int, hasHeaderSettings bool) []string {
	return m.footerHintsForCursor(w, hasHeaderSettings, m.cursor)
}

func (m Model) footerHintsForCursor(w int, hasHeaderSettings bool, cursor int) []string {
	var hints []string
	switch {
	case m.mode == modeAirGapConfirm:
		hints = []string{"y:allow", "n:cancel", "esc:back"}
	case m.mode == modeConfirm:
		hints = []string{"enter/y:continue", "n/esc:back"}
	case m.showStatus && m.cfg.LaunchPreview != nil:
		hints = []string{"i/enter/esc:back"}
		if len(m.availableHarnesses) > 1 {
			hints = append(hints, "←/→:assistant")
		}
		hints = append(hints, "↑/↓:scroll")
	case m.inFlight:
		hints = []string{"↑/↓:move", "enter:open", "esc:cancel"}
		if m.lastDiag != nil {
			hints = append(hints, "d:details")
		}
	case m.mode == modeFilter:
		doneHint := "tab/esc:back"
		if m.filterInput.Value() != "" {
			doneHint = "tab/esc:done"
		}
		hints = []string{"enter:open", "↑/↓:move", doneHint}
	case m.mode == modeAsk:
		hints = []string{"enter:search", "↑/↓:move", "esc:back"}
	default:
		escHint := "esc:quit"
		if m.cfg.Embedded {
			escHint = "esc:close"
		}
		if m.cfg.ShowNewRow && cursor == 0 {
			if w >= narrowBreakpoint {
				hints = []string{"enter:new"}
				if len(m.availableHarnesses) > 1 {
					hints = append(hints, "←/→:assistant")
				}
				hints = append(hints, "/:filter")
				if m.canAskLLM() {
					hints = append(hints, "?:search")
				}
				if m.cfg.LaunchPreview != nil {
					hints = append(hints, "i:status")
				}
				if !m.cfg.Embedded && !hasHeaderSettings {
					hints = append(hints, "Shift+O:settings")
				}
				hints = append(hints, escHint)
			} else {
				hints = []string{"enter:new", "/:filter"}
				if m.cfg.LaunchPreview != nil {
					hints = append(hints, "i:status")
				}
				hints = append(hints, escHint)
			}
		} else {
			if w >= narrowBreakpoint {
				hints = []string{"enter:open"}
				if len(m.availableHarnesses) > 1 {
					hints = append(hints, "←/→:assistant")
				}
				hints = append(hints, "/:filter")
				if m.canAskLLM() {
					hints = append(hints, "?:search")
				}
				hints = append(hints, "f:folder", "a:from", "s:live", "t:when")
				if m.hasNarrowFilters() {
					hints = append(hints, "c:clear")
				}
				if m.cfg.LaunchPreview != nil {
					hints = append(hints, "i:status")
				}
				if m.lastDiag != nil {
					hints = append(hints, "d:details")
				}
				hints = append(hints, escHint)
			} else {
				hints = []string{"enter:open", "/:filter"}
				if m.cfg.LaunchPreview != nil {
					hints = append(hints, "i:status")
				}
				hints = append(hints, escHint)
			}
		}
	}
	return hints
}

func (m Model) renderBottomLines(w, h int, hasHeaderSettings bool) []string {
	if m.cfg.Embedded {
		return nil
	}
	var prefix []string
	if h >= 14 {
		prefix = append(prefix, tui.RenderDivider(m.theme, w))
	}

	hints := m.footerHints(w, hasHeaderSettings)
	prov := m.provenanceSummary()
	leftWide := tui.RenderKeyHints(m.theme, strings.Join(hints, "  "), w)
	leftTight := tui.RenderKeyHints(m.theme, strings.Join(hints, " "), w)
	provStyled := m.theme.Muted.Render(prov)

	canFitOneLine := true
	if m.hasExtraProvenance() && m.mode == modeList && !m.showStatus && !m.inFlight && m.cfg.ShowNewRow && m.cursor == 0 {
		cardHints := m.footerHintsForCursor(w, hasHeaderSettings, 1)
		cardTight := tui.RenderKeyHints(m.theme, strings.Join(cardHints, " "), w)
		if joinLR(cardTight, provStyled, w) == "" {
			canFitOneLine = false
		}
	}

	if canFitOneLine {
		if joined := joinLR(leftWide, provStyled, w); joined != "" {
			return append(prefix, joined)
		}
		if joined := joinLR(leftTight, provStyled, w); joined != "" {
			return append(prefix, joined)
		}
	}
	if m.hasExtraProvenance() {
		return append(prefix,
			m.theme.Muted.Render(truncateCleanEllipsis(prov, w)),
			leftWide,
		)
	}
	return append(prefix, leftWide)
}
