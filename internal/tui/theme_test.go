package tui_test

import (
	"bytes"
	"regexp"
	"testing"

	"github.com/charmbracelet/bubbles/textinput"
	"github.com/charmbracelet/bubbles/viewport"
	"github.com/muesli/termenv"

	"github.com/jskswamy/aide/internal/tui"
)

var sgrColorRE = regexp.MustCompile(`\x1b\[[0-9;]*(?:3[0-7]|4[0-7]|9[0-7]|10[0-7]|(?:38|48);[0-9;]+)m`)

func assertNoSGRColors(t *testing.T, label, s string) {
	t.Helper()
	if sgrColorRE.MatchString(s) {
		t.Fatalf("%s emitted forbidden SGR color sequence in NO_COLOR mode: %q", label, s)
	}
}

func TestNoColorStripsAllSGRColors(t *testing.T) {
	for _, val := range []string{"1", "0", "true", "anything"} {
		t.Setenv("NO_COLOR", val)
		var buf bytes.Buffer
		th := tui.NewTheme(tui.ThemeOptions{Output: &buf})
		if !th.NoColor {
			t.Fatalf("NO_COLOR=%q did not set Theme.NoColor", val)
		}

		samples := []struct {
			name string
			out  string
		}{
			{"ModalBox", th.ModalBox.Render("modal")},
			{"Backdrop", th.Backdrop.Render("backdrop")},
			{"Panel", th.Panel.Render("panel")},
			{"PanelFocused", th.PanelFocused.Render("focused")},
			{"Header", th.Header.Render("header")},
			{"SectionHeader", th.SectionHeader.Render("section")},
			{"Footer", th.Footer.Render("footer")},
			{"TabActive", th.TabActive.Render("1:Perms")},
			{"TabInactive", th.TabInactive.Render("2:Runtime")},
			{"TabBadge", th.TabBadge.Render("*")},
			{"Title", th.Title.Render("title")},
			{"Text", th.Text.Render("text")},
			{"Muted", th.Muted.Render("muted")},
			{"Cursor", th.Cursor.Render(">")},
			{"KeyBadge", th.KeyBadge.Render("Tab")},
			{"KeyDesc", th.KeyDesc.Render("quick-stage")},
			{"PillWarn", th.PillWarn.Render("[Tab] Allow")},
			{"PillAccent", th.PillAccent.Render("[C] Custom")},
			{"StatusOK", th.StatusOK.Render("ok")},
			{"StatusWarn", th.StatusWarn.Render("warn")},
			{"StatusErr", th.StatusErr.Render("err")},
			{"StatusInfo", th.StatusInfo.Render("info")},
			{"DiffAdded", th.DiffAdded.Render("+cap:k8s")},
			{"DiffRemoved", th.DiffRemoved.Render("-cap:aws")},
			{"DiffChanged", th.DiffChanged.Render("~network")},
			{"DiffUnchanged", th.DiffUnchanged.Render(" unchanged")},
		}
		for _, s := range samples {
			assertNoSGRColors(t, "NO_COLOR="+val+" "+s.name, s.out)
		}

		ti := textinput.New()
		th.ApplyTextInputStyles(&ti)
		ti.Focus()
		ti.SetValue("hello")
		assertNoSGRColors(t, "NO_COLOR="+val+" textinput", ti.View())

		var ls tui.ListStyles
		th.ApplyListStyles(&ls)
		assertNoSGRColors(t, "NO_COLOR="+val+" list.Title", ls.Title.Render("Caps"))
		assertNoSGRColors(t, "NO_COLOR="+val+" list.FilterInput", ls.FilterInput.Render("/"))

		vp := viewport.New(40, 5)
		th.ApplyViewportStyles(&vp)
		vp.SetContent("hello")
		assertNoSGRColors(t, "NO_COLOR="+val+" viewport", vp.View())

		th.ApplyListStyles(nil)
		th.ApplyTextInputStyles(nil)
		th.ApplyViewportStyles(nil)
	}
}

func TestDefaultThemeAndAdaptiveDarkLight(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	dark := true
	light := false
	noColorFalse := false

	thDark := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse, DarkBackground: &dark})
	if thDark.NoColor || !thDark.IsDark {
		t.Fatalf("unexpected dark theme flags: %+v", thDark)
	}
	if out := thDark.Header.Render("aide"); out == "" {
		t.Fatal("empty dark header render")
	}

	thLight := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse, DarkBackground: &light})
	if thLight.NoColor || thLight.IsDark {
		t.Fatalf("unexpected light theme flags: %+v", thLight)
	}
	if out := thLight.ModalBox.Render("aide"); out == "" {
		t.Fatal("empty light modal box render")
	}

	var ls tui.ListStyles
	thDark.ApplyListStyles(&ls)
	vp := viewport.New(40, 5)
	thDark.ApplyViewportStyles(&vp)
	ti := textinput.New()
	thDark.ApplyTextInputStyles(&ti)
	ti.Focus()
	if ti.View() == "" {
		t.Fatal("empty textinput view")
	}

	def := tui.DefaultTheme()
	if def.Renderer == nil {
		t.Fatal("DefaultTheme() returned nil Renderer")
	}

	var outBuf bytes.Buffer
	outTheme := tui.NewOutputTheme(&outBuf)
	if outTheme.Renderer == nil {
		t.Fatal("NewOutputTheme() returned nil Renderer")
	}
}

func TestEnvColorProfileAndNonFileWriterColors(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	t.Setenv("TERM", "xterm-256color")
	prof := tui.EnvColorProfile()
	if prof != termenv.TrueColor {
		t.Fatalf("EnvColorProfile() = %v, want TrueColor", prof)
	}

	var buf bytes.Buffer
	th := tui.NewTheme(tui.ThemeOptions{
		Output:       &buf,
		ColorProfile: &prof,
	})
	if th.NoColor {
		t.Fatal("expected NoColor=false")
	}
	if !sgrColorRE.MatchString(th.Header.Render("Permissions")) {
		t.Fatalf("expected ANSI SGR color sequences with ColorProfile=%v on non-file writer, got %q", prof, th.Header.Render("Permissions"))
	}
	if !sgrColorRE.MatchString(th.Backdrop.Render("vt-line")) {
		t.Fatalf("expected ANSI SGR color sequences on Backdrop, got %q", th.Backdrop.Render("vt-line"))
	}

	// NO_COLOR=1 must still override ColorProfile to Ascii.
	t.Setenv("NO_COLOR", "1")
	if got := tui.EnvColorProfile(); got != termenv.Ascii {
		t.Fatalf("EnvColorProfile() under NO_COLOR=1 = %v, want Ascii", got)
	}
	thNoColor := tui.NewTheme(tui.ThemeOptions{
		Output:       &buf,
		ColorProfile: &prof,
	})
	if !thNoColor.NoColor {
		t.Fatal("expected NoColor=true under NO_COLOR=1")
	}
	assertNoSGRColors(t, "NO_COLOR=1 override", thNoColor.Header.Render("Permissions"))
	assertNoSGRColors(t, "NO_COLOR=1 backdrop", thNoColor.Backdrop.Render("vt-line"))
}

func TestDetectDarkBackgroundFromCOLORFGBG(t *testing.T) {
	t.Setenv("COLORFGBG", "")
	if !tui.DetectDarkBackground() {
		t.Fatal("empty COLORFGBG should default to dark=true")
	}
	t.Setenv("COLORFGBG", "15;0")
	if !tui.DetectDarkBackground() {
		t.Fatal("COLORFGBG=15;0 should be dark")
	}
	t.Setenv("COLORFGBG", "0;15")
	if tui.DetectDarkBackground() {
		t.Fatal("COLORFGBG=0;15 should be light")
	}
}
