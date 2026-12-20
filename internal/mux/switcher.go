package mux

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
	"unicode"

	"github.com/jskswamy/aide/internal/sessionctl"
)

const (
	listLiveTimeout = 1 * time.Second
	focusTimeout    = 2 * time.Second
	cmdWaitDelay    = 250 * time.Millisecond
	stderrTailLimit = 200
)

var (
	// ErrUnsupportedMux indicates pane switching is not supported in the active multiplexer.
	ErrUnsupportedMux = errors.New("mux: pane switching not supported in current multiplexer")
	// ErrPaneNotFound indicates the target pane is no longer open.
	ErrPaneNotFound = errors.New("mux: target pane is no longer open")
	// ErrPartialFocus indicates a multi-step focus shifted partially before failing.
	ErrPartialFocus = errors.New("mux: focus shifted partially; skipping automatic resume")
	// ErrMuxCommandFailed indicates a multiplexer CLI command or input validation failed.
	ErrMuxCommandFailed = errors.New("mux: multiplexer command failed")
)

var (
	rexPaneIDRE    = regexp.MustCompile(`^block:[0-9a-zA-Z-]+$`)
	rexSessionIDRE = regexp.MustCompile(`^session:[0-9a-zA-Z-]+$`)
	rexWindowIDRE  = regexp.MustCompile(`^window:[0-9a-zA-Z-]+$`)
	rexClientIDRE  = regexp.MustCompile(`^client:[0-9a-zA-Z-]+$`)
	tmuxPaneIDRE   = regexp.MustCompile(`^%[0-9]+$`)
	herdrIDRE      = regexp.MustCompile(`^[a-zA-Z0-9:_][a-zA-Z0-9:_-]*$`)
)

// PaneLocation describes a live, verified pane in the active multiplexer.
type PaneLocation struct {
	Mux     string // "rex", "tmux", "herdr"
	PaneID  string // canonical allowlist-validated ID returned by ListLive
	Session string // allowlist-validated mux session or workspace ID
	Tab     string // allowlist-validated mux tab/window ID
	TTY     string // canonical /dev/... pane TTY when reported (tmux #{pane_tty})
}

// PaneSwitcher abstracts live pane discovery and pane focusing behind one
// common interface. Detection stays internal to DetectSwitcher.
type PaneSwitcher interface {
	Name() string
	PaneID(panes sessionctl.Panes) string
	ListLive(ctx context.Context) (map[string]PaneLocation, error)
	Focus(ctx context.Context, loc PaneLocation) error
}

// DetectSwitcher selects the active multiplexer from outer host env
// (os.Getenv by default, with getenv test seam) with innermost-first precedence:
// rex (REX_BLOCK != "") > tmux (TMUX != "") > herdr (HERDR_PANE_ID/HERDR_PANE != "").
// Returns nil when no supported switcher is active.
func DetectSwitcher(getenv func(string) string) PaneSwitcher {
	if getenv == nil {
		getenv = os.Getenv
	}
	switch {
	case getenv("REX_BLOCK") != "":
		return newRexSwitcher(defaultCmdRunner)
	case getenv("TMUX") != "":
		return newTmuxSwitcher(defaultCmdRunner)
	case getenv("HERDR_PANE_ID") != "" || getenv("HERDR_PANE") != "":
		return newHerdrSwitcher(defaultCmdRunner)
	default:
		return nil
	}
}

// CanonicalTTY normalizes a terminal device path to a canonical /dev/... form.
// Returns "" when tty is empty, contains control characters or whitespace, or
// does not resolve beneath /dev/.
func CanonicalTTY(tty string) string {
	s := strings.TrimSpace(tty)
	if s == "" || s == "?" || hasControlOrWhitespace(s, true) {
		return ""
	}
	if !strings.HasPrefix(s, "/") {
		s = "/dev/" + s
	}
	clean := filepath.Clean(s)
	if !strings.HasPrefix(clean, "/dev/") || clean == "/dev" || clean == "/dev/" {
		return ""
	}
	return clean
}

// MatchesTTY reports whether metaTTY and paneTTY refer to the same canonical
// /dev/... terminal device. Fails closed when either value is empty or invalid.
func MatchesTTY(metaTTY, paneTTY string) bool {
	cm := CanonicalTTY(metaTTY)
	cp := CanonicalTTY(paneTTY)
	return cm != "" && cp != "" && cm == cp
}

type cmdResult struct {
	stdout   []byte
	stderr   []byte
	exitCode int
	err      error
}

type cmdRunner func(ctx context.Context, name string, args ...string) cmdResult

func defaultCmdRunner(ctx context.Context, name string, args ...string) cmdResult {
	cmd := exec.CommandContext(ctx, name, args...)
	cmd.WaitDelay = cmdWaitDelay
	var stdout, stderr bytes.Buffer
	cmd.Stdout = &stdout
	cmd.Stderr = &stderr
	err := cmd.Run()
	exitCode := 0
	if err != nil {
		var exitErr *exec.ExitError
		if errors.As(err, &exitErr) {
			exitCode = exitErr.ExitCode()
		}
	}
	return cmdResult{
		stdout:   stdout.Bytes(),
		stderr:   stderr.Bytes(),
		exitCode: exitCode,
		err:      err,
	}
}

func withMuxTimeout(ctx context.Context, d time.Duration) (context.Context, context.CancelFunc) {
	if ctx == nil {
		ctx = context.Background()
	}
	return context.WithTimeout(ctx, d)
}

func hasControlOrWhitespace(s string, rejectWhitespace bool) bool {
	for _, r := range s {
		if unicode.IsControl(r) {
			return true
		}
		if rejectWhitespace && unicode.IsSpace(r) {
			return true
		}
	}
	return false
}

func sanitizeStderrTail(b []byte) string {
	s := strings.TrimSpace(string(b))
	if s == "" {
		return ""
	}
	var out strings.Builder
	out.Grow(len(s))
	inEscape := false
	for _, r := range s {
		if inEscape {
			if (r >= 'A' && r <= 'Z') || (r >= 'a' && r <= 'z') {
				inEscape = false
			}
			continue
		}
		if r == '\x1b' {
			inEscape = true
			continue
		}
		if unicode.IsControl(r) {
			if r == '\n' || r == '\r' || r == '\t' {
				out.WriteByte(' ')
			}
			continue
		}
		out.WriteRune(r)
	}
	cleaned := strings.Join(strings.Fields(out.String()), " ")
	if len(cleaned) > stderrTailLimit {
		return cleaned[:stderrTailLimit]
	}
	return cleaned
}

func stderrSuffix(b []byte) string {
	tail := sanitizeStderrTail(b)
	if tail == "" {
		return ""
	}
	return ": " + tail
}

func validRexPaneID(s string) bool {
	return rexPaneIDRE.MatchString(s)
}

func validRexSessionOrTab(s string) bool {
	return s != "" && !strings.HasPrefix(s, "-") && !hasControlOrWhitespace(s, true)
}

func validTmuxPaneID(s string) bool {
	return tmuxPaneIDRE.MatchString(s)
}

func validTmuxName(s string) bool {
	return s != "" && !strings.HasPrefix(s, "-") && !hasControlOrWhitespace(s, false)
}

func validHerdrID(s string) bool {
	return herdrIDRE.MatchString(s)
}

func validateLocationMux(expected, actual string) error {
	if actual != "" && actual != expected {
		return fmt.Errorf("%w: expected mux %q, got %q", ErrMuxCommandFailed, expected, actual)
	}
	return nil
}

// --- rex ---

type rexSwitcher struct {
	run cmdRunner
}

func newRexSwitcher(run cmdRunner) *rexSwitcher {
	if run == nil {
		run = defaultCmdRunner
	}
	return &rexSwitcher{run: run}
}

func (r *rexSwitcher) Name() string { return MuxRex }

func (r *rexSwitcher) PaneID(panes sessionctl.Panes) string { return panes.RexBlock }

func (r *rexSwitcher) ListLive(ctx context.Context) (map[string]PaneLocation, error) {
	ctx, cancel := withMuxTimeout(ctx, listLiveTimeout)
	defer cancel()

	res := r.run(ctx, "rex", "block", "ls", "-A", "--short=false", "--autostart=false")
	if res.err != nil {
		return nil, fmt.Errorf("%w: rex block ls failed: %v%s", ErrMuxCommandFailed, res.err, stderrSuffix(res.stderr))
	}

	out := make(map[string]PaneLocation)
	for _, rawLine := range strings.Split(strings.ReplaceAll(string(res.stdout), "\r\n", "\n"), "\n") {
		line := strings.TrimSpace(rawLine)
		if line == "" {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		if fields[0] == "SESSION" && fields[2] == "ID" {
			continue
		}
		session, tab, paneID := fields[0], fields[1], fields[2]
		if !validRexPaneID(paneID) || !validRexSessionOrTab(session) || !validRexSessionOrTab(tab) {
			continue
		}
		out[paneID] = PaneLocation{
			Mux:     MuxRex,
			PaneID:  paneID,
			Session: session,
			Tab:     tab,
		}
	}
	return out, nil
}

func (r *rexSwitcher) Focus(ctx context.Context, loc PaneLocation) error {
	if err := validateLocationMux(MuxRex, loc.Mux); err != nil {
		return err
	}
	if !validRexPaneID(loc.PaneID) {
		return fmt.Errorf("%w: invalid rex pane ID %q", ErrMuxCommandFailed, loc.PaneID)
	}
	if !validRexSessionOrTab(loc.Session) {
		return fmt.Errorf("%w: invalid rex session %q", ErrMuxCommandFailed, loc.Session)
	}
	if loc.Tab != "" && !validRexSessionOrTab(loc.Tab) {
		return fmt.Errorf("%w: invalid rex tab %q", ErrMuxCommandFailed, loc.Tab)
	}

	ctx, cancel := withMuxTimeout(ctx, focusTimeout)
	defer cancel()

	// Inspect the target block to resolve its canonical session_id, window_id,
	// and owning app client so we can switch the Rex GUI session in addition to
	// focusing the block within that session.
	inspRes := r.run(ctx, "rex", "block", "inspect", "--autostart=false", "--json", "-s", loc.Session, "--", loc.PaneID)
	if inspRes.err != nil {
		if inspRes.exitCode == 3 {
			return fmt.Errorf("%w: rex block %s%s", ErrPaneNotFound, loc.PaneID, stderrSuffix(inspRes.stderr))
		}
		return fmt.Errorf("%w: rex block inspect failed: %v%s", ErrMuxCommandFailed, inspRes.err, stderrSuffix(inspRes.stderr))
	}

	var inspected struct {
		SessionID string `json:"session_id"`
		Block     struct {
			WindowID string `json:"window_id"`
			Owner    string `json:"owner"`
		} `json:"block"`
	}
	if err := json.Unmarshal(inspRes.stdout, &inspected); err != nil {
		return fmt.Errorf("%w: invalid rex block inspect JSON: %v", ErrMuxCommandFailed, err)
	}
	if !rexSessionIDRE.MatchString(inspected.SessionID) {
		return fmt.Errorf("%w: invalid rex session_id %q", ErrMuxCommandFailed, inspected.SessionID)
	}
	if inspected.Block.WindowID != "" && !rexWindowIDRE.MatchString(inspected.Block.WindowID) {
		return fmt.Errorf("%w: invalid rex window_id %q", ErrMuxCommandFailed, inspected.Block.WindowID)
	}
	if inspected.Block.Owner != "" && !rexClientIDRE.MatchString(inspected.Block.Owner) {
		return fmt.Errorf("%w: invalid rex client owner %q", ErrMuxCommandFailed, inspected.Block.Owner)
	}

	focusRes := r.run(ctx, "rex", "block", "focus", "--autostart=false", "-s", inspected.SessionID, "--", loc.PaneID)
	if focusRes.err != nil {
		if focusRes.exitCode == 3 {
			return fmt.Errorf("%w: rex block %s%s", ErrPaneNotFound, loc.PaneID, stderrSuffix(focusRes.stderr))
		}
		return fmt.Errorf("%w: rex block focus failed: %v%s", ErrMuxCommandFailed, focusRes.err, stderrSuffix(focusRes.stderr))
	}

	selectArgs := []string{"--autostart=false"}
	if inspected.Block.Owner != "" {
		selectArgs = append(selectArgs, "-C", inspected.Block.Owner)
	}
	selectArgs = append(selectArgs, "do", "session.select", "session_id="+inspected.SessionID)
	if inspected.Block.WindowID != "" {
		selectArgs = append(selectArgs, "window_id="+inspected.Block.WindowID)
	}
	selRes := r.run(ctx, "rex", selectArgs...)
	if selRes.err != nil {
		return fmt.Errorf("%w: rex session.select failed after block focus: %v%s", ErrPartialFocus, selRes.err, stderrSuffix(selRes.stderr))
	}
	return nil
}

// --- tmux ---

type tmuxSwitcher struct {
	run cmdRunner
}

func newTmuxSwitcher(run cmdRunner) *tmuxSwitcher {
	if run == nil {
		run = defaultCmdRunner
	}
	return &tmuxSwitcher{run: run}
}

func (t *tmuxSwitcher) Name() string { return MuxTmux }

func (t *tmuxSwitcher) PaneID(panes sessionctl.Panes) string { return panes.TmuxPane }

func (t *tmuxSwitcher) ListLive(ctx context.Context) (map[string]PaneLocation, error) {
	ctx, cancel := withMuxTimeout(ctx, listLiveTimeout)
	defer cancel()

	res := t.run(ctx, "tmux", "list-panes", "-a", "-F", "#{pane_id}\t#{session_name}\t#{window_id}\t#{pane_tty}")
	if res.err != nil {
		return nil, fmt.Errorf("%w: tmux list-panes failed: %v%s", ErrMuxCommandFailed, res.err, stderrSuffix(res.stderr))
	}

	out := make(map[string]PaneLocation)
	for _, rawLine := range strings.Split(strings.ReplaceAll(string(res.stdout), "\r\n", "\n"), "\n") {
		if rawLine == "" {
			continue
		}
		fields := strings.Split(rawLine, "\t")
		if len(fields) < 3 {
			continue
		}
		paneID, session, tab := fields[0], fields[1], fields[2]
		if !validTmuxPaneID(paneID) || !validTmuxName(session) || (tab != "" && !validTmuxName(tab)) {
			continue
		}
		var tty string
		if len(fields) >= 4 {
			tty = CanonicalTTY(fields[3])
		}
		out[paneID] = PaneLocation{
			Mux:     MuxTmux,
			PaneID:  paneID,
			Session: session,
			Tab:     tab,
			TTY:     tty,
		}
	}
	return out, nil
}

func isTmuxNotFound(stderr []byte) bool {
	s := strings.ToLower(string(stderr))
	return strings.Contains(s, "can't find pane") ||
		strings.Contains(s, "can't find window") ||
		strings.Contains(s, "can't find session") ||
		strings.Contains(s, "pane not found")
}

func (t *tmuxSwitcher) Focus(ctx context.Context, loc PaneLocation) error {
	if err := validateLocationMux(MuxTmux, loc.Mux); err != nil {
		return err
	}
	if !validTmuxPaneID(loc.PaneID) {
		return fmt.Errorf("%w: invalid tmux pane ID %q", ErrMuxCommandFailed, loc.PaneID)
	}
	if !validTmuxName(loc.Session) {
		return fmt.Errorf("%w: invalid tmux session %q", ErrMuxCommandFailed, loc.Session)
	}
	if loc.Tab != "" && !validTmuxName(loc.Tab) {
		return fmt.Errorf("%w: invalid tmux tab %q", ErrMuxCommandFailed, loc.Tab)
	}

	ctx, cancel := withMuxTimeout(ctx, focusTimeout)
	defer cancel()

	curRes := t.run(ctx, "tmux", "display-message", "-p", "#{session_name}\t#{window_id}")
	if curRes.err != nil {
		return fmt.Errorf("%w: tmux display-message failed: %v%s", ErrMuxCommandFailed, curRes.err, stderrSuffix(curRes.stderr))
	}
	curParts := strings.SplitN(strings.TrimSpace(string(curRes.stdout)), "\t", 2)
	currentSession := curParts[0]
	var currentWindow string
	if len(curParts) == 2 {
		currentWindow = curParts[1]
	}

	switched := false
	if currentSession != loc.Session {
		swRes := t.run(ctx, "tmux", "switch-client", "-t", loc.PaneID)
		if swRes.err != nil {
			if isTmuxNotFound(swRes.stderr) {
				return fmt.Errorf("%w: tmux pane %s%s", ErrPaneNotFound, loc.PaneID, stderrSuffix(swRes.stderr))
			}
			return fmt.Errorf("%w: tmux switch-client failed: %v%s", ErrMuxCommandFailed, swRes.err, stderrSuffix(swRes.stderr))
		}
		switched = true
	}

	winRes := t.run(ctx, "tmux", "select-window", "-t", loc.PaneID)
	if winRes.err != nil {
		if switched {
			return fmt.Errorf("%w: tmux select-window failed after switch-client: %v%s", ErrPartialFocus, winRes.err, stderrSuffix(winRes.stderr))
		}
		if isTmuxNotFound(winRes.stderr) {
			return fmt.Errorf("%w: tmux pane %s%s", ErrPaneNotFound, loc.PaneID, stderrSuffix(winRes.stderr))
		}
		return fmt.Errorf("%w: tmux select-window failed: %v%s", ErrMuxCommandFailed, winRes.err, stderrSuffix(winRes.stderr))
	}
	if loc.Tab != "" && currentWindow != loc.Tab {
		switched = true
	}

	paneRes := t.run(ctx, "tmux", "select-pane", "-t", loc.PaneID)
	if paneRes.err != nil {
		if switched {
			return fmt.Errorf("%w: tmux select-pane failed after focus transition: %v%s", ErrPartialFocus, paneRes.err, stderrSuffix(paneRes.stderr))
		}
		if isTmuxNotFound(paneRes.stderr) {
			return fmt.Errorf("%w: tmux pane %s%s", ErrPaneNotFound, loc.PaneID, stderrSuffix(paneRes.stderr))
		}
		return fmt.Errorf("%w: tmux select-pane failed: %v%s", ErrMuxCommandFailed, paneRes.err, stderrSuffix(paneRes.stderr))
	}
	return nil
}

// --- herdr ---

type herdrSwitcher struct {
	run cmdRunner
}

func newHerdrSwitcher(run cmdRunner) *herdrSwitcher {
	if run == nil {
		run = defaultCmdRunner
	}
	return &herdrSwitcher{run: run}
}

func (h *herdrSwitcher) Name() string { return MuxHerdr }

func (h *herdrSwitcher) PaneID(panes sessionctl.Panes) string { return panes.HerdrPane }

func (h *herdrSwitcher) ListLive(ctx context.Context) (map[string]PaneLocation, error) {
	ctx, cancel := withMuxTimeout(ctx, listLiveTimeout)
	defer cancel()

	res := h.run(ctx, "herdr", "pane", "list")
	if res.err != nil {
		return nil, fmt.Errorf("%w: herdr pane list failed: %v%s", ErrMuxCommandFailed, res.err, stderrSuffix(res.stderr))
	}

	var payload struct {
		Result struct {
			Panes []struct {
				PaneID      string `json:"pane_id"`
				WorkspaceID string `json:"workspace_id"`
				TabID       string `json:"tab_id"`
			} `json:"panes"`
		} `json:"result"`
	}
	if err := json.Unmarshal(res.stdout, &payload); err != nil {
		return nil, fmt.Errorf("%w: invalid herdr pane list JSON: %v", ErrMuxCommandFailed, err)
	}

	out := make(map[string]PaneLocation, len(payload.Result.Panes))
	for _, p := range payload.Result.Panes {
		if !validHerdrID(p.PaneID) || !validHerdrID(p.WorkspaceID) || !validHerdrID(p.TabID) {
			continue
		}
		out[p.PaneID] = PaneLocation{
			Mux:     MuxHerdr,
			PaneID:  p.PaneID,
			Session: p.WorkspaceID,
			Tab:     p.TabID,
		}
	}
	return out, nil
}

func (h *herdrSwitcher) Focus(ctx context.Context, loc PaneLocation) error {
	if err := validateLocationMux(MuxHerdr, loc.Mux); err != nil {
		return err
	}
	if !validHerdrID(loc.PaneID) {
		return fmt.Errorf("%w: invalid herdr pane ID %q", ErrMuxCommandFailed, loc.PaneID)
	}
	if !validHerdrID(loc.Session) {
		return fmt.Errorf("%w: invalid herdr workspace ID %q", ErrMuxCommandFailed, loc.Session)
	}
	if !validHerdrID(loc.Tab) {
		return fmt.Errorf("%w: invalid herdr tab ID %q", ErrMuxCommandFailed, loc.Tab)
	}

	ctx, cancel := withMuxTimeout(ctx, focusTimeout)
	defer cancel()

	wsRes := h.run(ctx, "herdr", "workspace", "focus", loc.Session)
	if wsRes.err != nil {
		return fmt.Errorf("%w: herdr workspace focus failed: %v%s", ErrMuxCommandFailed, wsRes.err, stderrSuffix(wsRes.stderr))
	}

	tabRes := h.run(ctx, "herdr", "tab", "focus", loc.Tab)
	if tabRes.err != nil {
		return fmt.Errorf("%w: herdr tab focus failed after workspace focus: %v%s", ErrPartialFocus, tabRes.err, stderrSuffix(tabRes.stderr))
	}
	return nil
}
