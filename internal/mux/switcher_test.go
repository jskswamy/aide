package mux

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jskswamy/aide/internal/sessionctl"
)

type recordedCall struct {
	name        string
	args        []string
	hasDeadline bool
	deadlineIn  time.Duration
}

func makeEnv(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func TestDetectSwitcher_Precedence(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		env  map[string]string
		want string
	}{
		{
			name: "none set returns nil",
			env:  map[string]string{},
			want: "",
		},
		{
			name: "unsupported muxes return nil",
			env: map[string]string{
				"ZELLIJ_PANE_ID": "1",
				"WEZTERM_PANE":   "2",
				"KITTY_WINDOW_ID": "3",
			},
			want: "",
		},
		{
			name: "rex wins over tmux and herdr",
			env: map[string]string{
				"REX_BLOCK":     "block:abc",
				"TMUX":          "/tmp/tmux-1000/default,123,0",
				"HERDR_PANE_ID": "pane-1",
			},
			want: MuxRex,
		},
		{
			name: "tmux wins over herdr",
			env: map[string]string{
				"TMUX":          "/tmp/tmux-1000/default,123,0",
				"HERDR_PANE_ID": "pane-1",
				"HERDR_PANE":    "pane-2",
			},
			want: MuxTmux,
		},
		{
			name: "herdr via HERDR_PANE_ID",
			env:  map[string]string{"HERDR_PANE_ID": "pane-1"},
			want: MuxHerdr,
		},
		{
			name: "herdr via HERDR_PANE fallback",
			env:  map[string]string{"HERDR_PANE": "pane-2"},
			want: MuxHerdr,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			sw := DetectSwitcher(makeEnv(tc.env))
			if tc.want == "" {
				if sw != nil {
					t.Fatalf("DetectSwitcher() = %q, want nil", sw.Name())
				}
				return
			}
			if sw == nil || sw.Name() != tc.want {
				t.Fatalf("DetectSwitcher() = %v, want %q", sw, tc.want)
			}
		})
	}
}

func TestPaneSwitcher_PaneID(t *testing.T) {
	t.Parallel()

	panes := sessionctl.Panes{
		RexBlock:  "block:r1",
		TmuxPane:  "%42",
		HerdrPane: "pane:h1",
	}
	if got := newRexSwitcher(nil).PaneID(panes); got != "block:r1" {
		t.Fatalf("rex PaneID = %q, want block:r1", got)
	}
	if got := newTmuxSwitcher(nil).PaneID(panes); got != "%42" {
		t.Fatalf("tmux PaneID = %q, want %%42", got)
	}
	if got := newHerdrSwitcher(nil).PaneID(panes); got != "pane:h1" {
		t.Fatalf("herdr PaneID = %q, want pane:h1", got)
	}
}

func TestCanonicalTTYAndMatchesTTY(t *testing.T) {
	t.Parallel()

	tests := []struct {
		in   string
		want string
	}{
		{"", ""},
		{"   ", ""},
		{"?", ""},
		{"not a tty", ""},
		{"/dev/", ""},
		{"/dev/../etc/passwd", ""},
		{"../etc/passwd", ""},
		{"/tmp/ttys001", ""},
		{"/dev/ttys001\x00", ""},
		{"ttys004", "/dev/ttys004"},
		{"pts/3", "/dev/pts/3"},
		{"/dev/ttys004", "/dev/ttys004"},
		{"/dev//ttys004", "/dev/ttys004"},
		{" /dev/./pts/3\n", "/dev/pts/3"},
	}

	for _, tc := range tests {
		if got := CanonicalTTY(tc.in); got != tc.want {
			t.Errorf("CanonicalTTY(%q) = %q, want %q", tc.in, got, tc.want)
		}
	}

	if !MatchesTTY("ttys004", "/dev//ttys004") {
		t.Error("MatchesTTY should match normalized /dev/ttys004")
	}
	if MatchesTTY("", "") {
		t.Error("MatchesTTY must fail closed for empty TTYs")
	}
	if MatchesTTY("/dev/ttys004", "") {
		t.Error("MatchesTTY must fail closed when pane TTY is empty")
	}
	if MatchesTTY("", "/dev/ttys004") {
		t.Error("MatchesTTY must fail closed when meta TTY is empty")
	}
	if MatchesTTY("/dev/ttys004", "/dev/ttys005") {
		t.Error("MatchesTTY must return false for different TTYs")
	}
	if MatchesTTY("/tmp/fake", "/tmp/fake") {
		t.Error("MatchesTTY must fail closed for non-/dev paths")
	}
}

func TestRexSwitcher_ListLiveAndFocus(t *testing.T) {
	t.Parallel()

	stdout := strings.Join([]string{
		"SESSION                         WINDOW  ID                                          FLAVOR                           LABEL  PLACEMENT  OWNER",
		"quick-terminal                  1       block:01a24ea6-e711-7835-a941-12d02bfc142a  com.superlogical.terminal.shell  shell  placed     client:1",
		"jskswamy/skills                 2       block:01a28c0a-b69b-77d7-bdd2-f39657ec0a5f  com.superlogical.terminal.shell  shell  placed     client:1",
		"-bad-session                    1       block:01a28c0a-0000-0000-0000-000000000001  shell                            shell  placed     client:1",
		"good-session                    -badtab block:01a28c0a-0000-0000-0000-000000000002  shell                            shell  placed     client:1",
		"good-session                    1       block:bad_id!                               shell                            shell  placed     client:1",
		"",
	}, "\n")

	inspectJSON := `{
		"session_id": "session:01a28c0a-0000-7000-8000-000000000010",
		"block": {
			"block_id": "block:01a28c0a-b69b-77d7-bdd2-f39657ec0a5f",
			"window_id": "window:01a28c0a-0000-7000-8000-000000000020",
			"owner": "client:01a28801-5be0-7a41-916d-ebdaadf6b570"
		}
	}`

	var calls []recordedCall
	sw := newRexSwitcher(func(ctx context.Context, name string, args ...string) cmdResult {
		dl, ok := ctx.Deadline()
		calls = append(calls, recordedCall{
			name:        name,
			args:        slices.Clone(args),
			hasDeadline: ok,
			deadlineIn:  time.Until(dl),
		})
		if len(args) >= 2 && args[0] == "block" && args[1] == "ls" {
			return cmdResult{stdout: []byte(stdout)}
		}
		if len(args) >= 2 && args[0] == "block" && args[1] == "inspect" {
			return cmdResult{stdout: []byte(inspectJSON)}
		}
		return cmdResult{}
	})

	panes, err := sw.ListLive(context.Background())
	if err != nil {
		t.Fatalf("ListLive error: %v", err)
	}
	if len(panes) != 2 {
		t.Fatalf("ListLive returned %d panes, want 2: %+v", len(panes), panes)
	}
	got, ok := panes["block:01a28c0a-b69b-77d7-bdd2-f39657ec0a5f"]
	if !ok || got.Mux != MuxRex || got.Session != "jskswamy/skills" || got.Tab != "2" {
		t.Fatalf("unexpected rex pane: %+v (ok=%v)", got, ok)
	}
	wantListArgs := []string{"block", "ls", "-A", "--short=false", "--autostart=false"}
	if !slices.Equal(calls[0].args, wantListArgs) {
		t.Fatalf("rex list args = %v, want %v", calls[0].args, wantListArgs)
	}
	if !calls[0].hasDeadline || calls[0].deadlineIn > listLiveTimeout+100*time.Millisecond {
		t.Fatalf("rex list deadline not bounded to %v: has=%v in=%v", listLiveTimeout, calls[0].hasDeadline, calls[0].deadlineIn)
	}

	if err := sw.Focus(context.Background(), got); err != nil {
		t.Fatalf("Focus error: %v", err)
	}
	if len(calls) != 4 {
		t.Fatalf("Focus ran %d total calls (incl. list), want 4: %+v", len(calls), calls)
	}
	wantInspectArgs := []string{"block", "inspect", "--autostart=false", "--json", "-s", "jskswamy/skills", "--", got.PaneID}
	if !slices.Equal(calls[1].args, wantInspectArgs) {
		t.Fatalf("rex inspect args = %v, want %v", calls[1].args, wantInspectArgs)
	}
	wantFocusArgs := []string{"block", "focus", "--autostart=false", "-s", "session:01a28c0a-0000-7000-8000-000000000010", "--", got.PaneID}
	if !slices.Equal(calls[2].args, wantFocusArgs) {
		t.Fatalf("rex focus args = %v, want %v", calls[2].args, wantFocusArgs)
	}
	wantSelectArgs := []string{
		"--autostart=false",
		"-C", "client:01a28801-5be0-7a41-916d-ebdaadf6b570",
		"do", "session.select",
		"session_id=session:01a28c0a-0000-7000-8000-000000000010",
		"window_id=window:01a28c0a-0000-7000-8000-000000000020",
	}
	if !slices.Equal(calls[3].args, wantSelectArgs) {
		t.Fatalf("rex session.select args = %v, want %v", calls[3].args, wantSelectArgs)
	}
	if !calls[1].hasDeadline || calls[1].deadlineIn > focusTimeout+100*time.Millisecond {
		t.Fatalf("rex focus deadline not bounded to %v: has=%v in=%v", focusTimeout, calls[1].hasDeadline, calls[1].deadlineIn)
	}

	// Optional owner and window_id are omitted when empty in inspect JSON.
	var minimalCalls []recordedCall
	swMinimal := newRexSwitcher(func(_ context.Context, name string, args ...string) cmdResult {
		minimalCalls = append(minimalCalls, recordedCall{name: name, args: slices.Clone(args)})
		if len(args) >= 2 && args[1] == "inspect" {
			return cmdResult{stdout: []byte(`{"session_id":"session:abc-1","block":{}}`)}
		}
		return cmdResult{}
	})
	if err := swMinimal.Focus(context.Background(), got); err != nil {
		t.Fatalf("minimal Focus error: %v", err)
	}
	wantMinimalSelect := []string{"--autostart=false", "do", "session.select", "session_id=session:abc-1"}
	if len(minimalCalls) != 3 || !slices.Equal(minimalCalls[2].args, wantMinimalSelect) {
		t.Fatalf("minimal rex session.select calls = %+v, want %v", minimalCalls, wantMinimalSelect)
	}
}

func TestRexSwitcher_ErrorsAndInjectionRejection(t *testing.T) {
	t.Parallel()

	invoked := false
	sw := newRexSwitcher(func(_ context.Context, _ string, _ ...string) cmdResult {
		invoked = true
		return cmdResult{}
	})

	badLocs := []PaneLocation{
		{Mux: MuxTmux, PaneID: "block:abc-1", Session: "s1", Tab: "1"},
		{Mux: MuxRex, PaneID: "-flag", Session: "s1", Tab: "1"},
		{Mux: MuxRex, PaneID: "block:abc_1", Session: "s1", Tab: "1"},
		{Mux: MuxRex, PaneID: "block:abc-1", Session: "-s", Tab: "1"},
		{Mux: MuxRex, PaneID: "block:abc-1", Session: "bad session", Tab: "1"},
		{Mux: MuxRex, PaneID: "block:abc-1", Session: "s1\x1b[31m", Tab: "1"},
		{Mux: MuxRex, PaneID: "block:abc-1", Session: "s1", Tab: "-w"},
		{Mux: MuxRex, PaneID: "block:abc-1", Session: "s1", Tab: "tab\n1"},
		{Mux: MuxRex, PaneID: "block:abc-1", Session: "", Tab: "1"},
	}
	for _, loc := range badLocs {
		if err := sw.Focus(context.Background(), loc); !errors.Is(err, ErrMuxCommandFailed) {
			t.Errorf("Focus(%+v) = %v, want ErrMuxCommandFailed", loc, err)
		}
	}
	if invoked {
		t.Fatal("command runner must not be invoked on allowlist rejection")
	}

	target := PaneLocation{Mux: MuxRex, PaneID: "block:abc-1", Session: "s1"}

	// Inspect exit 3 -> ErrPaneNotFound (and sanitizes ANSI escapes).
	swNotFound := newRexSwitcher(func(_ context.Context, _ string, _ ...string) cmdResult {
		return cmdResult{exitCode: 3, stderr: []byte("\x1b[31mnot found\x1b[0m\n"), err: errors.New("exit status 3")}
	})
	err := swNotFound.Focus(context.Background(), target)
	if !errors.Is(err, ErrPaneNotFound) {
		t.Fatalf("rex inspect exit 3 error = %v, want ErrPaneNotFound", err)
	}
	if strings.Contains(err.Error(), "\x1b") {
		t.Fatalf("error should sanitize ANSI escapes: %q", err.Error())
	}

	// Inspect exit 1 -> ErrMuxCommandFailed.
	swFail := newRexSwitcher(func(_ context.Context, _ string, _ ...string) cmdResult {
		return cmdResult{exitCode: 1, stderr: []byte("boom"), err: errors.New("exit status 1")}
	})
	if err := swFail.Focus(context.Background(), target); !errors.Is(err, ErrMuxCommandFailed) {
		t.Fatalf("rex inspect exit 1 error = %v, want ErrMuxCommandFailed", err)
	}

	// Invalid inspect payloads must be rejected before calling block focus or session.select.
	badInspectPayloads := []string{
		`{not json`,
		`{"session_id":"-flag","block":{}}`,
		`{"session_id":"session:ok-1","block":{"window_id":"-bad"}}`,
		`{"session_id":"session:ok-1","block":{"owner":"-bad"}}`,
	}
	for _, payload := range badInspectPayloads {
		step := 0
		swBad := newRexSwitcher(func(_ context.Context, _ string, _ ...string) cmdResult {
			step++
			if step == 1 {
				return cmdResult{stdout: []byte(payload)}
			}
			t.Fatalf("runner invoked past invalid inspect payload %s", payload)
			return cmdResult{}
		})
		if err := swBad.Focus(context.Background(), target); !errors.Is(err, ErrMuxCommandFailed) {
			t.Errorf("Focus with inspect payload %s = %v, want ErrMuxCommandFailed", payload, err)
		}
	}

	validInspect := `{"session_id":"session:ok-1","block":{"window_id":"window:ok-1","owner":"client:ok-1"}}`

	// block focus exit 3 -> ErrPaneNotFound without calling session.select.
	swFocusGone := newRexSwitcher(func(_ context.Context, _ string, args ...string) cmdResult {
		if len(args) >= 2 && args[1] == "inspect" {
			return cmdResult{stdout: []byte(validInspect)}
		}
		if len(args) >= 2 && args[1] == "focus" {
			return cmdResult{exitCode: 3, stderr: []byte("gone"), err: errors.New("exit status 3")}
		}
		t.Fatalf("unexpected call after failed block focus: %v", args)
		return cmdResult{}
	})
	if err := swFocusGone.Focus(context.Background(), target); !errors.Is(err, ErrPaneNotFound) {
		t.Fatalf("rex block focus exit 3 = %v, want ErrPaneNotFound", err)
	}

	// session.select failure after block focus -> ErrPartialFocus.
	swSelectFail := newRexSwitcher(func(_ context.Context, _ string, args ...string) cmdResult {
		if len(args) >= 2 && args[1] == "inspect" {
			return cmdResult{stdout: []byte(validInspect)}
		}
		if slices.Contains(args, "session.select") {
			return cmdResult{exitCode: 1, stderr: []byte("no client"), err: errors.New("exit status 1")}
		}
		return cmdResult{}
	})
	if err := swSelectFail.Focus(context.Background(), target); !errors.Is(err, ErrPartialFocus) {
		t.Fatalf("rex session.select failure = %v, want ErrPartialFocus", err)
	}
}

func TestTmuxSwitcher_ListLiveSameAndCrossSessionFocus(t *testing.T) {
	t.Parallel()

	stdout := strings.Join([]string{
		"%1\twork\t@1\t/dev/ttys001",
		"%2\tother space\t@3\tttys002",
		"%3\t-bad\t@4\t/dev/ttys003",
		"%4\twork\t-badtab\t/dev/ttys004",
		"bad\twork\t@5\t/dev/ttys005",
		"",
	}, "\n")

	var calls []recordedCall
	currentSession := "work"
	sw := newTmuxSwitcher(func(_ context.Context, name string, args ...string) cmdResult {
		calls = append(calls, recordedCall{name: name, args: slices.Clone(args)})
		switch args[0] {
		case "list-panes":
			return cmdResult{stdout: []byte(stdout)}
		case "display-message":
			return cmdResult{stdout: []byte(currentSession + "\n")}
		default:
			return cmdResult{}
		}
	})

	panes, err := sw.ListLive(context.Background())
	if err != nil {
		t.Fatalf("ListLive error: %v", err)
	}
	if len(panes) != 2 {
		t.Fatalf("ListLive returned %d panes, want 2: %+v", len(panes), panes)
	}
	if got := panes["%2"]; got.Mux != MuxTmux || got.Session != "other space" || got.Tab != "@3" || got.TTY != "/dev/ttys002" {
		t.Fatalf("unexpected tmux pane %%2: %+v", got)
	}
	wantListArgs := []string{"list-panes", "-a", "-F", "#{pane_id}\t#{session_name}\t#{window_id}\t#{pane_tty}"}
	if !slices.Equal(calls[0].args, wantListArgs) {
		t.Fatalf("tmux list args = %v, want %v", calls[0].args, wantListArgs)
	}

	// Same-session focus skips switch-client.
	calls = nil
	if err := sw.Focus(context.Background(), panes["%1"]); err != nil {
		t.Fatalf("same-session Focus error: %v", err)
	}
	if len(calls) != 3 {
		t.Fatalf("same-session Focus ran %d calls, want 3: %+v", len(calls), calls)
	}
	if calls[0].args[0] != "display-message" || calls[1].args[0] != "select-window" || calls[2].args[0] != "select-pane" {
		t.Fatalf("unexpected same-session call order: %+v", calls)
	}

	// Cross-session focus runs switch-client before select-window and select-pane.
	calls = nil
	if err := sw.Focus(context.Background(), panes["%2"]); err != nil {
		t.Fatalf("cross-session Focus error: %v", err)
	}
	if len(calls) != 4 {
		t.Fatalf("cross-session Focus ran %d calls, want 4: %+v", len(calls), calls)
	}
	if calls[0].args[0] != "display-message" ||
		!slices.Equal(calls[1].args, []string{"switch-client", "-t", "%2"}) ||
		!slices.Equal(calls[2].args, []string{"select-window", "-t", "%2"}) ||
		!slices.Equal(calls[3].args, []string{"select-pane", "-t", "%2"}) {
		t.Fatalf("unexpected cross-session calls: %+v", calls)
	}
}

func TestTmuxSwitcher_ErrorsPartialFocusAndInjectionRejection(t *testing.T) {
	t.Parallel()

	invoked := false
	swReject := newTmuxSwitcher(func(_ context.Context, _ string, _ ...string) cmdResult {
		invoked = true
		return cmdResult{}
	})
	badLocs := []PaneLocation{
		{Mux: MuxRex, PaneID: "%1", Session: "s1", Tab: "@1"},
		{Mux: MuxTmux, PaneID: "-t", Session: "s1", Tab: "@1"},
		{Mux: MuxTmux, PaneID: "1", Session: "s1", Tab: "@1"},
		{Mux: MuxTmux, PaneID: "%1", Session: "-bad", Tab: "@1"},
		{Mux: MuxTmux, PaneID: "%1", Session: "s1\x00", Tab: "@1"},
		{Mux: MuxTmux, PaneID: "%1", Session: "s1", Tab: "-bad"},
		{Mux: MuxTmux, PaneID: "%1", Session: "s1", Tab: "@1\n"},
	}
	for _, loc := range badLocs {
		if err := swReject.Focus(context.Background(), loc); !errors.Is(err, ErrMuxCommandFailed) {
			t.Errorf("Focus(%+v) = %v, want ErrMuxCommandFailed", loc, err)
		}
	}
	if invoked {
		t.Fatal("tmux runner must not be invoked on allowlist rejection")
	}

	target := PaneLocation{Mux: MuxTmux, PaneID: "%9", Session: "other", Tab: "@9"}

	// switch-client failure is fatal (not ErrPartialFocus).
	swSwitchFail := newTmuxSwitcher(func(_ context.Context, _ string, args ...string) cmdResult {
		if args[0] == "display-message" {
			return cmdResult{stdout: []byte("cur\n")}
		}
		if args[0] == "switch-client" {
			return cmdResult{exitCode: 1, stderr: []byte("can't find pane: %9"), err: errors.New("exit status 1")}
		}
		t.Fatalf("unexpected call after failed switch-client: %v", args)
		return cmdResult{}
	})
	if err := swSwitchFail.Focus(context.Background(), target); !errors.Is(err, ErrPaneNotFound) {
		t.Fatalf("switch-client missing pane error = %v, want ErrPaneNotFound", err)
	}

	// select-window failure after switch-client -> ErrPartialFocus.
	swWinPartial := newTmuxSwitcher(func(_ context.Context, _ string, args ...string) cmdResult {
		if args[0] == "display-message" {
			return cmdResult{stdout: []byte("cur\n")}
		}
		if args[0] == "select-window" {
			return cmdResult{exitCode: 1, stderr: []byte("boom"), err: errors.New("exit status 1")}
		}
		return cmdResult{}
	})
	if err := swWinPartial.Focus(context.Background(), target); !errors.Is(err, ErrPartialFocus) {
		t.Fatalf("select-window after switch-client = %v, want ErrPartialFocus", err)
	}

	// select-pane failure after switch-client -> ErrPartialFocus.
	swPanePartial := newTmuxSwitcher(func(_ context.Context, _ string, args ...string) cmdResult {
		if args[0] == "display-message" {
			return cmdResult{stdout: []byte("cur\n")}
		}
		if args[0] == "select-pane" {
			return cmdResult{exitCode: 1, stderr: []byte("boom"), err: errors.New("exit status 1")}
		}
		return cmdResult{}
	})
	if err := swPanePartial.Focus(context.Background(), target); !errors.Is(err, ErrPartialFocus) {
		t.Fatalf("select-pane after switch-client = %v, want ErrPartialFocus", err)
	}

	// select-pane failure on same session and different window -> ErrPartialFocus.
	sameTarget := PaneLocation{Mux: MuxTmux, PaneID: "%9", Session: "cur", Tab: "@9"}
	swSameDiffWin := newTmuxSwitcher(func(_ context.Context, _ string, args ...string) cmdResult {
		if args[0] == "display-message" {
			return cmdResult{stdout: []byte("cur\t@1\n")}
		}
		if args[0] == "select-pane" {
			return cmdResult{exitCode: 1, stderr: []byte("can't find pane: %9"), err: errors.New("exit status 1")}
		}
		return cmdResult{}
	})
	if err := swSameDiffWin.Focus(context.Background(), sameTarget); !errors.Is(err, ErrPartialFocus) {
		t.Fatalf("same-session different-window select-pane failure = %v, want ErrPartialFocus", err)
	}

	// select-pane failure on same session and same window -> ErrPaneNotFound.
	swSameMissing := newTmuxSwitcher(func(_ context.Context, _ string, args ...string) cmdResult {
		if args[0] == "display-message" {
			return cmdResult{stdout: []byte("cur\t@9\n")}
		}
		if args[0] == "select-pane" {
			return cmdResult{exitCode: 1, stderr: []byte("can't find pane: %9"), err: errors.New("exit status 1")}
		}
		return cmdResult{}
	})
	if err := swSameMissing.Focus(context.Background(), sameTarget); !errors.Is(err, ErrPaneNotFound) {
		t.Fatalf("same-session missing pane = %v, want ErrPaneNotFound", err)
	}
}

func TestHerdrSwitcher_ListLiveFocusPartialFocusAndRejection(t *testing.T) {
	t.Parallel()

	payload := `{
		"result": {
			"panes": [
				{"pane_id": "pane:1", "workspace_id": "ws_alpha", "tab_id": "tab-2"},
				{"pane_id": "-bad", "workspace_id": "ws_alpha", "tab_id": "tab-2"},
				{"pane_id": "pane:2", "workspace_id": "-bad", "tab_id": "tab-2"},
				{"pane_id": "pane:3", "workspace_id": "ws_alpha", "tab_id": "-bad"},
				{"pane_id": "pane:4", "workspace_id": "ws alpha", "tab_id": "tab-2"}
			]
		}
	}`

	var calls []recordedCall
	sw := newHerdrSwitcher(func(_ context.Context, name string, args ...string) cmdResult {
		calls = append(calls, recordedCall{name: name, args: slices.Clone(args)})
		if slices.Equal(args, []string{"pane", "list"}) {
			return cmdResult{stdout: []byte(payload)}
		}
		return cmdResult{}
	})

	panes, err := sw.ListLive(context.Background())
	if err != nil {
		t.Fatalf("ListLive error: %v", err)
	}
	if len(panes) != 1 {
		t.Fatalf("ListLive returned %d panes, want 1: %+v", len(panes), panes)
	}
	got := panes["pane:1"]
	if got.Mux != MuxHerdr || got.Session != "ws_alpha" || got.Tab != "tab-2" {
		t.Fatalf("unexpected herdr pane: %+v", got)
	}

	if err := sw.Focus(context.Background(), got); err != nil {
		t.Fatalf("Focus error: %v", err)
	}
	if len(calls) != 3 ||
		!slices.Equal(calls[1].args, []string{"workspace", "focus", "ws_alpha"}) ||
		!slices.Equal(calls[2].args, []string{"tab", "focus", "tab-2"}) {
		t.Fatalf("unexpected herdr calls: %+v", calls)
	}

	// Partial focus when tab focus fails after workspace focus succeeds.
	swPartial := newHerdrSwitcher(func(_ context.Context, _ string, args ...string) cmdResult {
		if slices.Equal(args, []string{"tab", "focus", "tab-2"}) {
			return cmdResult{exitCode: 1, stderr: []byte("tab closed"), err: errors.New("exit status 1")}
		}
		return cmdResult{}
	})
	if err := swPartial.Focus(context.Background(), got); !errors.Is(err, ErrPartialFocus) {
		t.Fatalf("herdr tab failure = %v, want ErrPartialFocus", err)
	}

	// Invalid JSON returns ErrMuxCommandFailed.
	swBadJSON := newHerdrSwitcher(func(_ context.Context, _ string, _ ...string) cmdResult {
		return cmdResult{stdout: []byte("{not json")}
	})
	if _, err := swBadJSON.ListLive(context.Background()); !errors.Is(err, ErrMuxCommandFailed) {
		t.Fatalf("herdr invalid JSON = %v, want ErrMuxCommandFailed", err)
	}

	// Allowlist injection rejection.
	invoked := false
	swReject := newHerdrSwitcher(func(_ context.Context, _ string, _ ...string) cmdResult {
		invoked = true
		return cmdResult{}
	})
	for _, loc := range []PaneLocation{
		{Mux: MuxTmux, PaneID: "pane:1", Session: "ws_1", Tab: "tab-1"},
		{Mux: MuxHerdr, PaneID: "-p", Session: "ws_1", Tab: "tab-1"},
		{Mux: MuxHerdr, PaneID: "pane:1", Session: "-ws", Tab: "tab-1"},
		{Mux: MuxHerdr, PaneID: "pane:1", Session: "ws_1", Tab: "-tab"},
		{Mux: MuxHerdr, PaneID: "pane:1", Session: "ws;rm", Tab: "tab-1"},
	} {
		if err := swReject.Focus(context.Background(), loc); !errors.Is(err, ErrMuxCommandFailed) {
			t.Errorf("Focus(%+v) = %v, want ErrMuxCommandFailed", loc, err)
		}
	}
	if invoked {
		t.Fatal("herdr runner must not be invoked on allowlist rejection")
	}
}

func TestPaneSwitcher_ContextTimeout(t *testing.T) {
	t.Parallel()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()

	sw := newRexSwitcher(func(ctx context.Context, _ string, _ ...string) cmdResult {
		<-ctx.Done()
		return cmdResult{err: ctx.Err()}
	})
	if _, err := sw.ListLive(ctx); !errors.Is(err, ErrMuxCommandFailed) {
		t.Fatalf("ListLive timeout = %v, want ErrMuxCommandFailed", err)
	}
}
