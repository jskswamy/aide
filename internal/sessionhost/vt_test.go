package sessionhost

import (
	"bytes"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"testing"

	"go.mitchellh.com/libghostty"
)

func TestShadowVT_ConcurrentWriteResizeSnapshotRace(t *testing.T) {
	t.Parallel()

	vt, err := newShadowVT(80, 24)
	if err != nil {
		t.Fatalf("newShadowVT: %v", err)
	}
	defer vt.Close()

	var state atomic.Int32
	state.Store(int32(StatePassThrough))

	var wg sync.WaitGroup
	for g := range 16 {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range 25 {
				switch (id + i) % 4 {
				case 0:
					_ = vt.WriteAndShouldEmit([]byte("\x1b[32mline\r\n\x1b[0m"), &state)
				case 1:
					_ = vt.Resize(uint16(80+(i%20)), uint16(24+(i%10))) // #nosec G115 -- bounded small screen size
				case 2:
					_, _ = vt.SnapshotPlain()
				case 3:
					_, _, _ = vt.SnapshotVTAndSetState(&state, StatePassThrough)
				}
			}
		}(g)
	}
	wg.Wait()
}

func TestShadowVT_ZeroDimensionsClampedAndIgnored(t *testing.T) {
	t.Parallel()

	vt, err := newShadowVT(0, 0)
	if err != nil {
		t.Fatalf("newShadowVT(0,0): %v", err)
	}
	defer vt.Close()

	cols, rows := vt.Dimensions()
	if cols != 80 || rows != 24 {
		t.Fatalf("Dimensions = (%d,%d), want (80,24)", cols, rows)
	}
	if err := vt.Resize(0, 30); err != nil {
		t.Fatalf("Resize(0,30) returned error: %v", err)
	}
	cols, rows = vt.Dimensions()
	if cols != 80 || rows != 24 {
		t.Fatalf("Dimensions changed after 0-col resize: (%d,%d)", cols, rows)
	}
}

func TestShadowVT_AltScreenFormatterFormatVTRoundTrip(t *testing.T) {
	t.Parallel()

	vt, err := newShadowVT(80, 24)
	if err != nil {
		t.Fatalf("newShadowVT: %v", err)
	}
	defer vt.Close()

	vt.Write([]byte("PRIMARY_LINE\r\n\x1b[?1049h\x1b[2J\x1b[3;5HALT_CONTENT"))

	var state atomic.Int32
	state.Store(int32(StateModalOpen))

	vtBytes, scr, err := vt.SnapshotVTAndSetState(&state, StatePassThrough)
	if err != nil {
		t.Fatalf("SnapshotVTAndSetState: %v", err)
	}
	if HostState(state.Load()) != StatePassThrough {
		t.Fatalf("state = %v, want StatePassThrough", state.Load())
	}
	if scr != libghostty.ScreenAlternate {
		t.Fatalf("ActiveScreen = %v, want ScreenAlternate", scr)
	}
	if !bytes.Contains(vtBytes, []byte("ALT_CONTENT")) {
		t.Errorf("VT snapshot missing ALT_CONTENT: %q", vtBytes)
	}
	plain, err := vt.SnapshotPlain()
	if err != nil {
		t.Fatalf("SnapshotPlain: %v", err)
	}
	if !strings.Contains(plain, "ALT_CONTENT") {
		t.Errorf("Plain snapshot missing ALT_CONTENT: %q", plain)
	}
}

func TestShadowVT_CloseIdempotentAndNoOpAfterClose(t *testing.T) {
	t.Parallel()

	vt, err := newShadowVT(80, 24)
	if err != nil {
		t.Fatalf("newShadowVT: %v", err)
	}
	vt.Close()
	vt.Close()

	vt.Write([]byte("ignored"))
	if err := vt.Resize(100, 30); err != nil {
		t.Errorf("Resize after Close returned err: %v", err)
	}
	if plain, err := vt.SnapshotPlain(); err != nil || plain != "" {
		t.Errorf("SnapshotPlain after Close = (%q, %v), want (\"\", nil)", plain, err)
	}
}

func formatOuterPlainAll(t *testing.T, outer *libghostty.Terminal) string {
	t.Helper()
	f, err := libghostty.NewFormatter(
		outer,
		libghostty.WithFormatterFormat(libghostty.FormatterFormatPlain),
		libghostty.WithFormatterTrim(true),
	)
	if err != nil {
		t.Fatalf("NewFormatter(plain): %v", err)
	}
	defer f.Close()
	s, err := f.FormatString()
	if err != nil {
		t.Fatalf("FormatString: %v", err)
	}
	return s
}

func TestShadowVT_PrimaryScrollbackNotDuplicatedInOuterOracle(t *testing.T) {
	t.Parallel()

	outer, err := libghostty.NewTerminal(libghostty.WithSize(80, 24))
	if err != nil {
		t.Fatalf("outer NewTerminal: %v", err)
	}
	defer outer.Close()

	vt, err := newShadowVT(80, 24)
	if err != nil {
		t.Fatalf("newShadowVT: %v", err)
	}
	defer vt.Close()

	var stream bytes.Buffer
	for i := 1; i <= 60; i++ {
		fmt.Fprintf(&stream, "SCROLL_LINE_%03d\r\n", i)
	}
	stream.WriteString("\x1b[?2004h\x1b[?25l\x1b[38;5;208mCURSOR_HERE")

	_, _ = outer.Write(stream.Bytes())
	vt.Write(stream.Bytes())

	// Simulate openModal + BubbleTea output in alt-screen.
	_, _ = outer.Write([]byte("\x1b[?1049h\x1b[2J\x1b[1;1HMODAL_UI"))

	var state atomic.Int32
	state.Store(int32(StateModalOpen))
	vtBytes, scr, err := vt.SnapshotVTAndSetState(&state, StatePassThrough)
	if err != nil {
		t.Fatalf("SnapshotVTAndSetState: %v", err)
	}
	if scr != libghostty.ScreenPrimary {
		t.Fatalf("scr = %v, want ScreenPrimary", scr)
	}

	var restore bytes.Buffer
	restore.WriteString("\x1b[?1049l\x1b[r\x1b[0m\x1b[2J\x1b[H")
	restore.Write(vtBytes)
	_, _ = outer.Write(restore.Bytes())

	if gotScr, _ := outer.ActiveScreen(); gotScr != libghostty.ScreenPrimary {
		t.Fatalf("outer ActiveScreen = %v, want ScreenPrimary", gotScr)
	}

	outerPlain := formatOuterPlainAll(t, outer)
	if cnt := strings.Count(outerPlain, "SCROLL_LINE_001"); cnt != 1 {
		t.Fatalf("SCROLL_LINE_001 count = %d, want 1 (scrollback duplicated!)\nplain:\n%s", cnt, outerPlain)
	}
	if cnt := strings.Count(outerPlain, "SCROLL_LINE_060"); cnt != 1 {
		t.Fatalf("SCROLL_LINE_060 count = %d, want 1\nplain:\n%s", cnt, outerPlain)
	}
	if !strings.Contains(outerPlain, "CURSOR_HERE") {
		t.Errorf("outer plain missing CURSOR_HERE:\n%s", outerPlain)
	}
	if vis, err := outer.CursorVisible(); err != nil || vis {
		t.Errorf("outer CursorVisible = (%v, %v), want (false, nil)", vis, err)
	}
}

func TestShadowVT_AltScreenRestorePreservesOuterPrimaryOracle(t *testing.T) {
	t.Parallel()

	cases := []struct {
		name               string
		enterAltBeforeOpen bool
	}{
		{name: "child_already_in_alt_before_modal", enterAltBeforeOpen: true},
		{name: "child_enters_alt_during_modal", enterAltBeforeOpen: false},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()

			outer, err := libghostty.NewTerminal(libghostty.WithSize(80, 24))
			if err != nil {
				t.Fatalf("outer NewTerminal: %v", err)
			}
			defer outer.Close()

			vt, err := newShadowVT(80, 24)
			if err != nil {
				t.Fatalf("newShadowVT: %v", err)
			}
			defer vt.Close()

			pre := []byte("PRE_SESSION_PRIMARY_TEXT_DO_NOT_WIPE\r\n")
			_, _ = outer.Write(pre)
			vt.Write(pre)

			if tc.enterAltBeforeOpen {
				alt := []byte("\x1b[?1049h\x1b[2J\x1b[1;1HALT_SCREEN_BODY")
				_, _ = outer.Write(alt)
				vt.Write(alt)
			}

			// openModal emits \x1b[?1049h on outer terminal.
			_, _ = outer.Write([]byte("\x1b[?1049h\x1b[2J\x1b[1;1HMODAL_OVERLAY"))

			if !tc.enterAltBeforeOpen {
				alt := []byte("\x1b[?1049h\x1b[2J\x1b[1;1HALT_SCREEN_BODY")
				vt.Write(alt)
			}

			var state atomic.Int32
			state.Store(int32(StateModalOpen))
			vtBytes, scr, err := vt.SnapshotVTAndSetState(&state, StatePassThrough)
			if err != nil {
				t.Fatalf("SnapshotVTAndSetState: %v", err)
			}
			if scr != libghostty.ScreenAlternate {
				t.Fatalf("scr = %v, want ScreenAlternate", scr)
			}

			var restore bytes.Buffer
			restore.WriteString("\x1b[r\x1b[0m\x1b[2J\x1b[H")
			if !hasAltScreenEnter(vtBytes) {
				restore.WriteString("\x1b[?1049h")
			}
			restore.Write(vtBytes)
			_, _ = outer.Write(restore.Bytes())

			if gotScr, _ := outer.ActiveScreen(); gotScr != libghostty.ScreenAlternate {
				t.Fatalf("outer ActiveScreen after restore = %v, want ScreenAlternate", gotScr)
			}
			altPlain := formatOuterPlainAll(t, outer)
			if !strings.Contains(altPlain, "ALT_SCREEN_BODY") {
				t.Errorf("alt screen missing ALT_SCREEN_BODY: %q", altPlain)
			}

			// Now child exits alt screen.
			_, _ = outer.Write([]byte("\x1b[?1049lAFTER_ALT_EXIT\r\n"))
			primaryPlain := formatOuterPlainAll(t, outer)
			if !strings.Contains(primaryPlain, "PRE_SESSION_PRIMARY_TEXT_DO_NOT_WIPE") {
				t.Fatalf("outer primary screen was WIPED! plain=%q", primaryPlain)
			}
			if !strings.Contains(primaryPlain, "AFTER_ALT_EXIT") {
				t.Errorf("outer primary screen missing AFTER_ALT_EXIT: %q", primaryPlain)
			}
		})
	}
}
