package modal

import (
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/jskswamy/aide/internal/tui"
)

func TestMatchesControlByte(t *testing.T) {
	t.Parallel()

	tests := []struct {
		name string
		km   tea.KeyPressMsg
		b    byte
		want bool
	}{
		// Standard Ctrl+letter with and without lock bits
		{"ctrl+a", tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl}, 0x01, true},
		{"ctrl+o capslock", tea.KeyPressMsg{Code: 'o', Mod: tea.ModCtrl | tea.ModCapsLock}, 0x0f, true},
		{"ctrl+z numlock", tea.KeyPressMsg{Code: 'z', Mod: tea.ModCtrl | tea.ModNumLock}, 0x1a, true},
		{"ctrl+b both locks", tea.KeyPressMsg{Code: 'b', Mod: tea.ModCtrl | tea.ModCapsLock | tea.ModNumLock}, 0x02, true},
		{"ctrl+a with alt rejected", tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl | tea.ModAlt}, 0x01, false},
		{"ctrl+a with shift rejected", tea.KeyPressMsg{Code: 'a', Mod: tea.ModCtrl | tea.ModShift}, 0x01, false},
		{"plain a rejected", tea.KeyPressMsg{Code: 'a'}, 0x01, false},

		// Legacy VT aliases: 0x08 (BS), 0x09 (HT), 0x0d (CR)
		{"ctrl+h", tea.KeyPressMsg{Code: 'h', Mod: tea.ModCtrl}, 0x08, true},
		{"backspace does not match 0x08", tea.KeyPressMsg{Code: tea.KeyBackspace}, 0x08, false},
		{"ctrl+i", tea.KeyPressMsg{Code: 'i', Mod: tea.ModCtrl}, 0x09, true},
		{"tab legacy alias for 0x09", tea.KeyPressMsg{Code: tea.KeyTab}, 0x09, true},
		{"tab with capslock for 0x09", tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModCapsLock}, 0x09, true},
		{"shift+tab rejected for 0x09", tea.KeyPressMsg{Code: tea.KeyTab, Mod: tea.ModShift}, 0x09, false},
		{"ctrl+m", tea.KeyPressMsg{Code: 'm', Mod: tea.ModCtrl}, 0x0d, true},
		{"enter legacy alias for 0x0d", tea.KeyPressMsg{Code: tea.KeyEnter}, 0x0d, true},

		// 0x1b (ESC) is always excluded
		{"esc excluded", tea.KeyPressMsg{Code: tea.KeyEsc}, 0x1b, false},
		{"ctrl+[ excluded", tea.KeyPressMsg{Code: '[', Mod: tea.ModCtrl}, 0x1b, false},

		// 0x1c (Ctrl+\) and 0x1d (Ctrl+])
		{"ctrl+backslash", tea.KeyPressMsg{Code: '\\', Mod: tea.ModCtrl}, 0x1c, true},
		{"ctrl+]", tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl}, 0x1d, true},
		{"ctrl+] capslock+numlock", tea.KeyPressMsg{Code: ']', Mod: tea.ModCtrl | tea.ModCapsLock | tea.ModNumLock}, 0x1d, true},

		// 0x1e (Ctrl+^ / Ctrl+6) with optional Shift and lock bits
		{"ctrl+caret", tea.KeyPressMsg{Code: '^', Mod: tea.ModCtrl}, 0x1e, true},
		{"ctrl+shift+caret", tea.KeyPressMsg{Code: '^', Mod: tea.ModCtrl | tea.ModShift}, 0x1e, true},
		{"ctrl+6", tea.KeyPressMsg{Code: '6', Mod: tea.ModCtrl}, 0x1e, true},
		{"ctrl+shift+6 with locks", tea.KeyPressMsg{Code: '6', Mod: tea.ModCtrl | tea.ModShift | tea.ModCapsLock | tea.ModNumLock}, 0x1e, true},
		{"shift+6 without ctrl rejected", tea.KeyPressMsg{Code: '6', Mod: tea.ModShift}, 0x1e, false},

		// 0x1f (Ctrl+_ / Ctrl+-) with optional Shift and lock bits
		{"ctrl+underscore", tea.KeyPressMsg{Code: '_', Mod: tea.ModCtrl}, 0x1f, true},
		{"ctrl+shift+underscore", tea.KeyPressMsg{Code: '_', Mod: tea.ModCtrl | tea.ModShift}, 0x1f, true},
		{"ctrl+minus", tea.KeyPressMsg{Code: '-', Mod: tea.ModCtrl}, 0x1f, true},
		{"ctrl+shift+minus with locks", tea.KeyPressMsg{Code: '-', Mod: tea.ModCtrl | tea.ModShift | tea.ModCapsLock | tea.ModNumLock}, 0x1f, true},
		{"plain minus rejected", tea.KeyPressMsg{Code: '-'}, 0x1f, false},

		// Out of range bytes
		{"0x00 rejected", tea.KeyPressMsg{Code: '@', Mod: tea.ModCtrl}, 0x00, false},
		{"0x20 rejected", tea.KeyPressMsg{Code: tea.KeySpace, Mod: tea.ModCtrl}, 0x20, false},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if got := tui.MatchesControlByte(tc.km, tc.b); got != tc.want {
				t.Fatalf("tui.MatchesControlByte(%+v, 0x%02x) = %v, want %v", tc.km, tc.b, got, tc.want)
			}
		})
	}
}
