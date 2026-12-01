package darkbg

import (
	"testing"
	"time"

	"github.com/charmbracelet/lipgloss"
)

func TestDetectFromEnv(t *testing.T) {
	tests := []struct {
		name      string
		colorFGBG string
		want      bool
	}{
		{name: "unset", colorFGBG: "", want: true},
		{name: "dark_black", colorFGBG: "15;0", want: true},
		{name: "dark_bright_black", colorFGBG: "15;8", want: true},
		{name: "light_white", colorFGBG: "0;15", want: false},
		{name: "light_gray", colorFGBG: "0;7", want: false},
		{name: "multi_semicolon", colorFGBG: "15;default;0", want: true},
		{name: "invalid_number", colorFGBG: "15;abc", want: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("COLORFGBG", tc.colorFGBG)
			if got := DetectFromEnv(); got != tc.want {
				t.Fatalf("DetectFromEnv() with COLORFGBG=%q = %v, want %v", tc.colorFGBG, got, tc.want)
			}
		})
	}
}

func TestInitSetsExplicitBackgroundWithoutBlocking(t *testing.T) {
	done := make(chan bool, 1)
	go func() {
		done <- lipgloss.HasDarkBackground()
	}()
	select {
	case <-done:
	case <-time.After(500 * time.Millisecond):
		t.Fatal("lipgloss.HasDarkBackground() blocked instead of using pre-initialized explicit background")
	}
	// Ensure DefaultRenderer remains functional and respects ColorProfile() after init.
	_ = lipgloss.DefaultRenderer().ColorProfile()
}
