// Package launchhud implements the inline pre-spawn Launch HUD and
// type-ahead capture controller shown before sessionhost spawns Generation 1.
package launchhud

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"math"
	"os"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
	"github.com/jskswamy/aide/internal/config"
	"github.com/jskswamy/aide/internal/status"
	"github.com/jskswamy/aide/internal/tui"
	"github.com/jskswamy/aide/internal/tui/statusview"
	"github.com/muesli/cancelreader"
	"golang.org/x/sys/unix"
	"golang.org/x/term"
)

const (
	defaultTUIKey      byte = 0x1D // Ctrl+]
	ctrlW              byte = 0x17 // Ctrl+W
	ctrlC              byte = 0x03 // Ctrl+C
	escByte            byte = 0x1B
	defaultTimeout          = 3 * time.Second
	escDisambiguateWait     = 25 * time.Millisecond
)

// Outcome describes how the Pre-Spawn Launch HUD exited.
type Outcome int

const (
	// OutcomeLaunch proceeds to spawn Generation 1 (optionally forwarding TypeAhead).
	OutcomeLaunch Outcome = iota
	// OutcomeOpenConfig pauses launch to open pre-launch settings before spawning.
	OutcomeOpenConfig
)

// Request configures an inline Launch HUD run.
type Request struct {
	Snapshot        *status.Snapshot
	Mode            config.ShowInfoMode
	TUIKey          byte
	HotkeyLabel     string
	Cols            int
	Rows            int
	Timeout         time.Duration
	EscWait         time.Duration
	Input           io.Reader
	InitialBuffered []byte
	Output          io.Writer
	ResizeCh        <-chan [2]int
	OnCycleMode     func(next config.ShowInfoMode) error
}

// Result captures the Launch HUD exit outcome, any buffered type-ahead bytes,
// and the effective ShowInfoMode at exit.
type Result struct {
	Outcome   Outcome
	TypeAhead []byte
	Mode      config.ShowInfoMode
}

// ShouldShow reports whether the Pre-Spawn Launch HUD should be shown for the
// given mode, snapshot, and positional argument presence.
func ShouldShow(mode config.ShowInfoMode, snap *status.Snapshot, hasPositionalArgs bool) bool {
	if hasPositionalArgs {
		return false
	}
	switch (&mode).EffectiveMode() {
	case config.ShowInfoOff:
		return false
	case config.ShowInfoAlways:
		return true
	case config.ShowInfoWarnings:
		if snap == nil {
			return false
		}
		return len(snap.PostureAlerts) > 0 || len(snap.PreLaunchNotices) > 0 || snap.HasFreshGrant()
	default:
		return false
	}
}

type readChunk struct {
	data []byte
	err  error
}

// Run renders the inline Pre-Spawn Launch HUD (AltScreen = false), handles
// countdown, pause/scroll, mode cycling, config jump, and immediate printable/paste
// type-ahead capture, then erases all HUD lines cleanly before returning.
func Run(ctx context.Context, req Request) (Result, error) {
	if ctx == nil {
		ctx = context.Background()
	}

	mode := (&req.Mode).EffectiveMode()
	tuiKey := req.TUIKey
	if tuiKey == 0 {
		tuiKey = defaultTUIKey
	}
	hotkeyLabel := strings.TrimSpace(req.HotkeyLabel)
	if hotkeyLabel == "" {
		hotkeyLabel = "Ctrl+]"
	}
	timeout := req.Timeout
	if timeout <= 0 {
		timeout = defaultTimeout
	}
	escWait := req.EscWait
	if escWait <= 0 {
		escWait = escDisambiguateWait
	}
	input := req.Input
	if input == nil {
		input = os.Stdin
	}
	output := req.Output
	if output == nil {
		output = os.Stderr
	}

	cols, rows := resolveSize(req.Cols, req.Rows, output, input)
	theme := tui.DefaultTheme()

	var winchCh chan os.Signal
	if req.ResizeCh == nil {
		winchCh = make(chan os.Signal, 1)
		signal.Notify(winchCh, syscall.SIGWINCH)
		defer signal.Stop(winchCh)
	}
	activeResizeCh := req.ResizeCh

	if f, ok := input.(*os.File); ok {
		fd := f.Fd()
		if fd <= math.MaxInt && term.IsTerminal(int(fd)) {
			if oldState, err := term.MakeRaw(int(fd)); err == nil {
				defer func() { _ = term.Restore(int(fd), oldState) }()
			}
		}
	}

	cr, err := cancelreader.NewReader(input)
	if err != nil {
		return Result{Outcome: OutcomeLaunch, Mode: mode}, err
	}
	var closeCROnce sync.Once
	closeCR := func() {
		closeCROnce.Do(func() {
			_ = cr.Close()
		})
	}
	defer closeCR()

	stopCh := make(chan struct{})
	var stopOnce sync.Once
	closeStop := func() {
		stopOnce.Do(func() {
			close(stopCh)
		})
	}

	chunkCh := make(chan readChunk, 16)
	readerDone := make(chan struct{})
	go func() {
		defer close(readerDone)
		buf := make([]byte, 4096)
		for {
			select {
			case <-stopCh:
				return
			default:
			}
			n, rerr := cr.Read(buf)
			if n > 0 {
				cp := make([]byte, n)
				copy(cp, buf[:n])
				select {
				case chunkCh <- readChunk{data: cp, err: rerr}:
				default:
					select {
					case chunkCh <- readChunk{data: cp, err: rerr}:
					case <-stopCh:
						// Last-chance non-blocking delivery so already-read bytes are
						// never dropped when stopCh closes while chunkCh has space.
						select {
						case chunkCh <- readChunk{data: cp, err: rerr}:
						default:
						}
						return
					}
				}
			} else if rerr != nil {
				select {
				case chunkCh <- readChunk{err: rerr}:
				case <-stopCh:
				}
				return
			}
			if rerr != nil {
				return
			}
		}
	}()
	stopReader := func(collect bool) []byte {
		canceled := cr.Cancel()
		if !collect {
			closeStop()
			if canceled {
				<-readerDone
				return nil
			}
			closeCR()
			select {
			case <-readerDone:
			case <-time.After(10 * time.Millisecond):
			}
			return nil
		}

		var collected []byte
		drainRemaining := func() {
			for {
				select {
				case c := <-chunkCh:
					if len(c.data) > 0 {
						collected = append(collected, c.data...)
					}
				default:
					return
				}
			}
		}

		if canceled {
			for {
				select {
				case c := <-chunkCh:
					if len(c.data) > 0 {
						collected = append(collected, c.data...)
					}
				case <-readerDone:
					drainRemaining()
					closeStop()
					collected = append(collected, drainAvailableFileBytes(input)...)
					return collected
				}
			}
		}

		fallback := time.NewTimer(25 * time.Millisecond)
		defer fallback.Stop()
		for {
			select {
			case c := <-chunkCh:
				if len(c.data) > 0 {
					collected = append(collected, c.data...)
				}
				if !fallback.Stop() {
					select {
					case <-fallback.C:
					default:
					}
				}
				fallback.Reset(25 * time.Millisecond)
			case <-readerDone:
				drainRemaining()
				closeStop()
				collected = append(collected, drainAvailableFileBytes(input)...)
				return collected
			case <-fallback.C:
				closeCR()
				closeStop()
				waitDone := time.NewTimer(10 * time.Millisecond)
				for {
					select {
					case c := <-chunkCh:
						if len(c.data) > 0 {
							collected = append(collected, c.data...)
						}
					case <-readerDone:
						waitDone.Stop()
						drainRemaining()
						return collected
					case <-waitDone.C:
						drainRemaining()
						return collected
					}
				}
			}
		}
	}

	var prevLineWidths []int
	eraseHUD := func() {
		if len(prevLineWidths) == 0 {
			return
		}
		var b strings.Builder
		appendEraseHUD(&b, prevLineWidths, cols, rows)
		_, _ = io.WriteString(output, b.String())
		prevLineWidths = nil
	}

	paused := false
	scrollOffset := 0
	var noticeMsg string
	deadline := time.Now().Add(timeout)

	redraw := func() {
		rem := max(time.Until(deadline), 0)
		lines, maxScroll := renderHUDLines(req.Snapshot, theme, mode, tuiKey, hotkeyLabel, cols, rows, rem, paused, noticeMsg, &scrollOffset)
		if scrollOffset > maxScroll {
			scrollOffset = maxScroll
		}
		var b strings.Builder
		appendEraseHUD(&b, prevLineWidths, cols, rows)
		b.WriteString(strings.Join(lines, "\r\n"))
		_, _ = io.WriteString(output, b.String())
		widths := make([]int, len(lines))
		for i, line := range lines {
			widths[i] = lipgloss.Width(line)
		}
		prevLineWidths = widths
	}

	redraw()

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	ticker := time.NewTicker(250 * time.Millisecond)
	defer ticker.Stop()

	finish := func(res Result, retErr error) (Result, error) {
		eraseHUD()
		stopReader(false)
		return res, retErr
	}

	finishTypeAhead := func(initial []byte) (Result, error) {
		extra := stopReader(true)
		captured := make([]byte, 0, len(initial)+len(extra))
		captured = append(captured, initial...)
		captured = append(captured, extra...)
		eraseHUD()
		return Result{Outcome: OutcomeLaunch, TypeAhead: captured, Mode: mode}, nil
	}

	inputClosed := false
	processChunk := func(buf []byte) (bool, Result, error) {
		for i := 0; i < len(buf); {
			b := buf[i]
			switch {
			case b == ctrlC:
				res, retErr := finish(Result{Outcome: OutcomeLaunch, Mode: mode}, context.Canceled)
				return true, res, retErr

			case b == escByte:
				rest := buf[i:]
				if isIncompleteEscapeSeq(rest) && !inputClosed {
					escDeadline := time.Now().Add(escWait)
					waitTimer := time.NewTimer(escWait)
					for isIncompleteEscapeSeq(rest) && !inputClosed {
						timedOut := false
						select {
						case nextChunk := <-chunkCh:
							if len(nextChunk.data) > 0 {
								buf = append(buf, nextChunk.data...)
								rest = buf[i:]
							}
							if nextChunk.err != nil {
								inputClosed = true
							}
						case <-waitTimer.C:
							timedOut = true
						case <-ctx.Done():
							waitTimer.Stop()
							res, retErr := finish(Result{Outcome: OutcomeLaunch, Mode: mode}, ctx.Err())
							return true, res, retErr
						}
						if timedOut || !isIncompleteEscapeSeq(rest) || inputClosed {
							break
						}
						remWait := time.Until(escDeadline)
						if remWait <= 0 {
							break
						}
						if !waitTimer.Stop() {
							select {
							case <-waitTimer.C:
							default:
							}
						}
						waitTimer.Reset(remWait)
					}
					waitTimer.Stop()
				}
				if len(rest) == 1 {
					outcome := OutcomeLaunch
					if tuiKey == escByte {
						outcome = OutcomeOpenConfig
					}
					res, retErr := finish(Result{Outcome: outcome, Mode: mode}, nil)
					return true, res, retErr
				}
				if bytes.HasPrefix(rest, []byte("\x1b[200~")) {
					res, retErr := finishTypeAhead(rest)
					return true, res, retErr
				}
				if bytes.HasPrefix(rest, []byte("\x1b[A")) || bytes.HasPrefix(rest, []byte("\x1bOA")) {
					paused = true
					if scrollOffset > 0 {
						scrollOffset--
					}
					redraw()
					i += 3
					continue
				}
				if bytes.HasPrefix(rest, []byte("\x1b[B")) || bytes.HasPrefix(rest, []byte("\x1bOB")) {
					paused = true
					scrollOffset++
					redraw()
					i += 3
					continue
				}
				// Consume other CSI/SS3 sequences (e.g. focus events) without triggering launch or type-ahead.
				i += consumeEscapeSeqLen(rest)

			case b == tuiKey:
				res, retErr := finish(Result{Outcome: OutcomeOpenConfig, Mode: mode}, nil)
				return true, res, retErr

			case b == ctrlW:
				mode = nextShowInfoMode(mode)
				if req.OnCycleMode != nil {
					if cerr := req.OnCycleMode(mode); cerr != nil {
						noticeMsg = fmt.Sprintf("Failed to save HUD mode: %v", cerr)
					} else {
						noticeMsg = ""
					}
				}
				if !paused {
					now := time.Now()
					remaining := max(deadline.Sub(now), 0)
					newRemaining := max(remaining, min(timeout, 1500*time.Millisecond))
					deadline = now.Add(newRemaining)
					if !timer.Stop() {
						select {
						case <-timer.C:
						default:
						}
					}
					timer.Reset(newRemaining)
				}
				redraw()
				i++

			case b == '\r' || b == '\n':
				res, retErr := finish(Result{Outcome: OutcomeLaunch, Mode: mode}, nil)
				return true, res, retErr

			case b == '\t':
				paused = true
				scrollOffset++
				redraw()
				i++

			case isPrintableOrUTF8Lead(b):
				res, retErr := finishTypeAhead(buf[i:])
				return true, res, retErr

			default:
				i++
			}
		}
		return false, Result{}, nil
	}

	if len(req.InitialBuffered) > 0 {
		if done, res, retErr := processChunk(append([]byte(nil), req.InitialBuffered...)); done {
			return res, retErr
		}
	}

	for {
		var activeChunkCh <-chan readChunk
		if !inputClosed {
			activeChunkCh = chunkCh
		}
		var timerCh <-chan time.Time
		if !paused {
			timerCh = timer.C
		}

		select {
		case <-ctx.Done():
			return finish(Result{Outcome: OutcomeLaunch, Mode: mode}, ctx.Err())

		case <-timerCh:
			return finish(Result{Outcome: OutcomeLaunch, Mode: mode}, nil)

		case <-ticker.C:
			if !paused {
				redraw()
			}

		case <-winchCh:
			newCols, newRows := queryLiveSize(output, input, cols, rows)
			if newCols != cols || newRows != rows {
				cols, rows = newCols, newRows
				redraw()
			}

		case sz, ok := <-activeResizeCh:
			if !ok {
				activeResizeCh = nil
				continue
			}
			if sz[0] > 0 && sz[1] > 0 && (sz[0] != cols || sz[1] != rows) {
				cols, rows = sz[0], sz[1]
				redraw()
			}

		case c := <-activeChunkCh:
			if c.err != nil && len(c.data) == 0 {
				inputClosed = true
				continue
			}
			if len(c.data) > 0 {
				if done, res, retErr := processChunk(c.data); done {
					return res, retErr
				}
			}
			if c.err != nil && !errors.Is(c.err, cancelreader.ErrCanceled) {
				inputClosed = true
			}
		}
	}
}

func drainAvailableFileBytes(r io.Reader) []byte {
	f, ok := r.(*os.File)
	if !ok || f == nil {
		return nil
	}
	fd := f.Fd()
	if fd > math.MaxInt32 {
		return nil
	}
	var out []byte
	buf := make([]byte, 4096)
	for len(out) < 64*1024 {
		pfd := []unix.PollFd{{Fd: int32(fd), Events: unix.POLLIN}}
		n, err := unix.Poll(pfd, 0)
		if err != nil {
			if errors.Is(err, unix.EINTR) {
				continue
			}
			break
		}
		if n <= 0 || pfd[0].Revents&unix.POLLIN == 0 {
			break
		}
		nr, rerr := f.Read(buf)
		if nr > 0 {
			out = append(out, buf[:nr]...)
		}
		if rerr != nil || nr == 0 {
			break
		}
	}
	return out
}

func isPrintableOrUTF8Lead(b byte) bool {
	return (b >= 0x20 && b != 0x7f)
}

func isIncompleteEscapeSeq(seq []byte) bool {
	if len(seq) == 0 || seq[0] != escByte {
		return false
	}
	if len(seq) == 1 {
		return true
	}
	switch seq[1] {
	case '[':
		for j := 2; j < len(seq); j++ {
			if seq[j] >= 0x40 && seq[j] <= 0x7E {
				return false
			}
		}
		return true
	case 'O':
		return len(seq) < 3
	default:
		return false
	}
}

func consumeEscapeSeqLen(seq []byte) int {
	if len(seq) <= 1 {
		return len(seq)
	}
	if seq[1] == '[' {
		for j := 2; j < len(seq); j++ {
			if seq[j] >= 0x40 && seq[j] <= 0x7E {
				return j + 1
			}
		}
		return len(seq)
	}
	if seq[1] == 'O' && len(seq) >= 3 {
		return 3
	}
	return 2
}

func nextShowInfoMode(m config.ShowInfoMode) config.ShowInfoMode {
	switch (&m).EffectiveMode() {
	case config.ShowInfoAlways:
		return config.ShowInfoWarnings
	case config.ShowInfoWarnings:
		return config.ShowInfoOff
	case config.ShowInfoOff:
		return config.ShowInfoAlways
	default:
		return config.ShowInfoAlways
	}
}

func ttySize(f *os.File) (int, int, bool) {
	if f == nil {
		return 0, 0, false
	}
	fd := f.Fd()
	if fd > math.MaxInt || !term.IsTerminal(int(fd)) {
		return 0, 0, false
	}
	w, h, err := term.GetSize(int(fd))
	if err != nil || w <= 0 || h <= 0 {
		return 0, 0, false
	}
	return w, h, true
}

func queryLiveSize(output io.Writer, input io.Reader, curCols, curRows int) (int, int) {
	if f, ok := output.(*os.File); ok {
		if w, h, ok := ttySize(f); ok {
			return w, h
		}
	}
	if f, ok := input.(*os.File); ok {
		if w, h, ok := ttySize(f); ok {
			return w, h
		}
	}
	for _, f := range []*os.File{os.Stdout, os.Stderr} {
		if w, h, ok := ttySize(f); ok {
			return w, h
		}
	}
	return curCols, curRows
}

func resolveSize(cols, rows int, output io.Writer, input io.Reader) (int, int) {
	if cols <= 0 || rows <= 0 {
		w, h := queryLiveSize(output, input, 0, 0)
		if cols <= 0 && w > 0 {
			cols = w
		}
		if rows <= 0 && h > 0 {
			rows = h
		}
	}
	if cols <= 0 {
		cols = 80
	}
	if rows <= 0 {
		rows = 24
	}
	return cols, rows
}

func computeUpRows(widths []int, curCols, curRows int) int {
	if len(widths) == 0 {
		return -1
	}
	curCols = max(curCols, 1)
	upRows := 0
	for _, w := range widths[:len(widths)-1] {
		if w <= 0 {
			upRows++
			continue
		}
		upRows += max(1, (w+curCols-1)/curCols)
	}
	last := widths[len(widths)-1]
	if last > 0 {
		upRows += max(0, (last-1)/curCols)
	}
	if curRows > 1 && upRows > curRows-1 {
		upRows = curRows - 1
	}
	return upRows
}

func appendEraseHUD(b *strings.Builder, widths []int, curCols, curRows int) {
	upRows := computeUpRows(widths, curCols, curRows)
	if upRows < 0 {
		return
	}
	b.WriteByte('\r')
	if upRows > 0 {
		fmt.Fprintf(b, "\x1b[%dA", upRows)
	}
	b.WriteString("\x1b[J")
}

func renderHUDLines(
	snap *status.Snapshot,
	theme tui.Theme,
	mode config.ShowInfoMode,
	tuiKey byte,
	hotkeyLabel string,
	cols, rows int,
	remaining time.Duration,
	paused bool,
	noticeMsg string,
	scrollOffset *int,
) (lines []string, maxScroll int) {
	maxW := max(cols, 20)
	maxLines := max(rows-2, 4)

	header := tui.RenderLogoHeading(theme, launchHUDTitle(snap), launchHUDSubtitle(snap), "", maxW, rows)
	if len(header) == 0 {
		header = tui.RenderHeading(theme, statusview.CompactHeading(snap), maxW)
	}
	footerBase := renderFooterLines(theme, mode, tuiKey, hotkeyLabel, maxW, remaining, paused, noticeMsg)

	var body []string
	if maxW >= 96 {
		leftW := max(min(maxW*48/100, maxW-32), 28)
		rightW := max(maxW-leftW-3, 1)
		leftLines := statusview.CompactPostureLines(snap, theme, leftW)
		rightLines := renderRightAlertsPane(snap, theme, rightW)
		paneH := max(len(leftLines), len(rightLines))
		body = tui.RenderSplitPane(theme, leftLines, rightLines, leftW, rightW, paneH)
	} else {
		alerts := statusview.CompactAlertLines(snap, theme, maxW)
		freshGrants := renderFreshGrantLines(snap, theme, maxW)
		posture := statusview.CompactPostureLines(snap, theme, maxW)
		body = append(body, alerts...)
		body = append(body, freshGrants...)
		body = append(body, posture...)
	}

	availBody := max(maxLines-len(header)-len(footerBase), 1)
	totalBody := len(body)
	if totalBody > availBody {
		maxScroll = totalBody - availBody
		off := min(max(*scrollOffset, 0), maxScroll)
		badge := tui.FormatScrollBadge(off, availBody, totalBody)
		badgedFooter := tui.AttachScrollBadge(theme, footerBase, badge, maxW)
		if len(badgedFooter) > len(footerBase) && availBody > 1 {
			availBody--
			maxScroll = totalBody - availBody
			off = min(max(*scrollOffset, 0), maxScroll)
			badge = tui.FormatScrollBadge(off, availBody, totalBody)
			badgedFooter = tui.AttachScrollBadge(theme, footerBase, badge, maxW)
		}
		*scrollOffset = off
		body = body[off : off+availBody]
		footerBase = badgedFooter
	} else {
		*scrollOffset = 0
		maxScroll = 0
	}

	out := make([]string, 0, len(header)+len(body)+len(footerBase))
	out = append(out, header...)
	out = append(out, body...)
	out = append(out, footerBase...)
	if len(out) > maxLines {
		out = out[:maxLines]
	}
	for i := range out {
		out[i] = tui.StripANSIIfNoColor(theme, out[i])
	}
	return out, maxScroll
}

func launchHUDTitle(snap *status.Snapshot) string {
	if snap == nil {
		return "aide"
	}
	profile := tui.SanitizeText(snap.Profile)
	if profile == "" {
		profile = "default"
	}
	agent := tui.SanitizeText(snap.Agent)
	if agent == "" {
		agent = tui.SanitizeText(snap.Harness)
	}
	if agent == "" {
		return "aide · " + profile
	}
	return fmt.Sprintf("aide · %s (%s)", profile, agent)
}

func launchHUDSubtitle(snap *status.Snapshot) string {
	if snap == nil {
		return ""
	}
	if snap.ProjectRoot != "" {
		return snap.ProjectRoot
	}
	if snap.CWD != "" {
		return snap.CWD
	}
	return snap.HarnessConfigDir
}

func renderFreshGrantLines(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	if snap == nil {
		return nil
	}
	var out []string
	wrapW := max(maxW-2, 8)
	for _, c := range snap.Capabilities {
		if !c.FreshGrant {
			continue
		}
		msg := "fresh grant: " + c.Name
		for i, wl := range tui.WrapPathOrText(msg, wrapW, wrapW) {
			if i == 0 {
				out = append(out, theme.StatusInfo.Render("• "+wl))
			} else {
				out = append(out, theme.StatusInfo.Render("  "+wl))
			}
		}
	}
	return out
}

func renderRightAlertsPane(snap *status.Snapshot, theme tui.Theme, maxW int) []string {
	var out []string
	out = append(out, tui.RenderSubheading(theme, "Alerts & Notices", maxW)...)
	alerts := statusview.CompactAlertLines(snap, theme, maxW)
	if len(alerts) > 0 {
		out = append(out, alerts...)
	} else {
		out = append(out, theme.StatusOK.Render("✓ No posture alerts"))
	}
	out = append(out, renderFreshGrantLines(snap, theme, maxW)...)
	return out
}

func renderFooterLines(theme tui.Theme, mode config.ShowInfoMode, tuiKey byte, hotkeyLabel string, maxW int, remaining time.Duration, paused bool, noticeMsg string) []string {
	var statusBadge string
	if paused {
		statusBadge = theme.StatusWarn.Render("[paused]")
	} else {
		secs := max(int(math.Ceil(remaining.Seconds())), 1)
		statusBadge = theme.Muted.Render(fmt.Sprintf("Launching in %ds…", secs))
	}

	modeText := theme.Muted.Render("Startup HUD: ") + theme.KeyBadge.Render(string((&mode).EffectiveMode()))
	launchHint := "Enter/Esc launch"
	if tuiKey == escByte {
		launchHint = "Enter launch"
	}
	hints := fmt.Sprintf("%s · %s config · Ctrl+W HUD · type to send", launchHint, hotkeyLabel)
	if maxW < 64 {
		hints = fmt.Sprintf("Enter launch · %s cfg · Ctrl+W · type", hotkeyLabel)
	}

	firstLine := statusBadge + "  " + modeText
	lines := []string{tui.RenderDivider(theme, maxW)}
	if lipgloss.Width(firstLine)+3+lipgloss.Width(hints) <= maxW {
		lines = append(lines, firstLine+" · "+theme.KeyDesc.Render(hints))
	} else {
		if lipgloss.Width(firstLine) <= maxW {
			lines = append(lines, firstLine)
		} else {
			for _, wl := range tui.WrapPathOrText(stripANSIForWidth(firstLine), maxW, maxW) {
				lines = append(lines, theme.Muted.Render(wl))
			}
		}
		for _, wl := range tui.WrapPathOrText(hints, maxW, maxW) {
			lines = append(lines, theme.KeyDesc.Render(wl))
		}
	}
	if noticeMsg != "" {
		for _, wl := range tui.WrapPathOrText(noticeMsg, maxW, maxW) {
			lines = append(lines, theme.StatusWarn.Render(wl))
		}
	}
	return lines
}

func stripANSIForWidth(s string) string {
	clean := tui.StripANSI(s)
	if !utf8.ValidString(clean) {
		return strings.ToValidUTF8(clean, "")
	}
	return clean
}
