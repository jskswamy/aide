package statusview

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"
	"sync/atomic"

	tea "charm.land/bubbletea/v2"
	"charm.land/lipgloss/v2"
	"filippo.io/age/plugin"
	"github.com/charmbracelet/colorprofile"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/yubikey"
	zone "github.com/lrstanley/bubblezone/v2"
)

var statusViewZoneSeq uint64

// Mode controls standalone vs embedded keybindings and chrome.
type Mode int

const (
	// ModeStandalone powers interactive `aide status`.
	ModeStandalone Mode = iota
	// ModeEmbedded embeds statusview inside a parent TUI shell (e.g. modal Tab 5).
	ModeEmbedded
)

// TargetSection identifies a settings destination when pressing Enter on a status section.
type TargetSection string

// Target settings destinations mapped from statusview sections.
const (
	SectionGeneral   TargetSection = "general"
	SectionProviders TargetSection = "providers"
	SectionAccess    TargetSection = "access"
	SectionTools     TargetSection = "tools"
	SectionHealth    TargetSection = "health"
)

// Config configures statusview.New.
type Config struct {
	Mode             Mode
	Theme            tui.Theme
	Snapshot         *status.Snapshot
	HideHeader       bool
	OnOpenSection    func(TargetSection) tea.Cmd
	OnOpenDoctor     func() tea.Cmd
	OnResolveSecrets func(ctx context.Context, ui *plugin.ClientUI) (*status.Snapshot, error)
}

// RunConfig configures the standalone alt-screen runner.
type RunConfig struct {
	Config Config
	Input  io.Reader
	Output io.Writer
}

type secretResolveRun struct {
	sess *yubikey.Session
	snap *status.Snapshot
}

// Model is the BubbleTea model for inspecting a status.Snapshot.
type Model struct {
	cfg        Config
	theme      tui.Theme
	snap       *status.Snapshot
	sections   []statusSectionSpec
	list       tui.FilterList
	zonePrefix string

	width        int
	height       int
	listScroll   int
	detailScroll int
	manualScroll bool

	ykVisible  bool
	ykModal    yubikey.Modal
	resolveRun *secretResolveRun
	errMsg     string
	infoMsg    string
}

// New constructs a statusview Model.
func New(cfg Config) Model {
	tui.EnsureZoneManager()
	cfg.Theme = resolveTheme(cfg.Theme)
	snap := cfg.Snapshot
	if snap == nil {
		snap = &status.Snapshot{}
	}
	fl := tui.NewFilterList(cfg.Theme, nil)
	fl.EmptyText = "(no matching status sections)"
	fl.HideDescription = true
	fl.AlignBadgesAcrossAll = true

	m := Model{
		cfg:        cfg,
		theme:      cfg.Theme,
		snap:       snap,
		list:       fl,
		zonePrefix: fmt.Sprintf("sv-%d-", atomic.AddUint64(&statusViewZoneSeq, 1)),
		width:      80,
		height:     24,
		ykModal:    yubikey.NewModal(cfg.Theme, "Unlocking Secrets", "Touch your YubiKey or enter passphrase..."),
	}
	m.rebuildSections()
	return m
}

// Init satisfies tea.Model initialization.
func (m Model) Init() tea.Cmd {
	return nil
}

func (m Model) minHeight() int {
	if m.cfg.Mode != ModeStandalone {
		return 2
	}
	return 6
}

// SetSize updates the viewport width and height.
func (m *Model) SetSize(w, h int) {
	m.width = max(w, 20)
	m.height = max(h, m.minHeight())
	m.list.SetSize(m.width, max(m.height-4, 2))
	m.ykModal.SetSize(m.width, m.height)
	m.syncScroll()
}

// SetSnapshot replaces the displayed status.Snapshot while preserving selection where possible.
func (m *Model) SetSnapshot(s *status.Snapshot) {
	if s == nil {
		s = &status.Snapshot{}
	}
	m.snap = s
	m.detailScroll = 0
	m.manualScroll = false
	m.rebuildSections()
	m.syncScroll()
}

// Snapshot returns the current snapshot.
func (m Model) Snapshot() *status.Snapshot {
	return m.snap
}

// IsCapturingInput reports whether filter input or an embedded YubiKey prompt is active.
func (m Model) IsCapturingInput() bool {
	return m.ykVisible || m.list.IsFiltering()
}

// HandleEsc clears active filter input or cancels a running secret unlock.
func (m *Model) HandleEsc() bool {
	if m.ykVisible && m.resolveRun != nil && m.resolveRun.sess != nil {
		var cmd tea.Cmd
		m.ykModal, cmd = m.ykModal.Update(tea.KeyPressMsg{Code: tea.KeyEsc}, m.resolveRun.sess)
		_ = cmd
		return true
	}
	if m.list.IsFiltering() || m.list.FilterValue() != "" {
		m.list.ClearFilter()
		m.detailScroll = 0
		m.listScroll = 0
		m.manualScroll = false
		m.syncScroll()
		return true
	}
	return false
}

func (m *Model) rebuildSections() {
	all := buildStatusSections(m.snap)
	m.sections = m.sections[:0]
	items := make([]tui.ListItem, 0, len(all))
	for _, sec := range all {
		if sec.onlyIfNonEmpty && !sec.hasContent {
			continue
		}
		m.sections = append(m.sections, sec)
		items = append(items, tui.ListItem{
			ID:         sec.id,
			Title:      sec.title,
			Badge:      sec.badge,
			SearchText: sec.searchText,
			Meta:       sec.target,
		})
	}
	m.list.SetItems(items)
}

func (m Model) selectedSection() (statusSectionSpec, bool) {
	it, ok := m.list.SelectedItem()
	if !ok {
		return statusSectionSpec{}, false
	}
	for _, sec := range m.sections {
		if sec.id == it.ID {
			return sec, true
		}
	}
	return statusSectionSpec{}, false
}

// Update handles BubbleTea messages.
func (m Model) Update(msg tea.Msg) (Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.WindowSizeMsg:
		m.SetSize(msg.Width, msg.Height)
		return m, nil

	case yubikey.PromptMsg:
		if m.resolveRun == nil || msg.Session != m.resolveRun.sess {
			return m, nil
		}
		m.ykVisible = true
		cmd := m.ykModal.HandlePrompt(msg.Prompt)
		return m, tea.Batch(cmd, msg.Session.WaitCmd())

	case yubikey.EventMsg:
		if m.resolveRun == nil || msg.Session != m.resolveRun.sess {
			return m, nil
		}
		m.ykVisible = true
		m.ykModal.HandleEvent(msg.Event)
		return m, msg.Session.WaitCmd()

	case yubikey.DoneMsg:
		if m.resolveRun == nil || msg.Session != m.resolveRun.sess {
			return m, nil
		}
		resolved := m.resolveRun.snap
		m.resolveRun = nil
		m.ykVisible = false
		m.ykModal.Reset()
		if msg.Err != nil {
			if errors.Is(msg.Err, yubikey.ErrCancelled) {
				m.infoMsg = "Secret unlock cancelled"
				m.errMsg = ""
			} else {
				m.errMsg = msg.Err.Error()
			}
			return m, nil
		}
		m.errMsg = ""
		if resolved != nil {
			m.SetSnapshot(resolved)
			m.infoMsg = "Secrets resolved (values redacted)"
		}
		return m, nil
	}

	if km, ok := msg.(tea.KeyPressMsg); ok && km.String() == "ctrl+c" {
		if m.cfg.Mode == ModeStandalone {
			if m.resolveRun != nil && m.resolveRun.sess != nil {
				m.resolveRun.sess.Cancel()
			}
			m.ykVisible = false
			m.ykModal.Reset()
			return m, tea.Quit
		}
	}

	if m.ykVisible && m.resolveRun != nil && m.resolveRun.sess != nil {
		var cmd tea.Cmd
		m.ykModal, cmd = m.ykModal.Update(msg, m.resolveRun.sess)
		return m, cmd
	}

	if mm, ok := msg.(tea.MouseMsg); ok {
		return m.handleMouse(mm)
	}

	km, ok := msg.(tea.KeyPressMsg)
	if !ok {
		if m.list.IsFiltering() {
			var cmd tea.Cmd
			m.list, _, cmd = m.list.Update(msg)
			m.manualScroll = false
			m.syncScroll()
			return m, cmd
		}
		return m, nil
	}

	if m.list.IsFiltering() {
		prevID := ""
		if sel, ok := m.list.SelectedItem(); ok {
			prevID = sel.ID
		}
		var cmd tea.Cmd
		m.list, _, cmd = m.list.Update(km)
		if sel, ok := m.list.SelectedItem(); ok && sel.ID != prevID {
			m.detailScroll = 0
		}
		m.manualScroll = false
		m.syncScroll()
		return m, cmd
	}

	switch km.String() {
	case "q", "esc":
		if km.String() == "esc" && m.list.FilterValue() != "" {
			m.list.ClearFilter()
			m.detailScroll = 0
			m.listScroll = 0
			m.manualScroll = false
			m.syncScroll()
			return m, nil
		}
		if m.cfg.Mode == ModeStandalone {
			return m, tea.Quit
		}
		return m, nil

	case "enter":
		if sec, ok := m.selectedSection(); ok && m.cfg.OnOpenSection != nil {
			return m, m.cfg.OnOpenSection(sec.target)
		}
		return m, nil

	case "d":
		if m.cfg.OnOpenDoctor != nil {
			return m, m.cfg.OnOpenDoctor()
		}
		return m, nil

	case "r":
		if m.cfg.OnResolveSecrets != nil {
			return m, m.startResolveSecrets()
		}
		return m, nil

	case "pgup", "ctrl+u":
		m.scrollBodyBy(-4)
		return m, nil

	case "pgdown", "ctrl+d":
		m.scrollBodyBy(4)
		return m, nil
	}

	prevID := ""
	if sel, ok := m.list.SelectedItem(); ok {
		prevID = sel.ID
	}
	var cmd tea.Cmd
	m.list, _, cmd = m.list.Update(km)
	if sel, ok := m.list.SelectedItem(); ok && sel.ID != prevID {
		m.detailScroll = 0
	}
	m.manualScroll = false
	m.syncScroll()
	return m, cmd
}

func (m *Model) startResolveSecrets() tea.Cmd {
	if m.resolveRun != nil && m.resolveRun.sess != nil {
		m.resolveRun.sess.Cancel()
	}
	m.errMsg = ""
	m.infoMsg = ""
	m.ykVisible = true
	m.ykModal.Reset()
	m.ykModal.SetSize(m.width, m.height)
	run := &secretResolveRun{}
	m.resolveRun = run
	fn := m.cfg.OnResolveSecrets
	run.sess = yubikey.Start(context.Background(), func(ctx context.Context, ui *plugin.ClientUI) error {
		snap, err := fn(ctx, ui)
		run.snap = snap
		return err
	})
	return run.sess.WaitCmd()
}

func (m Model) handleMouse(mm tea.MouseMsg) (Model, tea.Cmd) {
	switch mw := mm.(type) {
	case tea.MouseWheelMsg:
		switch mw.Button {
		case tea.MouseWheelUp:
			m.scrollBodyBy(-2)
		case tea.MouseWheelDown:
			m.scrollBodyBy(2)
		default:
		}
		return m, nil
	case tea.MouseClickMsg:
		if mw.Button == tea.MouseLeft && zone.DefaultManager != nil && m.zonePrefix != "" {
			items := m.list.FilteredItems()
			for i := range items {
				if zone.Get(m.zonePrefix + "item-" + strconv.Itoa(i)).InBounds(mm) {
					prev := m.list.Cursor()
					m.list.SetCursor(i)
					if i != prev {
						m.detailScroll = 0
					}
					m.manualScroll = false
					m.syncScroll()
					return m, nil
				}
			}
		}
	}
	return m, nil
}

func (m Model) layoutDims(width, height int) (maxW, maxH int, top, footerLines []string, availH int) {
	maxW = max(width, 20)
	maxH = max(height, m.minHeight())
	if !m.cfg.HideHeader {
		title := "Status"
		if m.snap != nil && m.snap.Profile != "" {
			title += " › " + m.snap.Profile
		}
		top = append(top, tui.RenderHeading(m.theme, title, maxW)...)
	}
	if m.errMsg != "" {
		b := tui.Banner{Level: tui.BannerError, Prefix: "!", Message: m.errMsg}.Render(m.theme, maxW)
		if b != "" {
			top = append(top, strings.Split(b, "\n")...)
		}
	} else if m.infoMsg != "" {
		b := tui.Banner{Level: tui.BannerInfo, Prefix: "i", Message: m.infoMsg}.Render(m.theme, maxW)
		if b != "" {
			top = append(top, strings.Split(b, "\n")...)
		}
	}
	footerLines = wrapHintsForWidth(m.theme, m.footerHints(maxW), maxW)
	availH = max(maxH-len(top)-len(footerLines), 2)
	return maxW, maxH, top, footerLines, availH
}

func (m *Model) syncScroll() {
	maxW, _, _, _, availH := m.layoutDims(m.width, m.height)
	switch {
	case maxW >= 96:
		leftW := max(min(maxW*44/100, maxW-28), 24)
		_, off, _, _ := sliceBlocksForCursor(m.renderListBlocks(leftW), m.listScroll, availH, true)
		m.listScroll = off
	case maxW >= 64:
		detailH := min(max(availH/2, 4), 7)
		if availH <= 6 {
			detailH = max(availH-3, 2)
		}
		listH := max(availH-detailH-1, 2)
		_, off, _, _ := sliceBlocksForCursor(m.renderListBlocks(maxW), m.listScroll, listH, true)
		m.listScroll = off
	default:
		allBlocks := m.compactBlocks(maxW)
		_, off, _, _ := sliceBlocksForCursor(allBlocks, m.listScroll, availH, !m.manualScroll)
		m.listScroll = off
	}
}

func (m *Model) scrollBodyBy(delta int) {
	maxW, _, _, _, availH := m.layoutDims(m.width, m.height)
	switch {
	case maxW >= 96:
		leftW := max(min(maxW*44/100, maxW-28), 24)
		rightW := max(maxW-leftW-3, 1)
		total := len(m.renderDetailLines(rightW))
		m.detailScroll = min(max(m.detailScroll+delta, 0), max(total-availH, 0))
	case maxW >= 64:
		detailH := min(max(availH/2, 4), 7)
		if availH <= 6 {
			detailH = max(availH-3, 2)
		}
		total := len(m.renderDetailLines(maxW))
		m.detailScroll = min(max(m.detailScroll+delta, 0), max(total-detailH, 0))
	default:
		allBlocks := m.compactBlocks(maxW)
		_, _, total, _ := sliceBlocksForCursor(allBlocks, m.listScroll, availH, false)
		m.listScroll = min(max(m.listScroll+delta, 0), max(total-availH, 0))
		m.manualScroll = true
	}
}

func (m Model) compactBlocks(maxW int) []listBlock {
	allBlocks := m.renderListBlocks(maxW)
	detLines := m.renderDetailLines(maxW)
	if len(detLines) > 0 {
		allBlocks = append(allBlocks, listBlock{lines: []string{tui.RenderDivider(m.theme, maxW)}})
		allBlocks = append(allBlocks, listBlock{lines: detLines})
	}
	return allBlocks
}

// View renders statusview safely within width x height.
func (m Model) View(width, height int) string {
	maxW, maxH, top, footerLines, availH := m.layoutDims(width, height)

	if m.ykVisible {
		bodyH := max(maxH-len(top)-1, 3)
		ykLines := m.ykModal.ViewLines(maxW, bodyH)
		out := append(append([]string(nil), top...), ykLines...)
		for len(out) < maxH {
			out = append(out, "")
		}
		if len(out) > maxH {
			out = out[:maxH]
		}
		return strings.Join(out, "\n")
	}

	var body []string
	var scrollBadge string

	switch {
	case maxW >= 96:
		leftW := max(min(maxW*44/100, maxW-28), 24)
		rightW := max(maxW-leftW-3, 1)
		leftBlocks := m.renderListBlocks(leftW)
		leftLines, _, _, _ := sliceBlocksForCursor(leftBlocks, m.listScroll, availH, true)
		rightAll := m.renderDetailLines(rightW)
		rTotal := len(rightAll)
		rOff := min(max(m.detailScroll, 0), max(rTotal-availH, 0))
		rightLines := rightAll[rOff:min(rOff+availH, rTotal)]
		scrollBadge = tui.FormatScrollBadge(rOff, availH, rTotal)
		body = tui.RenderSplitPane(m.theme, leftLines, rightLines, leftW, rightW, availH)

	case maxW >= 64:
		detailH := min(max(availH/2, 4), 7)
		if availH <= 6 {
			detailH = max(availH-3, 2)
		}
		listH := max(availH-detailH-1, 2)
		listBlocks := m.renderListBlocks(maxW)
		listLines, lOff, lTotal, _ := sliceBlocksForCursor(listBlocks, m.listScroll, listH, true)
		for len(listLines) < listH {
			listLines = append(listLines, "")
		}
		scrollBadge = tui.FormatScrollBadge(lOff, listH, lTotal)

		detAll := m.renderDetailLines(maxW)
		dOff := min(max(m.detailScroll, 0), max(len(detAll)-detailH, 0))
		detLines := detAll[dOff:min(dOff+detailH, len(detAll))]
		for len(detLines) < detailH {
			detLines = append(detLines, "")
		}
		body = append(body, listLines...)
		body = append(body, tui.RenderDivider(m.theme, maxW))
		body = append(body, detLines...)

	default:
		allBlocks := m.compactBlocks(maxW)
		visLines, off, total, _ := sliceBlocksForCursor(allBlocks, m.listScroll, availH, !m.manualScroll)
		scrollBadge = tui.FormatScrollBadge(off, availH, total)
		for len(visLines) < availH {
			visLines = append(visLines, "")
		}
		body = visLines
	}

	finalFooter := tui.AttachScrollBadge(m.theme, footerLines, scrollBadge, maxW)
	if len(finalFooter) > len(footerLines) && len(body) > 2 {
		shrink := len(finalFooter) - len(footerLines)
		if len(body) > shrink {
			body = body[:len(body)-shrink]
		}
	}
	if len(finalFooter) >= maxH {
		return strings.Join(finalFooter[len(finalFooter)-maxH:], "\n")
	}
	if availBody := max(maxH-len(top)-len(finalFooter), 0); len(body) > availBody {
		body = body[:availBody]
	}

	out := make([]string, 0, maxH)
	out = append(out, top...)
	out = append(out, body...)
	for len(out) < maxH-len(finalFooter) {
		out = append(out, "")
	}
	out = append(out, finalFooter...)
	if len(out) > maxH {
		out = out[:maxH]
	}
	return strings.Join(out, "\n")
}

func (m Model) footerHints(maxW int) string {
	var parts []string
	if maxW < 64 {
		parts = append(parts, "j/k:move", "/:filter")
		if m.cfg.OnOpenSection != nil {
			parts = append(parts, "Enter:open")
		}
		if m.cfg.OnOpenDoctor != nil {
			parts = append(parts, "d:doc")
		}
		if m.cfg.Mode == ModeStandalone {
			parts = append(parts, "q:quit")
		}
		return strings.Join(parts, "  ")
	}
	parts = append(parts, "j/k:section", "/:filter")
	if m.cfg.OnOpenSection != nil {
		parts = append(parts, "Enter:open settings")
	}
	if m.cfg.OnOpenDoctor != nil {
		parts = append(parts, "d:doctor")
	}
	if m.cfg.OnResolveSecrets != nil {
		parts = append(parts, "r:resolve")
	}
	parts = append(parts, "PgUp/PgDn:scroll")
	if m.cfg.Mode == ModeStandalone {
		parts = append(parts, "q/Esc:quit")
	}
	return strings.Join(parts, "  ")
}

func (m Model) renderDetailLines(maxW int) []string {
	sec, ok := m.selectedSection()
	if !ok {
		return []string{m.theme.Muted.Render("  (no section selected)")}
	}
	var out []string
	out = append(out, tui.RenderSubheading(m.theme, sec.title, maxW)...)
	out = append(out, renderSectionBody(sec, m.snap, m.theme, maxW)...)
	return out
}

type listBlock struct {
	lines    []string
	zoneID   string
	selected bool
}

func (m Model) renderListBlocks(maxW int) []listBlock {
	var blocks []listBlock
	if m.list.IsFiltering() {
		flCopy := m.list
		flCopy.SetSize(maxW, 4)
		firstLine := strings.Split(flCopy.View(), "\n")[0]
		blocks = append(blocks, listBlock{lines: []string{tui.Truncate(firstLine, maxW)}})
	} else if q := m.list.FilterValue(); q != "" {
		for _, wl := range tui.WrapPathOrText("filter: "+q+" (Esc clear)", maxW, maxW) {
			blocks = append(blocks, listBlock{lines: []string{m.theme.Muted.Render(wl)}})
		}
	}

	items := m.list.FilteredItems()
	if len(items) == 0 {
		for _, wl := range tui.WrapPathOrText(m.list.EmptyText, maxW, maxW) {
			blocks = append(blocks, listBlock{lines: []string{m.theme.Muted.Render(wl)}})
		}
		return blocks
	}

	leadW := lipgloss.Width(tui.CursorGlyph)
	titles := make([]string, len(items))
	badges := make([]string, len(items))
	for i, it := range items {
		titles[i] = tui.SanitizeText(it.Title)
		if it.Badge != "" {
			badges[i] = "[" + tui.SanitizeText(it.Badge) + "]"
		}
	}
	padW := tui.ComputeBadgePadWidth(titles, badges, leadW, maxW)

	cur := m.list.Cursor()
	for i, it := range items {
		isCur := i == cur && !it.NonSelectable
		lines := renderAlignedItemRow(m.theme, it.Title, it.Badge, isCur, padW, maxW)
		zID := ""
		if m.zonePrefix != "" {
			zID = m.zonePrefix + "item-" + strconv.Itoa(i)
		}
		blocks = append(blocks, listBlock{
			lines:    lines,
			zoneID:   zID,
			selected: isCur,
		})
	}
	return blocks
}

func renderAlignedItemRow(theme tui.Theme, title, rawBadge string, isCur bool, padW, maxW int) []string {
	cleanTitle := tui.SanitizeText(title)
	leadPlain := "  "
	leadStyled := "  "
	titleStyle := theme.Title
	if isCur {
		leadPlain = tui.CursorGlyph
		if theme.NoColor {
			leadStyled = tui.CursorGlyph
		} else {
			leadStyled = theme.Cursor.Render(tui.CursorGlyph)
		}
		titleStyle = theme.Cursor
	}
	badgePlain := ""
	badgeStyled := ""
	if rawBadge != "" {
		badgePlain = "[" + tui.SanitizeText(rawBadge) + "]"
		if theme.NoColor {
			badgeStyled = badgePlain
		} else {
			badgeStyled = tui.BadgeStyle(theme, rawBadge, false).Render(badgePlain)
		}
	}

	leadW := lipgloss.Width(leadPlain)
	titleW := lipgloss.Width(cleanTitle)
	badgeW := lipgloss.Width(badgePlain)

	if padW > 0 && badgeStyled != "" && titleW <= padW && leadW+padW+2+badgeW <= maxW {
		gap := padW - titleW + 2
		return []string{leadStyled + titleStyle.Render(cleanTitle) + strings.Repeat(" ", gap) + badgeStyled}
	}
	oneLineW := leadW + titleW
	if badgeW > 0 {
		oneLineW += 2 + badgeW
	}
	if oneLineW <= maxW {
		line := leadStyled + titleStyle.Render(cleanTitle)
		if badgeStyled != "" {
			line += "  " + badgeStyled
		}
		return []string{line}
	}

	firstW := max(maxW-leadW, 4)
	contIndent := strings.Repeat(" ", leadW)
	wrapped := tui.WrapPathOrText(cleanTitle, firstW, firstW)
	if len(wrapped) == 0 {
		wrapped = []string{""}
	}
	out := make([]string, 0, len(wrapped)+1)
	for idx, wl := range wrapped {
		if idx == 0 {
			out = append(out, leadStyled+titleStyle.Render(wl))
		} else {
			out = append(out, contIndent+titleStyle.Render(wl))
		}
	}
	if badgeStyled != "" {
		lastW := lipgloss.Width(out[len(out)-1])
		if lastW+2+badgeW <= maxW {
			out[len(out)-1] += "  " + badgeStyled
		} else {
			for _, wb := range tui.WrapPathOrText(badgePlain, firstW, firstW) {
				if theme.NoColor {
					out = append(out, contIndent+wb)
				} else {
					out = append(out, contIndent+tui.BadgeStyle(theme, rawBadge, false).Render(wb))
				}
			}
		}
	}
	return out
}

func sliceBlocksForCursor(blocks []listBlock, curOff, visH int, followCursor bool) (lines []string, off, total int, hasSel bool) {
	visH = max(visH, 1)
	selStart, selEnd := 0, 0
	for _, b := range blocks {
		start := total
		total += len(b.lines)
		if b.selected && !hasSel {
			selStart = start
			selEnd = total
			hasSel = true
		}
	}
	maxOff := max(total-visH, 0)
	off = min(max(curOff, 0), maxOff)
	if followCursor && hasSel {
		if selStart < off {
			off = selStart
		}
		if selEnd-selStart > visH {
			off = selStart
		} else if selEnd > off+visH {
			off = selEnd - visH
		}
		off = min(max(off, 0), maxOff)
	}
	end := off + visH
	pos := 0
	for _, b := range blocks {
		bStart := pos
		bEnd := pos + len(b.lines)
		pos = bEnd
		if bEnd <= off || bStart >= end {
			continue
		}
		from := max(off-bStart, 0)
		to := min(end-bStart, len(b.lines))
		sl := b.lines[from:to]
		if zone.DefaultManager != nil && b.zoneID != "" && len(sl) > 0 {
			joined := zone.Mark(b.zoneID, strings.Join(sl, "\n"))
			sl = strings.Split(joined, "\n")
		}
		lines = append(lines, sl...)
	}
	return lines, off, total, hasSel
}

func wrapHintsForWidth(theme tui.Theme, raw string, maxW int) []string {
	if raw == "" {
		return nil
	}
	w := max(maxW, 1)
	// Leave room on the final hint line at >=64 cols so AttachScrollBadge stays 1 line.
	lastLineBudget := w
	if w >= 64 {
		lastLineBudget = max(w-14, 24)
	}
	tokens := strings.Split(raw, "  ")
	var rawLines []string
	cur := ""
	for _, tok := range tokens {
		tok = strings.TrimSpace(tok)
		if tok == "" {
			continue
		}
		if cur == "" {
			cur = tok
			continue
		}
		if lipgloss.Width(cur)+2+lipgloss.Width(tok) <= lastLineBudget {
			cur += "  " + tok
			continue
		}
		rawLines = append(rawLines, cur)
		cur = tok
	}
	if cur != "" {
		rawLines = append(rawLines, cur)
	}
	out := make([]string, 0, len(rawLines))
	for _, rl := range rawLines {
		out = append(out, tui.RenderKeyHints(theme, rl, w))
	}
	return out
}

// Run launches standalone `aide status` as a full-screen alt-screen BubbleTea program.
func Run(ctx context.Context, cfg RunConfig) error {
	if ctx == nil {
		ctx = context.Background()
	}
	in := cfg.Input
	if in == nil {
		in = os.Stdin
	}
	out := cfg.Output
	if out == nil {
		out = os.Stdout
	}
	tui.EnsureZoneManager()
	cfg.Config.Theme = resolveTheme(cfg.Config.Theme)
	prof := tui.EnvColorProfile()
	if cfg.Config.Theme.NoColor {
		prof = colorprofile.Ascii
	}
	cfg.Config.Mode = ModeStandalone
	m := New(cfg.Config)
	prog := tea.NewProgram(
		standaloneWrapper{model: m},
		tea.WithContext(ctx),
		tea.WithInput(in),
		tea.WithOutput(out),
		tea.WithColorProfile(prof),
	)
	finalModel, err := prog.Run()
	if w, ok := finalModel.(standaloneWrapper); ok && w.model.resolveRun != nil && w.model.resolveRun.sess != nil {
		w.model.resolveRun.sess.Cancel()
		w.model.resolveRun.sess.WaitDrain(yubikey.DefaultDrainTimeout)
	}
	return err
}

type standaloneWrapper struct {
	model Model
}

func (w standaloneWrapper) Init() tea.Cmd { return w.model.Init() }

func (w standaloneWrapper) Update(msg tea.Msg) (tea.Model, tea.Cmd) {
	next, cmd := w.model.Update(msg)
	w.model = next
	return w, cmd
}

func (w standaloneWrapper) View() tea.View {
	v := tea.NewView(zone.Scan(w.model.View(w.model.width, w.model.height)))
	v.AltScreen = true
	v.MouseMode = tea.MouseModeCellMotion
	return v
}
