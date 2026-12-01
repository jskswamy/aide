package sandbox

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/capability"
	"github.com/jskswamy/aide/internal/config"
)

func withFixedSandboxUID(t *testing.T, uid int) {
	t.Helper()
	orig := muxCurrentUID
	muxCurrentUID = func() int { return uid }
	t.Cleanup(func() { muxCurrentUID = orig })
}

func TestResolveMultiplexerGrants_AllSix(t *testing.T) {
	uid := os.Getuid()
	withFixedSandboxUID(t, uid)

	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	xdgState := filepath.Join(base, "xdg-state")
	xdgData := filepath.Join(base, "xdg-data")
	xdgRT := filepath.Join(home, "rt") // under $HOME so pathguard.GrantDir allows it
	rexDir := filepath.Join(home, "Library", "Application Support", "rex")
	herdrDir := filepath.Join(xdgState, "herdr")
	wezDir := filepath.Join(xdgData, "wezterm")
	for _, d := range []string{home, xdgState, xdgData, xdgRT, rexDir, herdrDir, wezDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	rexRTSock := filepath.Join(xdgRT, "rex-1.sock")
	wezSock := filepath.Join(xdgRT, "wezterm.sock")
	kittySock := filepath.Join(xdgRT, "kitty.sock")
	for _, f := range []string{rexRTSock, wezSock, kittySock} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}

	// Create uid-owned temp mux dirs under os.TempDir() (which grantTempMuxPath validates).
	sysTmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	tmpBase, err := os.MkdirTemp(sysTmp, "aide-mux-test-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(tmpBase) })

	tmuxParent := filepath.Join(tmpBase, "tmux-tmp")
	tmuxDir := filepath.Join(tmuxParent, "tmux-"+itoa(uid))
	tmuxSock := filepath.Join(tmuxDir, "default")
	zellijDir := filepath.Join(tmpBase, "zellij-custom")
	for _, d := range []string{tmuxDir, zellijDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(tmuxSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	envMap := map[string]string{
		"XDG_STATE_HOME":      xdgState,
		"XDG_DATA_HOME":       xdgData,
		"XDG_RUNTIME_DIR":     xdgRT,
		"REX_SERVER":          "unix://" + strings.ReplaceAll(rexRTSock, " ", "%20"),
		"HERDR_SOCKET_PATH":   filepath.Join(herdrDir, "server.sock"),
		"TMUX":                tmuxSock + ",123,0",
		"TMUX_TMPDIR":         tmuxParent,
		"WEZTERM_UNIX_SOCKET": wezSock,
		"ZELLIJ_SOCKET_DIR":   zellijDir,
		"KITTY_LISTEN_ON":     "unix:" + kittySock,
	}
	if err := os.WriteFile(envMap["HERDR_SOCKET_PATH"], nil, 0o600); err != nil {
		t.Fatal(err)
	}
	getenv := func(k string) string { return envMap[k] }
	cfg := &config.Config{}

	t.Run("rex", func(t *testing.T) {
		g := resolveMultiplexerGrants("rex", cfg, home, getenv, "darwin")
		if !slices.Contains(g.Writable, rexDir) || !slices.Contains(g.Writable, rexRTSock) {
			t.Errorf("rex writable = %v, want %q and %q", g.Writable, rexDir, rexRTSock)
		}
		if len(g.Allow) == 0 {
			t.Error("expected darwin unix-socket Allow rules for rex")
		}
	})

	t.Run("herdr", func(t *testing.T) {
		g := resolveMultiplexerGrants("herdr", cfg, home, getenv, "darwin")
		if !slices.Contains(g.Writable, herdrDir) {
			t.Errorf("herdr writable = %v, missing %q", g.Writable, herdrDir)
		}
	})

	t.Run("tmux", func(t *testing.T) {
		g := resolveMultiplexerGrants("tmux", cfg, home, getenv, "darwin")
		if !slices.Contains(g.Writable, tmuxDir) || !slices.Contains(g.Writable, tmuxSock) {
			t.Errorf("tmux writable = %v, want %q and %q", g.Writable, tmuxDir, tmuxSock)
		}
		if !slices.Contains(g.Allow, `network-outbound (remote unix-socket (path-literal "`+tmuxSock+`"))`) {
			t.Errorf("tmux darwin Allow missing path-literal: %v", g.Allow)
		}
	})

	t.Run("wezterm", func(t *testing.T) {
		g := resolveMultiplexerGrants("wezterm", cfg, home, getenv, "linux")
		if !slices.Contains(g.Writable, wezDir) || !slices.Contains(g.Writable, wezSock) {
			t.Errorf("wezterm writable = %v, want %q and %q", g.Writable, wezDir, wezSock)
		}
		if len(g.Allow) != 0 {
			t.Errorf("linux should not emit darwin Allow rules, got %v", g.Allow)
		}
	})

	t.Run("zellij", func(t *testing.T) {
		g := resolveMultiplexerGrants("zellij", cfg, home, getenv, "darwin")
		if !slices.Contains(g.Writable, zellijDir) {
			t.Errorf("zellij writable = %v, missing %q", g.Writable, zellijDir)
		}
	})

	t.Run("kitty", func(t *testing.T) {
		g := resolveMultiplexerGrants("kitty", cfg, home, getenv, "darwin")
		if !slices.Contains(g.Writable, kittySock) {
			t.Errorf("kitty writable = %v, missing %q", g.Writable, kittySock)
		}
		// Abstract socket must be ignored cleanly.
		gAbs := resolveMultiplexerGrants("kitty", cfg, home, func(k string) string {
			if k == "KITTY_LISTEN_ON" {
				return "unix:@abstract"
			}
			return ""
		}, "darwin")
		if slices.Contains(gAbs.Writable, "@abstract") {
			t.Errorf("abstract socket must not enter Writable: %v", gAbs.Writable)
		}
	})
}

func TestGrantTempMuxPath_RejectsBroadOrForeign(t *testing.T) {
	uid := os.Getuid()
	if got := grantTempMuxPath("/tmp", uid, true); got != nil {
		t.Errorf("must reject /tmp itself: %v", got)
	}
	if got := grantTempMuxPath("/etc/passwd", uid, false); got != nil {
		t.Errorf("must reject non-temp path: %v", got)
	}
	if got := grantTempMuxPath("/tmp/{{ .bad }}", uid, true); got != nil {
		t.Errorf("must reject template syntax: %v", got)
	}
	// Wrong UID rejected.
	sysTmp, err := filepath.EvalSymlinks(os.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	d := filepath.Join(sysTmp, "aide-uid-check")
	if err := os.MkdirAll(d, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(d) })
	if got := grantTempMuxPath(d, uid+99999, true); got != nil {
		t.Errorf("must reject directory not owned by uid: %v", got)
	}
}

func TestCollectPreScrubMuxDenied(t *testing.T) {
	withFixedSandboxUID(t, 777)
	env := map[string]string{
		"REX_SERVER":          "unix:///var/run/rex%20srv/s.sock",
		"HERDR_SOCKET_PATH":   "/var/run/herdr.sock",
		"TMUX":                "/var/run/tmux.sock,1,0",
		"TMUX_TMPDIR":         "/var/tmux",
		"WEZTERM_UNIX_SOCKET": "/var/run/wez.sock",
		"ZELLIJ_SOCKET_DIR":   "/var/zellij",
		"KITTY_LISTEN_ON":     "unix:/var/run/kitty.sock",
	}
	getenv := func(k string) string { return env[k] }

	allDenied := CollectPreScrubMuxDenied(getenv, nil)
	for _, want := range []string{
		"/var/run/rex srv/s.sock",
		"/var/run/herdr.sock",
		"/var/run/tmux.sock",
		"/var/tmux/tmux-777",
		"/var/run/wez.sock",
		"/var/zellij",
		"/var/run/kitty.sock",
	} {
		if !slices.Contains(allDenied, want) {
			t.Errorf("CollectPreScrubMuxDenied missing %q (got %v)", want, allDenied)
		}
	}

	onlyTmux := CollectPreScrubMuxDenied(getenv, []string{"rex", "herdr", "wezterm", "zellij", "kitty"})
	if !slices.Equal(onlyTmux, []string{"/var/run/tmux.sock", "/var/tmux/tmux-777"}) {
		t.Errorf("expected only tmux denied paths, got %v", onlyTmux)
	}
}

func TestCollectPreScrubMuxDenied_RejectsBroadDirs(t *testing.T) {
	withFixedSandboxUID(t, 777)
	home := t.TempDir()
	env := map[string]string{
		"HOME":                home,
		"ZELLIJ_SOCKET_DIR":   home,
		"TMUX_TMPDIR":         home,
		"HERDR_SOCKET_PATH":   "/private/var/run",
		"WEZTERM_UNIX_SOCKET": "/var/run",
		"REX_SERVER":          "unix:///private/var",
	}
	getenv := func(k string) string { return env[k] }

	got := CollectPreScrubMuxDenied(getenv, nil)
	for _, broad := range []string{home, "/private/var/run", "/var/run", "/private/var"} {
		if slices.Contains(got, broad) {
			t.Errorf("CollectPreScrubMuxDenied must reject broad dir %q, got %v", broad, got)
		}
	}
	wantTmuxDir := filepath.Join(home, "tmux-777")
	if !slices.Contains(got, wantTmuxDir) {
		t.Errorf("TMUX_TMPDIR=$HOME should produce %q, got %v", wantTmuxDir, got)
	}
}

func TestAddDynamicPathsWithEnv_Multiplexers(t *testing.T) {
	caps := []capability.ResolvedCapability{
		{Name: "custom-rex", Sources: []string{"custom-rex", "rex"}},
	}
	AddDynamicPathsWithEnv(caps, &config.Config{}, func(string) string { return "" })
	if !slices.Contains(caps[0].AllowedMultiplexers, "rex") {
		t.Errorf("AllowedMultiplexers = %v, want [rex]", caps[0].AllowedMultiplexers)
	}
}

func itoa(n int) string {
	if n == 0 {
		return "0"
	}
	var b [20]byte
	i := len(b)
	for n > 0 {
		i--
		b[i] = byte('0' + n%10)
		n /= 10
	}
	return string(b[i:])
}
