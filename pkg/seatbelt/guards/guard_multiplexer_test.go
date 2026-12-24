package guards_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/jskswamy/aide/internal/testutil"
	"github.com/jskswamy/aide/pkg/seatbelt"
	"github.com/jskswamy/aide/pkg/seatbelt/guards"
)

func withFixedUID(t *testing.T, uid int) {
	t.Helper()
	orig := *guards.TestCurrentUID
	*guards.TestCurrentUID = func() int { return uid }
	t.Cleanup(func() { *guards.TestCurrentUID = orig })
}

func TestMultiplexerGuard_Metadata(t *testing.T) {
	g := guards.MultiplexerGuard()
	if g.Name() != "multiplexer" {
		t.Errorf("Name() = %q, want multiplexer", g.Name())
	}
	if g.Type() != "default" {
		t.Errorf("Type() = %q, want default", g.Type())
	}
	if g.Description() == "" {
		t.Error("expected non-empty Description()")
	}
}

func TestMultiplexerGuard_NilContext(t *testing.T) {
	res := guards.MultiplexerGuard().Rules(nil)
	if len(res.Rules) != 0 || len(res.Protected) != 0 {
		t.Errorf("expected empty result for nil ctx, got %+v", res)
	}
}

func TestMultiplexerGuard_BlocksAllSixByDefault(t *testing.T) {
	withFixedUID(t, 4242)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	xdgRuntime := filepath.Join(base, "run-user")
	xdgState := filepath.Join(base, "xdg-state")
	xdgData := filepath.Join(base, "xdg-data")
	customTMUXDir := filepath.Join(base, "tmux-custom")
	customZellijDir := filepath.Join(base, "zellij-custom")
	for _, d := range []string{home, xdgRuntime, xdgState, xdgData, customTMUXDir, customZellijDir} {
		if err := os.MkdirAll(d, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	// Create runtime glob targets so glob expansion adds concrete matches to Protected.
	rexMatch := filepath.Join(xdgRuntime, "rex-1.sock")
	if err := os.WriteFile(rexMatch, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := &seatbelt.Context{
		HomeDir: home,
		Env: []string{
			"XDG_RUNTIME_DIR=" + xdgRuntime,
			"XDG_STATE_HOME=" + xdgState,
			"XDG_DATA_HOME=" + xdgData,
			"REX_SERVER=unix:///custom/Application%20Support/rex/server.sock",
			"HERDR_SOCKET_PATH=/custom/herdr.sock",
			"TMUX=/custom/tmux.sock,123,0",
			"TMUX_TMPDIR=" + customTMUXDir,
			"WEZTERM_UNIX_SOCKET=/custom/wez.sock",
			"ZELLIJ_SOCKET_DIR=" + customZellijDir,
			"KITTY_LISTEN_ON=unix:/custom/kitty.sock",
		},
	}

	res := guards.MultiplexerGuard().Rules(ctx)
	out := renderTestRules(res.Rules)

	wantProtected := []string{
		filepath.Join(home, "Library/Application Support/rex"),
		filepath.Join(xdgState, "rex"),
		filepath.Join(home, ".local/state/rex"),
		rexMatch,
		"/custom/Application Support/rex/server.sock",
		filepath.Join(xdgState, "herdr"),
		filepath.Join(home, ".local/state/herdr"),
		"/custom/herdr.sock",
		"/tmp/tmux-4242",
		"/private/tmp/tmux-4242",
		filepath.Join(customTMUXDir, "tmux-4242"),
		"/custom/tmux.sock",
		filepath.Join(xdgData, "wezterm"),
		filepath.Join(home, ".local/share/wezterm"),
		"/custom/wez.sock",
		"/tmp/zellij-4242",
		"/private/tmp/zellij-4242",
		customZellijDir,
		"/custom/kitty.sock",
	}
	for _, w := range wantProtected {
		if !slices.Contains(res.Protected, w) {
			t.Errorf("Protected missing %q\ngot: %v", w, res.Protected)
		}
	}

	wantRules := []string{
		`(deny network-outbound (remote unix-socket (path-literal "/custom/Application Support/rex/server.sock")))`,
		`(deny network-bind (local unix-socket (path-literal "/custom/tmux.sock")))`,
		`(deny network-outbound (remote unix-socket (path-literal "/custom/kitty.sock")))`,
		`(deny file-read-data (prefix "` + filepath.Join(xdgRuntime, "herdr") + `"))`,
		`(deny network-outbound (remote unix-socket (prefix "/tmp/kitty")))`,
	}
	for _, r := range wantRules {
		if !strings.Contains(out, r) {
			t.Errorf("missing Seatbelt rule %s in:\n%s", r, out)
		}
	}
}

func TestMultiplexerGuard_KittyAbstractSocketIgnored(t *testing.T) {
	withFixedUID(t, 1000)
	res := guards.MultiplexerGuard().Rules(&seatbelt.Context{
		HomeDir: "/home/u",
		Env:     []string{"KITTY_LISTEN_ON=unix:@mykitty"},
	})
	for _, p := range res.Protected {
		if strings.Contains(p, "@mykitty") {
			t.Errorf("abstract socket @mykitty should not appear in Protected: %v", res.Protected)
		}
	}
}

func TestMultiplexerGuard_SelectiveAllowedMultiplexers(t *testing.T) {
	withFixedUID(t, 501)
	home := t.TempDir()
	ctx := &seatbelt.Context{
		HomeDir:             home,
		AllowedMultiplexers: []string{"tmux"},
		Env: []string{
			"TMUX=/tmp/tmux-501/default,1,0",
			"REX_SERVER=unix:///tmp/rex.sock",
			"HERDR_SOCKET_PATH=/tmp/herdr.sock",
		},
	}
	res := guards.MultiplexerGuard().Rules(ctx)
	out := renderTestRules(res.Rules)

	if strings.Contains(out, "tmux-501") {
		t.Errorf("allowed tmux should not be denied:\n%s", out)
	}
	if !strings.Contains(out, "/tmp/rex.sock") || !strings.Contains(out, "/tmp/herdr.sock") {
		t.Errorf("other multiplexers must remain denied when only tmux is allowed:\n%s", out)
	}
}

func TestMultiplexerGuard_BivouacReconcilesHerdrClient(t *testing.T) {
	withFixedUID(t, 501)
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	home := filepath.Join(base, "home")
	herdrDir := filepath.Join(home, ".local", "state", "herdr")
	clientDir := filepath.Join(herdrDir, "client")
	serverSock := filepath.Join(herdrDir, "server.sock")
	if err := os.MkdirAll(clientDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(serverSock, nil, 0o600); err != nil {
		t.Fatal(err)
	}

	ctx := &seatbelt.Context{
		HomeDir:       home,
		ExtraWritable: []string{clientDir},
	}
	res := guards.MultiplexerGuard().Rules(ctx)
	out := renderTestRules(res.Rules)

	if !slices.Contains(res.Allowed, clientDir) {
		t.Errorf("expected %q in Allowed, got %v", clientDir, res.Allowed)
	}
	if slices.Contains(res.Protected, herdrDir) {
		t.Errorf("herdrDir %q must NOT be in Protected when bivouac grants clientDir", herdrDir)
	}
	if !slices.Contains(res.Protected, serverSock) {
		t.Errorf("non-client entry %q must be in Protected: %v", serverSock, res.Protected)
	}
	if !strings.Contains(out, `(require-not (subpath "`+clientDir+`"))`) {
		t.Errorf("expected Seatbelt require-not exclusion for %q in:\n%s", clientDir, out)
	}

	// Trailing /** with symlinked parent matches herdr/client.
	linkHome := filepath.Join(base, "link-home")
	if err := os.Symlink(home, linkHome); err != nil {
		t.Fatal(err)
	}
	resSub := guards.MultiplexerGuard().Rules(&seatbelt.Context{
		HomeDir:       home,
		ExtraReadable: []string{filepath.Join(linkHome, ".local", "state", "herdr", "client") + "/**"},
	})
	if !slices.Contains(resSub.Allowed, clientDir) {
		t.Errorf("expected symlinked-parent /** grant to allow %q, got %v", clientDir, resSub.Allowed)
	}
	resSubOut := renderTestRules(resSub.Rules)
	if !slices.Contains(resSub.WriteProtected, clientDir) {
		t.Errorf("expected ExtraReadable herdr/client in WriteProtected, got %v", resSub.WriteProtected)
	}
	if !strings.Contains(resSubOut, `(deny file-write* (subpath "`+clientDir+`"))`) {
		t.Errorf("expected write deny on ExtraReadable herdr/client:\n%s", resSubOut)
	}
	if !strings.Contains(resSubOut, `(deny network-outbound (remote unix-socket (subpath "`+clientDir+`")))`) {
		t.Errorf("expected unix-socket deny on ExtraReadable herdr/client:\n%s", resSubOut)
	}

	// Leaf symlink pointing to herdr/client must NOT bypass multiplexer guard.
	leaf := filepath.Join(base, "leaf-client")
	if err := os.Symlink(clientDir, leaf); err != nil {
		t.Fatal(err)
	}
	resLeaf := guards.MultiplexerGuard().Rules(&seatbelt.Context{
		HomeDir:       home,
		ExtraWritable: []string{leaf},
	})
	if slices.Contains(resLeaf.Allowed, clientDir) {
		t.Errorf("leaf symlink %q must NOT opt out %q; Allowed=%v", leaf, clientDir, resLeaf.Allowed)
	}
}

func TestMultiplexerGuard_MuxDeniedFromPreScrub(t *testing.T) {
	withFixedUID(t, 501)
	home := t.TempDir()
	res := guards.MultiplexerGuard().Rules(&seatbelt.Context{
		HomeDir:   home,
		MuxDenied: []string{"/var/run/custom-rex.sock", home, "/private/var/run"},
	})
	if !slices.Contains(res.Protected, "/var/run/custom-rex.sock") {
		t.Errorf("Protected = %v, missing pre-scrub MuxDenied socket", res.Protected)
	}
	for _, broad := range []string{home, "/private/var/run"} {
		if slices.Contains(res.Protected, broad) {
			t.Errorf("broad dir %q must NOT appear in Protected: %v", broad, res.Protected)
		}
	}
}

func TestMultiplexerGuard_IgnoresBroadMuxDirs(t *testing.T) {
	withFixedUID(t, 501)
	home := t.TempDir()
	res := guards.MultiplexerGuard().Rules(&seatbelt.Context{
		HomeDir: home,
		Env: []string{
			"ZELLIJ_SOCKET_DIR=" + home,
			"TMUX_TMPDIR=" + home,
			"HERDR_SOCKET_PATH=/private/var/run",
		},
	})
	for _, broad := range []string{home, "/private/var/run"} {
		if slices.Contains(res.Protected, broad) {
			t.Errorf("broad dir %q must NOT be denied: %v", broad, res.Protected)
		}
	}
	wantTmuxDir := filepath.Join(home, "tmux-501")
	if !slices.Contains(res.Protected, wantTmuxDir) {
		t.Errorf("TMUX_TMPDIR=$HOME should still deny %q, got %v", wantTmuxDir, res.Protected)
	}
}

func TestParseRexServerPath(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want string
	}{
		{name: "empty", in: "", want: ""},
		{name: "whitespace only", in: "   \t ", want: ""},
		{name: "relative path", in: "rex/server.sock", want: ""},
		{name: "tcp url", in: "tcp://127.0.0.1:9000", want: ""},
		{name: "raw absolute path", in: "/tmp/rex/../rex/server.sock", want: "/tmp/rex/server.sock"},
		{name: "raw absolute trimmed", in: "  /var/run/rex.sock  ", want: "/var/run/rex.sock"},
		{name: "unix single colon", in: "unix:/tmp/rex.sock", want: "/tmp/rex.sock"},
		{name: "unix single colon escaped", in: "unix:/Users/a%20b/rex.sock", want: "/Users/a b/rex.sock"},
		{name: "unix single colon relative invalid", in: "unix:relative.sock", want: ""},
		{name: "unix triple slash escaped", in: "unix:///Users/a%20b/rex.sock", want: "/Users/a b/rex.sock"},
		{name: "unix double slash fallback unescape", in: "unix:///tmp/bad%ZZ/rex.sock", want: "/tmp/bad%ZZ/rex.sock"},
		{name: "unix double slash invalid relative", in: "unix://relative", want: ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if got := guards.ParseRexServerPath(tc.in); got != tc.want {
				t.Errorf("ParseRexServerPath(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}

func TestMultiplexerParsers(t *testing.T) {
	if got := guards.ParseRexServerPath("unix:///Users/a%20b/rex.sock"); got != "/Users/a b/rex.sock" {
		t.Errorf("ParseRexServerPath = %q", got)
	}
	if got := guards.ParseTmuxSocketPath("/tmp/tmux-1000/default,999,0"); got != "/tmp/tmux-1000/default" {
		t.Errorf("ParseTmuxSocketPath = %q", got)
	}
	if got := guards.ParseKittySocketPath("unix:/tmp/kitty-123"); got != "/tmp/kitty-123" {
		t.Errorf("ParseKittySocketPath = %q", got)
	}
	if got := guards.ParseKittySocketPath("unix:@kitty-abstract"); got != "" {
		t.Errorf("ParseKittySocketPath abstract = %q, want empty", got)
	}
}

func TestMultiplexerGuard_KittyAlwaysExposedInProtectedWithoutSocketsOnDisk(t *testing.T) {
	ctx := &seatbelt.Context{
		HomeDir: t.TempDir(),
		Env:     []string{"XDG_RUNTIME_DIR=" + filepath.Join(t.TempDir(), "rt")},
	}
	res := guards.MultiplexerGuard().Rules(ctx)
	if !slices.Contains(res.Protected, "/tmp/kitty") {
		t.Errorf("Protected = %v, want representative /tmp/kitty entry", res.Protected)
	}
	wantXDG := filepath.Join(ctx.Env[0][len("XDG_RUNTIME_DIR="):], "kitty")
	if !slices.Contains(res.Protected, wantXDG) {
		t.Errorf("Protected = %v, want %q entry", res.Protected, wantXDG)
	}
}

func TestMultiplexerGuard_RefusesLeafSymlinkHerdrClientAndDedupesSockets(t *testing.T) {
	tmp := testutil.CanonicalTempDir(t)
	home := filepath.Join(tmp, "home")
	herdrDir := filepath.Join(home, ".local", "state", "herdr")
	otherDir := filepath.Join(tmp, "other-target")
	if err := os.MkdirAll(herdrDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(otherDir, 0o700); err != nil {
		t.Fatal(err)
	}
	clientLink := filepath.Join(herdrDir, "client")
	if err := os.Symlink(otherDir, clientLink); err != nil {
		t.Fatal(err)
	}

	resLink := guards.MultiplexerGuard().Rules(&seatbelt.Context{
		HomeDir:       home,
		ExtraWritable: []string{clientLink},
		ExtraReadable: []string{clientLink},
	})
	if slices.Contains(resLink.Allowed, clientLink) {
		t.Errorf("leaf symlink herdr/client %q must not appear in Allowed; got %v", clientLink, resLink.Allowed)
	}
	if !slices.Contains(resLink.Protected, herdrDir) {
		t.Errorf("herdr dir %q must remain in Protected when client is a leaf symlink; got %v", herdrDir, resLink.Protected)
	}
	if !slices.Contains(resLink.Protected, otherDir) {
		t.Errorf("leaf symlink target %q must remain in Protected; got %v", otherDir, resLink.Protected)
	}
	outLink := renderTestRules(resLink.Rules)
	if strings.Contains(outLink, "require-not") {
		t.Errorf("leaf symlink herdr/client must not emit require-not carve-out:\n%s", outLink)
	}
	if !strings.Contains(outLink, `(deny file-read-data (subpath "`+otherDir+`"))`) {
		t.Errorf("leaf symlink target %q must have read deny rule:\n%s", otherDir, outLink)
	}
	if !strings.Contains(outLink, `(deny file-write* (subpath "`+otherDir+`"))`) {
		t.Errorf("leaf symlink target %q must have write deny rule:\n%s", otherDir, outLink)
	}

	// Real client dir with XDG_STATE_HOME unset checks duplicate herdrDirs do not
	// emit duplicate unix-socket deny rules under ExtraReadable.
	realHome := filepath.Join(tmp, "real-home")
	realClient := filepath.Join(realHome, ".local", "state", "herdr", "client")
	if err := os.MkdirAll(realClient, 0o700); err != nil {
		t.Fatal(err)
	}
	resRO := guards.MultiplexerGuard().Rules(&seatbelt.Context{
		HomeDir:       realHome,
		ExtraReadable: []string{realClient},
	})
	wantSock := fmt.Sprintf(`(deny network-outbound (remote unix-socket (subpath %q)))`, realClient)
	count := 0
	for _, r := range resRO.Rules {
		if r.String() == wantSock {
			count++
		}
	}
	if count != 1 {
		t.Errorf("expected exactly 1 unix-socket deny rule for %q, got %d", realClient, count)
	}
}
