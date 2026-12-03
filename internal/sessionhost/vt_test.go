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

// TestShadowVT_KittyKeyboardFourQuadrantsAndStackInvariance exercises all four
// (entryScreen x exitScreen) transitions (Primary->Primary, Primary->Alt,
// Alt->Primary, Alt->Alt), repeated modal open/close cycles with \x1b[>1u,
// Kitty keyboard stack-depth invariance, and DEC mode 2004 preservation.
func TestShadowVT_KittyKeyboardFourQuadrantsAndStackInvariance(t *testing.T) {
	t.Parallel()

	quadrants := []struct {
		name         string
		entryAlt     bool
		exitAlt      bool
		childKitty   string // child Kitty push before modal
		midModalSeq  string // child output while modal is open
		wantKittyFlg libghostty.KittyKeyFlags
	}{
		{
			name:         "Primary_to_Primary_with_Kitty_5",
			entryAlt:     false,
			exitAlt:      false,
			childKitty:   "\x1b[>5u",
			midModalSeq:  "MID_PRIMARY\r\n",
			wantKittyFlg: 5,
		},
		{
			name:         "Primary_to_Alt_child_switches_while_modal_open",
			entryAlt:     false,
			exitAlt:      true,
			childKitty:   "\x1b[>1u",
			midModalSeq:  "\x1b[?1049h\x1b[>3uALT_WHILE_OPEN",
			wantKittyFlg: 3,
		},
		{
			name:         "Alt_to_Primary_child_exits_alt_while_modal_open",
			entryAlt:     true,
			exitAlt:      false,
			childKitty:   "\x1b[>5u",
			midModalSeq:  "\x1b[<u\x1b[?1049lBACK_TO_PRIMARY\r\n",
			wantKittyFlg: 0,
		},
		{
			name:         "Alt_to_Alt_with_Kitty_and_2004",
			entryAlt:     true,
			exitAlt:      true,
			childKitty:   "\x1b[>5u",
			midModalSeq:  "\x1b[2;1HUPDATED_ALT",
			wantKittyFlg: 5,
		},
	}

	for _, tc := range quadrants {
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

			// Child initial state: DEC 2004 enabled + optional alt screen + Kitty flags.
			initSeq := "INIT_PRIMARY\r\n\x1b[?2004h"
			if tc.entryAlt {
				initSeq += "\x1b[?1049h\x1b[2J\x1b[HINIT_ALT"
			}
			initSeq += tc.childKitty
			_, _ = outer.Write([]byte(initSeq))
			vt.Write([]byte(initSeq))

			var state atomic.Int32
			state.Store(int32(StatePassThrough))

			// Run 5 repeated modal open/close cycles on the first transition, then check stack depth.
			cycles := 1
			if tc.entryAlt == tc.exitAlt {
				cycles = 5
			}
			for cycle := range cycles {
				// Modal entry (Slice B: single alt-screen push \x1b[>1u).
				state.Store(int32(StateModalOpen))
				_, _ = outer.Write([]byte("\x1b[?1049h\x1b[0m\x1b[r\x1b[H\x1b[2J\x1b[>1u"))

				// Verify modal sees Kitty flag 1.
				if flg, err := outer.KittyKeyboardFlags(); err != nil || flg != 1 {
					t.Fatalf("cycle %d: outer KittyKeyboardFlags during modal = (%d, %v), want 1", cycle, flg, err)
				}

				if cycle == 0 && tc.midModalSeq != "" {
					vt.Write([]byte(tc.midModalSeq))
				}

				// Modal exit & VT restore (mirrors restoreVTFromModalStates).
				vtBytes, scr, err := vt.SnapshotVTAndSetState(&state, StatePassThrough)
				if err != nil {
					t.Fatalf("cycle %d: SnapshotVTAndSetState: %v", cycle, err)
				}
				_, _ = outer.Write(formatVTRestoreBytes(vtBytes, scr))

				wantScr := libghostty.ScreenPrimary
				if tc.exitAlt {
					wantScr = libghostty.ScreenAlternate
				}
				if gotScr, _ := outer.ActiveScreen(); gotScr != wantScr {
					t.Fatalf("cycle %d: ActiveScreen = %v, want %v", cycle, gotScr, wantScr)
				}
				if flg, err := outer.KittyKeyboardFlags(); err != nil || flg != tc.wantKittyFlg {
					t.Fatalf("cycle %d: KittyKeyboardFlags after restore = (%d, %v), want %d (vtBytes=%q)", cycle, flg, err, tc.wantKittyFlg, vtBytes)
				}
			}

			// Verify DEC mode 2004 (bracketed paste) survived intact.
			if mode2004, err := outer.Mode(libghostty.ModeBracketedPaste); err != nil || !mode2004 {
				t.Fatalf("DEC mode 2004 after restore = (%v, %v), want true", mode2004, err)
			}

			// Verify net-zero Kitty stack growth: a single child pop (\x1b[<u)
			// must return KittyKeyboardFlags to 0 (if FormatterExtrasAll pushed
			// \x1b[>Nu on every restore, 5 cycles would leave depth > 1!).
			if tc.wantKittyFlg != 0 {
				_, _ = outer.Write([]byte("\x1b[<u"))
				if flg, err := outer.KittyKeyboardFlags(); err != nil || flg != 0 {
					t.Fatalf("Kitty stack grew across cycles! After single child pop, KittyKeyboardFlags = (%d, %v), want 0", flg, err)
				}
			}
		})
	}
}
