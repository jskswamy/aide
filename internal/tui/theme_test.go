package tui_test

import (
	"regexp"
	"testing"

	"charm.land/bubbles/v2/textinput"
	"charm.land/bubbles/v2/viewport"
	"charm.land/huh/v2"
	"github.com/charmbracelet/colorprofile"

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
		th := tui.NewTheme()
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

		vp := viewport.New(viewport.WithWidth(40), viewport.WithHeight(5))
		th.ApplyViewportStyles(&vp)
		vp.SetContent("hello")
		assertNoSGRColors(t, "NO_COLOR="+val+" viewport", vp.View())

		var selected string
		form := huh.NewForm(
			huh.NewGroup(
				huh.NewInput().Title("Name").Placeholder("alice"),
				huh.NewSelect[string]().
					Title("Mode").
					Options(huh.NewOption("Outbound", "outbound"), huh.NewOption("Offline", "none")).
					Value(&selected),
			),
		).WithTheme(tui.NewAideHuhTheme(th)).WithWidth(60)
		_ = form.Init()
		assertNoSGRColors(t, "NO_COLOR="+val+" huh.Form", form.View())

		th.ApplyListStyles(nil)
		th.ApplyTextInputStyles(nil)
		th.ApplyViewportStyles(nil)
	}
}

func TestDefaultThemeAndIsZero(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	noColorFalse := false

	var zero tui.Theme
	if !zero.IsZero() {
		t.Fatal("zero-value Theme.IsZero() = false, want true")
	}

	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse})
	if th.NoColor || th.IsZero() {
		t.Fatalf("unexpected theme flags: NoColor=%v IsZero=%v", th.NoColor, th.IsZero())
	}
	if out := th.Header.Render("aide"); out == "" {
		t.Fatal("empty header render")
	}
	if out := th.ModalBox.Render("aide"); out == "" {
		t.Fatal("empty modal box render")
	}

	var ls tui.ListStyles
	th.ApplyListStyles(&ls)
	vp := viewport.New(viewport.WithWidth(40), viewport.WithHeight(5))
	th.ApplyViewportStyles(&vp)
	ti := textinput.New()
	th.ApplyTextInputStyles(&ti)
	ti.Focus()
	if ti.View() == "" {
		t.Fatal("empty textinput view")
	}

	def := tui.DefaultTheme()
	if def.IsZero() {
		t.Fatal("DefaultTheme().IsZero() = true, want false")
	}
}

func TestEnvColorProfile(t *testing.T) {
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "truecolor")
	t.Setenv("TERM", "xterm-256color")
	if prof := tui.EnvColorProfile(); prof != colorprofile.TrueColor {
		t.Fatalf("EnvColorProfile() = %v, want TrueColor", prof)
	}

	noColorFalse := false
	th := tui.NewTheme(tui.ThemeOptions{NoColor: &noColorFalse})
	if th.NoColor {
		t.Fatal("expected NoColor=false")
	}
	if !sgrColorRE.MatchString(th.Header.Render("Permissions")) {
		t.Fatalf("expected ANSI SGR color sequences in color theme, got %q", th.Header.Render("Permissions"))
	}
	if !sgrColorRE.MatchString(th.Backdrop.Render("vt-line")) {
		t.Fatalf("expected ANSI SGR color sequences on Backdrop, got %q", th.Backdrop.Render("vt-line"))
	}

	// NO_COLOR=1 forces Ascii profile and strips all SGR colors.
	t.Setenv("NO_COLOR", "1")
	if got := tui.EnvColorProfile(); got != colorprofile.Ascii {
		t.Fatalf("EnvColorProfile() under NO_COLOR=1 = %v, want Ascii", got)
	}
	thNoColor := tui.NewTheme()
	if !thNoColor.NoColor {
		t.Fatal("expected NoColor=true under NO_COLOR=1")
	}
	assertNoSGRColors(t, "NO_COLOR=1 override", thNoColor.Header.Render("Permissions"))
	assertNoSGRColors(t, "NO_COLOR=1 backdrop", thNoColor.Backdrop.Render("vt-line"))

	// TERM=dumb with NO_COLOR unset stays non-color (NoTTY / <= Ascii) and is not promoted to ANSI.
	t.Setenv("NO_COLOR", "")
	t.Setenv("COLORTERM", "")
	t.Setenv("CLICOLOR_FORCE", "")
	t.Setenv("TERM", "dumb")
	if got := tui.EnvColorProfile(); got > colorprofile.Ascii {
		t.Fatalf("EnvColorProfile() under TERM=dumb = %v, want <= Ascii (NoTTY or Ascii)", got)
	}

	// Unset TERM with NO_COLOR="" promotes to colorprofile.ANSI.
	t.Setenv("TERM", "")
	if got := tui.EnvColorProfile(); got != colorprofile.ANSI {
		t.Fatalf("EnvColorProfile() with unset TERM = %v, want ANSI", got)
	}
}
