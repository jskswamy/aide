// Package usageview implements the shared multi-view BubbleTea usage dashboard
// and pure-Go chart renderers for standalone `aide usage`, `aide config` Area 5,
// and compact `Ctrl+]` modal Tab 3 widgets.
package usageview

import (
	"fmt"
	"math"
	"slices"
	"strings"
	"time"

	"github.com/charmbracelet/lipgloss"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/usage"
)

// KPIWindow summarizes spend, tokens, and cache-hit efficiency for a time span.
type KPIWindow struct {
	Title       string
	CostUSD     float64
	TotalTokens int64
	InputTokens int64
	CacheCreate int64
	CacheRead   int64
}

// ComputeKPIs computes Today, Last 7d, Last 30d, and All Time KPI windows
// using inclusive local calendar date ranges against now.
func ComputeKPIs(rep usage.Report, now time.Time) [4]KPIWindow {
	if now.IsZero() {
		now = time.Now()
	}
	local := now.In(time.Local)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.Local)
	start7 := today.AddDate(0, 0, -6)
	start30 := today.AddDate(0, 0, -29)
	todayStr := today.Format("2006-01-02")

	wins := [4]KPIWindow{
		{Title: "Today"},
		{Title: "Last 7d"},
		{Title: "Last 30d"},
		{
			Title:       "All Time",
			CostUSD:     rep.TotalCostUSD,
			TotalTokens: rep.TotalTokens,
			InputTokens: rep.InputTokens,
			CacheCreate: rep.CacheCreate,
			CacheRead:   rep.CacheRead,
		},
	}

	addDay := func(w *KPIWindow, d usage.PeriodEntry) {
		w.CostUSD += d.TotalCostUSD
		w.TotalTokens += d.TotalTokens
		w.InputTokens += d.InputTokens
		w.CacheCreate += d.CacheCreate
		w.CacheRead += d.CacheRead
	}

	for _, d := range rep.Days {
		if d.Period == todayStr {
			addDay(&wins[0], d)
		}
		dt, err := time.ParseInLocation("2006-01-02", d.Period, time.Local)
		if err != nil {
			continue
		}
		if !dt.Before(start7) && !dt.After(today) {
			addDay(&wins[1], d)
		}
		if !dt.Before(start30) && !dt.After(today) {
			addDay(&wins[2], d)
		}
	}
	return wins
}

// CacheHitPercent returns cacheRead / (input + cacheCreate + cacheRead) * 100
// clamped to [0, 100], or (0, false) when the denominator is <= 0.
func CacheHitPercent(input, cacheCreate, cacheRead int64) (float64, bool) {
	denom := input + cacheCreate + cacheRead
	if denom <= 0 {
		return 0, false
	}
	pct := float64(cacheRead) / float64(denom) * 100.0
	if pct < 0 {
		pct = 0
	} else if pct > 100 {
		pct = 100
	}
	return pct, true
}

// FormatCacheHit formats the cache-hit percentage or "—" when unavailable.
func FormatCacheHit(input, cacheCreate, cacheRead int64, noColor bool) string {
	pct, ok := CacheHitPercent(input, cacheCreate, cacheRead)
	if !ok {
		if noColor {
			return "-"
		}
		return "—"
	}
	if noColor {
		return fmt.Sprintf("%.0f%% cache", pct)
	}
	return fmt.Sprintf("%.0f%%⚡", pct)
}

// CompactTokens formats token counts compactly (e.g., 14.2M, 88.4K, 920).
func CompactTokens(n int64) string {
	neg := ""
	if n < 0 {
		neg = "-"
		n = -n
	}
	switch {
	case n >= 1_000_000_000:
		return fmt.Sprintf("%s%.1fB", neg, float64(n)/1_000_000_000)
	case n >= 1_000_000:
		return fmt.Sprintf("%s%.1fM", neg, float64(n)/1_000_000)
	case n >= 1_000:
		return fmt.Sprintf("%s%.1fK", neg, float64(n)/1_000)
	default:
		return fmt.Sprintf("%s%d", neg, n)
	}
}

// FormatUSD formats a USD amount with thousands separators (e.g. $2,013.71).
func FormatUSD(v float64) string {
	if math.IsNaN(v) || math.IsInf(v, 0) {
		return "$0.00"
	}
	neg := ""
	if v < 0 {
		neg = "-"
		v = -v
	}
	raw := fmt.Sprintf("%.2f", v)
	whole, frac, _ := strings.Cut(raw, ".")
	if len(whole) <= 3 {
		return neg + "$" + whole + "." + frac
	}
	var b strings.Builder
	b.WriteString(neg)
	b.WriteByte('$')
	rem := len(whole) % 3
	if rem > 0 {
		b.WriteString(whole[:rem])
	}
	for i := rem; i < len(whole); i += 3 {
		if i > 0 {
			b.WriteByte(',')
		}
		b.WriteString(whole[i : i+3])
	}
	b.WriteByte('.')
	b.WriteString(frac)
	return b.String()
}

// ZeroFilledDailySeries returns count consecutive local calendar days ending on
// today, zero-filling any missing dates.
func ZeroFilledDailySeries(days []usage.PeriodEntry, now time.Time, count int, metricCost bool) ([]string, []float64) {
	if count <= 0 {
		return nil, nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	local := now.In(time.Local)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.Local)
	byDate := make(map[string]float64, len(days))
	for _, d := range days {
		if metricCost {
			byDate[d.Period] += d.TotalCostUSD
		} else {
			byDate[d.Period] += float64(d.TotalTokens)
		}
	}
	labels := make([]string, count)
	vals := make([]float64, count)
	start := today.AddDate(0, 0, -(count - 1))
	for i := range count {
		ds := start.AddDate(0, 0, i).Format("2006-01-02")
		labels[i] = ds
		vals[i] = byDate[ds]
	}
	return labels, vals
}

// RenderHBar renders a horizontal proportional bar of width cells.
func RenderHBar(theme tui.Theme, fraction float64, width int, style lipgloss.Style) string {
	if width <= 0 {
		return ""
	}
	if math.IsNaN(fraction) || fraction < 0 {
		fraction = 0
	} else if fraction > 1 {
		fraction = 1
	}
	filled := int(math.Round(fraction * float64(width)))
	if fraction > 0 && filled == 0 {
		filled = 1
	}
	if filled > width {
		filled = width
	}
	empty := width - filled
	if theme.NoColor {
		return strings.Repeat("#", filled) + strings.Repeat("-", empty)
	}
	return style.Render(strings.Repeat("█", filled)) + theme.Muted.Render(strings.Repeat("░", empty))
}

// RenderStackedTokenBar renders a 3-segment proportional bar for Input / Output / Cache tokens.
func RenderStackedTokenBar(theme tui.Theme, input, output, cache int64, width int) string {
	if width <= 0 {
		return ""
	}
	total := input + output + cache
	if total <= 0 {
		if theme.NoColor {
			return strings.Repeat("-", width)
		}
		return theme.Muted.Render(strings.Repeat("░", width))
	}
	inW := int(math.Round(float64(input) / float64(total) * float64(width)))
	outW := int(math.Round(float64(output) / float64(total) * float64(width)))
	if input > 0 && inW == 0 {
		inW = 1
	}
	if output > 0 && outW == 0 && inW < width {
		outW = 1
	}
	if inW+outW > width {
		outW = max(width-inW, 0)
	}
	cacheW := max(width-inW-outW, 0)
	if theme.NoColor {
		return strings.Repeat("I", inW) + strings.Repeat("O", outW) + strings.Repeat("C", cacheW)
	}
	return theme.StatusInfo.Render(strings.Repeat("█", inW)) +
		theme.StatusOK.Render(strings.Repeat("▓", outW)) +
		theme.StatusWarn.Render(strings.Repeat("░", cacheW))
}

var (
	sparkUnicode = []rune{'▁', '▂', '▃', '▄', '▅', '▆', '▇', '█'}
	sparkASCII   = []rune{'.', '_', '-', '=', '+', '*', '#', '#'}
)

// RenderSparkline renders values as a single-line sparkline with ASCII fallback under NoColor.
func RenderSparkline(theme tui.Theme, values []float64) string {
	if len(values) == 0 {
		return ""
	}
	maxVal := 0.0
	for _, v := range values {
		if v > maxVal {
			maxVal = v
		}
	}
	glyphs := sparkUnicode
	if theme.NoColor {
		glyphs = sparkASCII
	}
	var sb strings.Builder
	for _, v := range values {
		if v <= 0 || maxVal <= 0 {
			sb.WriteRune(glyphs[0])
			continue
		}
		idx := int(math.Round((v / maxVal) * float64(len(glyphs)-1)))
		if idx < 0 {
			idx = 0
		} else if idx >= len(glyphs) {
			idx = len(glyphs) - 1
		}
		sb.WriteRune(glyphs[idx])
	}
	if theme.NoColor {
		return sb.String()
	}
	return theme.StatusInfo.Render(sb.String())
}

// RenderActiveBlockBar renders the live 5-hour billing block progress bar and
// optional projection, returning "" if blk is nil, inactive, or already ended.
func RenderActiveBlockBar(theme tui.Theme, blk *usage.BillingBlock, now time.Time, maxW int) string {
	if blk == nil || !blk.IsActive {
		return ""
	}
	if now.IsZero() {
		now = time.Now()
	}
	if !now.Before(blk.EndTime) {
		return ""
	}
	totalDur := blk.EndTime.Sub(blk.StartTime)
	if totalDur <= 0 {
		return ""
	}
	elapsed := now.Sub(blk.StartTime)
	if elapsed < 0 {
		elapsed = 0
	}
	frac := float64(elapsed) / float64(totalDur)
	if frac > 1 {
		frac = 1
	}
	rem := blk.EndTime.Sub(now)
	remLabel := formatShortDuration(rem)

	barW := 16
	if maxW < 64 {
		barW = 10
	} else if maxW < 84 {
		barW = 12
	}
	bar := RenderHBar(theme, frac, barW, theme.StatusOK)

	arrow := "→"
	if theme.NoColor {
		arrow = "->"
	}
	meta := fmt.Sprintf(" %.0f%% (%s left) · %s", frac*100, remLabel, FormatUSD(blk.CostUSD))
	if blk.HasProjection {
		meta += fmt.Sprintf(" · %s/hr %s ~%s", FormatUSD(blk.BurnRateCostPerHour), arrow, FormatUSD(blk.ProjectedTotalCostUSD))
	}
	prefix := "Active 5h Block: "
	if maxW < 84 {
		prefix = "5h Block: "
	}
	if theme.NoColor {
		return tui.Truncate(prefix+bar+meta, maxW)
	}
	return tui.Truncate(theme.Title.Render(prefix)+bar+theme.Text.Render(meta), maxW)
}

func formatShortDuration(d time.Duration) string {
	if d < time.Minute {
		return "<1m"
	}
	h := int(d / time.Hour)
	m := int((d % time.Hour) / time.Minute)
	if h > 0 {
		return fmt.Sprintf("%dh%02dm", h, m)
	}
	return fmt.Sprintf("%dm", m)
}

// RenderVBarChart renders a multi-row vertical bar chart with Y-axis labels and
// X-axis boundary ticks, safely bounded to width x height.
func RenderVBarChart(theme tui.Theme, labels []string, values []float64, width, height int, isCost bool) []string {
	if len(values) == 0 || width < 20 || height < 3 {
		return nil
	}
	yLabelW := 8
	plotW := max(width-yLabelW-2, 4)

	// Pick bar width and gap dynamically so Weekly/Monthly charts with few bars
	// fill space gracefully instead of rendering 1-char slivers.
	barW, barGap := 1, 0
	switch {
	case len(values) <= 4 && len(values)*6 <= plotW:
		barW, barGap = 4, 2
	case len(values) <= 8 && len(values)*5 <= plotW:
		barW, barGap = 3, 2
	case len(values) <= 14 && len(values)*3 <= plotW:
		barW, barGap = 2, 1
	case len(values)*2 <= plotW:
		barW, barGap = 1, 1
	}
	barStep := barW + barGap
	maxBars := max(plotW/barStep, 1)
	startIdx := 0
	if len(values) > maxBars {
		startIdx = len(values) - maxBars
	}
	visLabels := labels[startIdx:]
	visVals := values[startIdx:]

	maxVal := 0.0
	for _, v := range visVals {
		if v > maxVal {
			maxVal = v
		}
	}
	formatAxis := func(v float64) string {
		if isCost {
			if v >= 10000 {
				return fmt.Sprintf("$%.1fK", v/1000)
			}
			if v >= 1000 {
				return fmt.Sprintf("$%s", usage.FormatCount(int64(math.Round(v))))
			}
			return fmt.Sprintf("$%.0f", v)
		}
		return CompactTokens(int64(v))
	}

	barChar := "█"
	halfChar := "▄"
	axisV := "│"
	axisH := "─"
	if theme.NoColor {
		barChar = "#"
		halfChar = "="
		axisV = "|"
		axisH = "-"
	}

	rows := make([]string, 0, height+2)
	for r := height - 1; r >= 0; r-- {
		var yLbl string
		switch r {
		case height - 1:
			yLbl = formatAxis(maxVal)
		case height / 2:
			yLbl = formatAxis(maxVal / 2)
		case 0:
			yLbl = formatAxis(0)
		}
		var plot strings.Builder
		for i, v := range visVals {
			cell := " "
			if maxVal > 0 && v > 0 {
				scaled := (v / maxVal) * float64(height)
				full := float64(r + 1)
				half := float64(r) + 0.45
				switch {
				case scaled >= full:
					cell = barChar
				case scaled >= half || r == 0:
					// Guarantee any non-zero value renders at least a half-block
					// on the bottom row so small months/weeks are never invisible.
					cell = halfChar
				}
			}
			plot.WriteString(strings.Repeat(cell, barW))
			if barGap > 0 && i < len(visVals)-1 {
				plot.WriteString(strings.Repeat(" ", barGap))
			}
		}
		yStr := fmt.Sprintf("%*s %s", yLabelW, tui.Truncate(yLbl, yLabelW), axisV)
		if theme.NoColor {
			rows = append(rows, tui.Truncate(yStr+plot.String(), width))
		} else {
			rows = append(rows, tui.Truncate(theme.Muted.Render(yStr)+theme.StatusInfo.Render(plot.String()), width))
		}
	}

	barsW := len(visVals)*barW + max(len(visVals)-1, 0)*barGap
	first, last := "", ""
	if len(visLabels) > 0 {
		first = shortPeriodLabel(visLabels[0])
		last = shortPeriodLabel(visLabels[len(visLabels)-1])
	}
	axisW := barsW
	if len(visLabels) > 1 {
		minLabelAxis := len(first) + len(last) + 2
		if minLabelAxis > axisW && minLabelAxis <= plotW {
			axisW = minLabelAxis
		}
	}
	xAxis := strings.Repeat(" ", yLabelW+1) + strings.Repeat(axisH, axisW+1)
	rows = append(rows, theme.Muted.Render(tui.Truncate(xAxis, width)))

	if len(visLabels) == 1 {
		tickLine := strings.Repeat(" ", yLabelW+2) + first
		rows = append(rows, theme.Muted.Render(tui.Truncate(tickLine, width)))
	} else if len(visLabels) > 1 {
		gap := max(axisW-len(first)-len(last), 2)
		tickLine := strings.Repeat(" ", yLabelW+2) + first + strings.Repeat(" ", gap) + last
		rows = append(rows, theme.Muted.Render(tui.Truncate(tickLine, width)))
	}
	return rows
}

func shortPeriodLabel(p string) string {
	if len(p) == 10 && p[4] == '-' && p[7] == '-' {
		return p[5:]
	}
	return p
}

// RenderCalendarHeatmap renders a 7-row (Mon..Sun) x N-week spend/token heatmap
// scaled by quartiles of non-zero daily values.
func RenderCalendarHeatmap(theme tui.Theme, days []usage.PeriodEntry, now time.Time, width int, isCost bool) []string {
	if width < 50 {
		return nil
	}
	if now.IsZero() {
		now = time.Now()
	}
	local := now.In(time.Local)
	today := time.Date(local.Year(), local.Month(), local.Day(), 0, 0, 0, 0, time.Local)

	// Align end of grid to the Sunday of today's ISO week.
	offsetFromMon := (int(today.Weekday()) + 6) % 7 // Mon=0 .. Sun=6
	currentMon := today.AddDate(0, 0, -offsetFromMon)

	maxWeeks := min((width-8)/2, 16)
	if maxWeeks < 4 {
		return nil
	}
	startMon := currentMon.AddDate(0, 0, -(maxWeeks-1)*7)

	byDate := make(map[string]float64, len(days))
	for _, d := range days {
		if isCost {
			byDate[d.Period] += d.TotalCostUSD
		} else {
			byDate[d.Period] += float64(d.TotalTokens)
		}
	}

	var nonZero []float64
	for w := range maxWeeks {
		for dow := range 7 {
			dt := startMon.AddDate(0, 0, w*7+dow)
			if dt.After(today) {
				continue
			}
			if v := byDate[dt.Format("2006-01-02")]; v > 0 {
				nonZero = append(nonZero, v)
			}
		}
	}
	slices.Sort(nonZero)

	quartile := func(p float64) float64 {
		if len(nonZero) == 0 {
			return 0
		}
		idx := int(math.Floor(p * float64(len(nonZero)-1)))
		return nonZero[idx]
	}
	q1, q2, q3 := quartile(0.25), quartile(0.50), quartile(0.75)

	levelFor := func(v float64) int {
		switch {
		case v <= 0:
			return 0
		case v <= q1:
			return 1
		case v <= q2:
			return 2
		case v <= q3:
			return 3
		default:
			return 4
		}
	}

	asciiGlyphs := []string{".", "o", "O", "#", "@"}
	uniGlyphs := []string{"·", "░", "▒", "▓", "█"}
	dayNames := []string{"Mon", "Tue", "Wed", "Thu", "Fri", "Sat", "Sun"}

	renderCell := func(level int) string {
		if theme.NoColor {
			return asciiGlyphs[level]
		}
		g := uniGlyphs[level]
		switch level {
		case 0:
			return theme.Muted.Render(g)
		case 1:
			return theme.Text.Render(g)
		case 2:
			return theme.StatusInfo.Render(g)
		case 3:
			return theme.StatusOK.Render(g)
		default:
			return theme.StatusWarn.Render(g)
		}
	}

	out := make([]string, 0, 10)
	title := fmt.Sprintf("Activity Heatmap (%dw)", maxWeeks)
	legend := "less " + strings.Join([]string{renderCell(0), renderCell(1), renderCell(2), renderCell(3), renderCell(4)}, "") + " more"
	out = append(out, tui.Truncate(theme.Title.Render(title)+"  "+theme.Muted.Render(legend), width))

	// Month header aligned to week columns (2 chars per week column).
	monthBuf := make([]byte, maxWeeks*2)
	for i := range monthBuf {
		monthBuf[i] = ' '
	}
	var prevMonth time.Month
	lastLabelEnd := -1
	for w := range maxWeeks {
		mon := startMon.AddDate(0, 0, w*7)
		m := mon.Month()
		if m != prevMonth && w*2 >= lastLabelEnd {
			abbr := mon.Format("Jan")
			pos := w * 2
			if pos+len(abbr) <= len(monthBuf) {
				copy(monthBuf[pos:], abbr)
				lastLabelEnd = pos + len(abbr) + 1
			}
			prevMonth = m
		}
	}
	monthLine := "     " + strings.TrimRight(string(monthBuf), " ")
	out = append(out, theme.Muted.Render(tui.Truncate(monthLine, width)))

	for dow := range 7 {
		var row strings.Builder
		lbl := fmt.Sprintf(" %-3s ", dayNames[dow])
		if theme.NoColor {
			row.WriteString(lbl)
		} else {
			row.WriteString(theme.Muted.Render(lbl))
		}
		for w := range maxWeeks {
			dt := startMon.AddDate(0, 0, w*7+dow)
			if dt.After(today) {
				row.WriteString("  ")
				continue
			}
			v := byDate[dt.Format("2006-01-02")]
			row.WriteString(renderCell(levelFor(v)))
			row.WriteByte(' ')
		}
		out = append(out, tui.Truncate(row.String(), width))
	}
	return out
}
